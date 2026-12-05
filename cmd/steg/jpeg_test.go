package main

import (
	"bytes"
	"image"
	"image/color"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// texturedRGBA is a w×h carrier with gradients and mild noise, a stand-in
// for a photo (pure noise would clip and be skipped).
func texturedRGBA(w, h int, seed int64) *image.RGBA {
	r := rand.New(rand.NewSource(seed))
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			base := 60 + (x*120)/w + (y*60)/h
			if ((x/23)+(y/17))%2 == 0 {
				base += 30
			}
			n := r.Intn(50) - 25
			img.Set(x, y, color.RGBA{uint8(base + n), uint8(base/2 + 40 + n/2), uint8(200 - base/2 + n), 255})
		}
	}
	return img
}

func TestJPEGChannelCLI(t *testing.T) {
	dir := t.TempDir()
	carrier := filepath.Join(dir, "photo.png")
	writeCarrier(t, carrier, texturedRGBA(480, 360, 1))
	msg, payload := writePayload(t, dir, 300, 1)
	out := filepath.Join(dir, "out.jpg")

	if _, err := executeCLI(t, "encode", "--channel", "whatsapp", "-i", carrier, "-f", msg, "-o", out, "-p", testPass); err != nil {
		t.Fatalf("encode: %v", err)
	}
	got := filepath.Join(dir, "got.bin")
	if _, err := executeCLI(t, "decode", "-i", out, "-o", got, "-p", testPass); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if b, _ := os.ReadFile(got); !bytes.Equal(b, payload) {
		t.Fatal("decoded payload differs")
	}

	// The written JPEG is a carrier too: --prepared re-uses it as is.
	out2 := filepath.Join(dir, "out2.jpg")
	if _, err := executeCLI(t, "encode", "--channel", "whatsapp", "--prepared", "-i", out, "-f", msg, "-o", out2, "-p", "other"); err != nil {
		t.Fatalf("encode --prepared: %v", err)
	}

	// Wrong password: error, no output file.
	bad := filepath.Join(dir, "bad.bin")
	if _, err := executeCLI(t, "decode", "-i", out, "-o", bad, "-p", "wrong"); err == nil {
		t.Fatal("wrong password decoded")
	}
	if _, err := os.Stat(bad); err == nil {
		t.Fatal("wrong password left an output file")
	}

	// capacity on a JPEG input.
	if _, err := executeCLI(t, "capacity", "-i", out); err != nil {
		t.Fatalf("capacity: %v", err)
	}
	assertOnlyFiles(t, dir, "photo.png", "payload.bin", "out.jpg", "got.bin", "out2.jpg")
}

func TestJPEGChannelRejects(t *testing.T) {
	dir := t.TempDir()
	carrier := filepath.Join(dir, "photo.png")
	writeCarrier(t, carrier, texturedRGBA(256, 192, 2))
	msg, _ := writePayload(t, dir, 100, 2)
	big := filepath.Join(dir, "big.bin")
	if err := os.WriteFile(big, make([]byte, 50000), 0600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"encode", "--channel", "whatsapp", "-i", carrier, "-f", msg, "-o", filepath.Join(dir, "o.png")}, ".jpg or .jpeg"},
		{[]string{"encode", "--channel", "telegram", "-i", carrier, "-f", msg, "-o", filepath.Join(dir, "o.jpg")}, "unknown --channel"},
		{[]string{"encode", "--channel", "whatsapp", "--deniable", "-i", carrier, "-f", msg, "-o", filepath.Join(dir, "o.jpg")}, "--deniable is not supported"},
		{[]string{"encode", "--channel", "whatsapp", "-b", "2", "-i", carrier, "-f", msg, "-o", filepath.Join(dir, "o.jpg")}, "--bits-per-channel is not supported"},
		{[]string{"encode", "--prepared", "-i", carrier, "-f", msg, "-o", filepath.Join(dir, "o.png")}, "--prepared only applies"},
		{[]string{"encode", "--channel", "whatsapp", "--prepared", "-i", carrier, "-f", msg, "-o", filepath.Join(dir, "o.jpg")}, "needs a JPEG input"},
		{[]string{"encode", "--channel", "whatsapp", "-i", carrier, "-f", big, "-o", filepath.Join(dir, "o.jpg")}, "does not fit"},
	}
	for _, tc := range cases {
		t.Run(tc.want, func(t *testing.T) { // executeCLI resets the flags when the subtest ends
			_, err := executeCLI(t, append(tc.args, "-p", testPass)...)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("%v: got %v, want %q", tc.args, err, tc.want)
			}
		})
	}
	assertOnlyFiles(t, dir, "photo.png", "payload.bin", "big.bin")
}
