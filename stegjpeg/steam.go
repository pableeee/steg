package stegjpeg

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"math"

	"github.com/pableeee/steg/cursors"
	"github.com/pableeee/steg/jpegdct"
	"golang.org/x/image/draw"
)

// Steam avatar channel (experimental; ADR-004, "Steam avatar channel").
//
// Steam stores a profile avatar as a 184x184 JPEG at IJG quality 90 with
// 4:4:4 sampling and re-encodes whatever is uploaded, also a file that is
// already in that form. Measured on real uploads, a quantized coefficient
// changes in that pass far more often when its quantization step is small
// (55% at step 2, 20% at step 4) than when it is large (about 1% from step
// 13 up), and nearly all of what is left comes from 8x8 blocks whose pixels
// clip at 0 or 255. So this mode
//
//   - prepares the carrier as Steam would store it, with the pixel range
//     mapped to [SteamMargin, 255-SteamMargin] so that the changes do not clip;
//   - writes the stream bits as the parities of the AC coefficients with
//     quantization step >= steamMinStep, of the three components, in an order
//     keyed by the password;
//   - protects the stream with RS(255, 191) codewords.
//
// With the mapping, a real upload of 14 codewords came back with 1 wrong
// byte in 3,570. The price is the one ADR-004 describes for the WhatsApp
// mode's old mapping: an image with no pixel near 0 or 255 is unusual, and
// the parities of about 70,000 coefficients are easy to test. This mode
// makes no claim of being undetectable.
const (
	SteamSide    = 184 // width and height of a Steam avatar
	SteamQuality = 90  // IJG quality Steam encodes it at
	SteamMargin  = 12  // carrier pixels are mapped to [SteamMargin, 255-SteamMargin]

	SteamParity = 64 // Reed-Solomon parity bytes per 255-byte codeword

	steamMinStep = 13
	steamNsym    = SteamParity
	steamK       = rsN - steamNsym
	steamDomain  = "github.com/pableeee/steg jpeg-channel steam v1 positions"
)

// ErrNotSteamCarrier is returned by EncodeSteam and SteamCapacity for an
// image that is not in the form Steam stores avatars in; PrepareSteam makes one.
var ErrNotSteamCarrier = errors.New("stegjpeg: not a Steam avatar carrier (184x184, quality 90, 4:4:4); prepare it first")

// IJG standard quantization tables (Annex K), in natural order.
var stdLuma = [64]int{
	16, 11, 10, 16, 24, 40, 51, 61,
	12, 12, 14, 19, 26, 58, 60, 55,
	14, 13, 16, 24, 40, 57, 69, 56,
	14, 17, 22, 29, 51, 87, 80, 62,
	18, 22, 37, 56, 68, 109, 103, 77,
	24, 35, 55, 64, 81, 104, 113, 92,
	49, 64, 78, 87, 103, 121, 120, 101,
	72, 92, 95, 98, 112, 100, 103, 99,
}

var stdChroma = [64]int{
	17, 18, 24, 47, 99, 99, 99, 99,
	18, 21, 26, 66, 99, 99, 99, 99,
	24, 26, 56, 99, 99, 99, 99, 99,
	47, 66, 99, 99, 99, 99, 99, 99,
	99, 99, 99, 99, 99, 99, 99, 99,
	99, 99, 99, 99, 99, 99, 99, 99,
	99, 99, 99, 99, 99, 99, 99, 99,
	99, 99, 99, 99, 99, 99, 99, 99,
}

// ijgTable scales a standard table to an IJG quality, as libjpeg does.
func ijgTable(std *[64]int, quality int) jpegdct.QuantTable {
	scale := 200 - 2*quality
	if quality < 50 {
		scale = 5000 / quality
	}
	var t jpegdct.QuantTable
	for i, v := range std {
		t[i] = uint16(min(max((v*scale+50)/100, 1), 255))
	}
	return t
}

