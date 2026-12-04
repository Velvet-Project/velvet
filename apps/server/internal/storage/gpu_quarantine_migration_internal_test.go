package storage

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/hardwarestall"
)

// gpuQuarantineRound0SQL is gpu_file_quarantine as migrationGPUFileQuarantine
// first created it, before that migration changed.
var gpuQuarantineRound0SQL = []string{`CREATE TABLE gpu_file_quarantine (
	blob_id VARCHAR(36) PRIMARY KEY REFERENCES media_blobs(id) ON DELETE CASCADE,
	codec VARCHAR(32) NOT NULL DEFAULT '',
	width BIGINT NOT NULL DEFAULT 0,
	height BIGINT NOT NULL DEFAULT 0,
	bit_depth INTEGER NOT NULL DEFAULT 0,
	vr BOOLEAN NOT NULL DEFAULT FALSE,
	operation VARCHAR(64) NOT NULL,
	device VARCHAR(256) NOT NULL,
	stall_trigger VARCHAR(64) NOT NULL DEFAULT '',
	stall_source VARCHAR(32) NOT NULL DEFAULT '',
	first_stalled_at_ms BIGINT NOT NULL,
	last_stalled_at_ms BIGINT NOT NULL,
	stall_count BIGINT NOT NULL DEFAULT 1,
	decision VARCHAR(16) NOT NULL DEFAULT 'pending'
		CHECK (decision IN ('pending', 'keep_cpu', 'allow_gpu')),
	decided_at_ms BIGINT,
	updated_at_ms BIGINT NOT NULL
)`, `CREATE INDEX gpu_file_quarantine_listed_idx
	ON gpu_file_quarantine (last_stalled_at_ms DESC) WHERE decision <> 'allow_gpu'`}

