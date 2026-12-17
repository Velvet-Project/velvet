package storage

import (
	"context"
	"database/sql"

	"fmt"

	"strings"
	"time"
)

// Clip thumbnails are retired in the hourly retention
// pass, because nothing else does it: they are made on demand by any reader,
// they are not linked to a rendition (so a file replacement does not stale
// them as it does seek assets), and the superseded-generator prune keeps
// ready assets.
//
//   - A file that is no longer any scene's rendition (it was replaced, or its
//     scene was removed) has no use for its clip thumbnails: its ready, failed
//     and stale ones are retired.
//   - A file keeps at most ClipThumbnailsKeptPerFile ready ones; beyond that
//     the oldest are retired. Serving records nothing, so oldest is by when
//     each was made: one made again counts as new.
//   - Retired ones, and only those, are then deleted, row and stored file.
//
// Retiring makes a clip thumbnail stale with the error code
// ClipThumbnailRetiredCode. A clip thumbnail that is stale for any other
// reason is never deleted: a completed scan
// stales every ready asset of a file it did not find, and a share that comes
// back as an empty mount would otherwise lose every clip thumbnail of every
// file at the next pass. Such a one keeps its row and its file, and is made
// again when it is next asked for once the file is back. A retired one asked
// for again before the pass deletes it is made again too, which clears the
// code, so the pass keeps it.
//
// ClipThumbnailsKeptPerFile is well beyond the distinct clip starts one scene
// gathers across every account (a person saves a handful per scene), so only
// a file asked for at very many moments loses any; at 640x360 JPEG it bounds
// one file's clip thumbnails to some tens of megabytes.
const ClipThumbnailsKeptPerFile = 300

// ClipThumbnailRetiredCode is the error code of a stale clip thumbnail that
// the retention pass retired and will delete.
const ClipThumbnailRetiredCode = "clip_thumbnail_retired"

// clipThumbnailAssetSQL matches a clip thumbnail asset named assets.
const clipThumbnailAssetSQL = `assets.asset_type='thumbnail' AND assets.parameters_json LIKE '%"recipeVersion":"` +
	ClipThumbnailRecipeVersion + `"%'`

// clipThumbnailOrphanSQL matches a clip thumbnail row of generated_assets
// whose file is no longer any scene's rendition in its library.
const clipThumbnailOrphanSQL = `NOT EXISTS (
				SELECT 1 FROM renditions rendition
				JOIN presentations presentation ON presentation.id=rendition.presentation_id
				JOIN editions edition ON edition.id=presentation.edition_id
				JOIN scenes scene ON scene.id=edition.scene_id
				WHERE rendition.blob_id=generated_assets.blob_id AND scene.library_id=generated_assets.library_id)`

// clipThumbnailRetiredSQL matches a retired clip thumbnail named assets.
const clipThumbnailRetiredSQL = `assets.status='stale' AND assets.error_code='` + ClipThumbnailRetiredCode + `'`

// ManagedFileRemover deletes a stored generated file by its storage key; a
// file already gone is not an error.
type ManagedFileRemover func(ctx context.Context, storageKey string) error

// PruneClipThumbnails retires up to limit clip thumbnails no longer needed
// and deletes up to limit retired ones, row and stored file, and reports how
// many it deleted. A row is deleted only together with its file: when the
// file cannot be removed, the failure is logged, the row stays retired for
// the next pass, and the rest of the batch goes on. A row that is no longer
// retired (one asked for again meanwhile) is left with its file.
func (database *Database) PruneClipThumbnails(ctx context.Context, now time.Time, limit int,
	remove ManagedFileRemover) (int64, error) {
	if now.IsZero() || limit < 1 || limit > 10_000 || remove == nil {
		return 0, fmt.Errorf("%w: clip thumbnail retention parameters are invalid", ErrGeneratedAssetInvalid)
	}
	if err := database.retireClipThumbnails(ctx, now, limit); err != nil {
		return 0, err
	}
	return database.removeRetiredAssets(ctx, limit, remove, clipThumbnailRetiredSQL+" AND "+clipThumbnailAssetSQL, database.retireThumbnailRow)
}

