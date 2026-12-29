package storage

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
)

// Core's connections read ahead where the server is at its default, and leave alone what someone chose.
func TestConnectionsReadAhead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn := testDSN(t)
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = admin.Close(ctx) }()
	var server, source string
	if err := admin.QueryRow(ctx, `SELECT setting,source FROM pg_settings WHERE name='effective_io_concurrency'`).Scan(&server, &source); err != nil {
		t.Fatal(err)
	}
	if source != "default" {
		t.Skipf("the test server sets effective_io_concurrency itself (%s)", source)
	}
	onCore := func() (setting string) {
		t.Helper()
		database, err := Open(ctx, Config{DSN: dsn})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = database.Close() }()
		if err := database.sql.QueryRow(`SHOW effective_io_concurrency`).Scan(&setting); err != nil {
			t.Fatal(err)
		}
		return setting
	}
	if got := onCore(); got != "200" {
		t.Errorf("at the server's default, a connection has %s, want 200", got)
	}

	// Refused, as by a server that can't read ahead: the connection works on, with what it had.
	readAhead(ctx, admin, 1_000_000)
	var got string
	if err := admin.QueryRow(ctx, `SHOW effective_io_concurrency`).Scan(&got); err != nil || got != server {
		t.Errorf("after a refusal the connection has %s, %v, want %s", got, err, server)
	}
	// Never lowered.
	readAhead(ctx, admin, 0)
	if err := admin.QueryRow(ctx, `SHOW effective_io_concurrency`).Scan(&got); err != nil || got != server {
		t.Errorf("a higher default became %s, %v, want %s", got, err, server)
	}

	for _, chosen := range []string{"1", "300"} {
		if _, err := admin.Exec(ctx, `DO $$ BEGIN EXECUTE format('ALTER DATABASE %I SET effective_io_concurrency='||'`+chosen+`',current_database()); END $$`); err != nil {
			t.Fatal(err)
		}
		if got := onCore(); got != chosen {
			t.Errorf("the operator chose %s, a connection has %s", chosen, got)
		}
	}
}
