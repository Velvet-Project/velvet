package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// splitFixture is a library with StashDB and ThePornDB and one performer record holding several
// people's IDs, as a name match at scene apply used to leave it.
type splitFixture struct {
	t         *testing.T
	ctx       context.Context
	database  *Database
	providers map[string]string // key -> provider ID
	entity    string
	clock     int
}

func newSplitFixture(t *testing.T) *splitFixture {
	t.Helper()
	return newSplitFixtureAt(t, emptyTestDSN(t))
}

// newSplitFixtureAt is newSplitFixture on the database dsn names.
func newSplitFixtureAt(t *testing.T, dsn string) *splitFixture {
	t.Helper()
	ctx := context.Background()
	database, err := Open(ctx, Config{DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	// A new database builds its search indexes in the background; an ANALYZE of a test could deadlock with that.
	if err := database.AwaitSearchMatching(ctx); err != nil {
		t.Fatal(err)
	}
	fixture := &splitFixture{t: t, ctx: ctx, database: database, providers: map[string]string{}}
	for _, key := range []string{"stashdb", "theporndb"} {
		provider, err := database.CreateMetadataProvider(ctx, CreateMetadataProviderParams{LibraryID: defaultLibraryID,
			Key: key, Name: key, Version: "1",
			AllowedFields: []string{"name", "disambiguation", "country", "external_alias", "performers"}})
		if err != nil {
			t.Fatal(err)
		}
		fixture.providers[key] = provider.ID
	}
	fixture.entity = "p-corinne"
	fixture.sql(`INSERT INTO catalog_entities (id,library_id,kind,name,name_key,match_key,description,created_at,updated_at)
		VALUES (?,?,'performer','Corinne','corinne','corinne','',?,?)`, fixture.entity, defaultLibraryID, fixture.now(), fixture.now())
	return fixture
}

func (fixture *splitFixture) now() string {
	fixture.clock++
	return formatTime(time.Date(2026, 9, 9, 0, 0, fixture.clock, 0, time.UTC))
}

func (fixture *splitFixture) sql(query string, args ...any) {
	fixture.t.Helper()
	if _, err := fixture.database.sql.ExecContext(fixture.ctx, fixture.database.bind(query), args...); err != nil {
		fixture.t.Fatalf("%.60s: %v", query, err)
	}
}

// providerID attaches a provider ID with the profile claims one fetch of it gives.
func (fixture *splitFixture) providerID(namespace, externalID, disambiguation string) {
	fixture.t.Helper()
	at := fixture.now()
	fixture.sql(`INSERT INTO catalog_entity_aliases (library_id,namespace,external_id,entity_id,created_at) VALUES (?,?,?,?,?)`,
		defaultLibraryID, namespace, externalID, fixture.entity, at)
	evidence := fmt.Sprintf(`{"externalId":%q}`, externalID)
	for field, value := range map[string]any{
		"external_alias": map[string]string{"namespace": namespace, "externalId": externalID},
		"name":           "Corinne",
		"disambiguation": disambiguation,
	} {
		encoded, _ := json.Marshal(value)
		fixture.sql(`INSERT INTO relational_metadata_claims (id,entity_id,field_name,value_json,provider,provider_version,evidence_json,confidence,authority,observed_at,created_at)
			VALUES (?,?,?,?,?,'1',?,1,100,?,?)`, "c-"+externalID+"-"+field, fixture.entity, field, string(encoded), namespace, evidence, at, at)
	}
}

// scene creates a scene the record is on, whose providers' claims name the given IDs
// ("namespace:id").
func (fixture *splitFixture) scene(id string, manual bool, named ...string) {
	fixture.t.Helper()
	at := fixture.now()
	fixture.sql(`INSERT INTO scenes (id,library_id,title,created_at,updated_at) VALUES (?,?,?,?,?)`, id, defaultLibraryID, id, at, at)
	fixture.sql(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) VALUES (?,?,0)`, id, fixture.entity)
	if manual {
		fixture.sql(`INSERT INTO catalog_manual_relationship_authority (target_kind,target_id,entity_id,updated_at) VALUES (?,?,?,?)`,
			sceneLinkTarget, id, fixture.entity, at)
	}
	byProvider := map[string][]map[string]any{}
	for _, key := range named {
		namespace, externalID, _ := strings.Cut(key, ":")
		byProvider[namespace] = append(byProvider[namespace], map[string]any{"performer": map[string]string{"id": externalID, "namespace": namespace}})
	}
	for namespace, performers := range byProvider {
		encoded, _ := json.Marshal(performers)
		fixture.sql(`INSERT INTO scene_provider_metadata_claims (id,scene_id,provider_id,field_name,value_json,evidence_json,evidence_digest,confidence,authority,observed_at,created_at)
			VALUES (?,?,?,'performers',?,'{}',?,1,100,?,?)`, "sc-"+id+"-"+namespace, id, fixture.providers[namespace], string(encoded),
			"digest-"+id+"-"+namespace, at, at)
	}
}

func (fixture *splitFixture) ids(entityID string) []string {
	fixture.t.Helper()
	rows, err := fixture.database.sql.QueryContext(fixture.ctx, fixture.database.bind(`SELECT namespace||':'||external_id
		FROM catalog_entity_aliases WHERE entity_id = ? ORDER BY namespace||':'||external_id COLLATE "C"`), entityID)
	if err != nil {
		fixture.t.Fatal(err)
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		_ = rows.Scan(&id)
		ids = append(ids, id)
	}
	return ids
}

func (fixture *splitFixture) scenes(entityID string) []string {
	fixture.t.Helper()
	rows, err := fixture.database.sql.QueryContext(fixture.ctx, fixture.database.bind(`SELECT scene_id
		FROM scene_entity_relationships WHERE entity_id = ? ORDER BY scene_id COLLATE "C"`), entityID)
	if err != nil {
		fixture.t.Fatal(err)
	}
	defer rows.Close()
	scenes := []string{}
	for rows.Next() {
		var scene string
		_ = rows.Scan(&scene)
		scenes = append(scenes, scene)
	}
	return scenes
}

func (fixture *splitFixture) holder(key string) string {
	fixture.t.Helper()
	namespace, externalID, _ := strings.Cut(key, ":")
	var owner string
	if err := fixture.database.sql.QueryRowContext(fixture.ctx, fixture.database.bind(`SELECT entity_id FROM catalog_entity_aliases
		WHERE namespace = ? AND external_id = ?`), namespace, externalID).Scan(&owner); err != nil {
		fixture.t.Fatal(err)
	}
	return owner
}

// The "Corinne" record: three StashDB and three ThePornDB IDs of three people, each ThePornDB
// ID paired with its StashDB person by the scenes both providers name and their disambiguations.
// A fourth ThePornDB ID nothing pairs stays with the record. The split keeps the oldest person
// on the record with the user's edits (an override, a link added by hand), gives each other person
// a performer of their own with their IDs, claims and scenes, is recorded, is never merged back
// automatically, and is undone by an unsplit, after which it is not split again.
func TestAPerformerHoldingSeveralPeopleIsSplitByTheirProviderIDs(t *testing.T) {
	t.Parallel()
	fixture := newSplitFixture(t)
	fixture.providerID("stashdb", "s1", "Pebble Society, 2017")
	fixture.providerID("theporndb", "t1", "Brunette, c2017-2020, PebbleSociety")
	fixture.providerID("theporndb", "t2", "GalsOutWest")
	fixture.providerID("stashdb", "s2", "Gals Out West")
	fixture.providerID("theporndb", "t3", "Cosmid, UK")
	fixture.providerID("stashdb", "s3", "Cosmid")
	// A ThePornDB ID nothing pairs with a StashDB person stays with the record.
	fixture.providerID("theporndb", "t4", "")
	fixture.scene("sc-1", false, "stashdb:s1", "theporndb:t1")
	fixture.scene("sc-2", false, "stashdb:s2", "theporndb:t2")
	fixture.scene("sc-3", false, "stashdb:s3", "theporndb:t3")
	fixture.scene("sc-4", false, "theporndb:t1")
	fixture.scene("sc-5", true, "stashdb:s2")
	fixture.scene("sc-6", false)
	if _, _, err := fixture.database.SetMetadataOverride(fixture.ctx, SetMetadataOverrideParams{EntityID: fixture.entity,
		Field: "description", Actor: "operator", ValueJSON: json.RawMessage(`"Edited by hand"`)}); err != nil {
		t.Fatal(err)
	}

	plan, err := fixture.database.PlanPerformerSplit(fixture.ctx, fixture.entity)
	if err != nil || !plan.Splits() || len(plan.Groups) != 3 || !plan.Groups[0].Keeps || plan.Unmatched != 1 ||
		!slices.Contains(plan.Groups[0].IDs, "theporndb:t4") {
		t.Fatalf("plan %+v %v, want three people, the unmatched ThePornDB ID with the record", plan, err)
	}
	if ids := fixture.ids(fixture.entity); len(ids) != 7 {
		t.Fatalf("planning changed the record: %v", ids)
	}
	split, err := fixture.database.SplitPerformer(fixture.ctx, fixture.entity)
	if err != nil || len(split.NewEntities) != 2 {
		t.Fatalf("split %+v %v", split, err)
	}
	second, third := fixture.holder("stashdb:s2"), fixture.holder("stashdb:s3")
	for _, want := range []struct {
		entity      string
		ids, scenes []string
	}{
		{fixture.entity, []string{"stashdb:s1", "theporndb:t1", "theporndb:t4"}, []string{"sc-1", "sc-4", "sc-5", "sc-6"}},
		{second, []string{"stashdb:s2", "theporndb:t2"}, []string{"sc-2", "sc-5"}},
		{third, []string{"stashdb:s3", "theporndb:t3"}, []string{"sc-3"}},
	} {
		if got := fixture.ids(want.entity); !slices.Equal(got, want.ids) {
			t.Fatalf("%s holds %v, want %v", want.entity, got, want.ids)
		}
		if got := fixture.scenes(want.entity); !slices.Equal(got, want.scenes) {
			t.Fatalf("%s is on %v, want %v", want.entity, got, want.scenes)
		}
	}
	// The user's edit stays with the record they edited; each person's claims go with their IDs.
	if resolved, err := fixture.database.ResolveMetadataField(fixture.ctx, fixture.entity, "description"); err != nil ||
		string(resolved.ValueJSON) != `"Edited by hand"` {
		t.Fatalf("the override moved: %+v %v", resolved, err)
	}
	if resolved, err := fixture.database.ResolveMetadataField(fixture.ctx, second, "disambiguation"); err != nil ||
		!strings.Contains(string(resolved.ValueJSON), "Gals") {
		t.Fatalf("the second person's disambiguation is %s %v", resolved.ValueJSON, err)
	}
	// The identity check never merges a split pair back.
	if outcome, err := fixture.database.ReconcilePerformerIdentity(fixture.ctx, second, true); err != nil || len(outcome.Merged) != 0 {
		t.Fatalf("a split pair was merged back: %+v %v", outcome, err)
	}
	for _, eventID := range split.EventIDs {
		if err := fixture.database.UnsplitPerformer(fixture.ctx, eventID); err != nil {
			t.Fatal(err)
		}
	}
	if ids := fixture.ids(fixture.entity); len(ids) != 7 {
		t.Fatalf("after the unsplit the record holds %v", ids)
	}
	if scenes := fixture.scenes(fixture.entity); len(scenes) != 6 {
		t.Fatalf("after the unsplit the record is on %v", scenes)
	}
	// The operator undid the split: the record stays whole.
	if plan, err := fixture.database.PlanPerformerSplit(fixture.ctx, fixture.entity); err != nil || plan.Splits() || plan.Ambiguous {
		t.Fatalf("an unsplit record is planned again: %+v %v", plan, err)
	}
}

// A record whose IDs cannot be told apart (one scene pairs StashDB's first ID with ThePornDB's
// second, joining two StashDB people) is left whole and reported as ambiguous; IDs one provider
// joined by a redirect are one person and never split.
func TestAmbiguousOrRedirectedIDsAreNotSplit(t *testing.T) {
	t.Parallel()
	fixture := newSplitFixture(t)
	fixture.providerID("stashdb", "s1", "")
	fixture.providerID("theporndb", "t1", "")
	fixture.providerID("stashdb", "s2", "")
	fixture.scene("sc-1", false, "stashdb:s1", "theporndb:t1")
	fixture.scene("sc-2", false, "stashdb:s2", "theporndb:t1")
	plan, err := fixture.database.PlanPerformerSplit(fixture.ctx, fixture.entity)
	if err != nil || !plan.Ambiguous || plan.Splits() {
		t.Fatalf("plan %+v %v, want ambiguous", plan, err)
	}
	if split, err := fixture.database.SplitPerformer(fixture.ctx, fixture.entity); err != nil || len(split.NewEntities) != 0 {
		t.Fatalf("an ambiguous record was split: %+v %v", split, err)
	}

	redirected := newSplitFixture(t)
	redirected.providerID("stashdb", "old", "")
	redirected.providerID("stashdb", "new", "")
	redirected.sql(`INSERT INTO relational_metadata_claims (id,entity_id,field_name,value_json,provider,provider_version,evidence_json,confidence,authority,observed_at,created_at)
		VALUES ('c-redirect',?,'name','"Corinne"','stashdb','1','{"externalId":"old","mergedIntoId":"new"}',1,100,?,?)`,
		redirected.entity, redirected.now(), redirected.now())
	if plan, err := redirected.database.PlanPerformerSplit(redirected.ctx, redirected.entity); err != nil || plan.Splits() || plan.Ambiguous {
		t.Fatalf("a redirect's two IDs: plan %+v %v", plan, err)
	}
}

// The performer identity backfill splits first: its dry run counts the records it would split and
// the people they hold, and changes nothing; its apply splits them.
func TestTheBackfillCountsAndPerformsSplits(t *testing.T) {
	t.Parallel()
	fixture := newSplitFixture(t)
	fixture.providerID("stashdb", "s1", "")
	fixture.providerID("theporndb", "t1", "")
	fixture.providerID("stashdb", "s2", "")
	fixture.providerID("theporndb", "t2", "")
	fixture.providerID("stashdb", "s3", "")
	fixture.scene("sc-1", false, "stashdb:s1", "theporndb:t1")
	fixture.scene("sc-2", false, "stashdb:s2", "theporndb:t2")
	dry := runIdentityBackfill(t, fixture.ctx, fixture.database,
		identityBackfillJob(t, fixture.ctx, fixture.database, defaultLibraryID, "split-dry"), defaultLibraryID, false, 50)
	if dry.Split != 1 || dry.SplitPeople != 2 || dry.Ambiguous != 0 {
		t.Fatalf("dry run %+v, want one record split into three people", dry)
	}
	if count, _ := fixture.database.CountLibraryPerformers(fixture.ctx, defaultLibraryID); count != 1 {
		t.Fatalf("a dry run split: %d performers", count)
	}
	applied := runIdentityBackfill(t, fixture.ctx, fixture.database,
		identityBackfillJob(t, fixture.ctx, fixture.database, defaultLibraryID, "split-apply"), defaultLibraryID, true, 50)
	if applied.Split != 1 || applied.SplitPeople != 2 {
		t.Fatalf("apply %+v", applied)
	}
	if count, _ := fixture.database.CountLibraryPerformers(fixture.ctx, defaultLibraryID); count != 3 {
		t.Fatalf("after the apply: %d performers, want 3", count)
	}
}

// Only two StashDB people make a record several people (2026-11-19): one StashDB ID
// with two ThePornDB IDs (ThePornDB lists one person twice) is not split. A Stash import's StashDB
// ID (namespace "stash-box:stashdb.org:performer") is a StashDB person, and moves to its own
// performer intact.
func TestOnlyTwoStashDBPeopleSplitARecord(t *testing.T) {
	t.Parallel()
	fixture := newSplitFixture(t)
	fixture.providerID("stashdb", "s1", "")
	fixture.providerID("theporndb", "t1", "")
	fixture.providerID("theporndb", "t2", "")
	fixture.scene("sc-1", false, "stashdb:s1", "theporndb:t1")
	fixture.scene("sc-2", false, "theporndb:t2")
	if plan, err := fixture.database.PlanPerformerSplit(fixture.ctx, fixture.entity); err != nil || plan.Splits() || plan.Ambiguous {
		t.Fatalf("plan %+v %v, want no split", plan, err)
	}

	imported := newSplitFixture(t)
	imported.providerID("stashdb", "s1", "")
	imported.providerID("theporndb", "t1", "")
	imported.sql(`INSERT INTO catalog_entity_aliases (library_id,namespace,external_id,entity_id,created_at) VALUES (?,?,?,?,?)`,
		defaultLibraryID, "stash-box:stashdb.org:performer", "s2", imported.entity, imported.now())
	imported.scene("sc-1", false, "stashdb:s1", "theporndb:t1")
	split, err := imported.database.SplitPerformer(imported.ctx, imported.entity)
	if err != nil || len(split.NewEntities) != 1 {
		t.Fatalf("imported split %+v %v", split, err)
	}
	if got := imported.ids(split.NewEntities[0]); !slices.Equal(got, []string{"stash-box:stashdb.org:performer:s2"}) {
		t.Fatalf("the imported StashDB person holds %v", got)
	}
}

// StashDB's redirects join its IDs through one the record does not hold: with a
// and c held and StashDB saying a became b and b became c, the record is one StashDB person and is
// not split.
func TestARedirectChainThroughAnUnheldIDIsOneStashDBPerson(t *testing.T) {
	t.Parallel()
	fixture := newSplitFixture(t)
	fixture.providerID("stashdb", "a", "")
	fixture.providerID("stashdb", "c", "")
	fixture.sql(`UPDATE relational_metadata_claims SET evidence_json='{"externalId":"a","mergedIntoId":"b"}' WHERE id='c-a-name'`)
	fixture.sql(`UPDATE relational_metadata_claims SET evidence_json='{"externalId":"b","mergedIntoId":"c"}' WHERE id='c-a-disambiguation'`)
	if plan, err := fixture.database.PlanPerformerSplit(fixture.ctx, fixture.entity); err != nil || plan.Splits() || plan.Ambiguous {
		t.Fatalf("one StashDB person split across a transitive redirect: %+v %v", plan, err)
	}
}

// A scene that names two of the people who leave, and not the keeper, links both (
// the second one's link was lost when the first took the record's row). An unsplit puts the record
// back on it, once.
func TestASplitSceneNamingTwoLeavingPeopleLinksBoth(t *testing.T) {
	t.Parallel()
	fixture := newSplitFixture(t)
	fixture.providerID("stashdb", "s1", "")
	fixture.providerID("stashdb", "s2", "")
	fixture.providerID("stashdb", "s3", "")
	fixture.scene("two-new-people", false, "stashdb:s2", "stashdb:s3")
	fixture.scene("keeper-only", false, "stashdb:s1")
	split, err := fixture.database.SplitPerformer(fixture.ctx, fixture.entity)
	if err != nil || len(split.NewEntities) != 2 {
		t.Fatalf("split %+v %v", split, err)
	}
	second, third := fixture.holder("stashdb:s2"), fixture.holder("stashdb:s3")
	for _, holder := range []string{second, third} {
		if got := fixture.scenes(holder); !slices.Equal(got, []string{"two-new-people"}) {
			t.Fatalf("%s is on %v, want the scene naming it", holder, got)
		}
	}
	if got := fixture.scenes(fixture.entity); !slices.Equal(got, []string{"keeper-only"}) {
		t.Fatalf("the keeper is on %v", got)
	}
	for _, eventID := range split.EventIDs {
		if err := fixture.database.UnsplitPerformer(fixture.ctx, eventID); err != nil {
			t.Fatal(err)
		}
	}
	if got := fixture.scenes(fixture.entity); !slices.Equal(got, []string{"keeper-only", "two-new-people"}) {
		t.Fatalf("after the unsplit the record is on %v", got)
	}
	var links int
	if err := fixture.database.sql.QueryRowContext(fixture.ctx, `SELECT COUNT(*) FROM scene_entity_relationships
		WHERE scene_id = 'two-new-people'`).Scan(&links); err != nil || links != 1 {
		t.Fatalf("the scene has %d performer links after the unsplit (%v), want the record's one", links, err)
	}
}

// Each person a split links to a scene gets the provider ownership of the record's link (review
// finding): the first leaver took the record's row and its ownership, and the second's link had
// none, so a later apply could never mark it no longer returned.
func TestEveryPersonASplitLinksToASceneHasItsProviderSource(t *testing.T) {
	t.Parallel()
	fixture := newSplitFixture(t)
	fixture.providerID("stashdb", "s1", "")
	fixture.providerID("stashdb", "s2", "")
	fixture.providerID("stashdb", "s3", "")
	fixture.scene("two-new-people", false, "stashdb:s2", "stashdb:s3")
	fixture.sql(`INSERT INTO metadata_provider_relationship_ownership (provider_id,target_kind,target_id,entity_id,active,created_at)
		VALUES (?,?,'two-new-people',?,TRUE,?)`, fixture.providers["stashdb"], sceneLinkTarget, fixture.entity, fixture.now())
	if _, err := fixture.database.SplitPerformer(fixture.ctx, fixture.entity); err != nil {
		t.Fatal(err)
	}
	for _, holder := range []string{fixture.holder("stashdb:s2"), fixture.holder("stashdb:s3")} {
		var owned int
		if err := fixture.database.sql.QueryRowContext(fixture.ctx, fixture.database.bind(`SELECT COUNT(*)
			FROM metadata_provider_relationship_ownership WHERE target_kind = ? AND target_id = 'two-new-people'
			AND entity_id = ? AND provider_id = ? AND active`), sceneLinkTarget, holder, fixture.providers["stashdb"]).Scan(&owned); err != nil || owned != 1 {
			t.Fatalf("%s's link has %d StashDB sources (%v), want 1", holder, owned, err)
		}
	}
}

// A record the split left whole because the evidence tied is listed as possibly several people;
// deciding "not the same person" splits it, the tied IDs staying with the keeper.
func TestAnAmbiguousSplitIsListedAndSplitOnDecision(t *testing.T) {
	t.Parallel()
	fixture := newSplitFixture(t)
	fixture.providerID("stashdb", "s1", "")
	fixture.providerID("theporndb", "t1", "")
	fixture.providerID("stashdb", "s2", "")
	fixture.scene("sc-1", false, "stashdb:s1", "theporndb:t1")
	fixture.scene("sc-2", false, "stashdb:s2", "theporndb:t1")
	if err := fixture.database.ProposePerformerSplitReview(fixture.ctx, fixture.entity); err != nil {
		t.Fatal(err)
	}
	page, err := fixture.database.ListPerformerIdentityProposals(fixture.ctx, PerformerProposalParams{LibraryID: defaultLibraryID,
		Reason: PerformerProposalReasonSplit, Limit: 10})
	if err != nil || len(page.Items) != 1 || page.Items[0].Kind != PerformerProposalSplit || len(page.Items[0].StashDBPeople) != 2 {
		t.Fatalf("list %+v %v", page, err)
	}
	if err := fixture.database.DecidePerformerIdentityProposal(fixture.ctx, defaultLibraryID, page.Items[0].ID,
		PerformerProposalNotSame, "admin"); err != nil {
		t.Fatal(err)
	}
	if got := fixture.ids(fixture.entity); !slices.Equal(got, []string{"stashdb:s1", "theporndb:t1"}) {
		t.Fatalf("the record holds %v, want s1 and the tied ThePornDB ID", got)
	}
	if got := fixture.ids(fixture.holder("stashdb:s2")); !slices.Equal(got, []string{"stashdb:s2"}) {
		t.Fatalf("the split person holds %v", got)
	}
}

// A split rules out a partner whose birth date differs before it counts their shared scenes:
// ThePornDB's ID born in 1980 shared two scenes with the StashDB person born in
// 1990 and went with them; it goes with the StashDB person born in 1980.
func TestASplitKeepsAnIDFromAPersonBornInAnotherYear(t *testing.T) {
	t.Parallel()
	fixture := newSplitFixture(t)
	fixture.providerID("stashdb", "s1", "")
	fixture.providerID("stashdb", "s2", "")
	fixture.providerID("theporndb", "t1", "")
	for _, item := range [][2]string{{"s1", "1990-03-01"}, {"s2", "1980-03-01"}, {"t1", "1980-03-01"}} {
		namespace := "stashdb"
		if item[0] == "t1" {
			namespace = "theporndb"
		}
		at := fixture.now()
		fixture.sql(`INSERT INTO relational_metadata_claims (id,entity_id,field_name,value_json,provider,provider_version,evidence_json,confidence,authority,observed_at,created_at)
			VALUES (?,?,'birth_date',?,?,'1',?,1,100,?,?)`, "c-"+item[0]+"-birth", fixture.entity, `"`+item[1]+`"`, namespace,
			`{"externalId":"`+item[0]+`"}`, at, at)
	}
	fixture.scene("sc-1", false, "stashdb:s1", "theporndb:t1")
	fixture.scene("sc-2", false, "stashdb:s1", "theporndb:t1")
	fixture.scene("sc-3", false, "stashdb:s2", "theporndb:t1")
	plan, err := fixture.database.PlanPerformerSplit(fixture.ctx, fixture.entity)
	if err != nil || !plan.Splits() {
		t.Fatalf("plan %+v %v", plan, err)
	}
	for _, group := range plan.Groups {
		if slices.Contains(group.IDs, "theporndb:t1") && !slices.Contains(group.IDs, "stashdb:s2") {
			t.Fatalf("groups %+v; want ThePornDB's 1980 ID with the StashDB person born in 1980", plan.Groups)
		}
	}
}

// An administrator's split, by "not the same person" on a tied record, queues the record and every
// person split out of it for the identity check, in the split's transaction.
func TestASplitQueuesItsPeopleForTheIdentityCheck(t *testing.T) {
	t.Parallel()
	fixture := newSplitFixture(t)
	fixture.providerID("stashdb", "s1", "")
	fixture.providerID("theporndb", "t1", "")
	fixture.providerID("stashdb", "s2", "")
	fixture.scene("sc-1", false, "stashdb:s1", "theporndb:t1")
	fixture.scene("sc-2", false, "stashdb:s2", "theporndb:t1")
	if err := fixture.database.ProposePerformerSplitReview(fixture.ctx, fixture.entity); err != nil {
		t.Fatal(err)
	}
	page, err := fixture.database.ListPerformerIdentityProposals(fixture.ctx, PerformerProposalParams{LibraryID: defaultLibraryID,
		Reason: PerformerProposalReasonSplit, Limit: 10})
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("list %+v %v", page, err)
	}
	fixture.sql(`DELETE FROM performer_identity_checks`)
	if err := fixture.database.DecidePerformerIdentityProposal(fixture.ctx, defaultLibraryID, page.Items[0].ID,
		PerformerProposalNotSame, "admin"); err != nil {
		t.Fatal(err)
	}
	for _, performer := range []string{fixture.entity, fixture.holder("stashdb:s2")} {
		var queued int
		if err := fixture.database.sql.QueryRowContext(fixture.ctx, fixture.database.bind(`SELECT COUNT(*) FROM performer_identity_checks
			WHERE entity_id = ?`), performer).Scan(&queued); err != nil || queued == 0 {
			t.Fatalf("%s queued %d (%v); want it checked again", performer, queued, err)
		}
	}
}

// A split both of whose performers a later merge joined is already undone: asked from the
// survivor's page, it is marked so (the keeper had to exist, so it never could be).
func TestASplitBothOfWhosePeopleAMergeJoinedIsMarkedUndone(t *testing.T) {
	t.Parallel()
	fixture := newSplitFixture(t)
	fixture.providerID("stashdb", "s1", "")
	fixture.providerID("stashdb", "s2", "")
	split, err := fixture.database.SplitPerformer(fixture.ctx, fixture.entity)
	if err != nil || len(split.NewEntities) != 1 {
		t.Fatalf("split %+v %v", split, err)
	}
	fixture.performer("p-both", "Corinne Both", "theporndb", "t-both")
	for _, source := range []string{fixture.entity, split.NewEntities[0]} {
		tx, err := fixture.database.sql.BeginTx(fixture.ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := fixture.database.mergeCatalogEntitiesCheckedTx(fixture.ctx, tx, "p-both", source, "operator", "{}", false); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := fixture.database.UnsplitCatalogEntity(fixture.ctx, "p-both", split.EventIDs[0]); err != nil {
		t.Fatalf("unsplit from the survivor's page: %v", err)
	}
	var reversed string
	if err := fixture.database.sql.QueryRowContext(fixture.ctx, fixture.database.bind(`SELECT reversed_at FROM catalog_entity_split_events
		WHERE id = ?`), split.EventIDs[0]).Scan(&reversed); err != nil || reversed == "" {
		t.Fatalf("the split is not marked undone (%q, %v)", reversed, err)
	}
}

// A record imported from Stash holds its StashDB IDs as stash-box:stashdb.org:performer, while
// StashDB's claims and scene credits say "stashdb": its claims and scenes were
// matched by the exact namespace, so they were nobody's, and ThePornDB's ID agreeing with the
// second StashDB person on birth date and country stayed with the first. Under either spelling it
// goes with the second, and the scenes go with whom they credit.
func TestASplitReadsAStashImportsClaimsAndScenesUnderEitherSpelling(t *testing.T) {
	t.Parallel()
	for _, namespace := range []string{"stashdb", "stash-box:stashdb.org:performer"} {
		t.Run(namespace, func(t *testing.T) {
			fixture := newSplitFixture(t)
			for _, id := range []string{"s1", "s2"} {
				at := fixture.now()
				fixture.sql(`INSERT INTO catalog_entity_aliases (library_id,namespace,external_id,entity_id,created_at) VALUES (?,?,?,?,?)`,
					defaultLibraryID, namespace, id, fixture.entity, at)
			}
			fixture.providerID("theporndb", "t1", "")
			for _, item := range []struct{ id, provider, birth, country string }{
				{"s1", "stashdb", "1990-03-01", "US"}, {"s2", "stashdb", "1980-03-01", "AU"}, {"t1", "theporndb", "1980-03-01", "AU"},
			} {
				for field, value := range map[string]string{"birth_date": item.birth, "country": item.country} {
					at := fixture.now()
					fixture.sql(`INSERT INTO relational_metadata_claims (id,entity_id,field_name,value_json,provider,provider_version,evidence_json,confidence,authority,observed_at,created_at)
						VALUES (?,?,?,?,?,'1',?,1,100,?,?)`, "c-"+item.id+"-"+field, fixture.entity, field, `"`+value+`"`, item.provider,
						`{"externalId":"`+item.id+`"}`, at, at)
				}
			}
			// The scenes alone would pair ThePornDB's ID with the first StashDB person.
			fixture.scene("sc-1", false, "stashdb:s1", "theporndb:t1")
			fixture.scene("sc-2", false, "stashdb:s1", "theporndb:t1")
			fixture.scene("sc-3", false, "stashdb:s2", "theporndb:t1")
			plan, err := fixture.database.PlanPerformerSplit(fixture.ctx, fixture.entity)
			if err != nil || !plan.Splits() {
				t.Fatalf("plan %+v %v", plan, err)
			}
			second := namespace + ":s2"
			for _, group := range plan.Groups {
				if slices.Contains(group.IDs, "theporndb:t1") != slices.Contains(group.IDs, second) {
					t.Fatalf("groups %+v; want ThePornDB's ID with %s, who shares its birth date and country", plan.Groups, second)
				}
				if slices.Contains(group.IDs, namespace+":s1") && !slices.Equal(group.Scenes, []string{"sc-1", "sc-2"}) {
					t.Fatalf("groups %+v; want the first person's scenes with them", plan.Groups)
				}
			}
		})
	}
}

func TestASplitUsesTheLatestCastFromEachProvider(t *testing.T) {
	t.Parallel()
	fixture := newSplitFixture(t)
	fixture.providerID("stashdb", "aida-old", "")
	fixture.providerID("stashdb", "aida-current", "")
	fixture.providerID("theporndb", "aida-tpdb", "")
	fixture.scene("aida-scene", false, "stashdb:aida-old", "theporndb:aida-tpdb")
	fixture.scene("old-person", false, "stashdb:aida-old")
	fixture.scene("provider-only", false, "theporndb:aida-tpdb")
	at := fixture.now()
	fixture.sql(`INSERT INTO scene_provider_metadata_claims
		(id,scene_id,provider_id,field_name,value_json,evidence_json,evidence_digest,confidence,authority,observed_at,created_at)
		VALUES ('aida-new','aida-scene',?,'performers','[{"performer":{"id":"aida-current"}}]','{}','aida-new',1,100,?,?)`,
		fixture.providers["stashdb"], at, at)
	fixture.sql(`INSERT INTO metadata_provider_relationship_ownership (provider_id,target_kind,target_id,entity_id,active,created_at)
		VALUES (?,?,'aida-scene',?,TRUE,?)`, fixture.providers["stashdb"], sceneLinkTarget, fixture.entity, at)
	plan, err := fixture.database.PlanPerformerSplit(fixture.ctx, fixture.entity)
	if err != nil || !plan.Splits() || !slices.Equal(plan.Groups[1].IDs, []string{"stashdb:aida-current", "theporndb:aida-tpdb"}) {
		t.Fatalf("latest cast did not resolve the split: %+v, %v", plan, err)
	}
	split, err := fixture.database.SplitPerformer(fixture.ctx, fixture.entity)
	if err != nil || len(split.NewEntities) != 1 {
		t.Fatalf("split: %+v, %v", split, err)
	}
	if got := fixture.scenes(fixture.entity); !slices.Equal(got, []string{"old-person", "provider-only"}) {
		t.Fatalf("original performer scenes = %v", got)
	}
	if got := fixture.scenes(split.NewEntities[0]); !slices.Equal(got, []string{"aida-scene"}) {
		t.Fatalf("new performer scenes = %v", got)
	}
}

func TestIdentityCheckMovesOnlyTheCorroboratedProviderID(t *testing.T) {
	t.Parallel()
	fixture := newSplitFixture(t)
	fixture.providerID("stashdb", "aida-left", "")
	fixture.providerID("theporndb", "aida-alias", "")
	fixture.performer("aida-right-person", "Corinne", "stashdb", "aida-right")
	for _, scene := range []string{"first-aida-scene", "second-aida-scene"} {
		fixture.scene(scene, false, "stashdb:aida-right", "theporndb:aida-alias")
		fixture.sql(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) VALUES (?,'aida-right-person',1)`, scene)
		fixture.sql(`INSERT INTO metadata_provider_relationship_ownership
			(provider_id,target_kind,target_id,entity_id,active,created_at) VALUES (?, ?, ?, ?, TRUE, ?)`,
			fixture.providers["stashdb"], sceneLinkTarget, scene, fixture.entity, fixture.now())
	}
	outcome, err := fixture.database.ReconcilePerformerIdentity(fixture.ctx, fixture.entity, true)
	if err != nil || len(outcome.Merged) != 0 || fixture.holder("theporndb:aida-alias") != "aida-right-person" {
		t.Fatalf("identity check did not move just the non-StashDB ID: %+v, %v", outcome, err)
	}
	if got := fixture.scenes(fixture.entity); len(got) != 0 {
		t.Fatalf("duplicate credits remain: %v", got)
	}
}

