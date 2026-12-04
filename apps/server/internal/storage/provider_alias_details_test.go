package storage_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// Provider ID details. An entity keeps every provider ID it was
// ever matched by, so later lookups still find it; the edit page needs to say
// which ID is the record claims are read from now and what the others are.
type aliasDetailsFixture struct {
	ctx      context.Context
	database *storage.Database
	library  storage.Library
	provider storage.MetadataProvider
}

func forEachAliasDetailsDatabase(t *testing.T, run func(*testing.T, aliasDetailsFixture)) {
	forEachCharacterizationDatabase(t, "alias-details", func(t *testing.T, database *storage.Database) {
		ctx := context.Background()
		library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Alias details"})
		if err != nil {
			t.Fatal(err)
		}
		provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
			LibraryID: library.ID, Key: "stashdb", Name: "StashDB", Version: "stash-box-v1",
			Adapter: storage.MetadataProviderAdapterPlugin, PluginID: storage.MetadataStashBoxPluginID,
			ContentProfile: storage.MetadataContentProfileAdult, Endpoint: "https://stashdb.example/graphql",
			AllowedFields: []string{"external_alias", "name", "disambiguation", "gender"},
		})
		if err != nil {
			t.Fatal(err)
		}
		run(t, aliasDetailsFixture{ctx: ctx, database: database, library: library, provider: provider})
	})
}

func (fixture aliasDetailsFixture) performer(t *testing.T, name string, aliases ...string) storage.CatalogEntity {
	t.Helper()
	params := storage.CreateCatalogEntityParams{LibraryID: fixture.library.ID, Kind: storage.CatalogEntityPerformer, Name: name}
	for _, alias := range aliases {
		params.Aliases = append(params.Aliases, storage.CreateCatalogEntityAliasParams{Namespace: "stashdb", ExternalID: alias})
	}
	entity, err := fixture.database.CreateCatalogEntity(fixture.ctx, params)
	if err != nil {
		t.Fatal(err)
	}
	return entity
}

// apply stores one provider apply: each field's claim carries the same evidence.
func (fixture aliasDetailsFixture) apply(t *testing.T, entityID, evidence string, observedAt time.Time,
	fields ...[2]string) {
	t.Helper()
	claims := make([]storage.ProviderMetadataClaim, 0, len(fields))
	for _, field := range fields {
		claims = append(claims, storage.ProviderMetadataClaim{Field: field[0], ValueJSON: json.RawMessage(field[1]),
			EvidenceJSON: json.RawMessage(evidence), Confidence: 1, Authority: 50, ObservedAt: observedAt})
	}
	if _, err := fixture.database.AccumulateMetadataClaims(fixture.ctx, fixture.provider.ID, entityID, claims); err != nil {
		t.Fatal(err)
	}
}

// flood stores count distinct newer claims from one record, 500 per apply.
func (fixture aliasDetailsFixture) flood(t *testing.T, entityID, externalID string, count int, from time.Time) {
	t.Helper()
	for start := 0; start < count; start += 500 {
		fields := [][2]string{}
		for index := start; index < min(count, start+500); index++ {
			fields = append(fields, [2]string{"gender", fmt.Sprintf(`"value-%d"`, index)})
		}
		fixture.apply(t, entityID, `{"externalId":"`+externalID+`"}`, from.Add(time.Duration(start)*time.Second), fields...)
	}
}

func (fixture aliasDetailsFixture) details(t *testing.T, entityID string) storage.ProviderAliasDetails {
	t.Helper()
	details, err := fixture.database.CatalogEntityAliasDetails(fixture.ctx, entityID)
	if err != nil {
		t.Fatal(err)
	}
	return details
}

func pluginEvidenceJSON(source string) string {
	return `{"plugin":{"id":"app.velvetproject.metadata.stashbox","version":"1","contract":"metadata-provider.v2"},"sourceEvidence":` +
		source + `}`
}

func aliasField(externalID string) [2]string {
	return [2]string{"external_alias", `{"namespace":"stashdb","externalId":"` + externalID + `"}`}
}

