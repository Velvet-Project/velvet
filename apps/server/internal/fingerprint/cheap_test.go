package fingerprint_test

import (
	"bytes"
	"context"
	"crypto/md5" // #nosec G501 -- MD5 is a compatibility fixture here.
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/fingerprint"
)

func TestComputeCheapReturnsAuthoritativeAndStashCompatibleFingerprints(t *testing.T) {
	payload := make([]byte, 128*1024)
	result, err := fingerprint.ComputeCheap(context.Background(), bytes.NewReader(payload), int64(len(payload)), true)
	if err != nil {
		t.Fatalf("compute cheap fingerprints: %v", err)
	}
	if result.SHA256 != "fa43239bcee7b97ca62f007cc68487560a39e19f74f3dde7486db3f98df8e471" {
		t.Fatalf("sha256 = %q", result.SHA256)
	}
	if result.MD5 != "0dfbe8aa4c20b52e1b8bf3cb6cbdf193" {
		t.Fatalf("md5 = %q", result.MD5)
	}
	if result.OSHash != "0000000000020000" {
		t.Fatalf("oshash = %q, want OpenSubtitles zero-file fixture", result.OSHash)
	}
}

func TestOpenSubtitlesHashMatchesTheStashShortFileBehavior(t *testing.T) {
	payload := []byte("123456789")
	value, err := fingerprint.OpenSubtitlesHash(bytes.NewReader(payload), int64(len(payload)))
	if err != nil {
		t.Fatalf("compute short oshash: %v", err)
	}
	if value != "716f6d6b6967656c" {
		t.Fatalf("oshash = %q, want independently worked little-endian fixture", value)
	}
}

func TestOpenSubtitlesHashMatchesStashV0311BoundaryVectors(t *testing.T) {
	// Golden values were generated independently with stashapp/stash v0.31.1
	// pkg/hash/oshash across the chunk-size and overlap boundaries.
	vectors := []struct {
		size int
		want string
	}{
		{size: 9, want: "4bfdae6419cf8544"},
		{size: 127, want: "30c34fe07706a0ad"},
		{size: 65_535, want: "2142587099b8bba1"},
		{size: 65_536, want: "300adda27b5703aa"},
		{size: 65_537, want: "c89d74400ee99d39"},
		{size: 131_071, want: "3a13eab48d6b12b2"},
		{size: 131_072, want: "d7a77d4d20fcb046"},
		{size: 200_000, want: "01dbb27c562ee8b6"},
	}
	for _, vector := range vectors {
		payload := make([]byte, vector.size)
		for index := range payload {
			payload[index] = byte((index*37 + 11) % 251)
		}
		actual, err := fingerprint.OpenSubtitlesHash(bytes.NewReader(payload), int64(vector.size))
		if err != nil {
			t.Fatalf("compute %d-byte OSHASH: %v", vector.size, err)
		}
		if actual != vector.want {
			t.Fatalf("%d-byte OSHASH = %q, want Stash v0.31.1 golden %q", vector.size, actual, vector.want)
		}
	}
}

func TestComputeCheapStopsOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := fingerprint.ComputeCheap(ctx, bytes.NewReader(make([]byte, 128*1024)), 128*1024, true)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context cancellation", err)
	}
}

// stashV0311BoundaryVectors were generated independently with
// stashapp/stash v0.31.1 pkg/hash/oshash over boundaryPayload.
var stashV0311BoundaryVectors = map[int]string{
	9:       "4bfdae6419cf8544",
	127:     "30c34fe07706a0ad",
	65_535:  "2142587099b8bba1",
	65_536:  "300adda27b5703aa",
	65_537:  "c89d74400ee99d39",
	131_071: "3a13eab48d6b12b2",
	131_072: "d7a77d4d20fcb046",
	200_000: "01dbb27c562ee8b6",
}

func boundaryPayload(size int) []byte {
	payload := make([]byte, size)
	for index := range payload {
		payload[index] = byte((index*37 + 11) % 251)
	}
	return payload
}

// countingSource is an io.ReadSeeker over a byte slice that counts bytes
// read and can cap each Read at a few bytes (short reads), fail after a
// number of bytes, run a hook after each Read, or grow or shrink mid-read.
type countingSource struct {
	data      []byte
	offset    int64
	maxRead   int
	failAfter int64
	failErr   error
	afterRead func(source *countingSource)
	bytesRead int64
	readCalls int
}

