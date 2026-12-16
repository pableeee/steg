package stegjpeg

import (
	"bytes"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/pableeee/steg/jpegdct"
)

// Replay of recorded passes through the real channel. A recording is a pair
// of files: one as it was sent and the same one as it arrived; their
// coefficient difference is what the channel did. A new Go encode of the
// same carrier gets those deltas added, and must decode. This is valid
// because the channel's changes depend on the image, which a new encode of
// the same carrier barely changes (only dry MCUs' luma moves, by ±1).
//
// Set STEGJPEG_CHANNEL_DIR to a folder with the recordings to run it. The
// cases are listed in the file replay_cases.txt of that folder, one per
// line, as five whitespace-separated fields (no spaces in paths, which are
// relative to the folder; "-" for none; "#" starts a comment):
//
//	carrier  sent  received  message  mapped|unmapped
//
// carrier is the prepared carrier; when it is "-" or missing, the sent file
// itself is used (it is already channel-prepared, but holds an older
// payload, which the new encode overwrites only partly). message, if given,
// is a file whose size is used for the longest payload (200 bytes
// otherwise). Neither the recordings nor the list are committed. Payloads:
// 1 byte, the largest of each short codeword bucket, and the message size.
// STEGJPEG_REPLAY_TRIALS sets the encodes per case and size (default 2),
// each under its own password.

const replayCaseList = "replay_cases.txt"

type replayCase struct {
	name, carrier, sent, received, message string
	// unmapped: the carrier was prepared without a pixel-range mapping
	// (as Prepare does since v3). Such carriers have little capacity when
	// they are dark or saturated, so sizes over Capacity are skipped and a
	// password whose block order leaves no configuration (ErrTooSmooth)
	// counts as skipped.
	unmapped bool
}

// loadReplayCases reads the case list of dir. Cases are named by their
// position in the list ("1", "2", ...).
func loadReplayCases(t *testing.T, dir string) []replayCase {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, replayCaseList))
	if err != nil {
		t.Skipf("no case list: %v", err)
	}
	var cases []replayCase
	for n, line := range strings.Split(string(data), "\n") {
		if i := strings.IndexByte(line, '#'); i >= 0 {
			line = line[:i]
		}
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		if len(f) != 5 || (f[4] != "mapped" && f[4] != "unmapped") {
			t.Fatalf("%s line %d: want 5 fields ending in mapped or unmapped", replayCaseList, n+1)
		}
		for i := range f[:4] {
			if f[i] == "-" {
				f[i] = ""
			}
		}
		if f[1] == "" || f[2] == "" {
			t.Fatalf("%s line %d: the sent and received files are required", replayCaseList, n+1)
		}
		cases = append(cases, replayCase{
			name: strconv.Itoa(len(cases) + 1), carrier: f[0], sent: f[1], received: f[2], message: f[3],
			unmapped: f[4] == "unmapped",
		})
	}
	if len(cases) == 0 {
		t.Skipf("%s lists no cases", replayCaseList)
	}
	return cases
}

func readJPEG(t *testing.T, path string) *jpegdct.Image {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	m, err := jpegdct.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return m
}

// replayDeltas adds received - sent to every coefficient of stego.
func replayDeltas(t *testing.T, stego, sent, received *jpegdct.Image) *jpegdct.Image {
	t.Helper()
	out := stego.Clone()
	for ci := range out.Components {
		c := &out.Components[ci]
		s, r := &sent.Components[ci], &received.Components[ci]
		if len(s.Blocks) != len(c.Blocks) || len(r.Blocks) != len(c.Blocks) {
			t.Fatalf("component %d: block counts differ (%d, %d, %d)", ci, len(c.Blocks), len(s.Blocks), len(r.Blocks))
		}
		for bi := range c.Blocks {
			for k := 0; k < 64; k++ {
				c.Blocks[bi][k] += r.Blocks[bi][k] - s.Blocks[bi][k]
			}
		}
		if s.Quant != r.Quant {
			t.Fatalf("component %d: the channel changed the quantization table", ci)
		}
	}
	return out
}

