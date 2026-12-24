package storage

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"
)

// legacyQueuedMetadataCount is the admission count as servers before the
// queue class computed it, by pattern-matching the request JSON.
func legacyQueuedMetadataCount(t *testing.T, database *Database, people bool) int {
	t.Helper()
	kind := `NOT (request_json LIKE ? OR request_json LIKE ?)`
	if people {
		kind = `(request_json LIKE ? OR request_json LIKE ?)`
	}
	var count int
	if err := database.sql.QueryRow(database.bind(`SELECT COUNT(*) FROM operational_jobs
		WHERE job_type = ? AND status = ? AND request_json LIKE ? AND `+kind), JobTypeMetadataProvider, JobQueued,
		`%"actor":"system:%`, `%"kind":"performer"%`, `%"kind":"studio"%`).Scan(&count); err != nil {
		t.Fatalf("legacy queued metadata count: %v", err)
	}
	return count
}

// rollBackMetadataQueueClass reconstructs the schema before the queue class
// migration using its inverse.
func rollBackMetadataQueueClass(t *testing.T, database *Database) {
	t.Helper()
	for _, statement := range []string{
		`DROP INDEX operational_jobs_metadata_queue_class_idx`,
		`ALTER TABLE operational_jobs DROP COLUMN queue_class`,
		fmt.Sprintf(`DELETE FROM schema_migrations WHERE version>=%d`, migrationMetadataQueueClass),
	} {
		if _, err := database.sql.Exec(statement); err != nil {
			t.Fatalf("roll back queue class: %s: %v", statement, err)
		}
	}
}

// insertLegacyJob writes a job row the way a server before the queue class
// did, with no class column at all.
func insertLegacyJob(t *testing.T, database *Database, libraryID, id string, jobType JobType, status JobStatus,
	request string) {
	t.Helper()
	now := time.Now().UTC()
	lease := any(nil)
	owner := ""
	if status == JobRunning {
		lease, owner = formatTime(now.Add(time.Hour)), "legacy-worker"
	}
	if _, err := database.sql.Exec(database.bind(`INSERT INTO operational_jobs
		(id, library_id, job_type, owner_extension_id, idempotency_key, parent_job_id, status, progress_current,
		progress_total, progress_unit, attempt, max_attempts, lease_owner, lease_expires_at,
		cancellation_requested_at, result_json, request_json, error_code, error_message, next_event_sequence,
		started_at, completed_at, updated_unix_nano, created_at, updated_at)
		VALUES (?, ?, ?, '', NULL, NULL, ?, 0, 1, 'entity', 1, 3, ?, ?, NULL, '{}', ?, '', '', 1, NULL, NULL, ?, ?, ?)`),
		id, libraryID, jobType, status, owner, lease, request, now.UnixNano(), formatTime(now), formatTime(now)); err != nil {
		t.Fatalf("insert legacy job %s: %v", id, err)
	}
}

func jobQueueClass(t *testing.T, database *Database, id string) sql.NullString {
	t.Helper()
	var class sql.NullString
	if err := database.sql.QueryRow(database.bind(`SELECT queue_class FROM operational_jobs WHERE id=?`), id).
		Scan(&class); err != nil {
		t.Fatalf("read queue class of %s: %v", id, err)
	}
	return class
}

// withUpgradeDatabase runs run on an empty database of the test's own, which
// Open migrates as an upgrade does.
func withUpgradeDatabase(t *testing.T, run func(t *testing.T, config Config)) {
	run(t, upgradeTestConfig(t))
}

