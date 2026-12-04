package storage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestPerformerIdentityQueueMovesContendedHeadBehindOtherWork(t *testing.T) {
	fixture := newSplitFixture(t)
	db, ctx := fixture.database, fixture.ctx
	library, err := db.CreateLibrary(ctx, CreateLibraryParams{Name: "Other library"})
	if err != nil {
		t.Fatal(err)
	}
	later, err := db.CreateCatalogEntity(ctx, CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: CatalogEntityPerformer, Name: "Later performer",
	})
	if err != nil {
		t.Fatal(err)
	}
	fixture.sql(`INSERT INTO performer_identity_checks (entity_id, queued_at) VALUES (?,?), (?,?)`,
		fixture.entity, fixture.now(), later.ID, fixture.now())
	lock, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback()
	if err := db.lockLibraryIdentitiesTx(ctx, lock, defaultLibraryID); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	if checked, err := db.ReconcileQueuedPerformerIdentities(ctx, 2); err != nil || checked != 1 {
		t.Fatalf("checked %d, %v; want the other library checked despite the locked head", checked, err)
	}
	if got := logs.String(); !strings.Contains(got, "level=DEBUG msg=\"performer identity check will retry\"") ||
		strings.Contains(got, "level=WARN") {
		t.Fatalf("expected contention to log one debug retry, got %s", got)
	}
	var attempts int
	var retryAt string
	if err := db.sql.QueryRowContext(ctx, db.bind(`SELECT attempts, retry_at FROM performer_identity_checks
		WHERE entity_id=?`), fixture.entity).Scan(&attempts, &retryAt); err != nil || attempts != 0 || retryAt <= formatTime(time.Now().UTC()) {
		t.Fatalf("expected a delayed retry with no attempt charged, got %d, %q, %v", attempts, retryAt, err)
	}
	fixture.sql(`UPDATE performer_identity_checks SET retry_at='' WHERE entity_id=?`, fixture.entity)
	if err := lock.Rollback(); err != nil {
		t.Fatal(err)
	}
	if checked, err := db.ReconcileQueuedPerformerIdentities(ctx, 2); err != nil || checked != 1 {
		t.Fatalf("checked %d, %v; want the requeued head checked after unlocking", checked, err)
	}
}

