package storage

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// Full-length seek videos are a cache. Keep the newest 64 GiB, allowing
// temporary overage for recent work, live sessions and unavailable sources.
const seekVideoBudgetBytes = 64 << 30
const retiredVideoSQL = `assets.status='stale' AND assets.error_code='video_retired'
 AND assets.asset_type IN ('seek_video','preview') AND assets.storage_key=assets.id||'.mp4'`

const replaceablePreviewSQL = `assets.asset_type='preview' AND assets.generator_version='preview-video-v1'
 AND EXISTS (SELECT 1 FROM generated_asset_renditions old_link
 JOIN generated_asset_renditions new_link ON new_link.rendition_id=old_link.rendition_id
 JOIN generated_assets newer ON newer.id=new_link.asset_id
 WHERE old_link.asset_id=assets.id AND newer.library_id=assets.library_id AND newer.blob_id=assets.blob_id
 AND newer.asset_type='preview' AND newer.status='ready' AND newer.created_at>assets.created_at
 AND newer.generator_version IN ('preview-video-v2','preview-video-v3')
 AND newer.parameters_json LIKE '%"segmentStarts":%' AND newer.size_bytes>0 AND newer.storage_key<>''
 AND newer.storage_key<>assets.storage_key)`

const regenerableSeekSQL = `assets.asset_type='seek_video' AND assets.generator_version='seek-video-v1'
 AND EXISTS (SELECT 1 FROM file_locations f JOIN library_sources s ON s.id=f.source_id
 WHERE f.blob_id=assets.blob_id AND f.library_id=assets.library_id AND f.available AND s.enabled AND s.kind='filesystem')
 AND NOT EXISTS (SELECT 1 FROM playback_sessions p WHERE p.library_id=assets.library_id
 AND p.blob_id=assets.blob_id AND p.status IN ('pending','running','ready') AND p.expires_at>?)`

// PruneGeneratedVideos retires only local, asset-owned MP4s. Commit the stale
// marker before unlinking so a failed delete can be retried after a restart.
func (database *Database) PruneGeneratedVideos(ctx context.Context, now time.Time, limit int, remove ManagedFileRemover) (int64, error) {
	if now.IsZero() || limit < 1 || limit > 10000 || remove == nil {
		return 0, ErrGeneratedAssetInvalid
	}
	at := formatTime(now)
	cutoff := formatTime(now.Add(-24 * time.Hour))
	// Rank the oldest eligible files against the total overage. Protected
	// bytes still count toward the budget. Stop once the excess is covered.
	_, err := database.sql.ExecContext(ctx, database.bind(`WITH cache AS (
 SELECT id,library_id,blob_id,asset_type,generator_version,updated_at,size_bytes,
 SUM(size_bytes) OVER ()-? AS excess FROM generated_assets
 WHERE asset_type='seek_video' AND status='ready' AND storage_key=id||'.mp4' AND size_bytes>0
 ), ranked AS (
 SELECT id,excess,SUM(size_bytes) OVER (ORDER BY updated_at,id)-size_bytes AS prior_bytes,updated_at
 FROM cache assets WHERE excess>0 AND updated_at<? AND `+regenerableSeekSQL+`
 ), candidates AS (
 SELECT id,updated_at FROM ranked WHERE prior_bytes<excess
 UNION ALL
 SELECT assets.id,assets.updated_at FROM generated_assets assets
 WHERE assets.status='ready' AND assets.storage_key=assets.id||'.mp4' AND assets.updated_at<?
 AND `+replaceablePreviewSQL+`
 ORDER BY updated_at,id LIMIT ?
 )
 UPDATE generated_assets SET status='stale',error_code='video_retired',stale_at=?,updated_at=?
 WHERE id IN (SELECT id FROM candidates) AND status='ready' AND updated_at<? AND storage_key=id||'.mp4'`),
		seekVideoBudgetBytes, cutoff, at, cutoff, limit, at, at, cutoff)
	if err != nil {
		return 0, fmt.Errorf("retire generated videos: %w", err)
	}
	return database.removeRetiredAssets(ctx, limit, remove, retiredVideoSQL, database.retireVideoRow)
}

// Keep a small seek record so the catalog walk skips evicted videos.
// An explicit player request can still regenerate a stale asset.
func (database *Database) retireVideoRow(ctx context.Context, tx *sql.Tx, id, key string) (bool, error) {
	result, err := tx.ExecContext(ctx, database.bind(`UPDATE generated_assets assets
 SET storage_key=NULL,size_bytes=NULL,checksum=NULL,job_id=NULL,completed_at=NULL
 WHERE assets.id=? AND assets.storage_key=? AND `+retiredVideoSQL+` AND `+regenerableSeekSQL), id, key, formatTime(time.Now()))
	if err != nil {
		return false, err
	}
	if n, err := result.RowsAffected(); err != nil || n != 0 {
		return n == 1, err
	}
	result, err = tx.ExecContext(ctx, database.bind(`DELETE FROM generated_assets assets
 WHERE assets.id=? AND assets.storage_key=? AND `+retiredVideoSQL+` AND `+replaceablePreviewSQL), id, key)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}
