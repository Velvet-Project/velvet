package stashimport_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/stashimport"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"
)

// verifiedCatalog knows every file the import asks about.
type verifiedCatalog struct{ stashimport.Catalog }

func (verifiedCatalog) FindMigrationFileInventory(_ context.Context, library string, lookups []storage.FileLocationLookup) ([]storage.MigrationFileInventory, error) {
	found := []storage.MigrationFileInventory{}
	for _, lookup := range lookups {
		found = append(found, storage.MigrationFileInventory{ID: lookup.RelativePath, LibraryID: library, SourceID: lookup.SourceID,
			RelativePath: lookup.RelativePath, BlobID: "blob-" + lookup.RelativePath, Available: true, Verified: true})
	}
	return found, nil
}

func (verifiedCatalog) GetPortableBlobReference(_ context.Context, id string) (storage.PortableCatalogBlob, error) {
	return storage.PortableCatalogBlob{ID: id, SHA256: strings.Repeat("a", 64), SizeBytes: 1}, nil
}

// exportOf is what the release itself writes: since v0.32.0 a scene has a production date, and a
// file's pHash is a hexadecimal string instead of a number.
func exportOf(t *testing.T, version string) []byte { return exportWith(t, version, nil) }

func exportWith(t *testing.T, version string, more map[string]string) []byte {
	t.Helper()
	scene := `{"title":"Scene","studio":"Studio","date":"2026-01-02","urls":["https://example.invalid/scene"],"organized":true,
		"details":"About it","performers":["Alex"],"tags":["Feature"],"files":["/old/media/scene.mp4"],"resume_time":1.5,
		"stash_ids":[{"endpoint":"https://stashdb.org/graphql","stash_id":"external-scene","updated_at":"2026-01-02T00:00:00Z"}]}`
	phash := `-3689348814741910324`
	if version != "v0.31.1" {
		scene = strings.Replace(scene, `"organized"`, `"production_date":"2025-12-01","organized"`, 1)
		phash = `"cccccccccccccccc"`
	}
	entries := map[string]string{
		"velvet-manifest.json":    `{"stashVersion":"` + version + `","localIds":{"scenes/Scene.1.json":"1","performers/Alex.json":"2"}}`,
		"scenes/Scene.1.json":     scene,
		"performers/Alex.json":    `{"name":"Alex","details":"Performer details","aliases":["Lex"],"custom_fields":{}}`,
		"studios/Studio.json":     `{"name":"Studio","parent_studio":"Network","aliases":[]}`,
		"studios/Network.json":    `{"name":"Network"}`,
		"tags/Feature.json":       `{"name":"Feature","description":"Tag"}`,
		"files/scene.mp4.1.json":  `{"type":"video","path":"/old/media/scene.mp4","size":1,"fingerprints":[{"type":"oshash","fingerprint":"0123456789abcdef"},{"type":"phash","fingerprint":` + phash + `}],"format":"mp4","width":1920,"height":1080,"duration":30,"video_codec":"h264","audio_codec":"aac","frame_rate":25,"bitrate":1000}`,
		"files/scene.fs.2.json":   `{"type":"file","path":"/old/media/scene.funscript","size":1}`,
		"movies/Collection.json":  `{"name":"Collection"}`,
		"saved_filters/Mine.json": `{}`,
	}
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	for name, content := range entries {
		if !json.Valid([]byte(content)) {
			t.Fatalf("fixture %s is not JSON", name)
		}
	}
	maps.Copy(entries, more)
	for name, content := range entries {
		entry, err := writer.Create(name)
		if err == nil {
			_, err = entry.Write([]byte(content))
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

// stashServing answers the import's queries as that release does.
func stashServing(version string, markers int) *http.Client {
	answers := map[string]string{
		"VelvetStashConnection": `{"version":{"version":"` + version + `"},"configuration":{"general":{"stashes":[{"path":"/old/media"}]}}}`,
		"VelvetStashPerformers": `{"findPerformers":{"count":1,"performers":[{"id":"2","name":"Alex","disambiguation":null,"details":"Performer details","alias_list":["Lex"],"stash_ids":[]}]}}`,
		"VelvetStashStudios":    `{"findStudios":{"count":2,"studios":[{"id":"1","name":"Studio","details":null,"aliases":[],"parent_studio":{"name":"Network"},"stash_ids":[]},{"id":"2","name":"Network","details":null,"aliases":[],"parent_studio":null,"stash_ids":[]}]}}`,
		"VelvetStashTags":       `{"findTags":{"count":1,"tags":[{"id":"1","name":"Feature","description":"Tag","aliases":[]}]}}`,
		"VelvetStashGroups":     `{"findGroups":{"count":0,"groups":[]}}`,
		"VelvetStashMarkers":    `{"findSceneMarkers":{"count":` + strconv.Itoa(markers) + `}}`,
		"VelvetStashScenes":     `{"findScenes":{"count":1,"scenes":[{"id":"1","title":"Scene","details":null,"urls":[],"stash_ids":[{"endpoint":"https://stashdb.org/graphql","stash_id":"external-scene"}],"studio":{"name":"Studio"},"performers":[{"name":"Alex"}],"tags":[{"name":"Feature"}],"files":[{"path":"/old/media/scene.mp4","duration":30.5,"video_codec":"h264","audio_codec":"aac","format":"mp4","width":1920,"height":1080,"bit_rate":1000}]}]}}`,
	}
	return &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		var query struct {
			OperationName string `json:"operationName"`
		}
		if err := json.NewDecoder(request.Body).Decode(&query); err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: http.StatusOK, Request: request,
			Body: io.NopCloser(strings.NewReader(`{"data":` + answers[query.OperationName] + `}`))}, nil
	})}
}

