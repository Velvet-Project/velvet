package storage

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

// maintenanceFixture is a split fixture whose data is set up, after which the tool alone is
// connected: the setup's pool is closed, and the fixture writes through the tool's.
func maintenanceFixture(t *testing.T, setup func(*splitFixture)) (*splitFixture, *PerformerIdentityMaintenance, string) {
	t.Helper()
	dsn := emptyTestDSN(t)
	fixture := newSplitFixtureAt(t, dsn)
	setup(fixture)
	version, err := fixture.database.ServerVersionNum(fixture.ctx)
	if err != nil {
		t.Fatal(err)
	}
	_ = fixture.database.Close()
	toolDSN, err := PerformerIdentityMaintenanceDSN(dsn, version, false)
	if err != nil {
		t.Fatal(err)
	}
	if fixture.database, err = Open(fixture.ctx, Config{DSN: toolDSN}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fixture.database.Close() })
	var maintenance *PerformerIdentityMaintenance
	// The closed pool's sessions end a moment after it closes.
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if maintenance, err = fixture.database.BeginPerformerIdentityMaintenance(fixture.ctx); err == nil || time.Now().After(deadline) {
			break
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = maintenance.Close() })
	return fixture, maintenance, dsn
}

func threePairs(fixture *splitFixture) {
	for _, pair := range [][2]string{{"pa", "Ana Ash"}, {"pb", "Bea Bell"}, {"pc", "Cid Cole"}} {
		fixture.performer(pair[0]+"-1", pair[1], "stashdb", pair[0]+"-stash")
		fixture.performer(pair[0]+"-2", pair[1], "theporndb", pair[0]+"-tpdb")
		fixture.linked("sc-"+pair[0], pair[0]+"-1", pair[0]+"-2")
	}
}

