package storage_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// identityFixture is a library with two providers and scenes, for cross-provider performer tests.
type identityFixture struct {
	t                   *testing.T
	ctx                 context.Context
	database            *storage.Database
	library             storage.Library
	scenes              []storage.Scene
	stashdb, theporndb  storage.MetadataProvider
	performerFieldNames []string
}

func newIdentityFixture(t *testing.T) *identityFixture {
	t.Helper()
	database, library, scenes := createEntityTestCatalog(t, 3)
	fixture := &identityFixture{t: t, ctx: context.Background(), database: database, library: library, scenes: scenes,
		performerFieldNames: []string{"name", "aliases", "urls", "gender", "birth_date", "external_alias", "country", "disambiguation", "performers"}}
	fixture.stashdb = fixture.provider("stashdb", "StashDB")
	fixture.theporndb = fixture.provider("theporndb", "ThePornDB")
	return fixture
}

func (fixture *identityFixture) provider(key, name string) storage.MetadataProvider {
	fixture.t.Helper()
	provider, err := fixture.database.CreateMetadataProvider(fixture.ctx, storage.CreateMetadataProviderParams{
		LibraryID: fixture.library.ID, Key: key, Name: name, Version: "1", AllowedFields: fixture.performerFieldNames})
	if err != nil {
		fixture.t.Fatal(err)
	}
	return provider
}

// claim is one provider claim; evidence defaults to an empty object.
type claim struct {
	field    string
	value    any
	evidence map[string]any
}

// performer creates a performer named name holding the provider's externalID, applies claims as
// that provider, and links it to the scenes at sceneIndexes.
func (fixture *identityFixture) performer(provider storage.MetadataProvider, externalID, name string, claims ...claim) storage.CatalogEntity {
	fixture.t.Helper()
	entity, err := fixture.database.CreateCatalogEntity(fixture.ctx, storage.CreateCatalogEntityParams{
		LibraryID: fixture.library.ID, Kind: storage.CatalogEntityPerformer, Name: name,
		Aliases: []storage.CreateCatalogEntityAliasParams{{Namespace: provider.Key, ExternalID: externalID}}})
	if err != nil {
		fixture.t.Fatal(err)
	}
	values := []storage.ProviderMetadataClaim{fixture.value(claim{field: "name", value: name}),
		fixture.value(claim{field: "external_alias", value: map[string]string{"namespace": provider.Key, "externalId": externalID}})}
	for _, item := range claims {
		values = append(values, fixture.value(item))
	}
	if _, err := fixture.database.AccumulateMetadataClaims(fixture.ctx, provider.ID, entity.ID, values); err != nil {
		fixture.t.Fatal(err)
	}
	return entity
}

func (fixture *identityFixture) value(item claim) storage.ProviderMetadataClaim {
	encoded, _ := json.Marshal(item.value)
	evidence := item.evidence
	if evidence == nil {
		evidence = map[string]any{}
	}
	encodedEvidence, _ := json.Marshal(evidence)
	return storage.ProviderMetadataClaim{Field: item.field, ValueJSON: encoded, EvidenceJSON: encodedEvidence,
		Confidence: 1, Authority: 100, ObservedAt: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)}
}

// onScenes links the scene at each index to exactly the given performers.
func (fixture *identityFixture) onScene(index int, performers ...storage.CatalogEntity) {
	fixture.t.Helper()
	ids := make([]string, len(performers))
	for i, performer := range performers {
		ids[i] = performer.ID
	}
	if err := fixture.database.SetSceneCatalogEntities(fixture.ctx, fixture.scenes[index].ID, storage.CatalogEntityPerformer, ids); err != nil {
		fixture.t.Fatal(err)
	}
}

func (fixture *identityFixture) reconcile(entity storage.CatalogEntity) storage.PerformerIdentityOutcome {
	fixture.t.Helper()
	outcome, err := fixture.database.ReconcilePerformerIdentity(fixture.ctx, entity.ID, true)
	if err != nil {
		fixture.t.Fatalf("reconcile %s: %v", entity.Name, err)
	}
	return outcome
}

func (fixture *identityFixture) exists(entity storage.CatalogEntity) bool {
	fixture.t.Helper()
	_, err := fixture.database.GetCatalogEntityGraph(fixture.ctx, entity.ID)
	return err == nil
}

func (fixture *identityFixture) aliasesOf(entityID string) []string {
	fixture.t.Helper()
	graph, err := fixture.database.GetCatalogEntityGraph(fixture.ctx, entityID)
	if err != nil {
		fixture.t.Fatal(err)
	}
	aliases := []string{}
	for _, alias := range graph.Aliases {
		aliases = append(aliases, alias.Namespace+":"+alias.ExternalID)
	}
	slices.Sort(aliases)
	return aliases
}

