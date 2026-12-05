package jpegdct

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// testImage returns a w x h RGBA image with gradients, edges and noise, so
// that every coefficient band is populated.
func testImage(w, h int, seed uint64) *image.RGBA {
	r := rand.New(rand.NewPCG(seed, 1))
	m := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			v := uint8((x*255)/max(w, 1) + r.IntN(40))
			g := uint8((y*255)/max(h, 1) ^ (x * 7))
			b := uint8(128)
			if (x/5+y/7)%2 == 0 {
				b = uint8(r.IntN(256))
			}
			m.Set(x, y, color.RGBA{v, g, b, 255})
		}
	}
	return m
}

func grayImage(w, h int, seed uint64) *image.Gray {
	rgba := testImage(w, h, seed)
	m := image.NewGray(rgba.Bounds())
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			m.Set(x, y, rgba.At(x, y))
		}
	}
	return m
}

func stdEncode(t *testing.T, m image.Image, q int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, m, &jpeg.Options{Quality: q}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func equalImages(t *testing.T, a, b *Image) {
	t.Helper()
	if a.Width != b.Width || a.Height != b.Height || len(a.Components) != len(b.Components) {
		t.Fatalf("geometry differs: %dx%d/%d vs %dx%d/%d", a.Width, a.Height, len(a.Components),
			b.Width, b.Height, len(b.Components))
	}
	for i := range a.Components {
		ca, cb := &a.Components[i], &b.Components[i]
		if ca.ID != cb.ID || ca.H != cb.H || ca.V != cb.V || ca.BlocksW != cb.BlocksW || ca.BlocksH != cb.BlocksH {
			t.Fatalf("component %d header differs: %+v vs %+v", i,
				[]int{int(ca.ID), ca.H, ca.V, ca.BlocksW, ca.BlocksH}, []int{int(cb.ID), cb.H, cb.V, cb.BlocksW, cb.BlocksH})
		}
		if ca.Quant != cb.Quant {
			t.Fatalf("component %d quantization table differs", i)
		}
		for k := range ca.Blocks {
			if ca.Blocks[k] != cb.Blocks[k] {
				t.Fatalf("component %d block %d differs:\n%v\n%v", i, k, ca.Blocks[k], cb.Blocks[k])
			}
		}
	}
}

func roundTrip(t *testing.T, m *Image, o *Options) (*Image, []byte) {
	t.Helper()
	var buf bytes.Buffer
	if err := Encode(&buf, m, o); err != nil {
		t.Fatal(err)
	}
	data := buf.Bytes()
	m2, err := Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	equalImages(t, m, m2)
	return m2, data
}

// TestRoundTrip: Decode -> Encode -> Decode keeps every coefficient and
// table, for files made by image/jpeg at several qualities and sizes that are
// not multiples of the MCU, color and gray.
func TestRoundTrip(t *testing.T) {
	sizes := [][2]int{{1, 1}, {7, 9}, {8, 8}, {16, 16}, {17, 33}, {100, 75}, {853, 64}, {31, 250}}
	for _, q := range []int{10, 50, 75, 90, 100} {
		for _, sz := range sizes {
			for _, gray := range []bool{false, true} {
				var src image.Image = testImage(sz[0], sz[1], uint64(q))
				if gray {
					src = grayImage(sz[0], sz[1], uint64(q))
				}
				data := stdEncode(t, src, q)
				m, err := Decode(bytes.NewReader(data))
				if err != nil {
					t.Fatalf("q%d %v gray=%v: %v", q, sz, gray, err)
				}
				for _, opt := range []*Options{nil, {OptimizeHuffman: true}} {
					_, out := roundTrip(t, m, opt)
					// The re-encoded file decodes to the same pixels as the
					// original with image/jpeg (same coefficients, same IDCT).
					p1, err := jpeg.Decode(bytes.NewReader(data))
					if err != nil {
						t.Fatal(err)
					}
					p2, err := jpeg.Decode(bytes.NewReader(out))
					if err != nil {
						t.Fatalf("image/jpeg cannot read our output: %v", err)
					}
					if !samePixels(p1, p2) {
						t.Fatalf("q%d %v gray=%v: pixels differ after re-encode", q, sz, gray)
					}
				}
			}
		}
	}
}

func samePixels(a, b image.Image) bool {
	if a.Bounds() != b.Bounds() {
		return false
	}
	r := a.Bounds()
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			r1, g1, b1, _ := a.At(x, y).RGBA()
			r2, g2, b2, _ := b.At(x, y).RGBA()
			if r1 != r2 || g1 != g2 || b1 != b2 {
				return false
			}
		}
	}
	return true
}

