package storage_test

import (
	"context"
	"errors"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestSourceScanScopeSurvivesRestartAndPreventsConflictingWork(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	config := storage.Config{DSN: storagetest.DSN(t)}
	db, err := storage.Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	library, err := db.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Scoped"})
	if err != nil {
		t.Fatal(err)
	}
	createSource := func(name string) storage.LibrarySource {
		t.Helper()
		source, err := db.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID, Name: name, Kind: storage.LibrarySourceKindFilesystem, Locator: "/media/" + name, Enabled: true})
		if err != nil {
			t.Fatal(err)
		}
		return source
	}
	first, second := createSource("first"), createSource("second")
	job, created, err := db.StartSourceScanJob(ctx, library.ID, first.ID)
	if err != nil || !created || job.SourceID != first.ID {
		t.Fatalf("start: %#v %v", job, err)
	}
	reused, created, err := db.StartSourceScanJob(ctx, library.ID, first.ID)
	if err != nil || created || reused.ID != job.ID {
		t.Fatalf("duplicate work: %#v %v", reused, err)
	}
	if _, _, err := db.StartSourceScanJob(ctx, library.ID, second.ID); !errors.Is(err, storage.ErrScanScopeConflict) {
		t.Fatalf("different location admitted: %v", err)
	}
	if _, _, err := db.StartScanJob(ctx, library.ID); !errors.Is(err, storage.ErrScanScopeConflict) {
		t.Fatalf("full scan admitted: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = storage.Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.RestartScanJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	saved, err := db.GetScanJob(ctx, library.ID, job.ID)
	if err != nil || saved.SourceID != first.ID || saved.Status != storage.ScanJobRunning {
		t.Fatalf("restart lost scope: %#v %v", saved, err)
	}
	if _, _, err := db.StartScanJob(ctx, library.ID); !errors.Is(err, storage.ErrScanScopeConflict) {
		t.Fatalf("restart lost admission: %v", err)
	}
	if _, err := db.CompleteScanJob(ctx, job.ID, library.ID, []string{first.ID}, storage.ScanCounters{}); err != nil {
		t.Fatal(err)
	}
	if _, created, err := db.StartScanJob(ctx, library.ID); err != nil || !created {
		t.Fatalf("restart did not release admission: %v", err)
	}
	if _, _, err := db.StartSourceScanJob(ctx, library.ID, first.ID); !errors.Is(err, storage.ErrScanScopeConflict) {
		t.Fatalf("location admitted during full scan: %v", err)
	}
}
