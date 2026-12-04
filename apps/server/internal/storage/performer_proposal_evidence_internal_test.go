package storage

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"testing"
)

// profileClaim adds one claim a fetch of the provider ID gave the fixture's record.
func (fixture *splitFixture) profileClaim(entityID, namespace, externalID, field string, value any) {
	fixture.t.Helper()
	at := fixture.now()
	encoded, _ := json.Marshal(value)
	fixture.sql(`INSERT INTO relational_metadata_claims (id,entity_id,field_name,value_json,provider,provider_version,evidence_json,confidence,authority,observed_at,created_at)
		VALUES (?,?,?,?,?,'1',?,1,100,?,?)`, "c-"+entityID+"-"+externalID+"-"+field, entityID, field, string(encoded), namespace,
		fmt.Sprintf(`{"externalId":%q}`, externalID), at, at)
}

func (fixture *splitFixture) studioOn(scene, studioID, name string) {
	fixture.t.Helper()
	fixture.sql(`INSERT INTO catalog_entities (id,library_id,kind,name,name_key,match_key,description,created_at,updated_at)
		VALUES (?,?,'studio',?,?,?,'',?,?) ON CONFLICT (id) DO NOTHING`, studioID, defaultLibraryID, name, name, name,
		fixture.now(), fixture.now())
	fixture.sql(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) VALUES (?,?,1)`, scene, studioID)
}

// readTx is a read-only transaction, as the list reads in, rolled back when the test ends.
func (fixture *splitFixture) readTx() *sql.Tx {
	fixture.t.Helper()
	tx, err := fixture.database.sql.BeginTx(fixture.ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		fixture.t.Fatal(err)
	}
	fixture.t.Cleanup(func() { _ = tx.Rollback() })
	return tx
}

// claimAt adds one claim with the given ID, provider, evidence and time to a record.
func (fixture *splitFixture) claimAt(id, entityID, provider, evidence, field string, value any, at string) {
	fixture.t.Helper()
	encoded, _ := json.Marshal(value)
	fixture.sql(`INSERT INTO relational_metadata_claims (id,entity_id,field_name,value_json,provider,provider_version,evidence_json,confidence,authority,observed_at,created_at)
		VALUES (?,?,?,?,?,'1',?,1,100,?,?)`, id, entityID, field, string(encoded), provider, evidence, at, at)
}

func (fixture *splitFixture) splitItem() PerformerIdentityProposal {
	fixture.t.Helper()
	if err := fixture.database.ProposePerformerSplitReview(fixture.ctx, fixture.entity); err != nil {
		fixture.t.Fatal(err)
	}
	page, err := fixture.database.ListPerformerIdentityProposals(fixture.ctx, PerformerProposalParams{LibraryID: defaultLibraryID,
		Reason: PerformerProposalReasonSplit, Limit: 10})
	if err != nil || len(page.Items) != 1 || len(page.Items[0].Performers) != 1 {
		fixture.t.Fatalf("list %+v %v", page, err)
	}
	return page.Items[0]
}

func profileOf(t *testing.T, side PerformerProposalSide, externalID string) PerformerProposalProfile {
	t.Helper()
	for _, profile := range side.ProviderProfiles {
		if profile.ExternalID == externalID {
			return profile.Profile
		}
	}
	t.Fatalf("no provider profile of %s in %+v", externalID, side.ProviderProfiles)
	return PerformerProposalProfile{}
}

// A record holding two StashDB people lists each person by its own fetch: the owner
// could not judge a split from the combined record alone.
func TestASplitItemShowsEachStashDBPersonsOwnProfileAndScenes(t *testing.T) {
	t.Parallel()
	fixture := newSplitFixture(t)
	fixture.providerID("stashdb", "s1", "RU")
	fixture.providerID("theporndb", "t1", "")
	fixture.providerID("stashdb", "s2", "2014")
	for field, value := range map[string]any{"birth_date": "1988-04-01", "country": "RU", "height_cm": 166,
		"eye_color": "BROWN", "hair_color": "BRUNETTE", "career_start_year": 2008, "career_end_year": 2014,
		"aliases": []string{"A", "B", "C"}, "urls": []map[string]string{{"url": "https://www.iafd.com/person/aida"}},
		"band_size": 34, "cup_size": "B", "waist_size": 24, "hip_size": 34} {
		fixture.profileClaim(fixture.entity, "stashdb", "s1", field, value)
	}
	fixture.profileClaim(fixture.entity, "stashdb", "s2", "hair_color", "BLACK")
	fixture.scene("sc-1", false, "stashdb:s1", "theporndb:t1")
	fixture.scene("sc-2", false, "stashdb:s2", "theporndb:t1")
	fixture.scene("sc-3", false, "stashdb:s1", "stashdb:s2")
	fixture.studioOn("sc-1", "studio-a", "Studio A")
	fixture.studioOn("sc-3", "studio-a", "Studio A")
	if err := fixture.database.ProposePerformerSplitReview(fixture.ctx, fixture.entity); err != nil {
		t.Fatal(err)
	}
	page, err := fixture.database.ListPerformerIdentityProposals(fixture.ctx, PerformerProposalParams{LibraryID: defaultLibraryID,
		Reason: PerformerProposalReasonSplit, Limit: 10})
	if err != nil || len(page.Items) != 1 || len(page.Items[0].Performers) != 1 {
		t.Fatalf("list %+v %v", page, err)
	}
	item := page.Items[0]
	side := item.Performers[0]
	var order []string
	for _, profile := range side.ProviderProfiles {
		order = append(order, profile.Namespace+":"+profile.ExternalID)
	}
	if !slices.Equal(order, []string{"stashdb:s1", "stashdb:s2", "theporndb:t1"}) {
		t.Fatalf("provider profiles %v, want each StashDB person first, then the others", order)
	}
	first := profileOf(t, side, "s1")
	if first.BirthDate != "1988-04-01" || first.Country != "RU" || first.HeightCm != 166 || first.CareerStartYear != 2008 ||
		first.CareerEndYear != 2014 || first.AKACount != 3 || first.Disambiguation != "RU" || first.Measurements != "34B-24-34" ||
		!slices.Equal(first.Links, []string{"https://www.iafd.com/person/aida"}) {
		t.Fatalf("s1 profile %+v", first)
	}
	if !first.HasSceneCount || first.SceneCount != 2 || !slices.Equal(first.Studios, []string{"Studio A"}) {
		t.Fatalf("s1 scenes %d (%v) studios %v, want sc-1 and sc-3 at Studio A", first.SceneCount, first.HasSceneCount, first.Studios)
	}
	if first.HairColor != "BRUNETTE" {
		t.Fatalf("s1 hair %q, want its own, never s2's", first.HairColor)
	}
	// s2's fetch gave only its hair: nothing of s1's profile is shown as s2's.
	second := profileOf(t, side, "s2")
	if second.HairColor != "BLACK" || second.BirthDate != "" || second.Country != "" || second.SceneCount != 2 ||
		second.HeightCm != 0 || second.Measurements != "" || len(second.Links) != 0 || second.EyeColor != "" ||
		second.CareerStartYear != 0 || second.CareerEndYear != 0 || second.AKACount != 0 {
		t.Fatalf("s2 profile %+v, want only its own black hair", second)
	}
	if second.Disambiguation != "2014" {
		t.Fatalf("s2 disambiguation %q, want its own fetch's 2014, never s1's RU", second.Disambiguation)
	}
	if len(item.Scenes) != 3 || item.Scenes[0].ID != "sc-3" {
		t.Fatalf("scenes %+v, want the scene crediting both StashDB people first", item.Scenes)
	}
	contested := item.Scenes[0]
	if contested.Studio != "Studio A" || len(contested.Credits) != 2 {
		t.Fatalf("contested scene %+v", contested)
	}
	for _, credit := range contested.Credits {
		if credit.PerformerID != fixture.entity || credit.Provider != "stashdb" {
			t.Fatalf("credit %+v, want StashDB's credit of an ID the record holds", credit)
		}
	}
	// The record's own profile is still the combined one, resolved as the performer page resolves it.
	if side.Profile.Name != "Corinne" || side.Profile.HeightCm != 166 {
		t.Fatalf("record profile %+v", side.Profile)
	}
}

// A pair's evidence is the scenes both records are on, with whom each provider credits there.
func TestAPairItemShowsTheScenesBothRecordsAreOn(t *testing.T) {
	t.Parallel()
	fixture := newSplitFixture(t)
	fixture.providerID("stashdb", "s1", "")
	other := "p-other"
	fixture.sql(`INSERT INTO catalog_entities (id,library_id,kind,name,name_key,match_key,description,created_at,updated_at)
		VALUES (?,?,'performer','Corinne','corinne','corinne','',?,?)`, other, defaultLibraryID, fixture.now(), fixture.now())
	fixture.sql(`INSERT INTO catalog_entity_aliases (library_id,namespace,external_id,entity_id,created_at) VALUES (?,?,?,?,?)`,
		defaultLibraryID, "theporndb", "t9", other, fixture.now())
	fixture.profileClaim(other, "theporndb", "t9", "birth_date", "1988-04-01")
	fixture.scene("sc-shared", false, "stashdb:s1", "theporndb:t9")
	fixture.sql(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) VALUES (?,?,1)`, "sc-shared", other)
	fixture.scene("sc-alone", false, "stashdb:s1")
	tx := fixture.readTx()
	sides, err := fixture.database.performerProposalSidesTx(fixture.ctx, tx, defaultLibraryID, []string{fixture.entity, other})
	if err != nil {
		t.Fatal(err)
	}
	if got := profileOf(t, sides[other], "t9"); got.BirthDate != "1988-04-01" || got.HasSceneCount {
		t.Fatalf("t9 profile %+v", got)
	}
	proposal := PerformerIdentityProposal{Kind: PerformerProposalPair, Performers: []PerformerProposalSide{sides[fixture.entity], sides[other]}}
	if err := fixture.database.hydratePerformerProposalScenesTx(fixture.ctx, tx, defaultLibraryID, &proposal,
		performerIdentityEvidence{}); err != nil {
		t.Fatal(err)
	}
	if len(proposal.Scenes) != 1 || proposal.Scenes[0].ID != "sc-shared" || len(proposal.Scenes[0].Credits) != 2 {
		t.Fatalf("scenes %+v, want only the shared scene with both credits", proposal.Scenes)
	}
	byID := map[string]string{}
	for _, credit := range proposal.Scenes[0].Credits {
		byID[credit.ExternalID] = credit.PerformerID
	}
	if byID["s1"] != fixture.entity || byID["t9"] != other {
		t.Fatalf("credits name %v, want each ID's own record", byID)
	}
}

