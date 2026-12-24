package scanner

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestScanPersistsNewChangedAndReusedCounts(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	library, err := db.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Incremental"})
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	write := func(name, contents string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("first.mp4", "first content")
	_, err = db.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID, Name: "Scenes", Kind: storage.LibrarySourceKindFilesystem, Locator: root, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	service := New(db)
	defer service.Close()
	scan := func() storage.ScanCounters {
		t.Helper()
		job, _, err := service.Start(ctx, library.ID)
		if err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			job, err = service.Get(ctx, library.ID, job.ID)
			if err != nil {
				t.Fatal(err)
			}
			if job.Status == storage.ScanJobCompleted {
				return job.Counters
			}
			if job.Status == storage.ScanJobFailed {
				t.Fatalf("scan failed: %+v", job)
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatal("scan did not finish")
		return storage.ScanCounters{}
	}
	if c := scan(); c.NewFiles != 1 || c.ChangedFiles != 0 || c.HashedFiles != 1 {
		t.Fatalf("new file: %+v", c)
	}
	if c := scan(); c.NewFiles != 0 || c.ChangedFiles != 0 || c.UnchangedFiles != 1 || c.BytesHashed != 0 {
		t.Fatalf("reuse: %+v", c)
	}
	write("first.mp4", "changed content has different size")
	write("second.mp4", "second content")
	if c := scan(); c.NewFiles != 1 || c.ChangedFiles != 1 || c.HashedFiles != 2 {
		t.Fatalf("changed and new: %+v", c)
	}
}

func TestPathScanSkipsEmptyMediaBeforeHashing(t *testing.T) {
	db, lib, src := openScannerLibrary(t, "Targeted", "empty.mp4", "playable.mkv")
	path := filepath.Join(src.Locator, "empty.mp4")
	if err := os.Truncate(path, 0); err != nil {
		t.Fatal(err)
	}
	s := newCountingScanner(db)
	defer s.Close()
	result, err := s.RunPath(t.Context(), "test-empty", lib.ID, src.Locator)
	if err != nil || result.ObservedFiles != 2 || result.HashedFiles != 1 || result.SkippedEmptyFiles != 1 || s.hashes.Load() != 1 {
		t.Fatalf("scan %#v, %v, hashes %d", result, err, s.hashes.Load())
	}
	result, err = s.RunPath(t.Context(), "test-empty-2", lib.ID, path)
	if err != nil || result.ObservedFiles != 1 || result.SkippedEmptyFiles != 1 || result.HashedFiles != 0 || s.hashes.Load() != 1 {
		t.Fatalf("empty file %#v, %v", result, err)
	}
}

func TestEmptyMediaWarningDuringVerificationAndAfterCancellation(t *testing.T) {
	ctx := t.Context()
	db, lib, src := openScannerLibrary(t, "Placeholders", "empty.mp4", "valid.mp4")
	path := filepath.Join(src.Locator, "empty.mp4")
	if err := os.Truncate(path, 0); err != nil {
		t.Fatal(err)
	}
	s := New(db)
	defer s.Close()
	s.hashFile = func(ctx context.Context, scanID, libraryID string, task scanTask) (*storage.ObservedFile, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	job, _, err := s.Start(ctx, lib.ID)
	if err != nil {
		t.Fatal(err)
	}
	running := pollScan(t, s, lib.ID, job.ID, 5*time.Second, 10*time.Millisecond, "no live warning", func(j storage.ScanJob) bool {
		return j.Phase == storage.ScanPhaseVerifying && j.Counters.EmptyFiles.Count == 1 && j.Verification != nil
	})
	if running.Verification.KnownFiles != 1 || running.Verification.VerifiedFiles != 0 || len(running.SourceErrors) != 0 {
		t.Fatalf("warning entered verification or failure totals: %+v", running)
	}
	if _, err := s.Cancel(ctx, lib.ID, job.ID); err != nil {
		t.Fatal(err)
	}
	pollScan(t, s, lib.ID, job.ID, 5*time.Second, 10*time.Millisecond, "cancel", func(j storage.ScanJob) bool { return j.Status == storage.ScanJobCancelled })
	if err := os.WriteFile(path, []byte("finished download"), 0600); err != nil {
		t.Fatal(err)
	}
	restarted := New(db)
	defer restarted.Close()
	done := runScanToEnd(t, restarted, lib.ID)
	if done.Counters.EmptyFiles.Count != 0 || done.Counters.HashedFiles != 2 {
		t.Fatalf("repaired file missed: %+v", done)
	}
}
