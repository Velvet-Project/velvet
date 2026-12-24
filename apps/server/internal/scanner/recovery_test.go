package scanner

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestRestartRewalkKeepsIdentitySkipsCommittedHashesAndReconcilesFreshPresence(t *testing.T) {
	withScanDatabase(t, func(t *testing.T, f scanDatabase) {
		ctx := t.Context()
		lib := createScanLibrary(t, f, map[string]string{"keep.mp4": "first file content", "remove.mp4": "second file content"})
		initial := New(f.db)
		runScanToEnd(t, initial, lib.id)
		if err := initial.Close(); err != nil {
			t.Fatal(err)
		}
		inspectAll(t, f.db)
		sources, err := f.db.ListLibrarySourcesByLibrary(ctx, lib.id)
		if err != nil {
			t.Fatal(err)
		}
		writeScanFile(t, lib.root, "new.mp4", "uncommitted file content")
		blocked := New(f.db)
		blocked.batchSize = 1
		blocked.discoveryBatchSize = 1
		entered := make(chan struct{}, 1)
		blocked.hashFile = func(ctx context.Context, scanID, libraryID string, task scanTask) (*storage.ObservedFile, error) {
			select {
			case entered <- struct{}{}:
			default:
			}
			<-ctx.Done()
			return nil, ctx.Err()
		}
		job, created, err := blocked.StartSource(ctx, lib.id, sources[0].ID)
		if err != nil || !created {
			t.Fatalf("start %v %v", job, err)
		}
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("never hashed")
		}
		if err := blocked.Suspend(); err != nil {
			t.Fatal(err)
		}
		active, err := f.db.GetActiveScanJob(ctx, lib.id)
		if err != nil || active.ID != job.ID || active.Status != storage.ScanJobRunning {
			t.Fatalf("lost active job: %#v %v", active, err)
		}
		// A stamp left by this attempt cannot hide an offline deletion.
		f.mutate(t, "UPDATE file_locations SET last_scan_id=? WHERE relative_path='remove.mp4'", job.ID)
		if err := os.Remove(filepath.Join(lib.root, "remove.mp4")); err != nil {
			t.Fatal(err)
		}
		another := t.TempDir()
		writeScanFile(t, another, "out-of-scope.mp4", "different source")
		if _, err := f.db.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: lib.id, Name: "Other", Kind: storage.LibrarySourceKindFilesystem, Locator: another, Enabled: true}); err != nil {
			t.Fatal(err)
		}
		resumed := newCountingScanner(f.db)
		defer resumed.Close()
		for range 2 {
			if err := resumed.Recover(ctx); err != nil {
				t.Fatal(err)
			}
		}
		done := waitForScan(t, resumed.Service, lib.id, job.ID)
		if done.SourceID != job.SourceID || done.Counters.MissingFiles != 1 || done.Counters.ObservedFiles != 2 || done.Counters.UnchangedFiles != 1 || resumed.hashes.Load() != 1 {
			t.Fatalf("recovery %#v hash passes %d", done, resumed.hashes.Load())
		}
	})
}

func TestRestartHonorsDurableCancellation(t *testing.T) {
	withScanDatabase(t, func(t *testing.T, f scanDatabase) {
		ctx := t.Context()
		lib := createScanLibrary(t, f, map[string]string{"clip.mp4": "test media bytes"})
		job, _, err := f.db.StartScanJob(ctx, lib.id)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.db.RequestScanCancellation(ctx, lib.id, job.ID); err != nil {
			t.Fatal(err)
		}
		service := newCountingScanner(f.db)
		defer service.Close()
		if err := service.Recover(ctx); err != nil {
			t.Fatal(err)
		}
		got, err := service.Get(ctx, lib.id, job.ID)
		if err != nil || got.Status != storage.ScanJobCancelled || service.hashes.Load() != 0 {
			t.Fatalf("cancelled scan resumed: %#v %v", got, err)
		}
	})
}

type gatedScanReset struct {
	*storage.Database
	entered chan struct{}
	release chan struct{}
}

