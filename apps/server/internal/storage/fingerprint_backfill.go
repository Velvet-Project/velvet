package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// CountActivePHashBackfillJobs counts queued and running pHash backfill jobs,
// stopping at limit. The backfill schedules new work only while this stays
// below its bound, so the durable queue never holds the whole backfill.
func (database *Database) CountActivePHashBackfillJobs(ctx context.Context, limit int) (int, error) {
	if limit < 1 || limit > maxFingerprintTargetPage {
		return 0, ErrMediaFingerprintInvalid
	}
	var count int
	if err := database.sql.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM (SELECT 1 FROM operational_jobs
		WHERE job_type=? AND status IN (?,?) AND request_json LIKE ? LIMIT ?) active`), JobTypeGeneratedAsset,
		JobQueued, JobRunning, likeFragment(phashBackfillRequestFragment), limit).Scan(&count); err != nil {
		return 0, fmt.Errorf("count active pHash backfill jobs: %w", err)
	}
	return count, nil
}

// contentInvalidFingerprintCodes are the only fingerprint failures that prove
// the source's content cannot give a pHash: bitstream damage (including a
// thread-dependent decode) and a decode failure reproduced after the source
// was confirmed reachable and unchanged. They are never repaired
// automatically, and they retire an older recipe's value for the blob (see
// usablePHashRowFilter). Every other failure, operational, infrastructure,
// cancellation or transient however often it repeats, says nothing about the
// content: the older value stays in use and recovery repairs the asset with
// backoff, so a restored source brings everything back.
var contentInvalidFingerprintCodes = []any{"media_damaged", "media_undecodable"}

// unrepairableFingerprintCodes are never repaired automatically: the
// content-invalid outcomes, and work for a recipe this build cannot compute.
var unrepairableFingerprintCodes = append(append([]any{}, contentInvalidFingerprintCodes...), "invalid_parameters")

// FingerprintFailureRepairable reports whether recovery repairs a failed
// fingerprint asset with this error code.
func FingerprintFailureRepairable(code string) bool {
	for _, unrepairable := range unrepairableFingerprintCodes {
		if code == unrepairable {
			return false
		}
	}
	return true
}

// Automatic fingerprint repairs back off exponentially: after its nth repair
// an asset waits fingerprintRepairBaseDelay*2^(n-1), up to
// fingerprintRepairMaxDelay, before the next. The first repair of a failure
// runs at once.
const (
	fingerprintRepairBaseDelay = time.Minute
	fingerprintRepairMaxDelay  = 6 * time.Hour
)

// FingerprintRepairDelay is how long after its repairNumber-th repair an
// asset waits before the next one.
func FingerprintRepairDelay(repairNumber int64) time.Duration {
	return doublingDelay(fingerprintRepairBaseDelay, fingerprintRepairMaxDelay, repairNumber)
}

// FingerprintDeferredSlowSeek is the failure of a pHash whose software
// accurate-seek fallback ran past its time budget. It says nothing about the
// content: the older pHash stays in use, and the repair pass retries it, but
// only after a long backoff (FingerprintDeferredRepairDelay), so a file that
// needs hours of decoding does not take the CPU every few minutes.
const FingerprintDeferredSlowSeek = "fingerprint_deferred_slow_seek"

// FingerprintFallbackStarved is the failure of a pHash whose accurate-seek
// fallback started with too little of the job's time left to count as slow.
// It is an ordinary operational failure, retried at once and on the short
// ladder; generated_assets.fallback_starvations counts it in a row, and the
// generator defers the pHash once it keeps repeating.
const FingerprintFallbackStarved = "fingerprint_fallback_starved"

// slowSeekDeferredSQL holds for a failed fingerprint asset deferred for a
// slow accurate-seek fallback: its code says so, or the deferral marker it
// keeps through a canceled or abandoned run does.
const slowSeekDeferredSQL = `(COALESCE(error_code,'')=? OR slow_seek_deferred=?)`

func slowSeekDeferredArgs() []any { return []any{FingerprintDeferredSlowSeek, true} }

// ErrFingerprintRetryDeferred refuses a bulk retry of a pHash still waiting
// out its slow-seek deferral.
var ErrFingerprintRetryDeferred = errors.New("fingerprint is deferred for a slow accurate-seek fallback")

// A deferred pHash waits fingerprintDeferredBaseDelay*2^(n-1), up to
// fingerprintDeferredMaxDelay, before its nth repair, counting every repair
// the asset has had.
const (
	fingerprintDeferredBaseDelay = 6 * time.Hour
	fingerprintDeferredMaxDelay  = 7 * 24 * time.Hour
)

// FingerprintDeferredRepairDelay is how long a pHash deferred before its
// repairNumber-th repair waits for it: 6 hours for the first, doubling up to
// 7 days. FailGeneratedAsset sets it as the asset's retry_after, so neither
// recovery nor the backfill retries the asset before then.
func FingerprintDeferredRepairDelay(repairNumber int64) time.Duration {
	return doublingDelay(fingerprintDeferredBaseDelay, fingerprintDeferredMaxDelay, repairNumber)
}

// fingerprintNextTry is the sentence telling when a deferred pHash is next
// tried.
func fingerprintNextTry(at time.Time) string {
	return "Next try after " + at.UTC().Format(time.RFC3339) + "."
}

func doublingDelay(base, limit time.Duration, number int64) time.Duration {
	delay := base
	for step := int64(1); step < number && delay < limit; step++ {
		delay *= 2
	}
	return min(delay, limit)
}

// fingerprintableRenditionFilter restricts renditions joined to their scenes
// to videos short enough to fingerprint that have an available filesystem
// copy, optionally in one library.
func fingerprintableRenditionFilter(libraryID string) (string, []any) {
	filter := `renditions.duration_ms>0 AND renditions.duration_ms<=? AND renditions.video_codec<>''`
	args := []any{MaxFingerprintableDurationMS}
	if libraryID != "" {
		filter += ` AND scenes.library_id=?`
		args = append(args, libraryID)
	}
	filter += ` AND (EXISTS (SELECT 1 FROM file_locations
			JOIN library_sources ON library_sources.id=file_locations.source_id
			WHERE file_locations.blob_id=renditions.blob_id AND file_locations.library_id=scenes.library_id
			AND file_locations.available=? AND library_sources.enabled=? AND library_sources.kind=?)
		OR EXISTS (SELECT 1 FROM archive_image_locations
			JOIN file_locations ON file_locations.id=archive_image_locations.archive_location_id
			JOIN library_sources ON library_sources.id=archive_image_locations.source_id
			WHERE archive_image_locations.member_blob_id=renditions.blob_id
			AND archive_image_locations.library_id=scenes.library_id AND archive_image_locations.available=?
			AND file_locations.available=? AND library_sources.enabled=? AND library_sources.kind=?))`
	return filter, append(args, true, true, LibrarySourceKindFilesystem, true, true, true, LibrarySourceKindFilesystem)
}

// missingPHashFilter holds when the blob in blobColumn lacks a pHash of the
// preferred recipe. That is the backfill's work list: a blob still holding
// only an older supported recipe is missing here although matching can use it.
func missingPHashFilter(blobColumn string) (string, []any) {
	return `NOT EXISTS (SELECT 1 FROM media_fingerprints WHERE media_fingerprints.blob_id=` + blobColumn + `
			AND media_fingerprints.algorithm=? AND media_fingerprints.algorithm_version=?)`,
		[]any{FingerprintStashVideoPHash, PreferredPHashRecipe().AlgorithmVersion}
}

// unblockedFingerprintFilter holds when the blob in blobColumn has no
// fingerprint asset of the preferred recipe's generator that is queued,
// running, ready, failed with an unrepairable code, or failed and still
// backing off at now. Assets of older recipes never block, so a ready old
// asset does not stop the newer recipe.
func unblockedFingerprintFilter(blobColumn string, now time.Time) (string, []any) {
	return `NOT EXISTS (SELECT 1 FROM generated_assets WHERE generated_assets.blob_id=` + blobColumn + `
			AND generated_assets.asset_type=? AND generated_assets.generator_version=?
			AND (generated_assets.status IN ('pending','running','ready') OR
				(generated_assets.status='failed' AND (COALESCE(generated_assets.error_code,'') IN (?,?,?) OR
				(generated_assets.retry_after IS NOT NULL AND generated_assets.retry_after>?)))))`,
		append(append([]any{SeekAssetFingerprint, preferredPHashGenerator()}, unrepairableFingerprintCodes...),
			formatHoldTime(now))
}

// FingerprintFailureCount counts failed fingerprint assets with one error code.
type FingerprintFailureCount struct {
	Deferred int64  `json:"deferred"`
	Reason   string `json:"reason"`
	Count    int64  `json:"count"`
}

// LibraryFingerprintStatus summarizes exact pHash coverage and fingerprint
// work for one library. Video counts are distinct available blobs short
// enough to fingerprint; work counts are current fingerprint assets for
// blobs that still lack a current pHash.
type LibraryFingerprintStatus struct {
	Videos               int64                     `json:"videos"`
	WithFingerprint      int64                     `json:"withFingerprint"`
	Missing              int64                     `json:"missing"`
	Queueable            int64                     `json:"queueable"`
	Queued               int64                     `json:"queued"`
	Running              int64                     `json:"running"`
	Failed               int64                     `json:"failed"`
	FailedByReason       []FingerprintFailureCount `json:"failedByReason"`
	CompletedLast24Hours int64                     `json:"completedLast24Hours"`
}

// GetLibraryFingerprintStatus counts pHash coverage and fingerprint work in
// one library as of now.
func (database *Database) GetLibraryFingerprintStatus(ctx context.Context, libraryID string,
	now time.Time) (LibraryFingerprintStatus, error) {
	libraryID = strings.TrimSpace(libraryID)
	if libraryID == "" {
		return LibraryFingerprintStatus{}, ErrLibraryNotFound
	}
	if _, err := database.GetLibrary(ctx, libraryID); err != nil {
		return LibraryFingerprintStatus{}, err
	}
	status := LibraryFingerprintStatus{FailedByReason: []FingerprintFailureCount{}}
	eligible, args := fingerprintableRenditionFilter(libraryID)
	missing, missingArgs := missingPHashFilter("eligible.blob_id")
	unblocked, unblockedArgs := unblockedFingerprintFilter("eligible.blob_id", now)
	args = append(append(append(missingArgs, missingArgs...), unblockedArgs...), args...)
	if err := database.sql.QueryRowContext(ctx, database.bind(`SELECT COUNT(*),
		COALESCE(SUM(CASE WHEN `+missing+` THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN `+missing+` AND `+unblocked+` THEN 1 ELSE 0 END),0)
		FROM (SELECT DISTINCT renditions.blob_id FROM renditions
			JOIN presentations ON presentations.id=renditions.presentation_id
			JOIN editions ON editions.id=presentations.edition_id
			JOIN scenes ON scenes.id=editions.scene_id
			WHERE `+eligible+`) eligible`), args...).Scan(&status.Videos, &status.Missing,
		&status.Queueable); err != nil {
		return LibraryFingerprintStatus{}, fmt.Errorf("count library fingerprint coverage: %w", err)
	}
	status.WithFingerprint = status.Videos - status.Missing

	assetMissing, assetMissingArgs := missingPHashFilter("generated_assets.blob_id")
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT status,COALESCE(error_code,''),COUNT(*),COUNT(*) FILTER (WHERE `+slowSeekDeferredSQL+` AND retry_after IS NOT NULL AND retry_after>?)
		FROM generated_assets WHERE library_id=? AND asset_type=? AND generator_version=?
		AND status IN (?,?,?) AND `+assetMissing+`
		GROUP BY status,COALESCE(error_code,'')`), append([]any{FingerprintDeferredSlowSeek, true, formatHoldTime(now), libraryID, SeekAssetFingerprint,
		preferredPHashGenerator(), GeneratedAssetPending, GeneratedAssetRunning, GeneratedAssetFailed},
		assetMissingArgs...)...)
	if err != nil {
		return LibraryFingerprintStatus{}, fmt.Errorf("count library fingerprint work: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var assetStatus, reason string
		var count, deferred int64
		if err := rows.Scan(&assetStatus, &reason, &count, &deferred); err != nil {
			return LibraryFingerprintStatus{}, fmt.Errorf("scan library fingerprint work: %w", err)
		}
		switch GeneratedAssetStatus(assetStatus) {
		case GeneratedAssetPending:
			status.Queued += count
		case GeneratedAssetRunning:
			status.Running += count
		case GeneratedAssetFailed:
			status.Failed += count
			if reason == "" {
				reason = "unknown"
			}
			status.FailedByReason = append(status.FailedByReason, FingerprintFailureCount{Reason: reason, Count: count, Deferred: deferred})
		}
	}
	if err := rows.Err(); err != nil {
		return LibraryFingerprintStatus{}, fmt.Errorf("iterate library fingerprint work: %w", err)
	}
	sort.Slice(status.FailedByReason, func(left, right int) bool {
		if status.FailedByReason[left].Count != status.FailedByReason[right].Count {
			return status.FailedByReason[left].Count > status.FailedByReason[right].Count
		}
		return status.FailedByReason[left].Reason < status.FailedByReason[right].Reason
	})
	if err := database.sql.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM generated_assets
		WHERE library_id=? AND asset_type=? AND generator_version=? AND status=? AND completed_at>=?`),
		libraryID, SeekAssetFingerprint, preferredPHashGenerator(), GeneratedAssetReady,
		formatTime(now.Add(-24*time.Hour))).Scan(&status.CompletedLast24Hours); err != nil {
		return LibraryFingerprintStatus{}, fmt.Errorf("count recent library fingerprints: %w", err)
	}
	return status, nil
}

// FailedFingerprintAsset is one failed current fingerprint asset. Deferred
// marks a pHash deferred for a slow accurate-seek fallback whose long
// backoff has not passed yet.
type FailedFingerprintAsset struct {
	Reason   string
	ID       string
	Deferred bool
}

// ListFailedFingerprintAssetPage returns the next page of failed current
// fingerprint assets in one library, in ID order after afterAssetID, for
// blobs that still lack a current pHash, each marked Deferred when it is
// deferred for a slow accurate-seek fallback (slowSeekDeferredSQL) and still
// waiting for its retry_after at now. The mark is a snapshot: the bulk retry
// queues through RetryFailedFingerprintAsset, which checks it again.
func (database *Database) ListFailedFingerprintAssetPage(ctx context.Context, libraryID, afterAssetID string,
	limit int, now time.Time) ([]FailedFingerprintAsset, error) {
	if strings.TrimSpace(libraryID) == "" || limit < 1 || limit > 500 {
		return nil, ErrMediaFingerprintInvalid
	}
	missing, missingArgs := missingPHashFilter("generated_assets.blob_id")
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT id, COALESCE(NULLIF(error_code,''),'unknown'),
CASE WHEN `+slowSeekDeferredSQL+` AND retry_after IS NOT NULL AND retry_after>? THEN 1 ELSE 0 END
		FROM generated_assets
		WHERE library_id=? AND asset_type=? AND generator_version=? AND status=? AND id>? AND `+missing+`
		ORDER BY id LIMIT ?`), append(append(append(slowSeekDeferredArgs(), formatHoldTime(now), libraryID,
		SeekAssetFingerprint, preferredPHashGenerator(), GeneratedAssetFailed, afterAssetID), missingArgs...), limit)...)
	if err != nil {
		return nil, fmt.Errorf("list failed fingerprint assets: %w", err)
	}
	defer rows.Close()
	result := make([]FailedFingerprintAsset, 0, limit)
	for rows.Next() {
		var asset FailedFingerprintAsset
		var deferred int
		if err := rows.Scan(&asset.ID, &asset.Reason, &deferred); err != nil {
			return nil, fmt.Errorf("scan failed fingerprint asset: %w", err)
		}
		asset.Deferred = deferred == 1
		result = append(result, asset)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate failed fingerprint assets: %w", err)
	}
	return result, nil
}

