package fingerprint_test

import (
	"bytes"
	"context"
	"crypto/md5" // #nosec G501 -- optional interoperability evidence.
	"crypto/sha256"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/fingerprint"
)

func TestLargeFileRead(t *testing.T) {
	data := boundaryPayload(8<<20 + 101)
	size := int64(len(data))
	media := &countingSource{data: data, maxRead: 90127}
	got, err := fingerprint.ComputeCheap(t.Context(), media, size, true)
	osHash, osErr := fingerprint.OpenSubtitlesHash(bytes.NewReader(data), size)
	if err != nil || osErr != nil || got.OSHash != osHash || got.SHA256 != fmt.Sprintf("%x", sha256.Sum256(data)) || got.MD5 != fmt.Sprintf("%x", md5.Sum(data)) || media.bytesRead != size {
		t.Fatalf("large file digest mismatch: %v %v %v bytes=%d", got, err, osErr, media.bytesRead)
	}
	for _, delta := range []int64{-1, 1} {
		if _, err := fingerprint.ComputeCheap(t.Context(), bytes.NewReader(data), size+delta, false); !errors.Is(err, fingerprint.ErrSizeChanged) {
			t.Fatal(err)
		}
	}
	failure := errors.New("read error")
	if _, err := fingerprint.ComputeCheap(t.Context(), &countingSource{data: data, failErr: failure, failAfter: 1 << 20}, size, false); !errors.Is(err, failure) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	media = &countingSource{data: data, afterRead: func(s *countingSource) {
		if s.bytesRead >= 1<<20 {
			cancel()
		}
	}}
	if _, err := fingerprint.ComputeCheap(ctx, media, size, true); !errors.Is(err, context.Canceled) || media.bytesRead > 1<<20 {
		t.Fatalf("cancel: %v bytes=%d", err, media.bytesRead)
	}
}

type delayedMedia struct{ *bytes.Reader }

func (m delayedMedia) Read(b []byte) (int, error) {
	time.Sleep(time.Millisecond)
	return m.Reader.Read(b)
}

func BenchmarkLargeScan(b *testing.B) {
	data := make([]byte, 16<<20)
	for _, slow := range []bool{false, true} {
		for _, legacy := range []bool{false, true} {
			b.Run(fmt.Sprintf("delayed=%t/md5=%t", slow, legacy), func(b *testing.B) {
				b.SetBytes(int64(len(data)))
				for b.Loop() {
					reader := bytes.NewReader(data)
					var err error
					if slow {
						_, err = fingerprint.ComputeCheap(b.Context(), delayedMedia{reader}, int64(len(data)), legacy)
					} else {
						_, err = fingerprint.ComputeCheap(b.Context(), reader, int64(len(data)), legacy)
					}
					if err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}