type wantAliasDetail struct {
	externalID, status, mergedInto, name, disambiguation string
	lastSeen                                             *time.Time
}

func requireAliasDetails(t *testing.T, got storage.ProviderAliasDetails, want ...wantAliasDetail) {
	t.Helper()
	requireAliasDetailItems(t, got.Items, "stashdb", "https://stashdb.example/performers/", want...)
	if got.Incomplete {
		t.Fatal("details are marked incomplete")
	}
}

func requireAliasDetailItems(t *testing.T, got []storage.ProviderAliasDetail, namespace, page string,
	want ...wantAliasDetail) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("details = %#v, want %d", got, len(want))
	}
	for index, expected := range want {
		detail := got[index]
		if detail.Namespace != namespace || detail.ExternalID != expected.externalID ||
			string(detail.Status) != expected.status || detail.MergedIntoExternalID != expected.mergedInto ||
			detail.Name != expected.name || detail.Disambiguation != expected.disambiguation {
			t.Fatalf("detail %d = %#v, want %#v", index, detail, expected)
		}
		if detail.URL != page+expected.externalID {
			t.Fatalf("detail %d URL = %q", index, detail.URL)
		}
		switch {
		case expected.lastSeen == nil && detail.LastSeenAt != nil:
			t.Fatalf("detail %d last seen = %v, want none", index, detail.LastSeenAt)
		case expected.lastSeen != nil && (detail.LastSeenAt == nil || !detail.LastSeenAt.Equal(*expected.lastSeen)):
			t.Fatalf("detail %d last seen = %v, want %v", index, detail.LastSeenAt, expected.lastSeen)
		}
	}
}

// The common case: the live record, a record the provider deleted and merged
// into it, and an older ID only the live record lists.
func TestProviderAliasDetailsNameTheCurrentRecordAndWhatTheOtherIDsAre(t *testing.T) {
	t.Parallel()
	forEachAliasDetailsDatabase(t, func(t *testing.T, fixture aliasDetailsFixture) {
		earlier := time.Date(2026, 10, 1, 8, 0, 0, 0, time.UTC)
		later := time.Date(2026, 11, 12, 9, 30, 0, 0, time.UTC)
		// Created with the merged ID first, so storage order is not the answer.
		performer := fixture.performer(t, "Clara Chapel", "0c8b-merged")
		// The deleted record, fetched before StashDB merged it; Core's own
		// top-level evidence states the merge.
		fixture.apply(t, performer.ID, `{"externalId":"0c8b-merged","deleted":true,"mergedIntoId":"30eb-live"}`,
			earlier, [2]string{"name", `"Clara Corvine"`}, [2]string{"disambiguation", `"X-Arc"`},
			aliasField("0c8b-merged"))
		// The live record, through the plugin: its external_alias claims list
		// itself, the merged record and an older ID Velvet has no claims for.
		fixture.apply(t, performer.ID, pluginEvidenceJSON(`{"externalId":"30eb-live","deleted":false}`), later,
			[2]string{"name", `"Clara Chapel"`}, aliasField("30eb-live"), aliasField("0c8b-merged"),
			aliasField("249b-older"))

		requireAliasDetails(t, fixture.details(t, performer.ID),
			wantAliasDetail{externalID: "30eb-live", status: "current", name: "Clara Chapel", lastSeen: &later},
			wantAliasDetail{externalID: "0c8b-merged", status: "merged", mergedInto: "30eb-live",
				name: "Clara Corvine", disambiguation: "X-Arc", lastSeen: &earlier},
			wantAliasDetail{externalID: "249b-older", status: "unknown", mergedInto: "30eb-live"},
		)
	})
}

