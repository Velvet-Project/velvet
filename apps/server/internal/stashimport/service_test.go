package stashimport_test

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/stashimport"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestPinnedStashExportDryRunAndImportAreOfflineCompleteAndIdempotent(t *testing.T) {
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Imported Stash"})
	if err != nil {
		t.Fatalf("create library: %v", err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{
		LibraryID: library.ID, Name: "Migrated media", Kind: storage.LibrarySourceKindFilesystem,
		Locator: "/media", Enabled: true,
	})
	if err != nil {
		t.Fatalf("create source: %v", err)
	}
	now := time.Now().UTC()
	files := []struct{ path, content string }{{"new/scenes/one.mp4", "one"}, {"new/scenes/alternate.mp4", "alternate"}}
	for _, file := range files {
		digest := sha256.Sum256([]byte(file.content))
		if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: library.ID, SourceID: source.ID,
			RelativePath: file.path, SHA256: hex.EncodeToString(digest[:]), Size: int64(len(file.content)),
			ModifiedAt: now, ObservedAt: now}}); err != nil {
			t.Fatalf("inventory %s: %v", file.path, err)
		}
	}

	providers := connectDiscoveryProviders(t, database, library.ID)
	archive := stashExportFixture(t)
	service := stashimport.NewService(database)
	request := stashimport.Request{LibraryID: library.ID, DeploymentKey: "old-home", Archive: archive,
		SourceRemap: map[string]string{"/old/media": source.ID}, PathRemap: map[string]string{"/old/media": "new"}}
	preview, err := service.Plan(ctx, request)
	if err != nil {
		t.Fatalf("plan import: %v", err)
	}
	if preview.SourceVersion != "v0.31.1" || len(preview.Creates) == 0 || len(preview.Associations) == 0 ||
		len(preview.Remaps) < 2 || len(preview.Ambiguities) == 0 || len(preview.Exclusions) == 0 ||
		len(preview.Unsupported) == 0 || preview.Snapshot.Manifest.Checksum == "" {
		t.Fatalf("dry-run omitted required decisions: %#v", preview)
	}
	request.ExpectedDigest = preview.Digest
	result, err := service.Import(ctx, request)
	if err != nil || !result.Applied {
		t.Fatalf("apply import: %#v, %v", result, err)
	}
	repeated, err := service.Import(ctx, request)
	if err != nil || !repeated.Resumed || repeated.Applied {
		t.Fatalf("repeat import was not idempotent: %#v, %v", repeated, err)
	}
	sceneID, err := database.ResolveExternalAlias(ctx, "stash:old-home:scene", "101")
	if err != nil {
		t.Fatalf("legacy scene deep-link alias was not preserved: %v", err)
	}
	if _, err := database.ResolveCatalogEntityAlias(ctx, library.ID, "stash:old-home:performer", "201"); err != nil {
		t.Fatalf("legacy performer deep-link alias was not preserved: %v", err)
	}
	graph, err := database.GetCanonicalSceneGraph(ctx, sceneID)
	if err != nil || graph.Scene.Title != "Imported scene" || len(graph.Editions[0].Presentations[0].Renditions) != 2 {
		t.Fatalf("imported canonical scene differs: %#v, %v", graph, err)
	}
	studios, err := database.ListCatalogEntities(ctx, library.ID, storage.CatalogEntityStudio)
	if err != nil {
		t.Fatal(err)
	}
	var childID string
	for _, studio := range studios {
		if studio.Name == "Studio" {
			childID = studio.ID
		}
	}
	child, err := database.GetCatalogEntityGraph(ctx, childID)
	if err != nil || child.Parent == nil || child.Parent.Name != "Parent network" {
		t.Fatalf("exported parent was dropped: %#v %v", child.Parent, err)
	}
	// The imported scene's StashDB stash_id identifies it for the provider at
	// StashDB's endpoint, whatever that provider's key; the other discovery
	// provider searches every imported scene.
	identified, err := database.ResolveExternalAlias(ctx, "stash-box:stashdb.org:scene", "external-scene")
	if err != nil || identified != sceneID {
		t.Fatalf("stash_id alias = %q, %v", identified, err)
	}
	want := map[string][]string{"privatebox": sceneIDs(t, database, library.ID),
		"mirrorbox": sceneIDs(t, database, library.ID, identified)}
	if len(want["mirrorbox"]) == 0 {
		delete(want, "mirrorbox")
	}
	if targets := discoveryTargets(t, database, providers); !reflect.DeepEqual(targets, want) {
		t.Fatalf("archive import discovery = %v, want %v", targets, want)
	}
}

