package storage_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/metadata"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// These tests pin which providers POST .../metadata/refreshes covers for
// each scope and which backfills it queues, independent of provider keys.

// queueLibraryRefresh is the one entry the characterization drives: the
// metadata module's library refresh over real storage.
func queueLibraryRefresh(ctx context.Context, database *storage.Database, libraryID string,
	scope storage.MetadataRefreshScope, actor string) (storage.MetadataRefreshQueueResult, error) {
	result, err := metadata.NewLibraryRefreshes(database).Queue(ctx, metadata.LibraryRefreshRequest{
		LibraryID: libraryID, Scope: scope, Actor: actor})
	return storage.MetadataRefreshQueueResult{Scope: result.Scope, ProviderCount: result.ProviderCount}, err
}

func TestLibraryRefreshSelectionCharacterization(t *testing.T) {
	t.Parallel()
	runLibraryRefreshSelectionCharacterization(t, storagetest.Open(t))
}

type libraryRefreshFixture struct {
	t         *testing.T
	ctx       context.Context
	database  *storage.Database
	library   storage.Library
	providers map[string]storage.MetadataProvider
}

func newLibraryRefreshFixture(t *testing.T, database *storage.Database) libraryRefreshFixture {
	t.Helper()
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{
		Name: "Library refresh " + strconv.FormatInt(time.Now().UnixNano(), 10)})
	if err != nil {
		t.Fatal(err)
	}
	// Discovery enrollment is queued only for a library that has scenes.
	if err := storage.SeedSceneForTest(database, library.ID); err != nil {
		t.Fatalf("seed scene: %v", err)
	}
	return libraryRefreshFixture{t: t, ctx: ctx, database: database, library: library,
		providers: map[string]storage.MetadataProvider{}}
}

type libraryRefreshProvider struct {
	key                     string
	params                  storage.CreateMetadataProviderParams
	outbound, gallery, live bool
}

func (fixture libraryRefreshFixture) add(spec libraryRefreshProvider) {
	fixture.t.Helper()
	params := spec.params
	params.LibraryID, params.Key, params.Name, params.Version = fixture.library.ID, spec.key, spec.key, "1"
	provider, err := fixture.database.CreateMetadataProvider(fixture.ctx, params)
	if err != nil {
		fixture.t.Fatalf("create %s provider: %v", spec.key, err)
	}
	if provider, err = fixture.database.UpdateMetadataProviderPolicy(fixture.ctx, provider.ID,
		storage.UpdateMetadataProviderPolicyParams{OutboundEnabled: spec.outbound, AutoGalleryPull: spec.gallery,
			RefreshIntervalHours: 24, ContentProfile: provider.ContentProfile}, "operator"); err != nil {
		fixture.t.Fatalf("set %s policy: %v", spec.key, err)
	}
	if !spec.live {
		if err := storage.DisableMetadataProviderForTest(fixture.database, provider.ID); err != nil {
			fixture.t.Fatalf("disable %s: %v", spec.key, err)
		}
	}
	fixture.providers[spec.key] = provider
}

func (fixture libraryRefreshFixture) ids(keys ...string) []string {
	ids := make([]string, 0, len(keys))
	for _, key := range keys {
		provider, ok := fixture.providers[key]
		if !ok {
			fixture.t.Fatalf("no provider %q in the fixture", key)
		}
		ids = append(ids, provider.ID)
	}
	sort.Strings(ids)
	return ids
}

// queue clears earlier enrollment, runs one library refresh, and returns its
// result with the backfills it queued.
func (fixture libraryRefreshFixture) queue(libraryID string, scope storage.MetadataRefreshScope) (
	storage.MetadataRefreshQueueResult, map[string][]string) {
	fixture.t.Helper()
	if err := storage.ClearMetadataRefreshBackfillsForTest(fixture.database); err != nil {
		fixture.t.Fatalf("clear backfills: %v", err)
	}
	result, err := queueLibraryRefresh(fixture.ctx, fixture.database, libraryID, scope, "operator")
	if err != nil {
		fixture.t.Fatalf("queue %s refresh: %v", scope, err)
	}
	queued, err := storage.MetadataRefreshBackfillsForTest(fixture.database, libraryID)
	if err != nil {
		fixture.t.Fatalf("read backfills: %v", err)
	}
	return result, queued
}

