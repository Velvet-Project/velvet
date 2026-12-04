package storage

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestCatalogDiscoveryFindsScannerFolderTargets(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := Open(ctx, Config{DSN: testDSN(t)})
	if err != nil {
		t.Fatalf("open folder discovery database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, CreateLibraryParams{Name: "Folders"})
	if err != nil {
		t.Fatalf("create folder discovery library: %v", err)
	}
	source, err := database.CreateLibrarySource(ctx, CreateLibrarySourceParams{LibraryID: library.ID,
		Name: "Pictures", Kind: LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatalf("create folder discovery source: %v", err)
	}
	now := time.Now().UTC()
	galleryID, err := newUUIDv7()
	if err != nil {
		t.Fatalf("create folder gallery identity: %v", err)
	}
	_, err = database.sql.ExecContext(ctx, database.bind(`INSERT INTO catalog_galleries
		(id,library_id,identity_namespace,identity_key,name,description,gallery_kind,origin_digest,created_at,updated_at)
		VALUES (?,?,?,?,?,?,?,?,?,?)`), galleryID, library.ID, "scanner-folder", "portraits",
		"Portraits", "", GalleryFolder, strings.Repeat("a", 64), formatTime(now), formatTime(now))
	if err != nil {
		t.Fatalf("insert folder gallery: %v", err)
	}
	_, err = database.sql.ExecContext(ctx, database.bind(`INSERT INTO scanner_folder_galleries
		(gallery_id,source_id,directory_path) VALUES (?,?,?)`), galleryID, source.ID, "performers/alex")
	if err != nil {
		t.Fatalf("insert scanner folder mapping: %v", err)
	}
	page, err := database.SearchCatalog(ctx, SearchCatalogParams{LibraryID: library.ID,
		Query: "performers/alex", QueryMode: "equals", Kinds: []DiscoveryKind{DiscoveryFolder}, Limit: 10})
	if err != nil || len(page.Items) != 1 || page.Items[0].ID != galleryID || page.Counts[0].Total != 1 {
		t.Fatalf("folder discovery failed: %#v, %v", page, err)
	}
}

func TestFileLocationBrowseIsBoundedAndCursorStable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := Open(ctx, Config{DSN: testDSN(t)})
	if err != nil {
		t.Fatalf("open file page database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, CreateLibraryParams{Name: "Files"})
	if err != nil {
		t.Fatalf("create file page library: %v", err)
	}
	source, err := database.CreateLibrarySource(ctx, CreateLibrarySourceParams{LibraryID: library.ID,
		Name: "Media", Kind: LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatalf("create file page source: %v", err)
	}
	now := time.Now().UTC()
	observed := make([]ObservedFile, 205)
	for index := range observed {
		observed[index] = ObservedFile{LibraryID: library.ID, SourceID: source.ID,
			RelativePath: fmt.Sprintf("scenes/%03d.mp4", index), SHA256: strings.Repeat("a", 64),
			Size: 1, ModifiedAt: now, ObservedAt: now}
	}
	if err := database.CommitObservedFiles(ctx, observed); err != nil {
		t.Fatalf("inventory paged files: %v", err)
	}
	first, err := database.ListFileLocationsPage(ctx, library.ID, time.Time{}, "", 200)
	if err != nil || len(first.Items) != 200 || !first.HasMore || first.Total != 205 {
		t.Fatalf("first file page is not bounded: %#v, %v", first, err)
	}
	last := first.Items[len(first.Items)-1]
	second, err := database.ListFileLocationsPage(ctx, library.ID, last.CreatedAt, last.ID, 200)
	if err != nil || len(second.Items) != 5 || second.HasMore || second.Total != 205 {
		t.Fatalf("second file page is not stable: %#v, %v", second, err)
	}
}
