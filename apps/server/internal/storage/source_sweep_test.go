package storage_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// A save of an enabled source that read it enabled,
// paused while another request disabled it and a claim recorded a wait, and
// then enabled it again still resumes that wait: the transition is read from
// the source row locked in the save's own transaction.
func TestASaveThatRacesADisableStillResumes(t *testing.T) {
	ctx := context.Background()
	fixture := newSeekVideoFixture(t)
	legacy := enabledLegacySource(t, fixture, "1")
	clip, job, _, err := fixture.database.RequestClip(ctx, fixture.library.ID, legacy.blob, "race-save",
		storage.ClipParameters{Width: 640, Height: 360, DurationMS: 2000})
	if err != nil {
		t.Fatal(err)
	}
	raced := false
	reset := storage.SetUpdateSourceAfterReadForTest(func() {
		if raced {
			return
		}
		raced = true
		setSourceEnabled(t, fixture, legacy.source, false)
		if _, err := fixture.database.ClaimGeneratedAsset(ctx, clip.ID, job.ID); !errors.Is(err,
			storage.ErrGeneratedAssetSourceDisabled) {
			t.Errorf("claim while it was disabled = %v", err)
		}
	})
	_, err = fixture.database.UpdateLibrarySource(ctx, legacy.source.ID, storage.CreateLibrarySourceParams{
		Name: "Renamed", Kind: storage.LibrarySourceKindFilesystem, Locator: legacy.source.Locator,
		Enabled: true})
	reset()
	if err != nil {
		t.Fatal(err)
	}
	if queued, _ := assetQueued(t, fixture, clip.ID); !queued {
		status, code, _ := assetState(t, fixture, clip.ID)
		t.Fatalf("after the save enabled it again the clip is %s (%s); want it queued", status, code)
	}
}

// A copy published on enabled source B while a
// claim (which saw only A's copy, on disabled A) is deciding leaves the clip
// waiting; one sweep run queues it.
func TestASweepResumesACopyPublishedDuringAClaim(t *testing.T) {
	ctx := context.Background()
	fixture := newSeekVideoFixture(t)
	raw, bind := rawSQL(t, fixture)
	shared := newSharedBlob(t, fixture, "4")
	if _, err := raw.ExecContext(ctx, bind(`UPDATE file_locations SET available = FALSE WHERE source_id = ?`),
		shared.b.ID); err != nil {
		t.Fatal(err)
	}
	clip, job, _, err := fixture.database.RequestClip(ctx, fixture.library.ID, shared.blob, "published",
		storage.ClipParameters{Width: 640, Height: 360, DurationMS: 2000})
	if err != nil {
		t.Fatal(err)
	}
	setSourceEnabled(t, fixture, shared.a, false)
	_, claimErr, scanErr := claimDuring(t, fixture, clip.ID, job.ID, 500*time.Millisecond, func() error {
		_, err := raw.ExecContext(context.Background(), bind(`UPDATE file_locations SET available = TRUE
			WHERE source_id = ?`), shared.b.ID)
		return err
	})
	if scanErr != nil {
		t.Fatal(scanErr)
	}
	if claimErr != nil && !errors.Is(claimErr, storage.ErrGeneratedAssetSourceDisabled) {
		t.Fatalf("claim = %v", claimErr)
	}
	if _, err := fixture.database.ReconcileSourceWaits(ctx, 100); err != nil {
		t.Fatal(err)
	}
	if claimErr != nil {
		if queued, _ := assetQueued(t, fixture, clip.ID); !queued {
			t.Fatal("after one sweep the clip still waits although B, enabled, has a copy")
		}
	}
}