func TestMetadataQueueClassUpgradeKeepsAdmissionCountsForOldAndNewJobs(t *testing.T) {
	t.Parallel()
	withUpgradeDatabase(t, func(t *testing.T, config Config) {
		ctx := context.Background()
		database, err := Open(ctx, config)
		if err != nil {
			t.Fatal(err)
		}
		library, err := database.CreateLibrary(ctx, CreateLibraryParams{Name: "Queue class upgrade"})
		if err != nil {
			t.Fatal(err)
		}
		rollBackMetadataQueueClass(t, database)
		legacy := []struct {
			id      string
			jobType JobType
			status  JobStatus
			request string
			class   string
		}{
			{"legacy-recurring", JobTypeMetadataProvider, JobQueued, `{"providerId":"p","entityId":"a","actor":"system:metadata-refresh"}`, "metadata_background"},
			{"legacy-discovery", JobTypeMetadataProvider, JobQueued, `{"providerId":"p","entityId":"b","actor":"system:stash-migration-discovery"}`, "metadata_background"},
			{"legacy-operator", JobTypeMetadataProvider, JobQueued, `{"providerId":"p","entityId":"c","actor":"operator"}`, "metadata_on_demand"},
			{"legacy-performer", JobTypeMetadataProvider, JobQueued, `{"providerId":"p","entityId":"d","actor":"system:metadata-refresh","kind":"performer"}`, "metadata_people"},
			{"legacy-studio-running", JobTypeMetadataProvider, JobRunning, `{"providerId":"p","entityId":"e","actor":"system:metadata-refresh","kind":"studio"}`, "metadata_people"},
			{"legacy-scene", JobTypeMetadataProvider, JobQueued, `{"providerId":"p","entityId":"f","actor":"system:metadata-refresh","purpose":"recurring","kind":"scene"}`, "metadata_background"},
			{"legacy-reordered", JobTypeMetadataProvider, JobQueued, `{"kind":"studio","entityId":"g","actor":"system:metadata-refresh","providerId":"p"}`, "metadata_people"},
			{"legacy-empty-kind", JobTypeMetadataProvider, JobQueued, `{"providerId":"p","entityId":"h","actor":"system:metadata-refresh","kind":""}`, "metadata_background"},
			{"legacy-cancelling", JobTypeMetadataProvider, JobCancelling, `{"providerId":"p","entityId":"i","actor":"operator"}`, "metadata_on_demand"},
			{"legacy-finished", JobTypeMetadataProvider, JobSucceeded, `{"providerId":"p","entityId":"j","actor":"system:metadata-refresh","kind":"performer"}`, ""},
			{"legacy-other-type", JobTypeSyntheticMedia, JobQueued, `{"actor":"system:metadata-refresh"}`, ""},
		}
		for _, job := range legacy {
			insertLegacyJob(t, database, library.ID, job.id, job.jobType, job.status, job.request)
		}
		before := map[bool]int{false: legacyQueuedMetadataCount(t, database, false),
			true: legacyQueuedMetadataCount(t, database, true)}
		if err := database.Close(); err != nil {
			t.Fatal(err)
		}
		database, err = Open(ctx, config)
		if err != nil {
			t.Fatalf("upgrade: %v", err)
		}
		t.Cleanup(func() { _ = database.Close() })
		for _, job := range legacy {
			if class := jobQueueClass(t, database, job.id); class.String != job.class || class.Valid != (job.class != "") {
				t.Fatalf("%s queue class = %+v, want %q", job.id, class, job.class)
			}
		}
		for people, count := range before {
			if got, err := database.CountQueuedBackgroundMetadataJobs(ctx, people); err != nil || got != count {
				t.Fatalf("upgraded admission count (people=%v) = %d, %v; legacy %d", people, got, err, count)
			}
		}
		for index, request := range []string{
			`{"providerId":"p","entityId":"k","actor":"system:metadata-refresh","purpose":"recurring","kind":"performer"}`,
			`{"providerId":"p","entityId":"l","actor":"system:metadata-refresh","purpose":"interest","kind":"scene"}`,
			`{"providerId":"p","entityId":"m","actor":"admin"}`,
		} {
			if _, _, err := database.CreateJob(ctx, CreateJobParams{LibraryID: library.ID, Type: JobTypeMetadataProvider,
				IdempotencyKey: fmt.Sprintf("new-%d", index), MaxAttempts: 3, ProgressTotal: 1, ProgressUnit: "entity",
				RequestJSON: []byte(request)}); err != nil {
				t.Fatal(err)
			}
		}
		for _, people := range []bool{false, true} {
			want := legacyQueuedMetadataCount(t, database, people)
			if got, err := database.CountQueuedBackgroundMetadataJobs(ctx, people); err != nil || got != want {
				t.Fatalf("mixed admission count (people=%v) = %d, %v; legacy %d", people, got, err, want)
			}
		}
	})
}

