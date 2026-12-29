package storage_test

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/testsupport/pgtest"
	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"
	_ "github.com/jackc/pgx/v5/stdlib"
)

// Benchmarks in this file feed scripts/perf/go-bench-check.sh. They report
// allocations, which gate CI; wall-clock time is informational only. Each
// benchmark loop is a fixed, read-only workload over a seeded catalog.

const (
	benchmarkSceneCount     = 2000
	benchmarkScenePageSize  = 60
	benchmarkPerformerCount = 400
)

type benchmarkCatalog struct {
	database *storage.Database
	library  storage.Library
	subject  string
	err      error
}

var (
	benchmarkCatalogOnce    sync.Once
	benchmarkCatalogFixture benchmarkCatalog
	benchmarkCatalogRoot    string
	// benchmarkCatalogDrop drops the catalog's database after the run.
	benchmarkCatalogDrop func()
)

func TestMain(m *testing.M) {
	code := m.Run()
	if benchmarkCatalogFixture.database != nil {
		_ = benchmarkCatalogFixture.database.Close()
	}
	if benchmarkCatalogDrop != nil {
		benchmarkCatalogDrop()
	}
	if benchmarkCatalogRoot != "" {
		_ = os.RemoveAll(benchmarkCatalogRoot)
	}
	os.Exit(code)
}

// sharedBenchmarkCatalog seeds one catalog per process: Go calls each
// benchmark function several times while it sizes b.N, and reseeding 2,000
// scenes on every call would dominate the run.
func sharedBenchmarkCatalog(b *testing.B) benchmarkCatalog {
	b.Helper()
	benchmarkCatalogOnce.Do(func() {
		benchmarkCatalogFixture = seedBenchmarkCatalog()
	})
	if benchmarkCatalogFixture.err != nil {
		b.Fatalf("seed benchmark catalog: %v", benchmarkCatalogFixture.err)
	}
	return benchmarkCatalogFixture
}

func seedBenchmarkCatalog() benchmarkCatalog {
	ctx := context.Background()
	root, err := os.MkdirTemp("", "velvet-storage-bench-")
	if err != nil {
		return benchmarkCatalog{err: err}
	}
	benchmarkCatalogRoot = root
	dsn, drop, err := pgtest.CreateClone(ctx, "velvet_bench_", storagetest.TemplateKey(), storagetest.BuildTemplate)
	if err != nil {
		return benchmarkCatalog{err: err}
	}
	benchmarkCatalogDrop = drop
	database, err := storage.Open(ctx, storage.Config{DSN: dsn})
	if err != nil {
		return benchmarkCatalog{err: err}
	}
	fixture := benchmarkCatalog{database: database, subject: storage.SubjectDigest("bench-user")}
	fail := func(err error) benchmarkCatalog { fixture.err = err; return fixture }
	fixture.library, err = database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Benchmark library"})
	if err != nil {
		return fail(err)
	}
	mediaRoot := filepath.Join(root, "media")
	if err := os.MkdirAll(mediaRoot, 0o750); err != nil {
		return fail(err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: fixture.library.ID,
		Name: "Benchmark source", Kind: storage.LibrarySourceKindFilesystem, Locator: mediaRoot, Enabled: true})
	if err != nil {
		return fail(err)
	}
	observed := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	files := make([]storage.ObservedFile, 0, benchmarkSceneCount)
	for index := range benchmarkSceneCount {
		files = append(files, storage.ObservedFile{LibraryID: fixture.library.ID, SourceID: source.ID,
			RelativePath: fmt.Sprintf("scenes/%04d.mp4", index), SHA256: fmt.Sprintf("%064x", index+1),
			Size: int64(1_000_000 + index), ModifiedAt: observed, ObservedAt: observed, SkipInspection: true})
	}
	if err := database.CommitObservedFiles(ctx, files); err != nil {
		return fail(err)
	}
	locations, err := database.ListFileLocations(ctx, fixture.library.ID)
	if err != nil {
		return fail(err)
	}
	blobs := make(map[string]string, len(locations))
	for _, location := range locations {
		blobs[location.RelativePath] = location.BlobID
	}
	for index := range benchmarkSceneCount {
		blobID := blobs[fmt.Sprintf("scenes/%04d.mp4", index)]
		if blobID == "" {
			return fail(fmt.Errorf("missing seeded blob %d", index))
		}
		if _, err := database.CreateCanonicalSceneGraph(ctx, storage.CreateCanonicalSceneGraphParams{
			LibraryID: fixture.library.ID, Title: fmt.Sprintf("Benchmark scene %04d", index),
			Editions: []storage.CreateEditionParams{{Name: "Original", Presentations: []storage.CreatePresentationParams{{
				Kind: "flat", Projection: "rectilinear", StereoLayout: "mono", EyeOrder: "not_applicable", FlatViewMode: "native",
				Renditions: []storage.CreateRenditionParams{{BlobID: blobID, Label: "1080p", Container: "mp4",
					VideoCodec: "h264", AudioCodec: "aac", Width: 1920, Height: 1080, Bitrate: 8_000_000,
					DurationMS: int64(600_000 + index*1000)}},
			}}}},
		}); err != nil {
			return fail(err)
		}
	}
	entities := make([]storage.CreateCatalogEntityParams, 0, benchmarkPerformerCount)
	for index := range benchmarkPerformerCount {
		entities = append(entities, storage.CreateCatalogEntityParams{LibraryID: fixture.library.ID,
			Kind: storage.CatalogEntityPerformer, Name: fmt.Sprintf("Performer %04d", index)})
	}
	if _, err := database.BulkCreateCatalogEntities(ctx, entities); err != nil {
		return fail(err)
	}
	falseValue, smallLimit := false, int64(10)
	classes := []string{"stream", "original"}
	for _, scope := range []struct {
		kind, id string
		patch    storage.ClientPolicyPatch
	}{
		{"installation", "default", storage.ClientPolicyPatch{MaxDownloadItems: &smallLimit}},
		{"library", fixture.library.ID, storage.ClientPolicyPatch{GalleriesAllowed: &falseValue}},
		{"role", "user", storage.ClientPolicyPatch{AllowedRenditionClasses: &classes}},
		{"role", "admin", storage.ClientPolicyPatch{CastingAllowed: &falseValue}},
		{"subject", fixture.subject, storage.ClientPolicyPatch{DownloadsAllowed: &falseValue}},
		{"device_class", "web", storage.ClientPolicyPatch{SpatialSensingAllowed: &falseValue}},
		{"device_class", "tv", storage.ClientPolicyPatch{ImagesAllowed: &falseValue}},
	} {
		if _, err := database.UpsertClientPolicyScope(ctx, "production", scope.kind, scope.id, scope.patch, 0); err != nil {
			return fail(fmt.Errorf("seed %s policy scope: %w", scope.kind, err))
		}
	}
	// Core's background refresh would have finished the documents of so many writes.
	if _, err := database.RefreshSearchDocuments(ctx, 100); err != nil {
		return fail(err)
	}
	// Fresh statistics, so timings do not wait on autovacuum's.
	analyze, err := sql.Open("pgx", dsn)
	if err != nil {
		return fail(err)
	}
	defer analyze.Close()
	if _, err := analyze.ExecContext(ctx, "ANALYZE"); err != nil {
		return fail(err)
	}
	return fixture
}

