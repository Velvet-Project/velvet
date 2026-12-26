package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"
)

// searchReadLimits bound what a search spends on the queued search documents before it reads. Past any of
// them it reads the documents as they are, and the background refresh takes the queue. The documents only
// say which words a scene or a name holds: what a result shows, and whether it may be shown, is read live.
type searchReadLimits struct {
	// total is the time for all of it: waiting for a refresh that runs, every lock wait, and the search's
	// own batches. PostgreSQL enforces it, so nothing runs on after it.
	total time.Duration
	// queue is the most queued rows a search refreshes itself: what the background refresh takes in one
	// batch. A longer queue would use up the time of one search after another, so none of them takes or
	// waits for the refresh lock then.
	queue int
	// batch is how many rows of each queue one transaction takes, so a search that runs out of time keeps
	// what it finished.
	batch int
	// retry is how long searches leave the queue alone after one ran out of time, so that they do not start
	// and cancel the same work over and over and the background refresh gets the lock. A background refresh
	// that finds the queue empty ends the pause. Each server pauses for itself.
	retry time.Duration
}

var defaultSearchReadLimits = searchReadLimits{total: 500 * time.Millisecond, queue: searchDirtyBatch, batch: 100, retry: 2 * time.Second}

// errSearchReadTimeout is a refresh that used up its time between two statements.
var errSearchReadTimeout = errors.New("search document refresh ran out of time")

// queuedSearchDocumentsSQL counts the rows of both queues, and stops at limit, so a long queue costs no more.
func queuedSearchDocumentsSQL(limit string) string {
	return `(SELECT COUNT(*) FROM (SELECT 1 FROM entity_search_dirty UNION ALL SELECT 1 FROM scene_search_dirty
		LIMIT ` + limit + `) queued)`
}

// refreshSearchDocumentsForRead refreshes what writes queued, so a search finds an edit made just before it.
func (database *Database) refreshSearchDocumentsForRead(ctx context.Context) error {
	var queued int
	if err := database.sql.QueryRowContext(ctx, `SELECT `+queuedSearchDocumentsSQL("$1::bigint"),
		database.searchReads.queue+1).Scan(&queued); err != nil {
		return fmt.Errorf("read queued search documents: %w", err)
	}
	return database.refreshQueuedForRead(ctx, queued)
}

// refreshQueuedForRead is refreshSearchDocumentsForRead for a search that has counted the queue.
func (database *Database) refreshQueuedForRead(ctx context.Context, queued int) error {
	limits := database.searchReads
	if queued == 0 || queued > limits.queue || time.Now().UnixNano() < database.searchReadRetryAt.Load() {
		return nil
	}
	until := time.Now().Add(limits.total)
	// Each batch waits for a refresh that runs: it may have begun before the search's own write committed.
	for taken := 0; taken <= limits.queue; {
		batch, err := database.refreshSearchBatchRetrying(ctx, searchBatch{size: limits.batch, until: until})
		switch {
		case err == nil && batch == 0:
			return nil
		case err == nil:
			taken += int(batch)
		case ctx.Err() == nil && (errors.Is(err, errSearchReadTimeout) || statementTimedOut(err)):
			database.searchReadRetryAt.Store(time.Now().Add(limits.retry).UnixNano())
			database.logSearchReadsOldDocuments(err)
			return nil
		case ctx.Err() == nil && (lockNotAvailable(err) || deadlockDetected(err)):
			database.logSearchReadsOldDocuments(err)
			return nil
		default:
			return err
		}
	}
	return nil
}

// logSearchReadsOldDocuments logs once a minute: a slow refresh stops many searches.
func (database *Database) logSearchReadsOldDocuments(err error) {
	now := time.Now().UnixNano()
	if last := database.searchDrainWaitLogged.Load(); now-last >= int64(time.Minute) &&
		database.searchDrainWaitLogged.CompareAndSwap(last, now) {
		slog.Warn("searches read their documents before their refresh finished", "error", err)
	}
}

// boundSearchStatement stops the transaction's next statement, and its lock waits, at until. PostgreSQL
// cancels only the statement, so the transaction rolls back and the connection stays usable; a context
// deadline would close the connection and leave the statement running.
func boundSearchStatement(ctx context.Context, tx *sql.Tx, until time.Time) error {
	if until.IsZero() {
		return nil
	}
	left := time.Until(until).Milliseconds()
	if left < 1 {
		return errSearchReadTimeout
	}
	if _, err := tx.ExecContext(ctx, `SELECT set_config('statement_timeout', $1, TRUE)`, strconv.FormatInt(left, 10)); err != nil {
		return fmt.Errorf("bound search document refresh: %w", err)
	}
	return nil
}
