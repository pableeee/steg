package steg

import (
	"bytes"
	"crypto/rand"
	"fmt"
	"image/draw"
	"testing"

	"github.com/stretchr/testify/require"
)

// Invariant: whether a payload carries a sender tag must not change anything
// the password holder sees. They decrypt the padded block, so they see the
// real length and the block length; if a tag made the block one bucket larger
// than the length alone needs, the block length would reveal the tag
// (docs/adr-003-deniable-sender-auth.md, "Where the tag goes"). The same goes
// for the decoy rule: authenticating the hidden payload must not change which
// decoys are accepted, or a rejection would reveal it.

// TestTagDoesNotChangeBlockSize sweeps payload lengths over several
// capacities, around every bucket edge.
func TestTagDoesNotChangeBlockSize(t *testing.T) {
	for _, capacity := range []int{1, 16, 59, 60, 61, 100, 881, 4091, 4092, 4093, 8188, 10_000, 65_532} {
		for realLen := 0; realLen+AuthTagSize <= capacity; realLen++ {
			if realLen > 300 && realLen%97 != 0 && !nearBucketEdge(realLen) {
				continue
			}
			p := make([]byte, realLen)
			plain, err := buildPaddedPayload(p, 0, capacity)
			require.NoError(t, err)
			tagged, err := buildPaddedPayload(p, AuthTagSize, capacity)
			require.NoError(t, err)
			require.Equal(t, len(plain), len(tagged), "capacity %d, %d-byte payload", capacity, realLen)
			require.GreaterOrEqual(t, len(tagged), 4+realLen+AuthTagSize, "the tag must fit the block")
		}
	}
}

// nearBucketEdge reports whether n is within AuthTagSize+4 bytes below a
// power of two: the lengths where reserving the tag only for tagged payloads
// would move the block to the next bucket.
func nearBucketEdge(n int) bool {
	for b := MinPaddedBlock; b <= 1<<20; b <<= 1 {
		if n > b-4-2*AuthTagSize && n <= b {
			return true
		}
	}
	return false
}

// TestTagDoesNotChangeDecoyRule: CheckLayers accepts and rejects the same
// decoy/hidden pairs with and without authentication, wherever the
// authenticated hidden payload fits.
func TestTagDoesNotChangeDecoyRule(t *testing.T) {
	m := noisyRGBA(128, 128, 3)
	capacity := DeniableCapacityBytes(m, 1, 3)
	sizes := []int{0, 10, 43, 44, 45, 60, 61, 107, 108, 109, 124, 125, 236, 237, 252, 253, 1004, 1005, capacity - AuthTagSize}
	for _, decoy := range sizes {
		for _, hidden := range sizes {
			plain := CheckLayers(m, decoy, hidden, 1, 3, false)
			tagged := CheckLayers(m, decoy, hidden, 1, 3, true)
			require.Equal(t, plain == nil, tagged == nil, "decoy %d, hidden %d: plain %v, tagged %v", decoy, hidden, plain, tagged)
		}
	}
}

// TestTagDoesNotChangeBlockEndToEnd runs the real encoders, signed and not,
// and compares the padded block each password decrypts to, in every layout.
// 50 bytes is the case that leaked before the fix (64-byte block plain, 128
// signed).
func TestTagDoesNotChangeBlockEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("runs Argon2id for every encode and decode")
	}
	s, r := testAuthKeys(t)
	auth := SenderAuth{Sender: s, Recipient: r.PublicKey()}
	pass, decoyPass := []byte("main"), []byte("decoy")

	type encoder func(m draw.Image, payload []byte, signed bool) error
	layouts := map[string]encoder{
		"full": func(m draw.Image, p []byte, signed bool) error {
			if signed {
				return EncodeAuth(m, pass, bytes.NewReader(p), 1, 3, auth)
			}
			return Encode(m, pass, bytes.NewReader(p), 1, 3)
		},
		"deniable": func(m draw.Image, p []byte, signed bool) error {
			if signed {
				return EncodeDeniableAuth(m, pass, bytes.NewReader(p), 1, 3, auth)
			}
			return EncodeDeniable(m, pass, bytes.NewReader(p), 1, 3)
		},
		// The decoy is as long as the hidden payload, so both share a bucket.
		"decoy": func(m draw.Image, p []byte, signed bool) error {
			decoy := Layer{Pass: decoyPass, Payload: bytes.Repeat([]byte("d"), len(p))}
			hidden := Layer{Pass: pass, Payload: p}
			if signed {
				return EncodeLayersAuth(m, decoy, hidden, 1, 3, auth)
			}
			return EncodeLayers(m, decoy, hidden, 1, 3)
		},
	}
	blockLen := func(m draw.Image, pw []byte) int {
		padded, _, err := decodePadded(m, pw, 1, 3, readStream)
		require.NoError(t, err)
		return len(padded)
	}
	for name, enc := range layouts {
		for _, n := range []int{10, 44, 45, 50, 60, 61, 108, 109, 124} {
			t.Run(fmt.Sprintf("%s/%d", name, n), func(t *testing.T) {
				p := make([]byte, n)
				_, _ = rand.Read(p)
				var blocks [2]int
				for i, signed := range []bool{false, true} {
					m := noisyRGBA(128, 128, int64(n))
					require.NoError(t, enc(m, p, signed))
					blocks[i] = blockLen(m, pass)
					if name == "decoy" {
						require.Equal(t, blocks[i], blockLen(m, decoyPass), "both layers' blocks have the same length")
					}
				}
				require.Equal(t, blocks[0], blocks[1], "block length plain vs signed")
			})
		}
	}
}