// A claim that finds no usable copy anywhere (a
// failed deletion took it and is putting it back) is retryable: the job is
// queued again for another attempt and the asset stays pending.
func TestAClaimThatLosesItsCopyMomentarilyIsRetried(t *testing.T) {
	ctx := context.Background()
	fixture := newSeekVideoFixture(t)
	raw, bind := rawSQL(t, fixture)
	legacy := enabledLegacySource(t, fixture, "5")
	clip, job, _, err := fixture.database.RequestClip(ctx, fixture.library.ID, legacy.blob, "momentary",
		storage.ClipParameters{Width: 640, Height: 360, DurationMS: 2000})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, bind(`UPDATE file_locations SET available = FALSE WHERE source_id = ?
		AND relative_path = 'legacy.mp4'`), legacy.source.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.database.ClaimJob(ctx, job.ID, "worker-momentary", time.Minute); err != nil {
		t.Fatal(err)
	}
	_, claimErr, restoreErr := claimDuring(t, fixture, clip.ID, job.ID, 500*time.Millisecond, func() error {
		_, err := raw.ExecContext(context.Background(), bind(`UPDATE file_locations SET available = TRUE
			WHERE source_id = ? AND relative_path = 'legacy.mp4'`), legacy.source.ID)
		return err
	})
	if restoreErr != nil {
		t.Fatal(restoreErr)
	}
	if !errors.Is(claimErr, storage.ErrGeneratedAssetNoReadableCopy) {
		t.Fatalf("claim with no copy anywhere = %v; want ErrGeneratedAssetNoReadableCopy", claimErr)
	}
	if _, err := fixture.database.RetryGeneratedAssetJob(ctx, job.ID, "worker-momentary", "source_unavailable",
		storage.GeneratedAssetFailureMessage("source_unavailable")); err != nil {
		t.Fatalf("retry the job of a claim that found no copy: %v", err)
	}
	if _, err := fixture.database.ReconcileSourceWaits(ctx, 100); err != nil {
		t.Fatal(err)
	}
	if queued, _ := assetQueued(t, fixture, clip.ID); !queued {
		status, code, _ := assetState(t, fixture, clip.ID)
		t.Fatalf("the clip is %s (%s); want it pending on its queued job", status, code)
	}
}

// A claim waits for its locks at most the claim
// lock timeout (PostgreSQL), and a timeout is a deferral: nothing recorded,
// no attempt spent.
func TestAClaimLockWaitIsBounded(t *testing.T) {
	ctx := context.Background()
	fixture := newSeekVideoFixture(t)
	raw, bind := rawSQL(t, fixture)
	legacy := enabledLegacySource(t, fixture, "6")
	clip, job, _, err := fixture.database.RequestClip(ctx, fixture.library.ID, legacy.blob, "bounded",
		storage.ClipParameters{Width: 640, Height: 360, DurationMS: 2000})
	if err != nil {
		t.Fatal(err)
	}
	reset := storage.SetClaimLockTimeoutForTest(50 * time.Millisecond)
	defer reset()
	hold, err := raw.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hold.ExecContext(ctx, bind(`SELECT id FROM library_sources WHERE id = ? FOR UPDATE`),
		legacy.source.ID); err != nil {
		_ = hold.Rollback()
		t.Fatal(err)
	}
	released := make(chan error, 1)
	go func() {
		time.Sleep(2 * time.Second)
		released <- hold.Rollback()
	}()
	start := time.Now()
	_, claimErr := fixture.database.ClaimGeneratedAsset(ctx, clip.ID, job.ID)
	elapsed := time.Since(start)
	<-released
	if !errors.Is(claimErr, storage.ErrGeneratedAssetClaimDeferred) || elapsed > time.Second {
		t.Fatalf("claim behind a stalled enable = %v after %s; want a deferral within the lock timeout", claimErr,
			elapsed)
	}
	if status, code, _ := assetState(t, fixture, clip.ID); status != "pending" || code != "" {
		t.Fatalf("after the deferral the clip is %s (%s); want it untouched", status, code)
	}
}

// A deferred generated-asset job goes back to the
// queue with its attempt given back and no error recorded.
func TestADeferredJobKeepsItsAttempts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newSeekVideoFixture(t)
	legacy := enabledLegacySource(t, fixture, "7")
	clip, job, _, err := fixture.database.RequestClip(ctx, fixture.library.ID, legacy.blob, "deferred",
		storage.ClipParameters{Width: 640, Height: 360, DurationMS: 2000})
	if err != nil {
		t.Fatal(err)
	}
	leased, err := fixture.database.ClaimJob(ctx, job.ID, "worker-deferred", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := fixture.database.DeferGeneratedAssetJob(ctx, job.ID, "worker-deferred"); err != nil {
		t.Fatal(err)
	}
	after, err := fixture.database.GetJob(ctx, fixture.library.ID, job.ID)
	if err != nil || after.Status != storage.JobQueued || after.Attempt != leased.Attempt-1 ||
		after.Error.Code != "" || after.LeaseOwner != "" {
		t.Fatalf("deferred job = %+v, %v; want it queued with attempt %d and no error", after, err,
			leased.Attempt-1)
	}
	if queued, _ := assetQueued(t, fixture, clip.ID); !queued {
		t.Fatal("the clip of a deferred job is not pending on it")
	}
}