func TestProviderAliasDetailsMarkADeletedRecordWithoutATarget(t *testing.T) {
	t.Parallel()
	forEachAliasDetailsDatabase(t, func(t *testing.T, fixture aliasDetailsFixture) {
		observed := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
		performer := fixture.performer(t, "Gone", "gone-1")
		fixture.apply(t, performer.ID, pluginEvidenceJSON(`{"externalId":"gone-1","deleted":true}`), observed,
			[2]string{"name", `"Gone Performer"`})
		requireAliasDetails(t, fixture.details(t, performer.ID),
			wantAliasDetail{externalID: "gone-1", status: "deleted", name: "Gone Performer", lastSeen: &observed})
	})
}

// Two live records really are two identities; each keeps its own name.
func TestProviderAliasDetailsKeepTwoLiveRecordsCurrent(t *testing.T) {
	t.Parallel()
	forEachAliasDetailsDatabase(t, func(t *testing.T, fixture aliasDetailsFixture) {
		first := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
		second := time.Date(2026, 9, 2, 0, 0, 0, 0, time.UTC)
		performer := fixture.performer(t, "Two people", "a-first", "b-second")
		fixture.apply(t, performer.ID, pluginEvidenceJSON(`{"externalId":"b-second"}`), second,
			[2]string{"name", `"Second Person"`}, [2]string{"disambiguation", `"Studio B"`})
		fixture.apply(t, performer.ID, `{"externalId":"a-first"}`, first, [2]string{"name", `"First Person"`})
		requireAliasDetails(t, fixture.details(t, performer.ID),
			wantAliasDetail{externalID: "a-first", status: "current", name: "First Person", lastSeen: &first},
			wantAliasDetail{externalID: "b-second", status: "current", name: "Second Person",
				disambiguation: "Studio B", lastSeen: &second},
		)
	})
}

// A record's name and state come from its most recent claims.
func TestProviderAliasDetailsReadTheMostRecentClaims(t *testing.T) {
	t.Parallel()
	forEachAliasDetailsDatabase(t, func(t *testing.T, fixture aliasDetailsFixture) {
		before := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
		after := time.Date(2026, 8, 20, 0, 0, 0, 0, time.UTC)
		performer := fixture.performer(t, "Renamed", "r-1")
		fixture.apply(t, performer.ID, pluginEvidenceJSON(`{"externalId":"r-1"}`), after,
			[2]string{"name", `"New Name"`})
		fixture.apply(t, performer.ID, pluginEvidenceJSON(`{"externalId":"r-1","deleted":true}`), before,
			[2]string{"name", `"Old Name"`})
		requireAliasDetails(t, fixture.details(t, performer.ID),
			wantAliasDetail{externalID: "r-1", status: "current", name: "New Name", lastSeen: &after})
	})
}

// Stored observation times have variable precision: 00:00:00Z is earlier
// than 00:00:00.1Z although it sorts after it as text.
func TestProviderAliasDetailsOrderObservationsByTimeNotText(t *testing.T) {
	t.Parallel()
	forEachAliasDetailsDatabase(t, func(t *testing.T, fixture aliasDetailsFixture) {
		whole := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
		fraction := whole.Add(100 * time.Millisecond)
		performer := fixture.performer(t, "Precise", "p-1")
		fixture.apply(t, performer.ID, `{"externalId":"p-1","deleted":true}`, whole, [2]string{"name", `"Older"`})
		fixture.apply(t, performer.ID, `{"externalId":"p-1"}`, fraction, [2]string{"name", `"Newer"`})
		requireAliasDetails(t, fixture.details(t, performer.ID),
			wantAliasDetail{externalID: "p-1", status: "current", name: "Newer", lastSeen: &fraction})
	})
}

