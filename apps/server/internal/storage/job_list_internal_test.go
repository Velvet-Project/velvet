package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

// jobListReference is the single query that defines the list's order and pages.
func jobListReference(params ListJobsParams) (string, []any) {
	query := `SELECT ` + jobColumns + ` FROM operational_jobs WHERE library_id = ?`
	arguments := []any{params.LibraryID}
	if params.Status != "" {
		query += ` AND status = ?`
		arguments = append(arguments, params.Status)
	}
	if params.Type != "" {
		query += ` AND job_type = ?`
		arguments = append(arguments, params.Type)
	}
	if params.OwnerExtensionID != "" {
		query += ` AND owner_extension_id = ?`
		arguments = append(arguments, params.OwnerExtensionID)
	}
	if params.ExcludeExtensionTasks {
		query += ` AND job_type <> ?`
		arguments = append(arguments, JobTypeExtensionTask)
	}
	if params.AfterID != "" {
		query += ` AND (updated_unix_nano < ? OR (updated_unix_nano = ? AND id < ?))`
		arguments = append(arguments, params.AfterUpdatedAtNano, params.AfterUpdatedAtNano, params.AfterID)
	}
	return query + ` ORDER BY updated_unix_nano DESC, id DESC LIMIT ?`, append(arguments, params.Limit)
}

