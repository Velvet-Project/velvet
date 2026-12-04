package storage

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"sync/atomic"
	"testing"
	"time"
)

// countingConnector counts the statements database/sql sends to the
// underlying driver, so a test can prove a read path's query count.
type countingConnector struct {
	dsn        string
	driver     driver.Driver
	statements *atomic.Int64
}

func (connector countingConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := connector.driver.Open(connector.dsn)
	if err != nil {
		return nil, err
	}
	return countingConn{Conn: conn, statements: connector.statements}, nil
}

func (connector countingConnector) Driver() driver.Driver { return connector.driver }

type countingConn struct {
	driver.Conn
	statements *atomic.Int64
}

func (conn countingConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	queryer, ok := conn.Conn.(driver.QueryerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	rows, err := queryer.QueryContext(ctx, query, args)
	if err != driver.ErrSkip {
		conn.statements.Add(1)
	}
	return rows, err
}

func (conn countingConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	conn.statements.Add(1)
	if preparer, ok := conn.Conn.(driver.ConnPrepareContext); ok {
		return preparer.PrepareContext(ctx, query)
	}
	return conn.Conn.Prepare(query)
}

// Browse resolves every scene claim family in bulk per page: the
// number of statements a browse page or summary page issues does not grow with
// the number of scenes on it.
func TestSceneBrowseResolvesClaimsInBulkPerPage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := testDSN(t)
	database, err := Open(ctx, Config{DSN: path})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, CreateLibraryParams{Name: "Bulk browse"})
	if err != nil {
		t.Fatal(err)
	}
	source, err := database.CreateLibrarySource(ctx, CreateLibrarySourceParams{LibraryID: library.ID, Name: "Bulk",
		Kind: LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	provider, err := database.CreateMetadataProvider(ctx, CreateMetadataProviderParams{LibraryID: library.ID,
		Key: "bulk", Name: "Bulk", Version: "1", AllowedFields: []string{"description", "director", "urls"}})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	sceneIDs := []string{}
	for index := range 6 {
		relativePath := fmt.Sprintf("bulk-%d.mp4", index)
		if err := database.CommitObservedFiles(ctx, []ObservedFile{{LibraryID: library.ID, SourceID: source.ID,
			RelativePath: relativePath, SHA256: fmt.Sprintf("%064x", index+1), Size: 1, ModifiedAt: now,
			ObservedAt: now}}); err != nil {
			t.Fatal(err)
		}
		locations, err := database.ListFileLocations(ctx, library.ID)
		if err != nil {
			t.Fatal(err)
		}
		graph, err := database.CreateCanonicalSceneGraph(ctx, CreateCanonicalSceneGraphParams{LibraryID: library.ID,
			Title: relativePath, Editions: []CreateEditionParams{{Name: "Original", Presentations: []CreatePresentationParams{{
				Kind: "flat", Projection: "rectilinear", StereoLayout: "mono", EyeOrder: "not_applicable",
				FlatViewMode: "native", Renditions: []CreateRenditionParams{{BlobID: locations[len(locations)-1].BlobID,
					Label: "1080p"}}}}}}})
		if err != nil {
			t.Fatal(err)
		}
		if err := database.AccumulateSceneMetadataClaims(ctx, provider.ID, graph.Scene.ID, []ProviderMetadataClaim{
			{Field: "description", ValueJSON: json.RawMessage(`"Provider"`), EvidenceJSON: json.RawMessage(`{}`),
				Confidence: 1, Authority: 10, ObservedAt: now},
			{Field: "urls", ValueJSON: json.RawMessage(`["https://bulk.example/1"]`), EvidenceJSON: json.RawMessage(`{}`),
				Confidence: 1, Authority: 10, ObservedAt: now}}); err != nil {
			t.Fatal(err)
		}
		sceneIDs = append(sceneIDs, graph.Scene.ID)
	}

	statements := &atomic.Int64{}
	counted := sql.OpenDB(countingConnector{dsn: path, driver: database.sql.Driver(), statements: statements})
	counted.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = counted.Close() })
	original := database.sql
	database.sql = counted
	t.Cleanup(func() { database.sql = original })

	count := func(label string, read func() int) int64 {
		t.Helper()
		statements.Store(0)
		if got := read(); got == 0 {
			t.Fatalf("%s returned no scenes", label)
		}
		if statements.Load() == 0 {
			t.Fatalf("%s: the statement counter saw nothing", label)
		}
		return statements.Load()
	}
	page := func(ids []string) func() int {
		return func() int {
			result, err := database.ListScenesPage(ctx, ListScenesPageParams{LibraryID: library.ID, SceneIDs: ids, Limit: 50})
			if err != nil {
				t.Fatal(err)
			}
			for _, scene := range result.Items {
				if scene.Description != "Provider" || len(scene.URLs) != 1 {
					t.Fatalf("browse did not resolve scene claims: %#v", scene)
				}
			}
			return len(result.Items)
		}
	}
	summaries := func(ids []string) func() int {
		return func() int {
			result, err := database.ListSceneSummaries(ctx, ids)
			if err != nil {
				t.Fatal(err)
			}
			return len(result)
		}
	}
	if one, all := count("one-scene page", page(sceneIDs[:1])), count("six-scene page", page(sceneIDs)); one != all {
		t.Fatalf("browse page issues per-scene statements: %d for one scene, %d for six", one, all)
	}
	if one, all := count("one-scene summary", summaries(sceneIDs[:1])), count("six-scene summary", summaries(sceneIDs)); one != all {
		t.Fatalf("browse summary issues per-scene statements: %d for one scene, %d for six", one, all)
	}
}