// BenchmarkCanonicalSceneListPage reads the first 60-scene page of a
// 2,000-scene library with the default sort, as the web browse grid does.
func BenchmarkCanonicalSceneListPage(b *testing.B) {
	benchmarkScenePage(b, false)
}
func BenchmarkCanonicalSceneListPageOnly(b *testing.B) {
	benchmarkScenePage(b, true)
}
func benchmarkScenePage(b *testing.B, pageOnly bool) {
	fixture := sharedBenchmarkCatalog(b)
	ctx := context.Background()
	params := storage.ListScenesPageParams{LibraryID: fixture.library.ID, Limit: benchmarkScenePageSize, PageCountOnly: pageOnly}
	page, err := fixture.database.ListScenesPage(ctx, params)
	if err != nil || len(page.Items) != benchmarkScenePageSize {
		b.Fatalf("warm scene page = %d scenes, %v", len(page.Items), err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if _, err := fixture.database.ListScenesPage(ctx, params); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkResolveClientPolicy resolves an identity matched by six of seven
// configured scopes (installation, library, two roles, subject, device class).
func BenchmarkResolveClientPolicy(b *testing.B) {
	fixture := sharedBenchmarkCatalog(b)
	ctx := context.Background()
	input := storage.ClientPolicyContext{Environment: "production", LibraryID: fixture.library.ID,
		Roles: []string{"user", "admin"}, SubjectDigest: fixture.subject, DeviceClass: "web"}
	policy, err := fixture.database.ResolveClientPolicy(ctx, input)
	if err != nil || len(policy.AppliedScopes) != 7 {
		b.Fatalf("warm policy applied %v, %v", policy.AppliedScopes, err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if _, err := fixture.database.ResolveClientPolicy(ctx, input); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkCatalogEntityDirectory reads the full performer directory (400).
func BenchmarkCatalogEntityDirectory(b *testing.B) {
	fixture := sharedBenchmarkCatalog(b)
	ctx := context.Background()
	entities, err := fixture.database.ListCatalogEntityDirectory(ctx, fixture.library.ID, storage.CatalogEntityPerformer)
	if err != nil || len(entities) != benchmarkPerformerCount {
		b.Fatalf("warm directory = %d entities, %v", len(entities), err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if _, err := fixture.database.ListCatalogEntityDirectory(ctx, fixture.library.ID, storage.CatalogEntityPerformer); err != nil {
			b.Fatal(err)
		}
	}
}

// benchmarkSearchParams is a typical Web search page: 50 results of every
// non-physical kind, newest first. A two-character word matches at a word
// start, so "02" finds performers and scenes 0200 to 0299.
func benchmarkSearchParams(libraryID string) storage.SearchCatalogParams {
	return storage.SearchCatalogParams{LibraryID: libraryID, Query: "02", Limit: 50, Sort: "created_at", Direction: "desc",
		Kinds: []storage.DiscoveryKind{storage.DiscoveryScene, storage.DiscoveryImage, storage.DiscoveryGallery,
			storage.DiscoveryPerformer, storage.DiscoveryStudio, storage.DiscoveryTag, storage.DiscoveryGroup,
			storage.DiscoveryMarker}}
}

// BenchmarkCatalogSearchPage reads one 50-result search page with its
// result cards, as the search endpoint does.
func BenchmarkCatalogSearchPage(b *testing.B) {
	fixture := sharedBenchmarkCatalog(b)
	ctx := context.Background()
	params := benchmarkSearchParams(fixture.library.ID)
	search := func() error {
		page, err := fixture.database.SearchCatalog(ctx, params)
		if err != nil {
			return err
		}
		if len(page.Items) != 50 {
			return fmt.Errorf("search page = %d results", len(page.Items))
		}
		_, _, err = fixture.database.DiscoveryCards(ctx, func() (context.Context, context.CancelFunc) { return context.WithCancel(ctx) }, fixture.library.ID, page.Items)
		return err
	}
	if err := search(); err != nil {
		b.Fatalf("warm search page: %v", err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if err := search(); err != nil {
			b.Fatal(err)
		}
	}
}