// TestEditedCoefficients: arbitrary in-range changes survive, including
// values the original image never had, and 16-bit quantization tables.
func TestEditedCoefficients(t *testing.T) {
	m, err := FromImage(testImage(70, 45, 3), 75)
	if err != nil {
		t.Fatal(err)
	}
	r := rand.New(rand.NewPCG(7, 7))
	for ci := range m.Components {
		c := &m.Components[ci]
		for bi := range c.Blocks {
			for k := 1; k < 64; k++ {
				if r.IntN(10) == 0 {
					c.Blocks[bi][k] = int32(r.IntN(2047) - 1023)
				}
			}
		}
	}
	m.Components[0].Blocks[0][63] = 1023
	m.Components[0].Blocks[1][1] = -1023
	roundTrip(t, m, nil)
	roundTrip(t, m, &Options{OptimizeHuffman: true})

	m.Components[1].Quant[5] = 300 // forces 16-bit DQT and SOF1
	_, data := roundTrip(t, m, nil)
	if !bytes.Contains(data, []byte{0xff, sof1Marker}) {
		t.Fatal("expected an SOF1 frame for a 16-bit table")
	}

	m.Components[0].Blocks[0][3] = 1024
	if err := Encode(&bytes.Buffer{}, m, nil); err == nil {
		t.Fatal("expected an error for an out-of-range AC coefficient")
	}
}

// TestSamplingLayouts covers 4:4:4, 4:2:2 and a non-interleaved encode
// (sum of H*V > 10 forces one scan per component).
func TestSamplingLayouts(t *testing.T) {
	base, err := FromImage(testImage(45, 37, 9), 80)
	if err != nil {
		t.Fatal(err)
	}
	for _, hv := range [][3][2]int{
		{{1, 1}, {1, 1}, {1, 1}},
		{{2, 1}, {1, 1}, {1, 1}},
		{{1, 2}, {1, 1}, {1, 1}},
		{{4, 2}, {1, 1}, {1, 1}},
		{{4, 4}, {1, 1}, {1, 1}}, // 18 > 10: separate scans
		{{2, 2}, {2, 2}, {1, 1}},
	} {
		m := &Image{Width: base.Width, Height: base.Height}
		hmax, vmax := 1, 1
		for _, f := range hv {
			hmax, vmax = max(hmax, f[0]), max(vmax, f[1])
		}
		r := rand.New(rand.NewPCG(uint64(hv[0][0]), uint64(hv[0][1])))
		for ci, f := range hv {
			c := Component{ID: uint8(ci + 1), H: f[0], V: f[1], Quant: base.Components[min(ci, 1)].Quant}
			c.BlocksW = (m.Width*c.H + 8*hmax - 1) / (8 * hmax)
			c.BlocksH = (m.Height*c.V + 8*vmax - 1) / (8 * vmax)
			c.Blocks = make([]Block, c.BlocksW*c.BlocksH)
			for bi := range c.Blocks {
				for k := range c.Blocks[bi] {
					if r.IntN(3) == 0 {
						c.Blocks[bi][k] = int32(r.IntN(41) - 20)
					}
				}
			}
			m.Components = append(m.Components, c)
		}
		roundTrip(t, m, nil)
		roundTrip(t, m, &Options{OptimizeHuffman: true})
	}
}

// readDump reads the dump format of testdata/crosscheck.py.
func readDump(t *testing.T, path string) *Image {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	vals := make([]int32, len(raw)/4)
	if err := binary.Read(bytes.NewReader(raw), binary.LittleEndian, vals); err != nil {
		t.Fatal(err)
	}
	take := func(n int) []int32 { v := vals[:n]; vals = vals[n:]; return v }
	m := &Image{}
	n := int(take(1)[0])
	for range n {
		hw := take(2)
		c := Component{BlocksH: int(hw[0]), BlocksW: int(hw[1])}
		c.Blocks = make([]Block, c.BlocksW*c.BlocksH)
		for i := range c.Blocks {
			copy(c.Blocks[i][:], take(64))
		}
		for i, q := range take(64) {
			c.Quant[i] = uint16(q)
		}
		m.Components = append(m.Components, c)
	}
	return m
}

