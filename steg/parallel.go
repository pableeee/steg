package steg

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"image/draw"
	"io"
	"runtime"
	"sync"

	"github.com/pableeee/steg/cipher"
	"github.com/pableeee/steg/cursors"
)

// payloadStreamOffset is the stream byte offset at which the padded payload
// begins in the full layout: 16 bytes of plaintext salt followed by the 4-byte
// container length. In the grouped layout the container starts at stream byte
// 0 and the payload at byte 4.
const payloadStreamOffset = 20

// firstChunkShift returns how many extra bytes the first worker chunk must carry
// so that every subsequent chunk boundary lands on a pixel boundary, in the
// full layout. firstChunkShiftAt is the general form.
//
// Encode workers write the image's Pix bytes without any lock. That is safe
// only because no two workers touch the same pixel: setting a bit is a
// load-modify-store of a whole byte, so if a boundary fell mid-pixel the workers
// on either side could both rewrite the same channel byte (always, when
// bitsPerChannel > 1), and whichever stored last would silently discard the
// other's bits — the image would then fail MAC verification on decode, and the
// race detector would flag it. A mutex around each access would not help: it is
// the load-modify-store sequence that must not interleave.
//
// Chunk sizes are already multiples of lcm(8, bitsPerPixel)/8 bytes, so the only
// misalignment comes from the header: in the full layout the payload starts at
// bit payloadStreamOffset*8 = 160, and 160 is not a multiple of bitsPerPixel
// whenever bitsPerPixel is a multiple of 3 (the default is 3). Shifting the
// first chunk by the smallest such remainder realigns every later boundary.
func firstChunkShift(bitsPerPixel int) int64 {
	return firstChunkShiftAt(bitsPerPixel, payloadStreamOffset*8)
}

// firstChunkShiftAt is firstChunkShift for a payload that starts at stream bit
// headerBits: 160 in the full layout, 32 in the grouped one (after the 4-byte
// container length). headerBits must be a multiple of 8.
func firstChunkShiftAt(bitsPerPixel int, headerBits int64) int64 {
	for r := int64(0); r < int64(bitsPerPixel); r++ {
		if (headerBits+r*8)%int64(bitsPerPixel) == 0 {
			return r
		}
	}
	return 0 // unreachable: gcd(8, bitsPerPixel) divides every multiple of 32
}

type encJob struct {
	streamOffset int64
	data         []byte
}

type decJob struct {
	streamOffset int64
	dest         []byte
}

// newWorkerStack creates a per-worker cipher+cursor stack. Each worker has its
// own independent cipher and cursor state over the shared order slice and the
// shared image. Workers need no lock: the dispatch loops hand them
// pixel-aligned chunks (see firstChunkShift), so they write disjoint bytes.
func newWorkerStack(m draw.Image, keys mainKeys, order []uint32,
	bitsPerChannel, channels int, write bool) (io.ReadWriteSeeker, error) {
	cur, err := cursors.NewRNGCursor(m, cursorOptions(order, bitsPerChannel, channels, write)...)
	if err != nil {
		return nil, err
	}
	c, err := cipher.NewCipher(keys.nonce, keys.encKey)
	if err != nil {
		return nil, err
	}
	return cursors.CursorAdapter(cursors.CipherMiddleware(cur, c)), nil
}

// EncodeDeniableParallel is EncodeDeniable (grouped layout) with the payload
// written by a parallel worker pool. The image is the same as EncodeDeniable
// would write, so Decode and DecodeParallel both read it.
func EncodeDeniableParallel(m draw.Image, pass []byte, r io.Reader, bitsPerChannel, channels int) error {
	payload, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	return encodeGrouped(m, []Layer{{Pass: pass, Payload: payload}}, bitsPerChannel, channels, true, nil)
}

// EncodeParallel is Encode with the payload written by a parallel worker
// pool. The on-image layout is identical to Encode, so Decode and
// DecodeParallel both read it. Carrier types and settings are validated as in
// Encode.
func EncodeParallel(m draw.Image, pass []byte, r io.Reader, bitsPerChannel, channels int) error {
	return encodeFull(m, pass, r, bitsPerChannel, channels, true, nil)
}

