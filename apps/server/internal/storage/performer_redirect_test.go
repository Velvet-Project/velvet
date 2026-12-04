package storage_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// redirected is evidence of a provider answering for from as to: stash-box reports a merged
// performer this way (externalId is the ID fetched, mergedIntoId the surviving one).
func redirected(from, to string) map[string]any {
	return map[string]any{"deleted": true, "externalId": from, "mergedIntoId": to}
}

// A provider's redirect is followed: the record gets the surviving ID and keeps the old one as an
// alias, and refreshes ask the provider for the surviving ID.
func TestARedirectAttachesTheSurvivingIDAndRefreshesUseIt(t *testing.T) {
	t.Parallel()
	fixture := newIdentityFixture(t)
	performer := fixture.performer(fixture.stashdb, "7538f679-old", "Hollis Halden",
		claim{field: "gender", value: "TRANSGENDER_FEMALE", evidence: redirected("7538f679-old", "10d31d44-new")})
	fixture.reconcile(performer)
	if got := fixture.aliasesOf(performer.ID); !slices.Equal(got, []string{"stashdb:10d31d44-new", "stashdb:7538f679-old"}) {
		t.Fatalf("aliases %v, want the surviving ID added and the old one kept", got)
	}
	superseded, err := fixture.database.SupersededProviderIDs(fixture.ctx, performer.ID, "stashdb")
	if err != nil || !superseded["7538f679-old"] || superseded["10d31d44-new"] {
		t.Fatalf("superseded %v %v, want only the merged ID", superseded, err)
	}
	// The merged ID is marked retired into the surviving one as the redirect is followed, not at
	// the next refresh: until then the page showed a second StashDB entry with no
	// details, and the possible-same list showed both IDs as current.
	graph, err := fixture.database.GetCatalogEntityGraph(fixture.ctx, performer.ID)
	if err != nil {
		t.Fatal(err)
	}
	retired := map[string]string{}
	for _, alias := range graph.Aliases {
		retired[alias.ExternalID] = alias.RetiredInto
	}
	if retired["7538f679-old"] != "10d31d44-new" || retired["10d31d44-new"] != "" {
		t.Fatalf("retired %v; want the merged ID retired into the surviving one", retired)
	}
}

// When another local record already holds the surviving ID, the two are merged automatically
// (the provider said they are one), and the pending entity_merge item is settled; an operator's
// keep_separate on that item holds.
func TestARedirectIntoAnotherRecordMergesThem(t *testing.T) {
	t.Parallel()
	for _, keep := range []bool{false, true} {
		name := "merged"
		if keep {
			name = "kept separate"
		}
		t.Run(name, func(t *testing.T) {
			fixture := newIdentityFixture(t)
			survivor := fixture.performer(fixture.stashdb, "10d31d44-new", "Hollie Halden")
			duplicate := fixture.performer(fixture.stashdb, "7538f679-old", "Hollis Halden")
			fixture.onScene(0, duplicate)
			// The provider's refresh of the old ID answers with the survivor (the collision path).
			if _, err := fixture.database.AccumulateMetadataClaims(fixture.ctx, fixture.stashdb.ID, duplicate.ID,
				[]storage.ProviderMetadataClaim{fixture.value(claim{field: "external_alias",
					value:    map[string]string{"namespace": "stashdb", "externalId": "10d31d44-new"},
					evidence: redirected("7538f679-old", "10d31d44-new")})}); err != nil {
				t.Fatal(err)
			}
			items, err := fixture.database.ListMetadataMatchCandidatesOfKind(fixture.ctx, fixture.stashdb.ID, duplicate.ID,
				storage.MetadataMatchPending, storage.MetadataMatchKindEntityMerge, 10)
			if err != nil || len(items) != 1 {
				t.Fatalf("entity_merge items %+v %v", items, err)
			}
			if keep {
				if _, err := fixture.database.ReviewMetadataMatchCandidate(fixture.ctx, fixture.stashdb.ID, items[0].ID,
					storage.MetadataMatchKeepSeparate, "operator"); err != nil {
					t.Fatal(err)
				}
			}
			outcome := fixture.reconcile(duplicate)
			if keep {
				if len(outcome.Merged) != 0 || !fixture.exists(duplicate) {
					t.Fatalf("a kept-separate pair merged: %+v", outcome)
				}
				return
			}
			if len(outcome.Merged) != 1 || fixture.exists(duplicate) && fixture.exists(survivor) {
				t.Fatalf("outcome %+v, want the redirect pair merged", outcome)
			}
			kept := outcome.Merged[0].SurvivorID
			merges, err := fixture.database.ListCatalogEntityMerges(fixture.ctx, kept)
			if err != nil || len(merges) != 1 || merges[0].Reason != storage.ProviderRedirectMergeReason {
				t.Fatalf("merge events %+v %v", merges, err)
			}
			settled, err := fixture.database.ListMetadataMatchCandidatesOfKind(fixture.ctx, fixture.stashdb.ID, duplicate.ID,
				storage.MetadataMatchPending, storage.MetadataMatchKindEntityMerge, 10)
			if err != nil || len(settled) != 0 {
				t.Fatalf("the entity_merge item is still pending: %+v %v", settled, err)
			}
		})
	}
}

