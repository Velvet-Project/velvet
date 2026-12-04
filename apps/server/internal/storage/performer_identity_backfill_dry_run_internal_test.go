package storage

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
)

// alexFixture is the reviewers' record: "Corinne" holds two StashDB people, the
// keeper's (US) and another (AU). Two scenes credit the AU person alongside ThePornDB's
// "Corinne". After the split the two agreeing casts support moving the ThePornDB ID and
// retiring the empty record.
func alexFixture(t *testing.T) *splitFixture {
	t.Helper()
	fixture := newSplitFixture(t)
	fixture.providerID("stashdb", "s-us", "")
	fixture.providerID("stashdb", "s-au", "")
	fixture.countryClaim(fixture.entity, "stashdb", "s-au", "AU")
	fixture.countryClaim(fixture.entity, "stashdb", "s-us", "US")
	fixture.performer("p-tpdb", "Corinne", "theporndb", "t-au")
	fixture.countryClaim("p-tpdb", "theporndb", "t-au", "AU")
	for _, scene := range []string{"sc-au", "sc-au-second"} {
		fixture.scene(scene, false, "stashdb:s-au", "theporndb:t-au")
		fixture.sql(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) VALUES (?,'p-tpdb',1)`, scene)
	}
	return fixture
}

// countryClaim records the country one fetch of a provider ID gives.
func (fixture *splitFixture) countryClaim(entityID, namespace, externalID, country string) {
	fixture.t.Helper()
	at := fixture.now()
	encoded, _ := json.Marshal(country)
	fixture.sql(`INSERT INTO relational_metadata_claims (id,entity_id,field_name,value_json,provider,provider_version,evidence_json,confidence,authority,observed_at,created_at)
		VALUES (?,?,'country',?,?,'1',?,1,100,?,?)`, "c-"+externalID+"-country", entityID, string(encoded), namespace,
		fmt.Sprintf(`{"externalId":%q}`, externalID), at, at)
}

// performer creates a performer of its own holding one provider ID, with that fetch's claims; the
// evidence may state a redirect.
func (fixture *splitFixture) performer(id, name, namespace, externalID string, evidence ...string) {
	fixture.t.Helper()
	at := fixture.now()
	key := strings.ToLower(name)
	fixture.sql(`INSERT INTO catalog_entities (id,library_id,kind,name,name_key,match_key,description,created_at,updated_at)
		VALUES (?,?,'performer',?,?,?,'',?,?)`, id, defaultLibraryID, name, key, key, at, at)
	fixture.sql(`INSERT INTO catalog_entity_aliases (library_id,namespace,external_id,entity_id,created_at) VALUES (?,?,?,?,?)`,
		defaultLibraryID, namespace, externalID, id, at)
	stated := fmt.Sprintf(`{"externalId":%q}`, externalID)
	if len(evidence) > 0 {
		stated = evidence[0]
	}
	for field, value := range map[string]any{"external_alias": map[string]string{"namespace": namespace, "externalId": externalID}, "name": name} {
		encoded, _ := json.Marshal(value)
		// A claim ID fits 36 characters: a UUID external ID names it by the performer instead.
		claimID := "c-" + externalID + "-" + field
		if len(claimID) > 36 {
			claimID = "c-" + id + "-" + field
		}
		fixture.sql(`INSERT INTO relational_metadata_claims (id,entity_id,field_name,value_json,provider,provider_version,evidence_json,confidence,authority,observed_at,created_at)
			VALUES (?,?,?,?,?,'1',?,1,100,?,?)`, claimID, id, field, string(encoded), namespace, stated, at, at)
	}
}

// linked puts the performers on a new scene.
func (fixture *splitFixture) linked(scene string, performers ...string) {
	fixture.t.Helper()
	at := fixture.now()
	fixture.sql(`INSERT INTO scenes (id,library_id,title,created_at,updated_at) VALUES (?,?,?,?,?)`, scene, defaultLibraryID, scene, at, at)
	for position, performer := range performers {
		fixture.sql(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) VALUES (?,?,?)`, scene, performer, position)
	}
}

// backfillCounts is what a run reports, for comparing a dry run with an apply.
func backfillCounts(progress PerformerIdentityBackfillProgress) string {
	skipped := maps.Clone(progress.Skipped)
	for reason, count := range skipped {
		if count == 0 {
			delete(skipped, reason)
		}
	}
	return fmt.Sprintf("examined %d merged %d proposed %d repointed %d split %d people %d ambiguous %d skipped %v",
		progress.Examined, progress.Merged, progress.Proposed, progress.Repointed, progress.Split, progress.SplitPeople,
		progress.Ambiguous, skipped)
}

