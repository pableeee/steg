package main

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/pableeee/steg/jpegdct"
	"github.com/pableeee/steg/stegjpeg"
	"github.com/spf13/pflag"
)

// JPEG channel mode (experimental): `encode --channel whatsapp` writes a
// JPEG whose payload survives WhatsApp's recompression (package stegjpeg,
// docs/adr-004-jpeg-channel.md); `decode` recognises a JPEG input by its
// magic bytes and reads it with the same scheme. `--channel steam` writes
// a Steam profile avatar (184x184, quality 90, 4:4:4) instead; `decode`
// recognises one by its size and quantization tables.

const (
	channelWhatsApp = "whatsapp"
	channelSteam    = "steam"
)

func checkChannel(c string) error {
	if c != channelWhatsApp && c != channelSteam {
		return fmt.Errorf(`unknown --channel %q: the channels are "whatsapp" and "steam"`, c)
	}
	return nil
}

var jpegFlags = struct {
	channel, capacityChannel string
	prepared, capacityPrep   bool
}{}

// encodeFlagSet and decodeFlagSet let the JPEG mode ask which flags were
// set; set in init to avoid an initialisation cycle through the commands.
var encodeFlagSet, decodeFlagSet *pflag.FlagSet

func init() {
	encodeFlagSet, decodeFlagSet = encodeCmd.Flags(), decodeCmd.Flags()
	encodeCmd.Flags().StringVar(&jpegFlags.channel, "channel", "",
		`write a JPEG that survives a recompressing channel (experimental): "whatsapp", or "steam" for a Steam profile avatar; the output must be .jpg/.jpeg`)
	encodeCmd.Flags().BoolVar(&jpegFlags.prepared, "prepared", false,
		"with --channel: use the input JPEG's coefficients as the carrier, without preparing it again")
	capacityCmd.Flags().StringVar(&jpegFlags.capacityChannel, "channel", "",
		`report the capacity for a channel mode instead ("whatsapp", implied by a JPEG input, or "steam")`)
	capacityCmd.Flags().BoolVar(&jpegFlags.capacityPrep, "prepared", false,
		"with a JPEG input: measure it as is, without preparing it")
}

// isJPEGFile reports whether path starts with the JPEG SOI marker.
func isJPEGFile(path string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	var magic [3]byte
	if _, err := io.ReadFull(f, magic[:]); err != nil {
		return false, nil
	}
	return magic[0] == 0xff && magic[1] == 0xd8 && magic[2] == 0xff, nil
}

// loadJPEGCarrier returns the carrier for the JPEG channel mode: the input
// prepared by stegjpeg (EXIF orientation, resize, margin, q75, one simulated
// pass), or with prepared the input JPEG's coefficients as they are.
func loadJPEGCarrier(path string, prepared bool, channel string) (*jpegdct.Image, error) {
	isJPEG, err := isJPEGFile(path)
	if err != nil {
		return nil, err
	}
	if channel == channelSteam && !prepared {
		// Centre crop, 184x184, pixel range mapped, quality 90, 4:4:4. EXIF
		// orientation is not applied: an avatar is rarely a camera file.
		var src image.Image
		if isJPEG {
			f, err := os.Open(path)
			if err != nil {
				return nil, err
			}
			defer f.Close()
			if src, err = jpeg.Decode(f); err != nil {
				return nil, err
			}
		} else if src, err = decodeImage(path); err != nil {
			return nil, err
		}
		return stegjpeg.PrepareSteam(src), nil
	}
	if prepared {
		if !isJPEG {
			return nil, fmt.Errorf("--prepared needs a JPEG input; %s is not one", path)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		return jpegdct.Decode(bytes.NewReader(data))
	}
	if isJPEG {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		return stegjpeg.Prepare(data)
	}
	src, err := decodeImage(path)
	if err != nil {
		return nil, err
	}
	// Transparency is flattened by the JPEG encoding; nothing hides in it.
	return stegjpeg.PrepareImage(src)
}

func checkJPEGOutputExt(path string) error {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".jpg", ".jpeg":
		return nil
	}
	return fmt.Errorf("--channel writes a JPEG: the output must end in .jpg or .jpeg, got %s", path)
}

// checkJPEGEncodeFlags rejects the PNG-mode options the JPEG mode does not
// support, rather than ignoring them.
func checkJPEGEncodeFlags() error {
	if err := checkChannel(jpegFlags.channel); err != nil {
		return err
	}
	f := encodeFlagSet
	for _, name := range []string{"deniable", "decoy-input", "decoy-password", "auth-key", "to", "to-github",
		"parallel", "bits-per-channel", "channels"} {
		if f.Changed(name) {
			return fmt.Errorf("--%s is not supported with --channel (no deniable layers, sender tags or bit settings in the JPEG mode)", name)
		}
	}
	return checkJPEGOutputExt(encoderFlags.outputImage)
}

