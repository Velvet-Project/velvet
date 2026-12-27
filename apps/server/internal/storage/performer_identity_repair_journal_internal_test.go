package storage

import (
	"errors"
	"fmt"
	"slices"
	"testing"
)

// repairRunKilled stops an approved apply from its progress hook, as if the process were killed.
type repairRunKilled struct{}

// killedApprovedRepair runs an approved apply that is killed right after its first batch commits,
// before it can report anything, and returns what its progress hook saw.
func killedApprovedRepair(t *testing.T, f *splitFixture, maintenance *PerformerIdentityMaintenance,
	approved PerformerIdentityRepairPreview) []PerformerRepairBatchProgress {
	t.Helper()
	var journal []PerformerRepairBatchProgress
	func() {
		defer func() {
			if recovered := recover(); recovered != (repairRunKilled{}) {
				panic(recovered)
			}
		}()
		_, _ = maintenance.ApplyApprovedRepairWith(f.ctx, defaultLibraryID, []PerformerIdentityRepairPreview{approved},
			PerformerRepairApprovedOptions{Progress: func(batch PerformerRepairBatchProgress) error {
				journal = append(journal, batch)
				if batch.Committed {
					panic(repairRunKilled{})
				}
				return nil
			}})
		t.Fatal("the run was not killed")
	}()
	return journal
}

// correctionEventsInDB are the library's performer identity corrections not undone.
func correctionEventsInDB(t *testing.T, f *splitFixture) []string {
	t.Helper()
	rows, err := f.database.sql.QueryContext(f.ctx, f.database.bind(`SELECT id FROM performer_identity_corrections
		WHERE library_id = ? AND reversed_at = '' ORDER BY id`), defaultLibraryID)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return ids
}

// A run killed right after its first batch of a group of more than 100 actions committed, before
// it wrote any report: the progress hook saw that batch just before its commit and
// again after, with exactly the committed actions and their events, as the library has them. The
// rerun's fresh plan no longer has those actions. Without the journal it can only report them as
// dropped; given the journal, it reports each as already applied, with the events the journal
// records, and applies the rest.
func TestApprovedRepairJournalsACommittedBatchAndTheRerunReportsItAsAlreadyApplied(t *testing.T) {
	t.Parallel()
	const extra = performerRepairBatch + 5
	f, maintenance, _ := maintenanceFixture(t, func(f *splitFixture) {
		twoRepairPairs(f)
		for i := range extra {
			staleCreditScene(f, f.entity, "", fmt.Sprintf("big-stale-%03d", i))
		}
	})
	approved, err := maintenance.PreviewRepair(f.ctx, defaultLibraryID)
	if err != nil || len(approved.Actions) != extra+4 {
		t.Fatalf("preview has %d actions, %v", len(approved.Actions), err)
	}
	byKey := map[string]PerformerRepairAction{}
	for _, action := range approved.Actions {
		key, err := performerRepairKey(action)
		if err != nil {
			t.Fatal(err)
		}
		byKey[key] = action
	}

	journal := killedApprovedRepair(t, f, maintenance, approved)
	if len(journal) != 2 || journal[0].Committed || !journal[1].Committed {
		t.Fatalf("progress = %+v", journal)
	}
	committing, committed := journal[0], journal[1]
	if len(committed.Actions) != performerRepairBatch || !slices.EqualFunc(committing.Actions, committed.Actions,
		func(a, b PerformerRepairApprovedItem) bool {
			return a.Key == b.Key && slices.Equal(a.EventIDs, b.EventIDs)
		}) {
		t.Fatalf("committing %d actions, committed %d", len(committing.Actions), len(committed.Actions))
	}
	// Exactly the journaled actions are in the library, with exactly the journaled events.
	journaled := map[string][]string{}
	var events []string
	for _, item := range committed.Actions {
		if len(item.EventIDs) != 1 || item.Approved != approved.Digest {
			t.Fatalf("journaled %+v", item)
		}
		journaled[item.Key] = item.EventIDs
		events = append(events, item.EventIDs...)
	}
	for key, action := range byKey {
		if _, ok := journaled[key]; ok != repairActionInDB(t, f, action) {
			t.Errorf("journaled %v, in the library %v: %s", ok, !ok, key)
		}
	}
	slices.Sort(events)
	if inDB := correctionEventsInDB(t, f); !slices.Equal(inDB, events) {
		t.Fatalf("the library has corrections %v, the journal events %v", inDB, events)
	}

	// The rerun without the journal: the committed actions are dropped, with nothing to say they
	// were applied.
	fresh, err := maintenance.PreviewRepair(f.ctx, defaultLibraryID)
	if err != nil || len(fresh.Actions) != len(approved.Actions)-performerRepairBatch {
		t.Fatalf("the fresh plan has %d actions, %v", len(fresh.Actions), err)
	}
	selection, err := SelectApprovedPerformerRepairActions(fresh, []PerformerIdentityRepairPreview{approved})
	if err != nil {
		t.Fatal(err)
	}
	blind := selection.result(fresh, nil)
	if len(blind.Dropped) != performerRepairBatch || len(blind.AlreadyApplied) != 0 {
		t.Fatalf("without the journal: %+v", blind.Counts)
	}
	for _, item := range blind.Dropped {
		if _, ok := journaled[item.Key]; !ok || item.Reason != "" || len(item.EventIDs) != 0 {
			t.Errorf("dropped %+v", item)
		}
	}

	// The rerun with the journal.
	earlier := make([]PerformerRepairApprovedItem, 0, len(committed.Actions))
	for _, item := range committed.Actions {
		item.Reason, item.Journal = PerformerRepairAlreadyApplied, "approved-repair-progress.jsonl"
		earlier = append(earlier, item)
	}
	result, err := maintenance.ApplyApprovedRepairWith(f.ctx, defaultLibraryID, []PerformerIdentityRepairPreview{approved},
		PerformerRepairApprovedOptions{Earlier: earlier})
	if err != nil {
		t.Fatal(err)
	}
	if result.Counts.AlreadyApplied != performerRepairBatch || len(result.Dropped) != 0 || result.Counts.Dropped != 0 ||
		result.Counts.Applied != len(fresh.Actions) || result.Counts.HeldBack != 0 {
		t.Fatalf("rerun counts = %+v", result.Counts)
	}
	for _, item := range result.AlreadyApplied {
		if !slices.Equal(item.EventIDs, journaled[item.Key]) || item.Reason != PerformerRepairAlreadyApplied ||
			item.Journal != "approved-repair-progress.jsonl" || item.Approved != approved.Digest {
			t.Errorf("already applied %+v", item)
		}
	}
	for key, action := range byKey {
		if !repairActionInDB(t, f, action) {
			t.Errorf("not in the library after the rerun: %s", key)
		}
	}
}