// halden builds the reported pair: StashDB's "Hollis Halden", whose aliases include "Hollie
// Halden" and whose URLs link her ThePornDB page, and ThePornDB's "Hollie Halden", both on one
// scene with the same gender.
func (fixture *identityFixture) halden() (stash, tpdb storage.CatalogEntity) {
	stash = fixture.performer(fixture.stashdb, "7538f679-0000-4000-8000-000000000001", "Hollis Halden",
		claim{field: "aliases", value: []string{"Hollie Halden", "Lush Lilac", "Hallie Halden"}},
		claim{field: "urls", value: []map[string]string{{"url": "https://theporndb.net/performers/hollis-halden-ts"},
			{"url": "https://www.iafd.com/person.rme/id=0000-halden"}}},
		claim{field: "gender", value: "TRANSGENDER_FEMALE"},
		claim{field: "country", value: "US"})
	tpdb = fixture.performer(fixture.theporndb, "bd2400bc-0000-4000-8000-000000000002", "Hollie Halden",
		claim{field: "gender", value: "TRANSGENDER_FEMALE"},
		claim{field: "urls", value: []map[string]string{{"url": "https://theporndb.net/performers/hollis-halden-ts"}}})
	fixture.onScene(0, stash, tpdb)
	return stash, tpdb
}

// The reported pair merges automatically: ThePornDB's name is one of StashDB's aliases, they
// share a scene, and StashDB links ThePornDB's page; StashDB's record has more claims, so it
// survives holding both providers' IDs, and the merge records its reason and evidence.
func TestCrossProviderPerformersWithAnAliasAndASharedSceneMergeAutomatically(t *testing.T) {
	t.Parallel()
	fixture := newIdentityFixture(t)
	stash, tpdb := fixture.halden()
	before, err := fixture.database.CatalogChangeGeneration(fixture.ctx)
	if err != nil {
		t.Fatal(err)
	}
	outcome := fixture.reconcile(tpdb)
	if len(outcome.Merged) != 1 || outcome.Merged[0].SurvivorID != stash.ID || outcome.Merged[0].SourceID != tpdb.ID {
		t.Fatalf("outcome %+v, want ThePornDB's record merged into StashDB's", outcome)
	}
	if fixture.exists(tpdb) {
		t.Fatal("ThePornDB's record still exists")
	}
	if got := fixture.aliasesOf(stash.ID); !slices.Equal(got, []string{"stashdb:7538f679-0000-4000-8000-000000000001",
		"theporndb:bd2400bc-0000-4000-8000-000000000002"}) {
		t.Fatalf("survivor aliases %v", got)
	}
	merges, err := fixture.database.ListCatalogEntityMerges(fixture.ctx, stash.ID)
	if err != nil || len(merges) != 1 || merges[0].Reason != "automatic: cross-provider match" {
		t.Fatalf("merge events %+v %v", merges, err)
	}
	evidence := string(merges[0].Evidence)
	for _, want := range []string{`"hollie halden"`, `"shared_scene"`, `"links_other_record"`} {
		if !strings.Contains(evidence, want) {
			t.Fatalf("merge evidence lacks %s: %s", want, evidence)
		}
	}
	if after, _ := fixture.database.CatalogChangeGeneration(fixture.ctx); after <= before {
		t.Fatalf("catalog generation %d after the merge, %d before: the directory cache would serve the old answer", after, before)
	}
}

// An unmerge is the operator's permanent "not the same": the pair is never merged again, and the
// unmerge returns the source's claims with its identity.
func TestAnUnmergedPairIsNeverMergedAgain(t *testing.T) {
	t.Parallel()
	fixture := newIdentityFixture(t)
	stash, tpdb := fixture.halden()
	fixture.reconcile(tpdb)
	if _, err := fixture.database.UnmergeCatalogEntity(fixture.ctx, stash.ID); err != nil {
		t.Fatal(err)
	}
	gender, err := fixture.database.ResolveMetadataField(fixture.ctx, tpdb.ID, "gender")
	if err != nil || string(gender.ValueJSON) != `"TRANSGENDER_FEMALE"` {
		t.Fatalf("the unmerged record's own claims did not come back: %+v %v", gender, err)
	}
	for _, entity := range []storage.CatalogEntity{tpdb, stash} {
		outcome := fixture.reconcile(entity)
		if len(outcome.Merged) != 0 || len(outcome.Skipped) != 1 || outcome.Skipped[0].Reason != storage.PerformerIdentityOperatorSeparated {
			t.Fatalf("after an unmerge, reconciling %s gave %+v", entity.Name, outcome)
		}
	}
}

