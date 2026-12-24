package scanner

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/fingerprint"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestCephScanSnapshotMatchesIdentity(t *testing.T) {
	file, err := os.Create(filepath.Join(t.TempDir(), "video.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err = file.Truncate(largeCephFile + 129); err != nil {
		t.Fatal(err)
	}
	info, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	observer := sha256.New()
	calls := 0
	waiting := false
	task := scanTask{source: storage.LibrarySource{VRLibrary: true}, viewerWaiting: func() bool { return waiting },
		beginSnapshot: func(os.FileInfo) (io.Writer, func(string)) {
			calls++
			return observer, func(digest string) {
				if digest == "" || digest != hex.EncodeToString(observer.Sum(nil)) {
					t.Fatal("snapshot differs from hashed bytes")
				}
			}
		},
	}
	reader := gatedHashReader{ReadSeeker: file, ctx: t.Context(), gate: &scanReadGate{}}
	task.snapshotReader(reader, info) // local disk
	reader.ceph = &cephHashWindow{size: info.Size()}
	waiting = true
	task.snapshotReader(reader, info)
	waiting = false
	task.source.VRLibrary = false
	task.snapshotReader(reader, info)
	task.source.VRLibrary = true
	source, finish := task.snapshotReader(reader, info)
	if finish == nil || calls != 1 {
		t.Fatalf("snapshot admissions %d", calls)
	}
	hashes, err := fingerprint.ComputeCheap(t.Context(), source, info.Size(), true)
	if err != nil {
		t.Fatal(err)
	}
	finish(hashes.SHA256)
	if reader.ceph.offset != info.Size() {
		t.Fatal("did not consume exactly the gated pass")
	}
	plain, err := fingerprint.ComputeCheap(t.Context(), file, info.Size(), true)
	if err != nil || hashes != plain {
		t.Fatalf("changed scanner identity %v %v: %v", hashes, plain, err)
	}
}