// writeStreamParallel is writeStream with the padded block written by a
// parallel worker pool in pixel-aligned chunks, then the length field and the
// tag written sequentially. The container starts at stream byte s.start/8
// (16 in the full layout, 0 in the grouped one).
func writeStreamParallel(m draw.Image, keys mainKeys, s stream, padded []byte,
	bitsPerChannel, channels int) error {
	points := s.order
	lengthOffset := s.start / 8
	payloadOffset := lengthOffset + 4

	alignment := lcmBytes(8, channels*bitsPerChannel)
	chunkSize := alignment * 1024

	// Pre-compute HMAC over the full padded block before dispatching workers.
	hashFn := hmac.New(sha256.New, keys.macKey)
	hashFn.Write(padded)
	tag := hashFn.Sum(nil)

	numWorkers := runtime.GOMAXPROCS(0)
	jobChan := make(chan encJob, numWorkers*2)
	errChan := make(chan error, numWorkers)

	// abort is closed by the first worker to fail, so the dispatch loop below
	// cannot block forever writing to jobChan after every worker has exited.
	abort := make(chan struct{})
	var abortOnce sync.Once
	fail := func(err error) {
		errChan <- err
		abortOnce.Do(func() { close(abort) })
	}

	var wg sync.WaitGroup
	for i := 0; i < numWorkers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			adapter, werr := newWorkerStack(m, keys, points, bitsPerChannel, channels, true)
			if werr != nil {
				fail(werr)
				return
			}
			for job := range jobChan {
				if _, serr := adapter.Seek(job.streamOffset, io.SeekStart); serr != nil {
					fail(serr)
					return
				}
				if _, werr2 := adapter.Write(job.data); werr2 != nil {
					fail(werr2)
					return
				}
			}
		}()
	}

	// Dispatch the padded block in pixel-aligned chunks, starting at the byte
	// where the payload begins. The first chunk absorbs the header's
	// misalignment so no two workers ever share a pixel. The block is usually a
	// bucket much smaller than the carrier (see paddedSize), possibly smaller
	// than one chunk; the loop then sends a single, clipped job.
	totalLen := int64(len(padded))
	shift := firstChunkShiftAt(channels*bitsPerChannel, payloadOffset*8)
	var offset int64
dispatch:
	for offset < totalLen {
		size := int64(chunkSize)
		if offset == 0 {
			size += shift
		}
		if offset+size > totalLen {
			size = totalLen - offset
		}
		chunk := make([]byte, size)
		copy(chunk, padded[offset:offset+size])
		select {
		case jobChan <- encJob{streamOffset: payloadOffset + offset, data: chunk}:
			offset += size
		case <-abort:
			break dispatch
		}
	}
	close(jobChan)
	wg.Wait()

	select {
	case werr := <-errChan:
		return werr
	default:
	}

	// Post-parallel sequential writes: container length field and HMAC. Both
	// run after wg.Wait(), so although each may share a pixel with the payload
	// region, no concurrent writer can clobber it. In the full layout the salt
	// region (bytes 0–15) was written by prepareEncode.
	seqAdapter, err := newWorkerStack(m, keys, points, bitsPerChannel, channels, true)
	if err != nil {
		return err
	}

	if _, err = seqAdapter.Seek(lengthOffset, io.SeekStart); err != nil {
		return err
	}
	lenBuf := make([]byte, 4)
	binary.LittleEndian.PutUint32(lenBuf, uint32(totalLen))
	if _, err = seqAdapter.Write(lenBuf); err != nil {
		return err
	}

	if _, err = seqAdapter.Seek(payloadOffset+totalLen, io.SeekStart); err != nil {
		return err
	}
	_, err = seqAdapter.Write(tag)
	return err
}

