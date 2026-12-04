package storage

import (
	"context"
	"database/sql"
	"strings"
	"testing"
)

// forceJITSQL makes PostgreSQL compile even a trivial query, so the test sees whether a read
// would JIT without needing a catalog large enough to cross the default thresholds.
var forceJITSQL = []string{
	`SET LOCAL jit_above_cost = 0`,
	`SET LOCAL jit_inline_above_cost = 0`,
	`SET LOCAL jit_optimize_above_cost = 0`,
}

// explainJSON returns a query's EXPLAIN ANALYZE in JSON (costs on, so a JIT section is printed).
func explainJSON(t *testing.T, ctx context.Context, tx *sql.Tx, query string) string {
	t.Helper()
	var plan string
	if err := tx.QueryRowContext(ctx, `EXPLAIN (ANALYZE, COSTS ON, FORMAT JSON) `+query).Scan(&plan); err != nil {
		t.Fatalf("explain: %v", err)
	}
	return plan
}

// Directory reads run without JIT. The video-filtered directory with a content
// category joins correlated resolved-gender checks whose estimated cost crosses the default JIT
// thresholds: at 26k performers PostgreSQL then spent about 520 ms compiling 187 functions for a
// read that executes in about 260 ms and returns 60 rows (the joined video
// query was slower than the two queries it replaced).
func TestEntityDirectoryReadsRunWithoutJIT(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := Open(ctx, upgradeTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	const probe = `SELECT COUNT(*) FROM catalog_entities`

	control, err := database.sql.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer control.Rollback()
	if _, err := control.ExecContext(ctx, `SET LOCAL jit = on`); err != nil {
		t.Fatal(err)
	}
	for _, statement := range forceJITSQL {
		if _, err := control.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if plan := explainJSON(t, ctx, control, probe); !strings.Contains(plan, `"JIT"`) {
		var available bool
		if err := control.QueryRowContext(ctx, `SELECT pg_jit_available()`).Scan(&available); err != nil {
			t.Fatal(err)
		}
		if !available {
			t.Skip("this PostgreSQL server was built without JIT")
		}
		t.Fatal("JIT control did not compile despite JIT being available")
	}

	if err := control.Rollback(); err != nil {
		t.Fatal(err)
	}
	// Exercise the per-query guard even though normal sessions default to JIT off.
	database.sql.SetMaxOpenConns(1)
	if _, err := database.sql.ExecContext(ctx, `SET jit = on`); err != nil {
		t.Fatal(err)
	}
	var plan string
	if err := database.directoryRead(ctx, func(tx *sql.Tx) error {
		for _, statement := range forceJITSQL {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return err
			}
		}
		plan = explainJSON(t, ctx, tx, probe)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(plan, `"JIT"`) {
		t.Fatalf("a directory read compiled with JIT:\n%s", plan)
	}
}
