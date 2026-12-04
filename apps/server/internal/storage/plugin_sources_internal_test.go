package storage

import (
	"context"
	"errors"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/pluginsources"
)

func TestOfficialPluginSourceRepairsPreviouslyDisabledState(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := Open(ctx, Config{DSN: testDSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := database.EnsureOfficialPluginSource(ctx, pluginsources.DefaultOfficialURL); err != nil {
		t.Fatal(err)
	}
	// This state was permitted before the official source became mandatory.
	if _, err := database.sql.ExecContext(ctx, `UPDATE plugin_sources SET enabled=FALSE WHERE id='official'`); err != nil {
		t.Fatal(err)
	}
	if err := database.EnsureOfficialPluginSource(ctx, pluginsources.DefaultOfficialURL); err != nil {
		t.Fatal(err)
	}
	sources, err := database.ListPluginSources(ctx)
	if err != nil || len(sources) != 1 || !sources[0].Enabled || !sources[0].Official {
		t.Fatalf("official source not restored: %#v %v", sources, err)
	}
	if _, err := database.SetPluginSourceEnabled(ctx, pluginsources.OfficialID, false); !errors.Is(err, pluginsources.ErrOfficial) {
		t.Fatalf("official source was disabled: %v", err)
	}
}