// The maintenance tool runs while it alone is connected: it refuses to start
// while another client (Core) is, and a second tool cannot start while one runs. A dry run and
// then its apply run as jobs of their own, and the apply does what the dry run said.
func TestTheMaintenanceToolRunsADryRunThenItsApplyAlone(t *testing.T) {
	fixture, maintenance, dsn := maintenanceFixture(t, threePairs)
	if _, err := fixture.database.BeginPerformerIdentityMaintenance(fixture.ctx); !errors.Is(err, ErrPerformerIdentityMaintenanceHeld) {
		t.Fatalf("a second tool started: %v", err)
	}
	core, err := Open(fixture.ctx, Config{DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	if err := core.sql.PingContext(fixture.ctx); err != nil {
		t.Fatal(err)
	}
	var others *PerformerIdentityOtherSessionsError
	if _, _, err := maintenance.DryRun(fixture.ctx, defaultLibraryID, nil); !errors.As(err, &others) {
		t.Fatalf("a dry run started beside another client: %v", err)
	}
	_ = core.Close()
	waitAlone(t, fixture, maintenance)
	dryJob, dry, err := maintenance.DryRun(fixture.ctx, defaultLibraryID, nil)
	if err != nil || dryJob.Status != JobSucceeded || dry.Merged != 3 || dry.Inputs == "" {
		t.Fatalf("dry run %+v %+v %v", dryJob, dry, err)
	}
	applyJob, applied, err := maintenance.Apply(fixture.ctx, defaultLibraryID, dryJob.ID, nil)
	if err != nil || applyJob.Status != JobSucceeded || applied.Merged != 3 || applied.DryRunJobID != dryJob.ID {
		t.Fatalf("apply %+v %+v %v", applyJob, applied, err)
	}
	if !slices.Equal(fixture.backfillActions(dryJob.ID), fixture.backfillActions(applyJob.ID)) {
		t.Fatalf("actions differ: %q, %q", fixture.backfillActions(dryJob.ID), fixture.backfillActions(applyJob.ID))
	}
}

// An apply interrupted partway stays claimable, and resuming it goes on after its last committed
// performer to the dry run's end.
func TestTheMaintenanceToolResumesAnInterruptedApply(t *testing.T) {
	fixture, maintenance, _ := maintenanceFixture(t, threePairs)
	dryJob, _, err := maintenance.DryRun(fixture.ctx, defaultLibraryID, nil)
	if err != nil {
		t.Fatal(err)
	}
	fixture.sql(`CREATE FUNCTION refuse_third_merge() RETURNS trigger LANGUAGE plpgsql AS
		$$ BEGIN RAISE EXCEPTION 'interrupted'; END $$`)
	fixture.sql(`CREATE TRIGGER refuse_third_merge BEFORE DELETE ON catalog_entities FOR EACH ROW
		WHEN (OLD.id IN ('pc-1', 'pc-2')) EXECUTE FUNCTION refuse_third_merge()`)
	interrupted, _, err := maintenance.Apply(fixture.ctx, defaultLibraryID, dryJob.ID, nil)
	if err == nil {
		t.Fatal("the apply went through the failing merge")
	}
	if current, _ := fixture.database.GetJob(fixture.ctx, defaultLibraryID, interrupted.ID); current.Status != JobRunning {
		t.Fatalf("the interrupted apply is %s; want it left to resume", current.Status)
	}
	fixture.sql(`DROP TRIGGER refuse_third_merge ON catalog_entities`)
	// As if the interrupted tool's lease had ended.
	fixture.sql(`UPDATE operational_jobs SET lease_expires_at = ? WHERE id = ?`, formatTime(time.Now().UTC().Add(-time.Minute)), interrupted.ID)
	resumed, applied, err := maintenance.ResumeApply(fixture.ctx, defaultLibraryID, interrupted.ID, nil)
	if err != nil || resumed.Status != JobSucceeded || applied.Merged != 3 {
		t.Fatalf("resumed %+v %+v %v", resumed, applied, err)
	}
	if !slices.Equal(fixture.backfillActions(dryJob.ID), fixture.backfillActions(interrupted.ID)) {
		t.Fatalf("actions differ: %q, %q", fixture.backfillActions(dryJob.ID), fixture.backfillActions(interrupted.ID))
	}
}

// An apply that leaves its dry run fails, and is not resumed.
func TestTheMaintenanceToolFailsAnApplyThatLeavesItsDryRun(t *testing.T) {
	fixture, maintenance, _ := maintenanceFixture(t, threePairs)
	dryJob, _, err := maintenance.DryRun(fixture.ctx, defaultLibraryID, nil)
	if err != nil {
		t.Fatal(err)
	}
	fixture.performer("pd-1", "Dee Dunn", "stashdb", "pd-stash")
	applyJob, _, err := maintenance.Apply(fixture.ctx, defaultLibraryID, dryJob.ID, nil)
	var changed *PerformerIdentityInputsChangedError
	if !errors.As(err, &changed) {
		t.Fatalf("apply %v; want it refused for the changed library", err)
	}
	if current, _ := fixture.database.GetJob(fixture.ctx, defaultLibraryID, applyJob.ID); current.Status != JobFailed ||
		current.Error.Code != "performer_identity_inputs_changed" {
		t.Fatalf("apply job %+v", current)
	}
	if exists, _ := fixture.database.performerExistsIn(fixture.ctx, nil, "pa-2"); !exists {
		t.Fatal("the apply merged after the library changed")
	}
}

func waitAlone(t *testing.T, fixture *splitFixture, maintenance *PerformerIdentityMaintenance) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		err := maintenance.Alone(fixture.ctx)
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal(err)
		}
	}
}

