package storage

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/namekey"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

func TestRepairDetachesDisconnectedProviderIDsAndCanUndo(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                                                                          string
		overlap, merged, unanchored, connected, manual, attached                      bool
		separated, reversedStashSplit, unsupportedOwner, supportedOwner, splitMovedID bool
		aliasMatchedCredit, sameStudio, sameNetwork, review, castName                 bool
		firstName, secondName, thirdName                                              string
		wantSkipped, wantGrouped, wantReviews                                         int
		want                                                                          [][]string
	}{
		{name: "one StashDB person and three disconnected people", want: [][]string{{"t-1"}, {"t-2"}, {"t-3"}}},
		{name: "normalized stage names at the same studio", sameStudio: true, secondName: " CORINNE. ", wantGrouped: 1,
			want: [][]string{{"t-1", "t-2"}, {"t-3"}}},
		{name: "sibling studios at the same network", sameNetwork: true, wantGrouped: 1, want: [][]string{{"t-1", "t-2"}, {"t-3"}}},
		{name: "different names at the same studio", sameStudio: true, secondName: "Tina", want: [][]string{{"t-1"}, {"t-2"}, {"t-3"}}},
		{name: "disconnected full name stays", sameStudio: true, secondName: "Meryl Cole", wantSkipped: 1, want: [][]string{{"t-1"}, {"t-3"}}},
		{name: "disconnected full name from a cast stays", castName: true, wantSkipped: 1, want: [][]string{{"t-1"}, {"t-3"}}},
		{name: "full-name IDs are counted even when nothing detaches",
			firstName: "Meryl Cole", secondName: "Eleanora Gantry", thirdName: "Mira Lux", wantSkipped: 3},
		{name: "initials are one token", firstName: "A.J.", want: [][]string{{"t-1"}, {"t-2"}, {"t-3"}}},
		{name: "a name can contain a hyphen and a digit", firstName: "Anne-2", want: [][]string{{"t-1"}, {"t-2"}, {"t-3"}}},
		{name: "unspaced names in non-Latin scripts are one token", firstName: "美咲", want: [][]string{{"t-1"}, {"t-2"}, {"t-3"}}},
		{name: "digits alone are not a name", firstName: "123", want: [][]string{{"t-2"}, {"t-3"}}},
		{name: "full name protects its shared-cast component", connected: true, secondName: "Meryl Cole", wantSkipped: 1,
			want: [][]string{{"t-3"}}},
		{name: "same-network namesake goes to review", sameNetwork: true, review: true, wantGrouped: 1, wantReviews: 1,
			want: [][]string{{"t-1", "t-2"}, {"t-3"}}},
		{name: "two provider IDs corroborated on shared scenes", overlap: true},
		{name: "operator merge keeps the IDs together", merged: true},
		{name: "not-same decision suppresses a studio review", separated: true, review: true, want: [][]string{{"t-1"}, {"t-2"}, {"t-3"}}},
		{name: "undone StashDB split leaves orphan IDs eligible", reversedStashSplit: true, want: [][]string{{"t-1"}, {"t-2"}, {"t-3"}}},
		{name: "undone StashDB split protects only the aliases it moved", reversedStashSplit: true, splitMovedID: true, want: [][]string{{"t-1"}, {"t-3"}}},
		{name: "detached scene follows its supported credit", unsupportedOwner: true, want: [][]string{{"t-1"}, {"t-2"}, {"t-3"}}},
		{name: "detached credit still overlaps a cast name on another record", unsupportedOwner: true, aliasMatchedCredit: true, want: [][]string{{"t-1"}, {"t-2"}, {"t-3"}}},
		{name: "active owner names an ID that stays", supportedOwner: true, want: [][]string{{"t-1"}, {"t-2"}, {"t-3"}}},
		{name: "operator credit keeps its provider ID", manual: true, want: [][]string{{"t-1"}, {"t-3"}}},
		{name: "operator attached ID stays", attached: true, want: [][]string{{"t-1"}, {"t-3"}}},
		{name: "shared provider IDs detach together", connected: true, want: [][]string{{"t-1", "t-2"}, {"t-3"}}},
		{name: "largest group stays without StashDB", unanchored: true, want: [][]string{{"t-2"}, {"t-3"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, maintenance, _ := maintenanceFixture(t, func(f *splitFixture) {
				if tc.attached {
					entity, err := f.database.CreateCatalogEntity(f.ctx, CreateCatalogEntityParams{
						LibraryID: defaultLibraryID, Kind: CatalogEntityPerformer, Name: "Corinne",
						Aliases: []CreateCatalogEntityAliasParams{{Namespace: "theporndb", ExternalID: "t-2"}},
					})
					if err != nil {
						t.Fatal(err)
					}
					f.entity = entity.ID
				} else {
					f.providerID("theporndb", "t-2", "")
				}
				if !tc.unanchored {
					f.providerID("stashdb", "s-1", "")
					f.scene("s", false, "stashdb:s-1")
				}
				f.providerID("theporndb", "t-1", "")
				if !tc.overlap {
					f.providerID("theporndb", "t-3", "")
					f.scene("c", false, "theporndb:t-3")
				}
				castA, castB := []string{"theporndb:t-1"}, []string{"theporndb:t-2"}
				if tc.overlap {
					castA, castB = append(castA, "stashdb:s-1"), append(castB, "stashdb:s-1")
				}
				if tc.connected {
					castB = append(castB, "theporndb:t-1")
				}
				f.scene("a", false, castA...)
				f.scene("aa", false, castA...)
				if tc.splitMovedID {
					castB = append(castB, "stashdb:s-2")
				}
				f.scene("b", tc.manual, castB...)
				if tc.castName {
					f.sql(`DELETE FROM relational_metadata_claims WHERE id = 'c-t-2-name'`)
					f.sql(`UPDATE scene_provider_metadata_claims SET value_json = ? WHERE id = 'sc-b-theporndb'`,
						`[{"performer":{"id":"t-2","name":"Meryl Cole"}}]`)
				}
				for id, name := range map[string]string{"t-1": tc.firstName, "t-2": tc.secondName, "t-3": tc.thirdName} {
					if name != "" {
						raw, _ := json.Marshal(name)
						f.sql(`UPDATE relational_metadata_claims SET value_json = ? WHERE id = ?`, string(raw), "c-"+id+"-name")
					}
				}
				for _, studio := range []struct{ id, name string }{
					{"studio-s", "Heron"}, {"studio-a", "All Amber"}, {"studio-b", "Teal Girls Wild"}, {"studio-c", "Other Studio"},
				} {
					at := f.now()
					f.sql(`INSERT INTO catalog_entities (id,library_id,kind,name,name_key,match_key,description,created_at,updated_at)
						VALUES (?,?,'studio',?,?,?,'',?,?)`, studio.id, defaultLibraryID, studio.name,
						namekey.Key(studio.name), namekey.Key(studio.name), at, at)
				}
				studioB := "studio-b"
				if tc.sameStudio {
					studioB = "studio-a"
				}
				if tc.sameNetwork {
					f.sql(`UPDATE catalog_entities SET parent_id = 'studio-c' WHERE id IN ('studio-a','studio-b')`)
				}
				for scene, studio := range map[string]string{"s": "studio-s", "a": "studio-a", "aa": "studio-a", "b": studioB, "c": "studio-c"} {
					if (scene == "s" && tc.unanchored) || (scene == "c" && tc.overlap) {
						continue
					}
					if scene == "c" && tc.sameNetwork {
						studio = "studio-s"
					}
					f.sql(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) VALUES (?,?,1)`, scene, studio)
				}
				if tc.review {
					f.performer("p-other", "Corinne", "stashdb", "s-other")
					f.linked("existing-credit", "p-other", "studio-b")
					if !tc.separated {
						f.sql(`UPDATE catalog_entities SET match_key = NULL WHERE id = 'p-other'`)
					}
				}
				if tc.merged {
					f.performer("merged", "Corinne", "theporndb", "t-4")
					if _, err := f.database.MergeCatalogEntities(f.ctx, f.entity, "merged", "operator"); err != nil {
						t.Fatal(err)
					}
				}
				if tc.separated {
					at := f.now()
					f.sql(`INSERT INTO metadata_provider_match_candidates (id,provider_id,library_id,entity_id,entity_kind,external_id,
						display_name,evidence_json,review_status,observed_at,updated_at,match_kind)
						VALUES ('pair',?,?,?,'performer','performer_identity:p-other','Corinne',?,'pending',?,?,'performer_identity')`,
						f.providers["stashdb"], defaultLibraryID, f.entity, `{"localEntityIds":["p-corinne","p-other"]}`, at, at)
					if err := f.database.DecidePerformerIdentityProposal(f.ctx, defaultLibraryID, "pair", PerformerProposalNotSame, "operator"); err != nil {
						t.Fatal(err)
					}
				}
				if tc.reversedStashSplit {
					f.providerID("stashdb", "s-2", "different person")
					f.scene("s2", false, "stashdb:s-2")
					split, err := f.database.SplitPerformer(f.ctx, f.entity)
					if err != nil || len(split.EventIDs) != 1 {
						t.Fatalf("StashDB split: %+v, %v", split, err)
					}
					if tc.splitMovedID && f.holder("theporndb:t-2") != split.NewEntities[0] {
						t.Fatal("StashDB split did not move the credited ID")
					}
					if err := f.database.UnsplitPerformer(f.ctx, split.EventIDs[0]); err != nil {
						t.Fatal(err)
					}
					if tc.splitMovedID {
						applyPerformerCastForTest(f, "stashdb", "b", "[]")
					}
				}
				if tc.unsupportedOwner || tc.supportedOwner {
					provider := "stashdb"
					if tc.supportedOwner {
						provider = "theporndb"
						// Store a legacy cast with an explicit namespace from another provider.
						f.sql(`UPDATE scene_provider_metadata_claims SET value_json = ? WHERE id = 'sc-a-theporndb'`,
							`[{"performer":{"id":"t-1","name":"Corinne"}},{"performer":{"namespace":"stashdb","id":"s-1","name":"Corinne"}}]`)
					} else if tc.aliasMatchedCredit {
						f.performer("p-other", "Another Name", "stashdb", "s-other")
						f.sql(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) VALUES ('a','p-other',1)`)
						applyPerformerCastForTest(f, provider, "a", `[{"performer":{"id":"s-other","name":"Corinne"}}]`)
					} else {
						applyPerformerCastForTest(f, provider, "a", "[]")
					}
					f.sql(`INSERT INTO metadata_provider_relationship_ownership
						(provider_id,target_kind,target_id,entity_id,active,created_at) VALUES (?,'scene','a',?,TRUE,?)`,
						f.providers[provider], f.entity, f.now())
				}
			})
			beforeIDs, beforeScenes := f.ids(f.entity), f.scenes(f.entity)
			preview, err := maintenance.PreviewRepair(f.ctx, defaultLibraryID)
			if err != nil {
				t.Fatal(err)
			}
			var detached []*PerformerRepairSplit
			for _, action := range preview.Actions {
				if action.Kind == "name_only_detach" {
					detached = append(detached, action.Split)
				}
			}
			if len(tc.want) == 0 {
				if len(detached) != 0 || preview.Totals.NameOnlyFullNameIDsSkipped != tc.wantSkipped {
					t.Fatalf("unexpected detach plans or totals: %+v, %+v", detached, preview.Totals)
				}
				return
			}
			if len(detached) != 1 || len(detached[0].NewEntities) != len(tc.want) {
				t.Fatalf("detach plans = %+v, want groups %v", detached, tc.want)
			}
			if !slices.Equal(f.ids(f.entity), beforeIDs) || !slices.Equal(f.scenes(f.entity), beforeScenes) {
				t.Fatal("preview changed the catalog")
			}
			wantIDs, wantScenes := 0, 0
			for _, group := range tc.want {
				for _, id := range group {
					wantIDs++
					wantScenes++
					if id == "t-1" {
						wantScenes++
					}
				}
			}
			if totals := preview.Totals; totals.NameOnlyExamined != 1 || totals.NameOnlyIDsDetached != wantIDs ||
				totals.NameOnlyRecordsCreated != len(tc.want) || totals.NameOnlyScenesMoved != wantScenes ||
				totals.NameOnlyFullNameIDsSkipped != tc.wantSkipped || totals.NameOnlyStudioMergesAvoided != tc.wantGrouped ||
				totals.NameOnlyReviewSuggestions != tc.wantReviews {
				t.Fatalf("detachment totals = %+v", totals)
			}
			// A credited studio names its network only when the network is another studio.
			for _, record := range detached[0].NameOnlyRecords {
				for _, studio := range record.Studios {
					inNetwork := tc.sameNetwork && (studio.ID == "studio-a" || studio.ID == "studio-b")
					if inNetwork && (studio.Network == nil || studio.Network.ID != "studio-c" || studio.Network.Name != "Other Studio") ||
						!inNetwork && studio.Network != nil {
						t.Fatalf("studio network of record %+v: %+v", record, studio)
					}
				}
			}
			if tc.name == "one StashDB person and three disconnected people" {
				wantStudios := []string{"All Amber", "Teal Girls Wild", "Other Studio"}
				if len(detached[0].NameOnlyRecords) != len(wantStudios) {
					t.Fatalf("preview records: %+v", detached[0].NameOnlyRecords)
				}
				for i, record := range detached[0].NameOnlyRecords {
					if record.Name != "Corinne" || !slices.Equal(record.ProviderIDs, []string{"theporndb:" + tc.want[i][0]}) ||
						record.SceneCount != []int{2, 1, 1}[i] || len(record.Studios) != 1 || record.Studios[0].Name != wantStudios[i] {
						t.Fatalf("record %d in preview: %+v", i, record)
					}
				}
				// Studio links participate in the reviewed input fingerprint.
				f.sql(`UPDATE scene_entity_relationships SET entity_id = 'studio-c' WHERE scene_id = 'b' AND entity_id = 'studio-b'`)
				var changed *PerformerIdentityInputsChangedError
				if _, err := maintenance.ApplyRepair(f.ctx, preview); !errors.As(err, &changed) || !slices.Contains(changed.Changed, "scene links") {
					t.Fatalf("reviewed repair accepted changed studio links: %v", err)
				}
				f.sql(`UPDATE scene_entity_relationships SET entity_id = 'studio-b' WHERE scene_id = 'b' AND entity_id = 'studio-c'`)
			}
			// Apply a round-tripped report, as the maintenance command does.
			encoded, err := json.Marshal(preview)
			if err != nil {
				t.Fatal(err)
			}
			preview = PerformerIdentityRepairPreview{}
			if err := json.Unmarshal(encoded, &preview); err != nil {
				t.Fatal(err)
			}
			applied, err := maintenance.ApplyRepair(f.ctx, preview)
			if err != nil || len(applied.EventIDs) != len(tc.want) {
				t.Fatalf("apply = %+v, %v", applied, err)
			}
			for _, group := range tc.want {
				holder := f.holder("theporndb:" + group[0])
				var ids, scenes []string
				for _, id := range group {
					ids = append(ids, "theporndb:"+id)
					switch id {
					case "t-1":
						scenes = append(scenes, "a", "aa")
					case "t-2":
						scenes = append(scenes, "b")
					case "t-3":
						scenes = append(scenes, "c")
					}
				}
				if holder == f.entity || !slices.Equal(f.ids(holder), ids) || !slices.Equal(f.scenes(holder), scenes) {
					t.Fatalf("detached record: IDs %v, scenes %v, want %v with %v", f.ids(holder), f.scenes(holder), ids, scenes)
				}
			}
			if tc.unsupportedOwner || tc.supportedOwner {
				wantScenes, wantRemaining := []string{"s"}, 0
				if tc.supportedOwner {
					wantScenes, wantRemaining = []string{"a", "s"}, 1
				}
				if tc.aliasMatchedCredit {
					wantRemaining = 1
				}
				if got := f.scenes(f.entity); !slices.Equal(got, wantScenes) {
					t.Fatalf("keeper scenes = %v, want %v", got, wantScenes)
				}
				if got := preview.Totals.DoubleCreditScenesRemaining; got != wantRemaining {
					t.Fatalf("remaining double credits = %d, want %d", got, wantRemaining)
				}
			}
			if tc.name == "one StashDB person and three disconnected people" {
				holder := f.holder("theporndb:t-1")
				applyPerformerCastForTest(f, "theporndb", "a", `[{"performer":{"id":"t-1","name":"Corinne"}}]`)
				if _, err := f.database.ReconcilePerformerIdentity(f.ctx, holder, true); err != nil {
					t.Fatal(err)
				}
				if f.holder("theporndb:t-1") != holder || !slices.Equal(f.scenes(f.entity), []string{"s"}) {
					t.Fatal("refresh reassigned the detached ID or credited the old performer again")
				}
			}
			if tc.review {
				holder := f.holder("theporndb:t-2")
				if tc.separated {
					if _, err := f.database.ReconcilePerformerIdentity(f.ctx, holder, true); err != nil {
						t.Fatal(err)
					}
				}
				page, err := f.database.ListPerformerIdentityProposals(f.ctx, PerformerProposalParams{LibraryID: defaultLibraryID, Limit: 20})
				if err != nil || len(page.Items) != tc.wantReviews {
					t.Fatalf("pending reviews: %+v, %v", page, err)
				}
				if tc.wantReviews != 0 {
					item := page.Items[0]
					ids := []string{}
					for _, performer := range item.Performers {
						ids = append(ids, performer.Entity.ID)
					}
					slices.Sort(ids)
					if !slices.Equal(ids, []string{holder, "p-other"}) || !item.Mergeable ||
						!slices.Equal(f.ids("p-other"), []string{"stashdb:s-other"}) ||
						!slices.Equal(f.scenes("p-other"), []string{"existing-credit"}) {
						t.Fatalf("studio review changed the existing performer or named the wrong pair: %+v", item)
					}
				}
			}
			for _, event := range slices.Backward(applied.EventIDs) {
				if err := f.database.UndoPerformerIdentityRepairEvent(f.ctx, defaultLibraryID, event); err != nil {
					t.Fatal(err)
				}
			}
			if !slices.Equal(f.ids(f.entity), beforeIDs) || !slices.Equal(f.scenes(f.entity), beforeScenes) {
				t.Fatalf("undo: IDs %v, scenes %v", f.ids(f.entity), f.scenes(f.entity))
			}
			if tc.review {
				page, err := f.database.ListPerformerIdentityProposals(f.ctx, PerformerProposalParams{LibraryID: defaultLibraryID, Limit: 20})
				if err != nil || page.Total != 0 {
					t.Fatalf("pending studio reviews after undo: %+v, %v", page, err)
				}
			}
			if tc.name == "one StashDB person and three disconnected people" {
				again, err := maintenance.PreviewRepair(f.ctx, defaultLibraryID)
				if err != nil {
					t.Fatal(err)
				}
				if again.Totals.NameOnlyIDsDetached != 0 {
					t.Fatalf("preview would detach %d IDs again after undo", again.Totals.NameOnlyIDsDetached)
				}
			}
		})
	}
}