// RepairFingerprintAsset queues the automatic repair of a failed fingerprint
// asset whose failure is repairable and whose backoff has passed at now. It
// counts the repair and sets when the next one may run, so a source that
// stays unavailable is retried less and less often but never given up on.
// It reports whether a repair job was created; a repair another pass already
// queued, or one not yet due, creates nothing.
func (database *Database) RepairFingerprintAsset(ctx context.Context, libraryID, assetID string,
	now time.Time) (GeneratedAsset, Job, bool, error) {
	if strings.TrimSpace(libraryID) == "" || strings.TrimSpace(assetID) == "" || now.IsZero() {
		return GeneratedAsset{}, Job{}, false, ErrGeneratedAssetInvalid
	}
	var status, assetType, code, updatedAt string
	var repairs int64
	var retryAfter sql.NullString
	var slowSeekDeferred bool
	err := database.sql.QueryRowContext(ctx, database.bind(`SELECT status,asset_type,COALESCE(error_code,''),
		repair_count,retry_after,slow_seek_deferred,updated_at FROM generated_assets WHERE library_id=? AND id=?`), libraryID, assetID).
		Scan(&status, &assetType, &code, &repairs, &retryAfter, &slowSeekDeferred, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return GeneratedAsset{}, Job{}, false, ErrGeneratedAssetNotFound
	}
	if err != nil {
		return GeneratedAsset{}, Job{}, false, fmt.Errorf("read fingerprint repair: %w", err)
	}
	if status != string(GeneratedAssetFailed) || assetType != string(SeekAssetFingerprint) ||
		!FingerprintFailureRepairable(code) {
		return GeneratedAsset{}, Job{}, false, nil
	}
	if retryAfter.Valid && retryAfter.String > formatHoldTime(now) {
		return GeneratedAsset{}, Job{}, false, nil
	}
	repair := repairs + 1
	// The wait recorded here guards the repair until its job runs: if the
	// repair is interrupted before then, the asset is retried after it. A
	// deferred pHash keeps its own long ladder, the wait its next deferral
	// would set, so an interrupted repair never moves it to the short one;
	// so does one whose deferred run was later canceled or abandoned (its
	// marker outlives the code).
	delay := FingerprintRepairDelay(repair)
	if code == FingerprintDeferredSlowSeek || slowSeekDeferred {
		delay = FingerprintDeferredRepairDelay(repair + 1)
	}
	if repairFingerprintAfterRead != nil {
		repairFingerprintAfterRead()
	}
	// The repair is recorded in the transaction that reopens the asset, and
	// only if the asset is still exactly the failure read above: a run that
	// failed it again in between (a fresh deferral, with its own long wait)
	// changes its code, marker, wait or update time, so this repair records
	// and queues nothing rather than replace that wait with a stale one.
	reserve := func(ctx context.Context, tx *sql.Tx) (bool, error) {
		result, err := tx.ExecContext(ctx, database.bind(`UPDATE generated_assets SET repair_count=?,retry_after=?
			WHERE library_id=? AND id=? AND status=? AND repair_count=? AND COALESCE(error_code,'')=?
			AND slow_seek_deferred=? AND COALESCE(retry_after,'')=? AND updated_at=?`), repair,
			formatHoldTime(now.Add(delay)), libraryID, assetID, GeneratedAssetFailed, repairs, code, slowSeekDeferred,
			retryAfter.String, updatedAt)
		if err != nil {
			return false, fmt.Errorf("record fingerprint repair: %w", err)
		}
		changed, err := result.RowsAffected()
		return err == nil && changed == 1, err
	}
	return database.regenerateThumbnail(ctx, libraryID, assetID, fmt.Sprintf("fingerprint-repair-%s-%d", assetID, repair),
		priorityBackground, time.Time{}, reserve)
}