// TestGPUFileQuarantineRepairUpgradesTheFirstVersion is a regression test: a development database that applied the first version of
// migrationGPUFileQuarantine skips the changed one. The repair adds the
// revision and auto-retry columns, the gpu_failing decision and the paging
// index, keeps its rows, and changes nothing on a database the current
// migration created.
func TestGPUFileQuarantineRepairUpgradesTheFirstVersion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	config := Config{DSN: testDSN(t)}
	database, err := Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if database != nil {
			_ = database.Close()
		}
	})
	snapshot := func() string {
		t.Helper()
		var columns, constraint, indexes string
		if err := database.sql.QueryRowContext(ctx, `SELECT
			(SELECT string_agg(column_name || ':' || data_type || ':' || COALESCE(column_default, ''), ',' ORDER BY column_name)
				FROM information_schema.columns WHERE table_name = 'gpu_file_quarantine'),
			(SELECT pg_get_constraintdef(oid) FROM pg_constraint
				WHERE conname = 'gpu_file_quarantine_decision_check'),
			(SELECT string_agg(indexdef, ';' ORDER BY indexname) FROM pg_indexes
				WHERE tablename = 'gpu_file_quarantine')`).Scan(&columns, &constraint, &indexes); err != nil {
			t.Fatal(err)
		}
		return columns + "|" + constraint + "|" + indexes
	}
	fresh := snapshot()
	transaction, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := repairGPUFileQuarantine(ctx, database, transaction); err != nil {
			t.Fatal(err)
		}
	}
	if err := transaction.Commit(); err != nil {
		t.Fatal(err)
	}
	if again := snapshot(); again != fresh {
		t.Fatalf("the repair changed a fresh table:\n%s\nbecame\n%s", fresh, again)
	}

	// A database at the first version, with a row.
	library, err := database.CreateLibrary(ctx, CreateLibraryParams{Name: "Quarantine upgrade"})
	if err != nil {
		t.Fatal(err)
	}
	source, err := database.CreateLibrarySource(ctx, CreateLibrarySourceParams{LibraryID: library.ID,
		Name: "Upgrade", Kind: LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := database.CommitObservedFiles(ctx, []ObservedFile{{LibraryID: library.ID, SourceID: source.ID,
		RelativePath: "upgrade.mp4", SHA256: fmt.Sprintf("%064x", 7), Size: 42}}); err != nil {
		t.Fatal(err)
	}
	locations, err := database.ListFileLocations(ctx, library.ID)
	if err != nil || len(locations) != 1 {
		t.Fatalf("locations = %v, %v", locations, err)
	}
	blob := locations[0].BlobID
	statements := append([]string{`DROP TABLE gpu_file_quarantine`}, gpuQuarantineRound0SQL...)
	statements = append(statements,
		fmt.Sprintf(`INSERT INTO gpu_file_quarantine (blob_id, operation, device, first_stalled_at_ms,
			last_stalled_at_ms, stall_count, decision, updated_at_ms) VALUES ('%s', 'preview', 'cuda:0', 1, 2, 4,
			'pending', 3)`, blob),
		fmt.Sprintf(`DELETE FROM schema_migrations WHERE version >= %d`, migrationGPUFileQuarantineRepair))
	for _, statement := range statements {
		if _, err := database.sql.ExecContext(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	if upgraded := snapshot(); upgraded != fresh {
		t.Fatalf("the upgraded table differs from a fresh one:\n%s\nwant\n%s", upgraded, fresh)
	}
	state, _, err := database.GPUQuarantineState(ctx)
	if err != nil || state[blob].Decision != "pending" || state[blob].Revision != 0 {
		t.Fatalf("the row after the upgrade = %+v, %v", state[blob], err)
	}
	if _, err := database.MarkGPUFailing(ctx, []string{blob}, "cuda:0", 10); err != nil {
		t.Fatalf("the upgraded table refused gpu_failing: %v", err)
	}
	entries, _, err := database.ListGPUQuarantine(ctx, GPUQuarantinePage{Decision: "gpu_failing"})
	if err != nil || len(entries) != 1 || entries[0].Stalls != 4 {
		t.Fatalf("the upgraded list = %+v, %v", entries, err)
	}
}

// TestGPUQuarantineTimeoutReleaseFreesFilesASingleTimeoutListed: only a
// strong decode error keeps a file off the GPU now. The release deletes the
// rows the system listed for one timeout that no administrator decided, and
// keeps every decision, every decode error and every file that stalled more
// than once.
func TestGPUQuarantineTimeoutReleaseFreesFilesASingleTimeoutListed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	config := Config{DSN: testDSN(t)}
	database, err := Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if database != nil {
			_ = database.Close()
		}
	})
	rows := []struct {
		name, decision, trigger string
		count                   int
		released                bool
	}{
		{"pending-stall-timeout", "pending", hardwarestall.TriggerStallTimeout, 1, true},
		{"pending-job-deadline", "pending", hardwarestall.TriggerJobDeadline, 1, true},
		{"failing-first-output", "gpu_failing", hardwarestall.TriggerPlaybackFirstOutput, 1, true},
		{"failing-mid-stream", "gpu_failing", hardwarestall.TriggerPlaybackMidStream, 1, true},
		{"kept-on-cpu", "keep_cpu", hardwarestall.TriggerStallTimeout, 1, false},
		{"allowed", "allow_gpu", hardwarestall.TriggerPlaybackFirstOutput, 1, false},
		{"decode-error", "pending", hardwarestall.TriggerHardwareDecodeError, 1, false},
		{"failing-decode-error", "gpu_failing", hardwarestall.TriggerHardwareDecodeError, 1, false},
		{"stalled-twice", "pending", hardwarestall.TriggerStallTimeout, 2, false},
	}
	library, err := database.CreateLibrary(ctx, CreateLibraryParams{Name: "Quarantine release"})
	if err != nil {
		t.Fatal(err)
	}
	source, err := database.CreateLibrarySource(ctx, CreateLibrarySourceParams{LibraryID: library.ID,
		Name: "Release", Kind: LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	files := make([]ObservedFile, 0, len(rows))
	for index, row := range rows {
		files = append(files, ObservedFile{LibraryID: library.ID, SourceID: source.ID,
			RelativePath: row.name + ".mp4", SHA256: fmt.Sprintf("%064x", index+1), Size: 42})
	}
	if err := database.CommitObservedFiles(ctx, files); err != nil {
		t.Fatal(err)
	}
	locations, err := database.ListFileLocations(ctx, library.ID)
	if err != nil || len(locations) != len(rows) {
		t.Fatalf("locations = %v, %v", locations, err)
	}
	blobs := map[string]string{}
	for _, location := range locations {
		blobs[strings.TrimSuffix(location.RelativePath, ".mp4")] = location.BlobID
	}
	for index, row := range rows {
		blob := blobs[row.name]
		if _, err := database.RecordGPUFileStall(ctx, hardwarestall.FileStall{BlobID: blob, Operation: "preview",
			Device: "cuda:0", Trigger: row.trigger, Source: hardwarestall.SourceGeneratedAssets,
			Revision: int64(index + 1), Count: row.count}); err != nil {
			t.Fatal(err)
		}
		if _, err := database.sql.ExecContext(ctx, database.bind(`UPDATE gpu_file_quarantine SET decision = ?
			WHERE blob_id = ?`), row.decision, blob); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := database.sql.ExecContext(ctx, fmt.Sprintf(`DELETE FROM schema_migrations WHERE version >= %d`,
		migrationGPUQuarantineTimeoutRelease)); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	state, _, err := database.GPUQuarantineState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		entry, listed := state[blobs[row.name]]
		if listed == row.released {
			t.Errorf("%s: listed %t after the release; want %t", row.name, listed, !row.released)
		}
		if listed && entry.Decision != row.decision {
			t.Errorf("%s: decision %s after the release; want %s", row.name, entry.Decision, row.decision)
		}
	}
}