// A redirect chain is followed to its end: the record's claims say a-1 was merged into b-2 and b-2
// into c-3, so the record gets c-3, its current ID, and refreshes ask for it; the earlier IDs stay,
// superseded, so references to them still resolve.
func TestARedirectChainIsFollowedToItsEnd(t *testing.T) {
	t.Parallel()
	fixture := newIdentityFixture(t)
	performer := fixture.performer(fixture.stashdb, "a-1", "Chain Example",
		claim{field: "gender", value: "FEMALE", evidence: redirected("a-1", "b-2")},
		claim{field: "birth_date", value: "1990-01-01", evidence: redirected("b-2", "c-3")})
	if dry, err := fixture.database.ReconcilePerformerIdentity(fixture.ctx, performer.ID, false); err != nil ||
		len(dry.Repointed) != 1 || dry.Repointed[0].From != "a-1" || dry.Repointed[0].To != "c-3" {
		t.Fatalf("dry run %+v %v, want a-1 repointed to the chain's end", dry, err)
	}
	fixture.reconcile(performer)
	if got := fixture.aliasesOf(performer.ID); !slices.Equal(got, []string{"stashdb:a-1", "stashdb:c-3"}) {
		t.Fatalf("aliases %v, want the old ID and the chain's survivor", got)
	}
	superseded, err := fixture.database.SupersededProviderIDs(fixture.ctx, performer.ID, "stashdb")
	if err != nil || !superseded["a-1"] || superseded["c-3"] {
		t.Fatalf("superseded %v %v, want a refresh to ask for c-3", superseded, err)
	}
}

// A chain across records merges them all: one record holds a-1 (redirected to b-2), another b-2
// (redirected to c-3), a third c-3.
func TestARedirectChainAcrossRecordsMergesThemAll(t *testing.T) {
	t.Parallel()
	fixture := newIdentityFixture(t)
	first := fixture.performer(fixture.stashdb, "a-1", "Hop Example", claim{field: "gender", value: "FEMALE", evidence: redirected("a-1", "b-2")})
	second := fixture.performer(fixture.stashdb, "b-2", "Hop Example", claim{field: "gender", value: "FEMALE", evidence: redirected("b-2", "c-3")})
	third := fixture.performer(fixture.stashdb, "c-3", "Hop Example")
	outcome := fixture.reconcile(first)
	if len(outcome.Merged) != 2 {
		t.Fatalf("outcome %+v, want both hops merged", outcome)
	}
	survivor := outcome.Merged[1].SurvivorID
	if got := fixture.aliasesOf(survivor); !slices.Equal(got, []string{"stashdb:a-1", "stashdb:b-2", "stashdb:c-3"}) {
		t.Fatalf("survivor %s holds %v", survivor, got)
	}
	exists := 0
	for _, entity := range []storage.CatalogEntity{first, second, third} {
		if fixture.exists(entity) {
			exists++
		}
	}
	if exists != 1 {
		t.Fatalf("%d of the three records remain, want one", exists)
	}
}