// TestGoldenFixtures compares Decode with libjpeg's coefficients (read by
// python jpeglib, see testdata/make_fixtures.py) for small synthetic
// progressive files, some with restart intervals, and round-trips them.
func TestGoldenFixtures(t *testing.T) {
	files, err := filepath.Glob("testdata/*.jpg")
	if err != nil || len(files) == 0 {
		t.Fatalf("no fixtures: %v", err)
	}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		m, err := Decode(bytes.NewReader(data))
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		if !m.Progressive {
			t.Fatalf("%s: not progressive", f)
		}
		want := readDump(t, strings.TrimSuffix(f, ".jpg")+".coef")
		if len(want.Components) != len(m.Components) {
			t.Fatalf("%s: %d components, want %d", f, len(m.Components), len(want.Components))
		}
		for i := range m.Components {
			got, w := &m.Components[i], &want.Components[i]
			if got.BlocksW != w.BlocksW || got.BlocksH != w.BlocksH {
				t.Fatalf("%s comp %d: %dx%d blocks, want %dx%d", f, i, got.BlocksW, got.BlocksH, w.BlocksW, w.BlocksH)
			}
			if got.Quant != w.Quant {
				t.Fatalf("%s comp %d: quantization table differs", f, i)
			}
			for k := range got.Blocks {
				if got.Blocks[k] != w.Blocks[k] {
					t.Fatalf("%s comp %d block %d:\n got %v\nwant %v", f, i, k, got.Blocks[k], w.Blocks[k])
				}
			}
		}
		roundTrip(t, m, nil)
		roundTrip(t, m, &Options{OptimizeHuffman: true})
	}
}

// TestRejects checks the explicit errors for unsupported frames.
func TestRejects(t *testing.T) {
	data := stdEncode(t, testImage(16, 16, 1), 75)
	for _, tc := range []struct {
		marker byte
		want   string
	}{
		{0xc9, "arithmetic"},
		{0xc3, "lossless"},
	} {
		bad := bytes.Replace(data, []byte{0xff, sof0Marker}, []byte{0xff, tc.marker}, 1)
		_, err := Decode(bytes.NewReader(bad))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("SOF %#x: got %v, want %q", tc.marker, err, tc.want)
		}
	}
	// 12-bit precision.
	i := bytes.Index(data, []byte{0xff, sof0Marker})
	bad := append([]byte(nil), data...)
	bad[i+4] = 12
	if _, err := Decode(bytes.NewReader(bad)); err == nil || !strings.Contains(err.Error(), "precision") {
		t.Errorf("12-bit: got %v", err)
	}
	if _, err := Decode(bytes.NewReader(data[:len(data)/2])); err == nil {
		t.Error("truncated file decoded without error")
	}
}

// writeDump writes m in the format testdata/crosscheck.py reads.
func writeDump(path string, m *Image) error {
	var buf bytes.Buffer
	put := func(v int32) { _ = binary.Write(&buf, binary.LittleEndian, v) }
	put(int32(len(m.Components)))
	for _, c := range m.Components {
		put(int32(c.BlocksH))
		put(int32(c.BlocksW))
		for _, b := range c.Blocks {
			for _, v := range b {
				put(v)
			}
		}
		for _, q := range c.Quant {
			put(int32(q))
		}
	}
	return os.WriteFile(path, buf.Bytes(), 0o644)
}

// TestCrossCheckJpeglib compares Decode with libjpeg (python jpeglib) on the
// files listed in JPEGDCT_FILES (separated by the OS path list separator;
// globs allowed), and checks that our re-encode of each is read by jpeglib
// with the same coefficients and by PIL. Skipped when JPEGDCT_FILES is unset
// or python3 with jpeglib is missing, so plain `go test` needs no Python.
func TestCrossCheckJpeglib(t *testing.T) {
	list := os.Getenv("JPEGDCT_FILES")
	if list == "" {
		t.Skip("JPEGDCT_FILES not set")
	}
	if err := exec.Command("python3", "-c", "import jpeglib, PIL").Run(); err != nil {
		t.Skip("python3 with jpeglib and PIL not available")
	}
	script, err := filepath.Abs("testdata/crosscheck.py")
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	for _, pat := range filepath.SplitList(list) {
		matches, err := filepath.Glob(pat)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, matches...)
	}
	dir := t.TempDir()
	check := func(jpegPath string, m *Image) {
		dump := filepath.Join(dir, "dump.bin")
		if err := writeDump(dump, m); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("python3", script, jpegPath, dump)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		last := lines[len(lines)-1]
		if err != nil {
			t.Errorf("%s", last)
			return
		}
		t.Log(last)
	}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		m, err := Decode(bytes.NewReader(data))
		if err != nil {
			t.Errorf("%s: %v", f, err)
			continue
		}
		t.Logf("%s: %dx%d progressive=%v restart=%d", filepath.Base(f), m.Width, m.Height, m.Progressive, m.RestartInterval)
		check(f, m)

		for _, opt := range []*Options{nil, {OptimizeHuffman: true}} {
			var buf bytes.Buffer
			if err := Encode(&buf, m, opt); err != nil {
				t.Fatal(err)
			}
			out := filepath.Join(dir, "reencoded.jpg")
			if err := os.WriteFile(out, buf.Bytes(), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := jpeg.Decode(bytes.NewReader(buf.Bytes())); err != nil {
				t.Errorf("%s: image/jpeg cannot read the re-encode: %v", f, err)
			}
			check(out, m)
		}
	}
}
