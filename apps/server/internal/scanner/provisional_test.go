package scanner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestProvisionalPlayJumpsBacklogOnceAndResolvesDuplicate(t *testing.T) {
	ctx := t.Context()
	db, lib, source := openScannerLibrary(t, "Priority", "a.mp4", "b.mp4", "c Studios - 2026-06-03 - Alex & Bo - Mountain Walk - [WEBDL-2160p]-XTR.mp4", "d.The.Lattice.1999.2160p.UHD.BluRay.mkv", "e.mp4", "f.mp4", "z.mp4", "poster.jpg")
	s := New(db)
	defer s.Close()
	s.workerCount = 1
	s.discoveryBatchSize = 2
	s.batchSize = 2
	waiting := make(chan struct{})
	release := sync.OnceFunc(func() { close(waiting) })
	defer release()
	order := make(chan string, 16)
	s.hashFile = func(ctx context.Context, scanID, libraryID string, task scanTask) (*storage.ObservedFile, error) {
		order <- task.relativePath
		if task.relativePath == "a.mp4" {
			select {
			case <-waiting:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return hashTask(ctx, scanID, libraryID, task)
	}
	job, _, err := s.StartSource(ctx, lib.ID, source.ID)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-time.After(4 * time.Second):
		t.Fatal("no read")
	case first := <-order:
		if first != "a.mp4" {
			t.Fatal(first)
		}
	}
	pollScan(t, s, lib.ID, job.ID, 5*time.Second, 10*time.Millisecond, "walk blocked", func(j storage.ScanJob) bool { return j.Phase == storage.ScanPhaseVerifying })
	if scenes, films := s.ScanningVideoKinds(lib.ID); !scenes || films {
		t.Fatal("first import is not reachable")
	}
	titles, err := s.ListProvisionalTitles(ctx, lib.ID, storage.ProvisionalTitleQuery{Kind: "scene", Limit: 20})
	if err != nil || len(titles) != 7 {
		t.Fatalf("provisional videos %+v err %v", titles, err)
	}
	if films, err := s.ListProvisionalTitles(ctx, lib.ID, storage.ProvisionalTitleQuery{Kind: "film", Limit: 20}); err != nil || len(films) > 0 {
		t.Fatalf("film filter: %v %v", films, err)
	}
	secondPage, err := s.ListProvisionalTitles(ctx, lib.ID, storage.ProvisionalTitleQuery{Kind: "scene", After: titles[4].ID, Limit: 2})
	if err != nil || len(secondPage) != 2 || secondPage[0].ID != titles[5].ID {
		t.Fatalf("page %+v %v", secondPage, err)
	}
	named, err := s.ListProvisionalTitles(ctx, lib.ID, storage.ProvisionalTitleQuery{Kind: "scene", Search: "mountain walk", Limit: 6})
	if err != nil || len(named) != 1 || named[0].Title != "Mountain Walk" || named[0].StudioName != "c Studios" || named[0].ReleaseDate != "2026-06-03" || named[0].Resolution != "2160p" || len(named[0].PerformerNames) != 2 {
		t.Fatalf("filename hints: %+v %v", named, err)
	}
	film, err := s.ListProvisionalTitles(ctx, lib.ID, storage.ProvisionalTitleQuery{Kind: "scene", Search: "the lattice", Limit: 6})
	if err != nil || len(film) != 1 || film[0].ReleaseYear != 1999 {
		t.Fatalf("dotted title: %+v %v", film, err)
	}
	var selected string
	for _, title := range titles {
		item, err := s.ProvisionalPlayback(ctx, lib.ID, title.ID, false)
		if err != nil {
			t.Fatal(err)
		}
		if item.RelativePath == "z.mp4" {
			selected = title.ID
		}
		if item.RelativePath == "a.mp4" && item.Status != "verifying" {
			t.Fatal(item.Status)
		}
	}
	if _, err = s.ProvisionalPlayback(ctx, "another", selected, true); !errors.Is(err, storage.ErrScanJobNotFound) {
		t.Fatal("cross-library intent", err)
	}
	for range 4 {
		item, err := s.ProvisionalPlayback(ctx, lib.ID, selected, true)
		if err != nil || item.Status != "queued" {
			t.Fatalf("priority %v %+v", err, item)
		}
	}
	release()
	done := waitForScan(t, s, lib.ID, job.ID)
	if second := <-order; second != "z.mp4" || done.Counters.HashedFiles != 8 || len(order) != 6 {
		t.Fatalf("second=%s rest=%d counts=%+v", second, len(order), done.Counters)
	}
	inspectAll(t, db)
	ready, err := s.ProvisionalPlayback(ctx, lib.ID, selected, false)
	if err != nil || ready.Status != "ready" || ready.SceneID == "" {
		t.Fatalf("resolution %v %+v", err, ready)
	}
	if scenes, err := db.ListScenesPage(ctx, storage.ListScenesPageParams{LibraryID: lib.ID, Limit: 10}); err != nil || len(scenes.Items) != 1 || scenes.Items[0].ID != ready.SceneID {
		t.Fatalf("duplicate resolution %v %+v", err, scenes)
	}
	if err := os.WriteFile(filepath.Join(source.Locator, "z.mp4"), []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	runScanToEnd(t, s, lib.ID)
	if _, err = s.ProvisionalPlayback(ctx, lib.ID, selected, true); !errors.Is(err, storage.ErrScanJobNotFound) {
		t.Fatal("stale reference", err)
	}
}

func TestProvisionalAdmissionAtCephReaderLimit(t *testing.T) {
	var p titlePriority
	p.init("scan", []storage.LibrarySource{{ID: "vr", Locator: "/media/vr"}})
	ceph := func(path string) bool { return path == "/media/vr" }
	if p.readerCount(8, ceph) != 2 || p.readerCount(1, ceph) != 1 {
		t.Fatal("picking more files than active Ceph readers delays Play")
	}
	p.sources["local"] = storage.LibrarySource{ID: "local", Locator: "/media/local"}
	if p.readerCount(8, ceph) != 8 {
		t.Fatal("limited a mixed scan")
	}
	task := scanTask{source: p.sources["vr"], relativePath: "selected.mp4"}
	p.pending = []storage.ProvisionalTitle{{ID: "selection", SourceID: "vr", RelativePath: task.relativePath}}
	title, ok := p.next(&task)
	if !ok || title.ID != "" || !p.flushImmediately(locationKey("vr", "selected.mp4")) {
		t.Fatal("ordinary turn should satisfy the pending request immediately")
	}
}