// A common name alone never merges: two "Jessica"s from different providers with nothing else in
// common are proposed in Match Review, and an operator's keep_separate holds even after they later
// share a scene.
func TestACommonNameWithoutCorroborationIsOnlyProposed(t *testing.T) {
	t.Parallel()
	fixture := newIdentityFixture(t)
	first := fixture.performer(fixture.stashdb, "jessica-stash", "Jessica", claim{field: "gender", value: "FEMALE"})
	second := fixture.performer(fixture.theporndb, "jessica-tpdb", "Jessica", claim{field: "gender", value: "FEMALE"})
	fixture.onScene(0, first)
	fixture.onScene(1, second)
	outcome := fixture.reconcile(second)
	if len(outcome.Merged) != 0 || len(outcome.Proposed) != 1 || !fixture.exists(first) || !fixture.exists(second) {
		t.Fatalf("outcome %+v, want one proposal and both records kept", outcome)
	}
	items := fixture.identityItems(first, second)
	if len(items) != 1 {
		t.Fatalf("Match Review items %+v", items)
	}
	if _, err := fixture.database.ReviewMetadataMatchCandidate(fixture.ctx, items[0].ProviderID, items[0].ID,
		storage.MetadataMatchKeepSeparate, "operator"); err != nil {
		t.Fatal(err)
	}
	fixture.onScene(2, first, second)
	if outcome := fixture.reconcile(first); len(outcome.Merged) != 0 || len(outcome.Skipped) != 1 ||
		outcome.Skipped[0].Reason != storage.PerformerIdentityOperatorSeparated {
		t.Fatalf("after keep_separate and a shared scene: %+v", outcome)
	}
}

