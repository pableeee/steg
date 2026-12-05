package stegjpeg

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	_ "image/jpeg" // register the JPEG decoder for image.Decode
	_ "image/png"  // register the PNG decoder for image.Decode

	"github.com/pableeee/steg/jpegdct"
	"golang.org/x/image/draw"
)

// Carrier preparation parameters (not part of the format: the receiver
// never needs them).
const (
	MaxSide = 1280 // longest side after preparation, as WhatsApp's recipe
	Quality = 75   // IJG quality of the carrier and of the simulated channel
	// pixelMargin: prepare maps 0..255 to pixelMargin..255-pixelMargin so
	// that few MCUs clip (the iPhone re-encodes clipped blocks differently).
	pixelMargin = 8
)

// Prepare turns an image file (JPEG or PNG) into a carrier: EXIF orientation
// applied, longest side scaled down to MaxSide (Catmull-Rom), pixels mapped
// to 8..247, encoded at quality 75 with 4:2:0, then passed once through the
// simulated channel so the carrier is close to a fixed point of it.
func Prepare(data []byte) (*jpegdct.Image, error) {
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	return PrepareImage(applyOrientation(img, exifOrientation(data)))
}

// PrepareImage is Prepare for an already decoded, upright image.
func PrepareImage(img image.Image) (*jpegdct.Image, error) {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if s := max(w, h); s > MaxSide {
		w = max(1, (w*MaxSide+s/2)/s)
		h = max(1, (h*MaxSide+s/2)/s)
	}
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	if w == b.Dx() && h == b.Dy() {
		draw.Draw(dst, dst.Bounds(), img, b.Min, draw.Src)
	} else {
		draw.CatmullRom.Scale(dst, dst.Bounds(), img, b, draw.Src, nil)
	}
	var lut [256]uint8
	for v := range lut {
		lut[v] = uint8((pixelMargin*255 + v*(255-2*pixelMargin) + 127) / 255)
	}
	for i := 0; i < len(dst.Pix); i += 4 {
		dst.Pix[i] = lut[dst.Pix[i]]
		dst.Pix[i+1] = lut[dst.Pix[i+1]]
		dst.Pix[i+2] = lut[dst.Pix[i+2]]
		dst.Pix[i+3] = 255
	}
	m, err := jpegdct.FromImage(dst, Quality)
	if err != nil {
		return nil, err
	}
	return Channel(m)
}

// Channel simulates one pass through the messaging channel: decode to RGB
// pixels (clamped) and re-encode at quality 75, 4:2:0. Decoding follows
// libjpeg where it matters for a fixed point: "fancy" (triangle) chroma
// upsampling and libjpeg's YCbCr -> RGB rounding (image/jpeg's own
// conversion and nearest-neighbour upsampling make every pass change about
// 0.1-0.3% of the usable coefficients of a carrier that libjpeg, and the
// iPhone, leave nearly alone). It remains an approximation of the iPhone.
func Channel(m *jpegdct.Image) (*jpegdct.Image, error) {
	px, err := jpegdct.Pixels(m)
	if err != nil {
		return nil, err
	}
	return jpegdct.FromImage(toRGB(px), Quality)
}

// toRGB converts a decoded image to RGBA the way libjpeg does.
func toRGB(px image.Image) image.Image {
	yc, ok := px.(*image.YCbCr)
	if !ok {
		return px // gray: no conversion
	}
	b := yc.Rect
	w, h := b.Dx(), b.Dy()
	cb, cr := upsample(yc, yc.Cb), upsample(yc, yc.Cr)
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	clamp := func(v int) uint8 { return uint8(min(max(v, 0), 255)) }
	const half = 1 << 15
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			Y := int(yc.Y[(y)*yc.YStride+x])
			u, v := int(cb[y*w+x])-128, int(cr[y*w+x])-128
			r := Y + (91881*v+half)>>16
			g := Y + (-22554*u-46802*v+half)>>16
			bb := Y + (116130*u+half)>>16
			o := 4 * (y*w + x)
			dst.Pix[o], dst.Pix[o+1], dst.Pix[o+2], dst.Pix[o+3] = clamp(r), clamp(g), clamp(bb), 255
		}
	}
	return dst
}

