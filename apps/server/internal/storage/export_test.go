package storage

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// CurrentSchemaVersion exposes the registry head to external tests.
const CurrentSchemaVersion = currentSchemaVersion

// SetProviderAliasRecordBudgetForTest bounds the provider records alias
// details describe, until reset is called.
func SetProviderAliasRecordBudgetForTest(budget int) (reset func()) {
	previous := providerAliasRecordBudget
	providerAliasRecordBudget = budget
	return func() { providerAliasRecordBudget = previous }
}

// SetEntityClaimEvidenceForTest overwrites the evidence of an entity's
// claims of one field, bypassing the JSON validation every writer applies,
// to stand for rows written before it existed.
func SetEntityClaimEvidenceForTest(database *Database, entityID, field, evidence string) error {
	_, err := database.sql.ExecContext(context.Background(), database.bind(`UPDATE relational_metadata_claims
		SET evidence_json=? WHERE entity_id=? AND field_name=?`), evidence, entityID, field)
	return err
}

// SetSchemaVersionForTest forgets every migration after version, so the next
// Open replays them on the existing schema.
func SetSchemaVersionForTest(database *Database, version int64) error {
	_, err := database.sql.ExecContext(context.Background(),
		database.bind(`DELETE FROM schema_migrations WHERE version > ?`), version)
	return err
}

// SetRepairFingerprintAfterReadForTest runs hook between a fingerprint
// repair's read of its asset and the transaction that records and queues
// it, until reset is called.
func SetRepairFingerprintAfterReadForTest(hook func()) (reset func()) {
	repairFingerprintAfterRead = hook
	return func() { repairFingerprintAfterRead = nil }
}

// SetProcessingPolicyBeforeWriteForTest runs hook between a processing
// policy update's read and its write, until reset is called.
func SetProcessingPolicyBeforeWriteForTest(hook func()) (reset func()) {
	processingPolicyBeforeWrite = hook
	return func() { processingPolicyBeforeWrite = nil }
}

// SetClaimAfterLocationsForTest runs hook in a generated-asset claim that
// found nothing readable, before it locks the asset's sources, until reset.
func SetClaimAfterLocationsForTest(hook func()) (reset func()) {
	claimAfterLocations = hook
	return func() { claimAfterLocations = nil }
}

// SetRequeueAfterListForTest runs hook after an enable lists the generated
// assets it queues again, before it queues any, until reset is called.
func SetRequeueAfterListForTest(hook func(ids []string)) (reset func()) {
	requeueAfterList = hook
	return func() { requeueAfterList = nil }
}

// SetClaimLockTimeoutForTest bounds a claim's lock wait, until reset.
func SetClaimLockTimeoutForTest(timeout time.Duration) (reset func()) {
	previous := claimLockTimeout
	claimLockTimeout = timeout
	return func() { claimLockTimeout = previous }
}

// SetUpdateSourceAfterReadForTest runs hook in UpdateLibrarySource after it
// reads the source and before its transaction, until reset.
func SetUpdateSourceAfterReadForTest(hook func()) (reset func()) {
	updateSourceAfterRead = hook
	return func() { updateSourceAfterRead = nil }
}

// SetClaimResolutionClockForTest fixes the clock Claim Resolution evaluates
// provider expiry against.
func SetClaimResolutionClockForTest(database *Database, now func() time.Time) {
	database.claimClock = now
}

// ForgetNameMatchKeysForTest returns the database to how an upgrade finds it:
// no entity or AKA match key and no finished backfill.
func ForgetNameMatchKeysForTest(database *Database) error {
	for _, statement := range []string{`UPDATE catalog_entities SET match_key=NULL`,
		`DELETE FROM metadata_claim_match_keys`, `DELETE FROM metadata_override_match_keys`} {
		if _, err := database.sql.Exec(statement); err != nil {
			return err
		}
	}
	if _, err := database.sql.Exec(database.bind(`DELETE FROM server_settings WHERE key=? OR key LIKE ?`),
		nameMatchKeysReadySetting, nameMatchKeyCursorSetting("%")); err != nil {
		return err
	}
	database.nameKeysReady.Store(false)
	return nil
}

// ForgetSceneTitleReconciliationForTest returns the database to how an
// upgrade finds it: no finished or running provider scene title pass.
func ForgetSceneTitleReconciliationForTest(database *Database) error {
	_, err := database.sql.Exec(database.bind(`DELETE FROM server_settings WHERE key=? OR key=?`),
		sceneTitlesReadySetting, sceneTitlesCursorSetting)
	return err
}

// ReconcileSceneTitlesAgainForTest runs a full provider scene title pass even
// when one has finished.
func ReconcileSceneTitlesAgainForTest(ctx context.Context, database *Database) (int, error) {
	if err := ForgetSceneTitleReconciliationForTest(database); err != nil {
		return 0, err
	}
	result, err := database.ReconcileUntouchedSceneProviderTitles(ctx, 0)
	return result.Changed, err
}

