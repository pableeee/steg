package stegjpeg

import (
	"fmt"
	"math/rand/v2"
	"testing"
)

// TestChoosePlanFallback checks the encoder's fallback rule on forced wet
// masks: it never changes a plan the stream-wide rule finds, its plans hold
// the frame with at most maxCodewordErased of the parity erased in every
// written codeword, and it does find plans the stream-wide rule refuses.
func TestChoosePlanFallback(t *testing.T) {
	carrier, err := PrepareImage(texture(192, 192, 11, false))
	if err != nil {
		t.Fatal(err)
	}
	y := carrier.Components[0].Blocks
	g := newWetGrid(carrier)
	base := g.compute(y)
	rescued := 0
	for trial := 0; trial < 60; trial++ {
		r := rand.New(rand.NewPCG(uint64(trial), 3))
		share := 0.5 + 0.45*r.Float64()
		wet := append([]bool(nil), base...)
		for i := range wet {
			if r.Float64() < share {
				wet[i] = true
			}
		}
		k := deriveKeysForTest(fmt.Sprintf("plan-%d", trial))
		lay := k.layout(len(y))
		sh := shortShapes[trial%len(shortShapes)]
		fit := &frameFit{shape: sh, ncw: 1, bytesKey: k.bytes}
		need := sh.n()
		old, okOld := choosePlan(y, wet, g, lay, need, nil)
		got, ok := choosePlan(y, wet, g, lay, need, fit)
		if okOld {
			if !ok || got.seg != old.seg || got.L != old.L {
				t.Fatalf("trial %d: fallback changed a stream-wide plan: %+v -> %+v", trial, old, got)
			}
			continue
		}
		if !ok {
			continue
		}
		rescued++
		if got.nbytes < need {
			t.Fatalf("trial %d: plan stream %d bytes < frame %d", trial, got.nbytes, need)
		}
		if e := fit.worstErased(got.segs, got.L, got.nbytes); e > fit.limit(maxCodewordErased) {
			t.Fatalf("trial %d: %d erased bytes in a codeword, limit %d", trial, e, fit.limit(maxCodewordErased))
		}
	}
	if rescued == 0 {
		t.Fatal("the fallback never found a plan the stream-wide rule refused")
	}
	t.Logf("fallback rescued %d of 60 forced masks (uniform random masks switch sharply from all plans to none; real photos sit near that edge more often)", rescued)
}

// deriveKeysForTest derives layout keys without Argon2id.
func deriveKeysForTest(s string) keys {
	var k keys
	k.blocks = subKey([]byte(s), "blocks")
	k.bytes = subKey([]byte(s), "bytes")
	k.slots = subKey([]byte(s), "slots")
	return k
}