func TestPerformerProposalMeasurementsAndNumbers(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		fields map[string]string
		want   string
	}{
		{map[string]string{}, ""},
		{map[string]string{"band_size": "34", "cup_size": `"C"`, "waist_size": "26", "hip_size": "36"}, "34C-26-36"},
		{map[string]string{"cup_size": `"DD"`}, "DD-?-?"},
		{map[string]string{"waist_size": `"25"`}, "?-25-?"},
	} {
		if got := performerProposalMeasurements(test.fields); got != test.want {
			t.Errorf("measurements %v = %q, want %q", test.fields, got, test.want)
		}
	}
	for value, want := range map[string]int{"166": 166, `"170"`: 170, "null": 0, `"tall"`: 0, "-3": 0, "165.5": 165} {
		if got := proposalFieldInt(value); got != want {
			t.Errorf("proposalFieldInt(%s) = %d, want %d", value, got, want)
		}
	}
}

// A split item shows at most performerProposalSceneLimit scenes, the contested one first, chosen
// in SQL, while each ID still counts every scene crediting it; each field of an ID's profile is
// its newest claim, attributed as the split attributes it (the list once read the
// record's whole scene and claim history to keep a dozen scenes and one claim per field).
func TestASplitItemShowsTwelveScenesAndEachIDsNewestClaims(t *testing.T) {
	t.Parallel()
	fixture := newSplitFixture(t)
	fixture.providerID("stashdb", "s1", "")
	fixture.providerID("stashdb", "s2", "")
	for index := 1; index <= 14; index++ {
		fixture.scene(fmt.Sprintf("sc-%02d", index), false, "stashdb:s1")
	}
	fixture.scene("sc-99", false, "stashdb:s1", "stashdb:s2")
	// The older height has the later ID: the newest claim wins by time, not by ID.
	fixture.claimAt("c-z-old", fixture.entity, "stashdb", `{"externalId":"s1"}`, "height_cm", 160, "2026-01-01T00:00:00Z")
	fixture.claimAt("c-a-new", fixture.entity, "stashdb", `{"externalId":"s1"}`, "height_cm", 166, "2026-02-01T00:00:00Z")
	// A scene apply's claims name the scene, not the person: the fetch's external_alias says whose they are.
	fetch := `{"externalId":"scene-x"}`
	fixture.claimAt("c-fetch-alias", fixture.entity, "stashdb", fetch, "external_alias",
		map[string]string{"namespace": "stashdb", "externalId": "s2"}, "2026-03-01T00:00:00Z")
	fixture.claimAt("c-fetch-country", fixture.entity, "stashdb", fetch, "country", "US", "2026-03-01T00:00:00Z")
	// The read itself returns only the scenes shown.
	var held performerProposalHeldIDs
	held.add(fixture.entity, []CatalogEntityAlias{{Namespace: "stashdb", ExternalID: "s1"}, {Namespace: "stashdb", ExternalID: "s2"}})
	read, credited, err := fixture.database.performerProposalSplitScenesTx(fixture.ctx, fixture.readTx(), defaultLibraryID,
		fixture.entity, held)
	if err != nil || len(read) != performerProposalSceneLimit || credited["stashdb:s1"].count != 15 {
		t.Fatalf("split scenes read %v counted %+v (%v), want %d scenes and every crediting scene counted", read, credited, err,
			performerProposalSceneLimit)
	}
	item := fixture.splitItem()
	if len(item.Scenes) != performerProposalSceneLimit || item.Scenes[0].ID != "sc-99" || item.Scenes[1].ID != "sc-01" ||
		item.Scenes[len(item.Scenes)-1].ID != "sc-11" {
		var shown []string
		for _, scene := range item.Scenes {
			shown = append(shown, scene.ID)
		}
		t.Fatalf("scenes %v, want sc-99 then sc-01..sc-11", shown)
	}
	side := item.Performers[0]
	first, second := profileOf(t, side, "s1"), profileOf(t, side, "s2")
	if first.SceneCount != 15 || second.SceneCount != 1 {
		t.Fatalf("scene counts s1 %d s2 %d, want every crediting scene counted (15, 1)", first.SceneCount, second.SceneCount)
	}
	if first.HeightCm != 166 {
		t.Fatalf("s1 height %d, want the newest claim's 166", first.HeightCm)
	}
	if second.Country != "US" || first.Country != "" {
		t.Fatalf("country s1 %q s2 %q, want the scene apply's US as s2's only", first.Country, second.Country)
	}
}

