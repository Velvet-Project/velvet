package storage

import (
	"context"
	"database/sql"
	"slices"
	"testing"
	"time"
)

// deployedSchemaVersion is a released schema (integration through
// 20261114110000), on PostgreSQL 17.11. The gate runs this on 17 and 18, and
// TestTheTestServerIsTheRequestedPostgreSQLMajor proves which.
const deployedSchemaVersion int64 = 20261114110000

// migrationDeployedIntegration is the last migration of a released build.
const migrationDeployedIntegration = migrationGeneratedAssetCopyWaitIndex

// applyMigrationsThrough builds the schema and history an earlier build left
// at version through, by running the registry's prefix as that build's
// startup did. Repairs see a Database without migrations of their own.
func applyMigrationsThrough(t *testing.T, ctx context.Context, dsn string, through int64) {
	t.Helper()
	raw, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	earlier := &Database{sql: raw, dsn: dsn}
	tx, err := raw.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `CREATE TABLE schema_migrations (version BIGINT PRIMARY KEY,
		name VARCHAR(255) NOT NULL, applied_at VARCHAR(35) NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	for _, migration := range migrations {
		if migration.version > through {
			break
		}
		for _, statement := range migration.statements {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				t.Fatalf("apply migration %d: %v", migration.version, err)
			}
		}
		if migration.repair != nil {
			if err := migration.repair(ctx, earlier, tx); err != nil {
				t.Fatalf("repair migration %d: %v", migration.version, err)
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (version, name, applied_at) VALUES ($1, $2, $3)`,
			migration.version, migration.name, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

// A server at deployedSchemaVersion (on PostgreSQL 17.11)
// upgrades to this line. A database built by that schema's own migrations, holding a
// source, a scene's file, its inspection and a queued generated asset,
// opens without losing a row: the history it had is untouched, and the only
// migrations Open applies are the registry's after it
// (20261117090000 the first). It starts again without migrating.
// TestTheIntegrationSchemaUpgradesToTheDeoVRSchema covers the upgrade from the
// older released schema (20261113140000).
func TestTheDeployedPostgresSchemaUpgradesToThisLine(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn := emptyTestDSN(t)
	applyMigrationsThrough(t, ctx, dsn, migrationDeployedIntegration)

	raw, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	const (
		sourceID = "10000000-0000-4000-8000-0000000000a1"
		blobID   = "20000000-0000-4000-8000-0000000000a1"
		sceneID  = "30000000-0000-4000-8000-0000000000a1"
		assetID  = "40000000-0000-4000-8000-0000000000a1"
		stamp    = "2026-11-13T14:00:00Z"
	)
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO library_sources (id, name, name_key, kind, locator, locator_hash, enabled, created_at, updated_at)
			VALUES ($1, 'Deployed media', 'deployed media', 'filesystem', '/media/deployed', $2, TRUE, $3, $3)`,
			[]any{sourceID, "b0000000000000000000000000000000000000000000000000000000000000a1", stamp}},
		{`INSERT INTO library_source_memberships (library_id, source_id) VALUES ($1, $2)`, []any{defaultLibraryID, sourceID}},
		{`INSERT INTO media_blobs (id, sha256, size_bytes, created_at) VALUES ($1, $2, 1048576, $3)`,
			[]any{blobID, "c0000000000000000000000000000000000000000000000000000000000000a1", stamp}},
		{`INSERT INTO file_locations (id, library_id, source_id, blob_id, relative_path, path_hash, size_bytes,
			modified_at, observed_at, created_at, updated_at)
			VALUES ($1, $2, $3, $4, 'deployed.mp4', $5, 1048576, $6, $6, $6, $6)`,
			[]any{"50000000-0000-4000-8000-0000000000a1", defaultLibraryID, sourceID, blobID,
				"d0000000000000000000000000000000000000000000000000000000000000a1", stamp}},
		{`INSERT INTO media_inspections (blob_id, status, attempt_count, container, duration_ms, video_codec, width,
			height, frame_rate, audio_streams_json, hardware_acceleration_used, inspected_at, created_at, updated_at)
			VALUES ($1, 'completed', 1, 'mov,mp4', 60000, 'h264', 1920, 1080, '30000/1001', '[]', FALSE, $2, $2, $2)`,
			[]any{blobID, stamp}},
		{`INSERT INTO scenes (id, library_id, title, created_at, updated_at) VALUES ($1, $2, 'Deployed scene', $3, $3)`,
			[]any{sceneID, defaultLibraryID, stamp}},
		{`INSERT INTO generated_assets (id, library_id, blob_id, asset_type, generator_version, parameters_json,
			identity_digest, status, attempt_count, created_at, updated_at)
			VALUES ($1, $2, $3, 'thumbnail', '1', '{}', $4, 'pending', 0, $5, $5)`,
			[]any{assetID, defaultLibraryID, blobID, "e0000000000000000000000000000000000000000000000000000000000000a1", stamp}},
	} {
		if _, err := raw.ExecContext(ctx, statement.query, statement.args...); err != nil {
			t.Fatalf("seed the deployed schema: %v", err)
		}
	}
	var deployedVersion int64
	if err := raw.QueryRowContext(ctx, `SELECT MAX(version) FROM schema_migrations`).Scan(&deployedVersion); err != nil ||
		deployedVersion != deployedSchemaVersion {
		t.Fatalf("deployed schema version = %d, %v; want %d", deployedVersion, err, deployedSchemaVersion)
	}
	deployedHistory := migrationHistory(t, ctx, raw)

	database, err := Open(ctx, Config{DSN: dsn})
	if err != nil {
		t.Fatalf("upgrade the deployed schema: %v", err)
	}
	defer database.Close()
	if err := database.Ready(ctx); err != nil {
		t.Fatalf("upgraded database is not ready: %v", err)
	}
	upgradedHistory := migrationHistory(t, ctx, raw)
	for version, entry := range deployedHistory {
		if upgradedHistory[version] != entry {
			t.Fatalf("Open changed deployed migration %d: %q became %q", version, entry, upgradedHistory[version])
		}
	}
	for _, migration := range migrations {
		_, recorded := upgradedHistory[migration.version]
		if !recorded {
			t.Fatalf("Open did not apply migration %d", migration.version)
		}
	}
	if added := len(upgradedHistory) - len(deployedHistory); added != len(migrations)-len(deployedHistory) {
		t.Fatalf("Open recorded %d migrations, want only the %d after the deployed schema", added,
			len(migrations)-len(deployedHistory))
	}
	source, err := database.GetLibrarySource(ctx, sourceID)
	if err != nil || !source.Enabled || source.Locator != "/media/deployed" || source.DisabledReason != "" {
		t.Fatalf("source after upgrade = %+v, %v", source, err)
	}
	var (
		nominal               sql.NullString
		retryAfter            sql.NullString
		deferrals, reopens    sql.NullInt64
		inspectionStatus      string
		assetStatus, codec    string
		width, height, frames int64
	)
	if err := raw.QueryRowContext(ctx, `SELECT status, video_codec, width, height, nominal_frame_rate, retry_after,
		deferral_count FROM media_inspections WHERE blob_id = $1`, blobID).Scan(&inspectionStatus, &codec, &width,
		&height, &nominal, &retryAfter, &deferrals); err != nil {
		t.Fatal(err)
	}
	if inspectionStatus != "completed" || codec != "h264" || width != 1920 || height != 1080 || nominal.Valid ||
		retryAfter.Valid || (deferrals.Valid && deferrals.Int64 != 0) {
		t.Fatalf("inspection after upgrade: %s %s %dx%d nominal=%v retry=%v deferrals=%v", inspectionStatus, codec,
			width, height, nominal, retryAfter, deferrals)
	}
	if err := raw.QueryRowContext(ctx, `SELECT status, reopen_count FROM generated_assets WHERE id = $1`, assetID).
		Scan(&assetStatus, &reopens); err != nil || assetStatus != "pending" || (reopens.Valid && reopens.Int64 != 0) {
		t.Fatalf("generated asset after upgrade: %s reopens=%v, %v", assetStatus, reopens, err)
	}
	// The inspection, recorded before the nominal frame rate existed, is the
	// nominal frame rate backfill's first page.
	page, _, err := database.ListNominalFrameRateBackfillPage(ctx, NominalFrameRateBackfillCursor{}, 10)
	if err != nil || len(page) != 1 || page[0].BlobID != blobID {
		t.Fatalf("nominal frame rate backfill after upgrade = %+v, %v", page, err)
	}
	// Numeric scene IDs start for scenes that existed before them.
	number, err := database.EnsureSceneNumericID(ctx, sceneID)
	if err != nil || number < 1 {
		t.Fatalf("numeric id of a deployed scene = %d, %v", number, err)
	}
	if resolved, err := database.ResolveSceneNumericID(ctx, number); err != nil || resolved != sceneID {
		t.Fatalf("numeric id %d resolves to %q, %v", number, resolved, err)
	}
	if err := raw.QueryRowContext(ctx, `SELECT COUNT(*) FROM scenes WHERE id = $1`, sceneID).Scan(&frames); err != nil ||
		frames != 1 {
		t.Fatalf("deployed scene after upgrade: %d, %v", frames, err)
	}
	assertSceneDiscoveryRunsWork(t, ctx, database, raw, sceneID)
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, Config{DSN: dsn})
	if err != nil {
		t.Fatalf("restart the upgraded database: %v", err)
	}
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}
}

// An older release ran integration before the DeoVR schema was added. Its
// migration history must remain a complete prefix when that schema is installed.
func TestTheIntegrationSchemaUpgradesToTheDeoVRSchema(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	config := upgradeTestConfig(t)
	database, err := Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if database != nil {
			_ = database.Close()
		}
	}()
	library, err := database.CreateLibrary(ctx, CreateLibraryParams{Name: "Before DeoVR"})
	if err != nil {
		t.Fatal(err)
	}
	source, err := database.CreateLibrarySource(ctx, CreateLibrarySourceParams{
		LibraryID: library.ID, Name: "Media", Kind: LibrarySourceKindFilesystem,
		Locator: t.TempDir(), Enabled: true, VRLibrary: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Restore the schema and migration history the deployed build left.
	for _, statement := range []string{
		`DROP TABLE scene_numeric_ids`,
		`DROP INDEX media_inspections_nominal_frame_rate_backfill_idx`,
		`DROP INDEX generated_assets_waits`,
		`ALTER TABLE media_inspections DROP COLUMN nominal_frame_rate`,
		`ALTER TABLE media_inspections DROP COLUMN retry_after`,
		`ALTER TABLE media_inspections DROP COLUMN deferral_count`,
		`ALTER TABLE library_sources DROP COLUMN disabled_reason`,
		`ALTER TABLE generated_assets DROP COLUMN reopen_count`,
		`DELETE FROM schema_migrations WHERE version > 20261113140000`,
	} {
		if _, err := database.sql.ExecContext(ctx, statement); err != nil {
			t.Fatalf("restore deployed schema: %v", err)
		}
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = Open(ctx, config)
	if err != nil {
		t.Fatalf("upgrade deployed integration: %v", err)
	}
	got, err := database.GetLibrarySource(ctx, source.ID)
	if err != nil || !got.Enabled || !got.VRLibrary || got.Locator != source.Locator || got.DisabledReason != "" {
		t.Fatalf("source after upgrade = %+v, %v", got, err)
	}
	for _, query := range []string{
		`SELECT nominal_frame_rate, retry_after, deferral_count FROM media_inspections LIMIT 0`,
		`SELECT reopen_count FROM generated_assets LIMIT 0`,
		`SELECT numeric_id, scene_id FROM scene_numeric_ids LIMIT 0`,
	} {
		rows, err := database.sql.QueryContext(ctx, query)
		if err != nil {
			t.Fatalf("DeoVR schema unavailable: %v", err)
		}
		_ = rows.Close()
	}
	if err := migrate(ctx, database); err != nil {
		t.Fatalf("repeat startup migration: %v", err)
	}
}

// migrationHistory is schema_migrations as version -> "name applied_at".
func migrationHistory(t *testing.T, ctx context.Context, raw *sql.DB) map[int64]string {
	t.Helper()
	rows, err := raw.QueryContext(ctx, `SELECT version, name, applied_at FROM schema_migrations`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	history := map[int64]string{}
	for rows.Next() {
		var version int64
		var name, appliedAt string
		if err := rows.Scan(&version, &name, &appliedAt); err != nil {
			t.Fatal(err)
		}
		history[version] = name + " " + appliedAt
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return history
}

// assertSceneDiscoveryRunsWork checks, on an upgraded database, that a
// deployed scene's discovery run is recorded (20261117090000) and
// that pruning its job removes it.
func assertSceneDiscoveryRunsWork(t *testing.T, ctx context.Context, database *Database, raw *sql.DB, sceneID string) {
	t.Helper()
	provider, err := database.CreateMetadataProvider(ctx, CreateMetadataProviderParams{LibraryID: defaultLibraryID,
		Key: "stashdb", Name: "StashDB", Version: "stash-box-v1", Adapter: MetadataProviderAdapterPlugin,
		PluginID: MetadataStashBoxPluginID, ContentProfile: MetadataContentProfileAdult,
		Endpoint: "https://stashdb.example/graphql", AllowedFields: []string{"external_alias"}, RequestBudget: 25})
	if err != nil {
		t.Fatal(err)
	}
	job, _, err := database.CreateJob(ctx, CreateJobParams{LibraryID: defaultLibraryID, Type: JobTypeMetadataProvider,
		IdempotencyKey: "upgrade-discovery", MaxAttempts: 3, ProgressTotal: 1, ProgressUnit: "entity",
		RequestJSON: []byte(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	if err := database.RecordSceneMetadataDiscoveryRun(ctx, provider.ID, sceneID, job.ID); err != nil {
		t.Fatalf("record a deployed scene's discovery run after upgrade: %v", err)
	}
	count := func() int {
		var runs int
		if err := raw.QueryRowContext(ctx, `SELECT COUNT(*) FROM scene_metadata_discovery_runs WHERE scene_id = $1`,
			sceneID).Scan(&runs); err != nil {
			t.Fatal(err)
		}
		return runs
	}
	if runs := count(); runs != 1 {
		t.Fatalf("discovery runs after upgrade = %d; want 1", runs)
	}
	if _, err := raw.ExecContext(ctx, `DELETE FROM operational_jobs WHERE id = $1`, job.ID); err != nil {
		t.Fatal(err)
	}
	if runs := count(); runs != 0 {
		t.Fatalf("discovery runs after their job was pruned = %d; want 0", runs)
	}
}

// A database at the deployed schema (20261114110000) gains the scene
// discovery runs table once, and starts again without applying it twice.
func TestTheDeployedSchemaGainsSceneDiscoveryRuns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn := emptyTestDSN(t)
	applyMigrationsThrough(t, ctx, dsn, deployedSchemaVersion)
	// Discovery jobs the old scheduler queued, their targets already gone:
	// an older one carries its purpose
	// only in its actor. A finished one and a recurring one are not runs.
	raw, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	earlier := &Database{sql: raw, dsn: dsn}
	const sceneID = "30000000-0000-4000-8000-0000000000b1"
	if _, err := raw.ExecContext(ctx, `INSERT INTO scenes (id, library_id, title, created_at, updated_at)
		VALUES ($1, $2, 'Deployed scene', '2026-11-14T00:00:00Z', '2026-11-14T00:00:00Z')`, sceneID,
		defaultLibraryID); err != nil {
		t.Fatal(err)
	}
	provider, err := earlier.CreateMetadataProvider(ctx, CreateMetadataProviderParams{LibraryID: defaultLibraryID,
		Key: "stashdb", Name: "StashDB", Version: "stash-box-v1", Adapter: MetadataProviderAdapterPlugin,
		PluginID: MetadataStashBoxPluginID, ContentProfile: MetadataContentProfileAdult,
		Endpoint: "https://stashdb.example/graphql", AllowedFields: []string{"external_alias"}, RequestBudget: 25})
	if err != nil {
		t.Fatal(err)
	}
	jobs := map[string]string{}
	for name, request := range map[string]string{
		"typed":     `{"providerId":"` + provider.ID + `","entityId":"` + sceneID + `","actor":"system:stash-migration-discovery","purpose":"discovery","kind":"scene"}`,
		"older":     `{"providerId":"` + provider.ID + `","entityId":"` + sceneID + `","actor":"system:stash-migration-discovery"}`,
		"finished":  `{"providerId":"` + provider.ID + `","entityId":"` + sceneID + `","actor":"system:stash-migration-discovery","purpose":"discovery"}`,
		"recurring": `{"providerId":"` + provider.ID + `","entityId":"` + sceneID + `","actor":"system:metadata-refresh","purpose":"recurring"}`,
	} {
		job, _, err := earlier.CreateJob(ctx, CreateJobParams{LibraryID: defaultLibraryID, Type: JobTypeMetadataProvider,
			IdempotencyKey: "deployed-" + name, MaxAttempts: 3, ProgressTotal: 1, ProgressUnit: "entity",
			RequestJSON: []byte(request)})
		if err != nil {
			t.Fatal(err)
		}
		jobs[name] = job.ID
	}
	if _, err := raw.ExecContext(ctx, `UPDATE operational_jobs SET status='succeeded' WHERE id=$1`,
		jobs["finished"]); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		database, err := Open(ctx, Config{DSN: dsn})
		if err != nil {
			t.Fatalf("upgrade the deployed schema: %v", err)
		}
		var table, index sql.NullString
		if err := database.sql.QueryRowContext(ctx, `SELECT to_regclass('scene_metadata_discovery_runs')::text,
			to_regclass('scene_metadata_discovery_runs_scene_idx')::text`).Scan(&table, &index); err != nil ||
			!table.Valid || !index.Valid {
			t.Fatalf("discovery runs table %v, index %v, %v", table, index, err)
		}
		rows, err := database.sql.QueryContext(ctx, `SELECT job_id FROM scene_metadata_discovery_runs
			WHERE provider_id = $1 AND scene_id = $2 ORDER BY job_id`, provider.ID, sceneID)
		if err != nil {
			t.Fatalf("read the backfilled discovery runs: %v", err)
		}
		var backfilled []string
		for rows.Next() {
			var jobID string
			if err := rows.Scan(&jobID); err != nil {
				t.Fatal(err)
			}
			backfilled = append(backfilled, jobID)
		}
		rows.Close()
		want := []string{jobs["older"], jobs["typed"]}
		slices.Sort(want)
		if !slices.Equal(backfilled, want) {
			t.Fatalf("backfilled discovery runs = %v; want the two in flight %v", backfilled, want)
		}
		var applied int
		if err := database.sql.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE version = $1`,
			migrationSceneMetadataDiscoveryRuns).Scan(&applied); err != nil || applied != 1 {
			t.Fatalf("migration %d recorded %d times, %v", migrationSceneMetadataDiscoveryRuns, applied, err)
		}
		if err := database.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// A database that applied the earlier
// shape of 20261117090000 (one run per provider and scene, no cover_repull)
// is rebuilt by 20261118090000: runs keyed by job, its run kept, and the
// re-pull intent column added, so recording discovery runs never fails.
func TestAnEarlierDiscoveryRunsShapeIsRebuiltByJob(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn := emptyTestDSN(t)
	applyMigrationsThrough(t, ctx, dsn, deployedSchemaVersion)
	raw, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	earlier := &Database{sql: raw, dsn: dsn}
	const sceneID = "30000000-0000-4000-8000-0000000000c1"
	if _, err := raw.ExecContext(ctx, `INSERT INTO scenes (id, library_id, title, created_at, updated_at)
		VALUES ($1, $2, 'Earlier shape', '2026-11-17T00:00:00Z', '2026-11-17T00:00:00Z')`, sceneID,
		defaultLibraryID); err != nil {
		t.Fatal(err)
	}
	provider, err := earlier.CreateMetadataProvider(ctx, CreateMetadataProviderParams{LibraryID: defaultLibraryID,
		Key: "stashdb", Name: "StashDB", Version: "stash-box-v1", Adapter: MetadataProviderAdapterPlugin,
		PluginID: MetadataStashBoxPluginID, ContentProfile: MetadataContentProfileAdult,
		Endpoint: "https://stashdb.example/graphql", AllowedFields: []string{"external_alias"}, RequestBudget: 25})
	if err != nil {
		t.Fatal(err)
	}
	job, _, err := earlier.CreateJob(ctx, CreateJobParams{LibraryID: defaultLibraryID, Type: JobTypeMetadataProvider,
		IdempotencyKey: "earlier-shape", MaxAttempts: 3, ProgressTotal: 1, ProgressUnit: "entity",
		RequestJSON: []byte(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`CREATE TABLE scene_metadata_discovery_runs (provider_id VARCHAR(36) NOT NULL, scene_id VARCHAR(36) NOT NULL,
			job_id VARCHAR(36) NOT NULL, dispatched_at VARCHAR(35) NOT NULL, PRIMARY KEY (provider_id, scene_id),
			FOREIGN KEY (provider_id) REFERENCES metadata_providers(id) ON DELETE CASCADE,
			FOREIGN KEY (scene_id) REFERENCES scenes(id) ON DELETE CASCADE,
			FOREIGN KEY (job_id) REFERENCES operational_jobs(id) ON DELETE CASCADE)`,
		`CREATE INDEX scene_metadata_discovery_runs_job_idx ON scene_metadata_discovery_runs (job_id)`,
		`INSERT INTO scene_metadata_discovery_runs VALUES ('` + provider.ID + `', '` + sceneID + `', '` + job.ID +
			`', '2026-11-17T00:00:00Z')`,
		`INSERT INTO schema_migrations (version, name, applied_at)
			VALUES (20261117090000, 'Scene metadata discovery runs', '2026-11-17T00:00:00Z')`,
	} {
		if _, err := raw.ExecContext(ctx, statement); err != nil {
			t.Fatalf("build the earlier shape: %v", err)
		}
	}
	database, err := Open(ctx, Config{DSN: dsn})
	if err != nil {
		t.Fatalf("upgrade the earlier shape: %v", err)
	}
	defer database.Close()
	second, _, err := database.CreateJob(ctx, CreateJobParams{LibraryID: defaultLibraryID, Type: JobTypeMetadataProvider,
		IdempotencyKey: "after-upgrade", MaxAttempts: 3, ProgressTotal: 1, ProgressUnit: "entity",
		RequestJSON: []byte(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	if err := database.RecordSceneMetadataDiscoveryRun(ctx, provider.ID, sceneID, second.ID); err != nil {
		t.Fatalf("record a second run of the same scene after the upgrade: %v", err)
	}
	var runs int
	if err := raw.QueryRowContext(ctx, `SELECT COUNT(*) FROM scene_metadata_discovery_runs WHERE scene_id=$1`,
		sceneID).Scan(&runs); err != nil || runs != 2 {
		t.Fatalf("runs after the upgrade = %d, %v; want the earlier one kept and the new one beside it", runs, err)
	}
	var repull bool
	if err := raw.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.columns
		WHERE table_name='metadata_provider_refresh_targets' AND column_name='cover_repull')`).Scan(&repull); err != nil || !repull {
		t.Fatalf("cover_repull after the upgrade = %t, %v", repull, err)
	}
}
