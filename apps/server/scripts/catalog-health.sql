-- Run on demand with psql. No titles, paths, account or provider IDs leave the database.
BEGIN READ ONLY;
SET LOCAL statement_timeout = '10s';
SELECT count(*) FILTER (WHERE NOT indisvalid OR NOT indisready) AS invalid_indexes
FROM pg_index;
SELECT count(*) AS unvalidated_constraints FROM pg_constraint WHERE NOT convalidated;

-- Scheduled targets across enabled sources. Holds and matching policy can defer work.
SELECT t.purpose, count(*) AS scheduled,
       count(*) FILTER (WHERE t.next_refresh_at::timestamptz <= now()) AS due
FROM metadata_provider_refresh_targets t JOIN metadata_providers p ON p.id=t.provider_id
WHERE p.enabled AND p.outbound_enabled
GROUP BY t.purpose ORDER BY t.purpose;

-- Raw rendition inventory only. This is not the number of playable Clips.
SELECT count(*) AS measured,
       count(*) FILTER (WHERE height > width) AS portrait,
       count(*) FILTER (WHERE height = width) AS square
FROM renditions WHERE height > 0 AND width > 0;

WITH films AS (
 SELECT DISTINCT s.library_id, s.scene_id
 FROM metadata_providers p JOIN scene_external_aliases s
 ON s.library_id=p.library_id AND s.namespace=p.provider_key
 WHERE p.plugin_id='app.velvetproject.metadata.tmdb'
), covers AS (
 SELECT f.library_id,f.scene_id,
        bool_or(a.status='ready' AND c.priority_key LIKE 'plugin-tmdb/%'
          AND (a.parameters_json::jsonb->>'width')::int > (a.parameters_json::jsonb->>'height')::int) AS has_backdrop,
        bool_or(a.status IN ('failed','stale')) AS needs_attention,
        bool_or(a.status='ready') AS has_candidate
 FROM films f LEFT JOIN catalog_artwork_candidates c
 ON c.library_id=f.library_id AND c.target_kind='scene' AND c.target_id=f.scene_id AND c.role='cover'
 LEFT JOIN generated_assets a ON a.id=c.asset_id AND a.library_id=f.library_id
 GROUP BY f.library_id,f.scene_id
)
SELECT count(*) AS matched_films,
 count(*) FILTER(WHERE has_candidate IS NOT TRUE) AS no_ready_candidate,
 count(*) FILTER(WHERE has_backdrop IS NOT TRUE) AS no_confirmed_tmdb_backdrop,
 count(*) FILTER(WHERE needs_attention) AS failed_or_stale_candidate
FROM covers;
ROLLBACK;