func TestReplayRealChannel(t *testing.T) {
	dir := os.Getenv("STEGJPEG_CHANNEL_DIR")
	if dir == "" {
		t.Skip("STEGJPEG_CHANNEL_DIR not set")
	}
	if _, err := os.Stat(dir); err != nil {
		t.Skipf("%s: %v", dir, err)
	}
	trials := 2
	if n, err := strconv.Atoi(os.Getenv("STEGJPEG_REPLAY_TRIALS")); err == nil && n > 0 {
		trials = n
	}
	for _, tc := range loadReplayCases(t, dir) {
		t.Run("case-"+tc.name, func(t *testing.T) {
			sentPath := filepath.Join(dir, tc.sent)
			recvPath := filepath.Join(dir, tc.received)
			if _, err := os.Stat(recvPath); err != nil {
				t.Skipf("missing %s", recvPath)
			}
			carrierPath, note := sentPath, " (sent file as carrier)"
			if tc.carrier != "" {
				if _, err := os.Stat(filepath.Join(dir, tc.carrier)); err == nil {
					carrierPath, note = filepath.Join(dir, tc.carrier), ""
				}
			}
			carrier := readJPEG(t, carrierPath)
			sent, received := readJPEG(t, sentPath), readJPEG(t, recvPath)
			msgSize := 200
			if tc.message != "" {
				if msg, err := os.ReadFile(filepath.Join(dir, tc.message)); err == nil {
					msgSize = len(msg)
				}
			}
			// 1 byte, the largest payload of each short bucket above the
			// smallest, and the message size (full codewords).
			sizes := []int{1}
			for _, sh := range shortShapes[1:] {
				sizes = append(sizes, sh.k-Overhead)
			}
			sizes = append(sizes, msgSize)
			capacity := -1
			if tc.unmapped {
				c, err := Capacity(carrier)
				if err != nil {
					t.Fatal(err)
				}
				capacity = c
			}
			for _, size := range sizes {
				if capacity >= 0 && size > capacity {
					t.Logf("case %s: %d bytes skipped (capacity %d)", tc.name, size, capacity)
					continue
				}
				payload := make([]byte, size)
				rand.Read(payload)
				for trial := 0; trial < trials; trial++ {
					// A password per trial, so that the block and byte
					// permutations (where the channel's changes land) vary.
					pass := []byte("replay-" + tc.name + "-" + strconv.Itoa(trial))
					stego, info, err := Encode(carrier, payload, pass)
					if tc.unmapped && errors.Is(err, ErrTooSmooth) {
						t.Logf("case %s trial %d: %d bytes: skipped (%v)", tc.name, trial, size, err)
						continue
					}
					if err != nil {
						t.Errorf("case %s trial %d: %d bytes: encode: %v", tc.name, trial, size, err)
						continue
					}
					got, dinfo, err := Decode(replayDeltas(t, stego, sent, received), pass)
					if err != nil || !bytes.Equal(got, payload) {
						t.Errorf("case %s trial %d%s: %d bytes, seg %d L %d, codeword (%d+%d): not decoded (%v)",
							tc.name, trial, note, size, info.Seg, info.L, info.K, info.Parity, err)
						continue
					}
					t.Logf("case %s trial %d%s: %d of %d bytes, seg %d L %d, junk %d, %d changes: decoded, RS budget max %d of %d (%d erasures, %d errors over %d codewords of %d+%d)",
						tc.name, trial, note, size, info.Capacity, info.Seg, info.L, info.JunkMCUs, info.Changed,
						dinfo.MaxBudget, dinfo.Parity, dinfo.Erasures, dinfo.Errors, dinfo.Codewords, dinfo.K, dinfo.Parity)
				}
			}
		})
	}
}
