package steg_test

import (
	"bytes"
	"image"
	"testing"

	"github.com/pableeee/steg/steg"
	"github.com/stretchr/testify/require"
)

// newTestImage creates a 1000x1000 RGBA image with ~375 KB capacity (3 bits/pixel).
func newTestImage() *image.RGBA {
	return image.NewRGBA(image.Rect(0, 0, 1000, 1000))
}

// testPayload returns a 100 KB payload for benchmarks.
func testPayload() []byte {
	p := make([]byte, 100*1024)
	for i := range p {
		p[i] = byte(i & 0xff)
	}
	return p
}

// TestParallelRoundTrip verifies EncodeDeniableParallel → DecodeParallel round-trip.
func TestParallelRoundTrip(t *testing.T) {
	pass := []byte("testpass")
	payload := []byte("parallel round-trip test payload")
	m := image.NewRGBA(image.Rect(0, 0, 500, 500))

	err := steg.EncodeDeniableParallel(m, pass, bytes.NewReader(payload), 1, 3)
	require.NoError(t, err)

	got, err := steg.DecodeParallel(m, pass, 1, 3)
	require.NoError(t, err)
	require.Equal(t, payload, got)
}

// TestParallelSequentialInterop verifies EncodeDeniableParallel → Decode (sequential) works.
func TestParallelSequentialInterop(t *testing.T) {
	pass := []byte("interoppass")
	payload := []byte("cross-mode interop test payload")
	m := image.NewRGBA(image.Rect(0, 0, 500, 500))

	err := steg.EncodeDeniableParallel(m, pass, bytes.NewReader(payload), 1, 3)
	require.NoError(t, err)

	got, err := steg.Decode(m, pass, 1, 3)
	require.NoError(t, err)
	require.Equal(t, payload, got)
}

// TestSequentialParallelInterop verifies EncodeDeniable (sequential) → DecodeParallel works.
func TestSequentialParallelInterop(t *testing.T) {
	pass := []byte("seqparpass")
	payload := []byte("sequential encode, parallel decode")
	m := image.NewRGBA(image.Rect(0, 0, 500, 500))

	err := steg.EncodeDeniable(m, pass, bytes.NewReader(payload), 1, 3)
	require.NoError(t, err)

	got, err := steg.DecodeParallel(m, pass, 1, 3)
	require.NoError(t, err)
	require.Equal(t, payload, got)
}

