package stegjpeg

import (
	"bytes"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/pableeee/steg/jpegdct"
)

// Replay of real iPhone WhatsApp passes (steg-channel-test). For each real
// send we have the file that was sent and the file that arrived; their
// coefficient difference is what the phone did. A new Go encode of the same
// carrier gets those deltas added, and must decode. This is valid because
// the phone's changes depend on the image, which a new encode of the same
// carrier barely changes (only dry MCUs' luma moves, by ±1).
//
// Set STEGJPEG_CHANNEL_DIR to the steg-channel-test folder to run it. The
// carriers are proto/carriers/carN.jpg (the prepared carriers of the real
// tests); when one is missing the sent file itself is used as the carrier
// (it is already channel-prepared, but holds the prototype's payload, which
// the new encode overwrites only partly). Nothing from that folder is
// committed. Payloads: 1 byte, the largest of each short codeword bucket,
// and the size of the real message. STEGJPEG_REPLAY_TRIALS sets the encodes
// per case and size (default 2), each under its own password.

type replayCase struct {
	name, carrier, sent, received, message string
	// unmapped: the carrier was prepared without a pixel-range mapping
	// (as Prepare does since v3). Such carriers have little capacity when
	// they are dark or saturated, so sizes over Capacity are skipped and a
	// password whose block order leaves no configuration (ErrTooSmooth)
	// counts as skipped.
	unmapped bool
}

var replayCases = []replayCase{
	{"09", "", "send/ENVIAR_ESTA_09_mensaje.jpg", "received/09-phone.jpeg", "", false},
	{"10c", "proto/carriers/car10b.jpg", "send/ENVIAR_ESTA_10c_foto_monitor.jpg", "received/10c-phone.jpeg", "send/mensaje_10c.txt", false},
	{"11", "proto/carriers/car11.jpg", "send/ENVIAR_ESTA_11_cielo_techos.jpg", "received/11_cielo_techos.jpg.jpeg", "send/mensaje_11.bin", false},
	{"12", "proto/carriers/car12.jpg", "send/ENVIAR_ESTA_12_balcon_nublado.jpg", "received/12_balcon_nublado.jpg.jpeg", "send/mensaje_12.bin", false},
	{"13", "proto/carriers/car13.jpg", "send/ENVIAR_ESTA_13_tele_noche.jpg", "received/13_tele_noche.jpg.jpeg", "send/mensaje_13.bin", false},
	{"14", "proto/carriers/car14.jpg", "send/ENVIAR_ESTA_14_bici_baldosas.jpg", "received/14_bici_baldosas.jpg.jpeg", "send/mensaje_14.bin", false},
	{"15", "proto/carriers/car15.jpg", "send/ENVIAR_ESTA_15_piso_madera.jpg", "received/15_piso_madera.jpg.jpeg", "send/mensaje_15.bin", false},
	{"16", "proto/carriers/car16.jpg", "send/ENVIAR_ESTA_16_escalera_azul.jpg", "received/16_escalera_azul.jpg.jpeg", "send/mensaje_16.bin", false},
	// Real passes of carriers without the range mapping: test 10 (dark
	// photo, saturated screen; the prototype failed it before wet MCUs
	// existed), the probe of test 08, and a plain q75 photo sent again
	// with no payload (4-phone-2 -> 4-phone-3).
	{"10", "proto/carriers/car10.jpg", "send/ENVIAR_ESTA_10_foto_monitor.jpg", "received/10-phone.jpeg", "", true},
	{"08", "received/4-phone-2.jpeg", "probe/08_probe.jpg", "received/08-phone.jpeg", "", true},
	{"4-3", "received/4-phone-2.jpeg", "received/4-phone-2.jpeg", "received/4-phone-3.jpeg", "", true},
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
			t.Fatalf("component %d: the phone changed the quantization table", ci)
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
	for _, tc := range replayCases {
		t.Run(tc.name, func(t *testing.T) {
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
			// smallest, and the real message (full codewords).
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
