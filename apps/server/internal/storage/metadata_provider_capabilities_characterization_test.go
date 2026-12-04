package storage_test

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"
)

// Storage-side provider quirk characterization. These tests pin
// what each storage site that branches on a provider does for every kind of
// provider: backfill when a provider is created or enabled, timestamp.trade
// enrollment, JavDB interest and identity. They drive public storage calls.
// They were committed against the literal checks
// and pass unchanged now that the sites read the capability declaration;
// the one approved selection change is in the library
// refresh characterization. A later change removed discovery on create and enable
// for every provider; the operator now chooses (metadata_discovery_test.go).

// forEachCharacterizationDatabase runs a characterization, as the subtest
// name, on a new database.
func forEachCharacterizationDatabase(t *testing.T, name string, run func(*testing.T, *storage.Database)) {
	t.Run(name, func(t *testing.T) { run(t, storagetest.Open(t)) })
}

// capabilityProviderParams builds create parameters for each provider kind
// the characterization covers.
type capabilityProviderParams struct {
	stashBox, tmdb, customJSON, gallery, timestampTrade, babepedia, javdb storage.CreateMetadataProviderParams
}

func newCapabilityProviderParams() capabilityProviderParams {
	accepted := time.Now().UTC()
	website := func(pluginID, host string, fields ...string) storage.CreateMetadataProviderParams {
		return storage.CreateMetadataProviderParams{Adapter: storage.MetadataProviderAdapterPlugin, PluginID: pluginID,
			ContentProfile: storage.MetadataContentProfileAdult, Endpoint: "https://" + host,
			AllowedFields: fields, ImageHosts: []string{host}, RefreshPolicy: storage.MetadataRefreshPolicyOnInterest}
	}
	return capabilityProviderParams{
		stashBox: storage.CreateMetadataProviderParams{Adapter: storage.MetadataProviderAdapterStashBox,
			ContentProfile: storage.MetadataContentProfileAdult, Endpoint: "https://stash.example/graphql",
			AllowedFields: []string{"external_alias", "performers"}},
		tmdb: storage.CreateMetadataProviderParams{Adapter: storage.MetadataProviderAdapterPlugin,
			PluginID: storage.MetadataTMDBPluginID, ContentProfile: storage.MetadataContentProfileGeneral,
			Endpoint: "https://api.themoviedb.org/3", TermsAcceptedAt: &accepted, AllowedFields: []string{"external_alias"}},
		customJSON: storage.CreateMetadataProviderParams{Adapter: storage.MetadataProviderAdapterCustomJSON,
			Endpoint: "https://metadata.example/claims", AllowedFields: []string{"name"}},
		gallery: storage.CreateMetadataProviderParams{Adapter: storage.MetadataProviderAdapterPerformerGallery,
			ContentProfile: storage.MetadataContentProfileAdult, Endpoint: "https://gallery.example/feed",
			AllowedFields: []string{"performer_image_set"}, ImageHosts: []string{"images.example"}},
		timestampTrade: storage.CreateMetadataProviderParams{Adapter: storage.MetadataProviderAdapterPlugin,
			PluginID: storage.MetadataTimestampTradePluginID, ContentProfile: storage.MetadataContentProfileAdult,
			Endpoint: "https://timestamp.trade", AllowedFields: []string{"marker_set"}},
		babepedia: website(storage.MetadataBabepediaPluginID, "www.babepedia.com", "external_alias",
			"performer_image_set"),
		javdb: website(storage.MetadataJavDBPluginID, "javdb.com", "external_alias", "performers"),
	}
}

func TestProviderEnableBackfillCharacterization(t *testing.T) {
	t.Parallel()
	forEachCharacterizationDatabase(t, "enable-backfill", runProviderEnableBackfillCharacterization)
}