// repairFingerprintAfterRead, when set by a test, runs between the repair's
// read of the asset and the transaction that records and queues it.
var repairFingerprintAfterRead func()

// RetryFailedFingerprintAsset queues the operator's bulk retry of one
// failed fingerprint asset, as RegenerateThumbnail does, unless at now it is
// deferred for a slow accurate-seek fallback and still inside its wait: then
// it queues nothing and returns ErrFingerprintRetryDeferred. The check is
// part of the update that reopens the asset, so recovery deferring the
// asset after the bulk retry listed it cannot slip past it. An explicit
// retry of one asset (RegenerateThumbnail) still overrides the wait.
func (database *Database) RetryFailedFingerprintAsset(ctx context.Context, libraryID, assetID, idempotencyKey string,
	now time.Time, reason string) (GeneratedAsset, Job, bool, error) {
	if now.IsZero() {
		return GeneratedAsset{}, Job{}, false, ErrGeneratedAssetInvalid
	}
	var reserve func(context.Context, *sql.Tx) (bool, error)
	if reason != "" {
		reserve = func(ctx context.Context, tx *sql.Tx) (bool, error) {
			var id string
			err := tx.QueryRowContext(ctx, database.bind(`SELECT id FROM generated_assets WHERE id=? AND library_id=? AND status='failed' AND COALESCE(NULLIF(error_code,''),'unknown')=? FOR UPDATE`), assetID, libraryID, reason).Scan(&id)
			if errors.Is(err, sql.ErrNoRows) {
				return false, nil
			}
			return err == nil, err
		}
	}
	return database.regenerateThumbnail(ctx, libraryID, assetID, idempotencyKey, priorityBackground, now, reserve)
}
