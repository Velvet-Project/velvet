package storage

import (
	"context"
	"fmt"
	"time"
)

// Take the newest titles by catalog creation, not by the date a repair walk
// happened to queue their sprites. The inner limit walks scenes_library_created_idx
// backwards per library. Bound the combined window before following rendition
// links, even if none of those titles still has work. OFFSET 0 keeps the
// planner probing jobs by ID rather than joining/sorting the whole sprite queue.
const recentSpriteTitles = 128

// ListRecentSpriteJobs finds background work only. It never marks jobs as
// viewed: fresh additions still obey the preview generation policy.
func (database *Database) ListRecentSpriteJobs(ctx context.Context, limit int, skipHeavy bool) ([]Job, error) {
	if limit < 1 || limit > 500 {
		return nil, fmt.Errorf("%w: recent sprite job limit is invalid", ErrInvalidJob)
	}
	predicate, args, err := generatedAssetLanePredicate(GeneratedAssetJobLaneSprite, skipHeavy)
	if err != nil {
		return nil, err
	}
	query := `WITH recent AS MATERIALIZED (
   SELECT s.id,s.created_at,l.id library_id FROM libraries l
   CROSS JOIN LATERAL (SELECT id,created_at FROM scenes
     WHERE library_id=l.id ORDER BY created_at DESC,id DESC LIMIT ?) s
   ORDER BY s.created_at DESC,s.id DESC LIMIT ?
 )
 SELECT candidate.* FROM recent
 CROSS JOIN LATERAL (
   SELECT ` + qualifiedJobColumns + `
   FROM editions e
   JOIN presentations p ON p.edition_id=e.id
   JOIN renditions r ON r.presentation_id=p.id
   JOIN generated_asset_renditions link ON link.rendition_id=r.id
   JOIN generated_assets assets ON assets.id=link.asset_id AND assets.blob_id=r.blob_id
   JOIN operational_jobs jobs ON jobs.id=assets.job_id
   WHERE e.scene_id=recent.id AND assets.library_id=recent.library_id
   AND assets.status='pending' AND jobs.library_id=recent.library_id
   AND jobs.job_type=? AND jobs.status=? AND ` + predicate + `
   AND jobs.claim_not_before_unix_nano<=? OFFSET 0
 ) candidate
 ORDER BY recent.created_at DESC,recent.id DESC,candidate.created_at,candidate.id LIMIT ?`
	arguments := append([]any{recentSpriteTitles, recentSpriteTitles, JobTypeGeneratedAsset, JobQueued}, args...)
	return database.listRunnableGeneratedAssetJobQuery(ctx, query, append(arguments, time.Now().UnixNano(), limit))
}
