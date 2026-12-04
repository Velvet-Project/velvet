package storage

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestPruneFinishedJobsKeepsUnfinishedRecentAndClaimedJobs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := Open(ctx, Config{DSN: testDSN(t)})
	if err != nil {
		t.Fatalf("open storage: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, CreateLibraryParams{Name: "Job retention"})
	if err != nil {
		t.Fatal(err)
	}
	job := func(key string, status JobStatus, age time.Duration) Job {
		created, _, err := database.CreateJob(ctx, CreateJobParams{LibraryID: library.ID, Type: JobTypeSyntheticMedia,
			IdempotencyKey: key, MaxAttempts: 1, ProgressTotal: 1, ProgressUnit: "steps"})
		if err != nil {
			t.Fatal(err)
		}
		if status != JobQueued {
			params := FinishJobParams{Status: status}
			if status == JobFailed {
				params.Error = JobError{Code: "fixture", Message: "fixture failure"}
			}
			if _, err := database.FinishJob(ctx, created.ID, params); err != nil {
				t.Fatalf("finish %s: %v", key, err)
			}
			if _, err := database.sql.ExecContext(ctx, database.bind(`UPDATE operational_jobs SET completed_at=? WHERE id=?`),
				formatTime(time.Now().Add(-age)), created.ID); err != nil {
				t.Fatal(err)
			}
		}
		return created
	}
	oldSucceeded := job("old-succeeded", JobSucceeded, 40*24*time.Hour)
	oldFailed := job("old-failed", JobFailed, 35*24*time.Hour)
	oldClaimed := job("old-claimed", JobSucceeded, 50*24*time.Hour)
	recent := job("recent", JobSucceeded, 24*time.Hour)
	queued := job("queued", JobQueued, 0)

	// The claim's scene and preview do not matter here, only that a claim
	// still names the job, so foreign keys are relaxed on one connection.
	conn, err := database.sql.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `SET session_replication_role = replica`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, database.bind(`INSERT INTO scene_metadata_claims (id,scene_id,field_name,value_json,provider,
		provider_version,evidence_json,evidence_digest,confidence,authority,preview_id,job_id,actor,created_at)
		VALUES ('claim','scene','title','"x"','provider','v1','{}','digest',1,1,'preview',?,'actor',?)`),
		oldClaimed.ID, formatTime(time.Now())); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `RESET session_replication_role`); err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()

	cutoff := time.Now().Add(-30 * 24 * time.Hour)
	if deleted, err := database.PruneFinishedJobs(ctx, cutoff, 1); err != nil || deleted != 1 {
		t.Fatalf("first batch = %d, %v; want the single oldest prunable job", deleted, err)
	}
	if _, err := database.GetJob(ctx, library.ID, oldSucceeded.ID); err == nil {
		t.Fatal("the oldest prunable job was not deleted first")
	}
	if deleted, err := database.PruneFinishedJobs(ctx, cutoff, 100); err != nil || deleted != 1 {
		t.Fatalf("second batch = %d, %v; want only the old failed job", deleted, err)
	}
	if _, err := database.GetJob(ctx, library.ID, oldFailed.ID); err == nil {
		t.Fatal("old failed job was kept")
	}
	for name, kept := range map[string]Job{"claimed": oldClaimed, "recent": recent, "queued": queued} {
		if _, err := database.GetJob(ctx, library.ID, kept.ID); err != nil {
			t.Fatalf("%s job was pruned: %v", name, err)
		}
	}
	if _, err := database.PruneFinishedJobs(ctx, time.Time{}, 10); err == nil {
		t.Fatal("a zero cutoff was accepted")
	}
}

