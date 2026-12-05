package stegjpeg

import (
	"bytes"
	"math/rand/v2"
	"testing"
)

func TestGF(t *testing.T) {
	for a := 1; a < 256; a++ {
		if gfMul(byte(a), gfDiv(1, byte(a))) != 1 {
			t.Fatalf("inverse of %d", a)
		}
	}
	if gfMul(0x80, 2) != 0x1d {
		t.Fatal("reduction polynomial")
	}
}

// corrupt applies nErr errors and nEra erasures at distinct random positions.
func corrupt(r *rand.Rand, cw []byte, nErr, nEra int) (erasures []int) {
	pos := r.Perm(len(cw))
	for _, p := range pos[:nErr] {
		cw[p] ^= byte(1 + r.IntN(255))
	}
	for _, p := range pos[nErr : nErr+nEra] {
		cw[p] = byte(r.IntN(256)) // may or may not change it
		erasures = append(erasures, p)
	}
	return erasures
}

// TestRSWithinBound: every mix of errors and erasures with 2e + f <= nsym
// is corrected, for the full (255, 143) code and shortened codes.
func TestRSWithinBound(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for _, tc := range []struct{ k, nsym int }{{143, 112}, {16, 32}, {1, 4}, {200, 55}} {
		rs := newRS(tc.nsym)
		for trial := 0; trial < 300; trial++ {
			msg := make([]byte, tc.k)
			for i := range msg {
				msg[i] = byte(r.IntN(256))
			}
			cw := rs.encode(msg)
			if !bytes.Equal(cw[:tc.k], msg) {
				t.Fatal("not systematic")
			}
			if _, zero := rs.syndromes(cw); !zero {
				t.Fatal("encoded word has nonzero syndromes")
			}
			nErr := r.IntN(tc.nsym/2 + 1)
			nEra := r.IntN(tc.nsym - 2*nErr + 1)
			if trial%3 == 0 { // exactly at the bound
				nEra = tc.nsym - 2*nErr
			}
			got := append([]byte(nil), cw...)
			era := corrupt(r, got, nErr, nEra)
			errs, err := rs.decode(got, era)
			if err != nil {
				t.Fatalf("k=%d nsym=%d e=%d f=%d: %v", tc.k, tc.nsym, nErr, nEra, err)
			}
			if !bytes.Equal(got, cw) {
				t.Fatalf("k=%d nsym=%d e=%d f=%d: wrong correction", tc.k, tc.nsym, nErr, nEra)
			}
			if errs != nErr {
				t.Fatalf("reported %d errors, want %d", errs, nErr)
			}
		}
	}
}

// TestRSBeyondBound: past the bound decoding must fail, not return a wrong
// word. (A bounded-distance decoder can in principle mis-correct; for nsym =
// 112 that probability is far below anything a test could observe.)
func TestRSBeyondBound(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	rs := newRS(112)
	wrong := 0
	for trial := 0; trial < 500; trial++ {
		msg := make([]byte, 143)
		for i := range msg {
			msg[i] = byte(r.IntN(256))
		}
		cw := rs.encode(msg)
		nErr := 57 + r.IntN(40)
		nEra := 0
		if trial%2 == 0 {
			// Erasures plus enough errors to pass the bound, keeping at
			// least 16 unused parity symbols: with f close to nsym there is
			// no redundancy left to detect anything, and any word decodes
			// (TestRSNoRedundancyLeft).
			nEra = r.IntN(97)
			nErr = (112-nEra)/2 + 1 + r.IntN(8)
		}
		if 2*nErr+nEra <= 112 {
			continue
		}
		got := append([]byte(nil), cw...)
		era := corrupt(r, got, nErr, nEra)
		if _, err := rs.decode(got, era); err == nil {
			wrong++
			if bytes.Equal(got, cw) {
				t.Logf("e=%d f=%d decoded although beyond the bound (erasures that kept their value)", nErr, nEra)
				wrong--
			}
		}
	}
	if wrong != 0 {
		t.Fatalf("%d words beyond the bound decoded to a wrong codeword", wrong)
	}
}

// TestRSNoRedundancyLeft documents the limit of erasure decoding: with as
// many erasures as parity symbols nothing is left to detect errors, so a word
// with extra errors "decodes" to a wrong codeword. The scheme relies on the
// AEAD tag for this case (and the length check for codeword 0).
func TestRSNoRedundancyLeft(t *testing.T) {
	r := rand.New(rand.NewPCG(5, 6))
	rs := newRS(112)
	msg := make([]byte, 143)
	cw := rs.encode(msg)
	got := append([]byte(nil), cw...)
	era := corrupt(r, got, 5, 112)
	if _, err := rs.decode(got, era); err != nil {
		t.Skip("decoder refused; fine, but not the documented behaviour")
	}
	if bytes.Equal(got, cw) {
		t.Fatal("expected a wrong codeword")
	}
}
