package fingerprint

import (
	"context"
	"crypto/md5" // #nosec G501 -- MD5 is an interoperability fingerprint, never an authority or credential hash.
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
)

const openSubtitlesChunkSize int64 = 64 * 1024

var (
	ErrInvalidSize = errors.New("fingerprint size is invalid")
	ErrSizeChanged = errors.New("media size changed while fingerprinting")
)

type CheapResult struct {
	SHA256 string
	MD5    string
	OSHash string
}

// ComputeCheap performs one bounded, cancelable full-file pass for Velvet's
// authoritative SHA-256, the optional Stash-compatible MD5, and the
// OpenSubtitles/Stash OSHash. Each byte is read once: the OSHash head and tail
// chunks are copied out of the same stream the other hashes consume, at the
// offsets fixed by size, so a source whose length differs from size fails with
// ErrSizeChanged rather than hashing a stale tail.
func ComputeCheap(ctx context.Context, source io.ReadSeeker, size int64, includeMD5 bool) (CheapResult, error) {
	if size < 0 {
		return CheapResult{}, ErrInvalidSize
	}
	if _, err := source.Seek(0, io.SeekStart); err != nil {
		return CheapResult{}, fmt.Errorf("seek fingerprint source: %w", err)
	}
	sha := sha256.New()
	oshash := newOpenSubtitlesCapture(size)
	writers := []io.Writer{sha, oshash}
	var legacyMD5 hash.Hash
	if includeMD5 {
		legacyMD5 = md5.New() // #nosec G401 -- compatibility-only evidence.
		writers = append(writers, legacyMD5)
	}
	written, err := copyContext(ctx, io.MultiWriter(writers...), source, size)
	if err != nil {
		return CheapResult{}, fmt.Errorf("hash media: %w", err)
	}
	if written != size {
		return CheapResult{}, ErrSizeChanged
	}
	oshashValue, err := openSubtitlesSum(size, oshash.head, oshash.tail)
	if err != nil {
		return CheapResult{}, err
	}
	result := CheapResult{SHA256: hex.EncodeToString(sha.Sum(nil)), OSHash: oshashValue}
	if legacyMD5 != nil {
		result.MD5 = hex.EncodeToString(legacyMD5.Sum(nil))
	}
	return result, nil
}

// OpenSubtitlesHash implements the OSHash algorithm used by Stash for cheap
// interoperability. It is evidence only; SHA-256 remains the byte identity.
func OpenSubtitlesHash(source io.ReadSeeker, size int64) (string, error) {
	if size <= 8 {
		return "", errOpenSubtitlesTooShort
	}
	chunkSize := openSubtitlesChunk(size)
	head := make([]byte, chunkSize)
	tail := make([]byte, chunkSize)
	if _, err := source.Seek(0, io.SeekStart); err != nil {
		return "", fmt.Errorf("seek oshash head: %w", err)
	}
	if _, err := io.ReadFull(source, head); err != nil {
		return "", fmt.Errorf("read oshash head: %w", err)
	}
	if _, err := source.Seek(-chunkSize, io.SeekEnd); err != nil {
		return "", fmt.Errorf("seek oshash tail: %w", err)
	}
	if _, err := io.ReadFull(source, tail); err != nil {
		return "", fmt.Errorf("read oshash tail: %w", err)
	}
	return openSubtitlesSum(size, head, tail)
}

var errOpenSubtitlesTooShort = fmt.Errorf("%w: oshash requires more than 8 bytes", ErrInvalidSize)

// openSubtitlesChunk is the OpenSubtitles chunk length for a file of size
// bytes: at most 64 KiB, floored to a whole number of 64-bit words.
func openSubtitlesChunk(size int64) int64 {
	return min(openSubtitlesChunkSize, max(size, 0)) / 8 * 8
}