// DecodeParallel is Decode with each layout's container read by a parallel
// worker pool. It reads every image Decode reads. Carrier types and settings
// are validated as in Decode.
func DecodeParallel(m draw.Image, pass []byte, bitsPerChannel, channels int) ([]byte, error) {
	return decode(m, pass, bitsPerChannel, channels, readStreamParallel)
}

// readStreamParallel is readStream with the padded block and tag read by a
// parallel worker pool. It returns the authenticated padded block.
func readStreamParallel(m draw.Image, keys mainKeys, s stream, maxPadded int64,
	bitsPerChannel, channels int) ([]byte, error) {
	points := s.order
	lengthOffset := s.start / 8
	payloadOffset := lengthOffset + 4

	// Read the 4-byte container length field.
	seqAdapter, err := newWorkerStack(m, keys, points, bitsPerChannel, channels, false)
	if err != nil {
		return nil, err
	}
	if _, err = seqAdapter.Seek(lengthOffset, io.SeekStart); err != nil {
		return nil, err
	}
	lenBuf := make([]byte, 4)
	if _, err = io.ReadFull(seqAdapter, lenBuf); err != nil {
		return nil, fmt.Errorf("failed to read payload length: %w", err)
	}
	payloadLen := int64(binary.LittleEndian.Uint32(lenBuf))

	// The length field is decrypted but not yet authenticated, so a wrong
	// password yields an essentially random uint32. Reject anything the carrier
	// could not hold rather than allocating up to 4 GiB on it.
	if payloadLen > maxPadded {
		return nil, fmt.Errorf(
			"payload length %d exceeds maximum %d: wrong password or corrupt image",
			payloadLen, maxPadded)
	}

	// Allocate buffer for padded data + HMAC tag.
	totalRemaining := payloadLen + 32
	decryptedBuf := make([]byte, totalRemaining)

	alignment := lcmBytes(8, channels*bitsPerChannel)
	chunkSize := int64(alignment * 1024)

	numWorkers := runtime.GOMAXPROCS(0)
	jobChan := make(chan decJob, numWorkers*2)
	errChan := make(chan error, numWorkers)

	abort := make(chan struct{})
	var abortOnce sync.Once
	fail := func(err error) {
		errChan <- err
		abortOnce.Do(func() { close(abort) })
	}

	var wg sync.WaitGroup
	for i := 0; i < numWorkers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			adapter, werr := newWorkerStack(m, keys, points, bitsPerChannel, channels, false)
			if werr != nil {
				fail(werr)
				return
			}
			for job := range jobChan {
				if _, serr := adapter.Seek(job.streamOffset, io.SeekStart); serr != nil {
					fail(serr)
					return
				}
				if _, rerr := io.ReadFull(adapter, job.dest); rerr != nil {
					fail(rerr)
					return
				}
			}
		}()
	}

	// Dispatch chunks starting at the byte where the payload begins, after the
	// length field. Decode workers only read, so they cannot clobber each
	// other, but the same shift as writeStreamParallel keeps the two dispatch
	// loops symmetric.
	shift := firstChunkShiftAt(channels*bitsPerChannel, payloadOffset*8)
	var offset int64
dispatch:
	for offset < totalRemaining {
		size := chunkSize
		if offset == 0 {
			size += shift
		}
		if offset+size > totalRemaining {
			size = totalRemaining - offset
		}
		dest := decryptedBuf[offset : offset+size]
		select {
		case jobChan <- decJob{streamOffset: payloadOffset + offset, dest: dest}:
			offset += size
		case <-abort:
			break dispatch
		}
	}
	close(jobChan)
	wg.Wait()

	select {
	case werr := <-errChan:
		return nil, werr
	default:
	}

	// Verify HMAC over the full padded block.
	mac := hmac.New(sha256.New, keys.macKey)
	mac.Write(decryptedBuf[:payloadLen])
	expected := mac.Sum(nil)
	if !hmac.Equal(expected, decryptedBuf[payloadLen:]) {
		return nil, fmt.Errorf("checksum validation failed")
	}

	return decryptedBuf[:payloadLen], nil
}