var steamLuma, steamChroma = ijgTable(&stdLuma, SteamQuality), ijgTable(&stdChroma, SteamQuality)

// IsSteamCarrier reports whether m has the form of a Steam avatar: 184x184,
// three components without subsampling, IJG quality-90 tables.
func IsSteamCarrier(m *jpegdct.Image) bool {
	if m.Width != SteamSide || m.Height != SteamSide || len(m.Components) != 3 {
		return false
	}
	for i := range m.Components {
		c := &m.Components[i]
		want := steamChroma
		if i == 0 {
			want = steamLuma
		}
		if c.H != 1 || c.V != 1 || c.Quant != want {
			return false
		}
	}
	return true
}

// cosTable[x][u] = C(u)/2 * cos((2x+1) u pi / 16), the 8-point DCT-II basis.
var cosTable = func() (t [8][8]float64) {
	for x := 0; x < 8; x++ {
		for u := 0; u < 8; u++ {
			c := 0.5
			if u == 0 {
				c = 0.5 / math.Sqrt2
			}
			t[x][u] = c * math.Cos(float64(2*x+1)*float64(u)*math.Pi/16)
		}
	}
	return
}()

// steamFromRGBA encodes a 184x184 image as Steam does: JFIF YCbCr, 4:4:4,
// quality 90. Every sample v is first mapped to margin + v*(255-2*margin)/255.
func steamFromRGBA(img *image.RGBA, margin int) *jpegdct.Image {
	const n, bw = SteamSide, SteamSide / 8
	var planes [3][]float64
	for i := range planes {
		planes[i] = make([]float64, n*n)
	}
	scale := float64(255-2*margin) / 255
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			o := img.PixOffset(img.Rect.Min.X+x, img.Rect.Min.Y+y)
			r := math.Round(float64(margin) + float64(img.Pix[o])*scale)
			g := math.Round(float64(margin) + float64(img.Pix[o+1])*scale)
			b := math.Round(float64(margin) + float64(img.Pix[o+2])*scale)
			// The encoder works on 8-bit YCbCr samples, like libjpeg.
			yy := math.Round(0.299*r + 0.587*g + 0.114*b)
			cb := math.Round(-0.168735892*r - 0.331264108*g + 0.5*b + 128)
			cr := math.Round(0.5*r - 0.418687589*g - 0.081312411*b + 128)
			i := y*n + x
			planes[0][i] = min(max(yy, 0), 255) - 128
			planes[1][i] = min(max(cb, 0), 255) - 128
			planes[2][i] = min(max(cr, 0), 255) - 128
		}
	}
	m := &jpegdct.Image{Width: n, Height: n, Components: make([]jpegdct.Component, 3)}
	for ci := range m.Components {
		c := &m.Components[ci]
		*c = jpegdct.Component{ID: uint8(ci + 1), H: 1, V: 1, BlocksW: bw, BlocksH: bw, Quant: steamChroma, Blocks: make([]jpegdct.Block, bw*bw)}
		if ci == 0 {
			c.Quant = steamLuma
		}
		var tmp [8][8]float64
		for by := 0; by < bw; by++ {
			for bx := 0; bx < bw; bx++ {
				// Rows, then columns.
				for y := 0; y < 8; y++ {
					row := planes[ci][(by*8+y)*n+bx*8:]
					for v := 0; v < 8; v++ {
						s := 0.0
						for x := 0; x < 8; x++ {
							s += row[x] * cosTable[x][v]
						}
						tmp[y][v] = s
					}
				}
				blk := &c.Blocks[by*bw+bx]
				for u := 0; u < 8; u++ {
					for v := 0; v < 8; v++ {
						s := 0.0
						for y := 0; y < 8; y++ {
							s += tmp[y][v] * cosTable[y][u]
						}
						blk[8*u+v] = int32(math.Round(s / float64(c.Quant[8*u+v])))
					}
				}
			}
		}
	}
	return m
}