func TestStashPreviewDistinguishesDiscoveredFilesAwaitingByteVerification(t *testing.T) {
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Discovered migration"})
	if err != nil {
		t.Fatalf("create library: %v", err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID,
		Name: "Media", Kind: storage.LibrarySourceKindFilesystem, Locator: "/media", Enabled: true})
	if err != nil {
		t.Fatalf("create source: %v", err)
	}
	now := time.Now().UTC()
	if err := database.CommitDiscoveredFiles(ctx, []storage.DiscoveredFile{{ScanID: "scan",
		LibraryID: library.ID, SourceID: source.ID, RelativePath: "new/scenes/one.mp4", Size: 3,
		ModifiedAt: now, ObservedAt: now}}); err != nil {
		t.Fatalf("commit discovered file: %v", err)
	}

	service := stashimport.NewService(database)
	request := stashimport.Request{LibraryID: library.ID,
		DeploymentKey: "old-home", Archive: stashExportFixture(t), SourceRemap: map[string]string{"/old/media": source.ID},
		PathRemap: map[string]string{"/old/media": "new"}}
	preview, err := service.Plan(ctx, request)
	if err != nil {
		t.Fatalf("plan import: %v", err)
	}
	found := false
	for _, action := range preview.Exclusions {
		if action.Source == "/old/media/scenes/one.mp4" &&
			action.Reason == "target path is discovered but byte verification is still pending" {
			found = true
		}
	}
	if !found {
		t.Fatalf("preview did not distinguish discovered-unverified media: %#v", preview.Exclusions)
	}
	request.ExpectedDigest = preview.Digest
	if _, err := service.Import(ctx, request); !errors.Is(err, stashimport.ErrVerificationPending) {
		t.Fatalf("pending byte verification did not block an incomplete import: %v", err)
	}
}

func TestStashArchiveImportAppliesOnlyTheExactPreviewedPlan(t *testing.T) {
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Exact archive plan"})
	if err != nil {
		t.Fatalf("create library: %v", err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID,
		Name: "Media", Kind: storage.LibrarySourceKindFilesystem, Locator: "/media", Enabled: true})
	if err != nil {
		t.Fatalf("create source: %v", err)
	}
	service := stashimport.NewService(database)
	request := stashimport.Request{LibraryID: library.ID, DeploymentKey: "old-home", Archive: stashExportFixture(t),
		SourceRemap: map[string]string{"/old/media": source.ID}, PathRemap: map[string]string{"/old/media": "first"}}
	preview, err := service.Plan(ctx, request)
	if err != nil {
		t.Fatalf("preview archive: %v", err)
	}
	request.ExpectedDigest = preview.Digest
	request.PathRemap["/old/media"] = "changed"
	if _, err := service.Import(ctx, request); !errors.Is(err, stashimport.ErrStashPreviewChanged) {
		t.Fatalf("changed archive plan was not rejected: %v", err)
	}
}