// Many newer claims from one record never push another record's state and
// name out of the answer.
func TestProviderAliasDetailsKeepOlderRecordsBehindManyNewerClaims(t *testing.T) {
	t.Parallel()
	forEachAliasDetailsDatabase(t, func(t *testing.T, fixture aliasDetailsFixture) {
		old := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
		newer := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
		performer := fixture.performer(t, "Busy", "a-busy", "b-quiet")
		fixture.apply(t, performer.ID, `{"externalId":"b-quiet"}`, old, [2]string{"name", `"Quiet Person"`},
			[2]string{"disambiguation", `"Quiet Label"`})
		fixture.apply(t, performer.ID, `{"externalId":"a-busy"}`, newer, [2]string{"name", `"Busy Person"`})
		fixture.flood(t, performer.ID, "a-busy", 5001, newer.Add(time.Hour))
		details := fixture.details(t, performer.ID)
		quiet := details.Items[len(details.Items)-1]
		if len(details.Items) != 2 || details.Items[0].ExternalID != "a-busy" || quiet.ExternalID != "b-quiet" ||
			quiet.Status != storage.ProviderAliasCurrent || quiet.Name != "Quiet Person" ||
			quiet.Disambiguation != "Quiet Label" || details.Incomplete {
			t.Fatalf("details = %#v", details)
		}
	})
}

// A record's claims that share its latest instant are read together, so a
// row cut-off can never split them: here the merge is stated on the name's
// claim and not on the other claim of the same instant.
func TestProviderAliasDetailsReadEveryClaimOfTheLatestInstant(t *testing.T) {
	t.Parallel()
	forEachAliasDetailsDatabase(t, func(t *testing.T, fixture aliasDetailsFixture) {
		instant := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
		live := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
		performer := fixture.performer(t, "Split", "live-1", "merged-2")
		fixture.apply(t, performer.ID, `{"externalId":"merged-2","deleted":true,"mergedIntoId":"live-1"}`, instant,
			[2]string{"name", `"Merged Name"`})
		fixture.apply(t, performer.ID, `{"externalId":"merged-2"}`, instant, [2]string{"gender", `"female"`})
		fixture.apply(t, performer.ID, `{"externalId":"live-1"}`, live, [2]string{"name", `"Live Name"`})
		fixture.flood(t, performer.ID, "live-1", 4998, live.Add(time.Hour))
		requireAliasDetails(t, fixture.details(t, performer.ID),
			wantAliasDetail{externalID: "live-1", status: "current", name: "Live Name",
				lastSeen: ptrTime(live.Add(time.Hour + 4500*time.Second))},
			wantAliasDetail{externalID: "merged-2", status: "merged", mergedInto: "live-1", name: "Merged Name",
				lastSeen: &instant},
		)
	})
}

func ptrTime(value time.Time) *time.Time { return &value }

// Three live records that list each other in a cycle cannot be ordered:
// they all stay current, which shows the several-identities warning.
func TestProviderAliasDetailsKeepACycleOfListingsCurrent(t *testing.T) {
	t.Parallel()
	forEachAliasDetailsDatabase(t, func(t *testing.T, fixture aliasDetailsFixture) {
		observed := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
		performer := fixture.performer(t, "Cycle", "a-1", "b-2", "c-3")
		for _, pair := range [][2]string{{"a-1", "b-2"}, {"b-2", "c-3"}, {"c-3", "a-1"}} {
			fixture.apply(t, performer.ID, `{"externalId":"`+pair[0]+`"}`, observed,
				[2]string{"name", `"Name ` + pair[0] + `"`}, aliasField(pair[1]))
		}
		requireAliasDetails(t, fixture.details(t, performer.ID),
			wantAliasDetail{externalID: "a-1", status: "current", name: "Name a-1", lastSeen: &observed},
			wantAliasDetail{externalID: "b-2", status: "current", name: "Name b-2", lastSeen: &observed},
			wantAliasDetail{externalID: "c-3", status: "current", name: "Name c-3", lastSeen: &observed},
		)
	})
}

// A cleared name or label stays cleared: the older value does not come back.
func TestProviderAliasDetailsKeepAClearedNameAndLabelCleared(t *testing.T) {
	t.Parallel()
	forEachAliasDetailsDatabase(t, func(t *testing.T, fixture aliasDetailsFixture) {
		before := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
		after := time.Date(2026, 8, 2, 0, 0, 0, 0, time.UTC)
		performer := fixture.performer(t, "Cleared", "c-1")
		fixture.apply(t, performer.ID, `{"externalId":"c-1"}`, before, [2]string{"name", `"Old Name"`},
			[2]string{"disambiguation", `"Old Label"`})
		fixture.apply(t, performer.ID, `{"externalId":"c-1"}`, after, [2]string{"name", `""`},
			[2]string{"disambiguation", `""`})
		requireAliasDetails(t, fixture.details(t, performer.ID),
			wantAliasDetail{externalID: "c-1", status: "current", lastSeen: &after})
	})
}