// Nothing of another library describes an item: not its records, scenes,
// studios or credits, even where a scene of it links the item's record.
func TestAProposalItemShowsOnlyItsLibrarysRecordsAndScenes(t *testing.T) {
	t.Parallel()
	fixture := newSplitFixture(t)
	other := "lib-other"
	fixture.sql(`INSERT INTO libraries (id,name,name_key,created_at,updated_at) VALUES (?,?,?,?,?)`, other, "Other", "other",
		fixture.now(), fixture.now())
	fixture.providerID("stashdb", "s1", "")
	fixture.providerID("stashdb", "s2", "")
	fixture.scene("sc-home", false, "stashdb:s1", "stashdb:s2")
	fixture.studioOn("sc-home", "studio-home", "Studio Home")
	// A scene of the other library, crediting both people, linked to the record, at that library's studio.
	at := fixture.now()
	fixture.sql(`INSERT INTO scenes (id,library_id,title,created_at,updated_at) VALUES (?,?,?,?,?)`, "sc-away", other, "sc-away", at, at)
	fixture.sql(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) VALUES (?,?,0)`, "sc-away", fixture.entity)
	fixture.sql(`INSERT INTO scene_provider_metadata_claims (id,scene_id,provider_id,field_name,value_json,evidence_json,evidence_digest,confidence,authority,observed_at,created_at)
		VALUES (?,?,?,'performers',?,'{}',?,1,100,?,?)`, "sc-away-stashdb", "sc-away", fixture.providers["stashdb"],
		`[{"performer":{"id":"s1","namespace":"stashdb"}},{"performer":{"id":"s2","namespace":"stashdb"}}]`, "digest-away", at, at)
	for _, entity := range []struct{ id, kind, name string }{{"studio-away", "studio", "Studio Away"}, {"p-away", "performer", "Corinne"}} {
		fixture.sql(`INSERT INTO catalog_entities (id,library_id,kind,name,name_key,match_key,description,created_at,updated_at)
			VALUES (?,?,?,?,?,?,'',?,?)`, entity.id, other, entity.kind, entity.name, entity.name, entity.name, at, at)
	}
	for _, position := range []int{0, 1} {
		fixture.sql(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) VALUES (?,?,?)`, "sc-away",
			[]string{"studio-away", "p-away"}[position], position+1)
	}

	item := fixture.splitItem()
	side := item.Performers[0]
	if len(item.Scenes) != 1 || item.Scenes[0].ID != "sc-home" {
		t.Fatalf("scenes %+v, want only the library's own", item.Scenes)
	}
	if first := profileOf(t, side, "s1"); first.SceneCount != 1 || !slices.Equal(first.Studios, []string{"Studio Home"}) {
		t.Fatalf("s1 counted %d scenes at %v, want only the library's", first.SceneCount, first.Studios)
	}
	if !slices.Equal(side.Profile.Studios, []string{"Studio Home"}) {
		t.Fatalf("record studios %v, want only the library's", side.Profile.Studios)
	}
	// The record's own scene count (the Web's fallback for a column without one) is the library's too.
	if side.Entity.SceneCount != 1 {
		t.Fatalf("record counted %d scenes, want only the library's sc-home", side.Entity.SceneCount)
	}

	// A record of the other library is no side, and the other library's scene is no evidence.
	tx := fixture.readTx()
	sides, err := fixture.database.performerProposalSidesTx(fixture.ctx, tx, defaultLibraryID, []string{fixture.entity, "p-away"})
	if err != nil {
		t.Fatal(err)
	}
	if _, found := sides["p-away"]; found || len(sides) != 1 {
		t.Fatalf("sides %v, want only the library's record", slices.Sorted(maps.Keys(sides)))
	}
	proposal := PerformerIdentityProposal{Kind: PerformerProposalPair, Performers: []PerformerProposalSide{sides[fixture.entity]}}
	evidence := performerIdentityEvidence{Rehomes: []PerformerIdentityCorrection{{
		Agreeing: []performerRehomeScene{{SceneID: "sc-away"}, {SceneID: "sc-home"}}}}}
	if err := fixture.database.hydratePerformerProposalScenesTx(fixture.ctx, tx, defaultLibraryID, &proposal, evidence); err != nil {
		t.Fatal(err)
	}
	if len(proposal.Scenes) != 1 || proposal.Scenes[0].ID != "sc-home" || proposal.Scenes[0].Studio != "Studio Home" {
		t.Fatalf("evidence scenes %+v, want only the library's own", proposal.Scenes)
	}
}