func TestEverySupportedStashReleaseImportsByConnectionAndExport(t *testing.T) {
	versions := stashimport.SupportedVersions()
	if !slices.Equal(versions, []string{"v0.31.1", "v0.32.0", "v0.32.1"}) {
		t.Fatalf("supported versions = %v; compare a release's fields before adding it, then extend this test", versions)
	}
	sources, paths := map[string]string{"/old/media": "source"}, map[string]string{"/old/media": "new"}
	for _, version := range versions {
		for way, plan := range map[string]func() (stashimport.Plan, error){
			"connection": func() (stashimport.Plan, error) {
				return stashimport.NewServiceWithHTTPClient(verifiedCatalog{}, stashServing(version, 0)).PlanConnection(t.Context(),
					stashimport.ConnectionPlanRequest{LibraryID: "library", DeploymentKey: "old", Endpoint: "http://stash.test", APIKey: "key",
						SourceRemap: sources, PathRemap: paths})
			},
			"export": func() (stashimport.Plan, error) {
				return stashimport.NewService(verifiedCatalog{}).Plan(t.Context(), stashimport.Request{LibraryID: "library", DeploymentKey: "old",
					Archive: exportOf(t, version), SourceRemap: sources, PathRemap: paths})
			},
		} {
			t.Run(version+" "+way, func(t *testing.T) {
				got, err := plan()
				if err != nil {
					t.Fatal(err)
				}
				if got.SourceVersion != version || len(got.Exclusions) != 0 || len(got.Snapshot.Scenes) != 1 ||
					got.Snapshot.Scenes[0].Scene.Title != "Scene" || len(got.Snapshot.Relationships) != 3 {
					t.Fatalf("plan = version %q, %d scenes, %d links, exclusions %v", got.SourceVersion, len(got.Snapshot.Scenes),
						len(got.Snapshot.Relationships), got.Exclusions)
				}
				claims := 0
				for _, entity := range got.Snapshot.Entities {
					for _, claim := range entity.Claims {
						claims++
						if claim.ProviderVersion != version {
							t.Errorf("%s was imported as coming from Stash %s, want %s", entity.Entity.Name, claim.ProviderVersion, version)
						}
					}
				}
				if claims == 0 {
					t.Error("no description was imported")
				}
			})
		}
	}
}