func (source *countingSource) Read(buffer []byte) (int, error) {
	source.readCalls++
	if source.failErr != nil && source.bytesRead >= source.failAfter {
		return 0, source.failErr
	}
	if source.offset >= int64(len(source.data)) {
		return 0, io.EOF
	}
	if source.maxRead > 0 && len(buffer) > source.maxRead {
		buffer = buffer[:source.maxRead]
	}
	if source.failErr != nil && int64(len(buffer)) > source.failAfter-source.bytesRead {
		buffer = buffer[:source.failAfter-source.bytesRead]
	}
	count := copy(buffer, source.data[source.offset:])
	source.offset += int64(count)
	source.bytesRead += int64(count)
	if source.afterRead != nil {
		source.afterRead(source)
	}
	return count, nil
}

func (source *countingSource) Seek(offset int64, whence int) (int64, error) {
	switch whence {
	case io.SeekStart:
	case io.SeekCurrent:
		offset += source.offset
	case io.SeekEnd:
		offset += int64(len(source.data))
	default:
		return 0, errors.New("invalid whence")
	}
	if offset < 0 {
		return 0, errors.New("negative position")
	}
	source.offset = offset
	return offset, nil
}

// cheapBoundarySizes covers the 8-byte minimum, non-multiple-of-8 lengths,
// the 64 KiB chunk cap, the 128 KiB point where head and tail stop
// overlapping, and the copy buffer edges.
var cheapBoundarySizes = []int{
	9, 10, 15, 16, 17, 23, 24, 127, 128, 129,
	65_527, 65_528, 65_529, 65_535, 65_536, 65_537, 65_543, 65_544,
	131_063, 131_064, 131_065, 131_071, 131_072, 131_073, 131_079, 131_080,
	196_607, 196_608, 196_609, 200_000, 262_145, 300_001, 524_287, 524_288, 524_289, 1_048_577,
}

func TestComputeCheapMatchesIndependentHashesInOneReadPass(t *testing.T) {
	for _, size := range cheapBoundarySizes {
		payload := boundaryPayload(size)
		wantSHA := sha256.Sum256(payload)
		wantMD5 := md5.Sum(payload) // #nosec G401 -- compatibility fixture.
		wantOSHash, err := fingerprint.OpenSubtitlesHash(bytes.NewReader(payload), int64(size))
		if err != nil {
			t.Fatalf("%d bytes: reference OSHash: %v", size, err)
		}
		if golden, ok := stashV0311BoundaryVectors[size]; ok && golden != wantOSHash {
			t.Fatalf("%d bytes: reference OSHash %s, Stash golden %s", size, wantOSHash, golden)
		}
		for _, maxRead := range []int{0, 1, 3, 7, 4093} {
			if maxRead == 1 && size > 70_000 {
				continue // one-byte reads are covered on the smaller sizes
			}
			for _, includeMD5 := range []bool{true, false} {
				source := &countingSource{data: payload, maxRead: maxRead}
				result, err := fingerprint.ComputeCheap(context.Background(), source, int64(size), includeMD5)
				if err != nil {
					t.Fatalf("%d bytes, %d-byte reads: compute cheap: %v", size, maxRead, err)
				}
				if result.SHA256 != hex.EncodeToString(wantSHA[:]) {
					t.Errorf("%d bytes, %d-byte reads: SHA-256 = %s", size, maxRead, result.SHA256)
				}
				if includeMD5 && result.MD5 != hex.EncodeToString(wantMD5[:]) {
					t.Errorf("%d bytes, %d-byte reads: MD5 = %s", size, maxRead, result.MD5)
				}
				if !includeMD5 && result.MD5 != "" {
					t.Errorf("%d bytes: MD5 = %q with MD5 disabled", size, result.MD5)
				}
				if result.OSHash != wantOSHash {
					t.Errorf("%d bytes, %d-byte reads: OSHash = %s, want %s", size, maxRead, result.OSHash, wantOSHash)
				}
				if source.bytesRead != int64(size) {
					t.Errorf("%d bytes, %d-byte reads: read %d bytes, want each byte read once", size, maxRead, source.bytesRead)
				}
			}
		}
	}
}

func TestComputeCheapMatchesStashV0311BoundaryVectors(t *testing.T) {
	for size, want := range stashV0311BoundaryVectors {
		source := &countingSource{data: boundaryPayload(size), maxRead: 5}
		result, err := fingerprint.ComputeCheap(context.Background(), source, int64(size), true)
		if err != nil {
			t.Fatalf("%d bytes: compute cheap: %v", size, err)
		}
		if result.OSHash != want {
			t.Errorf("%d-byte OSHASH = %q, want Stash v0.31.1 golden %q", size, result.OSHash, want)
		}
	}
}