func TestPerformerIdentityQueueRequeuesAfterCheckDeadline(t *testing.T) {
	t.Parallel()
	fixture := newSplitFixture(t)
	db, ctx := fixture.database, fixture.ctx
	fixture.sql(`INSERT INTO performer_identity_checks (entity_id, queued_at) VALUES (?,?)`, fixture.entity, fixture.now())
	lock, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback()
	if _, err := lock.ExecContext(ctx, `LOCK TABLE catalog_entity_aliases IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	check, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	if checked, err := db.ReconcileQueuedPerformerIdentities(check, 1); err != nil || checked != 0 {
		t.Fatalf("checked %d, %v; want the timed-out check requeued", checked, err)
	}
	var attempts int
	if err := db.sql.QueryRowContext(ctx, db.bind(`SELECT attempts FROM performer_identity_checks WHERE entity_id=?`),
		fixture.entity).Scan(&attempts); err != nil || attempts != 1 {
		t.Fatalf("requeued attempts %d, %v; want one failed attempt", attempts, err)
	}
	if err := lock.Rollback(); err != nil {
		t.Fatal(err)
	}
	if checked, err := db.ReconcileQueuedPerformerIdentities(ctx, 1); err != nil || checked != 1 {
		t.Fatalf("checked %d, %v; want the timed-out performer checked after unlocking", checked, err)
	}
}

func TestPerformerIdentityQueueKeepsRetryCountWhenRequeuedDuringAFailingCheck(t *testing.T) {
	fixture := newSplitFixture(t)
	db, ctx := fixture.database, fixture.ctx
	fixture.sql(`INSERT INTO performer_identity_checks (entity_id, queued_at, attempts, retry_at) VALUES (?,?,?,?)`,
		fixture.entity, fixture.now(), 2, "")
	lock, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback()
	if _, err := lock.ExecContext(ctx, `LOCK TABLE catalog_entity_aliases IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	// A provider apply queues the performer again while its check is stuck on the lock.
	queued := make(chan error, 1)
	go func() {
		time.Sleep(150 * time.Millisecond)
		_, err := db.sql.ExecContext(ctx, db.bind(`INSERT INTO performer_identity_checks (entity_id, queued_at) VALUES (?,?)`),
			fixture.entity, fixture.now())
		queued <- err
	}()
	check, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	if checked, err := db.ReconcileQueuedPerformerIdentities(check, 1); err != nil || checked != 0 {
		t.Fatalf("checked %d, %v; want the failing check requeued", checked, err)
	}
	if err := <-queued; err != nil {
		t.Fatal(err)
	}
	var rows, attempts int
	var retryAt string
	if err := db.sql.QueryRowContext(ctx, db.bind(`SELECT COUNT(*), MAX(attempts), MAX(retry_at) FROM performer_identity_checks
		WHERE entity_id=?`), fixture.entity).Scan(&rows, &attempts, &retryAt); err != nil {
		t.Fatal(err)
	}
	if rows != 1 || attempts != 3 || retryAt <= formatTime(time.Now().UTC()) {
		t.Fatalf("queue rows %d attempts %d retry_at %q; want one row, three attempts, a future retry", rows, attempts, retryAt)
	}
	if err := lock.Rollback(); err != nil {
		t.Fatal(err)
	}
	// The delay holds: a newer request does not start the performer early.
	fixture.sql(`INSERT INTO performer_identity_checks (entity_id, queued_at) VALUES (?,?)`, fixture.entity, fixture.now())
	if checked, err := db.ReconcileQueuedPerformerIdentities(ctx, 1); err != nil || checked != 0 {
		t.Fatalf("checked %d, %v; want the performer to wait out its retry delay", checked, err)
	}
}

func TestPerformerIdentityQueueIgnoresAStaleFinisher(t *testing.T) {
	t.Parallel()
	fixture := newSplitFixture(t)
	db, ctx := fixture.database, fixture.ctx
	fixture.sql(`INSERT INTO performer_identity_checks (entity_id, queued_at) VALUES (?,?)`, fixture.entity, fixture.now())
	var first int64
	if err := db.sql.QueryRowContext(ctx, db.bind(`SELECT seq FROM performer_identity_checks WHERE entity_id=?`),
		fixture.entity).Scan(&first); err != nil {
		t.Fatal(err)
	}
	failed := errors.New("check failed")
	// Two workers read the same row; the first settles it with a retry.
	if err := db.finishQueuedPerformerIdentityCheck(ctx, fixture.entity, first, first, 0, performerIdentityLockNowait, failed); err != nil {
		t.Fatal(err)
	}
	fixture.sql(`UPDATE performer_identity_checks SET attempts=? WHERE entity_id=?`, 3, fixture.entity)
	// The stale one, failing or succeeding, must leave the newer retry alone.
	for _, checkErr := range []error{failed, nil} {
		if err := db.finishQueuedPerformerIdentityCheck(ctx, fixture.entity, first, first+1000, 0, performerIdentityLockNowait, checkErr); err != nil {
			t.Fatal(err)
		}
		var rows, attempts int
		if err := db.sql.QueryRowContext(ctx, db.bind(`SELECT COUNT(*), MAX(attempts) FROM performer_identity_checks
			WHERE entity_id=?`), fixture.entity).Scan(&rows, &attempts); err != nil {
			t.Fatal(err)
		}
		if rows != 1 || attempts != 3 {
			t.Fatalf("after a stale finisher (err %v): rows %d attempts %d; want the newer retry kept as is", checkErr, rows, attempts)
		}
	}
}

// A real metadata apply waiting for the library blocks the drain before the drain can
// claim even one check.
func TestPerformerIdentityQueueYieldsToWaitingApplyUntilQuiet(t *testing.T) {
	fixture := newConcurrencyFixture(t)
	db, ctx := fixture.database, fixture.ctx
	fixture.performer("queued-performer", "Queued")
	fixture.sql(`INSERT INTO performer_identity_checks (entity_id, queued_at) VALUES (?,?)`, "queued-performer", fixture.now())
	holder, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback()
	if err := db.lockLibraryIdentitiesTx(ctx, holder, defaultLibraryID); err != nil {
		t.Fatal(err)
	}
	applyCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	applied := make(chan error, 1)
	go func() {
		_, err := db.AccumulateMetadataClaims(applyCtx, fixture.providers["stashdb"], "queued-performer", []ProviderMetadataClaim{{
			Field: "external_alias", ValueJSON: json.RawMessage(`{"namespace":"stashdb","externalId":"new-id"}`),
			EvidenceJSON: json.RawMessage(`{}`), Confidence: 1, Authority: 100, ObservedAt: time.Now().UTC(),
		}})
		applied <- err
	}()
	fixture.waitForLockWait("UPDATE libraries SET updated_at%")
	assertDeferred := func() {
		t.Helper()
		if checked, err := db.ReconcileQueuedPerformerIdentities(ctx, 1); err != nil || checked != 0 {
			t.Fatalf("checked %d, %v; want the drain to yield", checked, err)
		}
		var attempts int
		if err := db.sql.QueryRowContext(ctx, `SELECT MAX(attempts) FROM performer_identity_checks`).Scan(&attempts); err != nil || attempts != 0 {
			t.Fatalf("the deferred drain touched the queue: attempts %d, %v", attempts, err)
		}
	}
	assertDeferred()
	if err := holder.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := <-applied; err != nil {
		t.Fatal(err)
	}
	assertDeferred()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		checked, err := db.ReconcileQueuedPerformerIdentities(ctx, 1)
		if err != nil {
			t.Fatal(err)
		}
		if checked == 1 {
			return
		}
	}
	t.Fatal("the drain did not start once the library went quiet")
}