func TestAVersionWithoutItsVIsTheSameRelease(t *testing.T) {
	export, err := stashimport.NewService(verifiedCatalog{}).Plan(t.Context(), stashimport.Request{LibraryID: "library",
		DeploymentKey: "old", Archive: exportOf(t, "0.32.1")})
	if err != nil || export.SourceVersion != "v0.32.1" {
		t.Errorf("export = %q, %v", export.SourceVersion, err)
	}
	connection, err := stashimport.NewServiceWithHTTPClient(nil, stashServing("0.32.1", 0)).TestConnection(t.Context(),
		stashimport.ConnectionRequest{Endpoint: "http://stash.test", APIKey: "key"})
	if err != nil || connection.Version != "v0.32.1" {
		t.Errorf("connection = %q, %v", connection.Version, err)
	}
}

func TestOtherStashReleasesAreRefusedByName(t *testing.T) {
	for _, version := range []string{"v0.30.1", "v0.33.0", "v0.32.1-4-gabcdef12", ""} {
		_, connection := stashimport.NewServiceWithHTTPClient(nil, stashServing(version, 0)).TestConnection(t.Context(),
			stashimport.ConnectionRequest{Endpoint: "http://stash.test", APIKey: "key"})
		_, export := stashimport.NewService(verifiedCatalog{}).Plan(t.Context(), stashimport.Request{LibraryID: "library",
			DeploymentKey: "old", Archive: exportOf(t, version)})
		for way, err := range map[string]error{"connection": connection, "export": export} {
			var unsupported *stashimport.UnsupportedVersionError
			if !errors.Is(err, stashimport.ErrUnsupportedVersion) || !errors.As(err, &unsupported) || unsupported.Found != version {
				t.Errorf("%s of %q: error %v, want unsupported naming it", way, version, err)
			}
		}
	}
}

func TestScenesWithoutATitleAndUnreadMarkersAreReported(t *testing.T) {
	sources, paths := map[string]string{"/old/media": "source"}, map[string]string{"/old/media": "new"}
	client := stashServing("v0.32.1", 1234)
	serve := client.Transport
	client.Transport = roundTripFunc(func(request *http.Request) (*http.Response, error) {
		response, err := serve.RoundTrip(request)
		if err != nil {
			return nil, err
		}
		body, err := io.ReadAll(response.Body)
		response.Body = io.NopCloser(strings.NewReader(strings.Replace(string(body), `{"count":1,"scenes":[`, `{"count":3,"scenes":[
			{"id":"8","title":null,"files":[{"path":"/old/media/no-title.mp4"}]},{"id":"9","title":" ","files":[]},`, 1)))
		return response, err
	})
	plan, err := stashimport.NewServiceWithHTTPClient(verifiedCatalog{}, client).PlanConnection(t.Context(),
		stashimport.ConnectionPlanRequest{LibraryID: "library", DeploymentKey: "old", Endpoint: "http://stash.test", APIKey: "key",
			SourceRemap: sources, PathRemap: paths})
	if err != nil {
		t.Fatal(err)
	}
	preview := stashimport.SummarizeConnectionPlan(plan)
	want := []stashimport.ConnectionPreviewGroup{
		{Kind: "marker", Reason: "markers are not read over a connection", Count: 1234, Examples: []string{}},
		{Kind: "untitled_scene", Reason: "scene has no title in Stash", Count: 2, Examples: []string{"/old/media/no-title.mp4", "scenes/9.json"}},
	}
	if len(plan.Snapshot.Scenes) != 1 || preview.Exclusions != 1236 || !reflect.DeepEqual(preview.ExclusionGroups, want) {
		t.Fatalf("%d scenes, %d left out: %+v", len(plan.Snapshot.Scenes), preview.Exclusions, preview.ExclusionGroups)
	}

	// An export with a scene without a title imports the others instead of failing.
	archive := exportWith(t, "v0.32.1", map[string]string{"scenes/no-title.8.json": `{"files":["/old/media/no-title.mp4"]}`})
	export, err := stashimport.NewService(verifiedCatalog{}).Plan(t.Context(), stashimport.Request{LibraryID: "library",
		DeploymentKey: "old", Archive: archive, SourceRemap: sources, PathRemap: paths})
	if err != nil || len(export.Snapshot.Scenes) != 1 || len(export.Exclusions) != 1 || export.Exclusions[0].Kind != "untitled_scene" ||
		export.Exclusions[0].Source != "/old/media/no-title.mp4" {
		t.Fatalf("export with a scene without a title: %v, %d scenes, left out %+v", err, len(export.Snapshot.Scenes), export.Exclusions)
	}
	if _, err := stashimport.NewService(verifiedCatalog{}).Plan(t.Context(), stashimport.Request{LibraryID: "library", DeploymentKey: "old",
		Archive: exportWith(t, "v0.32.1", map[string]string{"scenes/broken.json": `{"title":`})}); !errors.Is(err, stashimport.ErrInvalidExport) {
		t.Fatalf("broken scene record: %v, want the export refused", err)
	}
}

