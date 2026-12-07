package stegjpeg

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"math/rand"
	"testing"

	"github.com/pableeee/steg/jpegdct"
)

// steamTestImage is a picture with texture, flat areas and areas at pure
// black, white and saturated colours, which is what makes an unmapped
// carrier clip.
func steamTestImage(w, h int, seed int64) *image.RGBA {
	r := rand.New(rand.NewSource(seed))
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			var c color.RGBA
			switch {
			case x < w/5:
				c = color.RGBA{0, 0, 0, 255}
			case x > 4*w/5:
				c = color.RGBA{255, 255, 255, 255}
			case y < h/6:
				c = color.RGBA{255, 0, 0, 255}
			case y > 5*h/6:
				c = color.RGBA{0, 0, 255, 255}
			default:
				base := 40 + (x*150)/w + (y*40)/h
				n := r.Intn(60) - 30
				c = color.RGBA{uint8(base + n), uint8(base/2 + 60 + n/2), uint8(220 - base/2 + n), 255}
			}
			img.SetRGBA(x, y, c)
		}
	}
	return img
}

func steamPayload(n int, seed int64) []byte {
	b := make([]byte, n)
	rand.New(rand.NewSource(seed)).Read(b)
	return b
}

// reencode writes m and reads it back, as a file would be.
func reencode(t *testing.T, m *jpegdct.Image) *jpegdct.Image {
	t.Helper()
	var buf bytes.Buffer
	if err := jpegdct.Encode(&buf, m, nil); err != nil {
		t.Fatal(err)
	}
	out, err := jpegdct.Decode(&buf)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestSteamCarrier(t *testing.T) {
	m := PrepareSteam(steamTestImage(300, 200, 1))
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	if !IsSteamCarrier(m) {
		t.Fatal("PrepareSteam did not make a Steam carrier")
	}
	// The tables are those of a real Steam avatar (IJG quality 90).
	if got := steamLuma[:6]; !slicesEqual(got, []uint16{3, 2, 2, 3, 5, 8}) {
		t.Fatalf("luma table starts %v", got)
	}
	if got := steamChroma[:6]; !slicesEqual(got, []uint16{3, 4, 5, 9, 20, 20}) {
		t.Fatalf("chroma table starts %v", got)
	}
	if !IsSteamCarrier(reencode(t, m)) {
		t.Fatal("carrier is not recognised after a file round trip")
	}
	c, err := SteamCapacity(m)
	if err != nil || c != 34*steamK-Overhead {
		t.Fatalf("capacity %d, %v", c, err)
	}
	// The mapping moves black to SteamMargin and white to 255-SteamMargin.
	for _, v := range []uint8{0, 255} {
		flat := image.NewRGBA(image.Rect(0, 0, 184, 184))
		for i := range flat.Pix {
			flat.Pix[i] = v
		}
		px, err := jpegdct.Pixels(PrepareSteam(flat))
		if err != nil {
			t.Fatal(err)
		}
		want := SteamMargin
		if v == 255 {
			want = 255 - SteamMargin
		}
		for i, got := range toRGB(px).(*image.RGBA).Pix {
			if i%4 != 3 && (int(got) < want-1 || int(got) > want+1) {
				t.Fatalf("flat %d: sample %d, want about %d", v, got, want)
			}
		}
	}

	wa, err := PrepareImage(steamTestImage(300, 200, 1))
	if err != nil {
		t.Fatal(err)
	}
	if IsSteamCarrier(wa) {
		t.Fatal("a WhatsApp carrier passes for a Steam one")
	}
	if _, _, err := EncodeSteam(wa, []byte("x"), []byte("pw")); !errors.Is(err, ErrNotSteamCarrier) {
		t.Fatalf("EncodeSteam on a WhatsApp carrier: %v", err)
	}
}

func slicesEqual(a, b []uint16) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestSteamRoundTrip(t *testing.T) {
	// The harsh picture (hard edges, saturated colours) for the sizes this
	// mode is meant for; a full carrier only on a mild one, since at full
	// load saturated areas still clip despite the mapping.
	harsh := PrepareSteam(steamTestImage(184, 184, 2))
	mild := image.NewRGBA(image.Rect(0, 0, 184, 184))
	rng := rand.New(rand.NewSource(5))
	for y := 0; y < 184; y++ {
		for x := 0; x < 184; x++ {
			n := rng.Intn(40)
			mild.SetRGBA(x, y, color.RGBA{uint8(60 + x/2 + n), uint8(90 + y/3 + n), uint8(150 - x/3 + n), 255})
		}
	}
	capacity, _ := SteamCapacity(harsh)
	pass := []byte("steam pass")
	for _, size := range []int{0, 1, steamK - Overhead, steamK - Overhead + 1, 2550, capacity} {
		carrier := harsh
		if size == capacity {
			carrier = PrepareSteam(mild)
		}
		payload := steamPayload(size, int64(size))
		stego, info, err := EncodeSteam(carrier, payload, pass)
		if err != nil {
			t.Fatalf("size %d: encode: %v", size, err)
		}
		if want := (size + Overhead + steamK - 1) / steamK; info.Codewords != want {
			t.Fatalf("size %d: %d codewords, want %d", size, info.Codewords, want)
		}
		// As written, after a file round trip, and after two passes of the channel.
		got, dinfo, err := DecodeSteam(reencode(t, stego), pass)
		if err != nil || !bytes.Equal(got, payload) {
			t.Fatalf("size %d: decode: %v", size, err)
		}
		if dinfo.Corrected != 0 || dinfo.Codewords != info.Codewords {
			t.Fatalf("size %d: clean decode info %+v", size, dinfo)
		}
		ch := stego
		for pass2 := 1; pass2 <= 2; pass2++ {
			if ch, err = SteamChannel(ch); err != nil {
				t.Fatal(err)
			}
			got, dinfo, err = DecodeSteam(ch, pass)
			if err != nil || !bytes.Equal(got, payload) {
				t.Fatalf("size %d: decode after %d channel passes: %v (%+v)", size, pass2, err, dinfo)
			}
			if dinfo.Corrected > info.Codewords*steamNsym/4 {
				t.Errorf("size %d, pass %d: %d bytes corrected in %d codewords: less than half the margin left",
					size, pass2, dinfo.Corrected, info.Codewords)
			}
		}
	}
}

func TestSteamRejects(t *testing.T) {
	carrier := PrepareSteam(steamTestImage(184, 184, 3))
	capacity, _ := SteamCapacity(carrier)
	var tooLarge *PayloadTooLargeError
	if _, _, err := EncodeSteam(carrier, make([]byte, capacity+1), []byte("pw")); !errors.As(err, &tooLarge) || tooLarge.Capacity != capacity {
		t.Fatalf("oversized payload: %v", err)
	}
	stego, _, err := EncodeSteam(carrier, []byte("hello"), []byte("pw"))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := DecodeSteam(stego, []byte("other")); !errors.Is(err, ErrNothingFound) {
		t.Fatalf("wrong password: %v", err)
	}
	if _, _, err := DecodeSteam(carrier, []byte("pw")); !errors.Is(err, ErrNothingFound) {
		t.Fatalf("empty carrier: %v", err)
	}
	// The carrier is not modified, and two encodes differ (random salt).
	again, _, _ := EncodeSteam(carrier, []byte("hello"), []byte("pw"))
	same := true
	for ci := range stego.Components {
		for b := range stego.Components[ci].Blocks {
			if stego.Components[ci].Blocks[b] != again.Components[ci].Blocks[b] {
				same = false
			}
		}
	}
	if same {
		t.Fatal("two encodes of the same payload are identical")
	}
	if !IsSteamCarrier(stego) {
		t.Fatal("the stego image is not a Steam carrier")
	}
}

// Without the pixel-range mapping the same picture loses far more bytes in
// the channel: this is what the mapping is for.
func TestSteamMappingMatters(t *testing.T) {
	img := steamRGBA(steamTestImage(184, 184, 4))
	payload := steamPayload(4000, 9)
	pass := []byte("pw")
	damaged := func(margin int) int {
		stego, info, err := EncodeSteam(steamFromRGBA(img, margin), payload, pass)
		if err != nil {
			t.Fatal(err)
		}
		ch, err := SteamChannel(stego)
		if err != nil {
			t.Fatal(err)
		}
		k := deriveKeys(pass)
		pa, pb := steamPositions(stego, steamKey(k)), steamPositions(ch, steamKey(k))
		n := 0
		for i := 0; i < info.Codewords*rsN; i++ {
			for j := 0; j < 8; j++ {
				if (*steamCoef(stego, pa[i*8+j])^*steamCoef(ch, pb[i*8+j]))&1 != 0 {
					n++
					break
				}
			}
		}
		return n
	}
	mapped, raw := damaged(SteamMargin), damaged(0)
	t.Logf("stream bytes damaged by one pass: %d mapped, %d unmapped", mapped, raw)
	if mapped*4 > raw {
		t.Fatalf("mapping does not help: %d mapped against %d unmapped", mapped, raw)
	}
}