// The "Tina Mabel" record: StashDB's fetch of 7144f645 ("Tinna") says it was merged into
// e81efc71 ("Tina Mabel"), one hop. The record's scene-apply claims carry the scene's evidence, whose
// externalId 3c000000 is a StashDB scene ID; it is never read as a performer redirect, so the record
// keeps e81efc71 as its current ID and gains nothing.
func TestTheTaraMarieRecordFollowsOneHopAndNoSceneID(t *testing.T) {
	t.Parallel()
	fixture := newIdentityFixture(t)
	sceneEvidence := map[string]any{"plugin": map[string]string{"id": "app.velvetproject.metadata.stashbox"},
		"sourceEvidence": map[string]any{"adapter": "stash_box", "externalId": "3c000000-0000-4000-8000-000000000163",
			"matchedByFingerprint": true}}
	record := fixture.performer(fixture.stashdb, "e81efc71-72b7-4c91-be2b-10cbd30c2b15", "Tina Mabel",
		claim{field: "name", value: "Tina Mabel", evidence: sceneEvidence},
		claim{field: "aliases", value: []string{"Tara", "Tinna", "Tinna Mabel"},
			evidence: map[string]any{"sourceEvidence": map[string]any{"externalId": "e81efc71-72b7-4c91-be2b-10cbd30c2b15"}}})
	if _, err := fixture.database.AccumulateMetadataClaims(fixture.ctx, fixture.stashdb.ID, record.ID, []storage.ProviderMetadataClaim{
		fixture.value(claim{field: "name", value: "Tinna", evidence: map[string]any{"sourceEvidence": map[string]any{
			"externalId": "7144f645-6f15-4bf7-9d60-0a0ff733414e", "mergedIntoId": "e81efc71-72b7-4c91-be2b-10cbd30c2b15"}}}),
		fixture.value(claim{field: "external_alias", value: map[string]string{"namespace": "stashdb", "externalId": "7144f645-6f15-4bf7-9d60-0a0ff733414e"},
			evidence: map[string]any{"sourceEvidence": map[string]any{
				"externalId": "7144f645-6f15-4bf7-9d60-0a0ff733414e", "mergedIntoId": "e81efc71-72b7-4c91-be2b-10cbd30c2b15"}}}),
	}); err != nil {
		t.Fatal(err)
	}
	outcome := fixture.reconcile(record)
	if len(outcome.Repointed) != 0 || len(outcome.Merged) != 0 || len(outcome.Parked) != 0 {
		t.Fatalf("outcome %+v, want nothing to follow", outcome)
	}
	if got := fixture.aliasesOf(record.ID); !slices.Equal(got, []string{"stashdb:7144f645-6f15-4bf7-9d60-0a0ff733414e",
		"stashdb:e81efc71-72b7-4c91-be2b-10cbd30c2b15"}) {
		t.Fatalf("aliases %v, want Tinna's and Tina Mabel's IDs only", got)
	}
	superseded, err := fixture.database.SupersededProviderIDs(fixture.ctx, record.ID, "stashdb")
	if err != nil || !superseded["7144f645-6f15-4bf7-9d60-0a0ff733414e"] || len(superseded) != 1 {
		t.Fatalf("superseded %v %v, want only Tinna's ID", superseded, err)
	}
}

