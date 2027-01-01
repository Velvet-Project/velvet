package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"
)

// finishedJobs fills a database with finished jobs and their ready assets, and with the statistics autovacuum leaves:
// they know of no queued job.
func finishedJobs(t testing.TB, database *Database, count int) {
	t.Helper()
	fillJobs(t, database,
		`INSERT INTO media_blobs (id,sha256,size_bytes,created_at) VALUES ('b',repeat('b',64),1,'2026-01-01T00:00:00Z'),('heavy',repeat('c',64),1,'2026-01-01T00:00:00Z')`,
		fmt.Sprintf(`INSERT INTO operational_jobs (id,library_id,job_type,status,progress_current,progress_total,progress_unit,attempt,max_attempts,
			lease_owner,result_json,request_json,error_code,error_message,next_event_sequence,completed_at,updated_unix_nano,created_at,updated_at)
			SELECT md5('done'||i)::uuid,'%s','generated_asset','succeeded',0,0,'',1,3,'','{}','{}','','',3,'2026-01-01T00:00:00Z',0,
			'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z' FROM generate_series(1,%d) i`, defaultLibraryID, count),
		fmt.Sprintf(`INSERT INTO generated_assets (id,library_id,blob_id,asset_type,generator_version,parameters_json,identity_digest,status,
			attempt_count,job_id,created_at,updated_at) SELECT md5('ready'||i)::uuid,'%s','b',(ARRAY['perceptual_fingerprint','thumbnail','sprite'])[1+i%%3],
			'v1','{}','done'||i,'ready',1,md5('done'||i)::uuid,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z' FROM generate_series(1,%d) i`,
			defaultLibraryID, count))
	if _, err := database.sql.ExecContext(context.Background(), `VACUUM ANALYZE operational_jobs, generated_assets`); err != nil {
		t.Fatal(err)
	}
}