// openSubtitlesSum adds the file size and every little-endian 64-bit word of
// the head chunk (bytes [0, chunk)) and the tail chunk (bytes
// [size-chunk, size)), wrapping at 64 bits. When the chunks overlap, as they
// do below 128 KiB, the shared words are counted twice, as Stash does.
func openSubtitlesSum(size int64, head, tail []byte) (string, error) {
	if size <= 8 {
		return "", errOpenSubtitlesTooShort
	}
	sum := uint64(size)
	for offset := 0; offset < len(head); offset += 8 {
		sum += binary.LittleEndian.Uint64(head[offset : offset+8])
		sum += binary.LittleEndian.Uint64(tail[offset : offset+8])
	}
	return fmt.Sprintf("%016x", sum), nil
}

// openSubtitlesCapture is an io.Writer that keeps the OSHash head and tail
// chunks of a stream expected to be exactly size bytes long. Bytes past size
// are ignored; the caller rejects such a stream by its written length.
type openSubtitlesCapture struct {
	size      int64
	tailStart int64
	offset    int64
	head      []byte
	tail      []byte
}

func newOpenSubtitlesCapture(size int64) *openSubtitlesCapture {
	chunkSize := openSubtitlesChunk(size)
	return &openSubtitlesCapture{
		size:      size,
		tailStart: size - chunkSize,
		head:      make([]byte, chunkSize),
		tail:      make([]byte, chunkSize),
	}
}

func (capture *openSubtitlesCapture) Write(buffer []byte) (int, error) {
	start := capture.offset
	end := start + int64(len(buffer))
	if start < int64(len(capture.head)) {
		copy(capture.head[start:], buffer)
	}
	if end > capture.tailStart && start < capture.size {
		from := max(start, capture.tailStart)
		copy(capture.tail[from-capture.tailStart:], buffer[from-start:])
	}
	capture.offset = end
	return len(buffer), nil
}

func copyContext(ctx context.Context, destination io.Writer, source io.Reader, size int64) (int64, error) {
	// Keep the sequential read size bounded without allocating a large buffer for
	// small inputs. Still read through EOF to detect growth or truncation.
	const chunk = 128 << 10
	if size >= 8<<20 {
		return copyLarge(ctx, destination, source)
	}
	buffer := make([]byte, max(1, min(size, chunk)))
	var written int64
	for {
		if err := ctx.Err(); err != nil {
			return written, err
		}
		read, readErr := source.Read(buffer)
		if read > 0 {
			count, writeErr := destination.Write(buffer[:read])
			written += int64(count)
			if writeErr != nil {
				return written, writeErr
			}
			if count != read {
				return written, io.ErrShortWrite
			}
		}
		if errors.Is(readErr, io.EOF) {
			return written, nil
		}
		if readErr != nil {
			return written, readErr
		}
	}
}

// copyLarge overlaps a single sequential read with digesting the preceding
// chunk. The unbuffered handoff guarantees the writer has finished with the
// older buffer before it is reused. Reads still pass through the playback
// gate one at a time. Join the writer even on cancellation or a short file.
func copyLarge(ctx context.Context, dst io.Writer, src io.Reader) (int64, error) {
	chunks := make(chan []byte)
	done := make(chan error, 1)
	go func() {
		for b := range chunks {
			n, err := dst.Write(b)
			if err != nil {
				done <- err
				return
			}
			if n != len(b) {
				done <- io.ErrShortWrite
				return
			}
		}
		done <- nil
	}()

	buf, next := make([]byte, 128<<10), make([]byte, 128<<10)
	var total int64
	var err error
	for err == nil {
		if err = ctx.Err(); err != nil {
			break
		}
		var n int
		n, err = src.Read(buf)
		if n > 0 {
			select {
			case chunks <- buf[:n]:
				total += int64(n)
				buf, next = next, buf
			case writeErr := <-done:
				return total, writeErr
			}
		}
	}
	close(chunks)
	if writeErr := <-done; writeErr != nil {
		return total, writeErr
	}
	if errors.Is(err, io.EOF) {
		return total, ctx.Err()
	}
	return total, err
}