// A redirect loop is parked for review: nothing is followed, no ID is superseded (a refresh still
// has an ID to ask for), and the backfill counts it under its reason.
func TestARedirectLoopIsParkedForReview(t *testing.T) {
	t.Parallel()
	fixture := newIdentityFixture(t)
	performer := fixture.performer(fixture.stashdb, "a-1", "Loop Example",
		claim{field: "gender", value: "FEMALE", evidence: redirected("a-1", "b-2")})
	if _, err := fixture.database.AccumulateMetadataClaims(fixture.ctx, fixture.stashdb.ID, performer.ID, []storage.ProviderMetadataClaim{
		fixture.value(claim{field: "external_alias", value: map[string]string{"namespace": "stashdb", "externalId": "b-2"},
			evidence: redirected("b-2", "a-1")})}); err != nil {
		t.Fatal(err)
	}
	outcome := fixture.reconcile(performer)
	if len(outcome.Parked) != 1 || outcome.Parked[0].Reason != storage.PerformerIdentityRedirectCycle || len(outcome.Repointed) != 0 {
		t.Fatalf("outcome %+v, want the loop parked", outcome)
	}
	if superseded, err := fixture.database.SupersededProviderIDs(fixture.ctx, performer.ID, "stashdb"); err != nil || len(superseded) != 0 {
		t.Fatalf("superseded %v %v, want none in a loop", superseded, err)
	}
}

// A chain through an ID neither record holds still joins them: one record holds
// a-1, whose claims say a-1 became b-2 and b-2 became c-3, and another holds c-3. They are one
// StashDB person, so the redirect merges them rather than keeping two StashDB IDs apart.
func TestARedirectChainThroughAnUnheldIDMergesTheHolder(t *testing.T) {
	t.Parallel()
	fixture := newIdentityFixture(t)
	first := fixture.performer(fixture.stashdb, "a-1", "Chain Example",
		claim{field: "gender", value: "FEMALE", evidence: redirected("a-1", "b-2")},
		claim{field: "birth_date", value: "1990-01-01", evidence: redirected("b-2", "c-3")})
	fixture.performer(fixture.stashdb, "c-3", "Chain Survivor")
	if outcome := fixture.reconcile(first); len(outcome.Merged) != 1 {
		t.Fatalf("held chain survivor was not merged: %+v", outcome)
	}
}

// importedPerformer is a record a Stash import created: it holds its StashDB IDs under the
// stash-box spelling, while StashDB's own claims (the stashdb provider) state its redirects.
func (fixture *identityFixture) importedPerformer(name string, ids []string, claims ...claim) storage.CatalogEntity {
	fixture.t.Helper()
	aliases := []storage.CreateCatalogEntityAliasParams{}
	for _, id := range ids {
		aliases = append(aliases, storage.CreateCatalogEntityAliasParams{Namespace: "stash-box:stashdb.org:performer", ExternalID: id})
	}
	entity, err := fixture.database.CreateCatalogEntity(fixture.ctx, storage.CreateCatalogEntityParams{
		LibraryID: fixture.library.ID, Kind: storage.CatalogEntityPerformer, Name: name, Aliases: aliases})
	if err != nil {
		fixture.t.Fatal(err)
	}
	values := []storage.ProviderMetadataClaim{}
	for _, item := range claims {
		values = append(values, fixture.value(item))
	}
	if len(values) > 0 {
		if _, err := fixture.database.AccumulateMetadataClaims(fixture.ctx, fixture.stashdb.ID, entity.ID, values); err != nil {
			fixture.t.Fatal(err)
		}
	}
	return entity
}