func fillJobs(t testing.TB, database *Database, statements ...string) {
	t.Helper()
	tx, err := database.sql.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, statement := range append([]string{`SET LOCAL session_replication_role = replica`}, statements...) {
		if _, err := tx.ExecContext(context.Background(), statement); err != nil {
			t.Fatalf("%.120s: %v", statement, err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

// waitingJobs are the statements that queue count jobs with the SQL expressions, over a number i, for their asset.
func waitingJobs(count int, assetType, parameters, request string) []string {
	return []string{fmt.Sprintf(`INSERT INTO operational_jobs (id,library_id,job_type,status,progress_current,progress_total,progress_unit,attempt,max_attempts,
			lease_owner,result_json,request_json,error_code,error_message,next_event_sequence,updated_unix_nano,created_at,updated_at)
			SELECT md5('wait'||i)::uuid,'%s','generated_asset','queued',0,0,'',0,3,'','{}',%s,'','',1,0,'2026-01-02T00:00:00Z','2026-01-02T00:00:00Z'
			FROM generate_series(1,%d) i`, defaultLibraryID, request, count),
		fmt.Sprintf(`INSERT INTO generated_assets (id,library_id,blob_id,asset_type,generator_version,parameters_json,identity_digest,status,
			attempt_count,job_id,created_at,updated_at) SELECT md5('pending'||i)::uuid,'%s','b',%s,'v1',%s,'wait'||i,'pending',0,md5('wait'||i)::uuid,
			'2026-01-02T00:00:00Z','2026-01-02T00:00:00Z' FROM generate_series(1,%d) i`, defaultLibraryID, assetType, parameters, count)}
}

const providerRecipe = `'{"recipeVersion":"provider-1"}'`

// lanesByAsset are the lanes that start at the active assets and read each one's job.
var lanesByAsset = []GeneratedAssetJobLane{GeneratedAssetJobLaneFingerprint, GeneratedAssetJobLanePHashBackfill, GeneratedAssetJobLaneStereoPreview,
	GeneratedAssetJobLaneSeekVideo, GeneratedAssetJobLaneBackground, GeneratedAssetJobLaneArtwork, GeneratedAssetJobLaneInteractiveArtwork}

// A lane reads each waiting job once, by its ID, whether or not the statistics know of the queue.
func TestLanesReadEachWaitingJobOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openUpgraded(t)
	finishedJobs(t, database, 20_000)
	const waiting = 1_200
	fillJobs(t, database, waitingJobs(waiting, `(ARRAY['perceptual_fingerprint','thumbnail','preview','preview_stereo','seek_video','thumbnail'])[1+i%6]`,
		`CASE WHEN i%6=5 THEN `+providerRecipe+` ELSE '{}' END`, `'{}'`)...)
	for _, statistics := range []string{"without the queue", "with the queue"} {
		for _, lane := range lanesByAsset {
			traced, trace := tracedDatabase(t, database)
			if _, err := traced.ListRunnableGeneratedAssetJobs(ctx, lane, 8); err != nil {
				t.Fatal(err)
			}
			query := trace.statements[0]
			var text string
			if err := database.sql.QueryRowContext(ctx, `EXPLAIN (ANALYZE, BUFFERS, TIMING OFF, FORMAT JSON) `+query.SQL, query.Args...).Scan(&text); err != nil {
				t.Fatal(err)
			}
			var plans []struct{ Plan searchScanNode }
			if err := json.Unmarshal([]byte(text), &plans); err != nil {
				t.Fatal(err)
			}
			scan := searchScan{rows: map[string]float64{}, nested: map[string]bool{}}
			plans[0].Plan.addTo(scan)
			if rows := scan.rows["operational_jobs"]; rows > waiting {
				t.Errorf("statistics %s, lane %v: %.0f rows of operational_jobs for %d waiting jobs\n%s", statistics, lane, rows, waiting, text)
			}
		}
		if _, err := database.sql.ExecContext(ctx, `ANALYZE operational_jobs, generated_assets`); err != nil {
			t.Fatal(err)
		}
	}
}

// laneReference is a lane's list as it was asked for before its jobs were read by ID alone.
func laneReference(t *testing.T, lane GeneratedAssetJobLane, limit int, skipHeavy bool, held []SeekAssetKind) (string, []any) {
	t.Helper()
	now := time.Now().UnixNano()
	if lane == GeneratedAssetJobLaneArtwork || lane == GeneratedAssetJobLaneInteractiveArtwork {
		priority, order := "NOT "+interactiveAssetJobSQL, `EXISTS (SELECT 1 FROM catalog_artwork_bindings b WHERE b.asset_id=assets.id
			AND ((b.target_kind='performer' AND b.role='portrait') OR (b.target_kind='scene' AND b.role='cover'))) DESC, `
		if lane == GeneratedAssetJobLaneInteractiveArtwork {
			priority, order = interactiveAssetJobSQL+` AND request_json NOT LIKE '%`+sceneOpenRequestFragment+`%' AND NOT `+previewOnViewJobSQL, ""
		}
		return `SELECT jobs.id FROM generated_assets assets CROSS JOIN LATERAL (SELECT * FROM operational_jobs WHERE id=assets.job_id AND job_type=?
			AND status=? AND claim_not_before_unix_nano<=? AND ` + priority + ` OFFSET 0) jobs WHERE ` + nonSpriteQueueSQL + ` AND ` + providerThumbnailSQL +
			excludeHeavyBackgroundSQL(skipHeavy) + ` ORDER BY ` + order + `jobs.created_at,jobs.id LIMIT ?`, []any{JobTypeGeneratedAsset, JobQueued, now, limit}
	}
	predicate, arguments, err := generatedAssetLanePredicate(lane, skipHeavy)
	if err != nil {
		t.Fatal(err)
	}
	heldPredicate, heldArguments := heldAssetTypesSQL(held)
	order := ""
	if lane == GeneratedAssetJobLaneBackground {
		heldPredicate += " AND NOT jobs." + previewRefreshJobSQL
		order = "(assets.asset_type='thumbnail') DESC, (assets.asset_type='vtt') DESC, "
	}
	return `SELECT jobs.id FROM generated_assets assets CROSS JOIN LATERAL (SELECT * FROM operational_jobs WHERE id=assets.job_id AND job_type=?
		AND status=? OFFSET 0) jobs WHERE ` + nonSpriteQueueSQL + ` AND ` + predicate + heldPredicate + ` AND jobs.claim_not_before_unix_nano<=?
		ORDER BY ` + order + `jobs.created_at,jobs.id LIMIT ?`, append(append(append([]any{JobTypeGeneratedAsset, JobQueued}, arguments...), heldArguments...), now, limit)
}

// Each lane offers the same jobs in the same order as before, whatever the queue holds.
func TestLanesOfferTheSameJobsInEveryState(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openUpgraded(t)
	finishedJobs(t, database, 300)
	fillJobs(t, database, `INSERT INTO media_inspections SELECT (jsonb_populate_record(NULL::media_inspections, jsonb_build_object('blob_id','heavy','width',8000,
		'height',4000)||(SELECT jsonb_object_agg(attname, CASE WHEN format_type(atttypid,atttypmod) LIKE 'character%' OR atttypid='text'::regtype THEN '""'::jsonb
		WHEN atttypid='boolean'::regtype THEN 'false'::jsonb ELSE '0'::jsonb END) FROM pg_attribute WHERE attrelid='media_inspections'::regclass AND attnum>0
		AND NOT attisdropped AND attnotnull AND attname NOT IN ('blob_id','width','height')))).*`)
	random := rand.New(rand.NewPCG(1, 2))
	pick := func(values ...string) string { return values[random.IntN(len(values))] }
	compared, offered := 0, 0
	for round := range 12 {
		rows := []string{`DELETE FROM generated_assets WHERE identity_digest LIKE 'random%'`, `DELETE FROM operational_jobs WHERE idempotency_key LIKE 'random%'`,
			`DELETE FROM catalog_artwork_bindings`}
		for i := range 50 + random.IntN(700) {
			request := "{" + strings.Join(slices.DeleteFunc([]string{pick("", "", "", interactiveRequestFragment), pick("", "", "", sceneOpenRequestFragment),
				pick("", "", "", previewOnViewRequestFragment), pick("", "", phashBackfillRequestFragment), pick("", "", "", previewRefreshRequestFragment)},
				func(part string) bool { return part == "" }), ",") + "}"
			later := int64(0)
			if random.IntN(5) == 0 {
				later = time.Now().Add(time.Hour).UnixNano()
			}
			created := fmt.Sprintf("2026-01-02T00:00:%02dZ", random.IntN(6))
			rows = append(rows, fmt.Sprintf(`INSERT INTO operational_jobs (id,library_id,job_type,idempotency_key,status,progress_current,progress_total,progress_unit,
				attempt,max_attempts,lease_owner,result_json,request_json,error_code,error_message,next_event_sequence,updated_unix_nano,created_at,updated_at,
				claim_not_before_unix_nano) VALUES (md5('random%d')::uuid,'%s','%s','random%d','%s',0,0,'',0,3,'','{}','%s','','',1,0,'%s','%s',%d)`, i, defaultLibraryID,
				pick("generated_asset", "generated_asset", "generated_asset", "library_scan"), i, pick("queued", "queued", "queued", "queued", "queued", "running", "failed", "succeeded", "cancelling"),
				request, created, created, later))
			job := fmt.Sprintf("md5('random%d')::uuid", i)
			if random.IntN(12) == 0 {
				job = "NULL"
			}
			rows = append(rows, fmt.Sprintf(`INSERT INTO generated_assets (id,library_id,blob_id,asset_type,generator_version,parameters_json,identity_digest,status,
				attempt_count,job_id,created_at,updated_at) VALUES (md5('asset%d')::uuid,'%s','%s','%s','v1','%s','random%d','%s',0,%s,'%s','%s')`, i, defaultLibraryID,
				pick("b", "b", "heavy"), pick("perceptual_fingerprint", "thumbnail", "thumbnail", "preview", "preview_stereo", "seek_video", "sprite", "vtt", "heatmap"),
				pick("{}", `{"recipeVersion":""}`, `{"recipeVersion":"scene-cover-v2"}`, `{"recipeVersion":"provider-1"}`, `{"recipeVersion":"provider-1"}`), i,
				pick("pending", "pending", "running", "failed", "stale", "ready"), job, created, created))
		}
		fillJobs(t, database, rows...)
		if round%2 == 1 {
			if _, err := database.sql.ExecContext(ctx, `ANALYZE operational_jobs, generated_assets`); err != nil {
				t.Fatal(err)
			}
		}
		for _, lane := range lanesByAsset {
			for _, held := range [][]SeekAssetKind{nil, {SeekAssetPreview}, {SeekAssetPreview, SeekAssetStereoPreview, SeekAssetSprite}} {
				for _, skipHeavy := range []bool{false, true} {
					for _, limit := range []int{3, 500} {
						query, arguments := laneReference(t, lane, limit, skipHeavy, held)
						want := []string{}
						rows, err := database.sql.QueryContext(ctx, database.bind(query), arguments...)
						if err != nil {
							t.Fatal(err)
						}
						for rows.Next() {
							var id string
							if err := rows.Scan(&id); err != nil {
								t.Fatal(err)
							}
							want = append(want, id)
						}
						if err := rows.Err(); err != nil {
							t.Fatal(err)
						}
						_ = rows.Close()
						jobs, err := database.ListRunnableGeneratedAssetJobsHolding(ctx, lane, limit, skipHeavy, held)
						if err != nil {
							t.Fatal(err)
						}
						got := []string{}
						for _, job := range jobs {
							// An otherwise empty background lane offers a preview replacement, which this list leaves out.
							if len(want) > 0 || !strings.Contains(string(job.RequestJSON), previewRefreshRequestFragment) {
								got = append(got, job.ID)
							}
						}
						compared, offered = compared+1, offered+len(want)
						if !slices.Equal(got, want) {
							t.Fatalf("round %d, lane %v, held %v, without heavy %v, limit %d:\n got %v\nwant %v", round, lane, held, skipHeavy, limit, got, want)
						}
					}
				}
			}
		}
	}
	if offered < compared {
		t.Fatalf("only %d jobs in %d lists", offered, compared)
	}
}

// No connection keeps a plan of these lists: one made while hardly any job was stored would read the whole table for
// each asset once many jobs wait.
func TestLanesKeepNoPlan(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openUpgraded(t)
	database.sql.SetMaxOpenConns(1) // So that every list runs where the plans are looked for.
	for range 8 {
		for _, lane := range lanesByAsset {
			if _, err := database.ListRunnableGeneratedAssetJobs(ctx, lane, 8); err != nil {
				t.Fatal(err)
			}
		}
	}
	var kept, all int
	if err := database.sql.QueryRowContext(ctx, `SELECT COUNT(*) FILTER (WHERE strpos(statement,$1)>0),COUNT(*) FROM pg_prepared_statements`, jobOfAssetSQL).
		Scan(&kept, &all); err != nil {
		t.Fatal(err)
	}
	if kept != 0 || all == 0 {
		t.Fatalf("the connection keeps plans of %d lists, and %d statements in all", kept, all)
	}
}

// A connection string may pick another way to send statements, as some connection poolers need.
func TestLanesAnswerInEveryQueryMode(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openUpgraded(t)
	fillJobs(t, database, waitingJobs(60, `(ARRAY['perceptual_fingerprint','thumbnail','preview','preview_stereo','seek_video','thumbnail'])[1+i%6]`,
		`CASE WHEN i%6=5 THEN `+providerRecipe+` ELSE '{}' END`, `'{}'`)...)
	separator := "?"
	if strings.Contains(database.dsn, "?") {
		separator = "&"
	}
	for _, setting := range []string{"default_query_exec_mode=cache_describe", "default_query_exec_mode=describe_exec", "default_query_exec_mode=exec",
		"default_query_exec_mode=simple_protocol", "description_cache_capacity=0"} {
		other, err := Open(ctx, Config{DSN: database.dsn + separator + setting})
		if err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
		for _, lane := range lanesByAsset {
			want, err := database.ListRunnableGeneratedAssetJobs(ctx, lane, 50)
			if err != nil {
				t.Fatal(err)
			}
			got, err := other.ListRunnableGeneratedAssetJobs(ctx, lane, 50)
			if err != nil || !slices.EqualFunc(got, want, func(a, b Job) bool { return a.ID == b.ID }) {
				t.Errorf("%s, lane %v: %d jobs, want %d, %v", setting, lane, len(got), len(want), err)
			}
		}
		_ = other.Close()
	}
}

// A list waits for no row another session holds, and leaves none of them out.
func TestLanesTakeNoRowLock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openUpgraded(t)
	fillJobs(t, database, waitingJobs(60, `(ARRAY['perceptual_fingerprint','thumbnail','preview','preview_stereo','seek_video','thumbnail'])[1+i%6]`,
		`CASE WHEN i%6=5 THEN `+providerRecipe+` ELSE '{}' END`, `'{}'`)...)
	holder, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback() }()
	for _, table := range []string{"operational_jobs", "generated_assets"} {
		if _, err := holder.ExecContext(ctx, `SELECT 1 FROM `+table+` FOR UPDATE`); err != nil {
			t.Fatal(err)
		}
	}
	for lane, want := range map[GeneratedAssetJobLane]int{GeneratedAssetJobLaneFingerprint: 10, GeneratedAssetJobLaneStereoPreview: 10,
		GeneratedAssetJobLaneSeekVideo: 10, GeneratedAssetJobLaneBackground: 10, GeneratedAssetJobLaneArtwork: 10} {
		short, cancel := context.WithTimeout(ctx, 10*time.Second)
		jobs, err := database.ListRunnableGeneratedAssetJobs(short, lane, 50)
		cancel()
		if err != nil || len(jobs) != want {
			t.Errorf("lane %v with every row held: %d jobs, want %d, %v", lane, len(jobs), want, err)
		}
	}
}