// Query counts enforce the preview's round-trip budget independently of machine speed. Thousands
// of one-word records detach an ID each and are offered for review against a namesake at the same
// studio; deciding and recording those suggestions must not cost statements per pair.
func TestNameOnlyRepairPreviewAtScale(t *testing.T) {
	t.Parallel()
	const performers, oneWord, studios = 6000, 2000, 150
	f, maintenance, dsn := maintenanceFixture(t, func(f *splitFixture) {
		at := f.now()
		f.sql(`INSERT INTO catalog_entities (id,library_id,kind,name,name_key,match_key,description,created_at,updated_at)
			SELECT 'p-'||i,?,'performer','Performer '||i,'performer '||i,'performer '||i,'',?,?
			FROM generate_series(1,?) i`, defaultLibraryID, at, at, performers)
		for _, provider := range []string{"stashdb", "theporndb"} {
			f.sql(`INSERT INTO catalog_entity_aliases (library_id,namespace,external_id,entity_id,created_at)
				SELECT ?,?, 'external-'||i, 'p-'||i, ? FROM generate_series(1,?) i`, defaultLibraryID, provider, at, performers)
		}
		f.sql(`INSERT INTO scenes (id,library_id,title,created_at,updated_at)
			SELECT 'scene-'||i,?,'Scene '||i,?,? FROM generate_series(1,?) i`, defaultLibraryID, at, at, performers)
		f.sql(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position)
			SELECT 'scene-'||i,'p-'||i,0 FROM generate_series(1,?) i`, performers)
		for _, provider := range []string{"stashdb", "theporndb"} {
			// Keep the separate scene-fold pass out of the query budget for
			// the bulk of the fixture while exercising a co-credited record.
			casts := performers
			if provider == "theporndb" {
				casts = 1
			}
			f.sql(`INSERT INTO scene_provider_metadata_claims
				(id,scene_id,provider_id,field_name,value_json,evidence_json,evidence_digest,confidence,authority,observed_at,created_at)
				SELECT ?||i,'scene-'||i,?,'performers',json_build_array(json_build_object('performer',
					json_build_object('id','external-'||i)))::text,'{}','cast',1,100,?,? FROM generate_series(1,?) i`,
				provider, f.providers[provider], at, at, casts)
		}
		f.providerID("stashdb", "s-1", "")
		f.providerID("theporndb", "t-1", "")
		f.scene("stash-scene", false, "stashdb:s-1")
		f.scene("orphan-scene", false, "theporndb:t-1")
		// One-word records whose ThePornDB ID is on a scene of its own, each with an
		// existing namesake at the same studio, spread over shared studios.
		f.sql(`INSERT INTO catalog_entities (id,library_id,kind,name,name_key,match_key,description,created_at,updated_at)
			SELECT 'studio-'||i,?,'studio','Studio '||i,'studio '||i,'studio '||i,'',?,? FROM generate_series(1,?) i`,
			defaultLibraryID, at, at, studios)
		f.sql(`INSERT INTO catalog_entities (id,library_id,kind,name,name_key,match_key,description,created_at,updated_at)
			SELECT prefix||i,?,'performer','Solo'||i,'solo'||i,'solo'||i,'',?,?
			FROM generate_series(1,?) i CROSS JOIN (VALUES ('w-'),('wn-')) AS kinds(prefix)`, defaultLibraryID, at, at, oneWord)
		f.sql(`INSERT INTO catalog_entity_aliases (library_id,namespace,external_id,entity_id,created_at)
			SELECT ?,alias.namespace,alias.prefix||i,alias.entity||i,? FROM generate_series(1,?) i
			CROSS JOIN (VALUES ('stashdb','ws-','w-'),('theporndb','wt-','w-'),('stashdb','wns-','wn-')) AS alias(namespace,prefix,entity)`,
			defaultLibraryID, at, oneWord)
		f.sql(`INSERT INTO relational_metadata_claims (id,entity_id,field_name,value_json,provider,provider_version,evidence_json,
			confidence,authority,observed_at,created_at)
			SELECT 'c-'||alias.external_id||'-'||field.name,alias.entity_id,field.name,
				CASE field.name WHEN 'name' THEN to_json(entity.name)::text
				ELSE json_build_object('namespace',alias.namespace,'externalId',alias.external_id)::text END,
				alias.namespace,'1',json_build_object('externalId',alias.external_id)::text,1,100,?,?
			FROM catalog_entity_aliases alias JOIN catalog_entities entity ON entity.id = alias.entity_id
			CROSS JOIN (VALUES ('name'),('external_alias')) AS field(name)
			WHERE alias.entity_id LIKE 'w%'`, at, at)
		f.sql(`INSERT INTO scenes (id,library_id,title,created_at,updated_at)
			SELECT prefix||i,?,prefix||i,?,? FROM generate_series(1,?) i
			CROSS JOIN (VALUES ('wsa-'),('wsb-'),('wne-')) AS kinds(prefix)`, defaultLibraryID, at, at, oneWord)
		f.sql(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position)
			SELECT link.scene||i,link.entity||i,0 FROM generate_series(1,?) i
			CROSS JOIN (VALUES ('wsa-','w-'),('wsb-','w-'),('wne-','wn-')) AS link(scene,entity)
			UNION ALL SELECT scene||i,'studio-'||(i % ? + 1),1 FROM generate_series(1,?) i
			CROSS JOIN (VALUES ('wsb-'),('wne-')) AS kinds(scene)`, oneWord, studios, oneWord)
		for _, provider := range []struct{ key, scene, id string }{{"stashdb", "wsa-", "ws-"}, {"theporndb", "wsb-", "wt-"}} {
			f.sql(`INSERT INTO scene_provider_metadata_claims
				(id,scene_id,provider_id,field_name,value_json,evidence_json,evidence_digest,confidence,authority,observed_at,created_at)
				SELECT 'sc-'||?||i,?||i,?,'performers',json_build_array(json_build_object('performer',
					json_build_object('id',CAST(? AS text)||i,'namespace',CAST(? AS text))))::text,'{}','cast-'||?||i,1,100,?,? FROM generate_series(1,?) i`,
				provider.scene, provider.scene, f.providers[provider.key], provider.id, provider.key, provider.scene, at, at, oneWord)
		}
		// Every tenth pair was already decided as not the same person.
		f.sql(`INSERT INTO metadata_provider_match_candidates (id,provider_id,library_id,entity_id,entity_kind,external_id,
			display_name,evidence_json,review_status,observed_at,updated_at,match_kind)
			SELECT 'not-same-'||i,?,?,'w-'||i,'performer','performer_identity:wn-'||i,'Solo'||i,
				json_build_object('localEntityIds',json_build_array('w-'||i,'wn-'||i))::text,'keep_separate',?,?,'performer_identity'
			FROM generate_series(10,?,10) i`, f.providers["stashdb"], defaultLibraryID, at, at, oneWord)
		f.sql(`ANALYZE`)
	})
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	config.RuntimeParams["application_name"] = PerformerIdentityMaintenanceApplication
	count := new(previewQueryCounter)
	config.Tracer = count
	pool := stdlib.OpenDB(*config)
	original := f.database.sql
	f.database.sql = pool
	defer func() {
		f.database.sql = original
		_ = pool.Close()
	}()

	start := time.Now()
	preview, err := maintenance.PreviewRepair(f.ctx, defaultLibraryID)
	t.Logf("preview for %d performers took %s (%d database statements, %d IDs detached, %d review suggestions)",
		performers+1+2*oneWord, time.Since(start).Round(time.Millisecond), *count, preview.Totals.NameOnlyIDsDetached,
		preview.Totals.NameOnlyReviewSuggestions)
	if err != nil {
		t.Fatal(err)
	}
	if preview.Totals.NameOnlyExamined != performers+1+oneWord || preview.Totals.NameOnlyIDsDetached != 1+oneWord ||
		preview.Totals.NameOnlyReviewSuggestions != oneWord-oneWord/10 {
		t.Fatalf("unexpected name-only preview totals: %+v", preview.Totals)
	}
	// The preview simulates each detachment's split with the writes that split makes: the new
	// record, its moved IDs and claims, credits, ownership, and the change queues. Everything
	// else, including deciding and recording every review suggestion, is a fixed number of
	// statements however many pairs there are.
	const queryBudget, perDetachedRecord = 150, 27
	if budget := previewQueryCounter(queryBudget + perDetachedRecord*preview.Totals.NameOnlyRecordsCreated); *count > budget {
		t.Fatalf("preview issued %d database statements, want at most %d", *count, budget)
	}

	*count, start = 0, time.Now()
	applied, err := maintenance.ApplyRepair(f.ctx, preview)
	t.Logf("apply took %s (%d database statements)", time.Since(start).Round(time.Millisecond), *count)
	if err != nil || len(applied.EventIDs) != 1+oneWord {
		t.Fatalf("apply = %d events, %v", len(applied.EventIDs), err)
	}
	var stored, linked int
	if err := f.database.sql.QueryRowContext(f.ctx, f.database.bind(`SELECT COUNT(*),
		COUNT(*) FILTER (WHERE velvet_try_jsonb(evidence_json) -> 'splitEventIds' ->> 0 = ANY(CAST(? AS text[]))
			AND jsonb_array_length(velvet_try_jsonb(evidence_json) -> 'splitEventIds') = 1)
		FROM metadata_provider_match_candidates WHERE review_status = ? AND velvet_try_jsonb(evidence_json) ->> 'rule' = ?`),
		applied.EventIDs, MetadataMatchPending, performerNameOnlyDetach).Scan(&stored, &linked); err != nil {
		t.Fatal(err)
	}
	if stored != oneWord-oneWord/10 || linked != stored {
		t.Fatalf("stored %d suggestions, %d naming their split, want %d", stored, linked, oneWord-oneWord/10)
	}
	if !slices.Equal(f.ids("wn-1"), []string{"stashdb:wns-1"}) || !slices.Equal(f.scenes("wn-1"), []string{"wne-1"}) {
		t.Fatalf("a namesake changed: IDs %v, scenes %v", f.ids("wn-1"), f.scenes("wn-1"))
	}
}