// upsample returns a full-resolution plane of chroma plane c: libjpeg's
// h2v2 fancy upsampling for 4:2:0, nearest neighbour otherwise.
func upsample(yc *image.YCbCr, c []byte) []byte {
	b := yc.Rect
	w, h := b.Dx(), b.Dy()
	out := make([]byte, w*h)
	if yc.SubsampleRatio != image.YCbCrSubsampleRatio420 {
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				out[y*w+x] = c[yc.COffset(b.Min.X+x, b.Min.Y+y)]
			}
		}
		return out
	}
	cw, ch := (w+1)/2, (h+1)/2
	at := func(x, y int) int {
		x, y = min(max(x, 0), cw-1), min(max(y, 0), ch-1)
		return int(c[y*yc.CStride+x])
	}
	row := make([]int, cw)
	for y := 0; y < h; y++ {
		cy := y / 2
		ny := cy - 1 // upper output row of a pair blends with the row above
		if y%2 == 1 {
			ny = cy + 1
		}
		for x := 0; x < cw; x++ {
			row[x] = 3*at(x, cy) + at(x, ny)
		}
		for x := 0; x < w; x++ {
			cx := x / 2
			var v int
			switch {
			case cw == 1:
				v = (4*row[0] + 8) >> 4
			case x%2 == 0 && cx == 0:
				v = (4*row[0] + 8) >> 4
			case x%2 == 0:
				v = (3*row[cx] + row[cx-1] + 8) >> 4
			case cx == cw-1:
				v = (4*row[cx] + 7) >> 4
			default:
				v = (3*row[cx] + row[cx+1] + 7) >> 4
			}
			out[y*w+x] = byte(v)
		}
	}
	return out
}

// exifOrientation returns the EXIF orientation tag (1-8) of a JPEG file, or
// 1 when there is none or the data is not a JPEG. Minimal parser: walks the
// markers to APP1 "Exif\0\0" and reads IFD0's tag 0x0112.
func exifOrientation(data []byte) int {
	if len(data) < 4 || data[0] != 0xff || data[1] != 0xd8 {
		return 1
	}
	i := 2
	for i+4 <= len(data) {
		if data[i] != 0xff {
			return 1
		}
		marker := data[i+1]
		if marker == 0xff {
			i++
			continue
		}
		if marker == 0xda || marker == 0xd9 { // SOS / EOI: no EXIF before the image data
			return 1
		}
		n := int(data[i+2])<<8 | int(data[i+3])
		if n < 2 || i+2+n > len(data) {
			return 1
		}
		seg := data[i+4 : i+2+n]
		if marker == 0xe1 && len(seg) >= 6 && string(seg[:6]) == "Exif\x00\x00" {
			return tiffOrientation(seg[6:])
		}
		i += 2 + n
	}
	return 1
}

func tiffOrientation(t []byte) int {
	if len(t) < 8 {
		return 1
	}
	var bo binary.ByteOrder
	switch string(t[:2]) {
	case "II":
		bo = binary.LittleEndian
	case "MM":
		bo = binary.BigEndian
	default:
		return 1
	}
	off := int(bo.Uint32(t[4:8]))
	if off < 8 || off+2 > len(t) {
		return 1
	}
	n := int(bo.Uint16(t[off:]))
	for k := 0; k < n; k++ {
		e := off + 2 + 12*k
		if e+12 > len(t) {
			return 1
		}
		if bo.Uint16(t[e:]) == 0x0112 && bo.Uint16(t[e+2:]) == 3 { // SHORT
			if v := int(bo.Uint16(t[e+8:])); v >= 1 && v <= 8 {
				return v
			}
			return 1
		}
	}
	return 1
}

// applyOrientation returns img transformed so that it displays upright, per
// the EXIF orientation values 1-8.
func applyOrientation(img image.Image, o int) image.Image {
	if o <= 1 || o > 8 {
		return img
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	dw, dh := w, h
	if o >= 5 {
		dw, dh = h, w
	}
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			var dx, dy int
			switch o {
			case 2: // mirror horizontal
				dx, dy = w-1-x, y
			case 3: // rotate 180
				dx, dy = w-1-x, h-1-y
			case 4: // mirror vertical
				dx, dy = x, h-1-y
			case 5: // transpose
				dx, dy = y, x
			case 6: // rotate 90 CW
				dx, dy = h-1-y, x
			case 7: // transverse
				dx, dy = h-1-y, w-1-x
			case 8: // rotate 90 CCW
				dx, dy = y, w-1-x
			}
			dst.Set(dx, dy, color.RGBAModel.Convert(img.At(b.Min.X+x, b.Min.Y+y)))
		}
	}
	return dst
}