// Claims stored before adapters recorded which ID they fetched belong to the
// provider's only ID on the entity.
func TestProviderAliasDetailsAttributeUnlabelledClaimsToTheOnlyID(t *testing.T) {
	t.Parallel()
	forEachAliasDetailsDatabase(t, func(t *testing.T, fixture aliasDetailsFixture) {
		observed := time.Date(2026, 7, 4, 0, 0, 0, 0, time.UTC)
		performer := fixture.performer(t, "Legacy", "legacy-1")
		fixture.apply(t, performer.ID, `{}`, observed, [2]string{"name", `"Legacy Name"`})
		requireAliasDetails(t, fixture.details(t, performer.ID),
			wantAliasDetail{externalID: "legacy-1", status: "current", name: "Legacy Name", lastSeen: &observed})
	})
}

// With two IDs, an unlabeled claim belongs to neither.
func TestProviderAliasDetailsLeaveUnlabelledClaimsOfTwoIDsUnattributed(t *testing.T) {
	t.Parallel()
	forEachAliasDetailsDatabase(t, func(t *testing.T, fixture aliasDetailsFixture) {
		observed := time.Date(2026, 7, 4, 0, 0, 0, 0, time.UTC)
		performer := fixture.performer(t, "Ambiguous", "x-1", "x-2")
		fixture.apply(t, performer.ID, `{}`, observed, [2]string{"name", `"Whose Name"`})
		requireAliasDetails(t, fixture.details(t, performer.ID),
			wantAliasDetail{externalID: "x-1", status: "unknown"},
			wantAliasDetail{externalID: "x-2", status: "unknown"},
		)
	})
}

// Core's top-level evidence wins over the plugin's own on the same claim,
// for the record's ID and for its state.
func TestProviderAliasDetailsPreferTopLevelEvidenceOverSourceEvidence(t *testing.T) {
	t.Parallel()
	forEachAliasDetailsDatabase(t, func(t *testing.T, fixture aliasDetailsFixture) {
		observed := time.Date(2026, 7, 4, 0, 0, 0, 0, time.UTC)
		performer := fixture.performer(t, "Disagreeing", "top-1", "source-2")
		fixture.apply(t, performer.ID,
			`{"externalId":"top-1","deleted":false,"sourceEvidence":{"externalId":"source-2","deleted":true}}`,
			observed, [2]string{"name", `"Top Name"`})
		requireAliasDetails(t, fixture.details(t, performer.ID),
			wantAliasDetail{externalID: "top-1", status: "current", name: "Top Name", lastSeen: &observed},
			wantAliasDetail{externalID: "source-2", status: "unknown"},
		)
	})
}

// Past the record budget the answer says it is incomplete; the most recently
// seen records are the ones described.
func TestProviderAliasDetailsSayWhenTheRecordBudgetLeftRecordsOut(t *testing.T) {
	forEachAliasDetailsDatabase(t, func(t *testing.T, fixture aliasDetailsFixture) {
		defer storage.SetProviderAliasRecordBudgetForTest(1)()
		old := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
		recent := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
		performer := fixture.performer(t, "Budget", "new-1", "old-2")
		fixture.apply(t, performer.ID, `{"externalId":"old-2"}`, old, [2]string{"name", `"Old Record"`})
		fixture.apply(t, performer.ID, `{"externalId":"new-1"}`, recent, [2]string{"name", `"New Record"`})
		details := fixture.details(t, performer.ID)
		if !details.Incomplete {
			t.Fatalf("details = %#v, want incomplete", details)
		}
		requireAliasDetailItems(t, details.Items, "stashdb", "https://stashdb.example/performers/",
			wantAliasDetail{externalID: "new-1", status: "current", name: "New Record", lastSeen: &recent},
			wantAliasDetail{externalID: "old-2", status: "unknown"},
		)
	})
}