// steamRGBA scales img to 184x184 (centre crop to a square first) and
// flattens transparency.
func steamRGBA(img image.Image) *image.RGBA {
	b := img.Bounds()
	if d := b.Dx() - b.Dy(); d > 0 {
		b.Min.X += d / 2
		b.Max.X = b.Min.X + b.Dy()
	} else if d < 0 {
		b.Min.Y += -d / 2
		b.Max.Y = b.Min.Y + b.Dx()
	}
	dst := image.NewRGBA(image.Rect(0, 0, SteamSide, SteamSide))
	if b.Dx() == SteamSide {
		draw.Draw(dst, dst.Bounds(), img, b.Min, draw.Src)
	} else {
		draw.CatmullRom.Scale(dst, dst.Bounds(), img, b, draw.Src, nil)
	}
	for i := 3; i < len(dst.Pix); i += 4 {
		dst.Pix[i] = 255
	}
	return dst
}

// PrepareSteam turns an image into a Steam avatar carrier: centre crop to a
// square, 184x184 (Catmull-Rom), pixel range mapped to
// [SteamMargin, 255-SteamMargin], quality 90, 4:4:4.
func PrepareSteam(img image.Image) *jpegdct.Image {
	return steamFromRGBA(steamRGBA(img), SteamMargin)
}

// SteamChannel simulates Steam storing an avatar: decode to RGB and encode
// again at 184x184, quality 90, 4:4:4. It is an approximation; on the real
// uploads of ADR-004 it predicted the number of corrected bytes closely.
func SteamChannel(m *jpegdct.Image) (*jpegdct.Image, error) {
	px, err := jpegdct.Pixels(m)
	if err != nil {
		return nil, err
	}
	return steamFromRGBA(steamRGBA(toRGB(px)), 0), nil
}

func steamKey(k keys) [32]byte {
	return sha256.Sum256(append(k.blocks[:], steamDomain...))
}

// steamPositions lists the coefficients that carry stream bits, as
// component<<28 | block<<6 | index, in the keyed order.
func steamPositions(m *jpegdct.Image, key [32]byte) []uint32 {
	var ids []uint32
	for ci := range m.Components {
		c := &m.Components[ci]
		for b := range c.Blocks {
			for i := 1; i < 64; i++ {
				if c.Quant[i] >= steamMinStep {
					ids = append(ids, uint32(ci)<<28|uint32(b)<<6|uint32(i))
				}
			}
		}
	}
	return cursors.ShuffleGroup(ids, key)
}

func steamCoef(m *jpegdct.Image, id uint32) *int32 {
	return &m.Components[id>>28].Blocks[(id>>6)&0x3fffff][id&63]
}

func steamCodewords(m *jpegdct.Image) int {
	n := 0
	for ci := range m.Components {
		for i := 1; i < 64; i++ {
			if m.Components[ci].Quant[i] >= steamMinStep {
				n += len(m.Components[ci].Blocks)
			}
		}
	}
	return n / 8 / rsN
}

// SteamCapacity is the largest payload, in bytes, that a Steam avatar
// carrier holds. It does not depend on the password or on the picture.
func SteamCapacity(m *jpegdct.Image) (int, error) {
	if !IsSteamCarrier(m) {
		return 0, ErrNotSteamCarrier
	}
	return steamCodewords(m)*steamK - Overhead, nil
}

// SteamInfo describes an EncodeSteam or DecodeSteam run.
type SteamInfo struct {
	Capacity  int // largest payload for the carrier, in bytes
	Codewords int // RS(255, 191) codewords written or read
	Changed   int // coefficients changed by +-1 (encode)
	Corrected int // bytes Reed-Solomon corrected (decode)
}

