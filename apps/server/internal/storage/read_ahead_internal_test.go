package storage

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
)

// Core's connections read ahead where an older server is at its default, and leave alone what someone chose and what
// PostgreSQL 18 does by itself.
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
	var version int
	if err := admin.QueryRow(ctx, `SELECT setting,source,current_setting('server_version_num')::int FROM pg_settings
		WHERE name='effective_io_concurrency'`).Scan(&server, &source, &version); err != nil {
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
	want := "200"
	if version >= 180000 {
		want = server
	}
	if got := onCore(); got != want {
		t.Errorf("at the default of version %d, a connection has %s, want %s", version, got, want)
	}

	// Whatever version the tests run on: it counts as an older one when the limit lies above it.
	for _, set := range []struct {
		name          string
		pages, before int
		want          string
	}{
		{"a server from the limit on", 200, version, server},
		// As by a server that can't read ahead: the connection works on, with what it had.
		{"a refusal", 1_000_000, version + 1, server},
		{"a higher default", 0, version + 1, server},
		{"an older server", 200, version + 1, "200"},
	} {
		readAhead(ctx, admin, set.pages, set.before)
		var got string
		if err := admin.QueryRow(ctx, `SHOW effective_io_concurrency`).Scan(&got); err != nil || got != set.want {
			t.Errorf("after %s the connection has %s, %v, want %s", set.name, got, err, set.want)
		}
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
