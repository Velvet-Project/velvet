package storage

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type FingerprintAlgorithm string

const (
	FingerprintOSHash          FingerprintAlgorithm = "oshash"
	FingerprintMD5             FingerprintAlgorithm = "md5"
	FingerprintStashVideoPHash FingerprintAlgorithm = "phash"

	FingerprintOSHashVersion = "opensubtitles-v1"
	FingerprintMD5Version    = "rfc1321-v1"
	// FingerprintPHashVersion is the preferred pHash recipe: Stash v0.32.0's
	// video pHash, copied exactly (format duration rounded to 2 dp, Stash's
	// frame-time formula, scale=160:-2, FFmpeg's default decoder threads and
	// the fast-seek fallback). See docs/media-fingerprints.md.
	FingerprintPHashVersion = "stash-v0.32.0-exact-v1"
	// FingerprintPHashVersionStashV0311 is the superseded recipe. Its rows are
	// kept and stand in for a blob's preferred value until that blob's
	// backfill concludes; they are never rewritten.
	FingerprintPHashVersionStashV0311 = "stash-v0.31.1-exact-v1"

	AutomaticFingerprintAssetAttemptLimit int64 = 6
)

var (
	ErrMediaFingerprintInvalid   = errors.New("media fingerprint is invalid")
	ErrStudioFingerprintTooLarge = errors.New("studio fingerprint refresh is too large")
)

const maxStudioFingerprintTargets = 500

type MediaFingerprintInput struct {
	Algorithm        FingerprintAlgorithm
	AlgorithmVersion string
	Value            string
	DurationMS       int64
}

type MediaFingerprint struct {
	BlobID           string               `json:"blobId"`
	Algorithm        FingerprintAlgorithm `json:"algorithm"`
	AlgorithmVersion string               `json:"algorithmVersion"`
	Value            string               `json:"value"`
	DurationMS       int64                `json:"durationMs"`
	ObservedAt       time.Time            `json:"observedAt"`
}

type FingerprintGenerationTarget struct {
	LibraryID, RenditionID, BlobID string
	DurationMS                     int64
	// Backfill is true when the blob already has a usable pHash of an older
	// recipe, so its preferred-recipe work is a backfill, not a first pHash.
	Backfill bool
}

// FingerprintTargetKind selects which fingerprint targets a page lists.
type FingerprintTargetKind uint8

const (
	// FingerprintTargetsAll lists every target.
	FingerprintTargetsAll FingerprintTargetKind = iota
	// FingerprintTargetsFirst lists blobs with no usable pHash yet.
	FingerprintTargetsFirst
	// FingerprintTargetsBackfill lists blobs that hold only an older recipe's
	// usable pHash.
	FingerprintTargetsBackfill
)

// MaxFingerprintableDurationMS is the longest video an exact pHash can cover:
// 10,000 sampled frames at the 120 second interval ceiling.
const MaxFingerprintableDurationMS int64 = 1_200_000_000

// FingerprintIntervalMS is the frame interval the exact pHash recipe samples
// a video of the given duration at.
func FingerprintIntervalMS(durationMS int64) int64 {
	return max(int64(10_000), (durationMS+9_999)/10_000)
}

// FingerprintTargetPage selects one bounded page of fingerprint backfill
// targets in blob order. AfterBlobID continues from the previous page's
// cursor, so repeated pages walk every target even when some cannot be
// scheduled again. An empty LibraryID covers every library. BlobIDs, when
// set, limits the page to those blobs, so a just-inspected video is scheduled
// without walking the rest; at most maxFingerprintTargetPage may be named.
type FingerprintTargetPage struct {
	LibraryID   string
	AfterBlobID string
	BlobIDs     []string
	Limit       int
	Kind        FingerprintTargetKind
	// Now is when repair backoff is judged; zero is the current time.
	Now time.Time
}

// maxFingerprintTargetPage bounds a page's rows and the blobs it may name.
const maxFingerprintTargetPage = 500

// ListMissingFingerprintGenerationTargets returns the first page of targets.
func (database *Database) ListMissingFingerprintGenerationTargets(ctx context.Context,
	limit int) ([]FingerprintGenerationTarget, error) {
	targets, _, err := database.ListFingerprintGenerationTargetPage(ctx, FingerprintTargetPage{Limit: limit})
	return targets, err
}