// A scene's provider IDs follow the same rules, from its scene-provider
// claims, with the title as the record's name.
func TestProviderAliasDetailsDescribeASceneFromItsProviderClaims(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "scene-alias-details", 1, func(t *testing.T, fixture sceneLinkingFixture) {
		provider, err := fixture.database.CreateMetadataProvider(fixture.ctx, storage.CreateMetadataProviderParams{
			LibraryID: fixture.library.ID, Key: "fansdb", Name: "FansDB", Version: "stash-box-v1",
			Adapter: storage.MetadataProviderAdapterPlugin, PluginID: storage.MetadataStashBoxPluginID,
			ContentProfile: storage.MetadataContentProfileAdult, Endpoint: "https://fansdb.example/graphql",
			AllowedFields: []string{"external_alias", "title"},
		})
		if err != nil {
			t.Fatal(err)
		}
		scene := fixture.scenes[0].ID
		earlier := time.Date(2026, 10, 1, 8, 0, 0, 0, time.UTC)
		later := time.Date(2026, 11, 12, 9, 30, 0, 0, time.UTC)
		apply := func(evidence string, observed time.Time, fields ...[2]string) {
			t.Helper()
			claims := []storage.ProviderMetadataClaim{}
			for _, field := range fields {
				claims = append(claims, storage.ProviderMetadataClaim{Field: field[0], ValueJSON: json.RawMessage(field[1]),
					EvidenceJSON: json.RawMessage(evidence), Confidence: 1, Authority: 50, ObservedAt: observed})
			}
			if err := fixture.database.AccumulateSceneMetadataClaims(fixture.ctx, provider.ID, scene, claims); err != nil {
				t.Fatal(err)
			}
		}
		sceneAlias := func(id string) [2]string {
			return [2]string{"external_alias", `{"namespace":"fansdb","externalId":"` + id + `"}`}
		}
		apply(`{"externalId":"s-merged","deleted":true,"mergedIntoId":"s-live"}`, earlier,
			[2]string{"title", `"Old Title"`}, sceneAlias("s-merged"))
		apply(pluginEvidenceJSON(`{"externalId":"s-live"}`), later, [2]string{"title", `"Live Title"`},
			sceneAlias("s-live"), sceneAlias("s-older"))
		details, err := fixture.database.SceneAliasDetails(fixture.ctx, scene)
		if err != nil {
			t.Fatal(err)
		}
		if details.Incomplete {
			t.Fatal("scene details are marked incomplete")
		}
		requireAliasDetailItems(t, details.Items, "fansdb", "https://fansdb.example/scenes/",
			wantAliasDetail{externalID: "s-live", status: "current", name: "Live Title", lastSeen: &later},
			wantAliasDetail{externalID: "s-merged", status: "merged", mergedInto: "s-live", name: "Old Title",
				lastSeen: &earlier},
			wantAliasDetail{externalID: "s-older", status: "unknown", mergedInto: "s-live"},
		)
	})
}