// A later import can only repeat an earlier one. Something added or renamed in Stash since then
// refuses it as a whole: nothing is lost, doubled or half imported, and the caller can tell why.
func TestALaterImportWithNewTitlesChangesNothing(t *testing.T) {
	ctx := t.Context()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Later import"})
	if err != nil {
		t.Fatal(err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID, Name: "Media",
		Kind: storage.LibrarySourceKindFilesystem, Locator: "/media", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for index, name := range []string{"scene.mp4", "later.mp4"} {
		if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: library.ID, SourceID: source.ID, RelativePath: "new/" + name,
			SHA256: strings.Repeat(strconv.Itoa(index+1), 64), Size: 1, ModifiedAt: now, ObservedAt: now}}); err != nil {
			t.Fatal(err)
		}
	}
	importing := func(more map[string]string) (storage.PortableCatalogImportResult, error) {
		t.Helper()
		service := stashimport.NewService(database)
		request := stashimport.Request{LibraryID: library.ID, DeploymentKey: "old", Archive: exportWith(t, "v0.32.1", more),
			SourceRemap: map[string]string{"/old/media": source.ID}, PathRemap: map[string]string{"/old/media": "new"}}
		plan, err := service.Plan(ctx, request)
		if err != nil {
			t.Fatalf("plan: %v", err)
		}
		request.ExpectedDigest = plan.Digest
		return service.Import(ctx, request)
	}
	// catalog is every scene title and entity name the import brought, to compare before and after.
	sceneID := ""
	catalog := func() []string {
		t.Helper()
		names := []string{}
		id, err := database.ResolveExternalAlias(ctx, "stash:old:scene", "1")
		if err != nil {
			t.Fatal(err)
		}
		if sceneID != "" && id != sceneID {
			t.Fatalf("the imported scene is now %s, was %s", id, sceneID)
		}
		sceneID = id
		for _, id := range sceneIDs(t, database, library.ID) {
			graph, err := database.GetCanonicalSceneGraph(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			names = append(names, "scene "+graph.Scene.Title)
		}
		for _, kind := range []storage.CatalogEntityKind{storage.CatalogEntityPerformer, storage.CatalogEntityStudio,
			storage.CatalogEntityTag, storage.CatalogEntityGroup} {
			entities, err := database.ListCatalogEntities(ctx, library.ID, kind)
			if err != nil {
				t.Fatal(err)
			}
			for _, entity := range entities {
				names = append(names, string(kind)+" "+entity.Name)
			}
		}
		slices.Sort(names)
		return names
	}

	if result, err := importing(nil); err != nil || !result.Applied {
		t.Fatalf("first import = %+v, %v", result, err)
	}
	before := catalog()
	for name, more := range map[string]map[string]string{
		"a new title":     {"scenes/Later.3.json": `{"title":"Later","performers":["Alex"],"files":["/old/media/later.mp4"]}`},
		"a new performer": {"performers/Sam.json": `{"name":"Sam"}`},
		"a renamed title": {"scenes/Scene.1.json": `{"title":"Renamed","files":["/old/media/scene.mp4"]}`},
	} {
		if result, err := importing(more); !errors.Is(err, storage.ErrPortableCatalogPartlyPresent) || result.Applied {
			t.Errorf("%s: %+v, %v, want refused as partly imported before", name, result, err)
		}
		if after := catalog(); !slices.Equal(after, before) {
			t.Errorf("%s changed the catalog: %v, was %v", name, after, before)
		}
	}
	// The same export again is still fine.
	if result, err := importing(nil); err != nil || !result.Resumed || result.Applied || !slices.Equal(catalog(), before) {
		t.Errorf("repeated import = %+v, %v", result, err)
	}
}