func runLibraryRefreshSelectionCharacterization(t *testing.T, database *storage.Database) {
	fixture := newLibraryRefreshFixture(t, database)
	accepted := time.Now().UTC()
	stashBox := func(fields ...string) storage.CreateMetadataProviderParams {
		return storage.CreateMetadataProviderParams{Adapter: storage.MetadataProviderAdapterStashBox,
			ContentProfile: storage.MetadataContentProfileAdult, Endpoint: "https://stash.example/graphql",
			AllowedFields: append([]string{"external_alias"}, fields...), ImageHosts: []string{"images.example"}}
	}
	tmdbPlugin := storage.CreateMetadataProviderParams{Adapter: storage.MetadataProviderAdapterPlugin,
		PluginID: storage.MetadataTMDBPluginID, ContentProfile: storage.MetadataContentProfileGeneral,
		Endpoint: "https://api.themoviedb.org/3", TermsAcceptedAt: &accepted, AllowedFields: []string{"external_alias"}}
	customJSON := storage.CreateMetadataProviderParams{Adapter: storage.MetadataProviderAdapterCustomJSON,
		Endpoint: "https://metadata.example/claims", AllowedFields: []string{"name"}}
	performerGallery := storage.CreateMetadataProviderParams{Adapter: storage.MetadataProviderAdapterPerformerGallery,
		ContentProfile: storage.MetadataContentProfileAdult, Endpoint: "https://gallery.example/feed",
		AllowedFields: []string{"performer_image_set"}, ImageHosts: []string{"images.example"}}
	website := func(pluginID, host string) storage.CreateMetadataProviderParams {
		return storage.CreateMetadataProviderParams{Adapter: storage.MetadataProviderAdapterPlugin, PluginID: pluginID,
			ContentProfile: storage.MetadataContentProfileAdult, Endpoint: "https://" + host,
			AllowedFields: []string{"external_alias", "performer_image_set"}, ImageHosts: []string{host}}
	}
	for _, spec := range []libraryRefreshProvider{
		// Stash-box providers refresh entities and discover scenes under any key.
		{key: "stashdb", params: stashBox("performer_image_set"), outbound: true, gallery: true, live: true},
		{key: "fansdb", params: stashBox(), outbound: true, live: true},
		{key: "privatebox", params: stashBox(), outbound: true, live: true},
		// A familiar key alone does not give a custom JSON provider a capability.
		{key: "theporndb", params: customJSON, outbound: true, live: true},
		// An explicit metadata refresh covers TMDB performers and films under either key.
		{key: "tmdb", params: tmdbPlugin, outbound: true, live: true},
		{key: "tmdb-movies", params: tmdbPlugin, outbound: true, live: true},
		{key: "gallery", params: performerGallery, outbound: true, gallery: true, live: true},
		// Website plugins only take part in performer gallery refreshes.
		{key: "babepedia", params: website(storage.MetadataBabepediaPluginID, "www.babepedia.com"),
			outbound: true, gallery: true, live: true},
		{key: "boobpedia", params: website(storage.MetadataBoobpediaPluginID, "www.boobpedia.com"),
			outbound: true, live: true},
		// JavDB imports galleries but is in neither scope.
		{key: "javdb", params: website(storage.MetadataJavDBPluginID, "javdb.com"), outbound: true, gallery: true,
			live: true},
		{key: "custom", params: customJSON, outbound: true, live: true},
		// Providers that are not outbound or not enabled never take part.
		{key: "offline", params: stashBox(), live: true},
		{key: "disabled", params: stashBox("performer_image_set"), outbound: true, gallery: true},
	} {
		fixture.add(spec)
	}

	// Enabling outbound access alone must not queue existing performers for TMDB.
	initial, err := storage.MetadataRefreshBackfillsForTest(database, fixture.library.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"tmdb", "tmdb-movies"} {
		if slices.Contains(initial["refresh"], fixture.providers[key].ID) {
			t.Fatalf("enabling %s queued performer refresh before the library refresh", key)
		}
	}

	// Another library's providers never take part.
	other := newLibraryRefreshFixture(t, database)
	other.add(libraryRefreshProvider{key: "stashdb", params: stashBox("performer_image_set"), outbound: true,
		gallery: true, live: true})

	result, queued := fixture.queue(fixture.library.ID, storage.MetadataRefreshAll)
	if result.Scope != storage.MetadataRefreshAll || result.ProviderCount != 6 {
		t.Fatalf("metadata refresh = %#v, want scope metadata covering 6 providers", result)
	}
	expected := map[string][]string{
		"refresh":   fixture.ids("stashdb", "fansdb", "privatebox", "tmdb", "tmdb-movies", "gallery"),
		"discovery": fixture.ids("stashdb", "fansdb", "privatebox", "tmdb", "tmdb-movies"),
	}
	if !reflect.DeepEqual(queued, expected) {
		t.Fatalf("metadata refresh queued %v, want %v (providers %v)", queued, expected, providerKeys(fixture.providers))
	}

	result, queued = fixture.queue(fixture.library.ID, storage.MetadataRefreshPerformerGalleries)
	if result.Scope != storage.MetadataRefreshPerformerGalleries || result.ProviderCount != 3 {
		t.Fatalf("performer gallery refresh = %#v, want scope performer_galleries covering 3 providers", result)
	}
	expected = map[string][]string{"gallery": fixture.ids("stashdb", "gallery", "babepedia")}
	if !reflect.DeepEqual(queued, expected) {
		t.Fatalf("performer gallery refresh queued %v, want %v (providers %v)", queued, expected,
			providerKeys(fixture.providers))
	}

	// A library without providers is still accepted and covers none.
	empty := newLibraryRefreshFixture(t, database)
	if result, queued := empty.queue(empty.library.ID, storage.MetadataRefreshAll); result.ProviderCount != 0 ||
		result.Scope != storage.MetadataRefreshAll || len(queued) != 0 {
		t.Fatalf("empty library refresh = %#v, %v", result, queued)
	}

	for label, request := range map[string]struct {
		libraryID, actor string
		scope            storage.MetadataRefreshScope
	}{
		"unknown scope": {fixture.library.ID, "operator", "everything"},
		"empty scope":   {fixture.library.ID, "operator", ""},
		"no actor":      {fixture.library.ID, "  ", storage.MetadataRefreshAll},
		"no library":    {"", "operator", storage.MetadataRefreshAll},
	} {
		if _, err := queueLibraryRefresh(fixture.ctx, database, request.libraryID, request.scope,
			request.actor); !errors.Is(err, storage.ErrMetadataProviderInvalid) {
			t.Fatalf("%s: err = %v, want ErrMetadataProviderInvalid", label, err)
		}
	}
}

