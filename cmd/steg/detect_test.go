package main

import (
	"image"
	"image/color"
	"image/draw"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// detectOutput runs `steg detect -i path` and returns what it printed to
// standard output.
func detectOutput(t *testing.T, path string) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = w
	done := make(chan string)
	go func() {
		b, _ := io.ReadAll(r)
		done <- string(b)
	}()
	_, runErr := executeCLI(t, "detect", "-i", path)
	os.Stdout = stdout
	w.Close()
	out := <-done
	r.Close()
	if runErr != nil {
		t.Fatalf("detect: %v", runErr)
	}
	return out
}

func uniformCarrier(w, h int, c color.RGBA) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(img, img.Bounds(), image.NewUniform(c), image.Point{}, draw.Src)
	return img
}

// TestDetectInconclusive: on a constant black image 1 pixel wide neither test
// can run. Every line must say so and the verdict must not read as clean,
// before and after an encode.
func TestDetectInconclusive(t *testing.T) {
	dir := t.TempDir()
	cover := filepath.Join(dir, "cover.png")
	writeCarrier(t, cover, uniformCarrier(1, 512, color.RGBA{A: 255}))
	msg, _ := writePayload(t, dir, 2, 1)
	stego := filepath.Join(dir, "stego.png")
	if err := encodeFile(t, cover, msg, stego, false, 1, 3); err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{cover, stego} {
		t.Run(filepath.Base(path), func(t *testing.T) {
			out := detectOutput(t, path)
			if n := strings.Count(out, "[N/A]"); n != 6 {
				t.Errorf("%d N/A lines, want 6", n)
			}
			if !strings.Contains(out, "Verdict: INCONCLUSIVE (0 of 6 tests applicable)") {
				t.Errorf("verdict line missing")
			}
			for _, bad := range []string{"CLEAN", "[NO_ALERT]", "[SUSPICIOUS]", "Verdict: NO_ALERT"} {
				if strings.Contains(out, bad) {
					t.Errorf("output contains %q", bad)
				}
			}
			if t.Failed() {
				t.Logf("output:\n%s", out)
			}
		})
	}
}

// TestDetectLabels: per-test labels and the verdict count only the tests that
// ran, and the limits of the two tests are printed with the verdict.
func TestDetectLabels(t *testing.T) {
	dir := t.TempDir()

	// Constant channels: chi-square has one value pair, RS runs.
	flat := filepath.Join(dir, "flat.png")
	writeCarrier(t, flat, uniformCarrier(64, 64, color.RGBA{R: 90, G: 90, B: 90, A: 255}))
	out := detectOutput(t, flat)
	for _, want := range []string{
		"too few distinct values to test  [N/A]",
		"Verdict: NO_ALERT (3 of 6 tests applicable)",
		"do not see LSB matching",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("flat: output lacks %q", want)
		}
	}
	if n := strings.Count(out, "[N/A]"); n != 3 {
		t.Errorf("flat: %d N/A lines, want 3", n)
	}
	if n := strings.Count(out, "[NO_ALERT]"); n != 3 {
		t.Errorf("flat: %d NO_ALERT lines, want 3", n)
	}
	if strings.Contains(out, "CLEAN") {
		t.Errorf("flat: output still says CLEAN")
	}
	if t.Failed() {
		t.Logf("output:\n%s", out)
	}

	// A textured carrier: all six tests run.
	noisy := filepath.Join(dir, "noisy.png")
	writeCarrier(t, noisy, noisyNRGBA(64, 64, 1))
	out = detectOutput(t, noisy)
	if !strings.Contains(out, "(6 of 6 tests applicable)") || strings.Contains(out, "[N/A]") {
		t.Errorf("noisy: want six applicable tests; output:\n%s", out)
	}
}

// TestDetectEmptyImage: a BMP header that declares a 0×0 image decodes to an
// image with no pixels; detect must report it, not crash.
func TestDetectEmptyImage(t *testing.T) {
	hdr := make([]byte, 54)
	copy(hdr, "BM")
	hdr[2] = 54  // file size
	hdr[10] = 54 // pixel data offset
	hdr[14] = 40 // BITMAPINFOHEADER
	hdr[26] = 1  // planes
	hdr[28] = 24 // bits per pixel
	path := filepath.Join(t.TempDir(), "empty.bmp")
	if err := os.WriteFile(path, hdr, 0o600); err != nil {
		t.Fatal(err)
	}
	if img, err := decodeImage(path); err != nil || !img.Bounds().Empty() {
		t.Skipf("decoder does not accept the empty image (err=%v)", err)
	}
	out := detectOutput(t, path)
	if !strings.Contains(out, "Verdict: INCONCLUSIVE (0 of 6 tests applicable)") {
		t.Errorf("output:\n%s", out)
	}
}