func (database *Database) retireThumbnailRow(ctx context.Context, tx *sql.Tx, id, _ string) (bool, error) {
	// It is deleted only while it still qualifies, as retire chose it: its
	// file is no longer any scene's rendition in its library, or its file
	// still keeps ClipThumbnailsKeptPerFile ready ones. A file scanned back
	// meanwhile (original bytes restored) keeps it.
	result, err := tx.ExecContext(ctx, database.bind(`DELETE FROM generated_assets WHERE id=? AND status=?
		AND error_code=? AND (`+clipThumbnailOrphanSQL+` OR (SELECT COUNT(*) FROM generated_assets kept
			WHERE kept.library_id=generated_assets.library_id AND kept.blob_id=generated_assets.blob_id
			AND kept.status=? AND kept.asset_type='thumbnail' AND kept.parameters_json LIKE '%"recipeVersion":"`+
		ClipThumbnailRecipeVersion+`"%')>=?)`),
		id, GeneratedAssetStale, ClipThumbnailRetiredCode, GeneratedAssetReady, ClipThumbnailsKeptPerFile)
	if err != nil {
		return false, fmt.Errorf("delete retired generated asset: %w", err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if count != 1 {
		// No longer qualifying: drop the marker so a later pass, or a scan
		// that stales it for a missing file, never deletes it, and a request
		// makes it again. A row no longer retired is left as it is.
		if _, err := tx.ExecContext(ctx, database.bind(`UPDATE generated_assets SET error_code=NULL,error_message=NULL
			WHERE id=? AND status=? AND error_code=?`), id, GeneratedAssetStale, ClipThumbnailRetiredCode); err != nil {
			return false, fmt.Errorf("keep a generated asset no longer retired: %w", err)
		}
		return false, nil
	}
	return true, nil
}

// retireClipThumbnails retires up to limit clip thumbnails of files no longer
// any scene's rendition, then up to limit ready ones past a file's
// ClipThumbnailsKeptPerFile newest, oldest first. A retired one serves
// nothing: a reader asking for it makes it again.
func (database *Database) retireClipThumbnails(ctx context.Context, now time.Time, limit int) error {
	at := formatTime(now)
	const message = "Retired by clip thumbnail retention."
	if _, err := database.sql.ExecContext(ctx, database.bind(`UPDATE generated_assets SET status=?,error_code=?,
		error_message=?,stale_at=?,updated_at=? WHERE status IN (?,?,?) AND COALESCE(error_code,'')<>?
		AND id IN (SELECT assets.id FROM generated_assets assets
			WHERE assets.status IN (?,?,?) AND COALESCE(assets.error_code,'')<>? AND `+clipThumbnailAssetSQL+`
			AND `+strings.ReplaceAll(clipThumbnailOrphanSQL, "generated_assets.", "assets.")+`
			ORDER BY assets.id LIMIT ?)`),
		GeneratedAssetStale, ClipThumbnailRetiredCode, message, at, at,
		GeneratedAssetReady, GeneratedAssetFailed, GeneratedAssetStale, ClipThumbnailRetiredCode,
		GeneratedAssetReady, GeneratedAssetFailed, GeneratedAssetStale, ClipThumbnailRetiredCode, limit); err != nil {
		return fmt.Errorf("retire clip thumbnails of replaced files: %w", err)
	}
	// A file keeps its newest ready ones: the latest made, then the latest
	// first requested, then the lowest ID. The batch retires the rest in the
	// opposite order, the oldest first, so every run picks the same ones.
	if _, err := database.sql.ExecContext(ctx, database.bind(`UPDATE generated_assets SET status=?,error_code=?,
		error_message=?,stale_at=?,updated_at=? WHERE status=? AND id IN (SELECT ranked.id FROM (
			SELECT assets.id, assets.completed_at, assets.created_at, ROW_NUMBER() OVER (
				PARTITION BY assets.library_id,assets.blob_id
				ORDER BY assets.completed_at DESC, assets.created_at DESC, assets.id) AS position
			FROM generated_assets assets WHERE assets.status=? AND `+clipThumbnailAssetSQL+`) ranked
			WHERE ranked.position>? ORDER BY ranked.completed_at, ranked.created_at, ranked.id DESC LIMIT ?)`),
		GeneratedAssetStale, ClipThumbnailRetiredCode, message, at, at, GeneratedAssetReady,
		GeneratedAssetReady, ClipThumbnailsKeptPerFile, limit); err != nil {
		return fmt.Errorf("retire clip thumbnails past a file's bound: %w", err)
	}
	return nil
}
