-- Run with psql -X -f scripts/reconcile-asset-jobs.sql for a read-only report.
-- Review the rows before rerunning with -v expected_digest=<digest from report>.
-- No asset, file, or replacement job is changed.
\set ON_ERROR_STOP on
BEGIN ISOLATION LEVEL REPEATABLE READ;
SET LOCAL lock_timeout = '2s';
SET LOCAL statement_timeout = '20s';
\if :{?expected_digest}
\else
SET TRANSACTION READ ONLY;
\endif

-- Only include old, unleased jobs whose exact asset can still be identified.
-- A pending asset must have a valid, different live replacement.
WITH obsolete AS (
  SELECT j.id, a.id AS asset_id, a.job_id AS replacement, a.asset_type, a.status
  FROM operational_jobs j
  JOIN generated_assets a ON a.library_id=j.library_id AND a.id=j.request_json::jsonb->>'assetId'
  WHERE j.job_type='generated_asset' AND j.status='queued'
    AND j.created_at::timestamptz < now() - interval '1 hour'
    AND coalesce(j.lease_owner,'')='' AND j.lease_expires_at IS NULL
    AND a.updated_at::timestamptz >= j.created_at::timestamptz
    AND NOT EXISTS (SELECT FROM generated_assets current_asset WHERE current_asset.job_id=j.id)
    AND (a.status IN ('ready','failed') OR (a.status='pending' AND EXISTS (
      SELECT FROM operational_jobs r WHERE r.id=a.job_id AND r.library_id=a.library_id
        AND r.request_json::jsonb->>'assetId'=a.id AND r.job_type='generated_asset'
        AND r.status IN ('queued','running')
    )))
\if :{?expected_digest}
  FOR UPDATE OF j, a
\endif
)
SELECT coalesce(jsonb_agg(to_jsonb(obsolete) ORDER BY id),'[]') AS candidates FROM obsolete
\gset
SELECT jsonb_pretty(:'candidates'::jsonb), jsonb_array_length(:'candidates'::jsonb) AS jobs,
       md5(:'candidates') AS digest;
\if :{?expected_digest}
SELECT md5(:'candidates') = :'expected_digest' AS approved
\gset
\if :approved
WITH retired AS (
  UPDATE operational_jobs SET status='cancelled', next_event_sequence=next_event_sequence+1,
    updated_at=to_char(now() AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.US"Z"'),
    completed_at=to_char(now() AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.US"Z"'),
    cancellation_requested_at=to_char(now() AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.US"Z"'),
    updated_unix_nano=(extract(epoch FROM now())*1e9)::bigint
  WHERE id IN (SELECT value->>'id' FROM jsonb_array_elements(:'candidates'::jsonb))
    AND status='queued'
  RETURNING *
)
INSERT INTO operational_job_events
  (id,job_id,library_id,sequence_number,event_type,status,progress_current,progress_total,progress_unit,detail_json,created_at)
SELECT gen_random_uuid()::text,id,library_id,next_event_sequence-1,'cancelled',status,
       progress_current,progress_total,progress_unit,'{"reason":"superseded_asset_job"}',updated_at
FROM retired;
COMMIT;
\else
ROLLBACK;
\echo 'Candidate list changed. Review a new report.'
\quit 1
\endif
\else
ROLLBACK;
\endif
