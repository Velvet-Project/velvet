package scanner

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/timedactions"
)

func TestWalkSourceSkipsVelvetTrash(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "visible.mp4"), []byte("visible"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".velvet-trash", "op"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".velvet-trash", "op", "hidden.mp4"), []byte("hidden"), 0o600); err != nil {
		t.Fatal(err)
	}
	tasks := make(chan scanTask, 2)
	err := walkSource(context.Background(), storage.LibrarySource{Locator: root}, tasks)
	if err != nil {
		t.Fatal(err)
	}
	close(tasks)
	var paths []string
	for task := range tasks {
		paths = append(paths, task.relativePath)
	}
	if len(paths) != 1 || paths[0] != "visible.mp4" {
		t.Fatalf("trash entered inventory: %#v", paths)
	}
}

// openScannerLibrary opens a catalog whose library has one enabled
// filesystem source, "Scenes", holding the named files.
func openScannerLibrary(t *testing.T, name string, files ...string) (*storage.Database, storage.Library, storage.LibrarySource) {
	t.Helper()
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: name})
	if err != nil {
		t.Fatalf("create library: %v", err)
	}
	root := t.TempDir()
	for _, file := range files {
		if err := os.WriteFile(filepath.Join(root, file), []byte("media contents"), 0o600); err != nil {
			t.Fatalf("write %s: %v", file, err)
		}
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID,
		Name: "Scenes", Kind: storage.LibrarySourceKindFilesystem, Locator: root, Enabled: true})
	if err != nil {
		t.Fatalf("create source: %v", err)
	}
	return database, library, source
}

// pollScan reads the scan every interval until done accepts it, and fails
// with label once timeout has passed. done may fail the test itself.
func pollScan(t *testing.T, service *Service, libraryID, scanID string, timeout, interval time.Duration,
	label string, done func(storage.ScanJob) bool) storage.ScanJob {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		current, err := service.Get(context.Background(), libraryID, scanID)
		if err != nil {
			t.Fatalf("get scan: %v", err)
		}
		if done(current) {
			return current
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: %#v", label, current)
		}
		time.Sleep(interval)
	}
}

// expectFinished waits up to timeout for the repository's terminal status.
func expectFinished(t *testing.T, repository *lifecycleRepository, want storage.ScanJobStatus, timeout time.Duration, label string) {
	t.Helper()
	select {
	case status := <-repository.finished:
		if status != want {
			t.Fatalf("%s: finished as %s, want %s", label, status, want)
		}
	case <-time.After(timeout):
		t.Fatalf("%s: no terminal status", label)
	}
}

// hashFixtureFile writes payload to a temporary file and hashes it as a scan
// of source-1 would.
func hashFixtureFile(t *testing.T, name string, payload []byte) (*storage.ObservedFile, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, payload, 0o600); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", name, err)
	}
	return hashTask(context.Background(), "scan-1", "library-1", scanTask{
		source: storage.LibrarySource{ID: "source-1", Locator: filepath.Dir(path)}, fullPath: path,
		relativePath: name, info: info,
	})
}

func TestStartSkipsSystemManagedImageSources(t *testing.T) {
	for _, paused := range []bool{false, true} {
		t.Run(fmt.Sprintf("paused=%t", paused), func(t *testing.T) {
			ctx := context.Background()
			database, library, media := openScannerLibrary(t, "Managed source scan")
			managedRoot := t.TempDir()
			if err := os.WriteFile(filepath.Join(media.Locator, "scene.mp4"), []byte("scene"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(managedRoot, "portrait.jpg"), []byte("portrait"), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID,
				Name: "Metadata images", Kind: storage.LibrarySourceKindFilesystem, Locator: managedRoot, Enabled: true,
				SystemManaged: true}); err != nil {
				t.Fatalf("create managed source: %v", err)
			}

			if paused {
				if err := database.SetProcessingPolicy(ctx, storage.ProcessingPolicy{Paused: true, Mode: "low"}); err != nil {
					t.Fatal(err)
				}
			}
			service := New(database)
			t.Cleanup(func() { _ = service.Close() })
			job, created, err := service.Start(ctx, library.ID)
			if err != nil || !created {
				t.Fatalf("start scan: %#v, %v", job, err)
			}
			if paused {
				time.Sleep(100 * time.Millisecond)
				held, err := service.Get(ctx, library.ID, job.ID)
				if err != nil || held.Counters.ObservedFiles != 0 {
					t.Fatalf("paused scan advanced inventory: %#v %v", held, err)
				}
				if err := database.SetProcessingPolicy(ctx, storage.ProcessingPolicy{Mode: "low"}); err != nil {
					t.Fatal(err)
				}
			}
			finished := pollScan(t, service, library.ID, job.ID, 3*time.Second, 10*time.Millisecond, "scan did not complete",
				func(current storage.ScanJob) bool {
					return current.Status == storage.ScanJobCompleted || current.Status == storage.ScanJobFailed
				})
			if finished.Counters.ObservedFiles != 1 {
				t.Fatalf("managed metadata images entered scan inventory: %#v", finished.Counters)
			}
		})
	}
}

func TestSourceScanRejectsManagedSourceAndConflictingActiveScope(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	library, err := db.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Scope guards"})
	if err != nil {
		t.Fatal(err)
	}
	source, err := db.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID, Name: "Managed", Kind: storage.LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true, SystemManaged: true})
	if err != nil {
		t.Fatal(err)
	}
	service := New(db)
	if _, _, err := service.StartSource(ctx, library.ID, source.ID); !errors.Is(err, ErrSourceNotScannable) {
		t.Fatalf("managed source admitted: %v", err)
	}
	job, _, err := db.StartScanJob(ctx, library.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := service.StartSource(ctx, library.ID, source.ID); !errors.Is(err, storage.ErrScanScopeConflict) {
		t.Fatalf("conflict not returned: %v", err)
	}
	if reused, created, err := service.Start(ctx, library.ID); err != nil || created || reused.ID != job.ID {
		t.Fatalf("same scope not reused: %#v %v", reused, err)
	}
}

