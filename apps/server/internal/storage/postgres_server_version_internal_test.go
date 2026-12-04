package storage

import (
	"context"
	"database/sql"
	"os"
	"strconv"
	"testing"
)

// A gate run on a named PostgreSQL major proves it ran
// there. scripts/test-postgres.sh exports VELVET_TEST_POSTGRES_MAJOR from
// the image it starts (postgres:17.11-alpine names 17), and the server's
// own version must match. A server the caller supplied names no major.
func TestTheTestServerIsTheRequestedPostgreSQLMajor(t *testing.T) {
	t.Parallel()
	requested := os.Getenv("VELVET_TEST_POSTGRES_MAJOR")
	raw, err := sql.Open("pgx", testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	var version string
	var number int
	if err := raw.QueryRowContext(context.Background(),
		`SELECT current_setting('server_version'), current_setting('server_version_num')::int`).Scan(&version,
		&number); err != nil {
		t.Fatal(err)
	}
	t.Logf("test server: PostgreSQL %s", version)
	if requested == "" {
		t.Skip("VELVET_TEST_POSTGRES_MAJOR is not set: the caller supplied the server")
	}
	want, err := strconv.Atoi(requested)
	if err != nil {
		t.Fatalf("VELVET_TEST_POSTGRES_MAJOR=%q is not a major version", requested)
	}
	if major := number / 10000; major != want {
		t.Fatalf("the test server runs PostgreSQL %s (major %d), not the requested %d", version, major, want)
	}
}