// ListFingerprintGenerationTargetPage lists available, fingerprintable video
// blobs that lack a current exact pHash and have no fingerprint asset that is
// queued, running, ready, or failed beyond automatic repair. It returns the
// cursor for the next page, or "" once the walk reached the end.
func (database *Database) ListFingerprintGenerationTargetPage(ctx context.Context,
	page FingerprintTargetPage) ([]FingerprintGenerationTarget, string, error) {
	if page.Limit < 1 || page.Limit > maxFingerprintTargetPage || len(page.BlobIDs) > maxFingerprintTargetPage {
		return nil, "", ErrMediaFingerprintInvalid
	}
	eligible, args := fingerprintableRenditionFilter(page.LibraryID)
	if len(page.BlobIDs) > 0 {
		eligible += ` AND renditions.blob_id IN (` + strings.TrimSuffix(strings.Repeat("?,", len(page.BlobIDs)), ",") + `)`
		for _, blobID := range page.BlobIDs {
			args = append(args, blobID)
		}
	}
	args = append(args, page.AfterBlobID)
	missing, missingArgs := missingPHashFilter("renditions.blob_id")
	now := page.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	unblocked, unblockedArgs := unblockedFingerprintFilter("renditions.blob_id", now)
	usable, usableArgs := usablePHashFilter("renditions.blob_id")
	args = append(append(append(usableArgs, args...), missingArgs...), unblockedArgs...)
	kind := ""
	switch page.Kind {
	case FingerprintTargetsFirst:
		kind = ` AND NOT ` + usable
		args = append(args, usableArgs...)
	case FingerprintTargetsBackfill:
		kind = ` AND ` + usable
		args = append(args, usableArgs...)
	}
	args = append(args, page.Limit)
	// An unnamed execution plans against this page's cursor, recipe and limit.
	// The cached generic plan can scan every rendition before returning a page.
	args = append([]any{pgx.QueryExecModeExec}, args...)
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT scenes.library_id,renditions.id,
		renditions.blob_id,renditions.duration_ms,`+usable+`
		FROM renditions
		JOIN presentations ON presentations.id=renditions.presentation_id
		JOIN editions ON editions.id=presentations.edition_id
		JOIN scenes ON scenes.id=editions.scene_id
		WHERE `+eligible+` AND renditions.blob_id>? AND `+missing+` AND `+unblocked+kind+`
		ORDER BY renditions.blob_id,scenes.created_at,scenes.id,editions.position,presentations.position,
		renditions.position LIMIT ?`), args...)
	if err != nil {
		return nil, "", fmt.Errorf("list missing fingerprint generation targets: %w", err)
	}
	defer rows.Close()
	result := make([]FingerprintGenerationTarget, 0)
	seen := make(map[string]struct{})
	scanned, lastBlobID := 0, ""
	for rows.Next() {
		var target FingerprintGenerationTarget
		if err := rows.Scan(&target.LibraryID, &target.RenditionID, &target.BlobID, &target.DurationMS,
			&target.Backfill); err != nil {
			return nil, "", fmt.Errorf("scan fingerprint generation target: %w", err)
		}
		scanned++
		lastBlobID = target.BlobID
		if _, exists := seen[target.BlobID]; exists {
			continue
		}
		seen[target.BlobID] = struct{}{}
		result = append(result, target)
	}
	if err := rows.Err(); err != nil {
		return nil, "", fmt.Errorf("iterate fingerprint generation targets: %w", err)
	}
	if scanned < page.Limit {
		lastBlobID = ""
	}
	return result, lastBlobID, nil
}

// Studio fingerprint states: what a forced studio fingerprint finds for one
// video without a usable pHash.
const (
	// StudioFingerprintMissing has no preferred-recipe pHash work yet.
	StudioFingerprintMissing = ""
	// StudioFingerprintQueued is work waiting in a queue; a person's request
	// moves it to the front.
	StudioFingerprintQueued = "pending"
	// StudioFingerprintRetryable failed in a way a person may retry now.
	StudioFingerprintRetryable = "retryable"
)

// StudioFingerprintTarget is one video a forced studio fingerprint requests:
// AssetID is the asset already there, queued or retryably failed, and State
// says which; a missing video has neither.
type StudioFingerprintTarget struct {
	FingerprintGenerationTarget
	AssetID, State string
}

// StudioFingerprintTargets is a studio's videos without a usable pHash, by
// what forcing their fingerprints does. Targets are requested; the counted
// videos are left alone: Running has work running now, Ready a finished
// asset, Failed a failure that is not retried again (Damaged of them proved
// the source cannot be decoded), and Unavailable no available file to read.
type StudioFingerprintTargets struct {
	Targets                                      []StudioFingerprintTarget
	Running, Ready, Failed, Damaged, Unavailable int
}

// ListStudioMissingFingerprintTargets lists what forcing the fingerprints of
// studioID's scenes in libraryID requests (ListEntityMissingFingerprintTargets).
func (database *Database) ListStudioMissingFingerprintTargets(ctx context.Context, libraryID, studioID string) (StudioFingerprintTargets, error) {
	return database.ListEntityMissingFingerprintTargets(ctx, libraryID, studioID, CatalogEntityStudio)
}

// ListEntityMissingFingerprintTargets lists what forcing the fingerprints of
// the scenes related to entityID, a studio or a performer, in
// libraryID requests, one target per blob, and counts the blobs it leaves
// alone. A scene is read once however many entities it shares. Queued work is
// a target, so a person's request moves it to the front instead of reporting
// it as already queued. More than maxStudioFingerprintTargets
// targets is ErrStudioFingerprintTooLarge.
func (database *Database) ListEntityMissingFingerprintTargets(ctx context.Context, libraryID, entityID string,
	kind CatalogEntityKind) (StudioFingerprintTargets, error) {
	entityID = strings.TrimSpace(entityID)
	if strings.TrimSpace(libraryID) == "" || entityID == "" ||
		(kind != CatalogEntityStudio && kind != CatalogEntityPerformer) {
		return StudioFingerprintTargets{}, ErrMediaFingerprintInvalid
	}
	var found string
	err := database.sql.QueryRowContext(ctx, database.bind(`SELECT kind FROM catalog_entities
		WHERE id=? AND library_id=?`), entityID, libraryID).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && found != string(kind)) {
		return StudioFingerprintTargets{}, ErrCatalogEntityNotFound
	}
	if err != nil {
		return StudioFingerprintTargets{}, fmt.Errorf("find %s fingerprint target: %w", kind, err)
	}
	// A studio refresh fingerprints scenes so they can be matched at all; a
	// blob with any supported recipe already can, and the background backfill
	// upgrades it. Each blob's state is its preferred-recipe assets' in this
	// library: running work wins, then a finished asset, then queued work,
	// then a failure. A failure is retried unless it proved the source
	// damaged, reached the automatic attempt limit, or is not a transient one.
	usable, usableArgs := usablePHashFilter("renditions.blob_id")
	damagedCodes := strings.TrimSuffix(strings.Repeat("?,", len(contentInvalidFingerprintCodes)), ",")
	assetScope := `FROM generated_assets assets WHERE assets.library_id=scenes.library_id
		AND assets.blob_id=renditions.blob_id AND assets.asset_type=? AND assets.generator_version=?`
	args := []any{true, true, LibrarySourceKindFilesystem, true, true, true, LibrarySourceKindFilesystem}
	args = append(args, contentInvalidFingerprintCodes...)
	args = append(args, AutomaticFingerprintAssetAttemptLimit,
		"software_generation_failed", "source_unavailable", "executor_resource_exhausted", "generation_timeout",
		SeekAssetFingerprint, preferredPHashGenerator(), SeekAssetFingerprint, preferredPHashGenerator(),
		libraryID, entityID)
	args = append(args, usableArgs...)
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT renditions.id,renditions.blob_id,
		renditions.duration_ms,
		(EXISTS (SELECT 1 FROM file_locations
			JOIN library_sources ON library_sources.id=file_locations.source_id
			WHERE file_locations.blob_id=renditions.blob_id AND file_locations.library_id=scenes.library_id
			AND file_locations.available=? AND library_sources.enabled=? AND library_sources.kind=?)
		OR EXISTS (SELECT 1 FROM archive_image_locations
			JOIN file_locations ON file_locations.id=archive_image_locations.archive_location_id
			JOIN library_sources ON library_sources.id=archive_image_locations.source_id
			WHERE archive_image_locations.member_blob_id=renditions.blob_id
			AND archive_image_locations.library_id=scenes.library_id AND archive_image_locations.available=?
			AND file_locations.available=? AND library_sources.enabled=? AND library_sources.kind=?)),
		COALESCE((SELECT CASE
			WHEN bool_or(assets.status='running') THEN 'running'
			WHEN bool_or(assets.status='ready') THEN 'ready'
			WHEN bool_or(assets.status='pending') THEN 'pending'
			WHEN bool_or(assets.status='failed' AND COALESCE(assets.error_code,'') IN (`+damagedCodes+`)) THEN 'damaged'
			WHEN bool_or(assets.status='failed' AND (assets.attempt_count>=? OR
				COALESCE(assets.error_code,'') NOT IN (?,?,?,?))) THEN 'failed'
			WHEN bool_or(assets.status='failed') THEN 'retryable'
			ELSE '' END `+assetScope+`),''),
		COALESCE((SELECT assets.id `+assetScope+` AND assets.status IN ('pending','failed')
			ORDER BY CASE WHEN assets.status='pending' THEN 0 ELSE 1 END,assets.updated_at DESC,assets.id DESC
			LIMIT 1),'')
		FROM renditions
		JOIN presentations ON presentations.id=renditions.presentation_id
		JOIN editions ON editions.id=presentations.edition_id
		JOIN scenes ON scenes.id=editions.scene_id
		JOIN scene_entity_relationships relationship ON relationship.scene_id=scenes.id
		WHERE scenes.library_id=? AND relationship.entity_id=?
		AND renditions.duration_ms>0 AND renditions.video_codec<>''
		AND NOT `+usable+`
		ORDER BY scenes.created_at,scenes.id,editions.position,presentations.position,renditions.position`),
		args...)
	if err != nil {
		return StudioFingerprintTargets{}, fmt.Errorf("list studio fingerprint targets: %w", err)
	}
	defer rows.Close()
	result := StudioFingerprintTargets{Targets: make([]StudioFingerprintTarget, 0)}
	seen := make(map[string]struct{})
	for rows.Next() {
		var target StudioFingerprintTarget
		var available bool
		var state string
		target.LibraryID = libraryID
		if err := rows.Scan(&target.RenditionID, &target.BlobID, &target.DurationMS, &available, &state,
			&target.AssetID); err != nil {
			return StudioFingerprintTargets{}, fmt.Errorf("scan studio fingerprint target: %w", err)
		}
		if _, exists := seen[target.BlobID]; exists {
			continue
		}
		if FingerprintIntervalMS(target.DurationMS) > 120_000 {
			continue
		}
		seen[target.BlobID] = struct{}{}
		switch state {
		case string(GeneratedAssetRunning):
			result.Running++
			continue
		case string(GeneratedAssetReady):
			result.Ready++
			continue
		case "damaged":
			result.Failed++
			result.Damaged++
			continue
		case string(GeneratedAssetFailed):
			result.Failed++
			continue
		}
		if !available {
			result.Unavailable++
			continue
		}
		target.State = state
		if state == StudioFingerprintMissing {
			target.AssetID = ""
		}
		result.Targets = append(result.Targets, target)
		if len(result.Targets) > maxStudioFingerprintTargets {
			return StudioFingerprintTargets{}, ErrStudioFingerprintTooLarge
		}
	}
	if err := rows.Err(); err != nil {
		return StudioFingerprintTargets{}, fmt.Errorf("iterate studio fingerprint targets: %w", err)
	}
	return result, nil
}