// Old servers stored requests as clients sent them, so the backfill must
// classify by decoding rather than by the compact spelling the LIKE assumed.
func TestMetadataQueueClassBackfillDecodesLegacyFormatting(t *testing.T) {
	t.Parallel()
	withUpgradeDatabase(t, func(t *testing.T, config Config) {
		ctx := context.Background()
		database, err := Open(ctx, config)
		if err != nil {
			t.Fatal(err)
		}
		library, err := database.CreateLibrary(ctx, CreateLibraryParams{Name: "Legacy formatting"})
		if err != nil {
			t.Fatal(err)
		}
		rollBackMetadataQueueClass(t, database)
		for _, job := range []struct{ id, request string }{
			{"spaced-performer", `{ "providerId": "p", "entityId": "a", "actor": "system:metadata-refresh", "kind": "performer" }`},
			{"indented-studio", "{\n  \"actor\": \"system:metadata-refresh\",\n  \"kind\": \"studio\"\n}"},
			{"spaced-background", `{"actor" : "system:stash-migration-discovery"}`},
			{"spaced-operator", `{ "actor": "operator", "kind": "performer" }`},
			{"no-actor", `{"providerId":"p","entityId":"b"}`},
			{"escaped-actor", `{"actor":"system:metadata-refresh","kind":"performer"}`},
		} {
			insertLegacyJob(t, database, library.ID, job.id, JobTypeMetadataProvider, JobQueued, job.request)
		}
		if err := database.Close(); err != nil {
			t.Fatal(err)
		}
		database, err = Open(ctx, config)
		if err != nil {
			t.Fatalf("upgrade: %v", err)
		}
		t.Cleanup(func() { _ = database.Close() })
		for id, want := range map[string]string{"spaced-performer": "metadata_people",
			"indented-studio": "metadata_people", "spaced-background": "metadata_background",
			"spaced-operator": "metadata_on_demand", "no-actor": "metadata_on_demand",
			"escaped-actor": "metadata_people"} {
			if class := jobQueueClass(t, database, id); class.String != want {
				t.Fatalf("%s queue class = %+v, want %s", id, class, want)
			}
		}
		if count, err := database.CountQueuedBackgroundMetadataJobs(ctx, true); err != nil || count != 3 {
			t.Fatalf("people admission count = %d, %v", count, err)
		}
		if count, err := database.CountQueuedBackgroundMetadataJobs(ctx, false); err != nil || count != 1 {
			t.Fatalf("background admission count = %d, %v", count, err)
		}
	})
}

func TestMetadataQueueClassBackfillIsResumableAndIdempotent(t *testing.T) {
	t.Parallel()
	withUpgradeDatabase(t, func(t *testing.T, config Config) {
		ctx := context.Background()
		database, err := Open(ctx, config)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = database.Close() })
		library, err := database.CreateLibrary(ctx, CreateLibraryParams{Name: "Resumable backfill"})
		if err != nil {
			t.Fatal(err)
		}
		for index := 0; index < 5; index++ {
			if _, _, err := database.CreateJob(ctx, CreateJobParams{LibraryID: library.ID, Type: JobTypeMetadataProvider,
				IdempotencyKey: fmt.Sprintf("resume-%d", index), MaxAttempts: 3, ProgressTotal: 1, ProgressUnit: "entity",
				RequestJSON: []byte(fmt.Sprintf(`{"providerId":"p","entityId":"%d","actor":"system:metadata-refresh","kind":"studio"}`, index))}); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := database.sql.Exec(`UPDATE operational_jobs SET queue_class=NULL`); err != nil {
			t.Fatal(err)
		}
		// One committed batch, then an interruption.
		if _, classified, err := database.classifyMetadataQueueBatch(ctx, metadataQueueCursor{}, 2); err != nil || classified != 2 {
			t.Fatalf("first batch classified %d, %v", classified, err)
		}
		var remaining int
		if err := database.sql.QueryRow(`SELECT COUNT(*) FROM operational_jobs WHERE queue_class IS NULL`).
			Scan(&remaining); err != nil || remaining != 3 {
			t.Fatalf("unclassified after one batch = %d, %v", remaining, err)
		}
		if classified, err := database.backfillMetadataQueueClasses(ctx, 2); err != nil || classified != 3 {
			t.Fatalf("resumed backfill classified %d, %v", classified, err)
		}
		if classified, err := database.backfillMetadataQueueClasses(ctx, 2); err != nil || classified != 0 {
			t.Fatalf("repeated backfill classified %d, %v", classified, err)
		}
		if count, err := database.CountQueuedBackgroundMetadataJobs(ctx, true); err != nil || count != 5 {
			t.Fatalf("people admission count = %d, %v", count, err)
		}
	})
}