func TestStashImportRejectsWrongVersionAndNonArchiveInput(t *testing.T) {
	service := stashimport.NewService(nil)
	archive := stashExportFixtureWithVersion(t, "v0.30.0")
	_, err := service.Plan(context.Background(), stashimport.Request{LibraryID: "library", DeploymentKey: "old", Archive: archive})
	if err == nil {
		t.Fatal("unsupported Stash version was accepted")
	}
	if _, err := service.Plan(context.Background(), stashimport.Request{LibraryID: "library", DeploymentKey: "old", Archive: []byte("not sqlite or zip")}); err == nil {
		t.Fatal("non-export input was accepted")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (function roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return function(request)
}

func TestStashAPIConnectionIsReadOnlyAndProducesAnImportPlan(t *testing.T) {
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "API migration"})
	if err != nil {
		t.Fatalf("create library: %v", err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID,
		Name: "Media", Kind: storage.LibrarySourceKindFilesystem, Locator: "/media", Enabled: true})
	if err != nil {
		t.Fatalf("create source: %v", err)
	}
	mediaDigest := sha256.Sum256([]byte("connected-media"))
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: library.ID, SourceID: source.ID,
		RelativePath: "scene.mp4", SHA256: hex.EncodeToString(mediaDigest[:]), Size: 15,
		ModifiedAt: time.Now().UTC(), ObservedAt: time.Now().UTC()}}); err != nil {
		t.Fatalf("inventory connected media: %v", err)
	}

	providers := connectDiscoveryProviders(t, database, library.ID)
	operations := []string{}
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.Method != http.MethodPost || request.Header.Get("ApiKey") != "secret" {
			t.Fatalf("unexpected Stash request: %s api-key=%q", request.Method, request.Header.Get("ApiKey"))
		}
		if request.URL.Path != "/graphql" {
			t.Fatalf("Stash base URL was not normalized to GraphQL: %s", request.URL.Path)
		}
		body, _ := io.ReadAll(request.Body)
		var payload struct {
			OperationName string `json:"operationName"`
			Variables     struct {
				Page    int `json:"page"`
				PerPage int `json:"perPage"`
			} `json:"variables"`
			Query string `json:"query"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Fatalf("decode GraphQL request: %v", err)
		}
		if strings.Contains(strings.ToLower(payload.Query), "mutation") {
			t.Fatalf("migration attempted a mutation: %s", payload.Query)
		}
		if payload.OperationName != "VelvetStashConnection" &&
			(payload.Variables.PerPage == 0 || payload.Variables.PerPage > 500) {
			return &http.Response{StatusCode: http.StatusGatewayTimeout,
				Header:  http.Header{"Content-Type": []string{"application/json"}},
				Body:    io.NopCloser(strings.NewReader(`{"errors":[{"message":"upstream page timed out"}]}`)),
				Request: request}, nil
		}
		operations = append(operations, payload.OperationName)
		responses := map[string]string{
			"VelvetStashConnection": `{"data":{"version":{"version":"v0.31.1"},"configuration":{"general":{"stashes":[{"path":"/old/media"}]}}}}`,
			"VelvetStashPerformers": `{"data":{"findPerformers":{"count":1,"performers":[{"id":"p1","name":"Alex","details":"Performer","disambiguation":"","alias_list":[],"stash_ids":[]}]}}}`,
			"VelvetStashStudios":    `{"data":{"findStudios":{"count":1,"studios":[{"id":"s1","name":"Studio","details":"","aliases":[],"stash_ids":[]}]}}}`,
			"VelvetStashTags":       `{"data":{"findTags":{"count":1,"tags":[{"id":"t1","name":"Feature","description":"","aliases":[]}]}}}`,
			"VelvetStashMarkers":    `{"data":{"findSceneMarkers":{"count":0}}}`,
			"VelvetStashGroups":     `{"data":{"findGroups":{"count":0,"groups":[]}}}`,
			"VelvetStashScenes":     `{"data":{"findScenes":{"count":1,"scenes":[{"id":"1","title":"Imported over API","details":"","urls":[],"stash_ids":[],"studio":{"name":"Studio"},"performers":[{"name":"Alex"}],"tags":[{"name":"Feature"}],"files":[{"path":"/old/media/scene.mp4","duration":30,"video_codec":"h264","audio_codec":"aac","format":"mp4","width":1920,"height":1080,"bit_rate":1000}] }]}}}`,
		}
		value, ok := responses[payload.OperationName]
		if !ok {
			t.Fatalf("unexpected operation %q", payload.OperationName)
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}},
			Body: io.NopCloser(strings.NewReader(value)), Request: request}, nil
	})}
	service := stashimport.NewServiceWithHTTPClient(database, client)
	connection, err := service.TestConnection(ctx, stashimport.ConnectionRequest{Endpoint: "http://stash.local", APIKey: "secret"})
	if err != nil || connection.Version != "v0.31.1" || len(connection.MediaRoots) != 1 || connection.MediaRoots[0] != "/old/media" {
		t.Fatalf("test connection = %#v, %v", connection, err)
	}
	plan, err := service.PlanConnection(ctx, stashimport.ConnectionPlanRequest{LibraryID: library.ID,
		DeploymentKey: "old-stash", Endpoint: "http://stash.local/graphql", APIKey: "secret",
		SourceRemap: map[string]string{"/old/media": source.ID}, PathRemap: map[string]string{"/old/media": ""}})
	if err != nil {
		t.Fatalf("plan connected migration: %v", err)
	}
	if plan.SourceVersion != "v0.31.1" || len(plan.Snapshot.Scenes) != 1 || plan.Snapshot.Scenes[0].Scene.Title != "Imported over API" {
		t.Fatalf("connected plan omitted catalog data: %#v", plan)
	}
	preview := stashimport.SummarizeConnectionPlan(plan)
	if preview.Creates != len(plan.Creates) || preview.Associations != len(plan.Associations) || preview.Digest != plan.Digest {
		t.Fatalf("connected preview summary differs from plan: %#v", preview)
	}
	if len(preview.ExclusionGroups) != 0 {
		t.Fatalf("connected preview unexpectedly grouped exclusions: %#v", preview.ExclusionGroups)
	}
	applyRequest := stashimport.ConnectionApplyRequest{ConnectionPlanRequest: stashimport.ConnectionPlanRequest{
		LibraryID: library.ID, DeploymentKey: "old-stash", Endpoint: "http://stash.local/graphql", APIKey: "secret",
		SourceRemap: map[string]string{"/old/media": source.ID}, PathRemap: map[string]string{"/old/media": ""}},
		ExpectedDigest: plan.Digest}
	changedMapping := applyRequest
	changedMapping.PathRemap = map[string]string{"/old/media": "different"}
	if _, err := service.ImportConnection(ctx, changedMapping); !errors.Is(err, stashimport.ErrStashPreviewChanged) {
		t.Fatalf("changed mapping error = %v, want preview-changed", err)
	}
	result, err := service.ImportConnection(ctx, applyRequest)
	if err != nil || !result.Applied || result.SceneCount != 1 {
		t.Fatalf("apply connected migration = %#v, %v", result, err)
	}
	// The scene has no stash_ids, so each outbound discovery provider searches
	// it; the outbound-off and non-discovery providers do not.
	imported := sceneIDs(t, database, library.ID)
	want := map[string][]string{"privatebox": imported, "mirrorbox": imported}
	if targets := discoveryTargets(t, database, providers); len(imported) != 1 || !reflect.DeepEqual(targets, want) {
		t.Fatalf("connection import discovery = %v, want %v", targets, want)
	}
	if result.MetadataLookupCount != 2 {
		t.Fatalf("connection import lookups = %d, want 2", result.MetadataLookupCount)
	}
	applyRequest.ExpectedDigest = strings.Repeat("0", 64)
	if _, err := service.ImportConnection(ctx, applyRequest); !errors.Is(err, stashimport.ErrStashPreviewChanged) {
		t.Fatalf("changed connected migration error = %v, want preview-changed", err)
	}
	if len(operations) < 7 {
		t.Fatalf("expected connection plus paged catalog reads, got %v", operations)
	}
}

func TestSummarizeConnectionPlanGroupsExclusionsWithBoundedExamples(t *testing.T) {
	plan := stashimport.Plan{SourceVersion: "v0.31.1", Digest: strings.Repeat("a", 64)}
	for index := 0; index < 8; index++ {
		plan.Exclusions = append(plan.Exclusions, stashimport.Action{Kind: "file",
			Source: fmt.Sprintf("/old/media/missing-%d.mp4", index), Reason: "no explicit source/path remap"})
	}
	plan.Exclusions = append(plan.Exclusions,
		stashimport.Action{Kind: "scene", Source: "scenes/1.json", Reason: "scene has no remapped available file"},
		stashimport.Action{Kind: "scene", Source: "scenes/2.json", Reason: "scene has no remapped available file"})

	preview := stashimport.SummarizeConnectionPlan(plan)
	if preview.Exclusions != 10 || len(preview.ExclusionGroups) != 2 {
		t.Fatalf("exclusion summary = %#v", preview)
	}
	if preview.ExclusionGroups[0].Kind != "file" || preview.ExclusionGroups[0].Count != 8 ||
		len(preview.ExclusionGroups[0].Examples) != 3 {
		t.Fatalf("file exclusion group = %#v", preview.ExclusionGroups[0])
	}
	if preview.ExclusionGroups[1].Kind != "scene" || preview.ExclusionGroups[1].Count != 2 ||
		len(preview.ExclusionGroups[1].Examples) != 2 {
		t.Fatalf("scene exclusion group = %#v", preview.ExclusionGroups[1])
	}
}

func TestStashConnectionUsesShortTestAndBoundedPreviewDeadlines(t *testing.T) {
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Timeout contract"})
	if err != nil {
		t.Fatalf("create library: %v", err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{
		LibraryID: library.ID, Name: "Media", Kind: storage.LibrarySourceKindFilesystem, Locator: "/media", Enabled: true,
	})
	if err != nil {
		t.Fatalf("create source: %v", err)
	}

	connectionRequests := 0
	sawPreviewRead := false
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(request.Body)
		var payload struct {
			OperationName string `json:"operationName"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Fatalf("decode GraphQL request: %v", err)
		}
		deadline, ok := request.Context().Deadline()
		if !ok {
			t.Fatalf("Stash operation %q has no bounded deadline", payload.OperationName)
		}
		remaining := time.Until(deadline)
		if payload.OperationName == "VelvetStashConnection" {
			connectionRequests++
			if remaining < 25*time.Second || remaining > 31*time.Second {
				t.Fatalf("connection test deadline = %s, want about 30s", remaining)
			}
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}},
				Body: io.NopCloser(strings.NewReader(`{"data":{"version":{"version":"v0.31.1"},"configuration":{"general":{"stashes":[{"path":"/old/media"}]}}}}`)), Request: request}, nil
		}
		sawPreviewRead = true
		if remaining < 90*time.Second || remaining > 121*time.Second {
			t.Fatalf("connected preview deadline = %s, want about 2m", remaining)
		}
		return nil, errors.New("stop after observing preview deadline")
	})}
	service := stashimport.NewServiceWithHTTPClient(database, client)
	if _, err := service.TestConnection(ctx, stashimport.ConnectionRequest{Endpoint: "http://stash.local", APIKey: "secret"}); err != nil {
		t.Fatalf("test connection: %v", err)
	}
	_, err = service.PlanConnection(ctx, stashimport.ConnectionPlanRequest{
		LibraryID: library.ID, DeploymentKey: "old-stash", Endpoint: "http://stash.local", APIKey: "secret",
		SourceRemap: map[string]string{"/old/media": source.ID}, PathRemap: map[string]string{"/old/media": ""},
	})
	if !errors.Is(err, stashimport.ErrStashUnavailable) {
		t.Fatalf("plan connection error = %v, want unavailable sentinel after deadline observation", err)
	}
	if connectionRequests != 2 || !sawPreviewRead {
		t.Fatalf("deadline proof did not exercise both public paths: connection requests=%d preview read=%t", connectionRequests, sawPreviewRead)
	}
}