// StashDB's redirects join the IDs a Stash import holds under the stash-box spelling, as they
// join stashdb ones: the held roots were looked up by the claims' exact
// namespace, so an imported record's chains were dropped.
func TestAnImportedRecordsRedirectChainsAreFollowed(t *testing.T) {
	t.Parallel()
	const a, b, c = "a0000000-0000-4000-8000-00000000000a", "b0000000-0000-4000-8000-00000000000b", "c0000000-0000-4000-8000-00000000000c"
	chain := []claim{{field: "gender", value: "FEMALE", evidence: redirected(a, b)},
		{field: "country", value: "US", evidence: redirected(b, c)}}
	t.Run("a chain ending at another imported record merges the two", func(t *testing.T) {
		fixture := newIdentityFixture(t)
		old := fixture.importedPerformer("Imogen Import", []string{a}, chain...)
		survivor := fixture.importedPerformer("Imogen Import", []string{c})
		outcome := fixture.reconcile(old)
		if len(outcome.Merged) != 1 || fixture.exists(old) && fixture.exists(survivor) {
			t.Fatalf("outcome %+v, want the redirect pair merged", outcome)
		}
	})
	t.Run("StashDB's chain joins the two IDs, so a manual merge is allowed", func(t *testing.T) {
		fixture := newIdentityFixture(t)
		old := fixture.importedPerformer("Imogen Import", []string{a}, chain...)
		survivor := fixture.importedPerformer("Imogen Import", []string{c})
		if _, err := fixture.database.MergeCatalogEntities(fixture.ctx, survivor.ID, old.ID, "operator"); err != nil {
			t.Fatalf("merge of one StashDB person's imported IDs: %v", err)
		}
	})
	t.Run("a held ID later in the chain is superseded", func(t *testing.T) {
		fixture := newIdentityFixture(t)
		both := fixture.importedPerformer("Imogen Import", []string{a, c}, chain...)
		superseded, err := fixture.database.SupersededProviderIDs(fixture.ctx, both.ID, "stash-box:stashdb.org:performer")
		if err != nil || !superseded[a] || superseded[c] {
			t.Fatalf("superseded %v %v, want only the redirected ID", superseded, err)
		}
	})
}

// A redirect from a provider other than StashDB is weighed like any evidence:
// two ThePornDB "Alpha Person" records from the US and Australia, one redirected to the other,
// become a proposal naming the redirect and the contradiction, and neither record is merged away;
// without the contradiction they merge. StashDB's own redirect stays authoritative.
func TestAContradictedRedirectFromAnotherProviderIsProposed(t *testing.T) {
	t.Parallel()
	for _, item := range []struct {
		name, namespace string
		country         string
		merged          bool
	}{
		{"ThePornDB, countries differ", "theporndb", "AU", false},
		{"ThePornDB, countries agree", "theporndb", "US", true},
		{"StashDB, countries differ", "stashdb", "AU", true},
	} {
		t.Run(item.name, func(t *testing.T) {
			fixture := newIdentityFixture(t)
			provider := fixture.theporndb
			if item.namespace == "stashdb" {
				provider = fixture.stashdb
			}
			survivor := fixture.performer(provider, "alpha-us", "Alpha Person", claim{field: "country", value: "US"})
			duplicate := fixture.performer(provider, "alpha-au", "Alpha Person", claim{field: "country", value: item.country})
			if _, err := fixture.database.AccumulateMetadataClaims(fixture.ctx, provider.ID, duplicate.ID,
				[]storage.ProviderMetadataClaim{fixture.value(claim{field: "external_alias",
					value:    map[string]string{"namespace": item.namespace, "externalId": "alpha-us"},
					evidence: redirected("alpha-au", "alpha-us")})}); err != nil {
				t.Fatal(err)
			}
			outcome := fixture.reconcile(duplicate)
			if item.merged {
				if len(outcome.Merged) != 1 || fixture.exists(duplicate) && fixture.exists(survivor) {
					t.Fatalf("outcome %+v, want the redirect pair merged", outcome)
				}
				return
			}
			if len(outcome.Merged) != 0 || !fixture.exists(duplicate) || !fixture.exists(survivor) {
				t.Fatalf("outcome %+v: a contradicted ThePornDB redirect merged", outcome)
			}
			items := fixture.identityItems(survivor, duplicate)
			if len(outcome.Proposed) != 1 || len(items) != 1 {
				t.Fatalf("outcome %+v, items %+v, want one proposal", outcome, items)
			}
			evidence := string(items[0].EvidenceJSON)
			for _, want := range []string{`"provider_redirect"`, `"country_differs"`} {
				if !strings.Contains(evidence, want) {
					t.Fatalf("proposal evidence lacks %s: %s", want, evidence)
				}
			}
		})
	}
}