// The sweep requeues exactly the waits that have a
// usable copy (as the claim reads one) on an enabled source, in batches, and
// resets nothing; a second run finds nothing.
func TestTheSweepRequeuesOnlyUsableWaits(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newSeekVideoFixture(t)
	raw, bind := rawSQL(t, fixture)
	update := func(query string, args ...any) {
		t.Helper()
		if _, err := raw.ExecContext(ctx, bind(query), args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	wait := func(blob, key string, attempts, reopens int) string {
		t.Helper()
		clip, _, _, err := fixture.database.RequestClip(ctx, fixture.library.ID, blob, key,
			storage.ClipParameters{Width: 640, Height: 360, DurationMS: 2000})
		if err != nil {
			t.Fatal(err)
		}
		update(`UPDATE generated_assets SET status = 'failed', error_code = 'source_disabled', attempt_count = ?,
			reopen_count = ? WHERE id = ?`, attempts, reopens, clip.ID)
		return clip.ID
	}
	legacy := enabledLegacySource(t, fixture, "8")
	usable := wait(legacy.blob, "usable", 4, 2)
	shared := newSharedBlob(t, fixture, "6")
	disabledOnly := wait(shared.blob, "disabled-only", 0, 0)
	setSourceEnabled(t, fixture, shared.a, false)
	setSourceEnabled(t, fixture, shared.b, false)
	archiveGone := wait(legacy.memberBlob, "archive-gone", 0, 0)
	// The member's only other copy is gone, and so is its archive.
	update(`UPDATE file_locations SET available = FALSE WHERE source_id = ? AND relative_path = ?`,
		fixture.source.ID, "member-8.mp4")
	update(`UPDATE file_locations SET available = FALSE WHERE source_id = ? AND relative_path = ?`,
		legacy.source.ID, "archive.zip")
	pending, pendingJob, _, err := fixture.database.RequestClip(ctx, fixture.library.ID, legacy.blob, "pending",
		storage.ClipParameters{Width: 320, Height: 180, DurationMS: 2000})
	if err != nil {
		t.Fatal(err)
	}
	requeued, err := fixture.database.ReconcileSourceWaits(ctx, 2)
	if err != nil || requeued != 1 {
		t.Fatalf("sweep requeued %d, %v; want exactly the usable wait", requeued, err)
	}
	if queued, attempts := assetQueued(t, fixture, usable); !queued || attempts != 4 {
		t.Fatalf("usable wait queued %v with %d attempts; want it queued, attempts kept", queued, attempts)
	}
	if resumed, err := fixture.database.GetGeneratedAsset(ctx, fixture.library.ID, usable); err != nil ||
		resumed.ReopenCount != 2 {
		t.Fatalf("usable wait reopen count = %d, %v; want it kept", resumed.ReopenCount, err)
	}
	for name, asset := range map[string]string{"a copy only on disabled sources": disabledOnly,
		"an archive member whose archive is gone": archiveGone} {
		if status, code, _ := assetState(t, fixture, asset); status != "failed" || code != "source_disabled" {
			t.Errorf("%s: %s (%s); want it still waiting", name, status, code)
		}
	}
	if _, _, current := assetState(t, fixture, pending.ID); current != pendingJob.ID {
		t.Error("the sweep touched a pending asset")
	}
	if again, err := fixture.database.ReconcileSourceWaits(ctx, 2); err != nil || again != 0 {
		t.Fatalf("a second sweep requeued %d, %v; want none", again, err)
	}
}

// What a resume counts as a usable copy is what a
// claim reads: an archive member counts only while its archive file is
// available too.
func TestAResumeNeedsTheArchiveFileToo(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newSeekVideoFixture(t)
	raw, bind := rawSQL(t, fixture)
	legacy := enabledLegacySource(t, fixture, "9")
	if _, err := raw.ExecContext(ctx, bind(`UPDATE file_locations SET available = FALSE WHERE source_id = ?
		AND relative_path = ?`), fixture.source.ID, "member-9.mp4"); err != nil {
		t.Fatal(err)
	}
	clip, job, _, err := fixture.database.RequestClip(ctx, fixture.library.ID, legacy.memberBlob, "member",
		storage.ClipParameters{Width: 640, Height: 360, DurationMS: 2000})
	if err != nil {
		t.Fatal(err)
	}
	setSourceEnabled(t, fixture, legacy.source, false)
	if _, err := fixture.database.ClaimGeneratedAsset(ctx, clip.ID, job.ID); !errors.Is(err,
		storage.ErrGeneratedAssetSourceDisabled) {
		t.Fatalf("claim = %v", err)
	}
	if _, err := raw.ExecContext(ctx, bind(`UPDATE file_locations SET available = FALSE WHERE source_id = ?
		AND relative_path = ?`), legacy.source.ID, "archive.zip"); err != nil {
		t.Fatal(err)
	}
	setSourceEnabled(t, fixture, legacy.source, true)
	if status, code, current := assetState(t, fixture, clip.ID); status != "failed" ||
		code != "source_disabled" || current != job.ID {
		t.Fatalf("after enabling it the member's clip is %s (%s) on job %s; want it still waiting (its "+
			"archive is gone)", status, code, current)
	}
}