// RunSlowSceneTitleStatementForTest runs a statement that takes far longer
// than the batch deadline inside a title pass batch's transaction, then
// releases the transaction, and returns the statement's error. It shows the
// deadline interrupting a running statement on either driver.
func RunSlowSceneTitleStatementForTest(ctx context.Context, database *Database) error {
	tx, work, release, err := database.beginSceneTitleTx(ctx)
	if err != nil {
		return err
	}
	defer release()
	var count int64
	return tx.QueryRowContext(work, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n
		WHERE i < 2000000000) SELECT COUNT(*) FROM n`).Scan(&count)
}

// RunSlowStreamingSceneTitleQueryForTest reads, as a title pass batch reads,
// a query whose first row comes at once and whose second row takes far
// longer than the batch deadline, then releases the transaction, and returns
// the read's error.
func RunSlowStreamingSceneTitleQueryForTest(ctx context.Context, database *Database) error {
	tx, work, release, err := database.beginSceneTitleTx(ctx)
	if err != nil {
		return err
	}
	defer release()
	return database.eachRowTx(work, tx, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n
		WHERE i < 2000000000) SELECT i FROM n WHERE i = 1 OR i = 2000000000`, nil,
		func(rows *sql.Rows) (bool, error) {
			var value int64
			return true, rows.Scan(&value)
		})
}

// SceneProviderClaimCountForTest counts a scene's stored provider claims of
// one field.
func SceneProviderClaimCountForTest(database *Database, sceneID, field string) (int, error) {
	var count int
	err := database.sql.QueryRow(database.bind(`SELECT COUNT(*) FROM scene_provider_metadata_claims
		WHERE scene_id=? AND field_name=?`), sceneID, field).Scan(&count)
	return count, err
}

// SetSceneTitleBatchDeadlineForTest sets a title pass batch's execution
// deadline until the test ends.
func SetSceneTitleBatchDeadlineForTest(t interface{ Cleanup(func()) }, deadline time.Duration) {
	previous := sceneTitleBatchDeadline
	sceneTitleBatchDeadline = deadline
	t.Cleanup(func() { sceneTitleBatchDeadline = previous })
}

// SetSceneTitleBatchCommittedForTest hears each committed provider scene
// title batch; nil removes it.
func SetSceneTitleBatchCommittedForTest(hook func(from, to string, changed int)) {
	sceneTitleBatchCommitted = hook
}

// WriteSceneTitleAsLegacyForTest sets a scene's title without touching it, as
// an earlier publication rule left it.
func WriteSceneTitleAsLegacyForTest(database *Database, sceneID, title string) error {
	_, err := database.sql.Exec(database.bind(`UPDATE scenes SET title=? WHERE id=?`), title, sceneID)
	return err
}

// SetSceneTitleChosenForTest runs hook after a scene's title is chosen and
// before it is written; nil removes it.
func SetSceneTitleChosenForTest(hook func(sceneID, title string)) {
	sceneTitleChosen = hook
}

// SetSceneTitleLockTimeoutForTest bounds a title pass batch's PostgreSQL
// lock waits; zero restores the default.
func SetSceneTitleLockTimeoutForTest(timeout time.Duration) {
	if timeout == 0 {
		timeout = 10 * time.Second
	}
	sceneTitleLockTimeout = timeout
}

// HoldLibraryIdentityLockForTest takes a library's identity lock on a
// separate connection, as a long apply would, until release is called.
func HoldLibraryIdentityLockForTest(database *Database, libraryID string) (func(), error) {
	other, err := sql.Open("pgx", database.dsn)
	if err != nil {
		return nil, err
	}
	tx, err := other.Begin()
	if err != nil {
		_ = other.Close()
		return nil, err
	}
	if _, err := tx.Exec(database.bind(`UPDATE libraries SET updated_at=updated_at WHERE id=?`), libraryID); err != nil {
		_ = tx.Rollback()
		_ = other.Close()
		return nil, err
	}
	return func() {
		_ = tx.Rollback()
		_ = other.Close()
	}, nil
}

// SetSceneTitleClaimBudgetForTest sets the title claims one pass batch may
// publish from until the test ends.
func SetSceneTitleClaimBudgetForTest(t interface{ Cleanup(func()) }, budget int) {
	previous := sceneTitleClaimBudget
	sceneTitleClaimBudget = budget
	t.Cleanup(func() { sceneTitleClaimBudget = previous })
}

// SceneTitleCursorForTest is the running title pass's stored cursor.
func SceneTitleCursorForTest(ctx context.Context, database *Database) (string, error) {
	value, _, err := database.ServerSetting(ctx, sceneTitlesCursorSetting)
	return value, err
}

// SetNameMatchKeyPageReadForTest runs hook inside each backfill batch, after
// it read its page and before it writes; nil removes it.
func SetNameMatchKeyPageReadForTest(hook func(phase string)) {
	nameMatchKeyPageRead = hook
}