// Contradicting data stops an automatic merge: with a shared scene the pair goes to review, and
// without corroboration it is skipped. Birth dates a day apart do not contradict.
func TestDifferentTMDBPeopleSharingANameAndSceneNeedReview(t *testing.T) {
	f := newIdentityFixture(t)
	now := time.Now().UTC()
	_, err := f.database.CreateMetadataProvider(f.ctx, storage.CreateMetadataProviderParams{
		LibraryID: f.library.ID, Key: "movies", Name: "TMDB", Version: "1", Adapter: storage.MetadataProviderAdapterPlugin,
		PluginID: storage.MetadataTMDBPluginID, ContentProfile: storage.MetadataContentProfileGeneral, TermsAcceptedAt: &now,
		Endpoint: "https://api.themoviedb.org/3", AllowedFields: []string{"external_alias", "name", "overview"},
	})
	if err != nil {
		t.Fatal(err)
	}
	create := func(namespace, id string) storage.CatalogEntity {
		t.Helper()
		p, err := f.database.CreateCatalogEntity(f.ctx, storage.CreateCatalogEntityParams{
			LibraryID: f.library.ID, Kind: storage.CatalogEntityPerformer, Name: "Ava Example",
			Aliases: []storage.CreateCatalogEntityAliasParams{{Namespace: namespace, ExternalID: id}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	first, second := create("movies:person", "22"), create("plugin-tmdb:person", "33")
	f.onScene(0, first, second)
	if got := f.reconcile(second); len(got.Merged) != 0 || len(got.Proposed) != 1 || !f.exists(first) || !f.exists(second) {
		t.Fatalf("different TMDB people: %+v", got)
	}
	if _, err := f.database.MergeCatalogEntities(f.ctx, first.ID, second.ID, "manual"); !errors.Is(err, storage.ErrTMDBPersonConflict) {
		t.Fatalf("conflicting TMDB merge: %v", err)
	}
}

func TestContradictionsHoldAMergeForReview(t *testing.T) {
	t.Parallel()
	for _, item := range []struct {
		name             string
		first, second    []claim
		shareScene       bool
		merged, proposed int
		skipReason       string
	}{
		{"different genders, shared scene", []claim{{field: "gender", value: "FEMALE"}}, []claim{{field: "gender", value: "MALE"}}, true, 0, 1, ""},
		{"different genders, nothing shared", []claim{{field: "gender", value: "FEMALE"}}, []claim{{field: "gender", value: "MALE"}}, false, 0, 0, storage.PerformerIdentityContradicted},
		{"birth dates two days apart", []claim{{field: "birth_date", value: "1995-03-01"}}, []claim{{field: "birth_date", value: "1995-03-03"}}, true, 0, 1, ""},
		{"birth dates a day apart", []claim{{field: "birth_date", value: "1995-03-01"}}, []claim{{field: "birth_date", value: "1995-03-02"}}, true, 1, 0, ""},
	} {
		t.Run(item.name, func(t *testing.T) {
			fixture := newIdentityFixture(t)
			first := fixture.performer(fixture.stashdb, "a-stash", "Ava Example", item.first...)
			second := fixture.performer(fixture.theporndb, "a-tpdb", "Ava Example", item.second...)
			if item.shareScene {
				fixture.onScene(0, first, second)
			}
			outcome := fixture.reconcile(second)
			if len(outcome.Merged) != item.merged || len(outcome.Proposed) != item.proposed {
				t.Fatalf("outcome %+v", outcome)
			}
			if item.skipReason != "" && (len(outcome.Skipped) != 1 || outcome.Skipped[0].Reason != item.skipReason) {
				t.Fatalf("skips %+v, want %s", outcome.Skipped, item.skipReason)
			}
		})
	}
}

// Two StashDB IDs are StashDB saying two people: never merged, even with a shared scene.
func TestOneProvidersTwoRecordsAreNotMergedByName(t *testing.T) {
	t.Parallel()
	fixture := newIdentityFixture(t)
	first := fixture.performer(fixture.stashdb, "twin-1", "Twin")
	second := fixture.performer(fixture.stashdb, "twin-2", "Twin")
	fixture.onScene(0, first, second)
	outcome := fixture.reconcile(second)
	// The shared scene suggests one person, but StashDB lists two: a proposal, never a merge.
	if len(outcome.Merged) != 0 || len(outcome.Proposed) != 1 {
		t.Fatalf("outcome %+v", outcome)
	}
	items := fixture.identityItems(first, second)
	if len(items) != 1 || !strings.Contains(string(items[0].EvidenceJSON), `"stashdbPeople":["twin-1","twin-2"]`) {
		t.Fatalf("proposal %+v, want it to name both StashDB people", items)
	}
}

// Two records whose StashDB IDs StashDB itself joins (its current record lists the other ID as
// merged) are one performer: they merge as an upstream join, with no other evidence.
func TestTwoRecordsStashDBJoinsMergeAsAnUpstreamJoin(t *testing.T) {
	t.Parallel()
	fixture := newIdentityFixture(t)
	current := fixture.performer(fixture.stashdb, "cleo-current", "Cleo Cove",
		claim{field: "external_alias", value: map[string]string{"namespace": "stashdb", "externalId": "cleo-current"},
			evidence: map[string]any{"externalId": "cleo-current"}},
		claim{field: "aliases", value: []string{"Cleo Mercer"}})
	retired := fixture.performer(fixture.stashdb, "cleo-retired", "Cleo Mercer")
	// StashDB's current record lists the other record's ID as merged into it; the ID stays the
	// other record's (an ID collision), so the listing is only on the current record's claims.
	if _, err := fixture.database.AccumulateMetadataClaims(fixture.ctx, fixture.stashdb.ID, current.ID, []storage.ProviderMetadataClaim{
		fixture.value(claim{field: "external_alias", value: map[string]string{"namespace": "stashdb", "externalId": "cleo-retired"},
			evidence: map[string]any{"externalId": "cleo-current", "retiredId": true, "mergedInto": "cleo-current"}})}); err != nil {
		t.Fatal(err)
	}
	outcome := fixture.reconcile(retired)
	if len(outcome.Merged) != 1 {
		t.Fatalf("outcome %+v, want the upstream join merged", outcome)
	}
	merges, err := fixture.database.ListCatalogEntityMerges(fixture.ctx, outcome.Merged[0].SurvivorID)
	if err != nil || len(merges) != 1 {
		t.Fatalf("merges %+v %v", merges, err)
	}
}

// A link to the same third-party page (an IAFD profile both providers cite) corroborates a name
// match as a shared scene does.
func TestASharedThirdPartyProfileCorroboratesAName(t *testing.T) {
	t.Parallel()
	fixture := newIdentityFixture(t)
	iafd := claim{field: "urls", value: []map[string]string{{"url": "https://www.iafd.com/person.rme/id=1234"}}}
	first := fixture.performer(fixture.stashdb, "x-stash", "Mia Example", iafd)
	second := fixture.performer(fixture.theporndb, "x-tpdb", "Mia Example", claim{field: "urls",
		value: []map[string]string{{"url": "http://iafd.com/person.rme/id=1234/"}}})
	outcome := fixture.reconcile(second)
	if len(outcome.Merged) != 1 || outcome.Merged[0].SurvivorID != first.ID {
		t.Fatalf("outcome %+v, want the older record to survive the merge", outcome)
	}
}

// The survivor is the record with more scenes, then more claims, then the older one.
func TestTheSurvivorIsChosenByScenesThenClaimsThenAge(t *testing.T) {
	t.Parallel()
	fixture := newIdentityFixture(t)
	fewer := fixture.performer(fixture.stashdb, "s-stash", "Sam Example", claim{field: "country", value: "US"},
		claim{field: "gender", value: "FEMALE"})
	more := fixture.performer(fixture.theporndb, "s-tpdb", "Sam Example")
	fixture.onScene(0, fewer, more)
	fixture.onScene(1, more)
	outcome := fixture.reconcile(fewer)
	if len(outcome.Merged) != 1 || outcome.Merged[0].SurvivorID != more.ID {
		t.Fatalf("outcome %+v, want the record with more scenes to survive", outcome)
	}
}

// A dry run reports what an apply would do and changes nothing.
func TestADryRunChangesNothing(t *testing.T) {
	t.Parallel()
	fixture := newIdentityFixture(t)
	stash, tpdb := fixture.halden()
	outcome, err := fixture.database.ReconcilePerformerIdentity(fixture.ctx, tpdb.ID, false)
	if err != nil || len(outcome.Merged) != 1 {
		t.Fatalf("dry run %+v %v", outcome, err)
	}
	if !fixture.exists(tpdb) || !fixture.exists(stash) {
		t.Fatal("a dry run merged")
	}
}

// identityItems lists a pair's pending performer_identity items under either record and provider.
func (fixture *identityFixture) identityItems(first, second storage.CatalogEntity) []storage.MetadataMatchCandidate {
	fixture.t.Helper()
	items := []storage.MetadataMatchCandidate{}
	for _, provider := range []storage.MetadataProvider{fixture.stashdb, fixture.theporndb} {
		for _, entity := range []storage.CatalogEntity{first, second} {
			found, err := fixture.database.ListMetadataMatchCandidatesOfKind(fixture.ctx, provider.ID, entity.ID,
				storage.MetadataMatchPending, storage.MetadataMatchKindPerformerIdentity, 10)
			if err != nil {
				fixture.t.Fatal(err)
			}
			items = append(items, found...)
		}
	}
	return items
}

// A pair checked from either record has one Match Review item, so an operator decides it once.
func TestAPairCheckedFromBothSidesHasOneReviewItem(t *testing.T) {
	t.Parallel()
	fixture := newIdentityFixture(t)
	first := fixture.performer(fixture.stashdb, "jo-stash", "Jo Example")
	second := fixture.performer(fixture.theporndb, "jo-tpdb", "Jo Example")
	fixture.reconcile(first)
	fixture.reconcile(second)
	if items := fixture.identityItems(first, second); len(items) != 1 {
		t.Fatalf("%d review items for one pair", len(items))
	}
}

// A one-word name or alias ("Corinne") is weak evidence: many people share it. A record whose only
// name in common with another is one word merges only with strong corroboration and no conflicting
// country or disambiguation; otherwise it is at most proposed for a human. A provider record that
// lists "Corinne" as an alias and links her Aida Winters page shares no scene with another
// provider's "Corinne" of Gals Out West: they are not merged.
func TestAOneWordNameNeedsStrongUncontradictedCorroboration(t *testing.T) {
	t.Parallel()
	for _, item := range []struct {
		name             string
		quinn, corinne   []claim
		shareScene       bool
		merged, proposed int
	}{
		{"an alias and a studio page, nothing shared",
			[]claim{{field: "aliases", value: []string{"Corinne"}},
				{field: "urls", value: []map[string]string{{"url": "https://www.studio-pages.example/girl/corinne"}}}},
			[]claim{{field: "disambiguation", value: "GalsOutWest"}, {field: "country", value: "AU"}}, false, 0, 1},
		{"a shared scene and different countries",
			[]claim{{field: "aliases", value: []string{"Corinne"}}, {field: "country", value: "GB"}},
			[]claim{{field: "country", value: "AU"}}, true, 0, 1},
		{"a shared scene and conflicting disambiguations",
			[]claim{{field: "aliases", value: []string{"Corinne"}}, {field: "disambiguation", value: "Gals Out West"}},
			[]claim{{field: "disambiguation", value: "Brunette, UK, 2012"}}, true, 0, 1},
		{"a shared scene and agreeing disambiguations",
			[]claim{{field: "aliases", value: []string{"Corinne"}}, {field: "disambiguation", value: "Pebble Society, 2017"}},
			[]claim{{field: "disambiguation", value: "Brunette, c2017-2020, PebbleSociety"}}, true, 1, 0},
		{"a shared scene and nothing contradicting", []claim{{field: "aliases", value: []string{"Corinne"}}}, nil, true, 1, 0},
	} {
		t.Run(item.name, func(t *testing.T) {
			fixture := newIdentityFixture(t)
			quinn := fixture.performer(fixture.stashdb, "quinn-stash", "Quill Fenwick", item.quinn...)
			corinne := fixture.performer(fixture.theporndb, "corinne-tpdb", "Corinne", item.corinne...)
			if item.shareScene {
				fixture.onScene(0, quinn, corinne)
			}
			outcome := fixture.reconcile(corinne)
			if len(outcome.Merged) != item.merged || len(outcome.Proposed) != item.proposed {
				t.Fatalf("outcome %+v", outcome)
			}
		})
	}
}

// A full name is checked as a one-word name is: known and different countries,
// birth dates or disambiguations contradict a corroborated match, which is then proposed, never
// merged. The reviewers' probe: two ThePornDB "Alpha Person" records, US and AU, on one scene.
func TestAFullNameMatchWithAContradictionIsProposed(t *testing.T) {
	t.Parallel()
	for _, item := range []struct {
		name          string
		first, second []claim
		merged        bool
	}{
		{"different countries", []claim{{field: "country", value: "US"}}, []claim{{field: "country", value: "AU"}}, false},
		{"birth dates years apart", []claim{{field: "birth_date", value: "1990-04-01"}}, []claim{{field: "birth_date", value: "1980-04-01"}}, false},
		{"disambiguations sharing nothing", []claim{{field: "disambiguation", value: "Gals Out West"}},
			[]claim{{field: "disambiguation", value: "Brunette, UK, 2012"}}, false},
		{"the same country", []claim{{field: "country", value: "US"}}, []claim{{field: "country", value: "US"}}, true},
	} {
		t.Run(item.name, func(t *testing.T) {
			fixture := newIdentityFixture(t)
			first := fixture.performer(fixture.theporndb, "alpha-1", "Alpha Person", item.first...)
			second := fixture.performer(fixture.theporndb, "alpha-2", "Alpha Person", item.second...)
			fixture.onScene(0, first, second)
			outcome := fixture.reconcile(second)
			if merged := len(outcome.Merged) == 1; merged != item.merged || (!item.merged && len(outcome.Proposed) != 1) {
				t.Fatalf("outcome %+v; want merged %v, else proposed", outcome, item.merged)
			}
		})
	}
}

// addProviderID gives a performer another provider's ID, as that provider's apply would.
func (fixture *identityFixture) addProviderID(entity storage.CatalogEntity, provider storage.MetadataProvider, externalID string) {
	fixture.t.Helper()
	if _, err := fixture.database.AccumulateMetadataClaims(fixture.ctx, provider.ID, entity.ID, []storage.ProviderMetadataClaim{
		fixture.value(claim{field: "external_alias", value: map[string]string{"namespace": provider.Key, "externalId": externalID}})}); err != nil {
		fixture.t.Fatal(err)
	}
}

// Only StashDB is strict (2026-11-19): ThePornDB and the other providers list one
// person more than once, so a performer may hold several of their IDs. The reported pair:
// StashDB's "Rosella Mercer" (aliases "Rosella" and "Rosella M", also holding ThePornDB, Babepedia
// and Boobpedia IDs) and ThePornDB-only "Rosella M", one scene of one studio listing both, merge,
// and the survivor holds both ThePornDB IDs. Two StashDB records of one name on one scene still stay apart.
func TestAPerformerMayHoldTwoIDsFromAProviderOtherThanStashDB(t *testing.T) {
	t.Parallel()
	fixture := newIdentityFixture(t)
	babepedia, boobpedia := fixture.provider("babepedia", "Babepedia"), fixture.provider("boobpedia", "Boobpedia")
	miller := fixture.performer(fixture.stashdb, "663e3538-miller", "Rosella Mercer",
		claim{field: "aliases", value: []string{"Rosella", "Rosella M"}}, claim{field: "country", value: "RO"})
	fixture.addProviderID(miller, fixture.theporndb, "25f6abc3-miller")
	fixture.addProviderID(miller, babepedia, "rosella-mercer")
	fixture.addProviderID(miller, boobpedia, "rosella-mercer")
	roxanneM := fixture.performer(fixture.theporndb, "9f242c36-rosella-m", "Rosella M")
	fixture.onScene(0, miller, roxanneM)
	studio, err := fixture.database.CreateCatalogEntity(fixture.ctx, storage.CreateCatalogEntityParams{
		LibraryID: fixture.library.ID, Kind: storage.CatalogEntityStudio, Name: "Example Studio"})
	if err != nil {
		t.Fatal(err)
	}
	if err := fixture.database.SetSceneCatalogEntities(fixture.ctx, fixture.scenes[0].ID, storage.CatalogEntityStudio,
		[]string{studio.ID}); err != nil {
		t.Fatal(err)
	}
	outcome := fixture.reconcile(roxanneM)
	if len(outcome.Merged) != 1 || outcome.Merged[0].SurvivorID != miller.ID {
		t.Fatalf("outcome %+v, want Rosella M merged into Rosella Mercer", outcome)
	}
	if got := fixture.aliasesOf(miller.ID); !slices.Contains(got, "theporndb:25f6abc3-miller") ||
		!slices.Contains(got, "theporndb:9f242c36-rosella-m") {
		t.Fatalf("survivor IDs %v, want both ThePornDB IDs", got)
	}

	// Two ThePornDB records of one name on one scene are one person too.
	first := fixture.performer(fixture.theporndb, "tp-1", "Ava Example")
	second := fixture.performer(fixture.theporndb, "tp-2", "Ava Example")
	fixture.onScene(1, first, second)
	if outcome := fixture.reconcile(second); len(outcome.Merged) != 1 {
		t.Fatalf("two ThePornDB records sharing a scene: %+v", outcome)
	}

	// Two StashDB records of one name on one scene are StashDB's two people: proposed for an
	// administrator, never merged, until StashDB joins them.
	stashA := fixture.performer(fixture.stashdb, "s-a", "Bea Example")
	stashB := fixture.performer(fixture.stashdb, "s-b", "Bea Example")
	fixture.onScene(2, stashA, stashB)
	if outcome := fixture.reconcile(stashB); len(outcome.Merged) != 0 || len(outcome.Proposed) != 1 {
		t.Fatalf("two StashDB records sharing a scene: %+v, want a proposal", outcome)
	}
}

// Two one-word "Alex" records on one scene, StashDB's of "Gals Out West" and ThePornDB's of "West
// Coast, 2019", share the word "West" but not a phrase: their disambiguations contradict the
// match, so the pair is proposed for review, not merged.
func TestOneWordNamesWithDisambiguationsSharingOnlyAWordAreNotMerged(t *testing.T) {
	t.Parallel()
	fixture := newIdentityFixture(t)
	stash := fixture.performer(fixture.stashdb, "alex-s", "Alex", claim{field: "disambiguation", value: "Gals Out West"})
	tpdb := fixture.performer(fixture.theporndb, "alex-t", "Alex", claim{field: "disambiguation", value: "West Coast, 2019"})
	fixture.onScene(0, stash, tpdb)
	if outcome := fixture.reconcile(tpdb); len(outcome.Merged) != 0 || len(outcome.Proposed) != 1 {
		t.Fatalf("outcome %+v, want a proposal", outcome)
	}
}

// The candidate walk pages past its first page: a performer's real duplicate,
// sorting after 55 other records of the name, is still found and merged.
func TestTheCandidateWalkPagesPastFiftyRecords(t *testing.T) {
	t.Parallel()
	fixture := newIdentityFixture(t)
	babepedia := fixture.provider("babepedia", "Babepedia")
	subject := fixture.performer(fixture.theporndb, "kim-t", "Kim Example")
	for index := range 55 {
		fixture.performer(babepedia, fmt.Sprintf("kim-decoy-%02d", index), "Kim Example")
	}
	duplicate := fixture.performer(fixture.stashdb, "kim-s", "Kim Example")
	fixture.onScene(0, subject, duplicate)
	outcome := fixture.reconcile(subject)
	if len(outcome.Merged) != 1 || (outcome.Merged[0].SourceID != duplicate.ID && outcome.Merged[0].SurvivorID != duplicate.ID) {
		t.Fatalf("merged %+v, want the duplicate past the first page", outcome.Merged)
	}
}

// After a merge, the survivor is compared again with candidates it was already decided against:
// C first shares nothing with S and is only proposed, but once S merges with D,
// which shares a scene with C, the survivor merges C too.
func TestAMergedSurvivorIsComparedAgainWithEarlierCandidates(t *testing.T) {
	t.Parallel()
	fixture := newIdentityFixture(t)
	babepedia := fixture.provider("babepedia", "Babepedia")
	subject := fixture.performer(fixture.theporndb, "lia-t", "Lia Example")
	earlier := fixture.performer(fixture.stashdb, "lia-s", "Lia Example")
	later := fixture.performer(babepedia, "lia-b", "Lia Example")
	fixture.onScene(0, subject, later)
	fixture.onScene(1, later, earlier)
	outcome := fixture.reconcile(subject)
	if len(outcome.Merged) != 2 {
		t.Fatalf("outcome %+v, want both merged", outcome)
	}
	// The proposal the first comparison made is settled by the merge.
	survivor := storage.CatalogEntity{ID: outcome.Merged[1].SurvivorID}
	if items := fixture.identityItems(survivor, earlier); len(items) != 0 {
		t.Fatalf("pending proposals %+v after the pair merged", items)
	}
}

// A link corroborates only on the provider's own site: a lookalike host whose
// first label is a provider's name ("stashdb.example.invalid", "theporndb.example") is not
// StashDB's or ThePornDB's page, so two same-name records it names are proposed, not merged. The
// real site, or a subdomain of it, still links the other's record.
func TestALookalikeHostIsNotTheProvidersSite(t *testing.T) {
	t.Parallel()
	for _, item := range []struct {
		name, stashLink, tpdbLink string
		merged                    bool
	}{
		{name: "a StashDB lookalike", tpdbLink: "https://stashdb.example.invalid/performers/5e0b0000-0000-4000-8000-000000000001"},
		{name: "a ThePornDB lookalike", stashLink: "https://theporndb.example/performers/tp-lookalike"},
		{name: "a lookalike ending in the site's name", tpdbLink: "https://notstashdb.org/performers/5e0b0000-0000-4000-8000-000000000001"},
		{name: "StashDB's own site", tpdbLink: "https://stashdb.org/performers/5e0b0000-0000-4000-8000-000000000001", merged: true},
		{name: "a subdomain of ThePornDB's site", stashLink: "https://www.theporndb.net/performers/tp-lookalike", merged: true},
	} {
		t.Run(item.name, func(t *testing.T) {
			fixture := newIdentityFixture(t)
			links := func(link string) []claim {
				if link == "" {
					return nil
				}
				return []claim{{field: "urls", value: []map[string]string{{"url": link}}}}
			}
			stash := fixture.performer(fixture.stashdb, "5e0b0000-0000-4000-8000-000000000001", "Bea Lookalike", links(item.stashLink)...)
			tpdb := fixture.performer(fixture.theporndb, "tp-lookalike", "Bea Lookalike", links(item.tpdbLink)...)
			outcome := fixture.reconcile(tpdb)
			if merged := len(outcome.Merged) == 1; merged != item.merged {
				t.Fatalf("outcome %+v, want merged %v", outcome, item.merged)
			}
			if !item.merged && (len(outcome.Proposed) != 1 || !fixture.exists(stash) || !fixture.exists(tpdb)) {
				t.Fatalf("outcome %+v, want the bare name match proposed", outcome)
			}
		})
	}
}

// Only a known profile site's page, linked from both records, corroborates: a
// shared URL on a lookalike of a provider's site, or on any other host, counted as a shared
// third-party profile and merged two same-name records.
func TestOnlyAKnownProfileSiteIsASharedProfile(t *testing.T) {
	t.Parallel()
	for _, item := range []struct {
		link   string
		merged bool
	}{
		{"https://stashdb.example.invalid/performers/shared", false},
		{"https://www.someones-blog.example/models/shared", false},
		{"https://www.iafd.com/person.rme/id=shared", true},
		// A known site's homepage or search names no performer (two
		// records merged because both listed IAFD's homepage).
		{"https://www.iafd.com/", false},
		{"https://www.iafd.com/results.asp?searchtype=comprehensive&searchstring=shared", false},
		{"https://theporndb.net/", false},
	} {
		t.Run(item.link, func(t *testing.T) {
			fixture := newIdentityFixture(t)
			link := claim{field: "urls", value: []map[string]string{{"url": item.link}}}
			first := fixture.performer(fixture.stashdb, "sp-stash", "Shared Page", link)
			fixture.performer(fixture.theporndb, "sp-tpdb", "Shared Page", link)
			outcome := fixture.reconcile(first)
			if merged := len(outcome.Merged) == 1; merged != item.merged {
				t.Fatalf("outcome %+v; want merged %v", outcome, item.merged)
			}
		})
	}
}

// A FreeOnes page is a shared profile only when it can only be a performer's: two
// same-name records both linking freeones.com/about merged.
func TestOnlyAFreeOnesPerformerPageIsASharedProfile(t *testing.T) {
	t.Parallel()
	for _, item := range []struct {
		link   string
		merged bool
	}{
		{"https://www.freeones.com/about", false},
		{"https://www.freeones.com/shared-page", false},
		{"https://www.freeones.com/shared-page/bio", true},
	} {
		t.Run(item.link, func(t *testing.T) {
			fixture := newIdentityFixture(t)
			link := claim{field: "urls", value: []map[string]string{{"url": item.link}}}
			first := fixture.performer(fixture.stashdb, "fo-stash", "Shared Page", link)
			fixture.performer(fixture.theporndb, "fo-tpdb", "Shared Page", link)
			outcome := fixture.reconcile(first)
			if merged := len(outcome.Merged) == 1; merged != item.merged {
				t.Fatalf("outcome %+v; want merged %v", outcome, item.merged)
			}
		})
	}
}

func TestStashDBLinkCorroboratesTMDBPerson(t *testing.T) {
	t.Parallel()
	f := newIdentityFixture(t)
	f.performer(f.stashdb, "name-1", "Taylor Example", claim{field: "urls", value: []string{"https://www.themoviedb.org/person/123-taylor-example"}})
	person, err := f.database.CreateCatalogEntity(f.ctx, storage.CreateCatalogEntityParams{
		LibraryID: f.library.ID, Kind: storage.CatalogEntityPerformer, Name: "Taylor Example",
		Aliases: []storage.CreateCatalogEntityAliasParams{{Namespace: "plugin-tmdb:person", ExternalID: "123"}}})
	if err != nil {
		t.Fatal(err)
	}
	if outcome := f.reconcile(person); len(outcome.Merged) != 1 {
		t.Fatalf("want matching ID and name to reconcile: %+v", outcome)
	}
}

func TestStashTMDBLinkAcrossDifferentCreditNamesNeedsReview(t *testing.T) {
	t.Parallel()
	f := newIdentityFixture(t)
	source := f.performer(f.stashdb, "stage-1", "Stage Example", claim{field: "urls", value: []string{"https://www.themoviedb.org/person/123-taylor-example"}})
	person, err := f.database.CreateCatalogEntity(f.ctx, storage.CreateCatalogEntityParams{LibraryID: f.library.ID, Kind: storage.CatalogEntityPerformer, Name: "Taylor Example", Aliases: []storage.CreateCatalogEntityAliasParams{{Namespace: "plugin-tmdb:person", ExternalID: "123"}}})
	if err != nil {
		t.Fatal(err)
	}
	outcome := f.reconcile(source)
	if len(outcome.Proposed) != 1 || len(outcome.Merged) != 0 || !f.exists(person) || !f.exists(source) {
		t.Fatalf("expected review without merging different names: %+v", outcome)
	}
}
