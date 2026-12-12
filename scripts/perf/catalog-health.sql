-- Run with psql -X -v ON_ERROR_STOP=1. Optional -v library_id=...
-- No catalog values or query texts are returned.
BEGIN READ ONLY;
SET LOCAL statement_timeout = '5s';
SET LOCAL lock_timeout = '250ms';
SET LOCAL TIME ZONE 'UTC';
\if :{?library_id}
SET LOCAL velvet.probe_library = :'library_id';
\endif
SELECT pg_size_pretty(pg_database_size(current_database())) AS db_size, stats_reset,
       EXISTS (SELECT FROM pg_extension WHERE extname='pg_stat_statements') AS statement_stats_installed
FROM pg_stat_database WHERE datname=current_database();
SELECT relname, pg_size_pretty(pg_total_relation_size(relid)) AS total,
       n_live_tup, n_dead_tup, last_autovacuum, last_autoanalyze
FROM pg_stat_user_tables ORDER BY n_dead_tup DESC LIMIT 10;
SELECT indexrelid::regclass AS invalid_index FROM pg_index WHERE NOT indisvalid OR NOT indisready;
-- Zero reads in this statistics window are a review signal only.
SELECT indexrelname, pg_size_pretty(pg_relation_size(indexrelid)) AS size
FROM pg_stat_user_indexes JOIN pg_index USING (indexrelid)
WHERE idx_scan=0 AND NOT indisunique AND pg_relation_size(indexrelid)>=10485760
ORDER BY pg_relation_size(indexrelid) DESC LIMIT 10;
SELECT count(*) AS provider_events_last_5m FROM metadata_provider_events
WHERE occurred_at >= to_char(now()-interval '5 minutes','YYYY-MM-DD"T"HH24:MI:SS');
SELECT platform, journey, count(*) AS samples,
       percentile_disc(ARRAY[0.5,0.95]) WITHIN GROUP (ORDER BY duration_ms) AS median_p95_ms
FROM performance_journey_samples WHERE recorded_at >= to_char(now()-interval '24 hours','YYYY-MM-DD"T"HH24:MI:SS')
GROUP BY platform, journey ORDER BY platform, journey;

-- Index probes only. Excludes hydration, authorization, transport and rendering.
DO $$
DECLARE
  lib text := coalesce(current_setting('velvet.probe_library', true), (SELECT id FROM libraries ORDER BY id LIMIT 1));
  kind_name text;
  plan json;
  times float[];
  stmt text;
BEGIN
  IF NOT EXISTS (SELECT FROM libraries WHERE id=lib) THEN RAISE EXCEPTION 'Missing probe library'; END IF;
  FOREACH kind_name IN ARRAY ARRAY['scene','film','image','performer','studio','tag'] LOOP
    times := '{}';
    stmt := CASE WHEN kind_name IN ('scene','film','image')
      THEN 'SELECT id FROM browse_page_members WHERE library_id=$1 AND kind=$2 ORDER BY created_at DESC,id DESC LIMIT 50'
      ELSE 'SELECT id FROM catalog_entities WHERE library_id=$1 AND kind=$2 ORDER BY name_key,id LIMIT 50' END;
    FOR i IN 1..21 LOOP
      EXECUTE 'EXPLAIN (ANALYZE,BUFFERS,FORMAT JSON,TIMING OFF) ' || stmt INTO plan USING lib,kind_name;
      IF i>1 THEN times := array_append(times,(plan->0->>'Execution Time')::float); END IF;
    END LOOP;
    RAISE NOTICE '% rows=% median/p95 ms=% index=%',kind_name,plan->0->'Plan'->>'Actual Rows',
      (SELECT percentile_disc(ARRAY[0.5,0.95]) WITHIN GROUP (ORDER BY ms) FROM unnest(times) ms),
      plan->0->'Plan'->'Plans'->0->>'Index Name';
  END LOOP;
END $$;
ROLLBACK;