type previewQueryCounter int

func (count *previewQueryCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	(*count)++
	return ctx
}

func (*previewQueryCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// nameOnlySuggestion is one stored name-only review item; events are its split event IDs, sorted
// and joined with commas.
type nameOnlySuggestion struct {
	entityID, externalID, status, events string
}

func nameOnlySuggestions(f *splitFixture) []nameOnlySuggestion {
	f.t.Helper()
	rows, err := f.database.sql.QueryContext(f.ctx, f.database.bind(`SELECT entity_id, external_id, review_status,
		COALESCE((SELECT string_agg(event, ',' ORDER BY event)
			FROM jsonb_array_elements_text(velvet_try_jsonb(evidence_json) -> 'splitEventIds') AS events(event)), '')
		FROM metadata_provider_match_candidates WHERE match_kind = ? AND velvet_try_jsonb(evidence_json) ->> 'rule' = ?
		ORDER BY entity_id, external_id`),
		MetadataMatchKindPerformerIdentity, performerNameOnlyDetach)
	if err != nil {
		f.t.Fatal(err)
	}
	defer rows.Close()
	suggestions := []nameOnlySuggestion{}
	for rows.Next() {
		var row nameOnlySuggestion
		if err := rows.Scan(&row.entityID, &row.externalID, &row.status, &row.events); err != nil {
			f.t.Fatal(err)
		}
		suggestions = append(suggestions, row)
	}
	if err := rows.Err(); err != nil {
		f.t.Fatal(err)
	}
	return suggestions
}

// Undoing a name-only detachment removes the suggestions that detachment proposed, and only those:
// after the detached record was merged home the suggestion stayed on the StashDB
// record, and undoing an unrelated split of the namesake removed a suggestion whose detached
// record stays, leaving the pair free to merge automatically.
func TestUndoingANameOnlyDetachmentRemovesOnlyItsOwnSuggestions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                           string
		mergedHome, unrelated, decided bool
	}{
		{name: "undo with the detached record still separate"},
		{name: "undo after the detached record was merged home", mergedHome: true},
		{name: "undo of an unrelated split of the namesake keeps the suggestion", unrelated: true},
		{name: "a not-same decision outlasts the undo and is not proposed again", decided: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, maintenance, _ := maintenanceFixture(t, func(f *splitFixture) {
				f.providerID("stashdb", "s-1", "")
				f.scene("s", false, "stashdb:s-1")
				f.providerID("theporndb", "t-2", "")
				f.scene("b", false, "theporndb:t-2")
				for _, studio := range []struct{ id, name string }{{"studio-s", "Heron"}, {"studio-b", "Teal Girls Wild"}} {
					at := f.now()
					f.sql(`INSERT INTO catalog_entities (id,library_id,kind,name,name_key,match_key,description,created_at,updated_at)
						VALUES (?,?,'studio',?,?,?,'',?,?)`, studio.id, defaultLibraryID, studio.name,
						namekey.Key(studio.name), namekey.Key(studio.name), at, at)
				}
				f.sql(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) VALUES ('s','studio-s',1),('b','studio-b',1)`)
				f.performer("p-other", "Corinne", "stashdb", "s-other")
				f.linked("existing-credit", "p-other", "studio-b")
				if tc.unrelated {
					// The namesake was split off another record earlier, for another reason.
					f.performer("p-source", "Corinne Source", "theporndb", "t-source")
					f.sql(`INSERT INTO catalog_entity_split_events (id,library_id,kind,entity_id,new_entity_id,reason,
						snapshot_json,evidence_json,occurred_at,reversed_at) VALUES ('older-split',?,'performer','p-source','p-other',
						'operator split','{}','{}',?,'')`, defaultLibraryID, f.now())
				}
			})
			preview, err := maintenance.PreviewRepair(f.ctx, defaultLibraryID)
			if err != nil {
				t.Fatal(err)
			}
			if preview.Totals.NameOnlyIDsDetached != 1 || preview.Totals.NameOnlyReviewSuggestions != 1 {
				t.Fatalf("preview totals: %+v", preview.Totals)
			}
			applied, err := maintenance.ApplyRepair(f.ctx, preview)
			if err != nil || len(applied.EventIDs) != 1 {
				t.Fatalf("apply = %+v, %v", applied, err)
			}
			event, detached := applied.EventIDs[0], f.holder("theporndb:t-2")
			ids := []string{detached, "p-other"}
			slices.Sort(ids)
			want := nameOnlySuggestion{ids[0], MetadataMatchKindPerformerIdentity + ":" + ids[1], MetadataMatchPending, event}
			if got := nameOnlySuggestions(f); !slices.Equal(got, []nameOnlySuggestion{want}) {
				t.Fatalf("suggestions after apply = %+v, want %+v", got, want)
			}
			switch {
			case tc.mergedHome:
				if _, err := f.database.MergeCatalogEntities(f.ctx, f.entity, detached, "operator"); err != nil {
					t.Fatal(err)
				}
				// The merge moved the suggestion to the StashDB record; it still names its split.
				moved := nameOnlySuggestion{f.entity, MetadataMatchKindPerformerIdentity + ":p-other", MetadataMatchPending, event}
				if got := nameOnlySuggestions(f); !slices.Equal(got, []nameOnlySuggestion{moved}) {
					t.Fatalf("suggestions after the merge home = %+v, want %+v", got, moved)
				}
			case tc.unrelated:
				if err := f.database.UndoPerformerIdentityRepairEvent(f.ctx, defaultLibraryID, "older-split"); err != nil {
					t.Fatal(err)
				}
				ids := []string{detached, "p-source"}
				slices.Sort(ids)
				kept := nameOnlySuggestion{ids[0], MetadataMatchKindPerformerIdentity + ":" + ids[1], MetadataMatchPending, event}
				if got := nameOnlySuggestions(f); !slices.Equal(got, []nameOnlySuggestion{kept}) {
					t.Fatalf("undoing an unrelated split changed the suggestion: %+v, want %+v", got, kept)
				}
				// The suggestion still holds the pair for review: an identity check does not merge it.
				if _, err := f.database.ReconcilePerformerIdentity(f.ctx, detached, true); err != nil {
					t.Fatal(err)
				}
				if f.holder("theporndb:t-2") != detached || f.holder("theporndb:t-source") != "p-source" {
					t.Fatal("an identity check merged the detached record while its suggestion was waiting")
				}
				return
			case tc.decided:
				page, err := f.database.ListPerformerIdentityProposals(f.ctx, PerformerProposalParams{LibraryID: defaultLibraryID, Limit: 20})
				if err != nil || len(page.Items) != 1 {
					t.Fatalf("pending reviews: %+v, %v", page, err)
				}
				if err := f.database.DecidePerformerIdentityProposal(f.ctx, defaultLibraryID, page.Items[0].ID,
					PerformerProposalNotSame, "operator"); err != nil {
					t.Fatal(err)
				}
				if _, err := f.database.ReconcilePerformerIdentity(f.ctx, detached, true); err != nil {
					t.Fatal(err)
				}
				// Proposing the same review again leaves the decision as it is.
				tx, err := f.database.sql.BeginTx(f.ctx, nil)
				if err != nil {
					t.Fatal(err)
				}
				separated, err := f.database.performerPairsSeparatedTx(f.ctx, tx, [][2]string{{detached, "p-other"}}, true, "")
				if err == nil {
					err = f.database.proposeNameOnlyReviewsTx(f.ctx, tx, preview.Actions[len(preview.Actions)-1].Split.NameOnlyReviews,
						map[string]string{detached: event}, time.Now().UTC())
				}
				if err == nil {
					err = tx.Commit()
				} else {
					_ = tx.Rollback()
				}
				if err != nil || !separated[[2]string{detached, "p-other"}] {
					t.Fatalf("not-same pair separated = %v, %v", separated, err)
				}
				want.status = MetadataMatchKeepSeparate
				if got := nameOnlySuggestions(f); !slices.Equal(got, []nameOnlySuggestion{want}) {
					t.Fatalf("suggestions after a not-same decision = %+v, want %+v", got, want)
				}
			}
			if err := f.database.UndoPerformerIdentityRepairEvent(f.ctx, defaultLibraryID, event); err != nil {
				t.Fatal(err)
			}
			wantAfter := []nameOnlySuggestion{}
			if tc.decided {
				wantAfter = append(wantAfter, want)
			}
			if got := nameOnlySuggestions(f); !slices.Equal(got, wantAfter) {
				t.Fatalf("suggestions after undo = %+v, want %+v", got, wantAfter)
			}
			if !slices.Equal(f.ids(f.entity), []string{"stashdb:s-1", "theporndb:t-2"}) || !slices.Equal(f.ids("p-other"), []string{"stashdb:s-other"}) {
				t.Fatalf("undo: IDs %v and %v", f.ids(f.entity), f.ids("p-other"))
			}
		})
	}
}