func (database *Database) UpsertMediaFingerprints(ctx context.Context, blobID string,
	values []MediaFingerprintInput) error {
	transaction, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin media fingerprint upsert: %w", err)
	}
	defer func() { _ = transaction.Rollback() }()
	observedAt := time.Now().UTC()
	if err := database.upsertMediaFingerprintsTx(ctx, transaction, blobID, values, observedAt); err != nil {
		return err
	}
	if err := database.enrollFingerprintMetadataRefreshTargetsTx(ctx, transaction, blobID, values, observedAt); err != nil {
		return err
	}
	if err := transaction.Commit(); err != nil {
		return fmt.Errorf("commit media fingerprints: %w", err)
	}
	return nil
}

// DefaultPHashBackfillDiscoveryInterval is the default spacing between the
// provider discoveries a pHash backfill enrolls for one provider.
const DefaultPHashBackfillDiscoveryInterval = 30 * time.Second

// SetPHashBackfillDiscoveryInterval spaces the provider discoveries a pHash
// backfill enrolls: per provider, each one is due at least interval after the
// previous one. Values below one second keep the default.
func (database *Database) SetPHashBackfillDiscoveryInterval(interval time.Duration) {
	if interval < time.Second {
		interval = 0
	}
	database.phashBackfillDiscoveryInterval.Store(int64(interval))
}

