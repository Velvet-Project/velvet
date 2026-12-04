package storage

import (
	"context"
	"net/url"
	"testing"
)

func TestPostgresDisablesJITOnEveryPooledConnection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn, err := url.Parse(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	params := dsn.Query()
	params.Set("jit", "on")
	dsn.RawQuery = params.Encode()
	database, err := OpenMetadataMaintenance(ctx, dsn.String())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	for range 2 {
		conn, err := database.sql.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		var jit string
		if err := conn.QueryRowContext(ctx, "SHOW jit").Scan(&jit); err != nil || jit != "off" {
			t.Errorf("pooled connection JIT = %q, %v", jit, err)
		}
	}
}
