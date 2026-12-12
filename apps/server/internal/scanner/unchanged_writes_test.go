package scanner

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// scanDatabase is a scanner test database plus a second, independent handle
// for reading the tables the scan writes.
type scanDatabase struct {
	db  *storage.Database
	raw *sql.DB
}

// withScanDatabase runs run against a new database of the test's own.
func withScanDatabase(t *testing.T, run func(t *testing.T, fixture scanDatabase)) {
	t.Helper()
	run(t, openScanDatabase(t, storagetest.DSN(t)))
}

func openScanDatabase(t *testing.T, dsn string) scanDatabase {
	t.Helper()
	database, err := storage.Open(context.Background(), storage.Config{DSN: dsn})
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	raw, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("open raw handle: %v", err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	return scanDatabase{db: database, raw: raw}
}

func (fixture scanDatabase) bind(query string) string {
	var builder strings.Builder
	index := 0
	for _, character := range query {
		if character == '?' {
			index++
			builder.WriteString("$" + strconv.Itoa(index))
			continue
		}
		builder.WriteRune(character)
	}
	return builder.String()
}

// snapshot renders every row of a table, in a stable order, as text.
func (fixture scanDatabase) snapshot(t *testing.T, table string) string {
	t.Helper()
	rows, err := fixture.raw.QueryContext(context.Background(), `SELECT * FROM `+table)
	if err != nil {
		t.Fatalf("snapshot %s: %v", table, err)
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	lines := []string{}
	for rows.Next() {
		values := make([]sql.NullString, len(columns))
		pointers := make([]any, len(columns))
		for index := range values {
			pointers[index] = &values[index]
		}
		if err := rows.Scan(pointers...); err != nil {
			t.Fatalf("scan %s: %v", table, err)
		}
		fields := make([]string, len(columns))
		for index, value := range values {
			fields[index] = columns[index] + "=" + value.String
			if !value.Valid {
				fields[index] = columns[index] + "=NULL"
			}
		}
		lines = append(lines, strings.Join(fields, " "))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

func (fixture scanDatabase) count(t *testing.T, query string, arguments ...any) int {
	t.Helper()
	var value int
	if err := fixture.raw.QueryRowContext(context.Background(), fixture.bind(query), arguments...).Scan(&value); err != nil {
		t.Fatalf("count %q: %v", query, err)
	}
	return value
}

func (fixture scanDatabase) mutate(t *testing.T, query string, arguments ...any) {
	t.Helper()
	if _, err := fixture.raw.ExecContext(context.Background(), fixture.bind(query), arguments...); err != nil {
		t.Fatalf("mutate %q: %v", query, err)
	}
}

type scanLibrary struct {
	id   string
	root string
}

func createScanLibrary(t *testing.T, fixture scanDatabase, files map[string]string) scanLibrary {
	t.Helper()
	ctx := context.Background()
	library, err := fixture.db.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Unchanged writes"})
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	for name, contents := range files {
		writeScanFile(t, root, name, contents)
	}
	if _, err := fixture.db.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID,
		Name: "Media", Kind: storage.LibrarySourceKindFilesystem, Locator: root, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	return scanLibrary{id: library.ID, root: root}
}

func writeScanFile(t *testing.T, root, name, contents string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}

// countingScanner is a scanner whose byte pass is counted.
type countingScanner struct {
	*Service
	hashes atomic.Int64
}

func newCountingScanner(repository Repository) *countingScanner {
	scanner := &countingScanner{Service: New(repository)}
	scanner.checkpointInterval = 20 * time.Millisecond
	scanner.hashFile = func(ctx context.Context, scanID, libraryID string, task scanTask) (*storage.ObservedFile, error) {
		scanner.hashes.Add(1)
		return hashTask(ctx, scanID, libraryID, task)
	}
	return scanner
}

func runScanToEnd(t *testing.T, service *Service, libraryID string) storage.ScanJob {
	t.Helper()
	job, created, err := service.Start(context.Background(), libraryID)
	if err != nil || !created {
		t.Fatalf("start scan: %#v %v", job, err)
	}
	return waitForScan(t, service, libraryID, job.ID)
}

func waitForScan(t *testing.T, service *Service, libraryID, scanID string) storage.ScanJob {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		current, err := service.Get(context.Background(), libraryID, scanID)
		if err != nil {
			t.Fatal(err)
		}
		switch current.Status {
		case storage.ScanJobCompleted:
			return current
		case storage.ScanJobFailed, storage.ScanJobCancelled:
			t.Fatalf("scan finished as %s: %#v", current.Status, current)
		}
		if time.Now().After(deadline) {
			t.Fatalf("scan did not finish: %#v", current)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// inspectAll completes every pending inspection, so videos gain a catalog
// rendition the way a real inspection would give them one.
func inspectAll(t *testing.T, database *storage.Database) {
	t.Helper()
	ctx := context.Background()
	for {
		work, err := database.ClaimPendingInspection(ctx)
		if errors.Is(err, storage.ErrInspectionNotFound) {
			return
		}
		if err != nil {
			t.Fatalf("claim inspection: %v", err)
		}
		if err := database.CompleteInspection(ctx, storage.InspectionResult{BlobID: work.BlobID,
			Container: "mp4", VideoCodec: "h264", Width: 1280, Height: 720, DurationMS: 60_000}); err != nil {
			t.Fatalf("complete inspection: %v", err)
		}
	}
}

const scanFunscript = `{"version":"1.0","actions":[{"at":50,"pos":25},{"at":150,"pos":75}]}`

func expectCounters(t *testing.T, label string, got storage.ScanCounters, want storage.ScanCounters) {
	t.Helper()
	if got != want {
		t.Fatalf("%s counters = %+v, want %+v", label, got, want)
	}
}

var locationTables = []string{"file_locations", "scan_inventory_entries", "timed_action_locations"}

func TestUnchangedScanWritesNothingForUnchangedFiles(t *testing.T) {
	withScanDatabase(t, func(t *testing.T, fixture scanDatabase) {
		library := createScanLibrary(t, fixture, map[string]string{
			"Scenes/alpha.mp4":       "alpha video bytes",
			"Scenes/beta.mp4":        "beta video bytes",
			"Scenes/alpha.funscript": scanFunscript,
		})
		scanner := newCountingScanner(fixture.db)
		defer scanner.Close()
		first := runScanToEnd(t, scanner.Service, library.id)
		expectCounters(t, "first scan", first.Counters, storage.ScanCounters{ObservedFiles: 3, HashedFiles: 3,
			NewFiles: 3, BytesHashed: first.Counters.BytesHashed})
		inspectAll(t, fixture.db)

		before := map[string]string{}
		for _, table := range append(append([]string{}, locationTables...), "media_fingerprints") {
			before[table] = fixture.snapshot(t, table)
		}
		observeEvents := `SELECT COUNT(*) FROM catalog_event_outbox WHERE payload_json LIKE '%observe%'`
		eventsBefore := fixture.count(t, observeEvents)
		hashesBefore := scanner.hashes.Load()

		unchanged := runScanToEnd(t, scanner.Service, library.id)
		expectCounters(t, "unchanged scan", unchanged.Counters, storage.ScanCounters{ObservedFiles: 3, UnchangedFiles: 3})
		if hashed := scanner.hashes.Load() - hashesBefore; hashed != 0 {
			t.Fatalf("unchanged scan hashed %d files", hashed)
		}
		for table, rows := range before {
			if after := fixture.snapshot(t, table); after != rows {
				t.Errorf("unchanged scan rewrote %s:\nbefore:\n%s\nafter:\n%s", table, rows, after)
			}
		}
		if events := fixture.count(t, observeEvents); events != eventsBefore {
			t.Errorf("unchanged scan enqueued %d observe catalog events", events-eventsBefore)
		}
	})
}

func TestUnchangedScansStillDetectRemovalsMovesAndChanges(t *testing.T) {
	withScanDatabase(t, func(t *testing.T, fixture scanDatabase) {
		library := createScanLibrary(t, fixture, map[string]string{
			"Scenes/alpha.mp4":       "alpha video bytes",
			"Scenes/beta.mp4":        "beta video bytes",
			"Scenes/gamma.mp4":       "gamma video bytes",
			"Scenes/alpha.funscript": scanFunscript,
		})
		scanner := newCountingScanner(fixture.db)
		defer scanner.Close()
		runScanToEnd(t, scanner.Service, library.id)
		inspectAll(t, fixture.db)
		runScanToEnd(t, scanner.Service, library.id)
		available := func(table, relativePath string) bool {
			t.Helper()
			return fixture.count(t, `SELECT COUNT(*) FROM `+table+` WHERE relative_path=? AND available=?`,
				relativePath, true) == 1
		}
		blobOf := func(relativePath string) string {
			t.Helper()
			var blobID string
			if err := fixture.raw.QueryRowContext(context.Background(),
				fixture.bind(`SELECT blob_id FROM file_locations WHERE relative_path=?`), relativePath).Scan(&blobID); err != nil {
				t.Fatalf("blob of %s: %v", relativePath, err)
			}
			return blobID
		}

		// Removal: deleted files are reported missing; the untouched ones are not.
		if err := os.Remove(filepath.Join(library.root, "Scenes", "beta.mp4")); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(library.root, "Scenes", "alpha.funscript")); err != nil {
			t.Fatal(err)
		}
		removed := runScanToEnd(t, scanner.Service, library.id)
		expectCounters(t, "removal scan", removed.Counters, storage.ScanCounters{ObservedFiles: 2,
			UnchangedFiles: 2, MissingFiles: 2})
		for _, table := range []string{"file_locations", "scan_inventory_entries"} {
			if available(table, "Scenes/beta.mp4") {
				t.Errorf("%s still lists the deleted file as available", table)
			}
			for _, kept := range []string{"Scenes/alpha.mp4", "Scenes/gamma.mp4"} {
				if !available(table, kept) {
					t.Errorf("%s lost the unchanged file %s", table, kept)
				}
			}
		}
		if available("timed_action_locations", "Scenes/alpha.funscript") ||
			available("scan_inventory_entries", "Scenes/alpha.funscript") {
			t.Error("deleted sidecar is still available")
		}

		// Rename: the new path reuses the blob and the old path goes missing.
		alphaBlob := blobOf("Scenes/alpha.mp4")
		if err := os.Rename(filepath.Join(library.root, "Scenes", "alpha.mp4"),
			filepath.Join(library.root, "Scenes", "delta.mp4")); err != nil {
			t.Fatal(err)
		}
		renamed := runScanToEnd(t, scanner.Service, library.id)
		expectCounters(t, "rename scan", renamed.Counters, storage.ScanCounters{ObservedFiles: 2, HashedFiles: 1,
			UnchangedFiles: 1, NewFiles: 1, MissingFiles: 1, BytesHashed: int64(len("alpha video bytes"))})
		if available("file_locations", "Scenes/alpha.mp4") || !available("file_locations", "Scenes/delta.mp4") {
			t.Error("rename did not move the location")
		}
		if blobOf("Scenes/delta.mp4") != alphaBlob {
			t.Error("renamed file did not keep its blob")
		}

		// A move into another folder behaves like a rename.
		if err := os.MkdirAll(filepath.Join(library.root, "Moved"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(filepath.Join(library.root, "Scenes", "gamma.mp4"),
			filepath.Join(library.root, "Moved", "gamma.mp4")); err != nil {
			t.Fatal(err)
		}
		moved := runScanToEnd(t, scanner.Service, library.id)
		expectCounters(t, "move scan", moved.Counters, storage.ScanCounters{ObservedFiles: 2, HashedFiles: 1,
			UnchangedFiles: 1, NewFiles: 1, MissingFiles: 1, BytesHashed: int64(len("gamma video bytes"))})
		if available("file_locations", "Scenes/gamma.mp4") || !available("file_locations", "Moved/gamma.mp4") {
			t.Error("move did not relocate the file")
		}

		// Change: new bytes and a new modification time are hashed again.
		deltaPath := filepath.Join(library.root, "Scenes", "delta.mp4")
		writeScanFile(t, library.root, "Scenes/delta.mp4", "delta rewritten bytes")
		later := time.Now().Add(time.Hour)
		if err := os.Chtimes(deltaPath, later, later); err != nil {
			t.Fatal(err)
		}
		changed := runScanToEnd(t, scanner.Service, library.id)
		expectCounters(t, "change scan", changed.Counters, storage.ScanCounters{ObservedFiles: 2, HashedFiles: 1,
			UnchangedFiles: 1, ChangedFiles: 1, BytesHashed: int64(len("delta rewritten bytes"))})
		if blobOf("Scenes/delta.mp4") == alphaBlob {
			t.Error("changed file kept its old blob")
		}

		// A file that comes back after being reported missing is available again,
		// and stays available once it is unchanged.
		writeScanFile(t, library.root, "Scenes/beta.mp4", "beta video bytes")
		returned := runScanToEnd(t, scanner.Service, library.id)
		if returned.Counters.MissingFiles != 0 || !available("file_locations", "Scenes/beta.mp4") {
			t.Fatalf("returning file was not restored: %+v", returned.Counters)
		}
		settled := runScanToEnd(t, scanner.Service, library.id)
		expectCounters(t, "settled scan", settled.Counters, storage.ScanCounters{ObservedFiles: 3, UnchangedFiles: 3})
		for _, path := range []string{"Scenes/beta.mp4", "Scenes/delta.mp4", "Moved/gamma.mp4"} {
			if !available("file_locations", path) || !available("scan_inventory_entries", path) {
				t.Errorf("%s is not available after a settled scan", path)
			}
		}
	})
}

func TestStaleCheapFingerprintIsHashedOnceThenSkipped(t *testing.T) {
	withScanDatabase(t, func(t *testing.T, fixture scanDatabase) {
		library := createScanLibrary(t, fixture, map[string]string{
			"Scenes/alpha.mp4": strings.Repeat("a", 200*1024),
			"Scenes/beta.mp4":  strings.Repeat("b", 200*1024),
		})
		scanner := newCountingScanner(fixture.db)
		defer scanner.Close()
		runScanToEnd(t, scanner.Service, library.id)
		inspectAll(t, fixture.db)
		fingerprints := fixture.snapshot(t, "media_fingerprints")
		var blobID string
		if err := fixture.raw.QueryRowContext(context.Background(),
			fixture.bind(`SELECT blob_id FROM file_locations WHERE relative_path=?`), "Scenes/alpha.mp4").Scan(&blobID); err != nil {
			t.Fatal(err)
		}
		fixture.mutate(t, `DELETE FROM media_fingerprints WHERE blob_id=? AND algorithm=?`, blobID, storage.FingerprintOSHash)

		hashesBefore := scanner.hashes.Load()
		backfill := runScanToEnd(t, scanner.Service, library.id)
		if hashed := scanner.hashes.Load() - hashesBefore; hashed != 1 {
			t.Fatalf("stale OSHash scan hashed %d files, want 1", hashed)
		}
		expectCounters(t, "backfill scan", backfill.Counters, storage.ScanCounters{ObservedFiles: 2, HashedFiles: 1,
			UnchangedFiles: 1, BytesHashed: 200 * 1024})
		if restored := fixture.snapshot(t, "media_fingerprints"); stripFingerprintTimes(restored) != stripFingerprintTimes(fingerprints) {
			t.Fatalf("backfilled fingerprints differ:\nbefore:\n%s\nafter:\n%s", fingerprints, restored)
		}
		hashesBefore = scanner.hashes.Load()
		settled := runScanToEnd(t, scanner.Service, library.id)
		if hashed := scanner.hashes.Load() - hashesBefore; hashed != 0 {
			t.Fatalf("scan after backfill hashed %d files", hashed)
		}
		expectCounters(t, "settled scan", settled.Counters, storage.ScanCounters{ObservedFiles: 2, UnchangedFiles: 2})
	})
}

// stripFingerprintTimes drops the timestamp columns, which record when a value
// was stored, so two snapshots compare by blob, algorithm, version and value.
func stripFingerprintTimes(snapshot string) string {
	lines := strings.Split(snapshot, "\n")
	for index, line := range lines {
		fields := strings.Fields(line)
		kept := make([]string, 0, len(fields))
		for _, field := range fields {
			if strings.HasPrefix(field, "observed_at=") {
				continue
			}
			kept = append(kept, field)
		}
		lines[index] = strings.Join(kept, " ")
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

func TestUncatalogedUnchangedFileStillReconcilesWithoutLocationWrites(t *testing.T) {
	withScanDatabase(t, func(t *testing.T, fixture scanDatabase) {
		library := createScanLibrary(t, fixture, map[string]string{
			"Photos/one.jpg":   "first image bytes",
			"Photos/two.jpg":   "second image bytes",
			"Scenes/alpha.mp4": "alpha video bytes",
		})
		scanner := newCountingScanner(fixture.db)
		defer scanner.Close()
		runScanToEnd(t, scanner.Service, library.id)
		inspectAll(t, fixture.db)
		runScanToEnd(t, scanner.Service, library.id)
		before := map[string]string{}
		for _, table := range locationTables {
			before[table] = fixture.snapshot(t, table)
		}
		// Images are never cataloged as renditions, so an unchanged image still
		// reconciles: a catalog image that went away is recreated.
		fixture.mutate(t, `DELETE FROM gallery_items WHERE image_id IN (SELECT id FROM catalog_images WHERE title=?)`, "one")
		fixture.mutate(t, `DELETE FROM catalog_images WHERE title=?`, "one")
		if fixture.count(t, `SELECT COUNT(*) FROM catalog_images WHERE title=?`, "one") != 0 {
			t.Fatal("catalog image fixture was not removed")
		}
		hashesBefore := scanner.hashes.Load()
		unchanged := runScanToEnd(t, scanner.Service, library.id)
		expectCounters(t, "unchanged scan", unchanged.Counters, storage.ScanCounters{ObservedFiles: 3, UnchangedFiles: 3})
		if hashed := scanner.hashes.Load() - hashesBefore; hashed != 0 {
			t.Fatalf("unchanged scan hashed %d files", hashed)
		}
		if fixture.count(t, `SELECT COUNT(*) FROM catalog_images WHERE title=?`, "one") != 1 {
			t.Fatal("unchanged uncataloged image did not reconcile its catalog image")
		}
		for table, rows := range before {
			if after := fixture.snapshot(t, table); after != rows {
				t.Errorf("unchanged scan rewrote %s:\nbefore:\n%s\nafter:\n%s", table, rows, after)
			}
		}
	})
}

func TestTargetedPathScanSkipsLocationWritesForUnchangedFiles(t *testing.T) {
	withScanDatabase(t, func(t *testing.T, fixture scanDatabase) {
		library := createScanLibrary(t, fixture, map[string]string{
			"Scenes/alpha.mp4":       "alpha video bytes",
			"Scenes/alpha.funscript": scanFunscript,
		})
		scanner := newCountingScanner(fixture.db)
		defer scanner.Close()
		runScanToEnd(t, scanner.Service, library.id)
		inspectAll(t, fixture.db)
		before := map[string]string{}
		for _, table := range locationTables {
			before[table] = fixture.snapshot(t, table)
		}
		hashesBefore := scanner.hashes.Load()
		result, err := scanner.RunPath(context.Background(), "automation-job", library.id, filepath.Join(library.root, "Scenes"))
		if err != nil {
			t.Fatalf("run path: %v", err)
		}
		if result.UnchangedFiles != 2 || result.HashedFiles != 0 {
			t.Fatalf("targeted path result = %+v", result)
		}
		if hashed := scanner.hashes.Load() - hashesBefore; hashed != 0 {
			t.Fatalf("targeted path hashed %d unchanged files", hashed)
		}
		for table, rows := range before {
			if after := fixture.snapshot(t, table); after != rows {
				t.Errorf("targeted path rewrote %s:\nbefore:\n%s\nafter:\n%s", table, rows, after)
			}
		}
		// A changed file on the same path is still verified and recorded.
		writeScanFile(t, library.root, "Scenes/alpha.mp4", "alpha rewritten")
		later := time.Now().Add(time.Hour)
		if err := os.Chtimes(filepath.Join(library.root, "Scenes", "alpha.mp4"), later, later); err != nil {
			t.Fatal(err)
		}
		result, err = scanner.RunPath(context.Background(), "automation-job-2", library.id, filepath.Join(library.root, "Scenes"))
		if err != nil || result.ChangedFiles != 1 || result.UnchangedFiles != 1 {
			t.Fatalf("targeted path change = %+v %v", result, err)
		}
		if fixture.count(t, `SELECT COUNT(*) FROM file_locations WHERE relative_path=? AND size_bytes=?`,
			"Scenes/alpha.mp4", len("alpha rewritten")) != 1 {
			t.Fatal("targeted path did not record the changed file")
		}
	})
}

// progressCountingRepository counts scan progress publications.
type progressCountingRepository struct {
	*storage.Database
	mu      sync.Mutex
	updates int
}

func (repository *progressCountingRepository) UpdateScanJobProgress(ctx context.Context, scanID string, counters storage.ScanCounters) error {
	// Cancellation can roll back an in-flight update. Only a committed
	// publication has a matching progress event in the shared job.
	if err := repository.Database.UpdateScanJobProgress(ctx, scanID, counters); err != nil {
		return err
	}
	repository.mu.Lock()
	repository.updates++
	repository.mu.Unlock()
	return nil
}

func (repository *progressCountingRepository) count() int {
	repository.mu.Lock()
	defer repository.mu.Unlock()
	return repository.updates
}

func TestScanProgressIsPublishedAtABoundedRateAndEndsAccurate(t *testing.T) {
	withScanDatabase(t, func(t *testing.T, fixture scanDatabase) {
		files := map[string]string{}
		for index := range 60 {
			files["Scenes/clip-"+strconv.Itoa(index)+".mp4"] = "clip bytes " + strconv.Itoa(index)
		}
		library := createScanLibrary(t, fixture, files)
		repository := &progressCountingRepository{Database: fixture.db}
		scanner := newCountingScanner(repository)
		defer scanner.Close()
		scanner.batchSize = 2
		scanner.discoveryBatchSize = 2
		for _, phase := range []string{"full", "unchanged"} {
			updatesBefore := repository.count()
			started := time.Now()
			job := runScanToEnd(t, scanner.Service, library.id)
			elapsed := time.Since(started)
			want := storage.ScanCounters{ObservedFiles: 60, UnchangedFiles: 60}
			if phase == "full" {
				want = storage.ScanCounters{ObservedFiles: 60, HashedFiles: 60, NewFiles: 60,
					BytesHashed: job.Counters.BytesHashed}
			}
			expectCounters(t, phase+" scan", job.Counters, want)
			// At most one publication per second, plus the first.
			limit := 1 + int(elapsed/time.Second)
			if updates := repository.count() - updatesBefore; updates > limit {
				t.Fatalf("%s scan published progress %d times in %s, want at most %d", phase, updates, elapsed, limit)
			}
			shared, err := fixture.db.GetJob(context.Background(), library.id, job.ID)
			if err != nil {
				t.Fatal(err)
			}
			if shared.Progress.Current != 60 {
				t.Fatalf("%s scan final shared progress = %+v", phase, shared.Progress)
			}
		}
	})
}

func TestCancelledUnchangedScanResumesWithoutLosingUnchangedFiles(t *testing.T) {
	withScanDatabase(t, func(t *testing.T, fixture scanDatabase) {
		ctx := context.Background()
		library := createScanLibrary(t, fixture, map[string]string{
			"Scenes/alpha.mp4": "alpha video bytes",
			"Scenes/beta.mp4":  "beta video bytes",
		})
		setup := newCountingScanner(fixture.db)
		runScanToEnd(t, setup.Service, library.id)
		inspectAll(t, fixture.db)
		if err := setup.Close(); err != nil {
			t.Fatal(err)
		}
		writeScanFile(t, library.root, "Scenes/zeta.mp4", "zeta video bytes")

		// The new file blocks in hashing so the scan is canceled mid-verification.
		blocked := New(fixture.db)
		blocked.workerCount = 1
		blocked.batchSize = 1
		blocked.discoveryBatchSize = 1
		blocked.checkpointInterval = 20 * time.Millisecond
		hashEntered := make(chan struct{})
		var entered sync.Once
		blocked.hashFile = func(ctx context.Context, scanID, libraryID string, task scanTask) (*storage.ObservedFile, error) {
			entered.Do(func() { close(hashEntered) })
			<-ctx.Done()
			return nil, ctx.Err()
		}
		job, created, err := blocked.Start(ctx, library.id)
		if err != nil || !created {
			t.Fatalf("start scan: %#v %v", job, err)
		}
		select {
		case <-hashEntered:
		case <-time.After(5 * time.Second):
			t.Fatal("new file was not reached")
		}
		deadline := time.Now().Add(5 * time.Second)
		for {
			current, err := blocked.Get(ctx, library.id, job.ID)
			if err != nil {
				t.Fatal(err)
			}
			if current.Phase == storage.ScanPhaseVerifying {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("scan did not reach verification: %#v", current)
			}
			time.Sleep(10 * time.Millisecond)
		}
		if _, err := blocked.Cancel(ctx, library.id, job.ID); err != nil {
			t.Fatal(err)
		}
		if err := blocked.Close(); err != nil {
			t.Fatal(err)
		}
		cancelled, err := fixture.db.GetScanJob(ctx, library.id, job.ID)
		if err != nil || cancelled.Status != storage.ScanJobCancelled || cancelled.Phase != storage.ScanPhaseVerifying {
			t.Fatalf("canceled scan = %#v %v", cancelled, err)
		}

		resumed := newCountingScanner(fixture.db)
		defer resumed.Close()
		var walked atomic.Int32
		resumed.beforeNextFile = func() { walked.Add(1) }
		next := runScanToEnd(t, resumed.Service, library.id)
		if walked.Load() != 0 {
			t.Fatalf("resumed scan walked the library again: %d", walked.Load())
		}
		if resumed.hashes.Load() != 1 {
			t.Fatalf("resumed scan hashed %d files, want only the new one", resumed.hashes.Load())
		}
		expectCounters(t, "resumed scan", next.Counters, storage.ScanCounters{ObservedFiles: 3, HashedFiles: 1,
			UnchangedFiles: 2, NewFiles: 1, BytesHashed: int64(len("zeta video bytes"))})
		for _, path := range []string{"Scenes/alpha.mp4", "Scenes/beta.mp4", "Scenes/zeta.mp4"} {
			if fixture.count(t, `SELECT COUNT(*) FROM file_locations WHERE relative_path=? AND available=?`, path, true) != 1 {
				t.Errorf("%s is not available after the resumed scan", path)
			}
		}
	})
}

func TestScanProgressDefersEarlyPublicationsUntilTheIntervalAllows(t *testing.T) {
	clock := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	var published []storage.ScanCounters
	progress := &scanProgress{interval: time.Second, now: func() time.Time { return clock },
		publish: func(counters storage.ScanCounters) error {
			published = append(published, counters)
			return nil
		}}
	observe := func() { progress.record(func(counters *storage.ScanCounters) { counters.ObservedFiles++ }) }

	observe()
	if err := progress.publishSnapshot(); err != nil || len(published) != 1 {
		t.Fatalf("first publication = %d, %v", len(published), err)
	}
	clock = clock.Add(100 * time.Millisecond)
	observe()
	if err := progress.publishSnapshot(); err != nil || len(published) != 1 {
		t.Fatalf("early publication was sent: %d, %v", len(published), err)
	}
	clock = clock.Add(400 * time.Millisecond)
	if err := progress.publishPending(); err != nil || len(published) != 1 {
		t.Fatalf("pending publication was sent before the interval: %d, %v", len(published), err)
	}
	clock = clock.Add(500 * time.Millisecond)
	observe()
	if err := progress.publishPending(); err != nil || len(published) != 2 || published[1].ObservedFiles != 3 {
		t.Fatalf("pending publication = %#v, %v", published, err)
	}
	if err := progress.publishPending(); err != nil || len(published) != 2 {
		t.Fatalf("publication was repeated with nothing pending: %d, %v", len(published), err)
	}
}