func TestMetadataQueueClassIsSetAgainOnRetryAndRequeue(t *testing.T) {
	t.Parallel()
	withUpgradeDatabase(t, func(t *testing.T, config Config) {
		ctx := context.Background()
		database, err := Open(ctx, config)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = database.Close() })
		library, err := database.CreateLibrary(ctx, CreateLibraryParams{Name: "Retry class"})
		if err != nil {
			t.Fatal(err)
		}
		job, _, err := database.CreateJob(ctx, CreateJobParams{LibraryID: library.ID, Type: JobTypeMetadataProvider,
			IdempotencyKey: "retry", MaxAttempts: 5, ProgressTotal: 1, ProgressUnit: "entity",
			RequestJSON: []byte(`{"providerId":"p","entityId":"a","actor":"system:metadata-refresh","kind":"performer"}`)})
		if err != nil {
			t.Fatal(err)
		}
		if class := jobQueueClass(t, database, job.ID); class.String != "metadata_people" {
			t.Fatalf("created queue class = %+v", class)
		}
		clear := func() {
			if _, err := database.sql.Exec(database.bind(`UPDATE operational_jobs SET queue_class=NULL WHERE id=?`), job.ID); err != nil {
				t.Fatal(err)
			}
		}
		clear()
		if _, err := database.ClaimJob(ctx, job.ID, "worker", time.Minute); err != nil {
			t.Fatal(err)
		}
		if _, err := database.RetryMetadataProviderJob(ctx, job.ID, "worker", "provider_unavailable", "retry"); err != nil {
			t.Fatal(err)
		}
		if class := jobQueueClass(t, database, job.ID); class.String != "metadata_people" {
			t.Fatalf("retried queue class = %+v", class)
		}
		clear()
		if _, err := database.ClaimJob(ctx, job.ID, "worker", time.Minute); err != nil {
			t.Fatal(err)
		}
		recovered, err := database.RecoverAbandonedJobs(ctx, time.Now().Add(time.Hour), 10)
		if err != nil || len(recovered) != 1 || recovered[0].Status != JobQueued {
			t.Fatalf("recover abandoned job: %+v, %v", recovered, err)
		}
		if class := jobQueueClass(t, database, job.ID); class.String != "metadata_people" {
			t.Fatalf("requeued queue class = %+v", class)
		}
	})
}

func TestMetadataQueueClassIndexIsPartialOverClassifiedJobs(t *testing.T) {
	t.Parallel()
	withUpgradeDatabase(t, func(t *testing.T, config Config) {
		database, err := Open(context.Background(), config)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = database.Close() })
		query := `SELECT indexdef FROM pg_indexes WHERE indexname='operational_jobs_metadata_queue_class_idx'`
		var definition string
		if err := database.sql.QueryRow(query).Scan(&definition); err != nil {
			t.Fatalf("read queue class index: %v", err)
		}
		if !strings.Contains(strings.ToLower(definition), "queue_class is not null") {
			t.Fatalf("queue class index is not partial: %s", definition)
		}
	})
}

func TestMetadataQueueClassCursorCrossesTiedTimesAndStatusBoundaries(t *testing.T) {
	withUpgradeDatabase(t, func(t *testing.T, config Config) {
		ctx := t.Context()
		db, err := Open(ctx, config)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		lib, err := db.CreateLibrary(ctx, CreateLibraryParams{Name: "Cursor"})
		if err != nil {
			t.Fatal(err)
		}
		for id, state := range map[string]JobStatus{"z": JobCancelling, "c": JobQueued, "b": JobQueued, "a": JobRunning} {
			insertLegacyJob(t, db, lib.ID, id, JobTypeMetadataProvider, state, `{"actor":"system:refresh","kind":"studio"}`)
		}
		if _, err := db.sql.Exec("UPDATE operational_jobs SET created_at='2026-01-01T00:00:00Z'"); err != nil {
			t.Fatal(err)
		}
		if n, err := db.backfillMetadataQueueClasses(ctx, 1); err != nil || n != 4 {
			t.Fatalf("classified %d jobs: %v", n, err)
		}
	})
}