// A resume reads no fingerprint (the apply's own commits changed it), so Core must stay stopped
// from the dry run to the apply's end. One that ran while the apply was interrupted is caught:
// by an identity input written after the last checkpoint, or by the apply's job
// queued again, as Core's recovery does. The apply fails instead of resuming, and a new dry run is
// the way on.
func TestTheMaintenanceToolRefusesToResumeAfterCoreRan(t *testing.T) {
	for _, item := range []struct {
		name string
		core func(fixture *splitFixture, jobID string)
	}{
		{"a performer written", func(fixture *splitFixture, _ string) {
			fixture.sql(`UPDATE catalog_entities SET updated_at = ? WHERE id = 'pc-1'`, formatTime(time.Now().UTC().Add(time.Second)))
		}},
		{"the job queued again", func(fixture *splitFixture, jobID string) {
			fixture.sql(`UPDATE operational_jobs SET status = 'queued', lease_owner = '', lease_expires_at = NULL WHERE id = ?`, jobID)
		}},
	} {
		t.Run(item.name, func(t *testing.T) {
			fixture, maintenance, _ := maintenanceFixture(t, threePairs)
			dryJob, _, err := maintenance.DryRun(fixture.ctx, defaultLibraryID, nil)
			if err != nil {
				t.Fatal(err)
			}
			fixture.sql(`CREATE FUNCTION refuse_third_merge() RETURNS trigger LANGUAGE plpgsql AS
				$$ BEGIN RAISE EXCEPTION 'interrupted'; END $$`)
			fixture.sql(`CREATE TRIGGER refuse_third_merge BEFORE DELETE ON catalog_entities FOR EACH ROW
				WHEN (OLD.id IN ('pc-1', 'pc-2')) EXECUTE FUNCTION refuse_third_merge()`)
			interrupted, _, err := maintenance.Apply(fixture.ctx, defaultLibraryID, dryJob.ID, nil)
			if err == nil {
				t.Fatal("the apply went through the failing merge")
			}
			fixture.sql(`DROP TRIGGER refuse_third_merge ON catalog_entities`)
			fixture.sql(`UPDATE operational_jobs SET lease_expires_at = ? WHERE id = ?`, formatTime(time.Now().UTC().Add(-time.Minute)), interrupted.ID)
			item.core(fixture, interrupted.ID)
			_, _, err = maintenance.ResumeApply(fixture.ctx, defaultLibraryID, interrupted.ID, nil)
			var ran *PerformerIdentityCoreRanError
			if !errors.As(err, &ran) {
				t.Fatalf("resume %v; want it refused", err)
			}
			if current, _ := fixture.database.GetJob(fixture.ctx, defaultLibraryID, interrupted.ID); current.Status != JobFailed ||
				current.Error.Code != "performer_identity_core_ran" {
				t.Fatalf("apply job %+v; want it failed", current)
			}
			if exists, _ := fixture.database.performerExistsIn(fixture.ctx, nil, "pc-2"); !exists {
				t.Fatal("the refused resume merged")
			}
		})
	}
}

// The tool's session settings reach the server from a keyword/value DSN, the form deploy/compose/compose.yaml
// gives Core ("host=postgres port=5432 ..."), as from a URL.
func TestTheMaintenanceSettingsApplyToAKeywordDSN(t *testing.T) {
	t.Parallel()
	parsed, err := url.Parse(emptyTestDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	password, _ := parsed.User.Password()
	keyword := fmt.Sprintf("host=%s port=%s user=%s password=%s dbname=%s sslmode=disable", parsed.Hostname(), parsed.Port(),
		parsed.User.Username(), password, strings.TrimPrefix(parsed.Path, "/"))
	probe, err := Open(context.Background(), Config{DSN: keyword})
	if err != nil {
		t.Fatal(err)
	}
	version, err := probe.ServerVersionNum(context.Background())
	_ = probe.Close()
	if err != nil {
		t.Fatal(err)
	}
	dsn, err := PerformerIdentityMaintenanceDSN(keyword, version, false)
	if err != nil {
		t.Fatal(err)
	}
	database, err := Open(context.Background(), Config{DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	want := map[string]string{"application_name": PerformerIdentityMaintenanceApplication, "lock_timeout": "30s",
		"statement_timeout": "15min", "idle_in_transaction_session_timeout": "0"}
	if version >= 170000 {
		want["transaction_timeout"] = "0"
	}
	for name, value := range want {
		var got string
		if err := database.sql.QueryRow(`SELECT current_setting($1)`, name).Scan(&got); err != nil || got != value {
			t.Errorf("%s = %q (%v), want %q", name, got, err, value)
		}
	}
}