func runEncodeJPEG() error {
	if err := checkJPEGEncodeFlags(); err != nil {
		return err
	}
	carrier, err := loadJPEGCarrier(encoderFlags.inputImage, jpegFlags.prepared, jpegFlags.channel)
	if err != nil {
		return err
	}
	payload, err := os.ReadFile(encoderFlags.inputMessage)
	if err != nil {
		return err
	}
	if jpegFlags.channel == channelSteam {
		return encodeSteam(carrier, payload)
	}
	// The exact capacity depends on the password's block order (Argon2id);
	// the estimate can differ from it by about one codeword (143 bytes), so
	// only payloads clearly over it are refused before the prompt. Encode
	// gives the exact answer.
	estimate, err := stegjpeg.Capacity(carrier)
	if err != nil {
		return err
	}
	if len(payload) > estimate+143 {
		return fmt.Errorf("payload of %d bytes does not fit: this carrier holds about %d bytes in the %s mode",
			len(payload), estimate, jpegFlags.channel)
	}
	pass, err := resolvePassword(encoderFlags.key, true)
	if err != nil {
		return err
	}
	stego, info, err := stegjpeg.Encode(carrier, payload, pass)
	if err != nil {
		return err
	}
	if err := writeVerifiedJPEG(encoderFlags.outputImage, stego, pass, payload); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "wrote %s: %dx%d, %d of %d bytes used (segments of %d blocks, %d bits each; "+
		"%d codewords of %d+%d bytes; %d coefficients changed; %d of %d MCUs skipped)\n",
		encoderFlags.outputImage, stego.Width, stego.Height, len(payload), info.Capacity, info.Seg, info.L,
		info.Codewords, info.K, info.Parity, info.Changed, info.WetMCUs, info.MCUs)
	return nil
}

// encodeSteam is the Steam avatar branch of runEncodeJPEG. Besides the usual
// verification of the written file, the image must decode after a simulated
// pass through Steam with at most half of the bytes Reed-Solomon can correct
// used up. That is a total over the codewords, not a limit on each one.
func encodeSteam(carrier *jpegdct.Image, payload []byte) error {
	capacity, err := stegjpeg.SteamCapacity(carrier)
	if err != nil {
		return err
	}
	if len(payload) > capacity {
		return fmt.Errorf("payload of %d bytes does not fit: a Steam avatar holds %d bytes", len(payload), capacity)
	}
	pass, err := resolvePassword(encoderFlags.key, true)
	if err != nil {
		return err
	}
	stego, info, err := stegjpeg.EncodeSteam(carrier, payload, pass)
	if err != nil {
		return err
	}
	sim, err := stegjpeg.SteamChannel(stego)
	if err != nil {
		return err
	}
	got, dinfo, derr := stegjpeg.DecodeSteam(sim, pass)
	budget := info.Codewords * stegjpeg.SteamParity / 2
	const steamAdvice = "use a smaller payload or a picture with fewer saturated or pure black and white areas; output not written"
	if derr != nil || !bytes.Equal(got, payload) {
		// dinfo.Corrected stops at the codeword that failed: not a total.
		return fmt.Errorf("the image would not survive Steam's re-encoding "+
			"(the simulated pass did not decode); %s", steamAdvice)
	}
	if dinfo.Corrected > budget/2 {
		return fmt.Errorf("the image would not survive Steam's re-encoding with enough margin "+
			"(simulated pass: %d bytes to correct in all, at most %d wanted); %s", dinfo.Corrected, budget/2, steamAdvice)
	}
	if err := writeVerifiedJPEG(encoderFlags.outputImage, stego, pass, payload); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "wrote %s: Steam avatar, %d of %d bytes used (%d codewords of %d+%d bytes; "+
		"%d coefficients changed; a simulated re-encoding left %d bytes to correct, of %d correctable)\n",
		encoderFlags.outputImage, len(payload), info.Capacity, info.Codewords, 255-stegjpeg.SteamParity,
		stegjpeg.SteamParity, info.Changed, dinfo.Corrected, budget)
	return nil
}

// decodeJPEGFile is the single JPEG-mode decode path, shared by `decode` and
// encode verification.
func decodeJPEGFile(path string, pass []byte) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	m, err := jpegdct.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	// A Steam avatar is recognised by its form. If nothing is found in it,
	// it may still be a WhatsApp-mode image that happens to have that form.
	if stegjpeg.IsSteamCarrier(m) {
		if b, _, err := stegjpeg.DecodeSteam(m, pass); !errors.Is(err, stegjpeg.ErrNothingFound) {
			return b, err
		}
	}
	b, _, err := stegjpeg.Decode(m, pass)
	return b, err
}