// A dry run reports what the apply does: it counted the split and then checked
// the still-combined record, so the keeper's US contradicted ThePornDB's AU and the pair was
// proposed. The apply splits first, moves the corroborated ID and retires its former holder.
func TestADryRunOfTheBackfillReportsWhatItsApplyDoes(t *testing.T) {
	t.Parallel()
	fixture := alexFixture(t)
	dry, applied := fixture.dryRunThenApply("alex", 50, func() {
		if count, _ := fixture.database.CountLibraryPerformers(fixture.ctx, defaultLibraryID); count != 2 {
			t.Fatalf("a dry run changed the library: %d performers", count)
		}
	})
	_ = dry
	if applied.Split != 1 || applied.Merged != 1 || applied.Proposed != 0 {
		t.Fatalf("apply %s; want the split, then the AU person merged with ThePornDB's", backfillCounts(applied))
	}
	if fixture.holder("stashdb:s-au") != fixture.holder("theporndb:t-au") || fixture.holder("stashdb:s-us") == fixture.holder("stashdb:s-au") {
		t.Fatal("the AU person and ThePornDB's are not one performer, apart from the keeper")
	}
}

// The same holds for a batch mixing every outcome: a split followed by a merge, an automatic merge,
// a cascade of two merges, a bare-name proposal and a redirect, in one batch and in batches of one.
func TestADryRunOfAMixedBatchCountsWhatItsApplyDoes(t *testing.T) {
	t.Parallel()
	for _, size := range []int{50, 1} {
		t.Run(fmt.Sprintf("batches of %d", size), func(t *testing.T) {
			fixture := alexFixture(t)
			fansdb, err := fixture.database.CreateMetadataProvider(fixture.ctx, CreateMetadataProviderParams{LibraryID: defaultLibraryID,
				Key: "fansdb", Name: "fansdb", Version: "1", AllowedFields: []string{"name", "country", "external_alias"}})
			if err != nil {
				t.Fatal(err)
			}
			fixture.providers["fansdb"] = fansdb.ID
			fixture.performer("p-bo-s", "Bo Burst", "stashdb", "b-s")
			fixture.performer("p-bo-t", "Bo Burst", "theporndb", "b-t")
			fixture.linked("sc-bo", "p-bo-s", "p-bo-t")
			fixture.performer("p-cy-s", "Cy Cove", "stashdb", "c-s")
			fixture.performer("p-cy-t", "Cy Cove", "theporndb", "c-t")
			fixture.performer("p-dee", "Dee Drift", "stashdb", "d-old", `{"externalId":"d-old","deleted":true,"mergedIntoId":"d-new"}`)
			fixture.performer("p-eve-a", "Eve Echo", "stashdb", "e-a")
			fixture.performer("p-eve-b", "Eve Echo", "theporndb", "e-b")
			fixture.performer("p-eve-c", "Eve Echo", "fansdb", "e-c")
			fixture.linked("sc-eab", "p-eve-a", "p-eve-b")
			fixture.linked("sc-ebc", "p-eve-b", "p-eve-c")
			dry, applied := fixture.dryRunThenApply("mixed", size, func() {
			})
			_ = dry
			if applied.Split != 1 || applied.Merged != 4 || applied.Proposed != 1 || applied.Repointed != 1 {
				t.Fatalf("apply %s; want one split, four merges, one proposal, one redirect", backfillCounts(applied))
			}
		})
	}
}