// EncodeSteam returns a copy of carrier, which must be a Steam avatar
// carrier (PrepareSteam), with payload hidden under pass.
func EncodeSteam(carrier *jpegdct.Image, payload, pass []byte) (*jpegdct.Image, SteamInfo, error) {
	capacity, err := SteamCapacity(carrier)
	if err != nil {
		return nil, SteamInfo{}, err
	}
	info := SteamInfo{Capacity: capacity}
	if len(payload) > capacity {
		return nil, info, &PayloadTooLargeError{len(payload), capacity}
	}
	k := deriveKeys(pass)
	salt := make([]byte, saltSize)
	if _, err := rand.Read(salt); err != nil {
		return nil, info, err
	}
	aead, err := k.gcm(salt)
	if err != nil {
		return nil, info, err
	}
	var hdr [4]byte
	binary.LittleEndian.PutUint32(hdr[:], uint32(len(payload))^k.lenMask)
	frame := append(append(hdr[:], salt...), aead.Seal(nil, make([]byte, aead.NonceSize()), payload, hdr[:])...)
	info.Codewords = (len(frame) + steamK - 1) / steamK
	pad := make([]byte, info.Codewords*steamK-len(frame))
	if _, err := rand.Read(pad); err != nil {
		return nil, info, err
	}
	frame = append(frame, pad...)
	rs := newRS(steamNsym)
	stream := make([]byte, 0, info.Codewords*rsN)
	for i := 0; i < info.Codewords; i++ {
		stream = append(stream, rs.encode(frame[i*steamK:(i+1)*steamK])...)
	}

	out := *carrier
	out.Components = make([]jpegdct.Component, len(carrier.Components))
	for i, c := range carrier.Components {
		c.Blocks = append([]jpegdct.Block(nil), c.Blocks...)
		out.Components[i] = c
	}
	pos := steamPositions(&out, steamKey(k))
	signs := make([]byte, (len(stream)*8+7)/8)
	if _, err := rand.Read(signs); err != nil {
		return nil, info, err
	}
	for i := 0; i < len(stream)*8; i++ {
		bit := int32(stream[i/8]>>(7-i%8)) & 1
		c := steamCoef(&out, pos[i])
		if *c&1 == bit {
			continue
		}
		info.Changed++
		switch {
		case *c > 0: // towards zero: the smaller change to the picture
			*c--
		case *c < 0:
			*c++
		default:
			*c = 1 - 2*int32(signs[i/8]>>(i%8)&1)
		}
	}
	return &out, info, nil
}

// DecodeSteam recovers the payload hidden in a Steam avatar by EncodeSteam.
func DecodeSteam(m *jpegdct.Image, pass []byte) ([]byte, SteamInfo, error) {
	capacity, err := SteamCapacity(m)
	if err != nil {
		return nil, SteamInfo{}, err
	}
	info := SteamInfo{Capacity: capacity}
	k := deriveKeys(pass)
	pos := steamPositions(m, steamKey(k))
	rs := newRS(steamNsym)
	codeword := func(i int) ([]byte, error) {
		cw := make([]byte, rsN)
		for j := 0; j < rsN*8; j++ {
			cw[j/8] |= byte(*steamCoef(m, pos[i*rsN*8+j])&1) << (7 - j%8)
		}
		n, err := rs.decode(cw, nil)
		if err != nil {
			return nil, ErrNothingFound
		}
		info.Corrected += n
		info.Codewords++
		return cw[:steamK], nil
	}
	frame, err := codeword(0)
	if err != nil {
		return nil, info, err
	}
	size := int(binary.LittleEndian.Uint32(frame) ^ k.lenMask)
	if size < 0 || size > capacity {
		return nil, info, ErrNothingFound
	}
	need := Overhead + size
	for i := 1; len(frame) < need; i++ {
		cw, err := codeword(i)
		if err != nil {
			return nil, info, err
		}
		frame = append(frame, cw...)
	}
	aead, err := k.gcm(frame[4 : 4+saltSize])
	if err != nil {
		return nil, info, err
	}
	payload, err := aead.Open(nil, make([]byte, aead.NonceSize()), frame[4+saltSize:need], frame[:4])
	if err != nil {
		return nil, info, fmt.Errorf("%w", ErrNothingFound)
	}
	return payload, info, nil
}