// runProviderEnableBackfillCharacterization pins the backfills that enabling
// outbound access queues for each provider kind (UpdateMetadataProviderPolicy).
func runProviderEnableBackfillCharacterization(t *testing.T, database *storage.Database) {
	params := newCapabilityProviderParams()
	fixture := newLibraryRefreshFixture(t, database)
	for _, spec := range []libraryRefreshProvider{
		{key: "stashdb", params: params.stashBox},
		{key: "privatebox", params: params.stashBox},
		{key: "theporndb", params: params.customJSON},
		{key: "tmdb", params: params.tmdb},
		{key: "tmdb-movies", params: params.tmdb},
		{key: "gallery", params: params.gallery},
		{key: "timestamp-trade", params: params.timestampTrade},
		{key: "babepedia", params: params.babepedia},
		{key: "javdb", params: params.javdb},
		{key: "custom", params: params.customJSON},
	} {
		spec.outbound, spec.live = true, true
		fixture.add(spec)
	}
	queued, err := storage.MetadataRefreshBackfillsForTest(database, fixture.library.ID)
	if err != nil {
		t.Fatal(err)
	}
	expected := map[string][]string{
		"refresh": fixture.ids("stashdb", "privatebox", "gallery"),
		// Enabling queues no discovery for any provider, presets included:
		// existing scenes are searched only when the operator asks
		// (searchExisting, metadata_discovery_test.go).
	}
	if !reflect.DeepEqual(queued, expected) {
		t.Fatalf("enabling queued %v, want %v (providers %v)", queued, expected, providerKeys(fixture.providers))
	}
}

func TestProviderCreateBackfillCharacterization(t *testing.T) {
	t.Parallel()
	forEachCharacterizationDatabase(t, "create-backfill", runProviderCreateBackfillCharacterization)
}

// runProviderCreateBackfillCharacterization pins the backfills creating an
// outbound provider with a credential queues (CreateMetadataProviderWithCredential).
func runProviderCreateBackfillCharacterization(t *testing.T, database *storage.Database) {
	params := newCapabilityProviderParams()
	fixture := newLibraryRefreshFixture(t, database)
	for key, spec := range map[string]storage.CreateMetadataProviderParams{
		"privatebox":  params.stashBox,
		"theporndb":   params.customJSON,
		"tmdb-movies": params.tmdb,
		"gallery":     params.gallery,
	} {
		spec.LibraryID, spec.Key, spec.Name, spec.Version = fixture.library.ID, key, key, "1"
		provider, err := database.CreateMetadataProviderWithCredential(fixture.ctx, spec, "nonce", "ciphertext",
			"operator", true)
		if err != nil {
			t.Fatalf("create %s: %v", key, err)
		}
		fixture.providers[key] = provider
	}
	queued, err := storage.MetadataRefreshBackfillsForTest(database, fixture.library.ID)
	if err != nil {
		t.Fatal(err)
	}
	// As on enable, creating queues no discovery, whatever the key.
	expected := map[string][]string{}
	if !reflect.DeepEqual(queued, expected) {
		t.Fatalf("creating queued %v, want %v (providers %v)", queued, expected, providerKeys(fixture.providers))
	}
}

func TestTimestampTradeEnrolmentCharacterization(t *testing.T) {
	t.Parallel()
	forEachCharacterizationDatabase(t, "timestamp-enrolment", runTimestampTradeEnrolmentCharacterization)
}

// stashBoxSceneAlias gives sceneID a stash-box scene alias through provider.
func stashBoxSceneAlias(t *testing.T, database *storage.Database, provider storage.MetadataProvider, sceneID,
	externalID string) {
	t.Helper()
	if err := database.AccumulateSceneMetadataClaims(context.Background(), provider.ID, sceneID,
		[]storage.ProviderMetadataClaim{{Field: "external_alias",
			ValueJSON:    json.RawMessage(`{"namespace":"` + provider.Key + `","externalId":"` + externalID + `"}`),
			EvidenceJSON: json.RawMessage(`{"match":"fingerprint"}`), Confidence: 1, Authority: 50,
			ObservedAt: time.Now().UTC()}}); err != nil {
		t.Fatalf("alias scene through %s: %v", provider.Key, err)
	}
}