// TableIndexNamesForTest lists a table's secondary indexes, sorted, leaving
// out primary keys.
func TableIndexNamesForTest(database *Database, table string) ([]string, error) {
	query := `SELECT indexname FROM pg_indexes WHERE schemaname=current_schema() AND tablename=$1
		AND indexname NOT LIKE '%_pkey' ORDER BY indexname`
	rows, err := database.sql.Query(query, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	names := []string{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		names = append(names, name)
	}
	return names, rows.Err()
}

// EntityMatchKeyForTest is an entity's stored match key.
func EntityMatchKeyForTest(database *Database, entityID string) (string, error) {
	var key sql.NullString
	err := database.sql.QueryRow(database.bind(`SELECT match_key FROM catalog_entities WHERE id=?`), entityID).Scan(&key)
	return key.String, err
}

// MissingNameMatchKeysForTest counts entities without a match key and aliases
// claims and overrides without AKA keys.
func MissingNameMatchKeysForTest(database *Database) (int, error) {
	var missing int
	err := database.sql.QueryRow(`SELECT
		(SELECT COUNT(*) FROM catalog_entities WHERE match_key IS NULL) +
		(SELECT COUNT(*) FROM relational_metadata_claims c WHERE c.field_name='aliases'
			AND NOT EXISTS (SELECT 1 FROM metadata_claim_match_keys k WHERE k.claim_id=c.id)) +
		(SELECT COUNT(*) FROM metadata_overrides o WHERE o.field_name='aliases'
			AND NOT EXISTS (SELECT 1 FROM metadata_override_match_keys k WHERE k.override_id=o.id))`).Scan(&missing)
	return missing, err
}

// SetAssistedSceneClaimRankForTest rewrites the authority and creation time of
// the assisted scene claim identified by its scene, field and evidence digest.
// Assisted apply always writes authority 10 at the wall clock, so ranking
// characterization needs to place claims explicitly.
func SetAssistedSceneClaimRankForTest(database *Database, sceneID, field, evidenceDigest string, authority int64,
	createdAt time.Time) error {
	result, err := database.sql.Exec(database.bind(`UPDATE scene_metadata_claims SET authority=?, created_at=?
		WHERE scene_id=? AND field_name=? AND evidence_digest=?`), authority, formatTime(createdAt), sceneID, field,
		evidenceDigest)
	if err != nil {
		return err
	}
	if affected, err := result.RowsAffected(); err != nil || affected != 1 {
		return fmt.Errorf("rank assisted scene claim: %d rows, %v", affected, err)
	}
	return nil
}

// DisableMetadataProviderForTest turns a provider off. Only a connection
// upsert disables a provider in production, which a library-scoped test
// cannot drive.
func DisableMetadataProviderForTest(database *Database, providerID string) error {
	_, err := database.sql.Exec(database.bind(`UPDATE metadata_providers SET enabled=? WHERE id=?`), false, providerID)
	return err
}

// SeedSceneForTest inserts a bare scene so library-wide enrollment has a
// scene to page over.
func SeedSceneForTest(database *Database, libraryID string) error {
	_, err := SeedLibrarySceneForTest(database, libraryID)
	return err
}

// SeedLibrarySceneForTest inserts a bare scene and returns its ID.
func SeedLibrarySceneForTest(database *Database, libraryID string) (string, error) {
	sceneID, err := newUUID()
	if err != nil {
		return "", err
	}
	now := formatTime(time.Now().UTC())
	_, err = database.sql.Exec(database.bind(`INSERT INTO scenes (id,library_id,title,created_at,updated_at)
		VALUES (?,?,?,?,?)`), sceneID, libraryID, "Scene", now, now)
	return sceneID, err
}

// MetadataRefreshTargetsForTest lists, per provider ID, the entity IDs that
// have a refresh target of purpose in libraryID, sorted.
func MetadataRefreshTargetsForTest(database *Database, libraryID, purpose string) (map[string][]string, error) {
	rows, err := database.sql.Query(database.bind(`SELECT provider_id,entity_id FROM metadata_provider_refresh_targets
		WHERE library_id=? AND purpose=? ORDER BY provider_id,entity_id`), libraryID, purpose)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	targets := map[string][]string{}
	for rows.Next() {
		var providerID, entityID string
		if err := rows.Scan(&providerID, &entityID); err != nil {
			return nil, err
		}
		targets[providerID] = append(targets[providerID], entityID)
	}
	return targets, rows.Err()
}

// metadataRefreshBackfillTables names each provider backfill a library
// refresh can queue.
var metadataRefreshBackfillTables = map[string]string{
	"refresh":   "metadata_provider_refresh_backfills",
	"gallery":   "metadata_provider_gallery_backfills",
	"discovery": "metadata_provider_discovery_backfills",
}

// ClearMetadataRefreshBackfillsForTest removes every queued provider
// backfill, so a test sees only what the next refresh queues and not the
// enrollment that creating or enabling a provider already did.
func ClearMetadataRefreshBackfillsForTest(database *Database) error {
	for _, table := range metadataRefreshBackfillTables {
		if _, err := database.sql.Exec(`DELETE FROM ` + table); err != nil {
			return err
		}
	}
	return nil
}

// MetadataRefreshBackfillsForTest lists, per backfill kind (refresh,
// gallery, discovery), the provider IDs queued for libraryID, sorted.
func MetadataRefreshBackfillsForTest(database *Database, libraryID string) (map[string][]string, error) {
	queued := map[string][]string{}
	for kind, table := range metadataRefreshBackfillTables {
		rows, err := database.sql.Query(database.bind(`SELECT provider_id FROM `+table+
			` WHERE library_id=? ORDER BY provider_id`), libraryID)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var providerID string
			if err := rows.Scan(&providerID); err != nil {
				_ = rows.Close()
				return nil, err
			}
			queued[kind] = append(queued[kind], providerID)
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
	}
	return queued, nil
}

// AttachSceneIdentityForTest attaches a provider identity to a scene the way
// a completed provider run does.
func AttachSceneIdentityForTest(database *Database, namespace, externalID, sceneID string) error {
	tx, err := database.sql.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := database.attachSceneIdentityTx(context.Background(), tx, namespace, externalID, sceneID); err != nil {
		return err
	}
	return tx.Commit()
}

// ClearMetadataRefreshTargetsForTest removes every refresh target of
// libraryID, so a test sees only what the next hint queues.
func ClearMetadataRefreshTargetsForTest(database *Database, libraryID string) error {
	_, err := database.sql.Exec(database.bind(`DELETE FROM metadata_provider_refresh_targets WHERE library_id=?`), libraryID)
	return err
}

// MoveBlobIntoArchiveForTest makes blobID available only as a member of a
// new archive in sourceID: its own file locations become unavailable, and an
// available archive member location names it. It returns that member
// location's ID.
func MoveBlobIntoArchiveForTest(database *Database, libraryID, sourceID, blobID string) (string, error) {
	now := formatTime(time.Now().UTC())
	ids := make([]string, 4)
	for index := range ids {
		id, err := newUUID()
		if err != nil {
			return "", err
		}
		ids[index] = id
	}
	archiveBlobID, archiveLocationID, imageID, memberID := ids[0], ids[1], ids[2], ids[3]
	digest := fmt.Sprintf("%064s", strings.ReplaceAll(archiveBlobID, "-", ""))
	statements := []struct {
		query string
		args  []any
	}{
		{`UPDATE file_locations SET available=? WHERE blob_id=? AND library_id=?`, []any{false, blobID, libraryID}},
		{`INSERT INTO media_blobs (id,sha256,size_bytes,created_at) VALUES (?,?,?,?)`,
			[]any{archiveBlobID, digest, 100, now}},
		{`INSERT INTO file_locations (id,library_id,source_id,blob_id,relative_path,path_hash,size_bytes,
			modified_at,observed_at,created_at,updated_at,available) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
			[]any{archiveLocationID, libraryID, sourceID, archiveBlobID, "archive-" + archiveBlobID + ".zip", digest,
				100, now, now, now, now, true}},
		{`INSERT INTO catalog_images (id,library_id,blob_id,blob_sha256,identity_namespace,identity_key,title,
			description,width,height,created_at,updated_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
			[]any{imageID, libraryID, blobID, digest, "test", imageID, "Member", "", 1, 1, now, now}},
		{`INSERT INTO archive_image_locations (id,library_id,source_id,archive_location_id,archive_blob_id,
			member_blob_id,image_id,member_path,member_path_hash,size_bytes,position,available,observed_at,last_scan_id)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			[]any{memberID, libraryID, sourceID, archiveLocationID, archiveBlobID, blobID, imageID, "member.mp4",
				digest, 100, 0, true, now, "test"}},
	}
	for _, statement := range statements {
		if _, err := database.sql.Exec(database.bind(statement.query), statement.args...); err != nil {
			return "", fmt.Errorf("move blob into archive: %w", err)
		}
	}
	return memberID, nil
}

// ForgetSceneLinkSourcesForTest returns scene links to their state before
// link provenance: no recorded source, and the source inference
// not yet run.
func ForgetSceneLinkSourcesForTest(database *Database) error {
	for _, statement := range []string{
		`DELETE FROM metadata_provider_relationship_ownership WHERE target_kind='scene'`,
		`DELETE FROM catalog_manual_relationship_authority WHERE target_kind='scene'`,
		`UPDATE scene_link_source_inference SET after_scene_id='', completed_at=''`,
	} {
		if _, err := database.sql.Exec(statement); err != nil {
			return err
		}
	}
	return nil
}

// AddSceneRelationshipForTest links an entity to a scene directly, as data
// from before one studio per scene was enforced may hold.
func AddSceneRelationshipForTest(database *Database, sceneID, entityID string) error {
	_, err := database.sql.Exec(database.bind(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position)
		VALUES (?,?,0)`), sceneID, entityID)
	return err
}

// RestartSceneLinkInferenceForTest makes the source inference run again over
// every scene, keeping the sources already recorded.
func RestartSceneLinkInferenceForTest(database *Database) error {
	_, err := database.sql.Exec(`UPDATE scene_link_source_inference SET after_scene_id='', completed_at=''`)
	return err
}

// SetSceneLinkInferenceInsideBatchForTest runs hook inside each inference
// batch's locked transaction, after its reads and before its writes.
func SetSceneLinkInferenceInsideBatchForTest(hook func()) { sceneLinkInferenceInsideBatch = hook }

// RecordSceneLinkRemovalOnlyForTest records a manual removal and nothing
// else, as a scene combine leaves one beside a live link.
func RecordSceneLinkRemovalOnlyForTest(database *Database, sceneID, entityID string) error {
	_, err := database.sql.Exec(database.bind(`INSERT INTO catalog_manual_relationship_rejections
		(extension_id,target_kind,target_id,entity_id,created_at) VALUES ('*','scene',?,?,?)`), sceneID, entityID,
		formatTime(time.Now().UTC()))
	return err
}

// SetSceneLinkInferenceBeforeBatchForTest runs hook before each inference
// batch's transaction, where a concurrent apply could land.
func SetSceneLinkInferenceBeforeBatchForTest(hook func()) { sceneLinkInferenceBeforeBatch = hook }

// SetArchiveMemberAvailableForTest marks one archive member location
// available or not.
func SetArchiveMemberAvailableForTest(database *Database, memberLocationID string, available bool) error {
	_, err := database.sql.Exec(database.bind(`UPDATE archive_image_locations SET available=? WHERE id=?`),
		available, memberLocationID)
	return err
}

// OfflineGrantRowCounts counts an account's stored grant rows and revocation records.
func (database *Database) OfflineGrantRowCounts(t interface{ Fatal(...any) }, account string) (grants, revocations int) {
	for table, target := range map[string]*int{"offline_grants": &grants, "offline_grant_series": &revocations} {
		if err := database.sql.QueryRowContext(context.Background(), database.bind(`SELECT COUNT(*) FROM `+table+` WHERE account_id=?`), account).Scan(target); err != nil {
			t.Fatal(err)
		}
	}
	return grants, revocations
}

// FailLogoutRevocationAfterClaim makes logout revocations fail between the
// token id claim and the revocation until the returned function restores them.
func FailLogoutRevocationAfterClaim(err error) func() {
	logoutRevocationFault = func() error { return err }
	return func() { logoutRevocationFault = nil }
}

// CurrentProjectionExpectationForTest reads what a reviewer of a
// presentation's projection evidence sees now.
func (database *Database) CurrentProjectionExpectationForTest(ctx context.Context,
	presentationID string) (ProjectionEvidenceExpectation, error) {
	current, err := database.readProjection(ctx, database.sql, presentationID, "")
	if err != nil {
		return ProjectionEvidenceExpectation{}, err
	}
	return ProjectionEvidenceExpectation{Revision: current.revision()}, nil
}

// ReviewCurrentProjectionEvidenceForTest reviews the evidence a reviewer
// sees now.
func (database *Database) ReviewCurrentProjectionEvidenceForTest(ctx context.Context, presentationID,
	status string) error {
	expected, err := database.CurrentProjectionExpectationForTest(ctx, presentationID)
	if err != nil {
		return err
	}
	return database.ReviewProjectionEvidence(ctx, presentationID, status, expected)
}

// QueueVRReevaluationForTest queues scenes for VR re-evaluation in its own
// transaction, as a merge does.
func (database *Database) QueueVRReevaluationForTest(ctx context.Context, sceneIDs ...string) error {
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := database.queueVRReevaluationTx(ctx, tx, sceneIDs); err != nil {
		return err
	}
	return tx.Commit()
}

// SetVRProjectionAfterReadForTest runs hook after a projection read and
// before it returns, until the returned function restores it.
func SetVRProjectionAfterReadForTest(hook func()) func() {
	vrProjectionAfterRead = hook
	return func() { vrProjectionAfterRead = nil }
}

// SetVRDrainAgeLimitForTest sets how long the oldest request waits before a
// drain pass waits for the VR layout lock, until the returned function
// restores it.
func SetVRDrainAgeLimitForTest(limit time.Duration) func() {
	previous := vrDrainAgeLimit
	vrDrainAgeLimit = limit
	return func() { vrDrainAgeLimit = previous }
}

// SetVRDrainPassAfterGrantForTest runs hook on a drain pass's connection
// right after the VR layout lock may have been granted, until the returned
// function restores it.
func SetVRDrainPassAfterGrantForTest(hook func(conn *sql.Conn) error) func() {
	vrDrainPassAfterGrant = hook
	return func() { vrDrainPassAfterGrant = nil }
}

// SetVRWriterLockTimeoutForTest sets how long a writer waits for the VR
// layout lock, until the returned function restores it.
func SetVRWriterLockTimeoutForTest(timeout string) func() {
	previous := vrWriterLockTimeout
	vrWriterLockTimeout = timeout
	return func() { vrWriterLockTimeout = previous }
}

// QueryRowForTest reads one row into into.
func (database *Database) QueryRowForTest(ctx context.Context, query string, arguments []any, into ...any) error {
	return database.sql.QueryRowContext(ctx, database.bind(query), arguments...).Scan(into...)
}

// CompactQueuedVRScenesForTest compacts scenes' queued requests, as a drain
// pass does before it decides them.
func (database *Database) CompactQueuedVRScenesForTest(ctx context.Context, sceneIDs ...string) error {
	conn, err := database.sql.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	return database.compactQueuedVRScenes(ctx, conn, sceneIDs)
}

// SetVRQueueAfterInsertForTest runs hook inside a queuing transaction after
// it queued scenes, until the returned function restores it.
func SetVRQueueAfterInsertForTest(hook func(sceneIDs []string)) func() {
	vrQueueAfterInsert = hook
	return func() { vrQueueAfterInsert = nil }
}

// SetVRDrainAfterSelectForTest runs hook after a drain took its queue rows,
// until the returned function restores it.
func SetVRDrainAfterSelectForTest(hook func()) func() {
	vrDrainAfterSelect = hook
	return func() { vrDrainAfterSelect = nil }
}

// SetVRReevaluationAfterLockForTest runs hook after a re-evaluation locked
// its presentations, until the returned function restores it.
func SetVRReevaluationAfterLockForTest(hook func()) func() {
	vrReevaluationAfterLock = hook
	return func() { vrReevaluationAfterLock = nil }
}

// SetVRChangeAfterPresentationLockForTest runs hook between a VR change's
// presentation lock and its evidence lock, until the returned function
// restores it.
func SetVRChangeAfterPresentationLockForTest(hook func(presentationID string)) func() {
	vrChangeAfterPresentationLock = hook
	return func() { vrChangeAfterPresentationLock = nil }
}

// SetVRChangeBeforeLockForTest runs hook after a VR change was decided and
// before its rows are locked, until the returned function restores it.
func SetVRChangeBeforeLockForTest(hook func(presentationID string)) func() {
	vrChangeBeforeLock = hook
	return func() { vrChangeBeforeLock = nil }
}

// ExecForTest runs one statement, so a test can store rows as an older
// server left them.
func (database *Database) ExecForTest(ctx context.Context, query string, arguments ...any) error {
	_, err := database.sql.ExecContext(ctx, database.bind(query), arguments...)
	return err
}

// RevertToDirectPlayRoundZeroForTest leaves the schema an earlier direct-play build
// of 20261113080000 created: no failure owner or its index, no Dolby Vision
// or chroma inspection columns, and the converging migration not applied.
func RevertToDirectPlayRoundZeroForTest(ctx context.Context, database *Database) error {
	statements := []string{
		`DROP INDEX IF EXISTS playback_direct_play_failures_owner_idx`,
		`ALTER TABLE playback_direct_play_failures DROP COLUMN owner_digest`,
		`ALTER TABLE media_inspections DROP COLUMN dv_profile`,
		`ALTER TABLE media_inspections DROP COLUMN dv_level`,
		`ALTER TABLE media_inspections DROP COLUMN dv_compatibility`,
		`ALTER TABLE media_inspections DROP COLUMN chroma_subsampling`,
		`ALTER TABLE media_inspections DROP COLUMN color_primaries`,
		`ALTER TABLE media_inspections DROP COLUMN color_transfer`,
		`ALTER TABLE media_inspections DROP COLUMN color_matrix`,
		`ALTER TABLE media_inspections DROP COLUMN color_range`,
	}
	for _, statement := range statements {
		if _, err := database.sql.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	// An earlier direct-play build applied nothing after its first migration:
	// every later one (its converge and color steps, and whatever merged after
	// them) is unapplied there.
	if _, err := database.sql.ExecContext(ctx, database.bind(`DELETE FROM schema_migrations WHERE version>?`),
		migrationDirectPlayFirst); err != nil {
		return err
	}
	return nil
}

// ColumnExistsForTest reports whether table has column.
func ColumnExistsForTest(ctx context.Context, database *Database, table, column string) (bool, error) {
	var count int
	query := `SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=current_schema()
		AND table_name=$1 AND column_name=$2`
	err := database.sql.QueryRowContext(ctx, query, table, column).Scan(&count)
	return count > 0, err
}

// NominalFrameRatePageSQLForTest is the nominal frame rate backfill's page
// query, with placeholders, for EXPLAIN in tests.
func NominalFrameRatePageSQLForTest(immersive bool) string {
	if immersive {
		return nominalFrameRatePageSQL(immersiveBlobSQL)
	}
	return nominalFrameRatePageSQL("NOT " + immersiveBlobSQL)
}

// ProviderSyncSeenCountForTest counts the remembered paged items of one
// provider, entity, capability and external id.
func ProviderSyncSeenCountForTest(ctx context.Context, database *Database, providerID, entityID, capability,
	externalID string) (int, error) {
	var count int
	err := database.sql.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM metadata_provider_sync_seen
		WHERE provider_id=? AND entity_id=? AND capability=? AND external_id=?`), providerID, entityID, capability,
		externalID).Scan(&count)
	return count, err
}

// SetRegenerateAfterAssetReadForTest runs hook in a regeneration after it
// read the asset and before it queues it again, until reset is called.
func SetRegenerateAfterAssetReadForTest(hook func()) (reset func()) {
	regenerateAfterAssetRead = hook
	return func() { regenerateAfterAssetRead = nil }
}

// SetPromoteAfterFirstLockForTest runs hook in a promotion once it holds its
// first row lock, until reset is called.
func SetPromoteAfterFirstLockForTest(hook func()) (reset func()) {
	promoteAfterFirstLock = hook
	return func() { promoteAfterFirstLock = nil }
}

// PromoteQueuedAssetForTest promotes assetID's queued job to a person's
// priority as a regeneration that lost its race does (promoteQueuedAsset).
func PromoteQueuedAssetForTest(ctx context.Context, database *Database, libraryID, assetID,
	idempotencyKey string) (GeneratedAsset, Job, bool, error) {
	return database.promoteQueuedAsset(ctx, libraryID, assetID,
		generatedAssetJobKey("regenerate", assetID, idempotencyKey), priorityInteractive)
}

// SetPromoteAfterAssetReadForTest runs hook in a promotion after it read the
// asset and before it locks the asset's job, until reset is called.
func SetPromoteAfterAssetReadForTest(hook func()) (reset func()) {
	promoteAfterAssetRead = hook
	return func() { promoteAfterAssetRead = nil }
}

// EnrollSceneDiscoveryForTest enrolls sceneID for providerID's one-shot
// discovery search, as a scan does.
func EnrollSceneDiscoveryForTest(database *Database, providerID, libraryID, sceneID string) error {
	now := formatTime(time.Now().UTC())
	_, err := database.sql.ExecContext(context.Background(), database.bind(`INSERT INTO
		metadata_provider_refresh_targets (provider_id,library_id,entity_id,next_refresh_at,updated_at,purpose)
		VALUES (?,?,?,?,?,'discovery')`), providerID, libraryID, sceneID, now, now)
	return err
}

// RemoveSceneDiscoveryForTest removes sceneID's discovery target, as its
// dispatch does once the run's job exists.
func RemoveSceneDiscoveryForTest(database *Database, providerID, sceneID string) error {
	_, err := database.sql.ExecContext(context.Background(), database.bind(`DELETE FROM
		metadata_provider_refresh_targets WHERE provider_id=? AND entity_id=?`), providerID, sceneID)
	return err
}

// QueueSceneImagePullForTest queues providerID's image pull for sceneID, as a
// matched background run does; remove drops it, as its bind does.
func QueueSceneImagePullForTest(database *Database, providerID, sceneID string, remove bool) error {
	if remove {
		_, err := database.sql.ExecContext(context.Background(), database.bind(`DELETE FROM provider_image_pulls
			WHERE provider_id=? AND entity_id=?`), providerID, sceneID)
		return err
	}
	_, err := database.sql.ExecContext(context.Background(), database.bind(`INSERT INTO provider_image_pulls
		(provider_id,entity_id,entity_kind,image_set_json,actor,revision,due_unix_nano,updated_at)
		VALUES (?,?,'scene','{}','system:metadata-refresh',1,0,?)`), providerID, sceneID,
		formatTime(time.Now().UTC()))
	return err
}

// StorePHashForTest stores the preferred pHash of blobID, as a finished
// fingerprint does.
func StorePHashForTest(database *Database, blobID string) error {
	_, err := database.sql.ExecContext(context.Background(), database.bind(`INSERT INTO media_fingerprints
		(blob_id, algorithm, algorithm_version, fingerprint_value, observed_at) VALUES (?,?,?,?,?)`), blobID,
		FingerprintStashVideoPHash, PreferredPHashRecipe().AlgorithmVersion, "ffffffffffffffff",
		formatTime(time.Now().UTC()))
	return err
}

// EnrollRefreshTargetForTest enrolls entityID for providerID's refresh with
// purpose, due at dueAt.
func EnrollRefreshTargetForTest(database *Database, providerID, libraryID, entityID, purpose string,
	dueAt time.Time) error {
	_, err := database.sql.ExecContext(context.Background(), database.bind(`INSERT INTO
		metadata_provider_refresh_targets (provider_id,library_id,entity_id,next_refresh_at,updated_at,purpose)
		VALUES (?,?,?,?,?,?)`), providerID, libraryID, entityID, formatTime(dueAt), formatTime(dueAt), purpose)
	return err
}

// SetAssetAttemptCountForTest sets assetID's attempt count, as that many
// attempts would.
func SetAssetAttemptCountForTest(database *Database, assetID string, attempts int64) error {
	_, err := database.sql.ExecContext(context.Background(), database.bind(`UPDATE generated_assets
		SET attempt_count=? WHERE id=?`), attempts, assetID)
	return err
}

// StorePHashVersionForTest stores a pHash of blobID under algorithm version.
func StorePHashVersionForTest(database *Database, blobID, version string) error {
	_, err := database.sql.ExecContext(context.Background(), database.bind(`INSERT INTO media_fingerprints
		(blob_id, algorithm, algorithm_version, fingerprint_value, observed_at) VALUES (?,?,?,?,?)`), blobID,
		FingerprintStashVideoPHash, version, "eeeeeeeeeeeeeeee", formatTime(time.Now().UTC()))
	return err
}

// AliasSceneForTest gives sceneID an external alias in namespace.
func AliasSceneForTest(database *Database, sceneID, namespace, externalID string) error {
	_, err := database.sql.ExecContext(context.Background(), database.bind(`INSERT INTO scene_external_aliases
		(library_id, namespace, external_id, scene_id, created_at)
		SELECT library_id, ?, ?, id, ? FROM scenes WHERE id=?`), namespace, externalID,
		formatTime(time.Now().UTC()), sceneID)
	return err
}

// BreakJobRequestForTest stores request, valid JSON or not, as jobID's
// request document, as an older or damaged writer might.
func BreakJobRequestForTest(database *Database, jobID, request string) error {
	_, err := database.sql.ExecContext(context.Background(), database.bind(`UPDATE operational_jobs
		SET request_json=? WHERE id=?`), request, jobID)
	return err
}

// SetSceneCoverGateFaultForTest makes the frame-cover gate's query fail with
// fault until reset is called.
func SetSceneCoverGateFaultForTest(fault error) (reset func()) {
	sceneCoverGateFault = fault
	return func() { sceneCoverGateFault = nil }
}

// HoldJobRowForTest locks jobID's row in a transaction of its own, as a slow
// or blocked writer would, and releases it after hold. The returned channel
// closes once the lock is released.
func HoldJobRowForTest(database *Database, jobID string, hold time.Duration) (<-chan struct{}, error) {
	tx, err := database.sql.BeginTx(context.Background(), nil)
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(context.Background(), database.bind(`SELECT id FROM operational_jobs WHERE id=?
		FOR UPDATE`), jobID); err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	released := make(chan struct{})
	go func() {
		time.Sleep(hold)
		_ = tx.Rollback()
		close(released)
	}()
	return released, nil
}

// HoldMetadataRefreshTargetsForTest locks entityID's metadata refresh targets until release is called.
func HoldMetadataRefreshTargetsForTest(database *Database, entityID string) (release func(), err error) {
	tx, err := database.sql.BeginTx(context.Background(), nil)
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(context.Background(), `SELECT 1 FROM metadata_provider_refresh_targets
		WHERE entity_id=$1 FOR UPDATE`, entityID); err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	return func() { _ = tx.Rollback() }, nil
}

// JobClaimBackoffForTest reads jobID's claim backoff: how many claims in a
// row were deferred, and the time before which it is not listed again.
func JobClaimBackoffForTest(database *Database, jobID string) (int64, time.Time, error) {
	var deferrals, notBefore int64
	err := database.sql.QueryRowContext(context.Background(), database.bind(`SELECT claim_deferrals,
		claim_not_before_unix_nano FROM operational_jobs WHERE id=?`), jobID).Scan(&deferrals, &notBefore)
	return deferrals, time.Unix(0, notBefore).UTC(), err
}

// SetDatabaseStatementTimeoutForTest sets the test database's default
// statement_timeout, as an operator might, and drops idle connections so new
// ones take it. reset restores the default.
func SetDatabaseStatementTimeoutForTest(database *Database, timeout time.Duration) (reset func(), err error) {
	set := func(value string) error {
		_, err := database.sql.ExecContext(context.Background(), `DO $$ BEGIN EXECUTE format(
			'ALTER DATABASE %I SET statement_timeout = %L', current_database(), '`+value+`'); END $$`)
		database.sql.SetMaxIdleConns(0)
		database.sql.SetMaxIdleConns(2)
		return err
	}
	if err := set(fmt.Sprintf("%dms", timeout.Milliseconds())); err != nil {
		return nil, err
	}
	return func() { _ = set("0") }, nil
}

// HoldTableForTest locks table against writes in a transaction of its own,
// as a slow or blocked writer would, and releases it after hold. The
// returned channel closes once the lock is released.
func HoldTableForTest(database *Database, table string, hold time.Duration) (<-chan struct{}, error) {
	tx, err := database.sql.BeginTx(context.Background(), nil)
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(context.Background(), `LOCK TABLE `+table+` IN EXCLUSIVE MODE`); err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	released := make(chan struct{})
	go func() {
		time.Sleep(hold)
		_ = tx.Rollback()
		close(released)
	}()
	return released, nil
}

// WaitForSearchMatchingForTest waits until the background trigram preparation ends.
func WaitForSearchMatchingForTest(database *Database) {
	if database.searchMatchingPrepared != nil {
		<-database.searchMatchingPrepared
	}
}