func (database *Database) backfillDiscoveryInterval() time.Duration {
	if interval := time.Duration(database.phashBackfillDiscoveryInterval.Load()); interval > 0 {
		return interval
	}
	return DefaultPHashBackfillDiscoveryInterval
}

// phashEnrollment says whether a stored pHash changes what providers are sent
// for a blob, and so enrolls its unmatched scenes for discovery.
type phashEnrollment uint8

const (
	// phashUnchanged enrolls nothing.
	phashUnchanged phashEnrollment = iota
	// phashFirst is a blob's first usable pHash; discovery is due at once.
	phashFirst
	// phashBackfillChanged replaces an older recipe's value with a different
	// one. Discovery is paced per provider so a backfill never floods it.
	phashBackfillChanged
)

func (database *Database) enrollFingerprintMetadataRefreshTargetsTx(ctx context.Context, transaction *sql.Tx,
	blobID string, values []MediaFingerprintInput, observedAt time.Time) error {
	enrollment, err := database.sentPHashChangeTx(ctx, transaction, blobID, values)
	if err != nil || enrollment == phashUnchanged {
		return err
	}
	// Only providers that declare SceneDiscovery search for scenes.
	discovers, discoveryArguments := metadataCapabilitySQL("providers", func(capabilities MetadataProviderCapabilities) bool {
		return capabilities.SceneDiscovery
	})
	rows, err := transaction.QueryContext(ctx, database.bind(`SELECT DISTINCT providers.id,scenes.library_id,
		scenes.id,providers.provider_key FROM scenes
		JOIN editions ON editions.scene_id=scenes.id
		JOIN presentations ON presentations.edition_id=editions.id
		JOIN renditions ON renditions.presentation_id=presentations.id
		JOIN metadata_providers providers ON providers.library_id=scenes.library_id
		WHERE renditions.blob_id=? AND providers.enabled=? AND providers.outbound_enabled=?
		AND providers.include_fingerprints=? AND `+discovers+` AND `+metadataEligibleSQL("providers", "scenes.id")+` ORDER BY providers.id,scenes.id`),
		append([]any{blobID, true, true, true}, discoveryArguments...)...)
	if err != nil {
		return fmt.Errorf("list fingerprint metadata refresh targets: %w", err)
	}
	type target struct{ providerID, libraryID, sceneID, providerKey string }
	targets := make([]target, 0)
	for rows.Next() {
		var item target
		if err := rows.Scan(&item.providerID, &item.libraryID, &item.sceneID, &item.providerKey); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan fingerprint metadata refresh target: %w", err)
		}
		targets = append(targets, item)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate fingerprint metadata refresh targets: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close fingerprint metadata refresh targets: %w", err)
	}
	for _, item := range targets {
		namespaces := metadataDiscoveryAliasNamespaces(item.providerKey)
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(namespaces)), ",")
		arguments := []any{item.sceneID}
		for _, namespace := range namespaces {
			arguments = append(arguments, namespace)
		}
		var aliases int
		if err := transaction.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM scene_external_aliases
			WHERE scene_id=? AND namespace IN (`+placeholders+`)`), arguments...).Scan(&aliases); err != nil {
			return fmt.Errorf("inspect fingerprint metadata aliases: %w", err)
		}
		if aliases > 0 {
			continue
		}
		paced := enrollment == phashBackfillChanged
		if paced {
			// A discovery already due for this scene, paced or not, is left
			// as it is: the backfill only adds discoveries, never delays one.
			var purpose string
			err := transaction.QueryRowContext(ctx, database.bind(`SELECT purpose FROM metadata_provider_refresh_targets
				WHERE provider_id=? AND entity_id=?`), item.providerID, item.sceneID).Scan(&purpose)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("read fingerprint discovery: %w", err)
			}
			if err == nil && purpose == "discovery" {
				continue
			}
		}
		// A backfill discovery is due now but paced: dispatch spaces paced
		// discoveries one interval apart per provider (see
		// ClaimPacedDiscoveryDispatch), durably, so neither a burst of
		// backfilled values nor downtime or a hold can release them together.
		statement := `INSERT INTO metadata_provider_refresh_targets
			(provider_id,library_id,entity_id,next_refresh_at,updated_at,purpose,paced)
			VALUES (?,?,?,?,?,'discovery',?) ON CONFLICT (provider_id,entity_id) DO UPDATE SET
			next_refresh_at=excluded.next_refresh_at,updated_at=excluded.updated_at,purpose='discovery',
			paced=excluded.paced`
		if _, err := transaction.ExecContext(ctx, database.bind(statement), item.providerID, item.libraryID,
			item.sceneID, formatTime(observedAt), formatTime(observedAt), paced); err != nil {
			return fmt.Errorf("enroll fingerprint metadata refresh target: %w", err)
		}
	}
	return nil
}

// ClaimPacedDiscoveryDispatch decides whether a paced discovery of the
// provider may be dispatched at now. Under the provider's row lock it
// compares now with the provider's last paced dispatch: within one backfill
// interval it returns the earliest time the next may run and false;
// otherwise it records now as the last dispatch and returns true. The time is
// stored on the provider, so the spacing holds across restarts and holds.
func (database *Database) ClaimPacedDiscoveryDispatch(ctx context.Context, providerID string,
	now time.Time) (time.Time, bool, error) {
	if strings.TrimSpace(providerID) == "" || now.IsZero() {
		return time.Time{}, false, ErrMetadataProviderInvalid
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("begin paced discovery: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	// The no-op write takes the provider's row lock before the read, so
	// concurrent dispatches queue.
	if _, err := tx.ExecContext(ctx, database.bind(`UPDATE metadata_providers SET paced_discovery_at=paced_discovery_at
		WHERE id=?`), providerID); err != nil {
		return time.Time{}, false, fmt.Errorf("lock paced discovery: %w", err)
	}
	var last sql.NullString
	err = tx.QueryRowContext(ctx, database.bind(`SELECT paced_discovery_at FROM metadata_providers WHERE id=?`),
		providerID).Scan(&last)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, ErrMetadataProviderNotFound
	}
	if err != nil {
		return time.Time{}, false, fmt.Errorf("read paced discovery: %w", err)
	}
	if last.Valid && last.String != "" {
		previous, err := parseTime(last.String)
		if err != nil {
			return time.Time{}, false, fmt.Errorf("parse paced discovery: %w", err)
		}
		if next := previous.Add(database.backfillDiscoveryInterval()); next.After(now) {
			return next, false, nil
		}
	}
	if _, err := tx.ExecContext(ctx, database.bind(`UPDATE metadata_providers SET paced_discovery_at=? WHERE id=?`),
		formatHoldTime(now), providerID); err != nil {
		return time.Time{}, false, fmt.Errorf("record paced discovery: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return time.Time{}, false, fmt.Errorf("commit paced discovery: %w", err)
	}
	return now, true, nil
}

// DeferPacedDiscovery moves a due paced discovery to at, the next time its
// provider may dispatch one. A target another pass already moved or
// advanced is ErrJobConflict.
func (database *Database) DeferPacedDiscovery(ctx context.Context, target MetadataProviderRefreshTarget,
	at time.Time) error {
	if target.ProviderID == "" || target.EntityID == "" || target.DueAt.IsZero() || at.IsZero() {
		return ErrMetadataProviderInvalid
	}
	result, err := database.sql.ExecContext(ctx, database.bind(`UPDATE metadata_provider_refresh_targets
		SET next_refresh_at=?,updated_at=? WHERE provider_id=? AND entity_id=? AND next_refresh_at=?`),
		formatTime(at), formatTime(time.Now().UTC()), target.ProviderID, target.EntityID, formatTime(target.DueAt))
	if err != nil {
		return fmt.Errorf("defer paced discovery: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("inspect paced discovery: %w", err)
	}
	if changed != 1 {
		return ErrJobConflict
	}
	return nil
}

// sentPHashChangeTx reports how values change the pHash a provider request
// for blobID carries. An older recipe's value counts only while no more
// preferred recipe is stored: arriving after the newer one, it changes nothing
// a provider would see. A preferred value is a first pHash when the blob had
// no older one; otherwise it is a backfill, which changes what providers see
// only when its value differs from the newest older value stored.
func (database *Database) sentPHashChangeTx(ctx context.Context, transaction *sql.Tx, blobID string,
	values []MediaFingerprintInput) (phashEnrollment, error) {
	best, bestValue := -1, ""
	for _, value := range values {
		if value.Algorithm != FingerprintStashVideoPHash {
			continue
		}
		if rank, supported := PHashVersionPreference(value.AlgorithmVersion); supported && (best < 0 || rank < best) {
			best, bestValue = rank, value.Value
		}
	}
	if best < 0 {
		return phashUnchanged, nil
	}
	recipes := SupportedPHashRecipes()
	if best == 0 {
		if len(recipes) == 1 {
			return phashFirst, nil
		}
		older := recipes[1:]
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(older)), ",")
		args := []any{strings.TrimSpace(blobID), FingerprintStashVideoPHash}
		for _, recipe := range older {
			args = append(args, recipe.AlgorithmVersion)
		}
		rows, err := transaction.QueryContext(ctx, database.bind(`SELECT algorithm_version,fingerprint_value
			FROM media_fingerprints WHERE blob_id=? AND algorithm=? AND algorithm_version IN (`+placeholders+`)`), args...)
		if err != nil {
			return phashUnchanged, fmt.Errorf("inspect older pHash recipes: %w", err)
		}
		previousRank, previous := -1, ""
		for rows.Next() {
			var version, value string
			if err := rows.Scan(&version, &value); err != nil {
				_ = rows.Close()
				return phashUnchanged, fmt.Errorf("scan older pHash recipe: %w", err)
			}
			if rank, supported := PHashVersionPreference(version); supported && (previousRank < 0 || rank < previousRank) {
				previousRank, previous = rank, value
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return phashUnchanged, fmt.Errorf("iterate older pHash recipes: %w", err)
		}
		if err := rows.Close(); err != nil {
			return phashUnchanged, fmt.Errorf("close older pHash recipes: %w", err)
		}
		switch {
		case previousRank < 0:
			return phashFirst, nil
		case samePHashValue(previous, bestValue):
			return phashUnchanged, nil
		default:
			return phashBackfillChanged, nil
		}
	}
	preferred := recipes[:best]
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(preferred)), ",")
	args := []any{strings.TrimSpace(blobID), FingerprintStashVideoPHash}
	for _, recipe := range preferred {
		args = append(args, recipe.AlgorithmVersion)
	}
	var superseded bool
	if err := transaction.QueryRowContext(ctx, database.bind(`SELECT EXISTS (SELECT 1 FROM media_fingerprints
		WHERE blob_id=? AND algorithm=? AND algorithm_version IN (`+placeholders+`))`), args...).Scan(&superseded); err != nil {
		return phashUnchanged, fmt.Errorf("inspect preferred pHash recipe: %w", err)
	}
	if superseded {
		return phashUnchanged, nil
	}
	return phashFirst, nil
}

// samePHashValue compares two stored pHash values as the 64-bit hashes they
// encode, so leading zeros never count as a change.
func samePHashValue(left, right string) bool {
	leftValue, leftErr := strconv.ParseUint(strings.TrimSpace(left), 16, 64)
	rightValue, rightErr := strconv.ParseUint(strings.TrimSpace(right), 16, 64)
	return leftErr == nil && rightErr == nil && leftValue == rightValue
}

func (database *Database) upsertMediaFingerprintsTx(ctx context.Context, transaction *sql.Tx, blobID string,
	values []MediaFingerprintInput, observedAt time.Time) error {
	blobID = strings.TrimSpace(blobID)
	if blobID == "" || len(values) == 0 || len(values) > 8 {
		return ErrMediaFingerprintInvalid
	}
	for _, input := range values {
		normalized, err := validateMediaFingerprint(input)
		if err != nil {
			return err
		}
		statement := `INSERT INTO media_fingerprints
			(blob_id,algorithm,algorithm_version,fingerprint_value,duration_ms,observed_at)
			VALUES (?,?,?,?,?,?) ON CONFLICT (blob_id,algorithm,algorithm_version) DO UPDATE SET
			fingerprint_value=excluded.fingerprint_value,duration_ms=excluded.duration_ms,observed_at=excluded.observed_at`
		if _, err := transaction.ExecContext(ctx, database.bind(statement), blobID, normalized.Algorithm,
			normalized.AlgorithmVersion, normalized.Value, normalized.DurationMS, formatTime(observedAt)); err != nil {
			return fmt.Errorf("upsert media fingerprint: %w", err)
		}
	}
	return nil
}

func (database *Database) ListMediaFingerprints(ctx context.Context, blobID string) ([]MediaFingerprint, error) {
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT blob_id,algorithm,algorithm_version,
		fingerprint_value,duration_ms,observed_at FROM media_fingerprints WHERE blob_id=?
		ORDER BY algorithm,algorithm_version`), strings.TrimSpace(blobID))
	if err != nil {
		return nil, fmt.Errorf("list media fingerprints: %w", err)
	}
	defer rows.Close()
	result := []MediaFingerprint{}
	for rows.Next() {
		var item MediaFingerprint
		var observedAt string
		if err := rows.Scan(&item.BlobID, &item.Algorithm, &item.AlgorithmVersion, &item.Value,
			&item.DurationMS, &observedAt); err != nil {
			return nil, fmt.Errorf("scan media fingerprint: %w", err)
		}
		item.ObservedAt, err = parseTime(observedAt)
		if err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate media fingerprints: %w", err)
	}
	return result, nil
}