func TestComputeCheapRefusesFilesOfEightBytesOrFewer(t *testing.T) {
	for size := 0; size <= 8; size++ {
		_, err := fingerprint.ComputeCheap(context.Background(), bytes.NewReader(boundaryPayload(size)), int64(size), true)
		if !errors.Is(err, fingerprint.ErrInvalidSize) {
			t.Errorf("%d bytes: error = %v, want ErrInvalidSize", size, err)
		}
	}
	if _, err := fingerprint.ComputeCheap(context.Background(), bytes.NewReader(nil), -1, true); !errors.Is(err, fingerprint.ErrInvalidSize) {
		t.Errorf("negative size: error = %v, want ErrInvalidSize", err)
	}
}

func TestComputeCheapReturnsReadErrors(t *testing.T) {
	injected := errors.New("injected read failure")
	const size = 200_000
	// Fail inside the head, between head and tail, inside the tail, and on
	// the final byte.
	for _, failAfter := range []int64{0, 100, 65_536, 100_000, size - 65_536 + 3, size - 1} {
		source := &countingSource{data: boundaryPayload(size), maxRead: 4093, failAfter: failAfter, failErr: injected}
		result, err := fingerprint.ComputeCheap(context.Background(), source, size, true)
		if !errors.Is(err, injected) {
			t.Errorf("fail after %d bytes: error = %v, want injected read failure", failAfter, err)
		}
		if result != (fingerprint.CheapResult{}) {
			t.Errorf("fail after %d bytes: partial result %+v", failAfter, result)
		}
	}
}

func TestComputeCheapStopsWhenCancelledMidRead(t *testing.T) {
	const size = 300_001
	for _, cancelAfter := range []int64{1, 65_536, size - 10} {
		ctx, cancel := context.WithCancel(context.Background())
		source := &countingSource{data: boundaryPayload(size), maxRead: 4093}
		source.afterRead = func(source *countingSource) {
			if source.bytesRead >= cancelAfter {
				cancel()
			}
		}
		result, err := fingerprint.ComputeCheap(ctx, source, size, true)
		cancel()
		if !errors.Is(err, context.Canceled) {
			t.Errorf("cancel after %d bytes: error = %v, want context cancellation", cancelAfter, err)
		}
		if result != (fingerprint.CheapResult{}) {
			t.Errorf("cancel after %d bytes: partial result %+v", cancelAfter, result)
		}
	}
}

func TestComputeCheapRejectsAFileThatChangesSizeMidRead(t *testing.T) {
	const size = 200_000
	cases := map[string]func(source *countingSource){
		"grows":   func(source *countingSource) { source.data = append(source.data, boundaryPayload(9_000)...) },
		"shrinks": func(source *countingSource) { source.data = source.data[:size-9_000] },
		"grows by one byte": func(source *countingSource) {
			source.data = append(source.data, 0x5a)
		},
		"shrinks by one byte": func(source *countingSource) { source.data = source.data[:size-1] },
	}
	for name, change := range cases {
		for _, changeAfter := range []int64{1, 70_000, size - 70_000} {
			changed := false
			source := &countingSource{data: boundaryPayload(size), maxRead: 4093}
			source.afterRead = func(source *countingSource) {
				if !changed && source.bytesRead >= changeAfter {
					changed = true
					change(source)
				}
			}
			result, err := fingerprint.ComputeCheap(context.Background(), source, size, true)
			if !errors.Is(err, fingerprint.ErrSizeChanged) {
				t.Errorf("%s after %d bytes: error = %v, want ErrSizeChanged", name, changeAfter, err)
			}
			if result != (fingerprint.CheapResult{}) {
				t.Errorf("%s after %d bytes: partial result %+v", name, changeAfter, result)
			}
		}
	}
	// A stale stat size, larger or smaller than the bytes present, fails too.
	for _, declared := range []int64{size - 1, size + 1, size + 65_536} {
		_, err := fingerprint.ComputeCheap(context.Background(), bytes.NewReader(boundaryPayload(size)), declared, true)
		if !errors.Is(err, fingerprint.ErrSizeChanged) {
			t.Errorf("declared %d for %d bytes: error = %v, want ErrSizeChanged", declared, size, err)
		}
	}
}