func TestLibraryRefreshQueueChecksEachProviderAgain(t *testing.T) {
	t.Parallel()
	runLibraryRefreshQueueRecheck(t, storagetest.Open(t))
}

// runLibraryRefreshQueueRecheck asks storage directly to queue providers the
// metadata module may have chosen from a read that is now stale: storage
// queues and counts only those still eligible inside its transaction.
func runLibraryRefreshQueueRecheck(t *testing.T, database *storage.Database) {
	fixture := newLibraryRefreshFixture(t, database)
	stashBox := storage.CreateMetadataProviderParams{Adapter: storage.MetadataProviderAdapterStashBox,
		ContentProfile: storage.MetadataContentProfileAdult, Endpoint: "https://stash.example/graphql",
		AllowedFields: []string{"external_alias", "performer_image_set"}, ImageHosts: []string{"images.example"}}
	for _, spec := range []libraryRefreshProvider{
		{key: "stashdb", params: stashBox, outbound: true, gallery: true, live: true},
		{key: "fansdb", params: stashBox, outbound: true, live: true},
		{key: "offline", params: stashBox, live: true},
		{key: "disabled", params: stashBox, outbound: true, gallery: true},
	} {
		fixture.add(spec)
	}
	other := newLibraryRefreshFixture(t, database)
	other.add(libraryRefreshProvider{key: "stashdb", params: stashBox, outbound: true, gallery: true, live: true})
	requested := append(fixture.ids("stashdb", "fansdb", "offline", "disabled"), other.providers["stashdb"].ID,
		"missing-provider", fixture.providers["stashdb"].ID)
	for scope, want := range map[storage.MetadataRefreshScope]map[string][]string{
		storage.MetadataRefreshAll: {"refresh": fixture.ids("stashdb", "fansdb"),
			"discovery": fixture.ids("stashdb", "fansdb")},
		storage.MetadataRefreshPerformerGalleries: {"gallery": fixture.ids("stashdb")},
	} {
		if err := storage.ClearMetadataRefreshBackfillsForTest(database); err != nil {
			t.Fatal(err)
		}
		result, err := database.QueueLibraryMetadataRefresh(fixture.ctx, storage.LibraryMetadataRefresh{
			LibraryID: fixture.library.ID, Actor: "operator", Scope: scope, ProviderIDs: requested})
		count := len(want["refresh"]) + len(want["gallery"])
		if err != nil || result.Scope != scope || result.ProviderCount != count {
			t.Fatalf("%s queue = %#v, %v; want %d providers", scope, result, err, count)
		}
		queued, err := storage.MetadataRefreshBackfillsForTest(database, fixture.library.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(queued, want) {
			t.Fatalf("%s queued %v, want %v", scope, queued, want)
		}
		if others, _ := storage.MetadataRefreshBackfillsForTest(database, other.library.ID); len(others) != 0 {
			t.Fatalf("%s queued another library's provider: %v", scope, others)
		}
	}
}

func providerKeys(providers map[string]storage.MetadataProvider) map[string]string {
	keys := make(map[string]string, len(providers))
	for key, provider := range providers {
		keys[provider.ID] = key
	}
	return keys
}