// runTimestampTradeEnrolmentCharacterization pins which providers enroll a
// scene for a marker pull once it has a stash-box ID: on enable, every scene
// already linked; afterwards, each scene a claim links.
func runTimestampTradeEnrolmentCharacterization(t *testing.T, database *storage.Database) {
	params := newCapabilityProviderParams()
	fixture := newLibraryRefreshFixture(t, database)
	scene := func() string {
		t.Helper()
		id, err := storage.SeedLibrarySceneForTest(database, fixture.library.ID)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	fixture.add(libraryRefreshProvider{key: "stashdb", params: params.stashBox, live: true})
	earlier, unlinked := scene(), scene()
	stashBoxSceneAlias(t, database, fixture.providers["stashdb"], earlier, "earlier")
	for _, spec := range []libraryRefreshProvider{
		{key: "timestamp-trade", params: params.timestampTrade, outbound: true, live: true},
		// Only an enabled, outbound timestamp.trade provider enrolls scenes.
		{key: "timestamp-offline", params: params.timestampTrade, live: true},
		{key: "javdb", params: params.javdb, outbound: true, live: true},
		{key: "custom", params: params.customJSON, outbound: true, live: true},
	} {
		fixture.add(spec)
	}
	later := scene()
	stashBoxSceneAlias(t, database, fixture.providers["stashdb"], later, "later")
	targets, err := storage.MetadataRefreshTargetsForTest(database, fixture.library.ID, "recurring")
	if err != nil {
		t.Fatal(err)
	}
	enrolled := map[string][]string{}
	for providerID, entities := range targets {
		if providerID != fixture.providers["stashdb"].ID {
			enrolled[providerID] = entities
		}
	}
	want := []string{earlier, later}
	if later < earlier {
		want = []string{later, earlier}
	}
	expected := map[string][]string{fixture.providers["timestamp-trade"].ID: want}
	if !reflect.DeepEqual(enrolled, expected) {
		t.Fatalf("enrolled %v, want %v (providers %v, unlinked scene %s)", enrolled, expected,
			providerKeys(fixture.providers), unlinked)
	}
}

func TestMetadataInterestCharacterization(t *testing.T) {
	t.Parallel()
	forEachCharacterizationDatabase(t, "interest", runMetadataInterestCharacterization)
}

// runMetadataInterestCharacterization pins which on-interest providers an
// interest hint queues: a performer page queues every on-interest provider
// with the performer's alias except JavDB; playback queues JavDB for the
// scene and then the scene's performers as a performer page would.
func runMetadataInterestCharacterization(t *testing.T, database *storage.Database) {
	params := newCapabilityProviderParams()
	fixture := newLibraryRefreshFixture(t, database)
	for _, spec := range []libraryRefreshProvider{
		{key: "javdb", params: params.javdb, outbound: true, live: true},
		{key: "babepedia", params: params.babepedia, outbound: true, live: true},
	} {
		fixture.add(spec)
	}
	performer, err := database.CreateCatalogEntity(fixture.ctx, storage.CreateCatalogEntityParams{
		LibraryID: fixture.library.ID, Kind: storage.CatalogEntityPerformer, Name: "Linked performer",
		Aliases: []storage.CreateCatalogEntityAliasParams{{Namespace: "javdb", ExternalID: "Actor1"},
			{Namespace: "babepedia", ExternalID: "Linked_Performer"}}})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := database.RecordMetadataInterest(fixture.ctx, []string{performer.ID}, now); err != nil {
		t.Fatal(err)
	}
	interest, err := storage.MetadataRefreshTargetsForTest(database, fixture.library.ID, "interest")
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string][]string{fixture.providers["babepedia"].ID: {performer.ID}}; !reflect.DeepEqual(interest, want) {
		t.Fatalf("performer interest queued %v, want %v (providers %v)", interest, want, providerKeys(fixture.providers))
	}

	sceneID, err := storage.SeedLibrarySceneForTest(database, fixture.library.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.AccumulateSceneMetadataClaims(fixture.ctx, fixture.providers["javdb"].ID, sceneID,
		[]storage.ProviderMetadataClaim{{Field: "external_alias",
			ValueJSON:    json.RawMessage(`{"namespace":"javdb","externalId":"AbC123"}`),
			EvidenceJSON: json.RawMessage(`{}`), Confidence: .85, Authority: 20, ObservedAt: now,
		}, {Field: "performers", ValueJSON: json.RawMessage(`[{"performer":{"id":"Actor1","name":"Linked performer"}}]`),
			EvidenceJSON: json.RawMessage(`{}`), Confidence: .85, Authority: 20, ObservedAt: now}}); err != nil {
		t.Fatal(err)
	}
	if err := storage.ClearMetadataRefreshTargetsForTest(database, fixture.library.ID); err != nil {
		t.Fatal(err)
	}
	if err := database.RecordSceneMetadataInterest(fixture.ctx, sceneID, now); err != nil {
		t.Fatal(err)
	}
	interest, err = storage.MetadataRefreshTargetsForTest(database, fixture.library.ID, "interest")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{fixture.providers["javdb"].ID: {sceneID},
		fixture.providers["babepedia"].ID: {performer.ID}}
	if !reflect.DeepEqual(interest, want) {
		t.Fatalf("playback interest queued %v, want %v (providers %v)", interest, want, providerKeys(fixture.providers))
	}
}

func TestProviderIdentityByNameCharacterization(t *testing.T) {
	t.Parallel()
	forEachCharacterizationDatabase(t, "identity", runProviderIdentityByNameCharacterization)
}

// runProviderIdentityByNameCharacterization pins which providers link a
// performer they name to an existing performer of the same name: every
// provider but JavDB, whose names are display labels.
func runProviderIdentityByNameCharacterization(t *testing.T, database *storage.Database) {
	params := newCapabilityProviderParams()
	fixture := newLibraryRefreshFixture(t, database)
	fixture.add(libraryRefreshProvider{key: "javdb", params: params.javdb, live: true})
	fixture.add(libraryRefreshProvider{key: "stashdb", params: params.stashBox, live: true})
	for key, merges := range map[string]bool{"javdb": false, "stashdb": true} {
		local, err := database.CreateCatalogEntity(fixture.ctx, storage.CreateCatalogEntityParams{
			LibraryID: fixture.library.ID, Kind: storage.CatalogEntityPerformer, Name: "Named by " + key})
		if err != nil {
			t.Fatal(err)
		}
		sceneID, err := storage.SeedLibrarySceneForTest(database, fixture.library.ID)
		if err != nil {
			t.Fatal(err)
		}
		// The same-name performer is on the scene: a single performer matches by name only there.
		if err := database.SetSceneCatalogEntities(fixture.ctx, sceneID, storage.CatalogEntityPerformer, []string{local.ID}); err != nil {
			t.Fatal(err)
		}
		if err := database.AccumulateSceneMetadataClaims(fixture.ctx, fixture.providers[key].ID, sceneID,
			[]storage.ProviderMetadataClaim{{Field: "performers",
				ValueJSON:    json.RawMessage(`[{"performer":{"id":"` + key + `-actor","name":"Named by ` + key + `"}}]`),
				EvidenceJSON: json.RawMessage(`{}`), Confidence: .85, Authority: 20,
				ObservedAt: time.Now().UTC()}}); err != nil {
			t.Fatalf("%s performers: %v", key, err)
		}
		owner, err := database.ResolveCatalogEntityAlias(fixture.ctx, fixture.library.ID, key, key+"-actor")
		if err != nil {
			t.Fatalf("%s alias: %v", key, err)
		}
		if got := owner == local.ID; got != merges {
			t.Fatalf("%s linked the same-name performer = %v, want %v", key, got, merges)
		}
	}
}