func openJobListDatabase(t *testing.T, libraries ...string) (*Database, []string) {
	t.Helper()
	ctx := context.Background()
	database, err := Open(ctx, Config{DSN: testDSN(t)})
	if err != nil {
		t.Fatalf("open storage: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	ids := make([]string, len(libraries))
	for index, name := range libraries {
		library, err := database.CreateLibrary(ctx, CreateLibraryParams{Name: name})
		if err != nil {
			t.Fatal(err)
		}
		ids[index] = library.ID
	}
	return database, ids
}

// seedJobList adds count jobs, the highest i newest. jobType, status and updated are SQL over i.
func seedJobList(t *testing.T, database *Database, libraryID string, count int, jobType, status, updated string) {
	t.Helper()
	if _, err := database.sql.ExecContext(context.Background(), `INSERT INTO operational_jobs
		(id,library_id,job_type,owner_extension_id,status,progress_current,progress_total,progress_unit,attempt,
		max_attempts,lease_owner,result_json,request_json,error_code,error_message,next_event_sequence,
		updated_unix_nano,created_at,updated_at)
		SELECT id,$1,job_type,CASE WHEN job_type<>'extension_task' THEN '' WHEN i%5=0 THEN 'example.rare' ELSE 'example.busy' END,
		status,0,1,'steps',1,3,'','{}','{}','','',1,updated,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z'
		FROM (SELECT i, CASE WHEN i%2=0 THEN md5($1||i) ELSE upper(md5($1||i)) END id, `+jobType+` job_type, `+
		status+` status, 1700000000000000000+(`+updated+`)::bigint updated FROM generate_series(1,$2::int) i) jobs`,
		libraryID, count); err != nil {
		t.Fatalf("seed jobs: %v", err)
	}
}

func TestListJobsPagesMatchTheReferenceQuery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, libraries := openJobListDatabase(t, "Mixed", "Pending", "Few", "Empty")
	mixedStatus := `CASE WHEN i%401=0 THEN 'cancelling' WHEN i%211=0 THEN 'running' WHEN i%13=0 THEN 'queued'
		WHEN i%11=0 THEN 'cancelled' WHEN i%7=0 THEN 'failed' ELSE 'succeeded' END`
	// Seven jobs share each time. The newest jobs, more than one window of them, are extension tasks.
	seedJobList(t, database, libraries[0], jobListWindow+800, `CASE WHEN i>700 THEN 'extension_task'
		WHEN i<=3 THEN 'fingerprint_backfill' WHEN i<=200 THEN 'metadata_provider' WHEN i%50=0 THEN 'library_scan'
		ELSE 'generated_asset' END`, mixedStatus, `i/7`)
	seedJobList(t, database, libraries[1], 300, `CASE WHEN i%90=0 THEN 'library_scan' ELSE 'generated_asset' END`,
		`CASE WHEN i%100=0 THEN 'succeeded' ELSE 'queued' END`, `i/7`)
	seedJobList(t, database, libraries[2], 6, `CASE WHEN i=2 THEN 'extension_task' ELSE 'generated_asset' END`,
		`(ARRAY['queued','running','cancelling','succeeded','failed','cancelled'])[i]`, `5`)

	filters := []ListJobsParams{{}, {ExcludeExtensionTasks: true}, {Type: JobTypeExtensionTask},
		{Type: JobTypeExtensionTask, OwnerExtensionID: "example.rare"},
		{Type: JobTypeExtensionTask, OwnerExtensionID: "example.absent"}}
	for _, jobType := range []JobType{JobTypeGeneratedAsset, JobTypeMetadataProvider, JobTypeLibraryScan,
		JobTypeFingerprintBackfill, JobTypePathScan} {
		filters = append(filters, ListJobsParams{Type: jobType}, ListJobsParams{Type: jobType, ExcludeExtensionTasks: true})
	}
	statuses := []JobStatus{"", JobQueued, JobRunning, JobCancelling, JobSucceeded, JobFailed, JobCancelled}
	pages := 0
	for _, libraryID := range libraries {
		for _, filter := range filters {
			for _, status := range statuses {
				// Limit 100 walks every page; the small limits end pages inside equal times.
				for _, walk := range []struct{ limit, pages int }{{100, 100}, {21, 6}, {1, 9}} {
					params := filter
					params.LibraryID, params.Status, params.Limit = libraryID, status, walk.limit
					for page := range walk.pages {
						query, arguments := jobListReference(params)
						want, err := database.queryJobs(ctx, query, arguments)
						if err != nil {
							t.Fatal(err)
						}
						got, err := database.ListJobs(ctx, params)
						if err != nil {
							t.Fatal(err)
						}
						for index := range got {
							got[index].Subtasks = nil
						}
						if !reflect.DeepEqual(got, want) {
							t.Fatalf("page %d of %+v: got %d jobs, want %d in the reference order", page, params, len(got), len(want))
						}
						pages++
						if len(want) < walk.limit {
							break
						}
						last := want[len(want)-1]
						params.AfterUpdatedAtNano, params.AfterID = last.UpdatedUnixNano, last.ID
					}
				}
			}
		}
	}
	t.Logf("compared %d pages", pages)
}

// A job that changes status during a read is listed exactly once.
func TestListJobsSeesEachJobOnceWhileStatusesChange(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	database, libraries := openJobListDatabase(t, "Changing")
	seedJobList(t, database, libraries[0], 60, `'generated_asset'`, `'queued'`, `i`)
	stopped := make(chan error, 1)
	var changes atomic.Int64
	go func() {
		for ctx.Err() == nil {
			if _, err := database.sql.ExecContext(ctx, `UPDATE operational_jobs SET updated_unix_nano=updated_unix_nano+100,
				status=(ARRAY['queued','running','cancelling','succeeded','failed','cancelled'])[1+floor(random()*6)::int]`); err != nil {
				if ctx.Err() == nil {
					stopped <- err
					return
				}
				break
			}
			changes.Add(1)
		}
		stopped <- nil
	}()
	for reads := 0; reads < 300 || changes.Load() < 50; reads++ {
		select {
		case err := <-stopped:
			t.Fatalf("the status changes stopped: %v", err)
		default:
		}
		jobs, err := database.ListJobs(ctx, ListJobsParams{LibraryID: libraries[0], Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		ids := map[string]bool{}
		for _, job := range jobs {
			ids[job.ID] = true
		}
		if len(jobs) != 60 || len(ids) != 60 {
			t.Fatalf("listed %d jobs, %d distinct, want 60", len(jobs), len(ids))
		}
	}
	cancel()
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
}

// jobListRowsRead is how many job rows and index entries a query's scans touched.
func jobListRowsRead(t *testing.T, connection *sql.Conn, query string, arguments []any) (int, string) {
	t.Helper()
	var text string
	if err := connection.QueryRowContext(context.Background(), `EXPLAIN (ANALYZE, FORMAT JSON) `+query, arguments...).
		Scan(&text); err != nil {
		t.Fatalf("explain: %v", err)
	}
	type node struct {
		Relation string  `json:"Relation Name"`
		Rows     float64 `json:"Actual Rows"`
		Loops    float64 `json:"Actual Loops"`
		Removed  float64 `json:"Rows Removed by Filter"`
		Plans    []node
	}
	var plans []struct{ Plan node }
	if err := json.Unmarshal([]byte(text), &plans); err != nil {
		t.Fatal(err)
	}
	read := 0.0
	var walk func(node)
	walk = func(current node) {
		if current.Relation == "operational_jobs" {
			read += (current.Rows + current.Removed) * current.Loops
		}
		for _, child := range current.Plans {
			walk(child)
		}
	}
	walk(plans[0].Plan)
	return int(read), text
}

// A page reads about a page of jobs, first or deep, however the statuses are spread.
func TestListJobsReadsOnlyAPageOfJobs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const limit = 21
	database, libraries := openJobListDatabase(t, "Finished", "Pending", "Few")
	// An autovacuum between the inserts would analyze some of the libraries only.
	if _, err := database.sql.ExecContext(ctx, `ALTER TABLE operational_jobs SET (autovacuum_enabled = off)`); err != nil {
		t.Fatal(err)
	}
	asset := `CASE WHEN i<=1000 THEN 'metadata_provider' ELSE 'generated_asset' END`
	seedJobList(t, database, libraries[0], 20_000, asset, `CASE WHEN i%9999=0 THEN 'running' WHEN i%50=0 THEN 'failed' ELSE 'succeeded' END`, `i`)
	seedJobList(t, database, libraries[1], 20_000, asset, `CASE WHEN i<20 THEN 'succeeded' ELSE 'queued' END`, `i`)
	seedJobList(t, database, libraries[2], 30, asset, `CASE WHEN i%2=0 THEN 'failed' ELSE 'succeeded' END`, `i`)
	deep := func(params ListJobsParams) ListJobsParams {
		params.AfterUpdatedAtNano, params.AfterID = 1700000000000000000+10_000, "m"
		return params
	}
	page := (len(jobStatuses) + 1) * limit
	cases := map[string]struct {
		params ListJobsParams
		most   int
	}{
		"finished":        {ListJobsParams{LibraryID: libraries[0]}, page},
		"finished deep":   {deep(ListJobsParams{LibraryID: libraries[0]}), page},
		"pending":         {ListJobsParams{LibraryID: libraries[1]}, page},
		"pending deep":    {deep(ListJobsParams{LibraryID: libraries[1]}), page},
		"few":             {ListJobsParams{LibraryID: libraries[2]}, page},
		"one status deep": {deep(ListJobsParams{LibraryID: libraries[0], Status: JobSucceeded}), page},
		"common type":     {ListJobsParams{LibraryID: libraries[0], Type: JobTypeGeneratedAsset}, 2*jobListWindow + page},
		"viewer":          {deep(ListJobsParams{LibraryID: libraries[1], ExcludeExtensionTasks: true}), 2*jobListWindow + page},
	}
	for _, analyzed := range []bool{false, true} {
		if analyzed {
			if _, err := database.sql.ExecContext(ctx, `ANALYZE operational_jobs`); err != nil {
				t.Fatal(err)
			}
		}
		for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
			connection, err := database.sql.Conn(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := connection.ExecContext(ctx, `SET plan_cache_mode = `+mode); err != nil {
				t.Fatal(err)
			}
			for name, test := range cases {
				test.params.Limit = limit
				first := listJobsQueries(test.params)[0]
				if read, plan := jobListRowsRead(t, connection, database.bind(first.sql), first.arguments); read > test.most {
					t.Errorf("%s, %s, analyzed %t: read %d jobs, want at most %d:\n%s", name, mode, analyzed, read, test.most, plan)
				}
			}
			if _, err := connection.ExecContext(ctx, `RESET plan_cache_mode`); err != nil {
				t.Fatal(err)
			}
			_ = connection.Close()
		}
	}
}

func TestJobStatusesNameEveryStatusOnce(t *testing.T) {
	t.Parallel()
	want := []JobStatus{JobQueued, JobRunning, JobCancelling, JobSucceeded, JobFailed, JobCancelled}
	got := slices.Clone(jobStatuses)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) || validJobStatus("") || validJobStatus("completed") {
		t.Fatalf("job statuses %q, want %q", got, want)
	}
	for _, status := range want {
		if !validJobStatus(status) || strings.TrimSpace(string(status)) == "" {
			t.Fatalf("status %q is not valid", status)
		}
	}
}