// Only a stash-box provider's own http(s) endpoint, without credentials,
// gives record pages, for performers, studios, tags and scenes.
func TestProviderAliasRecordPageURLs(t *testing.T) {
	t.Parallel()
	stashBox := func(endpoint string) storage.MetadataProvider {
		return storage.MetadataProvider{Adapter: storage.MetadataProviderAdapterPlugin,
			PluginID: storage.MetadataStashBoxPluginID, Endpoint: endpoint}
	}
	for _, test := range []struct {
		provider   storage.MetadataProvider
		kind, want string
	}{
		{stashBox("https://stashdb.org/graphql"), "performer", "https://stashdb.org/performers/id-1"},
		{stashBox("https://stashdb.org/graphql"), "studio", "https://stashdb.org/studios/id-1"},
		{stashBox("https://stashdb.org/graphql"), "tag", "https://stashdb.org/tags/id-1"},
		{stashBox("https://stashdb.org/graphql"), "scene", "https://stashdb.org/scenes/id-1"},
		{stashBox("http://box.example/sub/graphql/"), "scene", "http://box.example/sub/scenes/id-1"},
		{stashBox("https://stashdb.org/graphql"), "group", ""},
		{stashBox("ftp://stashdb.org/graphql"), "performer", ""},
		{stashBox("javascript:alert(1)"), "performer", ""},
		{stashBox("https://user:secret@stashdb.org/graphql"), "performer", ""},
		{storage.MetadataProvider{Adapter: storage.MetadataProviderAdapterPlugin,
			PluginID: storage.MetadataTMDBPluginID, Endpoint: "https://api.themoviedb.org"}, "performer", ""},
	} {
		if got := test.provider.RecordPageURL(test.kind, "id-1"); got != test.want {
			t.Errorf("%s %s page = %q, want %q", test.provider.Endpoint, test.kind, got, test.want)
		}
	}
}

// Evidence that is valid JSON for Core but that Postgres cannot read as
// jsonb (here a \u0000 escape) never fails the read: the record is still
// described from its other claims.
func TestProviderAliasDetailsSurviveEvidencePostgresCannotParse(t *testing.T) {
	t.Parallel()
	forEachAliasDetailsDatabase(t, func(t *testing.T, fixture aliasDetailsFixture) {
		unreadable := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
		clean := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
		performer := fixture.performer(t, "Odd evidence", "null-1", "other-2")
		fixture.apply(t, performer.ID, `{"externalId":"null-1","unrelated":"\u0000"}`, unreadable,
			[2]string{"gender", `"female"`})
		fixture.apply(t, performer.ID, `{"externalId":"null-1"}`, clean, [2]string{"name", `"Clean Name"`})
		requireAliasDetails(t, fixture.details(t, performer.ID),
			wantAliasDetail{externalID: "null-1", status: "current", name: "Clean Name", lastSeen: &clean},
			wantAliasDetail{externalID: "other-2", status: "unknown"},
		)
	})
}

// Evidence that is not JSON at all, stored before writers validated it,
// names no record and does not fail the read.
func TestProviderAliasDetailsIgnoreEvidenceThatIsNotJSON(t *testing.T) {
	t.Parallel()
	forEachAliasDetailsDatabase(t, func(t *testing.T, fixture aliasDetailsFixture) {
		broken := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
		clean := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
		performer := fixture.performer(t, "Broken evidence", "good-1", "other-2")
		fixture.apply(t, performer.ID, `{"externalId":"good-1"}`, broken, [2]string{"gender", `"female"`})
		if err := storage.SetEntityClaimEvidenceForTest(fixture.database, performer.ID, "gender",
			`{"externalId":"good-1",`); err != nil {
			t.Fatal(err)
		}
		fixture.apply(t, performer.ID, `{"externalId":"good-1"}`, clean, [2]string{"name", `"Good Name"`})
		requireAliasDetails(t, fixture.details(t, performer.ID),
			wantAliasDetail{externalID: "good-1", status: "current", name: "Good Name", lastSeen: &clean},
			wantAliasDetail{externalID: "other-2", status: "unknown"},
		)
	})
}