// ListSceneMediaFingerprints returns every stored fingerprint of the first
// blobLimit distinct blobs of a scene, in blob, algorithm, version order. The
// limit counts blobs, not rows, so each selected blob is a complete group. Only
// blobs holding at least one current fingerprint, counting every usable pHash
// (see usablePHashRowFilter), are selected; a blob with nothing but superseded
// versions cannot form a provider group and would only take a slot. Rows of
// every version are returned except an older recipe's pHash whose blob
// concluded its preferred work (damaged, for example), which no longer stands
// in. The provider request keeps one pHash per blob.
func (database *Database) ListSceneMediaFingerprints(ctx context.Context, sceneID string, blobLimit int) ([]MediaFingerprint, error) {
	if strings.TrimSpace(sceneID) == "" || blobLimit < 1 || blobLimit > 64 {
		return nil, ErrMediaFingerprintInvalid
	}
	usableCurrent, usableCurrentArgs := usablePHashRowFilter("current")
	retiredRow, retiredRowArgs := retiredPHashRowFilter("media_fingerprints")
	args := append([]any{sceneID, FingerprintOSHash, FingerprintOSHashVersion, FingerprintMD5, FingerprintMD5Version},
		usableCurrentArgs...)
	args = append(append(args, blobLimit), retiredRowArgs...)
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT DISTINCT media_fingerprints.blob_id,
		media_fingerprints.algorithm,media_fingerprints.algorithm_version,media_fingerprints.fingerprint_value,
		media_fingerprints.duration_ms,media_fingerprints.observed_at
		FROM media_fingerprints
		WHERE media_fingerprints.blob_id IN (
			SELECT DISTINCT renditions.blob_id FROM renditions
			JOIN presentations ON presentations.id=renditions.presentation_id
			JOIN editions ON editions.id=presentations.edition_id
			WHERE editions.scene_id=? AND EXISTS (SELECT 1 FROM media_fingerprints current
				WHERE current.blob_id=renditions.blob_id AND (
					(current.algorithm=? AND current.algorithm_version=?) OR
					(current.algorithm=? AND current.algorithm_version=?) OR
					`+usableCurrent+`))
			ORDER BY renditions.blob_id LIMIT ?)
		AND NOT `+retiredRow+`
		ORDER BY media_fingerprints.blob_id,media_fingerprints.algorithm,
		media_fingerprints.algorithm_version`), args...)
	if err != nil {
		return nil, fmt.Errorf("list scene media fingerprints: %w", err)
	}
	defer rows.Close()
	result := make([]MediaFingerprint, 0)
	seen := make(map[string]struct{})
	for rows.Next() {
		var item MediaFingerprint
		var observedAt string
		if err := rows.Scan(&item.BlobID, &item.Algorithm, &item.AlgorithmVersion, &item.Value,
			&item.DurationMS, &observedAt); err != nil {
			return nil, fmt.Errorf("scan scene media fingerprint: %w", err)
		}
		key := item.BlobID + "\x00" + string(item.Algorithm) + "\x00" + item.AlgorithmVersion
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		item.ObservedAt, err = parseTime(observedAt)
		if err != nil {
			return nil, fmt.Errorf("parse scene media fingerprint time: %w", err)
		}
		result = append(result, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate scene media fingerprints: %w", err)
	}
	return result, nil
}

func (database *Database) ListSceneMetadataMatchPaths(ctx context.Context, sceneID string, limit int) ([]string, error) {
	if strings.TrimSpace(sceneID) == "" || limit < 1 || limit > 16 {
		return nil, ErrMediaFingerprintInvalid
	}
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT DISTINCT file_locations.relative_path
		FROM file_locations
		JOIN renditions ON renditions.blob_id=file_locations.blob_id
		JOIN presentations ON presentations.id=renditions.presentation_id
		JOIN editions ON editions.id=presentations.edition_id
		JOIN scenes ON scenes.id=editions.scene_id
		WHERE editions.scene_id=? AND file_locations.library_id=scenes.library_id
		AND file_locations.available=?
		ORDER BY file_locations.relative_path LIMIT ?`), sceneID, true, limit)
	if err != nil {
		return nil, fmt.Errorf("list scene metadata match paths: %w", err)
	}
	defer rows.Close()
	result := make([]string, 0)
	for rows.Next() {
		var relativePath string
		if err := rows.Scan(&relativePath); err != nil {
			return nil, fmt.Errorf("scan scene metadata match path: %w", err)
		}
		result = append(result, relativePath)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate scene metadata match paths: %w", err)
	}
	return result, nil
}