func TestStartPublishesCompletePathInventoryBeforeByteVerification(t *testing.T) {
	ctx := context.Background()
	database, library, source := openScannerLibrary(t, "Discovery first", "first.mp4", "second.mp4")
	service := New(database)
	releaseVerification := make(chan struct{})
	service.hashFile = func(ctx context.Context, scanID, libraryID string, task scanTask) (*storage.ObservedFile, error) {
		select {
		case <-releaseVerification:
			return hashTask(ctx, scanID, libraryID, task)
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	job, created, err := service.Start(ctx, library.ID)
	if err != nil || !created {
		t.Fatalf("start scan: %#v, %v", job, err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		inventory, listErr := database.FindMigrationFileInventory(ctx, library.ID, []storage.FileLocationLookup{
			{SourceID: source.ID, RelativePath: "first.mp4"},
			{SourceID: source.ID, RelativePath: "second.mp4"},
		})
		if listErr != nil {
			t.Fatalf("list migration inventory: %v", listErr)
		}
		if len(inventory) == 2 {
			for _, item := range inventory {
				if item.Verified {
					t.Fatalf("byte identity became visible before verification was released: %#v", inventory)
				}
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("complete path inventory was not published before hashing: %#v", inventory)
		}
		time.Sleep(10 * time.Millisecond)
	}
	close(releaseVerification)
	finished := pollScan(t, service, library.ID, job.ID, 2*time.Second, 10*time.Millisecond,
		"scan did not complete after verification was released",
		func(current storage.ScanJob) bool { return current.Status == storage.ScanJobCompleted })
	if finished.Counters.ObservedFiles != 2 || finished.Counters.HashedFiles != 2 {
		t.Fatalf("unexpected completed counters: %#v", finished.Counters)
	}
	if err := service.Close(); err != nil {
		t.Fatalf("close scanner: %v", err)
	}
}

func TestHashStartsBeforeTheRestOfTheWalkIsInventoried(t *testing.T) {
	ctx := context.Background()
	database, library, source := openScannerLibrary(t, "Overlapped scan", "first.mp4", "second.mp4")
	service := New(database)
	service.discoveryBatchSize = 1
	service.walkAhead = 0
	service.batchSize = 1
	var seen atomic.Int32
	holdSecond := make(chan struct{})
	closeHold := sync.OnceFunc(func() { close(holdSecond) })
	defer closeHold()
	service.beforeNextFile = func() {
		if seen.Add(1) == 2 {
			<-holdSecond
		}
	}
	hashStarted := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	service.hashFile = func(ctx context.Context, scanID, libraryID string, task scanTask) (*storage.ObservedFile, error) {
		once.Do(func() { close(hashStarted) })
		select {
		case <-release:
			return hashTask(ctx, scanID, libraryID, task)
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	job, created, err := service.Start(ctx, library.ID)
	if err != nil || !created {
		t.Fatalf("start scan: %#v, %v", job, err)
	}
	select {
	case <-hashStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("hashing did not start while the walk still had files")
	}
	inventory, err := database.FindMigrationFileInventory(ctx, library.ID, []storage.FileLocationLookup{
		{SourceID: source.ID, RelativePath: "first.mp4"},
		{SourceID: source.ID, RelativePath: "second.mp4"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(inventory) != 1 || inventory[0].RelativePath != "first.mp4" {
		t.Fatalf("second file was inventoried before the first file was hashed: %#v", inventory)
	}
	closeHold()
	close(release)
	finished := pollScan(t, service, library.ID, job.ID, 3*time.Second, 10*time.Millisecond, "overlapped scan did not complete",
		func(current storage.ScanJob) bool {
			if current.Status == storage.ScanJobFailed {
				t.Fatalf("overlapped scan did not complete: %#v", current)
			}
			return current.Status == storage.ScanJobCompleted
		})
	if finished.Counters.ObservedFiles != 2 || finished.Counters.HashedFiles != 2 {
		t.Fatalf("overlapped scan counters: %#v", finished.Counters)
	}
}

func TestVerificationCheckpointsCompletedFilesBeforeTheBatchFinishes(t *testing.T) {
	ctx := context.Background()
	database, library, _ := openScannerLibrary(t, "Progressive verification", "fast.mp4", "slow.mp4")
	service := New(database)
	service.checkpointInterval = 20 * time.Millisecond
	notifier := &countingInspectionNotifier{}
	service.SetInspectionNotifier(notifier)
	releaseSlow := make(chan struct{})
	service.hashFile = func(ctx context.Context, scanID, libraryID string, task scanTask) (*storage.ObservedFile, error) {
		if task.relativePath == "slow.mp4" {
			select {
			case <-releaseSlow:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return hashTask(ctx, scanID, libraryID, task)
	}
	job, created, err := service.Start(ctx, library.ID)
	if err != nil || !created {
		t.Fatalf("start scan: %#v, %v", job, err)
	}
	pollScan(t, service, library.ID, job.ID, 2*time.Second, 10*time.Millisecond,
		"completed verification was not checkpointed before the batch finished",
		func(current storage.ScanJob) bool { return current.Counters.HashedFiles == 1 })
	if notifier.Count() == 0 {
		t.Fatal("checkpointed verification did not wake asynchronous inspection")
	}
	close(releaseSlow)
	if err := service.Close(); err != nil {
		t.Fatalf("close scanner: %v", err)
	}
}

func TestHashTaskInspectsArchiveImages(t *testing.T) {
	for _, duplicate := range []bool{false, true} {
		t.Run(fmt.Sprintf("duplicate=%v", duplicate), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "photos.zip")
			file, err := os.Create(path)
			if err != nil {
				t.Fatalf("create archive: %v", err)
			}
			writer := zip.NewWriter(file)
			names := []string{"pages/001.jpg"}
			if duplicate {
				names = append(names, "pages/./001.jpg")
			}
			for _, name := range names {
				member, createErr := writer.Create(name)
				if createErr != nil {
					t.Fatalf("create archive member: %v", createErr)
				}
				if _, writeErr := member.Write([]byte(name)); writeErr != nil {
					t.Fatalf("write archive member: %v", writeErr)
				}
			}
			if err := writer.Close(); err != nil {
				t.Fatalf("close archive writer: %v", err)
			}
			if err := file.Close(); err != nil {
				t.Fatalf("close archive: %v", err)
			}
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			observed, err := hashTask(context.Background(), "scan", "library", scanTask{
				source:   storage.LibrarySource{ID: "source", Locator: filepath.Dir(path)},
				fullPath: path, relativePath: filepath.Base(path), info: info,
			})
			if duplicate {
				if err == nil || !strings.Contains(err.Error(), "duplicate normalized member paths") {
					t.Fatalf("duplicate archive rejection: %v", err)
				}
				return
			}
			if err != nil || observed == nil || !observed.SkipInspection || len(observed.ArchiveMembers) != 1 ||
				observed.ArchiveMembers[0].RelativePath != names[0] || observed.ArchiveMembers[0].Size != int64(len(names[0])) {
				t.Fatalf("archive observation=%+v err=%v", observed, err)
			}
		})
	}
}

func TestHashTaskIndexesFunscriptSidecarAsTimedActions(t *testing.T) {
	payload := []byte(`{"version":"1.0","actions":[{"at":50,"pos":25},{"at":150,"pos":75}]}`)
	observed, err := hashFixtureFile(t, "scene.twist.funscript", payload)
	if err != nil {
		t.Fatalf("hash sidecar: %v", err)
	}
	if observed.TimedAction == nil || observed.TimedAction.Axis != "twist" ||
		observed.TimedAction.ParseStatus != "playable" || observed.TimedAction.ActionCount != 2 ||
		observed.TimedAction.NormalizedActionsJSON != `{"version":"1.0","inverted":false,"range":100,"actions":[{"at":50,"pos":25},{"at":150,"pos":75}]}` {
		t.Fatalf("unexpected timed-action observation: %#v", observed.TimedAction)
	}
	if observed.TimedAction.SummaryVersion != timedactions.SummaryVersion ||
		observed.TimedAction.HeatmapJSON == "[]" || observed.TimedAction.PeakSpeed <= 0 ||
		observed.TimedAction.ActiveDurationMS != 100 {
		t.Fatalf("timed-action summary was not precomputed: %#v", observed.TimedAction)
	}
	if !observed.SkipInspection || observed.Size != int64(len(payload)) {
		t.Fatalf("sidecar entered media inspection: %#v", observed)
	}
}

func TestHashTaskComputesStashCompatibleCheapFingerprintsInOneScan(t *testing.T) {
	path := filepath.Join(t.TempDir(), "movie.mp4")
	if err := os.WriteFile(path, make([]byte, 128*1024), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	observed, err := hashTask(context.Background(), "scan-1", "library-1", scanTask{
		source: storage.LibrarySource{ID: "source-1", Locator: filepath.Dir(path)}, fullPath: path, relativePath: "movie.mp4", info: info,
	})
	if err != nil {
		t.Fatalf("hash media: %v", err)
	}
	if observed.SHA256 != "fa43239bcee7b97ca62f007cc68487560a39e19f74f3dde7486db3f98df8e471" ||
		len(observed.Fingerprints) != 2 || observed.Fingerprints[0].Algorithm != storage.FingerprintOSHash ||
		observed.Fingerprints[0].Value != "0000000000020000" ||
		observed.Fingerprints[1].Algorithm != storage.FingerprintMD5 ||
		observed.Fingerprints[1].Value != "0dfbe8aa4c20b52e1b8bf3cb6cbdf193" {
		t.Fatalf("cheap fingerprint observation = %#v", observed)
	}
	withoutMD5, err := hashTaskWithOptions(context.Background(), "scan-2", "library-1", scanTask{
		source: storage.LibrarySource{ID: "source-1", Locator: filepath.Dir(path)}, fullPath: path, relativePath: "movie.mp4", info: info,
	}, false)
	if err != nil || len(withoutMD5.Fingerprints) != 1 || withoutMD5.Fingerprints[0].Algorithm != storage.FingerprintOSHash {
		t.Fatalf("default scan did not omit optional MD5: %#v %v", withoutMD5, err)
	}
}

func TestMediaUnchangedFastPathRequiresCurrentCheapFingerprints(t *testing.T) {
	path := filepath.Join(t.TempDir(), "movie.mp4")
	if err := os.WriteFile(path, make([]byte, 128*1024), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	existing := &storage.FileLocation{Size: info.Size(), ModifiedAt: info.ModTime()}
	if mediaCanSkipHash(existing, info, false) {
		t.Fatal("legacy blob without cheap fingerprints skipped backfill")
	}
	existing.CheapFingerprintsCurrent = true
	if !mediaCanSkipHash(existing, info, false) {
		t.Fatal("current fingerprints did not regain unchanged fast path")
	}
	if mediaCanSkipHash(existing, info, true) {
		t.Fatal("MD5-enabled scan skipped a file without the optional MD5 fingerprint")
	}
	existing.MD5FingerprintCurrent = true
	if !mediaCanSkipHash(existing, info, true) {
		t.Fatal("MD5-enabled scan did not regain unchanged fast path")
	}
}

func TestTargetedPathScanRefreshesUnchangedCatalogFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "movie.mp4")
	if err := os.WriteFile(path, []byte("media"), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, refreshManaged := range []bool{false, true} {
		service := New(&lifecycleRepository{})
		service.hashFile = func(context.Context, string, string, scanTask) (*storage.ObservedFile, error) {
			return nil, errors.New("unchanged file should not be rehashed")
		}
		tasks := make(chan scanTask, 1)
		results := make(chan scanResult, 1)
		tasks <- scanTask{source: storage.LibrarySource{ID: "source"}, relativePath: "movie.mp4",
			info: info, existing: &storage.FileLocation{ID: "location", BlobID: "blob", Size: info.Size(),
				ModifiedAt: info.ModTime(), CheapFingerprintsCurrent: true, Cataloged: true}}
		close(tasks)
		service.startHashWorkers(context.Background(), "scan", "library", tasks, results, refreshManaged)
		result := <-results
		if result.err != nil || !result.unchanged || result.file == nil ||
			result.file.ReconcileCatalog != refreshManaged || result.file.RefreshManaged != refreshManaged {
			t.Fatalf("refreshManaged=%t: unexpected unchanged result: %#v", refreshManaged, result)
		}
	}
}

func TestTimedActionUnchangedFastPathRequiresCurrentSummary(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "scene.funscript")
	if err := os.WriteFile(path, []byte(`{"actions":[{"at":0,"pos":0}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	existing := &storage.TimedActionLocation{Size: info.Size(), ModifiedAt: info.ModTime()}
	if timedActionCanSkipHash(existing, info) {
		t.Fatal("legacy summary incorrectly used unchanged fast path")
	}
	existing.SummaryVersion = timedactions.SummaryVersion
	if !timedActionCanSkipHash(existing, info) {
		t.Fatal("current summary did not use unchanged fast path")
	}
}

func TestInvalidTimedActionRecordsCurrentSummaryAttempt(t *testing.T) {
	observed, err := hashFixtureFile(t, "scene.funscript", []byte(`{"actions":[]}`))
	if err != nil {
		t.Fatalf("hash invalid sidecar: %v", err)
	}
	if observed.TimedAction == nil || observed.TimedAction.ParseStatus != "invalid" ||
		observed.TimedAction.SummaryVersion != timedactions.SummaryVersion {
		t.Fatalf("invalid sidecar did not record current analysis attempt: %#v", observed.TimedAction)
	}
}

func TestTinyTimedActionSidecarDoesNotEnterMediaOSHashPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "scene.funscript")
	if err := os.WriteFile(path, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	observed, err := hashTask(context.Background(), "scan-1", "library-1", scanTask{
		source: storage.LibrarySource{ID: "source-1", Locator: filepath.Dir(path)}, fullPath: path,
		relativePath: "scene.funscript", info: info,
	})
	if err != nil || observed.TimedAction == nil || observed.TimedAction.ParseStatus != "invalid" ||
		len(observed.Fingerprints) != 0 {
		t.Fatalf("tiny sidecar entered media fingerprinting: observed=%#v err=%v", observed, err)
	}
}

type lifecycleRepository struct {
	source storage.LibrarySource

	listEntered  chan struct{}
	listRelease  chan struct{}
	finishCalls  chan struct{}
	finished     chan storage.ScanJobStatus
	finishErr    error
	filesEntered chan struct{}
	filesRelease chan struct{}

	mutex            sync.Mutex
	active           *storage.ScanJob
	lookupBatchSizes []int
	returnExisting   bool
	inventory        []storage.MigrationFileInventory
	discoveryErr     error
	lookupOnce       sync.Once
}

type countingInspectionNotifier struct {
	mutex sync.Mutex
	count int
}

func (notifier *countingInspectionNotifier) Notify() {
	notifier.mutex.Lock()
	defer notifier.mutex.Unlock()
	notifier.count++
}

func (notifier *countingInspectionNotifier) Count() int {
	notifier.mutex.Lock()
	defer notifier.mutex.Unlock()
	return notifier.count
}

func (repository *lifecycleRepository) ListLibrarySourcesByLibrary(context.Context, string) ([]storage.LibrarySource, error) {
	if repository.listEntered != nil {
		close(repository.listEntered)
		<-repository.listRelease
	}
	return []storage.LibrarySource{repository.source}, nil
}

func (repository *lifecycleRepository) StartScanJob(_ context.Context, libraryID string) (storage.ScanJob, bool, error) {
	repository.mutex.Lock()
	defer repository.mutex.Unlock()
	if repository.active != nil {
		return *repository.active, false, nil
	}
	job := storage.ScanJob{ID: "scan-1", LibraryID: libraryID, Status: storage.ScanJobQueued}
	repository.active = &job
	return job, true, nil
}

func (repository *lifecycleRepository) StartSourceScanJob(ctx context.Context, libraryID, sourceID string) (storage.ScanJob, bool, error) {
	job, created, err := repository.StartScanJob(ctx, libraryID)
	job.SourceID = sourceID
	return job, created, err
}

func (repository *lifecycleRepository) GetActiveScanJob(context.Context, string) (storage.ScanJob, error) {
	repository.mutex.Lock()
	defer repository.mutex.Unlock()
	if repository.active == nil {
		return storage.ScanJob{}, storage.ErrScanJobNotFound
	}
	return *repository.active, nil
}

func (repository *lifecycleRepository) GetScanJob(context.Context, string, string) (storage.ScanJob, error) {
	return storage.ScanJob{}, storage.ErrScanJobNotFound
}

func (repository *lifecycleRepository) ListScanJobs(context.Context, string) ([]storage.ScanJob, error) {
	return nil, nil
}

func (repository *lifecycleRepository) MarkScanJobRunning(context.Context, string) error { return nil }

func (repository *lifecycleRepository) RecordScanSourceErrors(context.Context, string, []storage.ScanSourceError) error {
	return nil
}

func (repository *lifecycleRepository) UpdateScanJobProgress(context.Context, string, storage.ScanCounters) error {
	return nil
}

func (repository *lifecycleRepository) UpdateScanJobPhase(context.Context, string, storage.ScanPhase) error {
	return nil
}

func (repository *lifecycleRepository) RequestScanCancellation(context.Context, string, string) (storage.ScanJob, error) {
	return storage.ScanJob{}, nil
}

func (repository *lifecycleRepository) FinishScanJob(_ context.Context, _ string, status storage.ScanJobStatus, _ storage.ScanCounters, _ string) error {
	if repository.finishCalls != nil {
		repository.finishCalls <- struct{}{}
	}
	if repository.finishErr != nil {
		return repository.finishErr
	}
	if repository.finished != nil {
		repository.finished <- status
	}
	repository.mutex.Lock()
	repository.active = nil
	repository.mutex.Unlock()
	return nil
}

func (repository *lifecycleRepository) CompleteScanJob(ctx context.Context, scanID, _ string, _ []string, counters storage.ScanCounters) (storage.ScanCounters, error) {
	err := repository.FinishScanJob(ctx, scanID, storage.ScanJobCompleted, counters, "")
	return counters, err
}

func (repository *lifecycleRepository) CommitObservedFiles(context.Context, []storage.ObservedFile) error {
	return nil
}

func (repository *lifecycleRepository) CommitDiscoveredFiles(_ context.Context, files []storage.DiscoveredFile) error {
	if repository.discoveryErr != nil {
		return repository.discoveryErr
	}
	repository.mutex.Lock()
	defer repository.mutex.Unlock()
	for _, file := range files {
		repository.inventory = append(repository.inventory, storage.MigrationFileInventory{ID: fmt.Sprintf("%08d", len(repository.inventory)+1),
			LibraryID: file.LibraryID, SourceID: file.SourceID, RelativePath: file.RelativePath, Size: file.Size,
			ModifiedAt: file.ModifiedAt, ObservedAt: file.ObservedAt, Available: true})
	}
	return nil
}

func TestDiscoveryWriteFailureCancelsAndJoinsWalkers(t *testing.T) {
	root := t.TempDir()
	for index := 0; index < defaultDiscoveryBatchSize+1; index++ {
		name := filepath.Join(root, fmt.Sprintf("scene-%04d.mp4", index))
		if err := os.WriteFile(name, []byte("discovery fixture"), 0o600); err != nil {
			t.Fatalf("write discovery fixture: %v", err)
		}
	}
	repository := &lifecycleRepository{
		source:       storage.LibrarySource{ID: "source-1", Kind: storage.LibrarySourceKindFilesystem, Locator: root, Enabled: true},
		discoveryErr: errors.New("discovery storage unavailable"),
		finished:     make(chan storage.ScanJobStatus, 1),
	}
	service := New(repository)
	if _, _, err := service.Start(context.Background(), "library-1"); err != nil {
		t.Fatalf("start scan: %v", err)
	}
	expectFinished(t, repository, storage.ScanJobFailed, 2*time.Second, "discovery failure left a blocked walker")
	if err := service.Close(); err != nil {
		t.Fatalf("close scanner: %v", err)
	}
}

func (repository *lifecycleRepository) blockForInventoryLookup(ctx context.Context) error {
	if repository.filesEntered == nil {
		return nil
	}
	repository.lookupOnce.Do(func() { close(repository.filesEntered) })
	select {
	case <-repository.filesRelease:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (repository *lifecycleRepository) ListScanInventoryFiles(ctx context.Context, _ string, afterID string, limit int) (storage.ScanInventoryPage, error) {
	if err := repository.blockForInventoryLookup(ctx); err != nil {
		return storage.ScanInventoryPage{}, err
	}
	repository.mutex.Lock()
	defer repository.mutex.Unlock()
	start := 0
	for start < len(repository.inventory) && repository.inventory[start].ID <= afterID {
		start++
	}
	end := min(start+limit, len(repository.inventory))
	return storage.ScanInventoryPage{Items: append([]storage.MigrationFileInventory(nil), repository.inventory[start:end]...),
		HasMore: end < len(repository.inventory)}, nil
}

func (repository *lifecycleRepository) ListFileLocations(context.Context, string) ([]storage.FileLocation, error) {
	return nil, nil
}

func (repository *lifecycleRepository) FindFileLocations(ctx context.Context, _ string, lookups []storage.FileLocationLookup) ([]storage.FileLocation, error) {
	if err := repository.blockForInventoryLookup(ctx); err != nil {
		return nil, err
	}
	repository.mutex.Lock()
	repository.lookupBatchSizes = append(repository.lookupBatchSizes, len(lookups))
	repository.mutex.Unlock()
	if !repository.returnExisting {
		return nil, nil
	}
	found := make([]storage.FileLocation, 0, len(lookups))
	for _, lookup := range lookups {
		found = append(found, storage.FileLocation{
			ID: "location-" + lookup.RelativePath, LibraryID: "library-1", SourceID: lookup.SourceID,
			RelativePath: lookup.RelativePath, BlobID: "blob-" + lookup.RelativePath,
			Size: 1, ModifiedAt: time.Unix(1, 0).UTC(), Available: true, Cataloged: true,
		})
	}
	return found, nil
}

func TestScannerBoundsWorkersAndCatalogLookupBatches(t *testing.T) {
	repository := &lifecycleRepository{}
	service := New(repository)
	if service.workerCount < 2 || service.workerCount > 8 || service.batchSize != defaultBatchSize {
		t.Fatalf("scanner limits are not bounded: workers=%d batch=%d", service.workerCount, service.batchSize)
	}
	discovered := make(chan scanTask, 300)
	tasks := make(chan scanTask, 300)
	for index := range 300 {
		discovered <- scanTask{source: storage.LibrarySource{ID: "source-1"}, relativePath: filepath.Join("media", fmt.Sprintf("%04d.mp4", index))}
	}
	close(discovered)
	if err := service.hydrateTasks(context.Background(), "library-1", discovered, tasks); err != nil {
		t.Fatalf("hydrate bounded lookup tasks: %v", err)
	}
	if got := repository.lookupBatchSizes; !slices.Equal(got, []int{128, 128, 44}) {
		t.Fatalf("lookup batches exceeded the bound: %#v", got)
	}
}

func BenchmarkBoundedCatalogLookupHydration(b *testing.B) {
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	runLookupHydrationBenchmark(b, &lifecycleRepository{}, 1024)
	runtime.ReadMemStats(&after)
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 2<<20 {
		b.Fatalf("bounded lookup hydration allocated %d bytes; target is at most %d", allocated, 2<<20)
	}
	if allocations := testing.AllocsPerRun(5, func() {
		runLookupHydrationBenchmark(b, &lifecycleRepository{}, 1024)
	}); allocations > 4_000 {
		b.Fatalf("bounded lookup hydration used %.0f allocations; target is at most 4000", allocations)
	}
	b.ResetTimer()
	b.ReportAllocs()
	for range b.N {
		repository := &lifecycleRepository{}
		runLookupHydrationBenchmark(b, repository, 1024)
		for _, size := range repository.lookupBatchSizes {
			if size > defaultBatchSize {
				b.Fatalf("lookup batch %d exceeded %d", size, defaultBatchSize)
			}
		}
	}
	b.ReportMetric(defaultBatchSize, "max_lookup_batch")
	b.ReportMetric(float64(New(&lifecycleRepository{}).workerCount), "max_hash_workers")
}

func BenchmarkIncrementalUnchangedLookupTarget(b *testing.B) {
	const fileCount = 1024
	started := time.Now()
	for range b.N {
		runLookupHydrationBenchmark(b, &lifecycleRepository{returnExisting: true}, fileCount)
	}
	elapsed := time.Since(started)
	perFile := elapsed / time.Duration(max(b.N*fileCount, 1))
	if perFile > 100*time.Microsecond {
		b.Fatalf("incremental lookup took %s per unchanged file; target is at most %s", perFile, 100*time.Microsecond)
	}
	b.ReportMetric(float64(b.N*fileCount)/elapsed.Seconds(), "unchanged_files/s")
}

func BenchmarkHashWorkerConcurrencyBound(b *testing.B) {
	mediaPath := filepath.Join(b.TempDir(), "hash-target.mp4")
	if err := os.WriteFile(mediaPath, make([]byte, 64<<10), 0o600); err != nil {
		b.Fatalf("write hash benchmark media: %v", err)
	}
	info, err := os.Stat(mediaPath)
	if err != nil {
		b.Fatalf("stat hash benchmark media: %v", err)
	}
	b.ResetTimer()
	for range b.N {
		service := New(&lifecycleRepository{})
		if service.workerCount > 8 {
			b.Fatalf("hash worker configuration %d exceeded limit 8", service.workerCount)
		}
		var mutex sync.Mutex
		active, maxActive := 0, 0
		allWorkersActive := make(chan struct{})
		var signalOnce sync.Once
		release := make(chan struct{})
		service.hashFile = func(ctx context.Context, scanID, libraryID string, task scanTask) (*storage.ObservedFile, error) {
			mutex.Lock()
			active++
			if active > maxActive {
				maxActive = active
			}
			if active == service.workerCount {
				signalOnce.Do(func() { close(allWorkersActive) })
			}
			mutex.Unlock()
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			file, hashErr := hashTask(ctx, scanID, libraryID, task)
			mutex.Lock()
			active--
			mutex.Unlock()
			return file, hashErr
		}
		tasks := make(chan scanTask, service.workerCount*2)
		results := make(chan scanResult, service.workerCount*2)
		for range service.workerCount * 2 {
			tasks <- scanTask{
				source: storage.LibrarySource{ID: "source-1", Locator: filepath.Dir(mediaPath)}, fullPath: mediaPath,
				relativePath: filepath.Base(mediaPath), info: info,
			}
		}
		close(tasks)
		service.startHashWorkers(context.Background(), "scan-1", "library-1", tasks, results, false)
		select {
		case <-allWorkersActive:
		case <-time.After(5 * time.Second):
			b.Fatal("hash workers did not reach configured parallelism")
		}
		close(release)
		resultCount := 0
		for result := range results {
			if result.err != nil {
				b.Fatalf("hash benchmark file: %v", result.err)
			}
			resultCount++
		}
		if resultCount != service.workerCount*2 || maxActive != service.workerCount {
			b.Fatalf("hash pipeline completed %d files at peak %d; expected %d files at peak %d",
				resultCount, maxActive, service.workerCount*2, service.workerCount)
		}
	}
	b.ReportMetric(float64(New(&lifecycleRepository{}).workerCount), "max_hash_workers")
}

func runLookupHydrationBenchmark(tb testing.TB, repository *lifecycleRepository, fileCount int) {
	tb.Helper()
	service := New(repository)
	discovered := make(chan scanTask, fileCount)
	tasks := make(chan scanTask, fileCount)
	for index := range fileCount {
		discovered <- scanTask{source: storage.LibrarySource{ID: "source-1"}, relativePath: fmt.Sprintf("%04d.mp4", index)}
	}
	close(discovered)
	if err := service.hydrateTasks(context.Background(), "library-1", discovered, tasks); err != nil {
		tb.Fatalf("hydrate benchmark tasks: %v", err)
	}
	close(tasks)
	for range tasks {
	}
}

func TestCompletedUnchangedScanWakesPendingInspections(t *testing.T) {
	repository := &lifecycleRepository{}
	notifier := &countingInspectionNotifier{}
	service := New(repository)
	service.SetInspectionNotifier(notifier)

	err := service.finish(terminalTransition{
		scanID:    "scan-1",
		libraryID: "library-1",
		status:    storage.ScanJobCompleted,
		counters:  storage.ScanCounters{UnchangedFiles: 1},
	})
	if err != nil {
		t.Fatalf("finish unchanged scan: %v", err)
	}
	if notifier.Count() != 1 {
		t.Fatalf("inspection notification count = %d, want 1", notifier.Count())
	}
}

func TestCloseReportsTerminalPersistenceFailureAndRejectsNewWork(t *testing.T) {
	repository := &lifecycleRepository{
		source:      storage.LibrarySource{ID: "source-1", Kind: storage.LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true},
		finishCalls: make(chan struct{}, 3),
		finishErr:   errors.New("database unavailable"),
	}
	service := New(repository)
	if _, created, err := service.Start(context.Background(), "library-1"); err != nil || !created {
		t.Fatalf("start scan: created=%v err=%v", created, err)
	}
	for range 3 {
		select {
		case <-repository.finishCalls:
		case <-time.After(time.Second):
			t.Fatal("scanner did not retry its terminal transition")
		}
	}
	if err := service.Close(); err == nil || !errors.Is(err, repository.finishErr) {
		t.Fatalf("close should report terminal persistence failure, got %v", err)
	}
	if _, _, err := service.Start(context.Background(), "library-1"); !errors.Is(err, ErrServiceClosed) {
		t.Fatalf("closed scanner should reject new work, got %v", err)
	}
}

func TestCloseSerializesWithScanAdmission(t *testing.T) {
	repository := &lifecycleRepository{
		source:      storage.LibrarySource{ID: "source-1", Kind: storage.LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true},
		listEntered: make(chan struct{}),
		listRelease: make(chan struct{}),
	}
	service := New(repository)
	startResult := make(chan error, 1)
	go func() {
		_, _, err := service.Start(context.Background(), "library-1")
		startResult <- err
	}()
	<-repository.listEntered
	closeResult := make(chan error, 1)
	go func() { closeResult <- service.Close() }()
	close(repository.listRelease)
	if err := <-startResult; err != nil {
		t.Fatalf("admitted scan should start before shutdown: %v", err)
	}
	if err := <-closeResult; err != nil {
		t.Fatalf("close admitted scan: %v", err)
	}
}

func TestStartReturnsBeforeExistingInventoryLoads(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "media.mp4"), []byte("media"), 0o600); err != nil {
		t.Fatalf("write inventory fixture: %v", err)
	}
	repository := &lifecycleRepository{
		source:       storage.LibrarySource{ID: "source-1", Kind: storage.LibrarySourceKindFilesystem, Locator: root, Enabled: true},
		filesEntered: make(chan struct{}),
		filesRelease: make(chan struct{}),
	}
	service := New(repository)
	started := make(chan error, 1)
	go func() {
		_, _, err := service.Start(context.Background(), "library-1")
		started <- err
	}()
	select {
	case err := <-started:
		if err != nil {
			t.Fatalf("start scan: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("scan admission waited for existing inventory")
	}
	select {
	case <-repository.filesEntered:
	case <-time.After(time.Second):
		t.Fatal("background scan did not begin loading existing inventory")
	}
	close(repository.filesRelease)
	if err := service.Close(); err != nil {
		t.Fatalf("close scanner: %v", err)
	}
}

func TestMissingFilesDoNotFailTheScanOrReplayInventory(t *testing.T) {
	root := t.TempDir()
	inventory := make([]storage.MigrationFileInventory, 1001)
	for index := range inventory {
		inventory[index] = storage.MigrationFileInventory{
			ID:           fmt.Sprintf("%08d", index+1),
			LibraryID:    "library-1",
			SourceID:     "source-1",
			RelativePath: fmt.Sprintf("missing-%04d.mp4", index),
			Available:    true,
		}
	}
	repository := &lifecycleRepository{
		source:    storage.LibrarySource{ID: "source-1", Kind: storage.LibrarySourceKindFilesystem, Locator: root, Enabled: true},
		inventory: inventory,
		finished:  make(chan storage.ScanJobStatus, 1),
	}
	service := New(repository)
	if _, _, err := service.Start(context.Background(), "library-1"); err != nil {
		t.Fatalf("start scan: %v", err)
	}
	expectFinished(t, repository, storage.ScanJobCompleted, 2*time.Second,
		"scan replayed stale inventory instead of finishing the empty walk")
	if err := service.Close(); err != nil {
		t.Fatalf("close scanner: %v", err)
	}
}

func TestCancellationDuringInventoryLookupFinishesCancelled(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "media.mp4"), []byte("media"), 0o600); err != nil {
		t.Fatalf("write cancellation fixture: %v", err)
	}
	repository := &lifecycleRepository{
		source:       storage.LibrarySource{ID: "source-1", Kind: storage.LibrarySourceKindFilesystem, Locator: root, Enabled: true},
		filesEntered: make(chan struct{}),
		filesRelease: make(chan struct{}),
		finished:     make(chan storage.ScanJobStatus, 1),
	}
	service := New(repository)
	job, _, err := service.Start(context.Background(), "library-1")
	if err != nil {
		t.Fatalf("start scan: %v", err)
	}
	<-repository.filesEntered
	if _, err := service.Cancel(context.Background(), job.LibraryID, job.ID); err != nil {
		t.Fatalf("cancel scan during lookup: %v", err)
	}
	expectFinished(t, repository, storage.ScanJobCancelled, time.Second, "inventory cancellation")
	if err := service.Close(); err != nil {
		t.Fatalf("close scanner: %v", err)
	}
}

func TestCancelledScanResumesUnverifiedFilesWithoutWalkingAgain(t *testing.T) {
	ctx := context.Background()
	database, library, _ := openScannerLibrary(t, "Resume", "first.mp4", "second.mp4")
	verifiedPath := cancelScanAfterOneVerifiedFile(t, ctx, database, library.ID)
	resumed := resumeLeftoverScan(t, ctx, database, library.ID, verifiedPath, "resumed scan")
	if resumed.Counters.ObservedFiles != 2 || resumed.Counters.HashedFiles != 1 || resumed.Counters.UnchangedFiles != 1 {
		t.Fatalf("resumed counters: %#v", resumed.Counters)
	}
}

func TestSecondCancelledResumeStillHashesTheLeftoverFile(t *testing.T) {
	ctx := context.Background()
	database, library, _ := openScannerLibrary(t, "Resume", "first.mp4", "second.mp4")
	verifiedPath := cancelScanAfterOneVerifiedFile(t, ctx, database, library.ID)

	blockedResume := New(database)
	blockedResume.workerCount = 1
	blockedResume.batchSize = 1
	blockedResume.checkpointInterval = 20 * time.Millisecond
	hashEntered := make(chan struct{})
	var entered sync.Once
	blockedResume.hashFile = func(ctx context.Context, scanID, libraryID string, task scanTask) (*storage.ObservedFile, error) {
		entered.Do(func() { close(hashEntered) })
		<-ctx.Done()
		return nil, ctx.Err()
	}
	blockedJob, created, err := blockedResume.Start(ctx, library.ID)
	if err != nil || !created {
		t.Fatalf("start blocked resume: %#v %v", blockedJob, err)
	}
	select {
	case <-hashEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("leftover file was not queued")
	}
	if _, err := blockedResume.Cancel(ctx, library.ID, blockedJob.ID); err != nil {
		t.Fatal(err)
	}
	if err := blockedResume.Close(); err != nil {
		t.Fatal(err)
	}
	resumeLeftoverScan(t, ctx, database, library.ID, verifiedPath, "second resume")
}

// cancelScanAfterOneVerifiedFile verifies one of the library's two files,
// cancels the scan while the other one is hashing, and checks that the
// canceled scan kept its verifying phase. It returns the verified path.
func cancelScanAfterOneVerifiedFile(t *testing.T, ctx context.Context, database *storage.Database, libraryID string) string {
	t.Helper()
	service := New(database)
	service.workerCount = 1
	service.discoveryBatchSize = 1
	service.batchSize = 1
	service.checkpointInterval = 20 * time.Millisecond
	var verifiedPath string
	var verifiedMu sync.Mutex
	secondBlocked := make(chan struct{})
	var blocked sync.Once
	service.hashFile = func(ctx context.Context, scanID, libraryID string, task scanTask) (*storage.ObservedFile, error) {
		verifiedMu.Lock()
		alreadyVerified := verifiedPath != ""
		verifiedMu.Unlock()
		if alreadyVerified {
			blocked.Do(func() { close(secondBlocked) })
			<-ctx.Done()
			return nil, ctx.Err()
		}
		observed, err := hashTask(ctx, scanID, libraryID, task)
		if err == nil {
			verifiedMu.Lock()
			verifiedPath = task.relativePath
			verifiedMu.Unlock()
		}
		return observed, err
	}
	job, created, err := service.Start(ctx, libraryID)
	if err != nil || !created {
		t.Fatalf("start scan: %#v %v", job, err)
	}
	select {
	case <-secondBlocked:
	case <-time.After(3 * time.Second):
		t.Fatal("second file was not reached")
	}
	pollScan(t, service, libraryID, job.ID, 3*time.Second, 20*time.Millisecond, "scan did not finish the walk before cancellation",
		func(current storage.ScanJob) bool {
			return current.Phase == storage.ScanPhaseVerifying && current.Counters.HashedFiles >= 1
		})
	if _, err := service.Cancel(ctx, libraryID, job.ID); err != nil {
		t.Fatal(err)
	}
	if err := service.Close(); err != nil {
		t.Fatal(err)
	}
	cancelled, err := database.GetScanJob(ctx, libraryID, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if cancelled.Status != storage.ScanJobCancelled || cancelled.Phase != storage.ScanPhaseVerifying {
		t.Fatalf("canceled scan did not keep its verifying phase: %#v", cancelled)
	}
	verifiedMu.Lock()
	defer verifiedMu.Unlock()
	if verifiedPath == "" {
		t.Fatal("no file was verified")
	}
	return verifiedPath
}

// resumeLeftoverScan starts the library's next scan and expects it to complete
// by hashing only the file that was not verified, without walking again.
func resumeLeftoverScan(t *testing.T, ctx context.Context, database *storage.Database, libraryID, verifiedPath, label string) storage.ScanJob {
	t.Helper()
	resumed := New(database)
	resumed.workerCount = 1
	resumed.batchSize = 1
	resumed.checkpointInterval = 20 * time.Millisecond
	var walked atomic.Int32
	resumed.beforeNextFile = func() { walked.Add(1) }
	var hashed []string
	var hashedMu sync.Mutex
	resumed.hashFile = func(ctx context.Context, scanID, libraryID string, task scanTask) (*storage.ObservedFile, error) {
		hashedMu.Lock()
		hashed = append(hashed, task.relativePath)
		hashedMu.Unlock()
		return hashTask(ctx, scanID, libraryID, task)
	}
	next, created, err := resumed.Start(ctx, libraryID)
	if err != nil || !created {
		t.Fatalf("%s: start: %#v %v", label, next, err)
	}
	finished := pollScan(t, resumed, libraryID, next.ID, 3*time.Second, 20*time.Millisecond, label+" did not finish",
		func(current storage.ScanJob) bool {
			if current.Status == storage.ScanJobFailed {
				t.Fatalf("%s did not finish: %#v", label, current)
			}
			return current.Status == storage.ScanJobCompleted
		})
	if walked.Load() != 0 {
		t.Fatalf("%s walked the library again: %d", label, walked.Load())
	}
	if len(hashed) != 1 || hashed[0] == "" || hashed[0] == verifiedPath {
		t.Fatalf("%s hashed %#v after verifying %s", label, hashed, verifiedPath)
	}
	if err := resumed.Close(); err != nil {
		t.Fatal(err)
	}
	return finished
}

type reconciliationRepository struct {
	*lifecycleRepository
	complete func(context.Context) error
}

func (repository *reconciliationRepository) CompleteScanJob(ctx context.Context, _, _ string, _ []string, counters storage.ScanCounters) (storage.ScanCounters, error) {
	return counters, repository.complete(ctx)
}

func TestScanReconciliationHasIndependentDeadlines(t *testing.T) {
	var first context.Context
	repository := &reconciliationRepository{lifecycleRepository: &lifecycleRepository{}}
	repository.complete = func(ctx context.Context) error {
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) <= scanStatusTimeout {
			t.Fatal("inventory reconciliation must have a longer, bounded deadline than a status write")
		}
		if first == nil {
			first = ctx
			return context.DeadlineExceeded
		}
		if first.Err() == nil || ctx.Err() != nil {
			t.Fatal("retry reused a previous attempt's context")
		}
		return nil
	}
	if err := New(repository).finish(terminalTransition{status: storage.ScanJobCompleted}); err != nil {
		t.Fatal(err)
	}
}

func TestScanReconciliationRespectsSuspensionAndCancellation(t *testing.T) {
	for _, suspend := range []bool{true, false} {
		t.Run(fmt.Sprintf("suspend=%t", suspend), func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			repository := &reconciliationRepository{lifecycleRepository: &lifecycleRepository{finished: make(chan storage.ScanJobStatus, 1)}}
			service := New(repository)
			repository.complete = func(attempt context.Context) error {
				service.suspending.Store(suspend)
				cancel()
				if attempt.Err() == nil {
					t.Fatal("reconciliation outlived the scanner")
				}
				return attempt.Err()
			}
			if err := service.finishWithContext(ctx, terminalTransition{status: storage.ScanJobCompleted}); err != nil {
				t.Fatal(err)
			}
			select {
			case status := <-repository.finished:
				if suspend || status != storage.ScanJobCancelled {
					t.Fatalf("unexpected terminal status %s", status)
				}
			default:
				if !suspend {
					t.Fatal("operator cancellation was not persisted")
				}
			}
		})
	}
}