// BenchmarkEncodeSequential benchmarks the sequential EncodeDeniable function.
// Run with: go test ./steg/ -bench=BenchmarkEncode -benchtime=5s
func BenchmarkEncodeSequential(b *testing.B) {
	pass := []byte("benchpass")
	payload := testPayload()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		m := newTestImage()
		if err := steg.EncodeDeniable(m, pass, bytes.NewReader(payload), 1, 3); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkEncodeParallel benchmarks the parallel EncodeDeniableParallel function.
func BenchmarkEncodeParallel(b *testing.B) {
	pass := []byte("benchpass")
	payload := testPayload()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		m := newTestImage()
		if err := steg.EncodeDeniableParallel(m, pass, bytes.NewReader(payload), 1, 3); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkDecodeSequential benchmarks the sequential Decode function.
func BenchmarkDecodeSequential(b *testing.B) {
	pass := []byte("benchpass")
	payload := testPayload()
	m := newTestImage()
	if err := steg.EncodeDeniable(m, pass, bytes.NewReader(payload), 1, 3); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := steg.Decode(m, pass, 1, 3); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkDecodeParallel benchmarks the parallel DecodeParallel function.
func BenchmarkDecodeParallel(b *testing.B) {
	pass := []byte("benchpass")
	payload := testPayload()
	m := newTestImage()
	if err := steg.EncodeDeniableParallel(m, pass, bytes.NewReader(payload), 1, 3); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := steg.DecodeParallel(m, pass, 1, 3); err != nil {
			b.Fatal(err)
		}
	}
}

// sizeCases drives the cross-size benchmarks below, which compare the grouped
// and full (default) layouts. Full capacity = w*h*3 bits / 8 bytes minus 56
// bytes of framing; a grouped payload gets one half of the carrier, so the
// grouped payload is half the full one, filling about the same fraction of
// what its layout can hold:
//
//	100×100   →     3,750 B full → full 1 KB,   grouped 512 B
//	500×500   →    93,750 B full → full 50 KB,  grouped 25 KB
//	2000×2000 → 1,500,000 B full → full 500 KB, grouped 250 KB
//	3840×2160 → 3,110,400 B full → full 2 MB,   grouped 1 MB
var sizeCases = []struct {
	name         string
	w, h         int
	payloadBytes int // full layout; the grouped layout uses half
}{
	{"small_100x100", 100, 100, 1 * 1024},
	{"medium_500x500", 500, 500, 50 * 1024},
	{"large_2000x2000", 2000, 2000, 500 * 1024},
	{"4k_3840x2160", 3840, 2160, 2 * 1024 * 1024},
}

type encodeFn func(m *image.RGBA, pass, payload []byte) error

// layouts are the encoders the size benchmarks run, with the payload size each
// gets for a case's full-layout payload.
var layouts = []struct {
	name string
	size func(full int) int
	seq  encodeFn
	par  encodeFn
}{
	{"grouped", func(full int) int { return full / 2 },
		func(m *image.RGBA, pass, p []byte) error {
			return steg.EncodeDeniable(m, pass, bytes.NewReader(p), 1, 3)
		},
		func(m *image.RGBA, pass, p []byte) error {
			return steg.EncodeDeniableParallel(m, pass, bytes.NewReader(p), 1, 3)
		}},
	{"full", func(full int) int { return full },
		func(m *image.RGBA, pass, p []byte) error { return steg.Encode(m, pass, bytes.NewReader(p), 1, 3) },
		func(m *image.RGBA, pass, p []byte) error {
			return steg.EncodeParallel(m, pass, bytes.NewReader(p), 1, 3)
		}},
}

func benchPayload(n int) []byte {
	p := make([]byte, n)
	for i := range p {
		p[i] = byte(i & 0xff)
	}
	return p
}

// BenchmarkEncodeBySize compares sequential vs parallel encode across image
// sizes, for both layouts.
// Run with: go test ./steg/ -run '^$' -bench=BenchmarkEncodeBySize -benchtime=3s
func BenchmarkEncodeBySize(b *testing.B) {
	pass := []byte("benchpass")
	for _, tc := range sizeCases {
		for _, l := range layouts {
			payload := benchPayload(l.size(tc.payloadBytes))
			for _, mode := range []struct {
				name string
				enc  encodeFn
			}{{"seq", l.seq}, {"par", l.par}} {
				b.Run(tc.name+"/"+l.name+"/"+mode.name, func(b *testing.B) {
					for i := 0; i < b.N; i++ {
						m := image.NewRGBA(image.Rect(0, 0, tc.w, tc.h))
						if err := mode.enc(m, pass, payload); err != nil {
							b.Fatal(err)
						}
					}
				})
			}
		}
	}
}

// BenchmarkDecodeBySize compares sequential vs parallel decode across image
// sizes, for both layouts. Decode does not know the layout: it tries group 0,
// group 1, then full, so a full-layout image is its worst case (two failed
// group reads and one more shuffle before the read that succeeds).
// Run with: go test ./steg/ -run '^$' -bench=BenchmarkDecodeBySize -benchtime=3s
func BenchmarkDecodeBySize(b *testing.B) {
	pass := []byte("benchpass")
	for _, tc := range sizeCases {
		for _, l := range layouts {
			// Pre-encode so the benchmarks measure only the decode path.
			m := image.NewRGBA(image.Rect(0, 0, tc.w, tc.h))
			if err := l.seq(m, pass, benchPayload(l.size(tc.payloadBytes))); err != nil {
				b.Fatal(err)
			}
			b.Run(tc.name+"/"+l.name+"/seq", func(b *testing.B) {
				for i := 0; i < b.N; i++ {
					if _, err := steg.Decode(m, pass, 1, 3); err != nil {
						b.Fatal(err)
					}
				}
			})
			b.Run(tc.name+"/"+l.name+"/par", func(b *testing.B) {
				for i := 0; i < b.N; i++ {
					if _, err := steg.DecodeParallel(m, pass, 1, 3); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}