func validateMediaFingerprint(input MediaFingerprintInput) (MediaFingerprintInput, error) {
	input.AlgorithmVersion = strings.TrimSpace(input.AlgorithmVersion)
	input.Value = strings.ToLower(strings.TrimSpace(input.Value))
	length := 0
	switch input.Algorithm {
	case FingerprintOSHash:
		length = 16
	case FingerprintStashVideoPHash:
		length = -1
	case FingerprintMD5:
		length = 32
	default:
		return MediaFingerprintInput{}, ErrMediaFingerprintInvalid
	}
	validLength := len(input.Value) == length
	if input.Algorithm == FingerprintStashVideoPHash {
		validLength = len(input.Value) >= 1 && len(input.Value) <= 16
	}
	if input.AlgorithmVersion == "" || len(input.AlgorithmVersion) > 64 || !validLength ||
		input.DurationMS < 0 {
		return MediaFingerprintInput{}, ErrMediaFingerprintInvalid
	}
	if input.Algorithm == FingerprintStashVideoPHash {
		if _, err := strconv.ParseUint(input.Value, 16, 64); err != nil {
			return MediaFingerprintInput{}, ErrMediaFingerprintInvalid
		}
	} else if _, err := hex.DecodeString(input.Value); err != nil {
		return MediaFingerprintInput{}, ErrMediaFingerprintInvalid
	}
	if input.Algorithm == FingerprintStashVideoPHash && input.DurationMS < 1 {
		return MediaFingerprintInput{}, ErrMediaFingerprintInvalid
	}
	if input.Algorithm != FingerprintStashVideoPHash && input.DurationMS != 0 {
		return MediaFingerprintInput{}, ErrMediaFingerprintInvalid
	}
	return input, nil
}
