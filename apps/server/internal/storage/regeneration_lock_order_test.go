package storage_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"
)

// waitForALockWaiter waits until a session other than this test's is
// waiting on a lock in dsn's database.
func waitForALockWaiter(t *testing.T, dsn string) {
	t.Helper()
	observer, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Error(err)
		return
	}
	defer func() { _ = observer.Close() }()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var waiting int
		if err := observer.QueryRow(`SELECT COUNT(*) FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&waiting); err != nil {
			t.Error(err)
			return
		}
		if waiting > 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Error("the cancellation never waited on the promotion's lock")
}

// A promotion (a person's regeneration that lost its race,
// promoteQueuedAsset) and a cancellation of the same queued job, interleaved
// so the cancellation runs while the promotion holds its first row lock,
// both finish: each takes the job before the asset, so PostgreSQL never
// aborts one as a deadlock.
func TestAPromotionAndACancellationNeverDeadlock(t *testing.T) {
	ctx := context.Background()
	database, dsn := storagetest.OpenDSN(t)
	libraryID, asset := failedThumbnailOn(t, database)
	_, background, _, err := database.RegenerateThumbnail(ctx, libraryID, asset.ID, "recovery", false)
	if err != nil {
		t.Fatal(err)
	}
	var cancellation sync.WaitGroup
	var cancelErr error
	reset := storage.SetPromoteAfterFirstLockForTest(func() {
		storage.SetPromoteAfterFirstLockForTest(nil)
		cancellation.Add(1)
		go func() {
			defer cancellation.Done()
			_, cancelErr = database.RequestJobCancellation(ctx, libraryID, background.ID)
		}()
		waitForALockWaiter(t, dsn)
	})
	defer reset()
	_, promoted, created, promoteErr := storage.PromoteQueuedAssetForTest(ctx, database, libraryID, asset.ID, "person")
	cancellation.Wait()
	for name, err := range map[string]error{"promotion": promoteErr, "cancellation": cancelErr} {
		if err != nil && strings.Contains(err.Error(), "deadlock") {
			t.Fatalf("the %s was aborted as a deadlock: %v", name, err)
		}
		if err != nil && !errors.Is(err, storage.ErrJobConflict) {
			t.Fatalf("the %s failed: %v", name, err)
		}
	}
	// One of them won, and the asset agrees: on the promoted job, or
	// canceled with the job the person canceled.
	current, err := database.GetGeneratedAsset(ctx, libraryID, asset.ID)
	if err != nil {
		t.Fatal(err)
	}
	switch {
	case created && cancelErr != nil:
		if current.Status != string(storage.GeneratedAssetPending) || current.JobID != promoted.ID {
			t.Fatalf("promotion won but the asset is %+v", current)
		}
	case !created && cancelErr == nil:
		if current.Status != string(storage.GeneratedAssetFailed) || current.Error.Code != "cancelled" {
			t.Fatalf("cancellation won but the asset is %+v", current)
		}
	default:
		t.Fatalf("promotion created=%t and cancellation %v: want exactly one to win", created, cancelErr)
	}
}

// A promotion that cannot lock its job reports
// the error; only a job that no longer exists is nothing to promote. Here
// another session holds the job's row lock until the promotion's deadline
// passes, as a deadlock abort or any other database error ends the lock.
func TestAPromotionReportsAFailureToLockItsJob(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, dsn := storagetest.OpenDSN(t)
	libraryID, asset := failedThumbnailOn(t, database)
	_, background, _, err := database.RegenerateThumbnail(ctx, libraryID, asset.ID, "recovery", false)
	if err != nil {
		t.Fatal(err)
	}
	holder, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Close() }()
	lock, err := holder.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Rollback() }()
	if _, err := lock.ExecContext(ctx, `SELECT 1 FROM operational_jobs WHERE id = $1 FOR UPDATE`,
		background.ID); err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	_, _, created, promoteErr := storage.PromoteQueuedAssetForTest(short, database, libraryID, asset.ID, "person")
	_ = lock.Rollback()
	if promoteErr == nil {
		t.Fatalf("a promotion that could not lock its job reported no error (created=%t)", created)
	}
	if current, err := database.GetGeneratedAsset(ctx, libraryID, asset.ID); err != nil ||
		current.JobID != background.ID || current.Status != string(storage.GeneratedAssetPending) {
		t.Fatalf("asset after the failed promotion = %+v, %v; want it on the background job", current, err)
	}
}

// finishedOrWaiting waits until done closes or a session other than this
// test's waits on a lock in dsn's database, whichever comes first.
func finishedOrWaiting(t *testing.T, dsn string, done <-chan struct{}) {
	t.Helper()
	observer, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Error(err)
		return
	}
	defer func() { _ = observer.Close() }()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-done:
			return
		default:
		}
		var waiting int
		if err := observer.QueryRow(`SELECT COUNT(*) FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&waiting); err != nil {
			t.Error(err)
			return
		}
		if waiting > 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Error("the attempt neither finished nor waited on a lock")
}

// A promotion and a worker starting its attempt on the
// same claimed job both finish. The attempt updates the asset and then
// inserts an attempt row whose foreign key takes KEY SHARE on the job; the
// promotion locks the job without blocking that, and leaves a job that is
// not queued before it locks the asset, so PostgreSQL never aborts one as a
// deadlock.
func TestAPromotionAndAnAttemptStartNeverDeadlock(t *testing.T) {
	ctx := context.Background()
	database, dsn := storagetest.OpenDSN(t)
	libraryID, asset := failedThumbnailOn(t, database)
	_, background, _, err := database.RegenerateThumbnail(ctx, libraryID, asset.ID, "recovery", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.ClaimGeneratedAsset(ctx, asset.ID, background.ID); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	var attemptErr error
	reset := storage.SetPromoteAfterFirstLockForTest(func() {
		storage.SetPromoteAfterFirstLockForTest(nil)
		go func() {
			defer close(done)
			attemptErr = database.StartGeneratedAssetAttempt(ctx, asset.ID, background.ID, "test", "test:software")
		}()
		finishedOrWaiting(t, dsn, done)
	})
	defer reset()
	_, _, created, promoteErr := storage.PromoteQueuedAssetForTest(ctx, database, libraryID, asset.ID, "person")
	<-done
	if promoteErr != nil || attemptErr != nil {
		t.Fatalf("promotion = %v, attempt start = %v; want both to finish", promoteErr, attemptErr)
	}
	if created {
		t.Fatal("a running job was promoted")
	}
}