func TestSupersededStashDBCreditsDoNotCreateExtraPeople(t *testing.T) {
	t.Parallel()
	for _, example := range []struct {
		name         string
		secondPerson bool
	}{
		{"Ted", false},
		{"Dave", false},
		{"Lina", true},
	} {
		t.Run(example.name, func(t *testing.T) {
			f := newSplitFixture(t)
			f.providerID("stashdb", "current", "")
			f.providerID("stashdb", "stale", "")
			f.scene("corrected", false, "stashdb:stale")
			at := f.now()
			f.sql(`INSERT INTO scene_provider_metadata_claims
				(id,scene_id,provider_id,field_name,value_json,evidence_json,evidence_digest,confidence,authority,observed_at,created_at)
				VALUES ('new-cast','corrected',?,'performers','[{"performer":{"id":"current"}}]','{}','new-cast',1,100,?,?)`,
				f.providers["stashdb"], at, at)
			if example.secondPerson {
				f.providerID("stashdb", "other", "")
				f.scene("real-second-person", false, "stashdb:other")
			}
			plan, err := f.database.PlanPerformerSplit(f.ctx, f.entity)
			if err != nil || plan.Splits() != example.secondPerson || len(plan.StaleIDs) != 1 || plan.StaleIDs[0].ExternalID != "stale" {
				t.Fatalf("split plan = %+v, %v", plan, err)
			}
			split, err := f.database.SplitPerformer(f.ctx, f.entity)
			if err != nil || len(split.CorrectionIDs) != 1 || slices.Contains(f.ids(f.entity), "stashdb:stale") {
				t.Fatalf("stale provider ID was not detached: %+v, %v", split, err)
			}
			if example.secondPerson {
				err = f.database.UnsplitPerformer(f.ctx, split.EventIDs[0])
			} else {
				err = f.database.UndoPerformerIdentityCorrection(f.ctx, defaultLibraryID, split.CorrectionIDs[0])
			}
			if err != nil || f.holder("stashdb:stale") != f.entity {
				t.Fatalf("undo did not restore the detached ID: %v", err)
			}
		})
	}
}
