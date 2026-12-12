package storage_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// Scene discovery is the operator's choice. A provider that
// declares SceneDiscovery searches existing scenes only when an operator asks,
// on enable or through the Search existing scenes action; newly scanned scenes
// are enrolled for every such provider, whatever its key.

func TestEnablingAProviderSearchesExistingScenesOnlyWhenAsked(t *testing.T) {
	t.Parallel()
	forEachCharacterizationDatabase(t, "discovery-enable", func(t *testing.T, database *storage.Database) {
		params := newCapabilityProviderParams()
		fixture := newLibraryRefreshFixture(t, database)
		for _, spec := range []libraryRefreshProvider{
			{key: "stashdb", params: params.stashBox},
			{key: "privatebox", params: params.stashBox},
			{key: "tmdb", params: params.tmdb},
			{key: "custom", params: params.customJSON},
		} {
			spec.outbound, spec.live = true, true
			fixture.add(spec)
		}
		queued, err := storage.MetadataRefreshBackfillsForTest(database, fixture.library.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(queued["discovery"]) != 0 {
			t.Fatalf("enabling without searchExisting queued discovery for %v (providers %v)", queued["discovery"],
				providerKeys(fixture.providers))
		}

		for _, key := range []string{"stashdb", "privatebox"} {
			provider := fixture.providers[key]
			if _, err := database.UpdateMetadataProviderPolicy(fixture.ctx, provider.ID,
				storage.UpdateMetadataProviderPolicyParams{OutboundEnabled: true, RefreshIntervalHours: 24,
					ContentProfile: provider.ContentProfile, SearchExisting: true}, "operator"); err != nil {
				t.Fatalf("enable %s with searchExisting: %v", key, err)
			}
		}
		queued, err = storage.MetadataRefreshBackfillsForTest(database, fixture.library.ID)
		if err != nil {
			t.Fatal(err)
		}
		if want := fixture.ids("stashdb", "privatebox"); !reflect.DeepEqual(queued["discovery"], want) {
			t.Fatalf("searchExisting queued discovery %v, want %v", queued["discovery"], want)
		}

		custom := fixture.providers["custom"]
		if _, err := database.UpdateMetadataProviderPolicy(fixture.ctx, custom.ID,
			storage.UpdateMetadataProviderPolicyParams{OutboundEnabled: true, RefreshIntervalHours: 24,
				ContentProfile: custom.ContentProfile, SearchExisting: true},
			"operator"); !errors.Is(err, storage.ErrMetadataDiscoveryUnsupported) {
			t.Fatalf("searchExisting for a provider without SceneDiscovery = %v", err)
		}
		tmdb := fixture.providers["tmdb"]
		if _, err := database.UpdateMetadataProviderPolicy(fixture.ctx, tmdb.ID,
			storage.UpdateMetadataProviderPolicyParams{OutboundEnabled: false, RefreshIntervalHours: 24,
				ContentProfile: tmdb.ContentProfile, SearchExisting: true},
			"operator"); !errors.Is(err, storage.ErrMetadataProviderInvalid) {
			t.Fatalf("searchExisting while disabling outbound access = %v", err)
		}
	})
}

func TestCreatingAProviderNeverSearchesExistingScenes(t *testing.T) {
	t.Parallel()
	forEachCharacterizationDatabase(t, "discovery-create", func(t *testing.T, database *storage.Database) {
		params := newCapabilityProviderParams()
		fixture := newLibraryRefreshFixture(t, database)
		for key, spec := range map[string]storage.CreateMetadataProviderParams{
			"stashdb": params.stashBox, "privatebox": params.stashBox, "tmdb": params.tmdb,
		} {
			spec.LibraryID, spec.Key, spec.Name, spec.Version = fixture.library.ID, key, key, "1"
			if _, err := database.CreateMetadataProviderWithCredential(fixture.ctx, spec, "nonce", "ciphertext",
				"operator", true); err != nil {
				t.Fatalf("create %s: %v", key, err)
			}
		}
		queued, err := storage.MetadataRefreshBackfillsForTest(database, fixture.library.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(queued["discovery"]) != 0 {
			t.Fatalf("creating an outbound provider queued discovery %v", queued["discovery"])
		}
	})
}

func TestConnectingSearchesExistingScenesOnlyWhenAskedAndReconnectAndInheritQueueNothing(t *testing.T) {
	t.Parallel()
	forEachCharacterizationDatabase(t, "discovery-connect", func(t *testing.T, database *storage.Database) {
		ctx := context.Background()
		first := createReconciliationLibrary(t, database, "First")
		second := createReconciliationLibrary(t, database, "Second")
		for _, library := range []storage.Library{first, second} {
			if err := storage.SeedSceneForTest(database, library.ID); err != nil {
				t.Fatal(err)
			}
		}
		seal := func(string, string) (string, string, error) { return "nonce", "ciphertext", nil }
		params := storage.CreateMetadataProviderParams{LibraryID: first.ID, Key: "stashdb", Name: "StashDB",
			Version: "stash-box-v1", Adapter: storage.MetadataProviderAdapterPlugin,
			PluginID: storage.MetadataStashBoxPluginID, ContentProfile: storage.MetadataContentProfileAdult,
			Endpoint: "https://stashdb.org/graphql", AllowedFields: []string{"external_alias"}, RequestBudget: 25}
		discovery := func() []string {
			t.Helper()
			ids := []string{}
			for _, library := range []storage.Library{first, second} {
				queued, err := storage.MetadataRefreshBackfillsForTest(database, library.ID)
				if err != nil {
					t.Fatal(err)
				}
				ids = append(ids, queued["discovery"]...)
			}
			return ids
		}

		if _, err := database.UpsertMetadataProviderConnection(ctx, params, seal, "metadata-admin"); err != nil {
			t.Fatal(err)
		}
		if queued := discovery(); len(queued) != 0 {
			t.Fatalf("connecting without searchExisting queued discovery %v", queued)
		}
		// Reconnecting, as a credential change does, queues nothing either.
		if _, err := database.UpsertMetadataProviderConnection(ctx, params, seal, "metadata-admin"); err != nil {
			t.Fatal(err)
		}
		if queued := discovery(); len(queued) != 0 {
			t.Fatalf("reconnecting queued discovery %v", queued)
		}
		third := createReconciliationLibrary(t, database, "Third")
		if queued, err := storage.MetadataRefreshBackfillsForTest(database, third.ID); err != nil ||
			len(queued["discovery"]) != 0 {
			t.Fatalf("an inherited connection queued discovery %v, %v", queued, err)
		}

		params.SearchExisting = true
		if _, err := database.UpsertMetadataProviderConnection(ctx, params, seal, "metadata-admin"); err != nil {
			t.Fatal(err)
		}
		if queued := discovery(); len(queued) != 2 {
			t.Fatalf("connecting with searchExisting queued discovery %v, want one per library with scenes", queued)
		}

		params.Key, params.Name = "timestamp_trade", "timestamp.trade"
		params.PluginID, params.Endpoint = storage.MetadataTimestampTradePluginID, "https://timestamp.trade"
		params.AllowedFields = []string{"marker_set"}
		if _, err := database.UpsertMetadataProviderConnection(ctx, params, seal,
			"metadata-admin"); !errors.Is(err, storage.ErrMetadataDiscoveryUnsupported) {
			t.Fatalf("searchExisting for a connection without SceneDiscovery = %v", err)
		}
	})
}

func TestSearchExistingScenesActionQueuesDiscoveryForAnEnabledDiscoveryProvider(t *testing.T) {
	t.Parallel()
	forEachCharacterizationDatabase(t, "discovery-action", func(t *testing.T, database *storage.Database) {
		params := newCapabilityProviderParams()
		fixture := newLibraryRefreshFixture(t, database)
		fixture.add(libraryRefreshProvider{key: "privatebox", params: params.stashBox, outbound: true, live: true})
		fixture.add(libraryRefreshProvider{key: "custom", params: params.customJSON, outbound: true, live: true})
		fixture.add(libraryRefreshProvider{key: "closedbox", params: params.stashBox, outbound: false, live: true})
		fixture.add(libraryRefreshProvider{key: "disabledbox", params: params.stashBox, outbound: true, live: false})

		provider := fixture.providers["privatebox"]
		queued, err := database.QueueMetadataProviderDiscovery(fixture.ctx, provider.ID, "operator")
		if err != nil || !queued {
			t.Fatalf("search existing scenes = %v, %v", queued, err)
		}
		backfills, err := storage.MetadataRefreshBackfillsForTest(database, fixture.library.ID)
		if err != nil {
			t.Fatal(err)
		}
		if want := fixture.ids("privatebox"); !reflect.DeepEqual(backfills["discovery"], want) {
			t.Fatalf("the action queued discovery %v, want %v", backfills["discovery"], want)
		}
		events, err := database.ListMetadataProviderEvents(fixture.ctx, provider.ID, 10)
		if err != nil || len(events) == 0 || events[0].Action != storage.MetadataProviderDiscoveryRequested ||
			events[0].Actor != "operator" {
			t.Fatalf("the action was not recorded as a provider event: %#v, %v", events, err)
		}
		targets, err := database.ListDueMetadataProviderRefreshTargets(fixture.ctx, time.Now().UTC().Add(time.Second), 100)
		if err != nil || len(targets) != 1 || targets[0].ProviderID != provider.ID || targets[0].Purpose != "discovery" {
			t.Fatalf("the queued search did not enroll the library's scene: %#v, %v", targets, err)
		}

		for key, want := range map[string]error{
			"custom":      storage.ErrMetadataDiscoveryUnsupported,
			"closedbox":   storage.ErrMetadataProviderNotEnabled,
			"disabledbox": storage.ErrMetadataProviderNotEnabled,
		} {
			if _, err := database.QueueMetadataProviderDiscovery(fixture.ctx, fixture.providers[key].ID,
				"operator"); !errors.Is(err, want) {
				t.Fatalf("search existing scenes with %s = %v, want %v", key, err, want)
			}
		}
		if _, err := database.QueueMetadataProviderDiscovery(fixture.ctx, "00000000-0000-4000-8000-00000000ffff",
			"operator"); !errors.Is(err, storage.ErrMetadataProviderNotFound) {
			t.Fatalf("search existing scenes with an unknown provider = %v", err)
		}

		empty := createReconciliationLibrary(t, database, "Empty")
		spec := params.stashBox
		spec.LibraryID, spec.Key, spec.Name, spec.Version = empty.ID, "privatebox", "privatebox", "1"
		idle, err := database.CreateMetadataProviderWithCredential(fixture.ctx, spec, "nonce", "ciphertext", "operator", true)
		if err != nil {
			t.Fatal(err)
		}
		if queued, err := database.QueueMetadataProviderDiscovery(fixture.ctx, idle.ID, "operator"); err != nil || queued {
			t.Fatalf("a library with no scenes has nothing to search: %v, %v", queued, err)
		}
	})
}

func TestScannerEnrolsNewScenesForEligibleDiscoveryProvidersWhateverTheirKey(t *testing.T) {
	t.Parallel()
	forEachCharacterizationDatabase(t, "discovery-scanner", func(t *testing.T, database *storage.Database) {
		ctx := context.Background()
		params := newCapabilityProviderParams()
		library := createReconciliationLibrary(t, database, "Scanner discovery")
		source := createReconciliationSource(t, database, library.ID, "Media", t.TempDir())
		providers := map[string]storage.MetadataProvider{}
		for key, spec := range map[string]storage.CreateMetadataProviderParams{
			"privatebox": params.stashBox, "stashdb": params.stashBox, "tmdb-movies": params.tmdb,
			"custom": params.customJSON, "gallery": params.gallery,
		} {
			spec.LibraryID, spec.Key, spec.Name, spec.Version = library.ID, key, key, "1"
			provider, err := database.CreateMetadataProviderWithCredential(ctx, spec, "nonce", "ciphertext", "operator", true)
			if err != nil {
				t.Fatalf("create %s: %v", key, err)
			}
			providers[key] = provider
		}
		closed := params.stashBox
		closed.LibraryID, closed.Key, closed.Name, closed.Version = library.ID, "closedbox", "closedbox", "1"
		if _, err := database.CreateMetadataProviderWithCredential(ctx, closed, "nonce", "ciphertext", "operator",
			false); err != nil {
			t.Fatal(err)
		}

		observeReconciliationFile(t, database, library.ID, source.ID, "New Scene.mp4", strings.Repeat("d", 64), 42)
		work, err := database.ClaimPendingInspection(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := database.CompleteInspection(ctx, storage.InspectionResult{BlobID: work.BlobID,
			Container: "mp4", VideoCodec: "h264", Width: 1280, Height: 720, DurationMS: 30_000}); err != nil {
			t.Fatal(err)
		}
		scenes, err := database.ListScenes(ctx, library.ID)
		if err != nil || len(scenes) != 1 {
			t.Fatalf("scanned scenes = %#v, %v", scenes, err)
		}
		targets, err := storage.MetadataRefreshTargetsForTest(database, library.ID, "discovery")
		if err != nil {
			t.Fatal(err)
		}
		want := map[string][]string{}
		// Even a custom-key TMDB connection must skip unclassified videos.
		for _, key := range []string{"privatebox", "stashdb"} {
			want[providers[key].ID] = []string{scenes[0].ID}
		}
		if !reflect.DeepEqual(targets, want) {
			t.Fatalf("scanner discovery targets = %v, want %v (providers %v)", targets, want, providerKeys(providers))
		}
	})
}

// portableSnapshot finalizes a catalog holding only scenes, each with the
// given scene aliases (namespace to external ID).
func portableSnapshot(t *testing.T, libraryID string, scenes map[string]map[string]string) storage.PortableCatalogSnapshot {
	t.Helper()
	now := time.Now().UTC()
	portable := []storage.PortableCatalogScene{}
	for sceneID, aliases := range scenes {
		scene := storage.PortableCatalogScene{Scene: storage.Scene{ID: sceneID, LibraryID: libraryID,
			Title: "Scene " + sceneID[len(sceneID)-3:], CreatedAt: now, UpdatedAt: now}, Aliases: []storage.ExternalAlias{}}
		for namespace, externalID := range aliases {
			scene.Aliases = append(scene.Aliases, storage.ExternalAlias{Namespace: namespace, ExternalID: externalID,
				SceneID: sceneID, CreatedAt: now})
		}
		portable = append(portable, scene)
	}
	snapshot, err := storage.FinalizePortableCatalog(storage.PortableCatalogSnapshot{
		Scenes: portable, Entities: []storage.PortableCatalogEntity{}, Blobs: []storage.PortableCatalogBlob{},
		Sources: []storage.PortableCatalogSource{}, Locations: []storage.PortableCatalogLocation{},
		Relationships: []storage.PortableCatalogRelationship{}, GroupMemberships: []storage.PortableGroupMembership{},
		Markers: []storage.PortableCatalogMarker{}, DedupeDecisions: []storage.PortableDedupeDecision{},
		Images:         storage.ImageGallerySnapshot{Version: 1, Images: []storage.PortableImage{}, Galleries: []storage.PortableGallery{}},
		UserReferences: []storage.PortableCatalogUserReference{}, GeneratedAssets: []storage.PortableGeneratedAssetReference{},
	})
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

const (
	unidentifiedScene = "00000000-0000-4000-8000-000000000201"
	identifiedScene   = "00000000-0000-4000-8000-000000000202"
)

// createDiscoveryImportProviders connects, in libraryID, an outbound stash-box
// provider under a custom key, the same provider with outbound access off,
// and an outbound provider without SceneDiscovery.
func createDiscoveryImportProviders(t *testing.T, database *storage.Database, libraryID string) map[string]storage.MetadataProvider {
	t.Helper()
	params := newCapabilityProviderParams()
	providers := map[string]storage.MetadataProvider{}
	for _, spec := range []struct {
		key      string
		params   storage.CreateMetadataProviderParams
		outbound bool
	}{{"privatebox", params.stashBox, true}, {"closedbox", params.stashBox, false}, {"custom", params.customJSON, true}} {
		create := spec.params
		create.LibraryID, create.Key, create.Name, create.Version = libraryID, spec.key, spec.key, "1"
		provider, err := database.CreateMetadataProviderWithCredential(context.Background(), create, "nonce",
			"ciphertext", "operator", spec.outbound)
		if err != nil {
			t.Fatalf("create %s: %v", spec.key, err)
		}
		providers[spec.key] = provider
	}
	return providers
}

func TestPortableImportKeepsTheSourceDiscoveryState(t *testing.T) {
	t.Parallel()
	forEachCharacterizationDatabase(t, "discovery-portable", func(t *testing.T, database *storage.Database) {
		ctx := context.Background()
		library := createReconciliationLibrary(t, database, "Portable discovery")
		createDiscoveryImportProviders(t, database, library.ID)
		snapshot := portableSnapshot(t, library.ID, map[string]map[string]string{
			unidentifiedScene: {}, identifiedScene: {"stash-box:stash.example:scene": "external-202"}})
		for _, attempt := range []string{"import", "resumed import"} {
			result, err := database.ImportPortableCatalog(ctx, library.ID, snapshot, storage.PortableCatalogImportOptions{})
			if err != nil || result.MetadataLookupCount != 0 {
				t.Fatalf("%s = %#v, %v", attempt, result, err)
			}
		}
		targets, err := storage.MetadataRefreshTargetsForTest(database, library.ID, "discovery")
		if err != nil || len(targets) != 0 {
			t.Fatalf("portable import invented discovery enrollment %v, %v", targets, err)
		}
		queued, err := storage.MetadataRefreshBackfillsForTest(database, library.ID)
		if err != nil || len(queued["discovery"]) != 0 {
			t.Fatalf("portable import queued a discovery search %v, %v", queued, err)
		}
	})
}

// A Stash import has no discovery state to keep, so its imported scenes are
// enrolled for every enabled, outbound SceneDiscovery provider whose alias
// they lack, whatever the provider's key.
func TestStashImportEnrolsUnidentifiedScenesForDiscoveryProviders(t *testing.T) {
	t.Parallel()
	forEachCharacterizationDatabase(t, "discovery-stash", func(t *testing.T, database *storage.Database) {
		ctx := context.Background()
		library := createReconciliationLibrary(t, database, "Stash discovery")
		providers := createDiscoveryImportProviders(t, database, library.ID)
		// The Stash alias of the provider's own endpoint means it already
		// identified the scene.
		snapshot := portableSnapshot(t, library.ID, map[string]map[string]string{
			unidentifiedScene: {}, identifiedScene: {"stash-box:stash.example:scene": "external-202"}})
		result, err := database.ImportPortableCatalog(ctx, library.ID, snapshot,
			storage.PortableCatalogImportOptions{EnrollSceneDiscovery: true})
		if err != nil || !result.Applied || result.MetadataLookupCount != 1 {
			t.Fatalf("stash import = %#v, %v", result, err)
		}
		want := map[string][]string{providers["privatebox"].ID: {unidentifiedScene}}
		targets, err := storage.MetadataRefreshTargetsForTest(database, library.ID, "discovery")
		if err != nil || !reflect.DeepEqual(targets, want) {
			t.Fatalf("stash import discovery targets = %v, want %v (providers %v), %v", targets, want,
				providerKeys(providers), err)
		}
		resumed, err := database.ImportPortableCatalog(ctx, library.ID, snapshot,
			storage.PortableCatalogImportOptions{EnrollSceneDiscovery: true})
		if err != nil || !resumed.Resumed || resumed.MetadataLookupCount != 0 {
			t.Fatalf("a resumed stash import enrolled again: %#v, %v", resumed, err)
		}

		// The search runs and identifies the scene. Resuming the same import
		// reads the scene's stored aliases, not the snapshot's, so the scene
		// is not searched again.
		due, err := database.ListDueMetadataProviderRefreshTargets(ctx, time.Now().UTC().Add(time.Second), 100)
		if err != nil || len(due) != 1 || due[0].EntityID != unidentifiedScene {
			t.Fatalf("due stash discovery = %#v, %v", due, err)
		}
		if err := database.MarkMetadataProviderRefreshScheduled(ctx, due[0], time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
		if err := storage.AttachSceneIdentityForTest(database, "privatebox", "external-201", unidentifiedScene); err != nil {
			t.Fatal(err)
		}
		resumed, err = database.ImportPortableCatalog(ctx, library.ID, snapshot,
			storage.PortableCatalogImportOptions{EnrollSceneDiscovery: true})
		if err != nil || !resumed.Resumed || resumed.MetadataLookupCount != 0 {
			t.Fatalf("a resumed stash import searched an identified scene again: %#v, %v", resumed, err)
		}
		if targets, err := storage.MetadataRefreshTargetsForTest(database, library.ID, "discovery"); err != nil ||
			len(targets) != 0 {
			t.Fatalf("discovery targets after the resumed import = %v, %v", targets, err)
		}
	})
}

// A provider that refreshes only on interest still runs its discovery
// searches: the action, searchExisting and the scanner all enroll them.
func TestOnInterestDiscoveryProviderRunsQueuedSearches(t *testing.T) {
	t.Parallel()
	forEachCharacterizationDatabase(t, "discovery-on-interest", func(t *testing.T, database *storage.Database) {
		params := newCapabilityProviderParams()
		fixture := newLibraryRefreshFixture(t, database)
		spec := params.stashBox
		spec.LibraryID, spec.Key, spec.Name, spec.Version = fixture.library.ID, "interestbox", "interestbox", "1"
		spec.RefreshPolicy = storage.MetadataRefreshPolicyOnInterest
		provider, err := database.CreateMetadataProviderWithCredential(fixture.ctx, spec, "nonce", "ciphertext",
			"operator", true)
		if err != nil {
			t.Fatal(err)
		}
		if queued, err := database.QueueMetadataProviderDiscovery(fixture.ctx, provider.ID, "operator"); err != nil || !queued {
			t.Fatalf("search existing scenes = %v, %v", queued, err)
		}
		due, err := database.ListDueMetadataProviderRefreshTargets(fixture.ctx, time.Now().UTC().Add(time.Second), 100)
		if err != nil || len(due) != 1 || due[0].ProviderID != provider.ID || due[0].Purpose != "discovery" {
			t.Fatalf("an on-interest provider's discovery never ran: %#v, %v", due, err)
		}
	})
}

// Repeating Search existing scenes restarts the search from the first scene,
// so scenes an advanced cursor already passed are searched again.
func TestRepeatedSearchRestartsTheDiscoveryCursor(t *testing.T) {
	t.Parallel()
	forEachCharacterizationDatabase(t, "discovery-cursor", func(t *testing.T, database *storage.Database) {
		ctx := context.Background()
		params := newCapabilityProviderParams()
		library := createReconciliationLibrary(t, database, "Discovery cursor")
		for range 3 {
			if err := storage.SeedSceneForTest(database, library.ID); err != nil {
				t.Fatal(err)
			}
		}
		spec := params.stashBox
		spec.LibraryID, spec.Key, spec.Name, spec.Version = library.ID, "privatebox", "privatebox", "1"
		provider, err := database.CreateMetadataProviderWithCredential(ctx, spec, "nonce", "ciphertext", "operator", true)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := database.QueueMetadataProviderDiscovery(ctx, provider.ID, "operator"); err != nil {
			t.Fatal(err)
		}
		searched := []string{}
		// Two one-scene pages move the cursor past two scenes, and each
		// search runs and finds nothing.
		for range 2 {
			due, err := database.ListDueMetadataProviderRefreshTargets(ctx, time.Now().UTC().Add(time.Second), 1)
			if err != nil || len(due) != 1 {
				t.Fatalf("paged discovery = %#v, %v", due, err)
			}
			if err := database.MarkMetadataProviderRefreshScheduled(ctx, due[0], time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
			searched = append(searched, due[0].EntityID)
		}
		if _, err := database.QueueMetadataProviderDiscovery(ctx, provider.ID, "operator"); err != nil {
			t.Fatal(err)
		}
		due, err := database.ListDueMetadataProviderRefreshTargets(ctx, time.Now().UTC().Add(time.Second), 100)
		if err != nil || len(due) != 3 {
			t.Fatalf("the repeated search did not restart from the first scene: %#v, %v", due, err)
		}
		listed := map[string]bool{}
		for _, target := range due {
			listed[target.EntityID] = true
		}
		for _, sceneID := range searched {
			if !listed[sceneID] {
				t.Fatalf("scene %s the cursor had passed was not searched again: %#v", sceneID, due)
			}
		}
	})
}

// A new pHash re-enrolls an unmatched scene for discovery only with providers
// that declare SceneDiscovery, not every provider sent fingerprints.
func TestNewPHashReenrolsOnlyDiscoveryProviders(t *testing.T) {
	t.Parallel()
	forEachCharacterizationDatabase(t, "discovery-phash", func(t *testing.T, database *storage.Database) {
		ctx := context.Background()
		params := newCapabilityProviderParams()
		library := createReconciliationLibrary(t, database, "pHash discovery")
		source := createReconciliationSource(t, database, library.ID, "Media", t.TempDir())
		providers := map[string]storage.MetadataProvider{}
		for key, spec := range map[string]storage.CreateMetadataProviderParams{
			"privatebox": params.stashBox, "custom": params.customJSON, "gallery": params.gallery,
		} {
			spec.LibraryID, spec.Key, spec.Name, spec.Version = library.ID, key, key, "1"
			provider, err := database.CreateMetadataProviderWithCredential(ctx, spec, "nonce", "ciphertext", "operator", true)
			if err != nil {
				t.Fatalf("create %s: %v", key, err)
			}
			if provider, err = database.UpdateMetadataProviderPolicy(ctx, provider.ID,
				storage.UpdateMetadataProviderPolicyParams{OutboundEnabled: true, IncludeFingerprints: true,
					RefreshIntervalHours: 24, ContentProfile: provider.ContentProfile}, "operator"); err != nil {
				t.Fatalf("send %s fingerprints: %v", key, err)
			}
			providers[key] = provider
		}
		observeReconciliationFile(t, database, library.ID, source.ID, "Unmatched.mp4", strings.Repeat("c", 64), 42)
		work, err := database.ClaimPendingInspection(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := database.CompleteInspection(ctx, storage.InspectionResult{BlobID: work.BlobID,
			Container: "mp4", VideoCodec: "h264", Width: 1280, Height: 720, DurationMS: 30_000}); err != nil {
			t.Fatal(err)
		}
		scenes, err := database.ListScenes(ctx, library.ID)
		if err != nil || len(scenes) != 1 {
			t.Fatalf("scanned scenes = %#v, %v", scenes, err)
		}
		// The scanner's search ran and found nothing.
		if err := storage.ClearMetadataRefreshTargetsForTest(database, library.ID); err != nil {
			t.Fatal(err)
		}
		if err := database.UpsertMediaFingerprints(ctx, work.BlobID, []storage.MediaFingerprintInput{{
			Algorithm: storage.FingerprintStashVideoPHash, AlgorithmVersion: storage.FingerprintPHashVersion,
			Value: "0123456789abcdef", DurationMS: 30_000,
		}}); err != nil {
			t.Fatal(err)
		}
		targets, err := storage.MetadataRefreshTargetsForTest(database, library.ID, "discovery")
		if err != nil {
			t.Fatal(err)
		}
		if want := map[string][]string{providers["privatebox"].ID: {scenes[0].ID}}; !reflect.DeepEqual(targets, want) {
			t.Fatalf("pHash discovery targets = %v, want %v (providers %v)", targets, want, providerKeys(providers))
		}
	})
}

func TestSourceOrganizationScannerDiscovery(t *testing.T) {
	t.Parallel()
	forEachCharacterizationDatabase(t, "source-rules", func(t *testing.T, db *storage.Database) {
		ctx := context.Background()
		params := newCapabilityProviderParams()
		library := createReconciliationLibrary(t, db, "Organized")
		other := createReconciliationLibrary(t, db, "Other")
		createTag := func(libraryID string) string {
			tag, err := db.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{LibraryID: libraryID, Kind: storage.CatalogEntityTag, Name: "Drama"})
			if err != nil {
				t.Fatal(err)
			}
			return tag.ID
		}
		tagID := createTag(library.ID)
		foreignTag := createTag(other.ID)
		var preferred, foreignProvider string
		for _, input := range []struct {
			libraryID, key string
			spec           storage.CreateMetadataProviderParams
		}{
			{library.ID, "privatebox", params.stashBox}, {library.ID, "tmdb-movies", params.tmdb}, {other.ID, "foreign", params.tmdb},
		} {
			spec := input.spec
			spec.LibraryID, spec.Key, spec.Name, spec.Version = input.libraryID, input.key, input.key, "1"
			provider, err := db.CreateMetadataProviderWithCredential(ctx, spec, "nonce", "ciphertext", "operator", true)
			if err != nil {
				t.Fatal(err)
			}
			if input.key == "tmdb-movies" {
				preferred = provider.ID
			}
			if input.key == "foreign" {
				foreignProvider = provider.ID
			}
		}
		sourceParams := storage.CreateLibrarySourceParams{LibraryID: library.ID, Name: "Archive", Kind: storage.LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true}
		for _, invalid := range []storage.SourceOrganization{
			{DefaultTagIDs: []string{foreignTag}}, {DefaultTagIDs: []string{tagID, tagID}}, {PreferredProviderID: foreignProvider},
			{FolderRules: []storage.SourceFolderRule{{Folder: "../nested", ContentType: "film"}}},
			{FolderRules: []storage.SourceFolderRule{{Folder: "Movies", ContentType: "film"}, {Folder: "Movies", ContentType: "scene"}}},
		} {
			sourceParams.Organization = &invalid
			if _, err := db.CreateLibrarySource(ctx, sourceParams); !errors.Is(err, storage.ErrInvalidLibrarySource) {
				t.Fatalf("invalid organization accepted: %#v %v", invalid, err)
			}
		}
		sourceParams.Organization = &storage.SourceOrganization{DefaultTagIDs: []string{tagID}, PreferredProviderID: preferred,
			FolderRules: []storage.SourceFolderRule{{Folder: "Videos/100%_Films", ContentType: "film"}, {Folder: "Videos", ContentType: "scene"}}}
		source, err := db.CreateLibrarySource(ctx, sourceParams)
		if err != nil {
			t.Fatal(err)
		}
		observeReconciliationFile(t, db, library.ID, source.ID, "Videos/100%_Films/Movie.mp4", strings.Repeat("a", 64), 42)
		work, err := db.ClaimPendingInspection(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.CompleteInspection(ctx, storage.InspectionResult{BlobID: work.BlobID, Container: "mp4", VideoCodec: "h264", Width: 1280, Height: 720, DurationMS: 30000}); err != nil {
			t.Fatal(err)
		}
		page, err := db.ListScenesPage(ctx, storage.ListScenesPageParams{LibraryID: library.ID, Limit: 10, ContentType: "film"})
		scenes := page.Items
		if err != nil || len(scenes) != 1 || scenes[0].ContentType != "film" {
			t.Fatalf("folder classification: %+v, %v", scenes, err)
		}
		id := scenes[0].ID
		tags, err := db.ListSceneCatalogEntities(ctx, id, storage.CatalogEntityTag)
		if err != nil || len(tags) != 1 || tags[0].ID != tagID {
			t.Fatalf("tags: %v %v", tags, err)
		}
		targets, err := storage.MetadataRefreshTargetsForTest(db, library.ID, "discovery")
		if err != nil || !reflect.DeepEqual(targets, map[string][]string{preferred: {id}}) {
			t.Fatalf("unexpected scanner targets: %v, %v", targets, err)
		}
		review, err := db.ReviewSourceTypes(ctx, library.ID)
		if err != nil || len(review) != 1 || review[0].TitleCount != 0 {
			t.Fatalf("covered titles must be excluded: %+v %v", review, err)
		}
		sourceParams.Organization = nil
		saved, err := db.UpdateLibrarySource(ctx, source.ID, sourceParams)
		if err != nil || !reflect.DeepEqual(saved.Organization, source.Organization) {
			t.Fatalf("legacy update lost settings: %+v, %v", saved, err)
		}
		for folder, want := range map[string]string{"Video": "unclassified", "Videos": "scene", "Videos/100%_Film": "unclassified", "Videos/100%_Films": "film"} {
			sourceParams.Organization = &storage.SourceOrganization{FolderRules: []storage.SourceFolderRule{{Folder: folder, ContentType: want}}}
			if want == "unclassified" {
				sourceParams.Organization.FolderRules[0].ContentType = "scene"
			}
			if _, err := db.UpdateLibrarySource(ctx, source.ID, sourceParams); err != nil {
				t.Fatal(err)
			}
			graph, err := db.GetCanonicalSceneGraph(ctx, id)
			if err != nil || graph.Scene.ContentType != want {
				t.Fatalf("folder %s want %s got %s: %v", folder, want, graph.Scene.ContentType, err)
			}
		}
	})
}
