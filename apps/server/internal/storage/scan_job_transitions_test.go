package storage_test

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// These tests pin the OperationalJob transitions that scans and inspection
// reconciliation drive: the shared library-scan job that mirrors a ScanJob
// through start, progress, cancellation and its terminal status, and the
// cancellation of seek-asset jobs whose source media changed. They run against
// the production storage boundary and observe only durable
// job, event and scan rows.

type scanTransitionFixture struct {
	ctx       context.Context
	database  *storage.Database
	raw       *sql.DB
	libraryID string
	sourceID  string
}

func withScanTransitionDatabase(t *testing.T, run func(t *testing.T, fixture scanTransitionFixture)) {
	t.Helper()
	run(t, newScanTransitionFixture(t))
}

func newScanTransitionFixture(t *testing.T) scanTransitionFixture {
	t.Helper()
	ctx := t.Context()
	dsn := storagetest.DSN(t)
	database, err := storage.Open(ctx, storage.Config{DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	raw, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Scan transitions"})
	if err != nil {
		t.Fatal(err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID,
		Name: "Media", Kind: storage.LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	return scanTransitionFixture{ctx: ctx, database: database, raw: raw, libraryID: library.ID,
		sourceID: source.ID}
}

func (fixture scanTransitionFixture) bind(query string) string {
	for index := 1; strings.Contains(query, "?"); index++ {
		query = strings.Replace(query, "?", "$"+strconv.Itoa(index), 1)
	}
	return query
}

func (fixture scanTransitionFixture) rawExec(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := fixture.raw.ExecContext(fixture.ctx, fixture.bind(query), args...); err != nil {
		t.Fatalf("raw statement %q: %v", query, err)
	}
}

func (fixture scanTransitionFixture) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var value int
	if err := fixture.raw.QueryRowContext(fixture.ctx, fixture.bind(query), args...).Scan(&value); err != nil {
		t.Fatalf("count %q: %v", query, err)
	}
	return value
}

func (fixture scanTransitionFixture) job(t *testing.T, id string) storage.Job {
	t.Helper()
	job, err := fixture.database.GetJob(fixture.ctx, fixture.libraryID, id)
	if err != nil {
		t.Fatalf("get job %s: %v", id, err)
	}
	return job
}

func (fixture scanTransitionFixture) scan(t *testing.T, id string) storage.ScanJob {
	t.Helper()
	scan, err := fixture.database.GetScanJob(fixture.ctx, fixture.libraryID, id)
	if err != nil {
		t.Fatalf("get scan %s: %v", id, err)
	}
	return scan
}

func (fixture scanTransitionFixture) events(t *testing.T, jobID string) []storage.JobEvent {
	t.Helper()
	events, err := fixture.database.ListJobEvents(fixture.ctx, fixture.libraryID, jobID, 0, 100)
	if err != nil {
		t.Fatalf("list events %s: %v", jobID, err)
	}
	return events
}

func (fixture scanTransitionFixture) startScan(t *testing.T) storage.ScanJob {
	t.Helper()
	scan, created, err := fixture.database.StartScanJob(fixture.ctx, fixture.libraryID)
	if err != nil || !created {
		t.Fatalf("start scan: %#v %v %v", scan, created, err)
	}
	return scan
}

// countJobWrites installs a trigger that records every operational_jobs row
// update, so a test can bound the SQL each transition issues.
func (fixture scanTransitionFixture) countJobWrites(t *testing.T) func() int {
	t.Helper()
	fixture.rawExec(t, `CREATE TABLE test_job_writes (job_id TEXT NOT NULL)`)
	fixture.rawExec(t, `CREATE FUNCTION test_count_job_write() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN INSERT INTO test_job_writes (job_id) VALUES (NEW.id); RETURN NEW; END $$`)
	fixture.rawExec(t, `CREATE TRIGGER test_count_job_write AFTER UPDATE ON operational_jobs
		FOR EACH ROW EXECUTE FUNCTION test_count_job_write()`)
	return func() int { return fixture.count(t, `SELECT COUNT(*) FROM test_job_writes`) }
}

// failInserts installs a trigger that aborts any insert into table matching
// condition, so a transaction fails after its job write but before commit.
func (fixture scanTransitionFixture) failInserts(t *testing.T, table, condition string) {
	t.Helper()
	name := "test_fail_insert_" + strconv.FormatInt(time.Now().UnixNano(), 10)
	fixture.rawExec(t, `CREATE FUNCTION `+name+`() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'injected insert failure'; END $$`)
	fixture.rawExec(t, `CREATE TRIGGER `+name+` BEFORE INSERT ON `+table+` FOR EACH ROW
		WHEN (`+condition+`) EXECUTE FUNCTION `+name+`()`)
	t.Cleanup(func() {
		_, _ = fixture.raw.ExecContext(context.Background(), `DROP TRIGGER IF EXISTS `+name+` ON `+table)
		_, _ = fixture.raw.ExecContext(context.Background(), `DROP FUNCTION IF EXISTS `+name+`()`)
	})
}

// requireMirroredScan checks that the shared job tells the same story as the
// ScanJob it mirrors.
func requireMirroredScan(t *testing.T, label string, scan storage.ScanJob, job storage.Job) {
	t.Helper()
	want := map[storage.ScanJobStatus]storage.JobStatus{storage.ScanJobQueued: storage.JobQueued,
		storage.ScanJobRunning: storage.JobRunning, storage.ScanJobCancelling: storage.JobCancelling,
		storage.ScanJobCompleted: storage.JobSucceeded, storage.ScanJobFailed: storage.JobFailed,
		storage.ScanJobCancelled: storage.JobCancelled}[scan.Status]
	if job.Type != storage.JobTypeLibraryScan || job.Status != want || job.LeaseOwner != "" || job.LeaseExpiresAt != nil {
		t.Fatalf("%s: shared job %#v does not mirror scan %#v", label, job, scan)
	}
	if (job.CompletedAt == nil) != (scan.CompletedAt == nil) {
		t.Fatalf("%s: shared completion %v, scan completion %v", label, job.CompletedAt, scan.CompletedAt)
	}
}

const (
	scanProgressDetail = `{"bytesHashed":900,"changedFiles":1,"failedFiles":0,"hashedFiles":3,"newFiles":2,"unchangedFiles":1}`
	scanTerminalDetail = `{"bytesHashed":900,"failedFiles":0,"hashedFiles":3,"missingFiles":0,"observedFiles":4,"unchangedFiles":1}`
)

var scanTransitionCounters = storage.ScanCounters{ObservedFiles: 4, HashedFiles: 3, UnchangedFiles: 1,
	NewFiles: 2, ChangedFiles: 1, BytesHashed: 900}

func TestScanJobTransitionsMirrorACompletedScan(t *testing.T) {
	t.Parallel()
	withScanTransitionDatabase(t, func(t *testing.T, fixture scanTransitionFixture) {
		writes := fixture.countJobWrites(t)
		scan := fixture.startScan(t)
		queued := fixture.job(t, scan.ID)
		if queued.Status != storage.JobQueued || queued.Attempt != 0 || queued.MaxAttempts != 1 ||
			queued.StartedAt != nil || queued.Progress != (storage.JobProgress{Unit: "files"}) {
			t.Fatalf("queued shared scan: %#v", queued)
		}
		requireMirroredScan(t, "queued", fixture.scan(t, scan.ID), queued)
		before := writes()

		if err := fixture.database.MarkScanJobRunning(fixture.ctx, scan.ID); err != nil {
			t.Fatal(err)
		}
		running := fixture.job(t, scan.ID)
		if running.Attempt != 1 || running.StartedAt == nil || running.Progress != (storage.JobProgress{Unit: "files"}) {
			t.Fatalf("running shared scan: %#v", running)
		}
		requireMirroredScan(t, "running", fixture.scan(t, scan.ID), running)
		if got := writes() - before; got != 2 {
			t.Fatalf("scan start wrote the job %d times, want 2", got)
		}

		before = writes()
		if err := fixture.database.UpdateScanJobProgress(fixture.ctx, scan.ID, scanTransitionCounters); err != nil {
			t.Fatal(err)
		}
		progressed := fixture.job(t, scan.ID)
		if progressed.Progress != (storage.JobProgress{Current: 4, Unit: "files"}) || progressed.Attempt != 1 ||
			!progressed.StartedAt.Equal(*running.StartedAt) || progressed.UpdatedUnixNano <= running.UpdatedUnixNano {
			t.Fatalf("progressed shared scan: %#v", progressed)
		}
		requireMirroredScan(t, "progress", fixture.scan(t, scan.ID), progressed)
		if got := writes() - before; got != 2 {
			t.Fatalf("scan progress wrote the job %d times, want 2", got)
		}

		before = writes()
		if _, err := fixture.database.CompleteScanJob(fixture.ctx, scan.ID, fixture.libraryID,
			[]string{fixture.sourceID}, scanTransitionCounters); err != nil {
			t.Fatal(err)
		}
		finished := fixture.job(t, scan.ID)
		if finished.Error != (storage.JobError{}) || finished.CompletedAt == nil ||
			finished.Progress != (storage.JobProgress{Current: 4, Unit: "files"}) {
			t.Fatalf("completed shared scan: %#v", finished)
		}
		requireMirroredScan(t, "completed", fixture.scan(t, scan.ID), finished)
		if got := writes() - before; got != 2 {
			t.Fatalf("scan completion wrote the job %d times, want 2", got)
		}
		requireEvents(t, "completed scan", fixture.events(t, scan.ID),
			wantEvent{"queued", storage.JobQueued, `{}`}, wantEvent{"started", storage.JobRunning, `{}`},
			wantEvent{"progress", storage.JobRunning, scanProgressDetail},
			wantEvent{"succeeded", storage.JobSucceeded, scanTerminalDetail})
		events := fixture.events(t, scan.ID)
		if events[2].Progress != (storage.JobProgress{Current: 4, Unit: "files"}) ||
			events[3].Progress != (storage.JobProgress{Current: 4, Unit: "files"}) {
			t.Fatalf("scan event progress: %s", describeEvents(events))
		}
	})
}

func TestScanJobTransitionsMirrorCancellation(t *testing.T) {
	t.Parallel()
	withScanTransitionDatabase(t, func(t *testing.T, fixture scanTransitionFixture) {
		t.Run("running", func(t *testing.T) {
			scan := fixture.startScan(t)
			if err := fixture.database.MarkScanJobRunning(fixture.ctx, scan.ID); err != nil {
				t.Fatal(err)
			}
			if err := fixture.database.UpdateScanJobProgress(fixture.ctx, scan.ID, scanTransitionCounters); err != nil {
				t.Fatal(err)
			}
			cancelling, err := fixture.database.RequestScanCancellation(fixture.ctx, fixture.libraryID, scan.ID)
			if err != nil || cancelling.Status != storage.ScanJobCancelling {
				t.Fatalf("request scan cancellation: %#v %v", cancelling, err)
			}
			shared := fixture.job(t, scan.ID)
			// The shared job keeps its progress and records when
			// cancellation was requested, as any other job does.
			if shared.Progress != (storage.JobProgress{Current: 4, Unit: "files"}) || shared.CancellationRequestedAt == nil ||
				!shared.CancellationRequestedAt.Equal(shared.UpdatedAt) {
				t.Fatalf("canceling shared scan: %#v", shared)
			}
			requireMirroredScan(t, "cancelling", cancelling, shared)
			if again, err := fixture.database.RequestScanCancellation(fixture.ctx, fixture.libraryID, scan.ID); err != nil ||
				again.Status != storage.ScanJobCancelling {
				t.Fatalf("repeat scan cancellation: %#v %v", again, err)
			}
			if err := fixture.database.FinishScanJob(fixture.ctx, scan.ID, storage.ScanJobCancelled,
				scanTransitionCounters, ""); err != nil {
				t.Fatal(err)
			}
			cancelled := fixture.job(t, scan.ID)
			if cancelled.Error != (storage.JobError{}) || cancelled.CompletedAt == nil ||
				cancelled.CancellationRequestedAt == nil || !cancelled.CancellationRequestedAt.Equal(*shared.CancellationRequestedAt) {
				t.Fatalf("canceled shared scan: %#v", cancelled)
			}
			requireMirroredScan(t, "cancelled", fixture.scan(t, scan.ID), cancelled)
			requireEvents(t, "canceled scan", fixture.events(t, scan.ID),
				wantEvent{"queued", storage.JobQueued, `{}`}, wantEvent{"started", storage.JobRunning, `{}`},
				wantEvent{"progress", storage.JobRunning, scanProgressDetail},
				wantEvent{"cancellation_requested", storage.JobCancelling, `{}`},
				wantEvent{"cancelled", storage.JobCancelled, scanTerminalDetail})
			if again, err := fixture.database.RequestScanCancellation(fixture.ctx, fixture.libraryID, scan.ID); err != nil ||
				again.Status != storage.ScanJobCancelled {
				t.Fatalf("cancel a finished scan: %#v %v", again, err)
			}
			if events := fixture.events(t, scan.ID); len(events) != 5 {
				t.Fatalf("canceling a finished scan appended events: %s", describeEvents(events))
			}
		})
		t.Run("queued", func(t *testing.T) {
			scan := fixture.startScan(t)
			if _, err := fixture.database.RequestScanCancellation(fixture.ctx, fixture.libraryID, scan.ID); err != nil {
				t.Fatal(err)
			}
			shared := fixture.job(t, scan.ID)
			if shared.Attempt != 0 || shared.StartedAt != nil || shared.CancellationRequestedAt == nil {
				t.Fatalf("canceling queued shared scan: %#v", shared)
			}
			requireMirroredScan(t, "queued canceling", fixture.scan(t, scan.ID), shared)
			if err := fixture.database.FinishScanJob(fixture.ctx, scan.ID, storage.ScanJobCancelled,
				storage.ScanCounters{}, ""); err != nil {
				t.Fatal(err)
			}
			requireMirroredScan(t, "queued canceled", fixture.scan(t, scan.ID), fixture.job(t, scan.ID))
			requireEvents(t, "queued canceled scan", fixture.events(t, scan.ID),
				wantEvent{"queued", storage.JobQueued, `{}`},
				wantEvent{"cancellation_requested", storage.JobCancelling, `{}`},
				wantEvent{"cancelled", storage.JobCancelled, ""})
		})
		t.Run("progress after the request", func(t *testing.T) {
			// A batch already in flight publishes its progress after the
			// request. The shared job records the progress but stays
			// canceling with the ScanJob; it never moves back to running.
			scan := fixture.startScan(t)
			if err := fixture.database.MarkScanJobRunning(fixture.ctx, scan.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := fixture.database.RequestScanCancellation(fixture.ctx, fixture.libraryID, scan.ID); err != nil {
				t.Fatal(err)
			}
			requested := fixture.job(t, scan.ID).CancellationRequestedAt
			if err := fixture.database.UpdateScanJobProgress(fixture.ctx, scan.ID, scanTransitionCounters); err != nil {
				t.Fatal(err)
			}
			shared := fixture.job(t, scan.ID)
			if shared.Status != storage.JobCancelling || shared.Progress != (storage.JobProgress{Current: 4, Unit: "files"}) ||
				requested == nil || shared.CancellationRequestedAt == nil || !shared.CancellationRequestedAt.Equal(*requested) {
				t.Fatalf("progress after cancellation request: %#v", shared)
			}
			requireMirroredScan(t, "late progress canceling", fixture.scan(t, scan.ID), shared)
			if err := fixture.database.FinishScanJob(fixture.ctx, scan.ID, storage.ScanJobCancelled,
				scanTransitionCounters, ""); err != nil {
				t.Fatal(err)
			}
			requireMirroredScan(t, "late progress canceled", fixture.scan(t, scan.ID), fixture.job(t, scan.ID))
			requireEvents(t, "late progress", fixture.events(t, scan.ID),
				wantEvent{"queued", storage.JobQueued, `{}`}, wantEvent{"started", storage.JobRunning, `{}`},
				wantEvent{"cancellation_requested", storage.JobCancelling, `{}`},
				wantEvent{"progress", storage.JobCancelling, scanProgressDetail},
				wantEvent{"cancelled", storage.JobCancelled, scanTerminalDetail})
		})
	})
}

// A library scan's shared job is canceled through the ScanJob that owns it.
// The general job cancellation refuses it rather than canceling the shared
// job alone, which the scan's next step would silently overwrite.
func TestGeneralJobCancellationRefusesASharedScanJob(t *testing.T) {
	t.Parallel()
	withScanTransitionDatabase(t, func(t *testing.T, fixture scanTransitionFixture) {
		for _, start := range []bool{false, true} {
			scan := fixture.startScan(t)
			if start {
				if err := fixture.database.MarkScanJobRunning(fixture.ctx, scan.ID); err != nil {
					t.Fatal(err)
				}
			}
			before := fixture.job(t, scan.ID)
			if _, err := fixture.database.RequestJobCancellation(fixture.ctx, fixture.libraryID, scan.ID); !errors.Is(err,
				storage.ErrJobConflict) {
				t.Fatalf("general cancellation of a shared scan job (started %v): %v", start, err)
			}
			after := fixture.job(t, scan.ID)
			if after.Status != before.Status || after.UpdatedUnixNano != before.UpdatedUnixNano ||
				after.CancellationRequestedAt != nil {
				t.Fatalf("refused cancellation changed the shared job: %#v", after)
			}
			requireMirroredScan(t, "refused cancellation", fixture.scan(t, scan.ID), after)
			if err := fixture.database.FinishScanJob(fixture.ctx, scan.ID, storage.ScanJobCancelled,
				storage.ScanCounters{}, ""); err != nil {
				t.Fatal(err)
			}
		}
	})
}

func TestScanJobTransitionsMirrorFailureAndRecovery(t *testing.T) {
	t.Parallel()
	withScanTransitionDatabase(t, func(t *testing.T, fixture scanTransitionFixture) {
		t.Run("failed", func(t *testing.T) {
			scan := fixture.startScan(t)
			if err := fixture.database.MarkScanJobRunning(fixture.ctx, scan.ID); err != nil {
				t.Fatal(err)
			}
			if err := fixture.database.FinishScanJob(fixture.ctx, scan.ID, storage.ScanJobFailed,
				scanTransitionCounters, "  Source went away.  "); err != nil {
				t.Fatal(err)
			}
			failed := fixture.job(t, scan.ID)
			if failed.Error != (storage.JobError{Code: "scan_failed", Message: "Source went away."}) {
				t.Fatalf("failed shared scan: %#v", failed)
			}
			requireMirroredScan(t, "failed", fixture.scan(t, scan.ID), failed)
			requireEvents(t, "failed scan", fixture.events(t, scan.ID),
				wantEvent{"queued", storage.JobQueued, `{}`}, wantEvent{"started", storage.JobRunning, `{}`},
				wantEvent{"failed", storage.JobFailed, scanTerminalDetail})
		})
		t.Run("interrupted", func(t *testing.T) {
			running := fixture.startScan(t)
			if err := fixture.database.MarkScanJobRunning(fixture.ctx, running.ID); err != nil {
				t.Fatal(err)
			}
			if err := fixture.database.UpdateScanJobProgress(fixture.ctx, running.ID, scanTransitionCounters); err != nil {
				t.Fatal(err)
			}
			// A shared scan job never holds a lease, so lease recovery
			// leaves it to the scan's own restart recovery.
			if recovered, err := fixture.database.RecoverAbandonedJobs(fixture.ctx, time.Now().Add(time.Hour), 100); err != nil ||
				len(recovered) != 0 {
				t.Fatalf("lease recovery touched a scan: %#v %v", recovered, err)
			}
			if err := fixture.database.RestartScanJob(fixture.ctx, running); err != nil {
				t.Fatal(err)
			}
			restarted := fixture.job(t, running.ID)
			if restarted.Status != storage.JobRunning || restarted.Progress != (storage.JobProgress{Unit: "files"}) {
				t.Fatalf("restarted shared job: %#v", restarted)
			}
			requireMirroredScan(t, "resumed", fixture.scan(t, running.ID), restarted)
			requireEvents(t, "resumed scan", fixture.events(t, running.ID),
				wantEvent{"queued", storage.JobQueued, `{}`}, wantEvent{"started", storage.JobRunning, `{}`},
				wantEvent{"progress", storage.JobRunning, scanProgressDetail}, wantEvent{"resumed", storage.JobRunning, `{}`})
			if _, err := fixture.database.CompleteScanJob(fixture.ctx, running.ID, fixture.libraryID, []string{fixture.sourceID}, storage.ScanCounters{}); err != nil {
				t.Fatal(err)
			}
			if jobs, err := fixture.database.InterruptedScans(fixture.ctx); err != nil || len(jobs) != 0 {
				t.Fatalf("terminal job recovered: %v %v", jobs, err)
			}
		})
	})
}

func TestScanJobTransitionFailureRollsBackScanJobAndEvents(t *testing.T) {
	t.Parallel()
	withScanTransitionDatabase(t, func(t *testing.T, fixture scanTransitionFixture) {
		t.Run("progress", func(t *testing.T) {
			scan := fixture.startScan(t)
			if err := fixture.database.MarkScanJobRunning(fixture.ctx, scan.ID); err != nil {
				t.Fatal(err)
			}
			before := fixture.job(t, scan.ID)
			fixture.failInserts(t, "operational_job_events", `NEW.event_type='progress'`)
			if err := fixture.database.UpdateScanJobProgress(fixture.ctx, scan.ID, scanTransitionCounters); err == nil {
				t.Fatal("injected progress failure was not reported")
			}
			after := fixture.job(t, scan.ID)
			if after.Progress != before.Progress || after.UpdatedUnixNano != before.UpdatedUnixNano {
				t.Fatalf("progress survived rollback: %#v", after)
			}
			if stored := fixture.scan(t, scan.ID); stored.Counters != (storage.ScanCounters{}) {
				t.Fatalf("scan counters survived rollback: %#v", stored.Counters)
			}
			requireEvents(t, "progress rollback", fixture.events(t, scan.ID),
				wantEvent{"queued", storage.JobQueued, `{}`}, wantEvent{"started", storage.JobRunning, `{}`})
			if err := fixture.database.FinishScanJob(fixture.ctx, scan.ID, storage.ScanJobFailed,
				storage.ScanCounters{}, "Progress failed."); err != nil {
				t.Fatal(err)
			}
			requireMirroredScan(t, "failed after rollback", fixture.scan(t, scan.ID), fixture.job(t, scan.ID))
		})
		t.Run("completion", func(t *testing.T) {
			scan := fixture.startScan(t)
			if err := fixture.database.MarkScanJobRunning(fixture.ctx, scan.ID); err != nil {
				t.Fatal(err)
			}
			fixture.failInserts(t, "catalog_event_outbox", `NEW.payload_json LIKE '%"complete"%'`)
			if _, err := fixture.database.CompleteScanJob(fixture.ctx, scan.ID, fixture.libraryID,
				[]string{fixture.sourceID}, scanTransitionCounters); err == nil {
				t.Fatal("injected completion failure was not reported")
			}
			stored := fixture.scan(t, scan.ID)
			if stored.Status != storage.ScanJobRunning {
				t.Fatalf("scan completion survived rollback: %#v", stored)
			}
			shared := fixture.job(t, scan.ID)
			if shared.CompletedAt != nil {
				t.Fatalf("shared completion survived rollback: %#v", shared)
			}
			requireMirroredScan(t, "completion rollback", stored, shared)
			requireEvents(t, "completion rollback", fixture.events(t, scan.ID),
				wantEvent{"queued", storage.JobQueued, `{}`}, wantEvent{"started", storage.JobRunning, `{}`})
			// Recovery restarts the scan and its shared job together.
			if err := fixture.database.RestartScanJob(fixture.ctx, scan); err != nil {
				t.Fatal(err)
			}
			requireMirroredScan(t, "recovered after rollback", fixture.scan(t, scan.ID), fixture.job(t, scan.ID))
			if err := fixture.database.FinishScanJob(fixture.ctx, scan.ID, storage.ScanJobCancelled, storage.ScanCounters{}, ""); err != nil {
				t.Fatal(err)
			}
		})
		t.Run("start", func(t *testing.T) {
			scan := fixture.startScan(t)
			fixture.failInserts(t, "operational_job_events", `NEW.event_type='started'`)
			if err := fixture.database.MarkScanJobRunning(fixture.ctx, scan.ID); err == nil {
				t.Fatal("injected start failure was not reported")
			}
			stored := fixture.scan(t, scan.ID)
			if stored.Status != storage.ScanJobQueued || stored.StartedAt != nil {
				t.Fatalf("scan start survived rollback: %#v", stored)
			}
			shared := fixture.job(t, scan.ID)
			if shared.Attempt != 0 || shared.StartedAt != nil {
				t.Fatalf("shared start survived rollback: %#v", shared)
			}
			requireMirroredScan(t, "start rollback", stored, shared)
			if err := fixture.database.FinishScanJob(fixture.ctx, scan.ID, storage.ScanJobFailed,
				storage.ScanCounters{}, "The scan could not be started."); err != nil {
				t.Fatal(err)
			}
		})
	})
}

func TestScanJobTransitionsRequireTheSharedJob(t *testing.T) {
	t.Parallel()
	withScanTransitionDatabase(t, func(t *testing.T, fixture scanTransitionFixture) {
		scan := fixture.startScan(t)
		fixture.rawExec(t, `UPDATE operational_jobs SET job_type=? WHERE id=?`, storage.JobTypeSyntheticMedia, scan.ID)
		if err := fixture.database.MarkScanJobRunning(fixture.ctx, scan.ID); !errors.Is(err, storage.ErrInvalidScanJob) {
			t.Fatalf("start without a shared scan job: %v", err)
		}
		if stored := fixture.scan(t, scan.ID); stored.Status != storage.ScanJobQueued {
			t.Fatalf("scan started without its shared job: %#v", stored)
		}
		if err := fixture.database.FinishScanJob(fixture.ctx, scan.ID, storage.ScanJobFailed,
			storage.ScanCounters{}, "No shared job."); err == nil {
			t.Fatal("finish without a shared scan job succeeded")
		}
		if stored := fixture.scan(t, scan.ID); stored.Status != storage.ScanJobQueued {
			t.Fatalf("scan finished without its shared job: %#v", stored)
		}
	})
}

// observeAndInspect commits one file through a full scan and completes its
// inspection, so the file gains a managed scene and rendition.
func (fixture scanTransitionFixture) observeAndInspect(t *testing.T, digest string, size int64, width int64) {
	t.Helper()
	scan := fixture.startScan(t)
	if err := fixture.database.MarkScanJobRunning(fixture.ctx, scan.ID); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := fixture.database.CommitObservedFiles(fixture.ctx, []storage.ObservedFile{{ScanID: scan.ID,
		LibraryID: fixture.libraryID, SourceID: fixture.sourceID, RelativePath: "Feature.mp4", SHA256: digest,
		Size: size, ModifiedAt: now, ObservedAt: now}}); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.database.CompleteScanJob(fixture.ctx, scan.ID, fixture.libraryID, []string{fixture.sourceID},
		storage.ScanCounters{ObservedFiles: 1, HashedFiles: 1, BytesHashed: size}); err != nil {
		t.Fatal(err)
	}
	work, err := fixture.database.ClaimPendingInspection(fixture.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := fixture.database.CompleteInspection(fixture.ctx, storage.InspectionResult{BlobID: work.BlobID,
		Container: "mp4", VideoCodec: "h264", Width: width, Height: 720, DurationMS: 60_000}); err != nil {
		t.Fatal(err)
	}
}

func TestReconciliationCancelsSeekJobsWhoseSourceChanged(t *testing.T) {
	t.Parallel()
	withScanTransitionDatabase(t, func(t *testing.T, fixture scanTransitionFixture) {
		fixture.observeAndInspect(t, strings.Repeat("a", 64), 20, 1280)
		scenes, err := fixture.database.ListScenes(fixture.ctx, fixture.libraryID)
		if err != nil || len(scenes) != 1 {
			t.Fatalf("scenes: %#v %v", scenes, err)
		}
		graph, err := fixture.database.GetCanonicalSceneGraph(fixture.ctx, scenes[0].ID)
		if err != nil {
			t.Fatal(err)
		}
		rendition := graph.Editions[0].Presentations[0].Renditions[0].Rendition
		preview := func(key string, start int64) (storage.GeneratedAsset, storage.Job) {
			asset, job, created, err := fixture.database.RequestSeekAsset(fixture.ctx, fixture.libraryID, rendition.BlobID,
				key, storage.SeekAssetParameters{Kind: storage.SeekAssetPreview, RenditionID: rendition.ID,
					Width: 320, Height: 180, StartMS: start, DurationMS: 1_000})
			if err != nil || !created {
				t.Fatalf("request %s: %#v %#v %v %v", key, asset, job, created, err)
			}
			return asset, job
		}
		_, queuedJob := preview("queued", 0)
		runningAsset, runningJob := preview("running", 1_000)
		_, expiredJob := preview("expired", 2_000)
		_, cancellingJob := preview("cancelling", 3_000)
		for _, job := range []storage.Job{runningJob, expiredJob, cancellingJob} {
			if _, err := fixture.database.ClaimJob(fixture.ctx, job.ID, "worker-"+job.ID, time.Minute); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := fixture.database.ClaimGeneratedAsset(fixture.ctx, runningAsset.ID, runningJob.ID); err != nil {
			t.Fatal(err)
		}
		if err := fixture.database.StartGeneratedAssetAttempt(fixture.ctx, runningAsset.ID, runningJob.ID,
			"software", "software:preview"); err != nil {
			t.Fatal(err)
		}
		fixture.rawExec(t, `UPDATE operational_jobs SET lease_expires_at=? WHERE id=?`,
			time.Now().UTC().Add(-time.Second).Format(time.RFC3339Nano), expiredJob.ID)
		if _, err := fixture.database.RequestJobCancellation(fixture.ctx, fixture.libraryID, cancellingJob.ID); err != nil {
			t.Fatal(err)
		}
		writes := fixture.countJobWrites(t)

		fixture.observeAndInspect(t, strings.Repeat("b", 64), 21, 1920)

		const message = "Source media changed during generation."
		for _, job := range []storage.Job{queuedJob, runningJob, expiredJob} {
			cancelled := fixture.job(t, job.ID)
			requireCancelledJob(t, "input changed "+job.ID, cancelled, "input_changed", message)
		}
		if cancelled := fixture.job(t, cancellingJob.ID); cancelled.Status != storage.JobCancelled ||
			cancelled.Error != (storage.JobError{Code: "input_changed", Message: message}) ||
			cancelled.LeaseOwner != "" || cancelled.CompletedAt == nil || cancelled.CancellationRequestedAt == nil {
			t.Fatalf("canceling seek job: %#v", cancelled)
		}
		requireEvents(t, "queued seek job", fixture.events(t, queuedJob.ID),
			wantEvent{"queued", storage.JobQueued, `{}`},
			wantEvent{"cancelled", storage.JobCancelled, `{"reason":"input_changed"}`})
		for _, job := range []storage.Job{runningJob, expiredJob} {
			requireEvents(t, "leased seek job", fixture.events(t, job.ID),
				wantEvent{"queued", storage.JobQueued, `{}`}, wantEvent{"started", storage.JobRunning, `{}`},
				wantEvent{"cancelled", storage.JobCancelled, `{"reason":"input_changed"}`})
		}
		requireEvents(t, "canceling seek job", fixture.events(t, cancellingJob.ID),
			wantEvent{"queued", storage.JobQueued, `{}`}, wantEvent{"started", storage.JobRunning, `{}`},
			wantEvent{"cancellation_requested", storage.JobCancelling, `{}`},
			wantEvent{"cancelled", storage.JobCancelled, `{"reason":"input_changed"}`})
		attempts, err := fixture.database.ListGeneratedAssetAttempts(fixture.ctx, fixture.libraryID, runningAsset.ID)
		if err != nil || len(attempts) != 1 || attempts[0].Status != "cancelled" || attempts[0].Error.Code != "input_changed" {
			t.Fatalf("running attempt: %#v %v", attempts, err)
		}
		// Four seek jobs each take one status write and one event-sequence
		// write; the change's own scan job is counted separately.
		seekWrites := fixture.count(t, `SELECT COUNT(*) FROM test_job_writes WHERE job_id IN (?,?,?,?)`,
			queuedJob.ID, runningJob.ID, expiredJob.ID, cancellingJob.ID)
		if seekWrites != 8 {
			t.Fatalf("seek cancellation wrote seek jobs %d times (all writes %d), want 8", seekWrites, writes())
		}

		// The worker that lost its job finds a terminal job and cannot
		// overwrite it, and lease recovery leaves the canceled job alone.
		if _, err := fixture.database.FinishJob(fixture.ctx, runningJob.ID, storage.FinishJobParams{
			WorkerID: "worker-" + runningJob.ID, Status: storage.JobSucceeded, EventType: "succeeded"}); err == nil {
			t.Fatal("worker finished a canceled seek job")
		}
		if recovered, err := fixture.database.RecoverAbandonedJobs(fixture.ctx, time.Now().Add(time.Hour), 100); err != nil ||
			len(recovered) != 0 {
			t.Fatalf("lease recovery touched canceled seek jobs: %#v %v", recovered, err)
		}
		requireCancelledJob(t, "after recovery", fixture.job(t, expiredJob.ID), "input_changed", message)

		// A further change finds nothing left to cancel.
		fixture.observeAndInspect(t, strings.Repeat("c", 64), 22, 3840)
		requireEvents(t, "queued seek job after second change", fixture.events(t, queuedJob.ID),
			wantEvent{"queued", storage.JobQueued, `{}`},
			wantEvent{"cancelled", storage.JobCancelled, `{"reason":"input_changed"}`})
	})
}

func TestScanEmptyFileWarningIsScopedToPassAndPrivateToScan(t *testing.T) {
	withScanTransitionDatabase(t, func(t *testing.T, fixture scanTransitionFixture) {
		db, ctx := fixture.database, fixture.ctx
		scan := fixture.startScan(t)
		if err := db.MarkScanJobRunning(ctx, scan.ID); err != nil {
			t.Fatal(err)
		}
		c := storage.ScanCounters{ObservedFiles: 1, EmptyFiles: storage.EmptyFileWarning{Count: 1, SourceID: fixture.sourceID, FirstRelativePath: "private/placeholder.mp4"}}
		if err := db.UpdateScanJobProgress(ctx, scan.ID, c); err != nil {
			t.Fatal(err)
		}
		if got := fixture.scan(t, scan.ID); got.Counters != c || len(got.SourceErrors) > 0 {
			t.Fatalf("warning not separate: %+v", got)
		}
		if err := db.RestartScanJob(ctx, scan); err != nil {
			t.Fatal(err)
		}
		if got := fixture.scan(t, scan.ID); got.Counters.EmptyFiles.Count != 0 {
			t.Fatal("warning survived restart")
		}
		if err := db.UpdateScanJobProgress(ctx, scan.ID, c); err != nil {
			t.Fatal(err)
		}
		c.ObservedFiles++
		c.EmptyFiles.Count++
		if _, err := db.CompleteScanJob(ctx, scan.ID, fixture.libraryID, []string{fixture.sourceID}, c); err != nil {
			t.Fatal(err)
		}
		jobs, err := db.ListScanJobs(ctx, fixture.libraryID)
		if err != nil || len(jobs) != 1 || jobs[0].Counters != c || jobs[0].Status != storage.ScanJobCompleted {
			t.Fatalf("history: %+v %v", jobs, err)
		}
		events := fixture.events(t, scan.ID)
		for _, event := range events {
			if strings.Contains(string(event.DetailJSON), "placeholder.mp4") {
				t.Fatal("shared event includes filename")
			}
		}
		if !strings.Contains(string(events[len(events)-1].DetailJSON), `"skippedEmptyFiles":2`) {
			t.Fatal("missing skipped count")
		}
	})
}