// A batch the journal saw about to commit but not committed is reported, when the fresh plan no
// longer has its actions, as dropped with the reason commit_unrecorded and its events: never as
// applied. A committed record of the same action wins.
func TestApprovedRepairReportsAnUnrecordedCommitAsDroppedWithItsEvents(t *testing.T) {
	t.Parallel()
	stale := func(source string) PerformerRepairAction {
		return PerformerRepairAction{Kind: "stale_credit", Correction: &PerformerIdentityCorrection{SourceID: source, DestinationID: source + "-b",
			Agreeing: []performerRehomeScene{{SceneID: "scene-" + source}}}}
	}
	approved := constructedRepairPreview(stale("a"), stale("b"), stale("c"))
	fresh := constructedRepairPreview(stale("c"))
	selection, err := SelectApprovedPerformerRepairActions(fresh, []PerformerIdentityRepairPreview{approved})
	if err != nil {
		t.Fatal(err)
	}
	keys := repairKeys(t, approved.Actions)
	selection.earlier = performerRepairEarlierByKey([]PerformerRepairApprovedItem{
		{Key: keys[0], Reason: PerformerRepairCommitUnrecorded, EventIDs: []string{"e-a"}, Journal: "j-2"},
		{Key: keys[1], Reason: PerformerRepairAlreadyApplied, EventIDs: []string{"e-b"}, Journal: "j-1"},
		// A later run's unrecorded commit of an action an earlier run committed does not hide that.
		{Key: keys[1], Reason: PerformerRepairCommitUnrecorded, EventIDs: []string{"e-b2"}, Journal: "j-2"},
	})
	result := selection.result(fresh, nil)
	if len(result.Dropped) != 1 || result.Dropped[0].Reason != PerformerRepairCommitUnrecorded ||
		!slices.Equal(result.Dropped[0].EventIDs, []string{"e-a"}) || result.Dropped[0].Journal != "j-2" {
		t.Fatalf("dropped = %+v", result.Dropped)
	}
	if len(result.AlreadyApplied) != 1 || !slices.Equal(result.AlreadyApplied[0].EventIDs, []string{"e-b"}) ||
		result.Counts.AlreadyApplied != 1 || result.Counts.Dropped != 1 {
		t.Fatalf("already applied = %+v, counts %+v", result.AlreadyApplied, result.Counts)
	}
	// A record of an action the fresh plan still has changes nothing: it is planned, so not applied.
	if len(result.HeldBack)+len(result.Applied) != 1 {
		t.Fatalf("result = %+v", result)
	}
}

// A progress record that fails just before a batch commits rolls the batch back: nothing is in the
// library, and nothing is reported as applied.
func TestApprovedRepairStopsWhenItCannotRecordABatchBeforeItsCommit(t *testing.T) {
	t.Parallel()
	f, maintenance, _ := maintenanceFixture(t, twoRepairPairs)
	approved, err := maintenance.PreviewRepair(f.ctx, defaultLibraryID)
	if err != nil || len(approved.Actions) != 4 {
		t.Fatalf("preview = %+v, %v", approved, err)
	}
	full := errors.New("disk full")
	result, err := maintenance.ApplyApprovedRepairWith(f.ctx, defaultLibraryID, []PerformerIdentityRepairPreview{approved},
		PerformerRepairApprovedOptions{Progress: func(batch PerformerRepairBatchProgress) error {
			if !batch.Committed {
				return full
			}
			return nil
		}})
	if !errors.Is(err, full) || result.Counts.Applied != 0 || result.Counts.HeldBack != 4 || len(result.EventIDs) != 0 {
		t.Fatalf("apply = %+v, %v", result.Counts, err)
	}
	for _, action := range approved.Actions {
		if repairActionInDB(t, f, action) {
			t.Errorf("in the library: %+v", action)
		}
	}
	if events := correctionEventsInDB(t, f); len(events) != 0 {
		t.Fatalf("corrections %v", events)
	}
}