// The evidence helper the details read uses is created by a migration that
// replays on a schema that already has it.
func TestProviderAliasDetailsMigrationReplays(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dsn := storagetest.DSN(t)
	database, err := storage.Open(ctx, storage.Config{DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	if err := storage.SetSchemaVersionForTest(database, storage.CurrentSchemaVersion-1); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = storage.Open(ctx, storage.Config{DSN: dsn})
	if err != nil {
		t.Fatalf("replay the evidence helper migration: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Replay"})
	if err != nil {
		t.Fatal(err)
	}
	provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "stashdb", Name: "StashDB", Version: "stash-box-v1",
		Adapter: storage.MetadataProviderAdapterPlugin, PluginID: storage.MetadataStashBoxPluginID,
		ContentProfile: storage.MetadataContentProfileAdult, Endpoint: "https://stashdb.example/graphql",
		AllowedFields: []string{"external_alias", "name"},
	})
	if err != nil {
		t.Fatal(err)
	}
	performer, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{LibraryID: library.ID,
		Kind: storage.CatalogEntityPerformer, Name: "Replayed",
		Aliases: []storage.CreateCatalogEntityAliasParams{{Namespace: "stashdb", ExternalID: "r-1"},
			{Namespace: "stashdb", ExternalID: "r-2"}}})
	if err != nil {
		t.Fatal(err)
	}
	observed := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	if _, err := database.AccumulateMetadataClaims(ctx, provider.ID, performer.ID, []storage.ProviderMetadataClaim{{
		Field: "name", ValueJSON: json.RawMessage(`"Replayed Name"`), EvidenceJSON: json.RawMessage(`{"externalId":"r-1"}`),
		Confidence: 1, Authority: 50, ObservedAt: observed}}); err != nil {
		t.Fatal(err)
	}
	details, err := database.CatalogEntityAliasDetails(ctx, performer.ID)
	if err != nil {
		t.Fatal(err)
	}
	requireAliasDetails(t, details,
		wantAliasDetail{externalID: "r-1", status: "current", name: "Replayed Name", lastSeen: &observed},
		wantAliasDetail{externalID: "r-2", status: "unknown"})
}

// A scene's details cover every alias its alias list returns: a current ID
// that sorts after 200 others is still described.
func TestProviderAliasDetailsCoverEverySceneAlias(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "scene-alias-tail", 1, func(t *testing.T, fixture sceneLinkingFixture) {
		provider, err := fixture.database.CreateMetadataProvider(fixture.ctx, storage.CreateMetadataProviderParams{
			LibraryID: fixture.library.ID, Key: "fansdb", Name: "FansDB", Version: "stash-box-v1",
			Adapter: storage.MetadataProviderAdapterPlugin, PluginID: storage.MetadataStashBoxPluginID,
			ContentProfile: storage.MetadataContentProfileAdult, Endpoint: "https://fansdb.example/graphql",
			AllowedFields: []string{"external_alias", "title"},
		})
		if err != nil {
			t.Fatal(err)
		}
		scene := fixture.scenes[0].ID
		for index := range 200 {
			if err := storage.AttachSceneIdentityForTest(fixture.database, "fansdb", fmt.Sprintf("a-%03d", index),
				scene); err != nil {
				t.Fatal(err)
			}
		}
		observed := time.Date(2026, 11, 12, 9, 30, 0, 0, time.UTC)
		if err := fixture.database.AccumulateSceneMetadataClaims(fixture.ctx, provider.ID, scene,
			[]storage.ProviderMetadataClaim{
				{Field: "title", ValueJSON: json.RawMessage(`"Live Title"`),
					EvidenceJSON: json.RawMessage(`{"externalId":"zzz-live"}`), Confidence: 1, Authority: 50, ObservedAt: observed},
				{Field: "external_alias", ValueJSON: json.RawMessage(`{"namespace":"fansdb","externalId":"zzz-live"}`),
					EvidenceJSON: json.RawMessage(`{"externalId":"zzz-live"}`), Confidence: 1, Authority: 50, ObservedAt: observed},
			}); err != nil {
			t.Fatal(err)
		}
		details, err := fixture.database.SceneAliasDetails(fixture.ctx, scene)
		if err != nil {
			t.Fatal(err)
		}
		if len(details.Items) != 201 || details.Items[0].ExternalID != "zzz-live" ||
			details.Items[0].Status != storage.ProviderAliasCurrent || details.Items[0].Name != "Live Title" ||
			details.Incomplete {
			t.Fatalf("scene details: %d items, first %#v, incomplete %v", len(details.Items), details.Items[0],
				details.Incomplete)
		}
	})
}
