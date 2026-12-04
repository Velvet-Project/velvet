package storage

import (
	"context"
	"database/sql"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func TestLegacyUserDataPendingRecognizesSubjectScopedTables(t *testing.T) {
	t.Parallel()
	for _, table := range []string{"home_rail_resume", "home_rail_favorites", "scene_resume", "scene_favorites"} {
		t.Run(table, func(t *testing.T) {
			ctx := context.Background()
			database, err := Open(ctx, Config{DSN: testDSN(t)})
			if err != nil {
				t.Fatal(err)
			}
			defer database.Close()
			for _, legacy := range []string{"home_rail_resume", "home_rail_favorites", "scene_resume", "scene_favorites"} {
				if _, err := database.sql.ExecContext(ctx, `DROP TABLE IF EXISTS `+legacy); err != nil {
					t.Fatal(err)
				}
			}
			assertPending := func(want bool) {
				t.Helper()
				pending, err := database.LegacyUserDataPending(ctx)
				if err != nil || pending != want {
					t.Fatalf("pending = %v, %v; want %v", pending, err, want)
				}
			}
			assertPending(false)
			// A populated unrelated shape must not be treated as subject-scoped
			// legacy data merely because its table name matches.
			for _, statement := range []string{
				`CREATE TABLE ` + table + ` (scene_id TEXT)`,
				`INSERT INTO ` + table + ` VALUES ('dummy-scene')`,
			} {
				if _, err := database.sql.ExecContext(ctx, statement); err != nil {
					t.Fatal(err)
				}
			}
			assertPending(false)
			if _, err := database.sql.ExecContext(ctx, `DROP TABLE `+table); err != nil {
				t.Fatal(err)
			}
			columns := `subject TEXT, library_id TEXT, scene_id TEXT, created_at TEXT`
			values := `'dummy-subject', 'dummy-library', 'dummy-scene', '2026-10-01T00:00:00Z'`
			if table == "home_rail_resume" || table == "scene_resume" {
				columns = `subject TEXT, library_id TEXT, scene_id TEXT, position_ms BIGINT, duration_ms BIGINT, updated_at TEXT`
				values = `'dummy-subject', 'dummy-library', 'dummy-scene', 10000, 60000, '2026-10-01T00:00:00Z'`
			}
			if _, err := database.sql.ExecContext(ctx, `CREATE TABLE `+table+` (`+columns+`)`); err != nil {
				t.Fatal(err)
			}
			assertPending(false)
			if _, err := database.sql.ExecContext(ctx, `INSERT INTO `+table+` VALUES (`+values+`)`); err != nil {
				t.Fatal(err)
			}
			assertPending(true)
			cancelled, cancel := context.WithCancel(ctx)
			cancel()
			if _, err := database.LegacyUserDataPending(cancelled); !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled inspection: %v", err)
			}
		})
	}
}

func TestUserDataHandoffFailurePreservesTables(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn := testDSN(t)
	seeded, err := Open(ctx, Config{DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	seedLegacyResumeRow(t, ctx, seeded)
	if err := seeded.Close(); err != nil {
		t.Fatal(err)
	}

	failed, err := Open(ctx, Config{DSN: dsn, UserDataExporter: func(context.Context, UserDataHandoff) error {
		return errors.New("plugin export failed")
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := failed.ReconcileUserDataHandoff(ctx); err == nil {
		t.Fatal("handoff without plugin acknowledgment must fail")
	}
	if err := failed.Close(); err != nil {
		t.Fatal(err)
	}
	assertLegacyResumePosition(t, ctx, dsn, 10000)

	var exported UserDataHandoff
	acknowledged, err := Open(ctx, Config{DSN: dsn, UserDataExporter: func(_ context.Context, handoff UserDataHandoff) error {
		exported = handoff
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := acknowledged.ReconcileUserDataHandoff(ctx); err != nil {
		t.Fatal(err)
	}
	if len(exported.Resume) != 1 || exported.Resume[0].Subject != "alice" || exported.Resume[0].PositionMS != 10000 {
		t.Fatalf("retry exported wrong data: %#v", exported)
	}
	var tables int
	if err := acknowledged.sql.QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.tables
		WHERE table_schema=current_schema() AND table_name='home_rail_resume'`).Scan(&tables); err != nil || tables != 0 {
		t.Fatalf("acknowledged table not dropped: %d %v", tables, err)
	}
	if err := acknowledged.ReconcileUserDataHandoff(ctx); err != nil {
		t.Fatal(err)
	}
	if err := acknowledged.Close(); err != nil {
		t.Fatal(err)
	}

	replayed, err := Open(ctx, Config{DSN: dsn, UserDataExporter: func(context.Context, UserDataHandoff) error {
		t.Fatal("completed handoff replayed")
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := replayed.ReconcileUserDataHandoff(ctx); err != nil {
		t.Fatal(err)
	}
	if err := replayed.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentUserDataHandoffExportsOnce(t *testing.T) {
	ctx := context.Background()
	dsn := testDSN(t)
	seeded, err := Open(ctx, Config{DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	seedLegacyResumeRow(t, ctx, seeded)
	if err := seeded.Close(); err != nil {
		t.Fatal(err)
	}

	var exports atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	exporter := func(context.Context, UserDataHandoff) error {
		if exports.Add(1) == 1 {
			close(started)
			<-release
		}
		return nil
	}
	first, err := Open(ctx, Config{DSN: dsn, UserDataExporter: exporter})
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := Open(ctx, Config{DSN: dsn, UserDataExporter: exporter})
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()

	failures := make(chan error, 2)
	go func() { failures <- first.ReconcileUserDataHandoff(ctx) }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("first handoff did not export")
	}
	go func() { failures <- second.ReconcileUserDataHandoff(ctx) }()
	time.Sleep(200 * time.Millisecond)
	close(release)
	for range 2 {
		select {
		case err := <-failures:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("handoff did not finish")
		}
	}
	if got := exports.Load(); got != 1 {
		t.Fatalf("concurrent handoffs exported %d times", got)
	}
	assertLegacyResumePosition(t, ctx, dsn, 0)
}

func assertLegacyResumePosition(t *testing.T, ctx context.Context, dsn string, want int64) {
	t.Helper()
	raw, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	var tables int
	if err := raw.QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.tables
		WHERE table_schema=current_schema() AND table_name='home_rail_resume'`).Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if want == 0 {
		if tables != 0 {
			t.Fatal("home_rail_resume still present")
		}
		return
	}
	var position int64
	if err := raw.QueryRowContext(ctx, `SELECT position_ms FROM home_rail_resume`).Scan(&position); err != nil || position != want {
		t.Fatalf("legacy resume = %d %v, want %d", position, err, want)
	}
}

// seedLegacyResumeRow stores a legacy resume row whose library and scene do
// not exist, as an old install could hold, with foreign keys relaxed for its
// one transaction.
func seedLegacyResumeRow(t *testing.T, ctx context.Context, database *Database) {
	t.Helper()
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SET LOCAL session_replication_role = replica`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO home_rail_resume (subject, library_id, scene_id, position_ms, duration_ms, updated_at)
		VALUES ('alice', 'library', 'scene', 10000, 60000, '2026-10-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}