func (repo gatedScanReset) RestartScanJob(ctx context.Context, job storage.ScanJob) error {
	close(repo.entered)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-repo.release:
		return repo.Database.RestartScanJob(ctx, job)
	}
}

func TestScanResetDoesNotBlockReadinessOrLoseCancellation(t *testing.T) {
	for _, action := range []string{"resume", "cancel", "suspend"} {
		t.Run(action, func(t *testing.T) {
			withScanDatabase(t, func(t *testing.T, f scanDatabase) {
				ctx := t.Context()
				lib := createScanLibrary(t, f, map[string]string{"clip.mp4": "test media bytes"})
				job, _, err := f.db.StartScanJob(ctx, lib.id)
				if err != nil {
					t.Fatal(err)
				}
				repo := gatedScanReset{f.db, make(chan struct{}), make(chan struct{})}
				service := newCountingScanner(repo)
				defer service.Suspend()
				startup, cancel := context.WithTimeout(ctx, 3*time.Second)
				defer cancel()
				if err := service.Recover(startup); err != nil {
					t.Fatal(err)
				}
				cancel()
				select {
				case <-repo.entered:
				case <-time.After(5 * time.Second):
					t.Fatal("reset never started")
				}
				if err := service.Ready(ctx); err != nil {
					t.Fatal(err)
				}
				active, created, err := service.Start(ctx, lib.id)
				if err != nil || created || active.ID != job.ID {
					t.Fatalf("lost scan reservation: %v %v %v", active.ID, created, err)
				}
				if err := service.Recover(ctx); err != nil {
					t.Fatal(err)
				}
				if service.hashes.Load() != 0 {
					t.Fatal("hashed before resetting presence")
				}
				switch action {
				case "resume":
					close(repo.release)
					if done := waitForScan(t, service.Service, lib.id, job.ID); done.Status != storage.ScanJobCompleted || service.hashes.Load() != 1 {
						t.Fatalf("did not resume: %+v", done)
					}
				case "suspend":
					if err := service.Suspend(); err != nil {
						t.Fatal(err)
					}
					active, err := f.db.GetActiveScanJob(ctx, lib.id)
					if err != nil || active.ID != job.ID {
						t.Fatalf("suspend lost scan: %v, %v", active.ID, err)
					}
				case "cancel":
					if _, err := service.Cancel(ctx, lib.id, job.ID); err != nil {
						t.Fatal(err)
					}
					service.waiters.Wait()
					got, err := f.db.GetScanJob(ctx, lib.id, job.ID)
					if err != nil || got.Status != storage.ScanJobCancelled || service.hashes.Load() != 0 {
						t.Fatalf("cancelled reset: %+v %v", got, err)
					}
				}
			})
		})
	}
}

type retryScanReset struct {
	*storage.Database
	failures chan struct{}
}

func (repo retryScanReset) RestartScanJob(ctx context.Context, job storage.ScanJob) error {
	select {
	case <-repo.failures:
		return context.DeadlineExceeded
	default:
		return repo.Database.RestartScanJob(ctx, job)
	}
}

func TestScanResetRetriesBeforeStartingWalk(t *testing.T) {
	withScanDatabase(t, func(t *testing.T, f scanDatabase) {
		ctx := t.Context()
		lib := createScanLibrary(t, f, map[string]string{"clip.mp4": "test media bytes"})
		job, _, err := f.db.StartScanJob(ctx, lib.id)
		if err != nil {
			t.Fatal(err)
		}
		repo := retryScanReset{f.db, make(chan struct{}, 1)}
		repo.failures <- struct{}{}
		service := newCountingScanner(repo)
		defer service.Suspend()
		if err := service.Recover(ctx); err != nil {
			t.Fatal(err)
		}
		done := waitForScan(t, service.Service, lib.id, job.ID)
		if len(repo.failures) != 0 || done.Status != storage.ScanJobCompleted || service.hashes.Load() != 1 {
			t.Fatalf("reset retry: %+v", done)
		}
	})
}