// A name-only pair is held back only by two StashDB people on a scene of its own library
// (once a scene of another library, linked to the record and naming two StashDB
// people, made the pair unmergeable and filled its StashDB column). The people may be named by the
// scene's cast or by its links; in the record's own library either holds the pair back.
func TestANameOnlyPairIgnoresStashDBPeopleOnAnotherLibrarysScene(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, library string
		cast, linked  bool
	}{
		{"cast in the library", defaultLibraryID, true, false},
		{"links in the library", defaultLibraryID, false, true},
		{"cast in another library", "lib-other", true, false},
		{"links in another library", "lib-other", false, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newSplitFixture(t)
			fixture.sql(`INSERT INTO libraries (id,name,name_key,created_at,updated_at) VALUES (?,?,?,?,?)`, "lib-other", "Other",
				"other", fixture.now(), fixture.now())
			fixture.providerID("theporndb", "t1", "")
			fixture.performer("p-n", "Corinne", "theporndb", "t-n")
			fixture.performer("p-s1", "Corinne", "stashdb", "s1")
			fixture.performer("p-s2", "Corinne", "stashdb", "s2")
			at := fixture.now()
			fixture.sql(`INSERT INTO scenes (id,library_id,title,created_at,updated_at) VALUES (?,?,?,?,?)`, "sc-shared",
				test.library, "sc-shared", at, at)
			linked := []string{fixture.entity}
			if test.linked {
				linked = append(linked, "p-s1", "p-s2")
			}
			for position, performer := range linked {
				fixture.sql(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) VALUES (?,?,?)`, "sc-shared",
					performer, position)
			}
			if test.cast {
				fixture.sql(`INSERT INTO scene_provider_metadata_claims (id,scene_id,provider_id,field_name,value_json,evidence_json,evidence_digest,confidence,authority,observed_at,created_at)
					VALUES (?,?,?,'performers',?,'{}',?,1,100,?,?)`, "sc-shared-stashdb", "sc-shared", fixture.providers["stashdb"],
					`[{"performer":{"id":"s1","namespace":"stashdb","name":"Corinne"}},{"performer":{"id":"s2","namespace":"stashdb","name":"Corinne"}}]`,
					"digest-shared", at, at)
			}
			fixture.suggestion("suggestion-a", nameOnlySuggestionEvidence(fixture.entity, "p-n"))

			page, err := fixture.database.ListPerformerIdentityProposals(fixture.ctx, PerformerProposalParams{
				LibraryID: defaultLibraryID, Limit: 10})
			if err != nil || len(page.Items) != 1 || page.Items[0].Kind != PerformerProposalPair {
				t.Fatalf("list %+v %v", page, err)
			}
			item := page.Items[0]
			if away := test.library != defaultLibraryID; away != item.Mergeable || away != (len(item.StashDBPeople) == 0) {
				t.Fatalf("mergeable %v StashDB people %v, want the pair held back only by its own library's scene",
					item.Mergeable, item.StashDBPeople)
			}
		})
	}
}

// The SQL reads match a provider ID as Go does.
func TestPerformerIDProviderSQLMatchesPerformerIDProvider(t *testing.T) {
	t.Parallel()
	fixture := newSplitFixture(t)
	for _, namespace := range []string{"stashdb", "stash-box:stashdb.org:performer", "stash-box:stashdb.org:", "theporndb",
		"stash-box:theporndb.net:performer", "stash-box:theporndb.com:scene", "stash-box:pmvstash.org:performer",
		"stash-box:nohost", "stash-box::x", "iafd", ""} {
		var got string
		if err := fixture.database.sql.QueryRowContext(fixture.ctx, fixture.database.bind(`SELECT `+performerIDProviderSQL("ns")+
			` FROM (SELECT CAST(? AS text) AS ns) input`), namespace).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if want := PerformerIDProvider(namespace); got != want {
			t.Errorf("SQL provider of %q = %q, want %q", namespace, got, want)
		}
	}
}

// A list request reads on one connection, in one snapshot (its count, sides
// and profiles were read on other connections before the scenes' transaction began). With no idle
// connections kept, each connection the request used is closed once it is done with it.
func TestAProposalListReadsOnOneConnection(t *testing.T) {
	t.Parallel()
	fixture := newSplitFixture(t)
	fixture.providerID("stashdb", "s1", "")
	fixture.providerID("stashdb", "s2", "")
	fixture.scene("sc-1", false, "stashdb:s1", "stashdb:s2")
	fixture.studioOn("sc-1", "studio-a", "Studio A")
	if err := fixture.database.ProposePerformerSplitReview(fixture.ctx, fixture.entity); err != nil {
		t.Fatal(err)
	}
	fixture.database.sql.SetMaxIdleConns(0)
	before := fixture.database.sql.Stats().MaxIdleClosed
	page, err := fixture.database.ListPerformerIdentityProposals(fixture.ctx, PerformerProposalParams{LibraryID: defaultLibraryID,
		Limit: 10})
	if err != nil || len(page.Items) != 1 || len(page.Items[0].Scenes) != 1 {
		t.Fatalf("list %+v %v", page, err)
	}
	if used := fixture.database.sql.Stats().MaxIdleClosed - before; used != 1 {
		t.Fatalf("the list used %d connections, want 1", used)
	}
}