// A record the split leaves whole (its IDs tie) still holds several StashDB people; a ThePornDB
// performer the evidence corroborates for it is proposed, not merged: the merge would be refused,
// and the refusal stopped the backfill over a library extract.
func TestATiedRecordsCorroboratedPartnerIsProposedNotMerged(t *testing.T) {
	t.Parallel()
	fixture := newSplitFixture(t)
	fixture.providerID("stashdb", "s1", "")
	fixture.providerID("theporndb", "t1", "")
	fixture.providerID("stashdb", "s2", "")
	fixture.scene("sc-1", false, "stashdb:s1", "theporndb:t1")
	fixture.scene("sc-2", false, "stashdb:s2", "theporndb:t1")
	fixture.performer("p-tpdb", "Corinne", "theporndb", "t-other")
	fixture.sql(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) VALUES ('sc-1','p-tpdb',1)`)
	dry, applied := fixture.dryRunThenApply("tied", 50, func() {
	})
	_ = dry
	if applied.Ambiguous != 1 || applied.Merged != 0 || applied.Proposed != 1 {
		t.Fatalf("apply %s; want the tied record left whole and its partner proposed", backfillCounts(applied))
	}
}

// dryRunThenApply runs a dry run and then the apply over the fixture's library in batches of size,
// calls afterDry between them, and requires the two to agree count for count and action for action.
func (fixture *splitFixture) dryRunThenApply(key string, size int, afterDry func()) (dry, applied PerformerIdentityBackfillProgress) {
	fixture.t.Helper()
	dryJob := identityBackfillJob(fixture.t, fixture.ctx, fixture.database, defaultLibraryID, key+"-dry")
	dry = runIdentityBackfill(fixture.t, fixture.ctx, fixture.database, dryJob, defaultLibraryID, false, size)
	afterDry()
	applyJob := identityBackfillJob(fixture.t, fixture.ctx, fixture.database, defaultLibraryID, key+"-apply")
	applied = runIdentityBackfill(fixture.t, fixture.ctx, fixture.database, applyJob, defaultLibraryID, true, size)
	if backfillCounts(dry) != backfillCounts(applied) {
		fixture.t.Fatalf("dry run %s\napply   %s", backfillCounts(dry), backfillCounts(applied))
	}
	dryActions, appliedActions := fixture.backfillActions(dryJob), fixture.backfillActions(applyJob)
	if !slices.Equal(dryActions, appliedActions) {
		fixture.t.Fatalf("actions differ\ndry run %q\napply   %q", dryActions, appliedActions)
	}
	return dry, applied
}

// backfillActions lists a run's recorded actions in order.
func (fixture *splitFixture) backfillActions(jobID string) []string {
	fixture.t.Helper()
	actions, err := fixture.database.PerformerIdentityBackfillActions(fixture.ctx, jobID, 0, 1000)
	if err != nil {
		fixture.t.Fatal(err)
	}
	out := []string{}
	for _, action := range actions {
		out = append(out, action.Action)
	}
	return out
}

// A dry run keeps what its earlier batches did: batch one merges X and Y, and
// batch three splits Z into a person who shares a scene with the merge's survivor. A dry run whose
// batches each rolled back left the survivor out of the later comparisons and missed the merge the
// apply makes; one transaction for the whole run makes the same three merges.
func TestADryRunKeepsWhatItsEarlierBatchesDid(t *testing.T) {
	t.Parallel()
	fixture := newSplitFixture(t)
	fansdb, err := fixture.database.CreateMetadataProvider(fixture.ctx, CreateMetadataProviderParams{LibraryID: defaultLibraryID,
		Key: "fansdb", Name: "fansdb", Version: "1", AllowedFields: []string{"name", "external_alias"}})
	if err != nil {
		t.Fatal(err)
	}
	fixture.providers["fansdb"] = fansdb.ID
	fixture.providerID("stashdb", "z1", "")
	fixture.providerID("stashdb", "z2", "")
	fixture.performer("p-a-x", "Corinne", "fansdb", "x1")
	fixture.performer("p-b-y", "Corinne", "theporndb", "y1")
	fixture.linked("sc-xy", "p-a-x", "p-b-y")
	fixture.scene("sc-z2", false, "stashdb:z2")
	fixture.sql(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) VALUES ('sc-z2','p-a-x',1), ('sc-z2','p-b-y',2)`)
	dry, applied := fixture.dryRunThenApply("cross", 1, func() {})
	if applied.Split != 1 || applied.Merged != 2 || dry.Merged != 2 {
		t.Fatalf("dry run %s\napply   %s; want the X/Y merge and the split person's merge", backfillCounts(dry), backfillCounts(applied))
	}
}