// writeVerifiedJPEG writes m to a temporary sibling of outPath, decodes it
// with decodeJPEGFile and renames it onto outPath only if it gives back
// payload, like writeVerified for the PNG mode.
func writeVerifiedJPEG(outPath string, m *jpegdct.Image, pass, payload []byte) (err error) {
	tmp, err := createTempSibling(outPath, 0666)
	if err != nil {
		return fmt.Errorf("unable to create output file: %w", err)
	}
	tmpName := tmp.Name()
	defer func() {
		if err != nil {
			os.Remove(tmpName)
		}
	}()
	if err = jpegdct.Encode(tmp, m, &jpegdct.Options{OptimizeHuffman: true}); err != nil {
		tmp.Close()
		return fmt.Errorf("unable to write output image: %w", err)
	}
	if err = tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("unable to write output image: %w", err)
	}
	if err = tmp.Close(); err != nil {
		return fmt.Errorf("unable to write output image: %w", err)
	}
	got, derr := decodeJPEGFile(tmpName, pass)
	if derr != nil {
		return fmt.Errorf("verification failed: the written image does not decode (%v); output not written", derr)
	}
	if !bytes.Equal(got, payload) {
		return errors.New("verification failed: the written image decodes to different data; output not written")
	}
	if err = os.Rename(tmpName, outPath); err != nil {
		return fmt.Errorf("unable to move verified image into place: %w", err)
	}
	return nil
}

func runDecodeJPEG() error {
	f := decodeFlagSet
	for _, name := range []string{"auth-key", "from", "from-github", "allow-unverified", "parallel", "bits-per-channel", "channels"} {
		if f.Changed(name) {
			return fmt.Errorf("--%s does not apply to a JPEG input (JPEG channel mode)", name)
		}
	}
	pass, err := resolvePassword(decoderFlags.key, false)
	if err != nil {
		return err
	}
	b, err := decodeJPEGFile(decoderFlags.inputFile, pass)
	if err != nil {
		return err
	}
	return writeSecretFile(decoderFlags.outputFile, b)
}

func runCapacityJPEG(path string) error {
	if c := jpegFlags.capacityChannel; c != "" {
		if err := checkChannel(c); err != nil {
			return err
		}
	}
	carrier, err := loadJPEGCarrier(path, jpegFlags.capacityPrep, jpegFlags.capacityChannel)
	if err != nil {
		return err
	}
	if jpegFlags.capacityChannel == channelSteam {
		c, err := stegjpeg.SteamCapacity(carrier)
		if err != nil {
			return err
		}
		fmt.Printf("%s — Steam avatar mode (experimental): %d × %d px, quality %d, 4:4:4\n\n"+
			"  %s bytes, whatever the picture and the password. Overhead %d B (length, salt,\n"+
			"  AES-GCM tag) is already deducted. A payload near the limit may still be refused\n"+
			"  at encode time if the picture has large saturated or pure black and white areas.\n",
			filepath.Base(path), carrier.Width, carrier.Height, stegjpeg.SteamQuality, formatBytes(c), stegjpeg.Overhead)
		return nil
	}
	c, err := stegjpeg.Capacity(carrier)
	if err != nil {
		return err
	}
	if c == 0 {
		fmt.Printf("%s — WhatsApp JPEG mode (experimental): no reliable capacity.\n  %s\n"+
			"  Some passwords may still fit a short message; encode tells.\n",
			filepath.Base(path), noCapacityReason)
		return nil
	}
	how := "after preparation (EXIF orientation, longest side <= 1280, q75 4:2:0)"
	if jpegFlags.capacityPrep {
		how = "as is"
	}
	fmt.Printf("%s — WhatsApp JPEG mode (experimental), %s: %d × %d px\n\n",
		filepath.Base(path), how, carrier.Width, carrier.Height)
	fmt.Printf("  about %s bytes; the exact figure depends on the password, by up to one\n"+
		"  Reed-Solomon codeword (143 bytes). Overhead %d B (length, salt, AES-GCM tag) is already deducted.\n",
		formatBytes(c), stegjpeg.Overhead)
	return nil
}

// noCapacityReason explains a zero stegjpeg.Capacity: either the photo has
// almost no texture, or the changes for even the smallest Reed-Solomon
// codeword make too many blocks clip to black or white.
const noCapacityReason = "It has too little texture, or its textured areas sit next to near-black or\n" +
	"  near-white ones and the changes would make them clip. Try another photo."