func TestPerformerIdentityQueueMakesProgressInABusyLibraryOncePerWindow(t *testing.T) {
	fixture := newConcurrencyFixture(t)
	db, ctx := fixture.database, fixture.ctx
	fixture.performer("first-performer", "First")
	fixture.performer("second-performer", "Second")
	fixture.sql(`INSERT INTO performer_identity_checks (entity_id, queued_at) VALUES (?,?), (?,?)`,
		"first-performer", fixture.now(), "second-performer", fixture.now())
	activity := &db.metadataApplyActivity
	finish := activity.begin(defaultLibraryID)
	defer finish()
	activity.mu.Lock()
	library := activity.libraries[defaultLibraryID]
	library.deferredSince = time.Now().Add(-performerIdentityMaxDeferral)
	activity.libraries[defaultLibraryID] = library
	activity.mu.Unlock()

	holder, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback()
	if err := db.lockLibraryIdentitiesTx(ctx, holder, defaultLibraryID); err != nil {
		t.Fatal(err)
	}
	type result struct {
		checked int
		err     error
	}
	drained := make(chan result, 1)
	go func() {
		checked, err := db.ReconcileQueuedPerformerIdentities(ctx, 2)
		drained <- result{checked, err}
	}()
	fixture.waitForLockWait("SELECT id FROM libraries WHERE id=%FOR NO KEY UPDATE")
	if checked, err := db.ReconcileQueuedPerformerIdentities(ctx, 2); err != nil || checked != 0 {
		t.Fatalf("concurrent pass checked %d, %v; want one fallback in flight", checked, err)
	}
	if err := holder.Rollback(); err != nil {
		t.Fatal(err)
	}
	if result := <-drained; result.err != nil || result.checked != 1 {
		t.Fatalf("busy-library fallback checked %d, %v; want one check", result.checked, result.err)
	}
	if checked, err := db.ReconcileQueuedPerformerIdentities(ctx, 2); err != nil || checked != 0 {
		t.Fatalf("checked %d, %v; want the next pass to defer again", checked, err)
	}
}

func TestPerformerIdentityQueueRetriesStarvedLibraryAfterLockTimeout(t *testing.T) {
	fixture := newConcurrencyFixture(t)
	db, ctx := fixture.database, fixture.ctx
	fixture.performer("queued-performer", "Queued")
	fixture.sql(`INSERT INTO performer_identity_checks (entity_id, queued_at, attempts) VALUES (?,?,?)`,
		"queued-performer", fixture.now(), 2)
	activity := &db.metadataApplyActivity
	finish := activity.begin(defaultLibraryID)
	defer finish()
	starvedSince := time.Now().Add(-performerIdentityMaxDeferral)
	activity.mu.Lock()
	library := activity.libraries[defaultLibraryID]
	library.deferredSince = starvedSince
	activity.libraries[defaultLibraryID] = library
	activity.mu.Unlock()

	// The drain and its queue writes have just one connection available besides
	// the held transaction, so a driver disconnect changes the backend PID.
	db.sql.SetMaxOpenConns(2)
	holder, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback()
	if err := db.lockLibraryIdentitiesTx(ctx, holder, defaultLibraryID); err != nil {
		t.Fatal(err)
	}
	backendPID := func() int {
		t.Helper()
		var pid int
		if err := db.sql.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
			t.Fatal(err)
		}
		return pid
	}
	pid := backendPID()

	for pass := 1; pass <= 2; pass++ {
		started := time.Now()
		if checked, err := db.ReconcileQueuedPerformerIdentities(ctx, 1); err != nil || checked != 0 {
			t.Fatalf("pass %d checked %d, %v; want a lock race", pass, checked, err)
		}
		if waited := time.Since(started); waited < performerIdentityLockWaitBudget {
			t.Errorf("pass %d waited %v; want the bounded lock wait to expire", pass, waited)
		}
		if got := backendPID(); got != pid {
			t.Errorf("pass %d discarded the backend connection: got PID %d, want %d", pass, got, pid)
		}
		var attempts int
		var retryAt string
		if err := db.sql.QueryRowContext(ctx, `SELECT attempts, retry_at FROM performer_identity_checks`).Scan(&attempts, &retryAt); err != nil ||
			attempts != 2 || retryAt > formatTime(time.Now().UTC()) {
			t.Fatalf("pass %d: attempts %d, retry at %q, %v; want the next pass eligible with both attempts kept", pass, attempts, retryAt, err)
		}
		activity.mu.Lock()
		deferredSince := activity.libraries[defaultLibraryID].deferredSince
		activity.mu.Unlock()
		if !deferredSince.Equal(starvedSince) {
			t.Errorf("pass %d reset the deferral clock before a performer was checked", pass)
		}
	}
	if err := holder.Rollback(); err != nil {
		t.Fatal(err)
	}
	if checked, err := db.ReconcileQueuedPerformerIdentities(ctx, 1); err != nil || checked != 1 {
		t.Fatalf("next pass after unlocking checked %d, %v; want the still-starved performer checked", checked, err)
	}
}