// A name-only pair one batch proposes is still the run's own when a later batch corroborates it,
// in an apply as in its dry run: the apply took each batch's
// time as its own, so a pair an earlier batch proposed was already "waiting" and was left alone,
// where the dry run, one transaction with one time, merged it.
func TestARunDecidesAgainTheNameOnlyPairsItProposedItself(t *testing.T) {
	t.Parallel()
	fixture := newSplitFixture(t)
	fansdb, err := fixture.database.CreateMetadataProvider(fixture.ctx, CreateMetadataProviderParams{LibraryID: defaultLibraryID,
		Key: "fansdb", Name: "fansdb", Version: "1", AllowedFields: []string{"name", "external_alias"}})
	if err != nil {
		t.Fatal(err)
	}
	fixture.providers["fansdb"] = fansdb.ID
	fixture.providerID("stashdb", "z1", "")
	fixture.providerID("stashdb", "z2", "")
	fixture.performer("p-a-fans", "Corinne", "fansdb", "f-1")
	fixture.performer("p-b-tpdb", "Corinne", "theporndb", "t-1")
	// A and B share no scene, so the first batch proposes them on the name alone. A later batch
	// splits the record into a person on a scene with each, who merges with A and gives the
	// survivor a scene with B.
	fixture.scene("sc-a", false, "stashdb:z2")
	fixture.scene("sc-b", false, "stashdb:z2")
	fixture.sql(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) VALUES ('sc-a','p-a-fans',1), ('sc-b','p-b-tpdb',1)`)
	_, applied := fixture.dryRunThenApply("own", 1, func() {})
	if applied.Skipped[PerformerIdentityAwaitingReview] != 0 {
		t.Fatalf("apply %s; the run left a pair it proposed itself waiting", backfillCounts(applied))
	}
}

// An apply remembers, across batches, every performer it checked out of walk order, as its dry run
// does: a merge survivor the walk had passed was forgotten,
// so a performer a later split created, compared with it, counted the pair again in the apply and
// not in the dry run.
func TestAnApplyRemembersEveryPerformerItCheckedOutOfOrder(t *testing.T) {
	t.Parallel()
	fixture := newSplitFixture(t)
	fansdb, err := fixture.database.CreateMetadataProvider(fixture.ctx, CreateMetadataProviderParams{LibraryID: defaultLibraryID,
		Key: "fansdb", Name: "fansdb", Version: "1", AllowedFields: []string{"name", "external_alias"}})
	if err != nil {
		t.Fatal(err)
	}
	fixture.providers["fansdb"] = fansdb.ID
	fixture.providerID("stashdb", "z1", "")
	fixture.providerID("stashdb", "z2", "")
	// The first batch merges A into B (B has more scenes), a survivor after the walk; the second
	// walks B; the third splits the record into a person compared with B.
	fixture.performer("p-a-fans", "Corinne", "fansdb", "f-1")
	fixture.performer("p-b-tpdb", "Corinne", "theporndb", "t-1")
	fixture.linked("sc-ab", "p-a-fans", "p-b-tpdb")
	fixture.linked("sc-b", "p-b-tpdb")
	fixture.dryRunThenApply("ahead", 1, func() {})
}

// An apply interrupted partway keeps the actions of what it did: its merges
// committed one by one while the batch's actions and checkpoint were written at the batch's end, so
// a failure after two merges lost their actions, and the resumed apply, finding them done, no
// longer matched its dry run. Each walked performer now commits with its actions and the
// checkpoint, so the resumed apply's actions are its dry run's.
func TestAnInterruptedApplyKeepsTheActionsOfWhatItDid(t *testing.T) {
	t.Parallel()
	fixture := newSplitFixture(t)
	for _, pair := range [][2]string{{"pa", "Ana Ash"}, {"pb", "Bea Bell"}, {"pc", "Cid Cole"}} {
		fixture.performer(pair[0]+"-1", pair[1], "stashdb", pair[0]+"-stash")
		fixture.performer(pair[0]+"-2", pair[1], "theporndb", pair[0]+"-tpdb")
		fixture.linked("sc-"+pair[0], pair[0]+"-1", pair[0]+"-2")
	}
	dryJob := identityBackfillJob(t, fixture.ctx, fixture.database, defaultLibraryID, "interrupted-dry")
	dry := runIdentityBackfill(t, fixture.ctx, fixture.database, dryJob, defaultLibraryID, false, 50)
	if dry.Merged != 3 {
		t.Fatalf("dry run %s; want three merges", backfillCounts(dry))
	}
	// The third pair's merge fails, as a crash would end it, after the first two committed.
	fixture.sql(`CREATE FUNCTION refuse_third_merge() RETURNS trigger LANGUAGE plpgsql AS
		$$ BEGIN RAISE EXCEPTION 'interrupted'; END $$`)
	fixture.sql(`CREATE TRIGGER refuse_third_merge BEFORE DELETE ON catalog_entities FOR EACH ROW
		WHEN (OLD.id IN ('pc-1', 'pc-2')) EXECUTE FUNCTION refuse_third_merge()`)
	applyJob := identityBackfillJob(t, fixture.ctx, fixture.database, defaultLibraryID, "interrupted-apply")
	if _, err := fixture.database.PerformerIdentityBackfillBatch(fixture.ctx, applyJob, defaultLibraryID, 50); err == nil {
		t.Fatal("the apply went through the failing merge")
	}
	fixture.sql(`DROP TRIGGER refuse_third_merge ON catalog_entities`)
	applied := PerformerIdentityBackfillProgress{}
	for !applied.Done {
		var err error
		if applied, err = fixture.database.PerformerIdentityBackfillBatch(fixture.ctx, applyJob, defaultLibraryID, 50); err != nil {
			t.Fatal(err)
		}
	}
	if dryActions, appliedActions := fixture.backfillActions(dryJob), fixture.backfillActions(applyJob); !slices.Equal(dryActions, appliedActions) {
		t.Fatalf("resumed apply's actions %q; its dry run's %q", appliedActions, dryActions)
	}
	if backfillCounts(dry) != backfillCounts(applied) {
		t.Fatalf("dry run %s\nresumed apply %s", backfillCounts(dry), backfillCounts(applied))
	}
}

// An apply given its dry run stops at the first action that differs, with that performer rolled
// back: a pair added after the dry run is merged by no apply that repeats it.
func TestAnApplyStopsWhereItLeavesItsDryRun(t *testing.T) {
	t.Parallel()
	fixture := newSplitFixture(t)
	fixture.performer("pa-1", "Ana Ash", "stashdb", "pa-stash")
	fixture.performer("pa-2", "Ana Ash", "theporndb", "pa-tpdb")
	fixture.linked("sc-pa", "pa-1", "pa-2")
	dryJob := identityBackfillJob(t, fixture.ctx, fixture.database, defaultLibraryID, "leaves-dry")
	runIdentityBackfill(t, fixture.ctx, fixture.database, dryJob, defaultLibraryID, false, 50)
	fixture.performer("pb-1", "Bea Bell", "stashdb", "pb-stash")
	fixture.performer("pb-2", "Bea Bell", "theporndb", "pb-tpdb")
	fixture.linked("sc-pb", "pb-1", "pb-2")
	applyJob := identityBackfillJob(t, fixture.ctx, fixture.database, defaultLibraryID, "leaves-apply")
	_, err := fixture.database.ApplyPerformerIdentityBackfill(fixture.ctx, PerformerIdentityApplyParams{JobID: applyJob,
		LibraryID: defaultLibraryID, Limit: 50, DryRunJobID: dryJob})
	var diverged *PerformerIdentityApplyDivergedError
	if !errors.As(err, &diverged) || diverged.Seq != 2 || diverged.DryRun != "" || diverged.Apply != "merge pb-1 <- pb-2" {
		t.Fatalf("apply %v; want it stopped at the merge its dry run did not do", err)
	}
	if got := fixture.backfillActions(applyJob); !slices.Equal(got, []string{"merge pa-1 <- pa-2"}) {
		t.Fatalf("committed actions %q; want only the dry run's", got)
	}
	if exists, _ := fixture.database.performerExistsIn(fixture.ctx, nil, "pb-2"); !exists {
		t.Fatal("the diverging merge committed")
	}
}

// An apply reads its dry run's fingerprint again in its first transaction, under the library's
// identity lock, and changes nothing when the library changed since (it was
// checked only when the apply was started).
func TestAnApplyChecksItsDryRunsInputsBeforeItChangesAnything(t *testing.T) {
	t.Parallel()
	fixture := newSplitFixture(t)
	fixture.performer("pa-1", "Ana Ash", "stashdb", "pa-stash")
	fixture.performer("pa-2", "Ana Ash", "theporndb", "pa-tpdb")
	fixture.linked("sc-pa", "pa-1", "pa-2")
	inputs, err := fixture.database.PerformerIdentityInputs(fixture.ctx, defaultLibraryID)
	if err != nil {
		t.Fatal(err)
	}
	dryJob := identityBackfillJob(t, fixture.ctx, fixture.database, defaultLibraryID, "inputs-dry")
	runIdentityBackfill(t, fixture.ctx, fixture.database, dryJob, defaultLibraryID, false, 50)
	fixture.performer("pz-1", "Zed Zane", "stashdb", "pz-stash")
	applyJob := identityBackfillJob(t, fixture.ctx, fixture.database, defaultLibraryID, "inputs-apply")
	_, err = fixture.database.ApplyPerformerIdentityBackfill(fixture.ctx, PerformerIdentityApplyParams{JobID: applyJob,
		LibraryID: defaultLibraryID, Limit: 50, DryRunJobID: dryJob, Inputs: inputs})
	var changed *PerformerIdentityInputsChangedError
	if !errors.As(err, &changed) || !slices.Contains(changed.Changed, "performers") {
		t.Fatalf("apply %v; want it refused for the new performer", err)
	}
	if exists, _ := fixture.database.performerExistsIn(fixture.ctx, nil, "pa-2"); !exists {
		t.Fatal("the apply merged after the library changed")
	}
}
