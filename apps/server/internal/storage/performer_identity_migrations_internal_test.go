package storage

import (
	"context"
	"testing"
)

// performerIdentityMigrations are the performer identity work's migrations.
var performerIdentityMigrations = []int64{migrationPerformerIdentity, migrationPerformerIdentityChecks,
	migrationPerformerIdentityBackfill, migrationPerformerSplits, migrationRetiredProviderIDs,
	migrationPerformerIdentityActions}

// The original performer identity migrations follow the schema that preceded
// their release. Later additive migrations may follow that release.
func TestPerformerIdentityMigrationsFollowPriorSchema(t *testing.T) {
	t.Parallel()
	ours := map[int64]bool{}
	for _, version := range performerIdentityMigrations {
		ours[version] = true
	}
	registered, landed := map[int64]bool{}, int64(0)
	for _, item := range migrations {
		if item.version > migrationPerformerIdentityActions {
			break
		}
		registered[item.version] = true
		if !ours[item.version] {
			landed = max(landed, item.version)
		}
	}
	previous := landed
	for _, version := range performerIdentityMigrations {
		if version <= previous || !registered[version] {
			t.Fatalf("performer identity migration %d: registered, in order, and after every other migration (%d)", version, landed)
		}
		previous = version
	}
}

// A database at an earlier schema (20261119200000) upgrades to this line: Open applies
// the performer identity migrations after it and records them.
func TestAnEarlierSchemaUpgradesWithThePerformerIdentityMigrations(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn := emptyTestDSN(t)
	applyMigrationsThrough(t, ctx, dsn, migrationGeneratedAssetImageTone)
	database, err := Open(ctx, Config{DSN: dsn})
	if err != nil {
		t.Fatalf("open the earlier schema: %v", err)
	}
	defer database.Close()
	for _, version := range performerIdentityMigrations {
		var applied bool
		if err := database.sql.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE version = $1)`,
			version).Scan(&applied); err != nil || !applied {
			t.Fatalf("migration %d applied = %v (%v)", version, applied, err)
		}
	}
}