func TestPruneMetadataProviderRunEventsKeepsAdministrativeHistory(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := Open(ctx, Config{DSN: testDSN(t)})
	if err != nil {
		t.Fatalf("open storage: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	conn, err := database.sql.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `SET session_replication_role = replica`); err != nil {
		t.Fatal(err)
	}
	old, recent := formatTime(time.Now().Add(-40*24*time.Hour)), formatTime(time.Now())
	for _, event := range [][3]string{
		{"old-run", MetadataProviderRunFailed, old}, {"old-gallery", "gallery_imported", old},
		{"old-policy", MetadataProviderPolicyUpdated, old}, {"recent-run", MetadataProviderRunRequested, recent},
	} {
		if _, err := conn.ExecContext(ctx, database.bind(`INSERT INTO metadata_provider_events
			(id,provider_id,library_id,action,actor,entity_id,detail_json,occurred_at)
			VALUES (?,'provider','library',?,'system','entity','{}',?)`), event[0], event[1], event[2]); err != nil {
			t.Fatal(err)
		}
	}
	_ = conn.Close()
	deleted, err := database.PruneMetadataProviderRunEvents(ctx, time.Now().Add(-30*24*time.Hour), 100)
	if err != nil || deleted != 2 {
		t.Fatalf("pruned %d events, %v; want the two old run events", deleted, err)
	}
	var remaining []string
	rows, err := database.sql.QueryContext(ctx, `SELECT id FROM metadata_provider_events ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		remaining = append(remaining, id)
	}
	if len(remaining) != 2 || remaining[0] != "old-policy" || remaining[1] != "recent-run" {
		t.Fatalf("remaining events = %v", remaining)
	}
}

func TestPruneSupersededGeneratedAssetsRetiresOnlyReplacedGeneratorWork(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := Open(ctx, Config{DSN: testDSN(t)})
	if err != nil {
		t.Fatalf("open storage: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, CreateLibraryParams{Name: "Superseded assets"})
	if err != nil {
		t.Fatal(err)
	}
	job := func(key string, status JobStatus) Job {
		created, _, err := database.CreateJob(ctx, CreateJobParams{LibraryID: library.ID, Type: JobTypeSyntheticMedia,
			IdempotencyKey: key, MaxAttempts: 1, ProgressTotal: 1, ProgressUnit: "steps"})
		if err != nil {
			t.Fatal(err)
		}
		if status != JobQueued {
			if _, err := database.sql.ExecContext(ctx, database.bind(`UPDATE operational_jobs SET status=? WHERE id=?`),
				status, created.ID); err != nil {
				t.Fatal(err)
			}
		}
		return created
	}
	oldQueued, oldRunning, currentQueued := job("old-queued", JobQueued), job("old-running", JobRunning), job("current", JobQueued)

	// The assets' blob does not matter here, so foreign keys are relaxed on one connection.
	conn, err := database.sql.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `SET session_replication_role = replica`); err != nil {
		t.Fatal(err)
	}
	now := formatTime(time.Now())
	for _, asset := range []struct{ id, assetType, version, status, jobID string }{
		{"old-queued", "preview", "preview-video-v1", "pending", oldQueued.ID},
		{"old-running", "preview", "preview-video-v1", "pending", oldRunning.ID},
		{"old-failed", "perceptual_fingerprint", "perceptual-fingerprint-v3", "failed", ""},
		{"old-ready", "perceptual_fingerprint", "perceptual-fingerprint-v2", "ready", ""},
		{"current-queued", "preview", previewGeneratorVersion, "pending", currentQueued.ID},
		{"current-failed", "thumbnail", thumbnailGeneratorVersion, "failed", ""},
	} {
		var jobID any
		if asset.jobID != "" {
			jobID = asset.jobID
		}
		if _, err := conn.ExecContext(ctx, database.bind(`INSERT INTO generated_assets (id,library_id,blob_id,asset_type,
			generator_version,parameters_json,identity_digest,status,attempt_count,job_id,created_at,updated_at)
			VALUES (?,?,'blob',?,?,'{}',?,?,0,?,?,?)`), asset.id, library.ID, asset.assetType, asset.version,
			asset.id, asset.status, jobID, now, now); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := conn.ExecContext(ctx, `RESET session_replication_role`); err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()

	deleted, err := database.PruneSupersededGeneratedAssets(ctx, time.Now(), 100)
	if err != nil || deleted != 2 {
		t.Fatalf("pruned %d superseded assets, %v; want the queued and failed old assets", deleted, err)
	}
	var remaining []string
	rows, err := database.sql.QueryContext(ctx, `SELECT id FROM generated_assets ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		remaining = append(remaining, id)
	}
	if strings.Join(remaining, ",") != "current-failed,current-queued,old-ready,old-running" {
		t.Fatalf("remaining assets = %v", remaining)
	}
	for id, want := range map[string]JobStatus{oldQueued.ID: JobCancelled, oldRunning.ID: JobRunning,
		currentQueued.ID: JobQueued} {
		got, err := database.GetJob(ctx, library.ID, id)
		if err != nil || got.Status != want {
			t.Fatalf("job %s = %s, %v; want %s", id, got.Status, err, want)
		}
	}
	if _, err := database.PruneSupersededGeneratedAssets(ctx, time.Now(), 0); err == nil {
		t.Fatal("a zero batch was accepted")
	}
}
