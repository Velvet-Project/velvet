package storage_test

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// What the source wait sweep costs on a large library
// (162k scenes), on PostgreSQL: with nothing waiting, with
// waits that stay waiting (their only copy on a disabled source), and with
// waits to queue again. Opt in with VELVET_SOURCE_SWEEP_COST=1; it logs.
func TestSourceWaitSweepCost(t *testing.T) {
	t.Parallel()
	if os.Getenv("VELVET_SOURCE_SWEEP_COST") == "" {
		t.Skip("VELVET_SOURCE_SWEEP_COST is not set")
	}
	const blobs, waiting, resumable = 162_000, 10_000, 1_000
	ctx := context.Background()
	fixture := newSeekVideoFixture(t)
	raw, bind := rawSQL(t, fixture)
	run := func(query string, args ...any) {
		t.Helper()
		if _, err := raw.ExecContext(ctx, bind(query), args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	disabled, err := fixture.database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{
		LibraryID: fixture.library.ID, Name: "Disabled", Kind: storage.LibrarySourceKindFilesystem,
		Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	// One real clip is the template every generated wait copies.
	legacy := enabledLegacySource(t, fixture, "1")
	template, _, _, err := fixture.database.RequestClip(ctx, fixture.library.ID, legacy.blob, "template",
		storage.ClipParameters{Width: 640, Height: 360, DurationMS: 2000})
	if err != nil {
		t.Fatal(err)
	}
	stamp := time.Now().UTC().Format(time.RFC3339Nano)
	started := time.Now()
	run(`INSERT INTO media_blobs (id, sha256, size_bytes, created_at)
		SELECT 'cost-blob-' || n, md5('cost-' || n) || md5('blob-' || n), 100, ? FROM generate_series(1, ?) n`, stamp, blobs)
	run(`INSERT INTO file_locations (id, library_id, source_id, blob_id, relative_path, path_hash, size_bytes,
		modified_at, observed_at, created_at, updated_at, available)
		SELECT 'cost-file-' || n, ?, ?, 'cost-blob-' || n, 'cost/' || n || '.mp4', md5('path-' || n), 100, ?, ?, ?, ?, TRUE
		FROM generate_series(1, ?) n WHERE n > ?`, fixture.library.ID, fixture.source.ID, stamp, stamp, stamp, stamp,
		blobs, waiting)
	run(`INSERT INTO file_locations (id, library_id, source_id, blob_id, relative_path, path_hash, size_bytes,
		modified_at, observed_at, created_at, updated_at, available)
		SELECT 'cost-disabled-' || n, ?, ?, 'cost-blob-' || n, 'disabled/' || n || '.mp4', md5('dpath-' || n), 100,
		?, ?, ?, ?, TRUE FROM generate_series(1, ?) n`, fixture.library.ID, disabled.ID, stamp, stamp, stamp, stamp,
		waiting)
	setSourceEnabled(t, fixture, disabled, false)
	// The generated assets: one ready per blob, the first `waiting` failed as
	// waits for the disabled source.
	var columns []string
	rows, err := raw.QueryContext(ctx, `SELECT column_name FROM information_schema.columns
		WHERE table_schema = current_schema() AND table_name = 'generated_assets' ORDER BY ordinal_position`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var column string
		if err := rows.Scan(&column); err != nil {
			t.Fatal(err)
		}
		columns = append(columns, column)
	}
	_ = rows.Close()
	values := make([]string, len(columns))
	for index, column := range columns {
		switch column {
		case "id":
			values[index] = "'cost-asset-' || n"
		case "blob_id":
			values[index] = "'cost-blob-' || n"
		case "identity_digest":
			values[index] = "md5('identity-' || n)"
		case "status":
			values[index] = "CASE WHEN n <= " + fmt.Sprint(waiting) + " THEN 'failed' ELSE 'ready' END"
		case "error_code":
			values[index] = "CASE WHEN n <= " + fmt.Sprint(waiting) + " THEN 'source_disabled' ELSE NULL END"
		case "job_id":
			values[index] = "NULL"
		default:
			values[index] = "t." + column
		}
	}
	run(`INSERT INTO generated_assets (`+strings.Join(columns, ", ")+`) SELECT `+strings.Join(values, ", ")+
		` FROM generated_assets t, generate_series(1, ?) n WHERE t.id = ?`, blobs, template.ID)
	run(`ANALYZE`)
	t.Logf("built %d blobs, %d file copies, %d generated assets (%d waiting) in %s", blobs, blobs, blobs, waiting,
		time.Since(started).Round(time.Millisecond))

	sweep := func(name string) int {
		t.Helper()
		started := time.Now()
		requeued, err := fixture.database.ReconcileSourceWaits(ctx, 200)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s: queued %d in %s", name, requeued, time.Since(started).Round(time.Microsecond))
		return requeued
	}
	explain := func(name string) {
		t.Helper()
		rows, err := raw.QueryContext(ctx, `EXPLAIN (ANALYZE, BUFFERS) SELECT ga.id FROM generated_assets ga
			WHERE ga.status = 'failed' AND ga.error_code IN ('source_disabled', 'no_readable_copy') AND ga.id > ''
			AND (EXISTS (SELECT 1
			FROM file_locations fl JOIN library_sources ls ON ls.id = fl.source_id WHERE fl.blob_id = ga.blob_id
			AND fl.library_id = ga.library_id AND ls.enabled = TRUE AND fl.available = TRUE AND (ls.kind = 'filesystem'
			OR (ls.kind = 'object_store' AND ls.system_managed = TRUE))) OR EXISTS (SELECT 1 FROM archive_image_locations ail
			JOIN file_locations fl ON fl.id = ail.archive_location_id JOIN library_sources ls ON ls.id = ail.source_id
			WHERE ail.member_blob_id = ga.blob_id AND ail.library_id = ga.library_id AND ls.enabled = TRUE
			AND ail.available = TRUE AND fl.available = TRUE AND ls.kind = 'filesystem')) ORDER BY ga.id LIMIT 200`)
		if err != nil {
			t.Fatal(err)
		}
		var plan []string
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, line)
		}
		_ = rows.Close()
		t.Logf("%s plan:\n%s", name, strings.Join(plan, "\n"))
	}

	// Nothing waiting yet: clear the waits for a moment.
	run(`UPDATE generated_assets SET error_code = 'held_for_cost' WHERE error_code = 'source_disabled'`)
	run(`ANALYZE generated_assets`)
	if requeued := sweep("nothing waiting"); requeued != 0 {
		t.Fatalf("queued %d with nothing waiting", requeued)
	}
	explain("nothing waiting")
	run(`UPDATE generated_assets SET error_code = 'source_disabled' WHERE error_code = 'held_for_cost'`)
	run(`ANALYZE generated_assets`)
	if requeued := sweep(fmt.Sprintf("%d waits, all on the disabled source", waiting)); requeued != 0 {
		t.Fatalf("queued %d waits whose only copy is disabled", requeued)
	}
	explain(fmt.Sprintf("%d waits", waiting))
	// Give `resumable` of the waits a copy on the enabled source.
	run(`INSERT INTO file_locations (id, library_id, source_id, blob_id, relative_path, path_hash, size_bytes,
		modified_at, observed_at, created_at, updated_at, available)
		SELECT 'cost-back-' || n, ?, ?, 'cost-blob-' || n, 'back/' || n || '.mp4', md5('bpath-' || n), 100, ?, ?, ?, ?, TRUE
		FROM generate_series(1, ?) n`, fixture.library.ID, fixture.source.ID, stamp, stamp, stamp, stamp, resumable)
	if requeued := sweep(fmt.Sprintf("%d waits, %d with an enabled copy", waiting, resumable)); requeued != resumable {
		t.Fatalf("queued %d; want %d", requeued, resumable)
	}
	sweep(fmt.Sprintf("%d waits again, nothing left to queue", waiting-resumable))
}
