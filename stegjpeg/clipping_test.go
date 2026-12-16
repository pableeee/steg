package stegjpeg

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/pableeee/steg/jpegdct"
)

// TestClippingCarriers runs on prepared carriers near the clipping limit:
// set STEGJPEG_CLIP_COVERS to a glob (for instance the BOSSbase covers on
// which the prototype's encoder refused a 1-byte payload). On such carriers every
// payload writes a whole codeword, and the blocks its changes leave clipping
// can take every configuration away. Encode must then say so (ErrClipping),
// not claim the payload is too large; and a
// carrier Capacity calls usable must take a 1-byte payload under most
// passwords. Skipped when the variable is unset.
func TestClippingCarriers(t *testing.T) {
	glob := os.Getenv("STEGJPEG_CLIP_COVERS")
	if glob == "" {
		t.Skip("STEGJPEG_CLIP_COVERS not set")
	}
	files, err := filepath.Glob(glob)
	if err != nil || len(files) == 0 {
		t.Fatalf("no files match %q", glob)
	}
	for _, path := range files {
		t.Run(filepath.Base(path), func(t *testing.T) {
			f, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			m, err := jpegdct.Decode(f)
			f.Close()
			if err != nil {
				t.Fatal(err)
			}
			c, err := Capacity(m)
			if err != nil {
				t.Fatal(err)
			}
			const tries = 3
			ok := 0
			for i := range tries {
				_, _, err := Encode(m, []byte("x"), []byte(fmt.Sprint("clip ", i)))
				switch {
				case err == nil:
					ok++
				case errors.Is(err, ErrClipping), errors.Is(err, ErrTooSmooth):
					// ErrTooSmooth: under this password's block order no
					// configuration qualifies even before any change.
				default:
					t.Errorf("1-byte payload: got %v, want nil, ErrClipping or ErrTooSmooth", err)
				}
			}
			t.Logf("capacity %d, 1-byte encodes %d/%d", c, ok, tries)
			if c > 0 && ok < 2 {
				t.Errorf("capacity %d but only %d/%d 1-byte encodes settled", c, ok, tries)
			}
		})
	}
}
