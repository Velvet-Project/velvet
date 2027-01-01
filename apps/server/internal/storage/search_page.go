package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5/pgconn"
)

var warnSearchMemory = sync.OnceFunc(func() {
	slog.Warn("PostgreSQL ran out of shared memory during search. Retrying without parallel workers. Give the PostgreSQL container at least 1 GiB of shared memory.")
})

// readSearchPage retries a text search once without parallel workers. Each
// call owns its transaction and releases the connection before the next one,
// even with a pool of one. Both attempts share the original deadline.
func readSearchPage[Page any](ctx context.Context, text bool, read func(serial bool) (Page, error)) (Page, error) {
	page, err := read(false)
	if !text || err == nil || ctx.Err() != nil || !searchSharedMemoryExhausted(err) {
		return page, err
	}
	warnSearchMemory()
	return read(true)
}

func searchSharedMemoryExhausted(err error) bool {
	// Neither a full disk nor a general out-of-memory error warrants a retry.
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return false
	}
	switch pgErr.Code {
	case "53100":
		return pgErr.File == "dsm_impl.c" || strings.Contains(pgErr.Message, "shared memory segment")
	case "53200":
		return pgErr.File == "dsm_impl.c"
	}
	return false
}

// searchesInOneProcess is whether a text search runs without parallel workers from the start, planned for its own words:
// one of scenes alone. Without a shared hash table each worker reads every match again, which slows down all others on
// the server. What is searched decides this, never the words.
func searchesInOneProcess(params SearchCatalogParams) bool {
	return params.TargetID == "" && len(params.Kinds) == 1 && params.Kinds[0] == DiscoveryScene
}

// Avoid parallel hash tables on the first attempt, keeping other plans
// available. On retry, even a cached generic plan must be rebuilt without
// workers. Reuse an existing browse snapshot if the page needs one.
func (database *Database) searchPageTx(ctx context.Context, tx *sql.Tx, serial bool) (*sql.Tx, error) {
	var err error
	setting := "SET LOCAL enable_parallel_hash = off"
	if serial {
		tx, err = database.sceneFilterTx(ctx, tx)
		setting = "SET LOCAL plan_cache_mode = force_custom_plan"
	} else if tx == nil {
		tx, err = database.sql.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	}
	if err != nil {
		return nil, fmt.Errorf("begin text search: %w", err)
	}
	if _, err := tx.ExecContext(ctx, setting); err != nil {
		_ = tx.Rollback()
		return nil, fmt.Errorf("configure text search: %w", err)
	}
	return tx, nil
}