func TestStashAPIConnectionClassifiesSafeFailures(t *testing.T) {
	for _, fixture := range []struct {
		name       string
		statusCode int
		body       string
		want       error
	}{
		{name: "rejected API key", statusCode: http.StatusUnauthorized, body: `{}`, want: stashimport.ErrStashAuthentication},
		{name: "incompatible GraphQL API", statusCode: http.StatusOK, body: `{"errors":[{"message":"Cannot query field configuration"}]}`, want: stashimport.ErrStashSchema},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: fixture.statusCode, Header: http.Header{"Content-Type": []string{"application/json"}},
					Body: io.NopCloser(strings.NewReader(fixture.body)), Request: request}, nil
			})}
			service := stashimport.NewServiceWithHTTPClient(nil, client)
			_, err := service.TestConnection(context.Background(), stashimport.ConnectionRequest{
				Endpoint: "https://stash.example.test", APIKey: "secret",
			})
			if !errors.Is(err, fixture.want) {
				t.Fatalf("TestConnection() error = %v, want %v", err, fixture.want)
			}
		})
	}
}

func stashExportFixture(t *testing.T) []byte { return stashExportFixtureWithVersion(t, "v0.31.1") }

func stashExportFixtureWithVersion(t *testing.T, version string) []byte {
	t.Helper()
	files := map[string]any{
		"velvet-manifest.json": map[string]any{"stashVersion": version, "localIds": map[string]string{
			"scenes/imported.json": "101", "performers/alex.json": "201", "studios/studio.json": "301",
		}},
		"config.yml": "stashes:\n  - path: /old/media\n",
		"scenes/imported.json": map[string]any{
			"title": "Imported scene", "studio": "Studio", "performers": []string{"Alex", "Missing performer"},
			"tags": []string{"Feature"}, "files": []string{"/old/media/scenes/one.mp4", "/old/media/scenes/alternate.mp4"},
			"cover": "data:image/jpeg;base64,Y292ZXI=", "urls": []string{"https://example.invalid/scene"},
			"stash_ids":     []map[string]string{{"endpoint": "https://stashdb.org/graphql", "stash_id": "external-scene"}},
			"markers":       []map[string]string{{"title": "Moment", "seconds": "1.25", "primary_tag": "Feature"}},
			"custom_fields": map[string]any{"unsupported-object": map[string]any{"nested": true}},
		},
		"performers/alex.json": map[string]any{"name": "Alex", "details": "Imported performer",
			"stash_ids": []map[string]string{{"endpoint": "https://stashdb.org/graphql", "stash_id": "external-performer"}}},
		"performers/alex-duplicate.json": map[string]any{"name": "Alex", "details": "Duplicate performer"},
		"studios/studio.json":            map[string]any{"name": "Studio", "parent_studio": "Parent network"},
		"studios/parent.json":            map[string]any{"name": "Parent network"},
		"tags/feature.json":              map[string]any{"name": "Feature"},
		"files/one.json":                 map[string]any{"path": "/old/media/scenes/one.funscript", "type": "file"},
		"scenes/missing.json":            map[string]any{"title": "Missing scene", "files": []string{"/old/media/missing.mp4"}},
	}
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	for name, value := range files {
		entry, err := writer.Create(name)
		if err != nil {
			t.Fatalf("create fixture entry: %v", err)
		}
		if text, ok := value.(string); ok {
			_, err = entry.Write([]byte(text))
		} else {
			encoded, _ := json.Marshal(value)
			_, err = entry.Write(encoded)
		}
		if err != nil {
			t.Fatalf("write fixture entry: %v", err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close fixture: %v", err)
	}
	return buffer.Bytes()
}
