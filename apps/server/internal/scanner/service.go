package scanner

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/confinedfile"
	"github.com/Velvet-Project/velvet-server/internal/fingerprint"
	"github.com/Velvet-Project/velvet-server/internal/processing"
	"github.com/Velvet-Project/velvet-server/internal/sourceroot"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/timedactions"
)

const (
	defaultBatchSize          = 128
	defaultDiscoveryBatchSize = 1000
	defaultCheckpointInterval = 5 * time.Second
	// scanProgressInterval bounds how often a running scan publishes progress.
	// Each publication writes the scan job, its shared job and a job event; the
	// terminal transition always records the final counters.
	scanProgressInterval = time.Second
	// Completion reconciles the full source inventory and its galleries in one
	// transaction. It needs more time than a terminal status write.
	scanReconciliationTimeout = 2 * time.Minute
	scanStatusTimeout         = 5 * time.Second
)

const (
	maxArchiveImageMembers = 5000
	maxArchiveMemberBytes  = 64 << 20
	maxArchiveImagesBytes  = 2 << 30
	maxTimedActionBytes    = 8 << 20
	maxTimedActionActions  = 200_000
)

var (
	ErrNoEnabledSources   = errors.New("library has no enabled sources")
	ErrSourceNotScannable = errors.New("location must be an enabled user-managed filesystem source")
	ErrServiceClosed      = errors.New("scanner service is closed")
	ErrPathOutsideSources = errors.New("path is outside enabled library sources")
	ErrPathUnavailable    = errors.New("path is unavailable")
)

type PathScanResult struct {
	SkippedEmptyFiles int64 `json:"skippedEmptyFiles,omitempty"`
	NewFiles          int64 `json:"newFiles"`
	ChangedFiles      int64 `json:"changedFiles"`
	ObservedFiles     int64 `json:"observedFiles"`
	HashedFiles       int64 `json:"hashedFiles"`
	UnchangedFiles    int64 `json:"unchangedFiles"`
	BytesHashed       int64 `json:"bytesHashed"`
}

type PathIdentity struct {
	Path             string
	Size             int64
	ModifiedUnixNano int64
}

type terminalTransition struct {
	scanID    string
	libraryID string
	sourceIDs []string
	status    storage.ScanJobStatus
	counters  storage.ScanCounters
	message   string
	err       error
}

type Repository interface {
	ListLibrarySourcesByLibrary(context.Context, string) ([]storage.LibrarySource, error)
	StartScanJob(context.Context, string) (storage.ScanJob, bool, error)
	StartSourceScanJob(context.Context, string, string) (storage.ScanJob, bool, error)
	GetActiveScanJob(context.Context, string) (storage.ScanJob, error)
	GetScanJob(context.Context, string, string) (storage.ScanJob, error)
	ListScanJobs(context.Context, string) ([]storage.ScanJob, error)
	MarkScanJobRunning(context.Context, string) error
	RecordScanSourceErrors(context.Context, string, []storage.ScanSourceError) error
	UpdateScanJobProgress(context.Context, string, storage.ScanCounters) error
	UpdateScanJobPhase(context.Context, string, storage.ScanPhase) error
	RequestScanCancellation(context.Context, string, string) (storage.ScanJob, error)
	FinishScanJob(context.Context, string, storage.ScanJobStatus, storage.ScanCounters, string) error
	CompleteScanJob(context.Context, string, string, []string, storage.ScanCounters) (storage.ScanCounters, error)
	CommitDiscoveredFiles(context.Context, []storage.DiscoveredFile) error
	CommitObservedFiles(context.Context, []storage.ObservedFile) error
	ListScanInventoryFiles(context.Context, string, string, int) (storage.ScanInventoryPage, error)
	ListFileLocations(context.Context, string) ([]storage.FileLocation, error)
	FindFileLocations(context.Context, string, []storage.FileLocationLookup) ([]storage.FileLocation, error)
}

type InspectionNotifier interface {
	Notify()
}

type Options struct {
	// BeginSnapshot may accept a private copy of a large Ceph VR scan. The
	// writer must absorb its own failures. An empty digest discards the copy.
	BeginSnapshot    func(os.FileInfo) (io.Writer, func(string))
	Streaming        func() bool
	StartupRemaining func() time.Duration
	CompatibilityMD5 bool
	PathMappings     []string
}

type Service struct {
	processingControl  *processing.Controller
	readGate           scanReadGate
	repository         Repository
	workerCount        int
	batchSize          int
	checkpointInterval time.Duration
	inspections        InspectionNotifier
	hashFile           func(context.Context, string, string, scanTask) (*storage.ObservedFile, error)
	compatibilityMD5   bool
	pathMappings       []pathMapping
	discoveryBatchSize int
	walkAhead          int
	beforeNextFile     func()
	hashing            atomic.Int32
	suspending         atomic.Bool
	resetSlot          chan struct{}

	mutex            sync.Mutex
	active           map[string]*scanRun
	terminalFailures map[string]terminalTransition
	waiters          sync.WaitGroup

	admission sync.Mutex
	closed    bool
}

func (service *Service) SetInspectionNotifier(notifier InspectionNotifier) {
	service.inspections = notifier
}

// Hashing reports whether a library or path scan is reading file bytes.
// Cover and fingerprint decoding waits for this to clear.
func (service *Service) Hashing() bool {
	return service.hashing.Load() > 0
}

func New(repository Repository) *Service {
	return NewWithOptions(repository, Options{})
}

func NewWithOptions(repository Repository, options Options) *Service {
	workers := runtime.GOMAXPROCS(0)
	if workers < 2 {
		workers = 2
	}
	if workers > 8 {
		workers = 8
	}
	service := &Service{
		repository: repository, workerCount: workers, batchSize: defaultBatchSize,
		discoveryBatchSize: defaultDiscoveryBatchSize, walkAhead: workers * 2,
		checkpointInterval: defaultCheckpointInterval,
		resetSlot:          make(chan struct{}, 1),
		compatibilityMD5:   options.CompatibilityMD5,
		pathMappings:       parsePathMappings(options.PathMappings),
		active:             make(map[string]*scanRun), terminalFailures: make(map[string]terminalTransition),
	}
	if store, ok := repository.(processing.Store); ok {
		service.processingControl = processing.New(store)
	}
	service.readGate.streaming = options.Streaming
	service.readGate.startupRemaining = options.StartupRemaining
	service.readGate.slot = make(chan struct{}, 1)
	service.readGate.pace.streaming = options.Streaming
	service.readGate.pace.startupRemaining = options.StartupRemaining
	service.hashFile = func(ctx context.Context, scanID, libraryID string, task scanTask) (*storage.ObservedFile, error) {
		task.readGate = &service.readGate
		task.beginSnapshot = options.BeginSnapshot
		return hashTaskWithOptions(ctx, scanID, libraryID, task, options.CompatibilityMD5)
	}
	return service
}

type pathMapping struct{ source, destination string }

func parsePathMappings(values []string) []pathMapping {
	result := make([]pathMapping, 0, len(values))
	for _, value := range values {
		parts := strings.SplitN(value, "=", 2)
		if len(parts) == 2 {
			result = append(result, pathMapping{source: filepath.Clean(strings.TrimSpace(parts[0])),
				destination: filepath.Clean(strings.TrimSpace(parts[1]))})
		}
	}
	return result
}

func (service *Service) Ready(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	service.admission.Lock()
	defer service.admission.Unlock()
	if service.closed {
		return ErrServiceClosed
	}
	return nil
}

func (service *Service) Start(ctx context.Context, libraryID string) (storage.ScanJob, bool, error) {
	return service.start(ctx, libraryID, "")
}

func (service *Service) StartSource(ctx context.Context, libraryID, sourceID string) (storage.ScanJob, bool, error) {
	if sourceID == "" {
		return storage.ScanJob{}, false, storage.ErrLibrarySourceNotFound
	}
	return service.start(ctx, libraryID, sourceID)
}

func (service *Service) start(ctx context.Context, libraryID, sourceID string) (storage.ScanJob, bool, error) {
	service.admission.Lock()
	defer service.admission.Unlock()
	if service.closed {
		return storage.ScanJob{}, false, ErrServiceClosed
	}

	active, err := service.repository.GetActiveScanJob(ctx, libraryID)
	if err == nil {
		service.mutex.Lock()
		failedTransition, hasTerminalFailure := service.terminalFailures[active.ID]
		service.mutex.Unlock()
		if !hasTerminalFailure {
			if active.SourceID != sourceID {
				return storage.ScanJob{}, false, storage.ErrScanScopeConflict
			}
			return active, false, nil
		}
		if err := service.finish(failedTransition); err != nil {
			return storage.ScanJob{}, false, fmt.Errorf("retry terminal scan transition: %w", err)
		}
	}
	if err != nil && !errors.Is(err, storage.ErrScanJobNotFound) {
		return storage.ScanJob{}, false, err
	}
	enabled, sourceErrors, err := service.scanSources(ctx, libraryID, sourceID)
	if err != nil {
		return storage.ScanJob{}, false, err
	}
	var job storage.ScanJob
	var created bool
	if sourceID == "" {
		job, created, err = service.repository.StartScanJob(ctx, libraryID)
	} else {
		job, created, err = service.repository.StartSourceScanJob(ctx, libraryID, sourceID)
	}
	if err != nil || !created {
		return job, created, err
	}
	if err := service.repository.RecordScanSourceErrors(ctx, job.ID, sourceErrors); err != nil {
		finishErr := service.finish(newTerminalTransition(job, nil, storage.ScanJobFailed,
			storage.ScanCounters{}, "The scan source results could not be recorded."))
		return storage.ScanJob{}, false, errors.Join(err, finishErr)
	}
	job.SourceErrors = sourceErrors
	service.launch(job, enabled, sourceErrors, nil)
	return job, true, nil
}

func (service *Service) scanSources(ctx context.Context, libraryID, sourceID string) ([]storage.LibrarySource, []storage.ScanSourceError, error) {
	sources, err := service.repository.ListLibrarySourcesByLibrary(ctx, libraryID)
	if err != nil {
		return nil, nil, err
	}
	if sourceID != "" {
		var selected *storage.LibrarySource
		for _, source := range sources {
			if source.ID == sourceID {
				selected = &source
				break
			}
		}
		if selected == nil {
			return nil, nil, storage.ErrLibrarySourceNotFound
		}
		if !selected.Enabled || selected.SystemManaged || selected.Kind != storage.LibrarySourceKindFilesystem {
			return nil, nil, ErrSourceNotScannable
		}
		sources = []storage.LibrarySource{*selected}
	}
	enabled := make([]storage.LibrarySource, 0, len(sources))
	sourceErrors := make([]storage.ScanSourceError, 0)
	enabledSourceCount := 0
	for _, source := range sources {
		if !source.Enabled || source.SystemManaged {
			continue
		}
		enabledSourceCount++
		if source.Kind != storage.LibrarySourceKindFilesystem {
			sourceErrors = append(sourceErrors, storage.ScanSourceError{
				SourceID: source.ID, Code: "unsupported_source",
				Message: "This source kind is not supported by the filesystem scanner.",
			})
			continue
		}
		root, rootErr := sourceroot.Resolve(source.Locator)
		if errors.Is(rootErr, sourceroot.ErrSourceUnresolved) {
			// Unresolved: saved relative and never made absolute. Nothing on
			// disk is touched for it.
			sourceErrors = append(sourceErrors, storage.ScanSourceError{
				SourceID: source.ID, Code: "source_locator_unresolved",
				Message: "The source location is not an absolute path; give it one, or set VELVET_LEGACY_SOURCE_BASE.",
			})
			continue
		}
		var info os.FileInfo
		statErr := rootErr
		if statErr == nil {
			info, statErr = os.Stat(root)
		}
		if statErr != nil || !info.IsDir() {
			sourceErrors = append(sourceErrors, storage.ScanSourceError{
				SourceID: source.ID, Code: "invalid_source",
				Message: "The source location is not a readable directory.",
			})
			continue
		}
		enabled = append(enabled, source)
	}
	if enabledSourceCount == 0 {
		return nil, nil, ErrNoEnabledSources
	}
	return enabled, sourceErrors, nil
}

type restartScan func(context.Context, storage.ScanJob) error

func (service *Service) launch(job storage.ScanJob, enabled []storage.LibrarySource, sourceErrors []storage.ScanSourceError, restart restartScan) {
	runContext, cancel := context.WithCancel(context.Background())
	run := &scanRun{libraryID: job.LibraryID, cancel: cancel, restarted: restart != nil}
	run.priority.init(job.ID, enabled)
	for _, source := range enabled {
		run.sources = append(run.sources, source.ID)
	}
	service.mutex.Lock()
	service.active[job.ID] = run
	service.mutex.Unlock()
	service.waiters.Add(1)
	go service.run(runContext, job, enabled, sourceErrors, restart)
}

// Recover reattaches active scans before HTTP admission. Explicit cancellation
// survives a crash, and a removed or disabled source never widens the scope.
func (service *Service) Recover(ctx context.Context) error {
	service.admission.Lock()
	defer service.admission.Unlock()
	if service.closed {
		return ErrServiceClosed
	}
	repo, ok := service.repository.(interface {
		InterruptedScans(context.Context) ([]storage.ScanJob, error)
		RestartScanJob(context.Context, storage.ScanJob) error
	})
	if !ok {
		return errors.New("scanner repository cannot recover scans")
	}
	jobs, err := repo.InterruptedScans(ctx)
	if err != nil {
		return err
	}
	for _, job := range jobs {
		service.mutex.Lock()
		_, active := service.active[job.ID]
		service.mutex.Unlock()
		if active {
			continue
		}
		if job.Status == storage.ScanJobCancelling {
			if err := service.finish(newTerminalTransition(job, nil, storage.ScanJobCancelled, job.Counters, "")); err != nil {
				return err
			}
			continue
		}
		sources, issues, err := service.scanSources(ctx, job.LibraryID, job.SourceID)
		if err != nil {
			if !errors.Is(err, storage.ErrLibrarySourceNotFound) && !errors.Is(err, ErrSourceNotScannable) && !errors.Is(err, ErrNoEnabledSources) {
				return err
			}
			if err := service.finish(newTerminalTransition(job, nil, storage.ScanJobFailed, job.Counters, "The original scan location is no longer available.")); err != nil {
				return err
			}
			continue
		}
		// Reserve the scan before admitting requests. Its worker must clear
		// stale presence stamps before it can walk or reconcile any files.
		service.launch(job, sources, issues, repo.RestartScanJob)
	}
	return nil
}

func (service *Service) Get(ctx context.Context, libraryID, scanID string) (storage.ScanJob, error) {
	job, err := service.repository.GetScanJob(ctx, libraryID, scanID)
	if err == nil {
		service.addVerification(ctx, &job)
	}
	return job, err
}

func (service *Service) List(ctx context.Context, libraryID string) ([]storage.ScanJob, error) {
	jobs, err := service.repository.ListScanJobs(ctx, libraryID)
	if err == nil {
		for i := range jobs {
			service.addVerification(ctx, &jobs[i])
		}
	}
	return jobs, err
}

func (service *Service) ListFiles(ctx context.Context, libraryID string) ([]storage.FileLocation, error) {
	return service.repository.ListFileLocations(ctx, libraryID)
}

// RunPath inventories and verifies one file or directory without reconciling
// unvisited library inventory. It is intended for trusted automation events.
func (service *Service) RunPath(ctx context.Context, jobID, libraryID, requestedPath string) (PathScanResult, error) {
	if err := service.Ready(ctx); err != nil {
		return PathScanResult{}, err
	}
	source, target, err := service.resolvePathSource(ctx, libraryID, requestedPath)
	if err != nil {
		return PathScanResult{}, err
	}
	service.hashing.Add(1)
	defer service.hashing.Add(-1)
	result := PathScanResult{}
	discoveryBatch := make([]storage.DiscoveredFile, 0, defaultDiscoveryBatchSize)
	discoveryTasks := make([]scanTask, 0, defaultDiscoveryBatchSize)
	flushDiscovery := func() error {
		if len(discoveryBatch) == 0 {
			return nil
		}
		// A targeted path is not a scan job, so an unchanged file whose rows are
		// current needs no inventory write and no presence record.
		if err := service.lookupExisting(ctx, libraryID, discoveryTasks); err != nil {
			return err
		}
		changed := make([]storage.DiscoveredFile, 0, len(discoveryBatch))
		for index, task := range discoveryTasks {
			if !service.recordIsCurrent(task) {
				changed = append(changed, discoveryBatch[index])
			}
		}
		if err := service.repository.CommitDiscoveredFiles(ctx, changed); err != nil {
			return err
		}
		result.ObservedFiles += int64(len(discoveryBatch))
		discoveryBatch = discoveryBatch[:0]
		discoveryTasks = discoveryTasks[:0]
		return nil
	}
	if err := service.walkPath(ctx, source, target, func(task scanTask) error {
		if task.info.Size() == 0 {
			result.ObservedFiles++
			return nil
		}
		discoveryTasks = append(discoveryTasks, task)
		discoveryBatch = append(discoveryBatch, storage.DiscoveredFile{ScanID: jobID, LibraryID: libraryID, SourceID: source.ID,
			RelativePath: task.relativePath, Size: task.info.Size(), ModifiedAt: task.info.ModTime().UTC(),
			ObservedAt: time.Now().UTC()})
		if len(discoveryBatch) >= defaultDiscoveryBatchSize {
			return flushDiscovery()
		}
		return nil
	}); err != nil {
		return PathScanResult{}, err
	}
	if err := flushDiscovery(); err != nil {
		return PathScanResult{}, err
	}
	discovered := make(chan scanTask, service.workerCount*2)
	tasks := make(chan scanTask, service.workerCount*2)
	results := make(chan scanResult, service.workerCount*2)
	workContext, cancel := context.WithCancel(ctx)
	defer cancel()
	skipped := make(chan int64, 1)
	go func() {
		defer close(discovered)
		var empty int64
		if err := service.walkPath(workContext, source, target, func(task scanTask) error {
			if task.info.Size() == 0 {
				// Count the file as it is on the verification pass. A download
				// may have finished since the initial discovery walk.
				empty++
				return nil
			}
			task.alreadyObserved = true
			select {
			case discovered <- task:
				return nil
			case <-workContext.Done():
				return workContext.Err()
			}
		}); err != nil && !errors.Is(err, context.Canceled) {
			sendResult(workContext, results, scanResult{err: err, fatal: true})
		}
		skipped <- empty
	}()
	go func() {
		defer close(tasks)
		if err := service.hydrateTasks(workContext, libraryID, discovered, tasks); err != nil && !errors.Is(err, context.Canceled) {
			sendResult(workContext, results, scanResult{err: err, fatal: true})
			cancel()
		}
	}()
	service.startHashWorkers(workContext, jobID, libraryID, tasks, results, true)
	observedBatch := make([]storage.ObservedFile, 0, service.batchSize)
	flushObserved := func() error {
		if len(observedBatch) == 0 {
			return nil
		}
		if err := service.repository.CommitObservedFiles(ctx, observedBatch); err != nil {
			return err
		}
		observedBatch = observedBatch[:0]
		return nil
	}
	for item := range results {
		if item.err != nil {
			cancel()
			return PathScanResult{}, item.err
		}
		if item.unchanged {
			result.UnchangedFiles++
		} else {
			result.HashedFiles++
			if item.newFile {
				result.NewFiles++
			}
			if item.changedFile {
				result.ChangedFiles++
			}
			result.BytesHashed += item.file.Size
		}
		if item.skipCommit {
			continue
		}
		observedBatch = append(observedBatch, *item.file)
		if len(observedBatch) >= service.batchSize {
			if err := flushObserved(); err != nil {
				cancel()
				return PathScanResult{}, err
			}
		}
	}
	if err := flushObserved(); err != nil {
		return PathScanResult{}, err
	}
	result.SkippedEmptyFiles = <-skipped
	if result.ObservedFiles > result.SkippedEmptyFiles && service.inspections != nil {
		service.inspections.Notify()
	}
	return result, nil
}

// ResolvePath validates and canonicalizes an automation path before a durable
// job is admitted. The returned file identity makes webhook retries stable
// without treating a later replacement at the same path as the same event.
func (service *Service) ResolvePath(ctx context.Context, libraryID, requestedPath string) (PathIdentity, error) {
	_, target, err := service.resolvePathSource(ctx, libraryID, requestedPath)
	if err != nil {
		return PathIdentity{}, err
	}
	info, err := os.Stat(target)
	if err != nil {
		return PathIdentity{}, ErrPathUnavailable
	}
	return PathIdentity{Path: target, Size: info.Size(), ModifiedUnixNano: info.ModTime().UnixNano()}, nil
}

func (service *Service) resolvePathSource(ctx context.Context, libraryID, requestedPath string) (storage.LibrarySource, string, error) {
	if err := ctx.Err(); err != nil {
		return storage.LibrarySource{}, "", err
	}
	requestedPath = strings.TrimSpace(requestedPath)
	if requestedPath == "" || !filepath.IsAbs(requestedPath) {
		return storage.LibrarySource{}, "", ErrPathOutsideSources
	}
	requestedPath = service.mapAutomationPath(filepath.Clean(requestedPath))
	target, err := filepath.EvalSymlinks(filepath.Clean(requestedPath))
	if err != nil {
		return storage.LibrarySource{}, "", ErrPathUnavailable
	}
	sources, err := service.repository.ListLibrarySourcesByLibrary(ctx, libraryID)
	if err != nil {
		return storage.LibrarySource{}, "", err
	}
	var selected storage.LibrarySource
	selectedRootLength := -1
	for _, source := range sources {
		if !source.Enabled || librarySourceSystemManaged(source) || source.Kind != storage.LibrarySourceKindFilesystem {
			continue
		}
		root, rootErr := sourceroot.Resolve(source.Locator)
		if rootErr != nil {
			continue
		}
		relative, relErr := filepath.Rel(root, target)
		if relErr != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			continue
		}
		if len(root) > selectedRootLength {
			selected, selectedRootLength = source, len(root)
		}
	}
	if selectedRootLength < 0 {
		return storage.LibrarySource{}, "", ErrPathOutsideSources
	}
	return selected, target, nil
}

func librarySourceSystemManaged(source storage.LibrarySource) bool {
	field := reflect.ValueOf(source).FieldByName("SystemManaged")
	return field.IsValid() && field.Kind() == reflect.Bool && field.Bool()
}

func (service *Service) mapAutomationPath(requestedPath string) string {
	bestLength := -1
	mapped := requestedPath
	for _, mapping := range service.pathMappings {
		relative, err := filepath.Rel(mapping.source, requestedPath)
		if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			continue
		}
		if len(mapping.source) > bestLength {
			mapped = filepath.Join(mapping.destination, relative)
			bestLength = len(mapping.source)
		}
	}
	return mapped
}

func (service *Service) walkPath(ctx context.Context, source storage.LibrarySource, target string,
	visit func(scanTask) error) error {
	root, err := sourceroot.Resolve(source.Locator)
	if err != nil {
		return err
	}
	return filepath.WalkDir(target, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() && entry.Name() == ".velvet-trash" {
			return filepath.SkipDir
		}
		if entry.IsDir() || (!isMediaPath(path) && !timedactions.IsSidecarPath(path)) {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		relativePath, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		return visit(scanTask{source: source, fullPath: path,
			relativePath: filepath.ToSlash(relativePath), info: info})
	})
}

func (service *Service) ListFilesPage(ctx context.Context, libraryID string, after time.Time, afterID string, limit int) (storage.FileLocationPage, error) {
	repository, ok := service.repository.(interface {
		ListFileLocationsPage(context.Context, string, time.Time, string, int) (storage.FileLocationPage, error)
	})
	if !ok {
		return storage.FileLocationPage{}, errors.New("file location pagination is unavailable")
	}
	return repository.ListFileLocationsPage(ctx, libraryID, after, afterID, limit)
}

func (service *Service) Cancel(ctx context.Context, libraryID, scanID string) (storage.ScanJob, error) {
	job, err := service.repository.RequestScanCancellation(ctx, libraryID, scanID)
	if err != nil {
		return storage.ScanJob{}, err
	}
	if run := service.running(scanID); run != nil {
		run.cancel()
	}
	return job, nil
}

// Suspend stops workers for a process restart without recording an operator
// cancellation. In-flight transactions either commit or roll back normally.
func (service *Service) Suspend() error {
	service.suspending.Store(true)
	return service.Close()
}

func (service *Service) Close() error {
	service.admission.Lock()
	service.closed = true
	service.admission.Unlock()

	service.mutex.Lock()
	for _, run := range service.active {
		run.cancel()
	}
	service.mutex.Unlock()
	service.waiters.Wait()

	service.mutex.Lock()
	defer service.mutex.Unlock()
	failures := make([]error, 0, len(service.terminalFailures))
	for scanID, transition := range service.terminalFailures {
		failures = append(failures, fmt.Errorf("persist terminal state for scan %s: %w", scanID, transition.err))
	}
	return errors.Join(failures...)
}

type scanTask struct {
	beginSnapshot       func(os.FileInfo) (io.Writer, func(string))
	readBytes           *atomic.Int64
	readGate            *scanReadGate
	cephAdmitted        bool
	viewerWaiting       func() bool
	source              storage.LibrarySource
	fullPath            string
	relativePath        string
	info                fs.FileInfo
	existing            *storage.FileLocation
	existingTimedAction *storage.TimedActionLocation
	alreadyObserved     bool
	// hydrated means existing and existingTimedAction were already looked up.
	hydrated bool
	// recordCurrent means discovery found the stored rows already current and
	// recorded the file as present instead of rewriting its inventory row.
	recordCurrent bool
}

type scanResult struct {
	priority    bool
	newFile     bool
	changedFile bool
	file        *storage.ObservedFile
	err         error
	fatal       bool
	observed    bool
	unchanged   bool
	// skipCommit means the unchanged file needs no write at all.
	skipCommit bool
}

// Retry a failed reset without walking stale presence or abandoning the
// durable job. Cancellation may have committed before the reset acquired
// its row lock. Suspend leaves the job intact for the next process.
func (service *Service) resumeScan(ctx context.Context, job storage.ScanJob, issues []storage.ScanSourceError, restart restartScan) bool {
	for delay := time.Second; ctx.Err() == nil; delay = min(2*delay, time.Minute) {
		err := service.resetScan(ctx, job, issues, restart)
		if err == nil {
			return true
		}
		if ctx.Err() != nil {
			break
		}
		current, readErr := service.repository.GetScanJob(ctx, job.LibraryID, job.ID)
		if readErr == nil && current.Status == storage.ScanJobCancelling {
			break
		}
		if errors.Is(readErr, storage.ErrScanJobNotFound) || (readErr == nil &&
			current.Status != storage.ScanJobRunning && current.Status != storage.ScanJobQueued) {
			service.mutex.Lock()
			delete(service.active, job.ID)
			service.mutex.Unlock()
			return false
		}
		slog.Warn("retrying interrupted scan reset", "scan_id", job.ID, "delay", delay, "error", err)
		select {
		case <-ctx.Done():
		case <-time.After(delay):
		}
	}
	service.finishBackground(newTerminalTransition(job, nil, storage.ScanJobCancelled, job.Counters, ""))
	return false
}

// A cold restart can update millions of inventory rows. Keep the old
// one-at-a-time limit without holding the admission or readiness lock.
func (service *Service) resetScan(ctx context.Context, job storage.ScanJob, issues []storage.ScanSourceError, restart restartScan) error {
	select {
	case service.resetSlot <- struct{}{}:
		defer func() { <-service.resetSlot }()
	case <-ctx.Done():
		return ctx.Err()
	}
	if err := restart(ctx, job); err != nil {
		return err
	}
	return service.repository.RecordScanSourceErrors(ctx, job.ID, issues)
}

func (service *Service) run(ctx context.Context, job storage.ScanJob, sources []storage.LibrarySource, sourceErrors []storage.ScanSourceError, restart restartScan) {
	defer service.waiters.Done()
	recovering := restart != nil
	if recovering {
		if !service.resumeScan(ctx, job, sourceErrors, restart) {
			return
		}
		job.Status = storage.ScanJobRunning
	} else {
		if err := service.repository.MarkScanJobRunning(ctx, job.ID); err != nil {
			if ctx.Err() != nil {
				service.finishBackground(newTerminalTransition(job, nil, storage.ScanJobCancelled, storage.ScanCounters{}, ""))
				return
			}
			service.finishBackground(newTerminalTransition(job, nil, storage.ScanJobFailed,
				storage.ScanCounters{}, "The scan could not be started."))
			return
		}
	}
	service.hashing.Add(1)
	defer service.hashing.Add(-1)
	sourceIDs := make([]string, 0, len(sources))
	for _, source := range sources {
		sourceIDs = append(sourceIDs, source.ID)
	}
	run := service.running(job.ID)
	progress := &run.progress
	progress.priority = &run.priority
	progress.interval = scanProgressInterval
	progress.publish = func(counters storage.ScanCounters) error {
		return service.repository.UpdateScanJobProgress(ctx, job.ID, counters)
	}
	var resume storage.ScanResume
	var err error
	if !recovering {
		resume, err = service.prepareCancelledResume(ctx, job)
	}
	if err != nil {
		service.finishBackground(newTerminalTransition(job, nil, storage.ScanJobFailed, storage.ScanCounters{},
			"The scan could not resume its previous inventory."))
		return
	}
	if resume.PriorScanID != "" {
		if err := service.repository.UpdateScanJobPhase(ctx, job.ID, storage.ScanPhaseVerifying); err != nil {
			service.finishBackground(newTerminalTransition(job, nil, storage.ScanJobFailed, storage.ScanCounters{},
				"The scan could not enter content verification."))
			return
		}
		progress.record(func(counters *storage.ScanCounters) {
			counters.ObservedFiles += resume.VerifiedFiles
			counters.UnchangedFiles += resume.VerifiedFiles
		})
		if err := progress.publishSnapshot(); err != nil {
			service.finishBackground(newTerminalTransition(job, nil, storage.ScanJobFailed, progress.snapshot(),
				"The scan could not resume its previous inventory."))
			return
		}
	}
	workContext, stopWork := context.WithCancel(ctx)
	defer stopWork()
	// Start a small prefix immediately. The durable inventory holds the
	// backlog, so even a blocked hasher can't set the pace of the walk.
	ready := make(chan scanTask, max(service.workerCount*2, min(1024, service.discoveryBatchSize)))
	backlog := scanBacklog{direct: make(map[string]bool)}
	tasks := make(chan scanTask, service.workerCount*2)
	results := make(chan scanResult, service.workerCount*2)
	go func() {
		defer close(tasks)
		if err := service.hydrateTasks(workContext, job.LibraryID, ready, tasks); err != nil && !errors.Is(err, context.Canceled) {
			sendResult(workContext, results, scanResult{err: err, fatal: true})
			stopWork()
		}
	}()
	service.startHashWorkers(workContext, job.ID, job.LibraryID, tasks, results, false)
	hashErr := make(chan error, 1)
	go func() {
		hashErr <- service.consumeHashResults(workContext, progress, results)
	}()
	var walkErr error
	if resume.PriorScanID != "" {
		scanIDs := resume.UnverifiedScanIDs
		if len(scanIDs) == 0 {
			scanIDs = []string{resume.PriorScanID}
		}
		run.priority.resume(scanIDs)
		walkErr = service.queueInventory(workContext, job, sources, progress, ready, scanIDs, nil)
	} else {
		walkErr = service.discover(workContext, job, sources, progress, ready, &backlog)
	}
	if walkErr != nil && !errors.Is(walkErr, context.Canceled) {
		stopWork()
	} else if resume.PriorScanID == "" && ctx.Err() == nil {
		progress.mu.Lock()
		progress.walkComplete = true
		progress.mu.Unlock()
		if err := service.repository.UpdateScanJobPhase(ctx, job.ID, storage.ScanPhaseVerifying); err != nil {
			stopWork()
			close(ready)
			<-hashErr
			if ctx.Err() != nil || errors.Is(err, storage.ErrScanJobNotFound) {
				service.finishBackground(newTerminalTransition(job, nil, storage.ScanJobCancelled, progress.snapshot(), ""))
				return
			}
			service.finishBackground(newTerminalTransition(job, nil, storage.ScanJobFailed, progress.snapshot(),
				"The scan could not enter content verification."))
			return
		}
	}
	if walkErr == nil && backlog.deferred {
		walkErr = service.queueInventory(workContext, job, sources, progress, ready, []string{job.ID}, backlog.direct)
		if walkErr != nil {
			stopWork()
		}
	}
	close(ready)
	verificationErr := <-hashErr
	counters := progress.snapshot()
	if ctx.Err() != nil {
		service.finishBackground(newTerminalTransition(job, nil, storage.ScanJobCancelled, counters, ""))
		return
	}
	if counters.FailedFiles > 0 || len(sourceErrors) > 0 || (walkErr != nil && !errors.Is(walkErr, context.Canceled)) ||
		(verificationErr != nil && !errors.Is(verificationErr, context.Canceled)) {
		service.finishBackground(newTerminalTransition(job, nil, storage.ScanJobFailed,
			counters, "One or more locations could not be scanned."))
		return
	}
	if err := service.repository.UpdateScanJobPhase(ctx, job.ID, storage.ScanPhaseReconciling); err != nil {
		if ctx.Err() != nil || errors.Is(err, storage.ErrScanJobNotFound) {
			service.finishBackground(newTerminalTransition(job, nil, storage.ScanJobCancelled, counters, ""))
			return
		}
		service.finishBackground(newTerminalTransition(job, nil, storage.ScanJobFailed, counters,
			"The scan could not reconcile its inventory."))
		return
	}
	// Let shutdown or an operator interrupt a long reconciliation. As with
	// finishBackground, a failed terminal write is retained for retry.
	_ = service.finishWithContext(ctx, newTerminalTransition(job, sourceIDs, storage.ScanJobCompleted, counters, ""))
}

type scanProgress struct {
	priority     *titlePriority
	reads        readMeter
	plannedBytes int64
	walkComplete bool
	mu           sync.Mutex
	counters     storage.ScanCounters
	publish      func(storage.ScanCounters) error
	// interval, when set, publishes at most once per interval. A publication
	// that comes too soon is left pending, and publishPending sends the current
	// counters once the interval allows.
	interval  time.Duration
	now       func() time.Time
	published time.Time
	pending   bool
}

func (progress *scanProgress) record(change func(*storage.ScanCounters)) {
	progress.mu.Lock()
	change(&progress.counters)
	progress.mu.Unlock()
}

// Empty files are often placeholders. Count them as found, but keep them
// out of the verification queue and leave them eligible for the next walk.
func (progress *scanProgress) skipEmpty(sourceID, relativePath string) {
	progress.record(func(c *storage.ScanCounters) {
		c.ObservedFiles++
		c.EmptyFiles.Count++
		if c.EmptyFiles.Count == 1 {
			c.EmptyFiles.SourceID = sourceID
			c.EmptyFiles.FirstRelativePath = relativePath
		}
	})
}

func (progress *scanProgress) publishSnapshot() error {
	if progress.publish == nil {
		return nil
	}
	if progress.interval > 0 {
		now := time.Now
		if progress.now != nil {
			now = progress.now
		}
		current := now()
		progress.mu.Lock()
		due := progress.published.IsZero() || current.Sub(progress.published) >= progress.interval
		if due {
			progress.published = current
		}
		progress.pending = !due
		progress.mu.Unlock()
		if !due {
			return nil
		}
	}
	return progress.publish(progress.snapshot())
}

// publishPending publishes counters that a too-early publication left behind,
// once the interval allows.
func (progress *scanProgress) publishPending() error {
	progress.mu.Lock()
	pending := progress.pending
	progress.mu.Unlock()
	if !pending {
		return nil
	}
	return progress.publishSnapshot()
}

func (progress *scanProgress) snapshot() storage.ScanCounters {
	progress.mu.Lock()
	defer progress.mu.Unlock()
	return progress.counters
}

func (service *Service) prepareCancelledResume(ctx context.Context, job storage.ScanJob) (storage.ScanResume, error) {
	resumer, ok := service.repository.(interface {
		PrepareCancelledScanResume(context.Context, string, string, string) (storage.ScanResume, error)
	})
	if !ok {
		return storage.ScanResume{}, nil
	}
	return resumer.PrepareCancelledScanResume(ctx, job.LibraryID, job.SourceID, job.ID)
}

type scanBacklog struct {
	direct   map[string]bool
	deferred bool
}

func (service *Service) queueInventory(ctx context.Context, job storage.ScanJob, sources []storage.LibrarySource,
	progress *scanProgress, forward chan<- scanTask, priorScanIDs []string, direct map[string]bool) error {
	lister, ok := service.repository.(interface {
		ListUnverifiedScanInventory(context.Context, string, string, int) (storage.ScanInventoryPage, error)
	})
	list := service.repository.ListScanInventoryFiles
	if direct == nil {
		if !ok {
			return errors.New("canceled scan inventory cannot be listed")
		}
		list = lister.ListUnverifiedScanInventory
	}
	sourceByID := make(map[string]storage.LibrarySource, len(sources))
	for _, source := range sources {
		sourceByID[source.ID] = source
	}
	for _, priorScanID := range priorScanIDs {
		afterID := ""
		for {
			page, err := list(ctx, priorScanID, afterID, 1000)
			if err != nil {
				return err
			}
			for _, item := range page.Items {
				afterID = item.ID
				if direct[locationKey(item.SourceID, item.RelativePath)] {
					continue
				}
				source, found := sourceByID[item.SourceID]
				if !found {
					progress.record(func(counters *storage.ScanCounters) { counters.FailedFiles++ })
					continue
				}
				fullPath, err := sourceroot.Path(source.Locator, item.RelativePath)
				var info os.FileInfo
				if err == nil {
					info, err = os.Stat(fullPath)
				}
				if err != nil || !info.Mode().IsRegular() || info.Size() != item.Size || !info.ModTime().Equal(item.ModifiedAt) {
					progress.record(func(counters *storage.ScanCounters) { counters.FailedFiles++ })
					progress.priority.finish(locationKey(item.SourceID, item.RelativePath), true)
					continue
				}
				// A cancelled scan from before empty-file skipping may have queued one.
				if info.Size() == 0 {
					progress.skipEmpty(source.ID, item.RelativePath)
					continue
				}
				task := scanTask{source: source, fullPath: fullPath, relativePath: item.RelativePath, info: info, alreadyObserved: direct != nil}
				select {
				case forward <- task:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			if !page.HasMore {
				break
			}
		}
	}
	return nil
}

func (service *Service) discover(ctx context.Context, job storage.ScanJob, sources []storage.LibrarySource,
	progress *scanProgress, forward chan<- scanTask, backlog *scanBacklog) error {
	workContext, stopWork := context.WithCancel(ctx)
	defer stopWork()
	walkAhead := service.walkAhead
	if walkAhead < 0 {
		walkAhead = 0
	}
	batchSize := service.discoveryBatchSize
	if batchSize < 1 {
		batchSize = defaultDiscoveryBatchSize
	}
	discovered := make(chan scanTask, walkAhead)
	walkErrors := make(chan error, len(sources))
	var walkers sync.WaitGroup
	walkSemaphore := make(chan struct{}, min(service.workerCount, 4))
	for _, source := range sources {
		walkers.Add(1)
		go func(source storage.LibrarySource) {
			defer walkers.Done()
			select {
			case walkSemaphore <- struct{}{}:
				defer func() { <-walkSemaphore }()
			case <-workContext.Done():
				return
			}
			if err := walkSource(workContext, source, discovered); err != nil && !errors.Is(err, context.Canceled) {
				walkErrors <- err
			}
		}(source)
	}
	go func() {
		walkers.Wait()
		close(discovered)
		close(walkErrors)
	}()
	batch := make([]storage.DiscoveredFile, 0, batchSize)
	queued := make([]scanTask, 0, batchSize)
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		// Look up stored state first, so an unchanged file is recorded as
		// present instead of having its inventory row rewritten.
		if err := service.lookupExisting(workContext, job.LibraryID, queued); err != nil {
			return err
		}
		for index := range queued {
			if service.recordIsCurrent(queued[index]) {
				queued[index].recordCurrent = true
				batch[index].Unchanged = true
			}
		}
		if err := service.repository.CommitDiscoveredFiles(workContext, batch); err != nil {
			return err
		}
		// Current, cataloged files already have durable presence. Avoid
		// queueing these behind large reads just to discard their results.
		var skipped, planned int64
		pending := queued[:0]
		for _, task := range queued {
			if task.recordCurrent && (task.existingTimedAction != nil || task.existing.Cataloged) {
				skipped++
				continue
			}
			if !service.canSkipHash(task) {
				planned += task.info.Size()
			}
			task.alreadyObserved = true
			pending = append(pending, task)
		}
		progress.record(func(counters *storage.ScanCounters) {
			counters.ObservedFiles += int64(len(batch))
			counters.UnchangedFiles += skipped
			progress.plannedBytes += planned
		})
		if err := progress.publishSnapshot(); err != nil {
			return err
		}
		for _, task := range pending {
			// Presence-only rows are deliberately not stamped with this scan ID.
			if !task.recordCurrent {
				if len(backlog.direct) >= cap(forward) {
					backlog.deferred = true
					continue
				}
				backlog.direct[locationKey(task.source.ID, task.relativePath)] = true
			}
			select {
			case forward <- task:
			case <-workContext.Done():
				return workContext.Err()
			}
		}
		clear(queued)
		batch = batch[:0]
		queued = queued[:0]
		return nil
	}
	for task := range discovered {
		release, waitErr := service.processingControl.Wait(workContext, processing.Gate, nil)
		if waitErr != nil {
			stopWork()
			walkers.Wait()
			return waitErr
		}
		release()
		if task.info.Size() == 0 {
			progress.skipEmpty(task.source.ID, task.relativePath)
			if err := progress.publishSnapshot(); err != nil {
				stopWork()
				walkers.Wait()
				return err
			}
			continue
		}
		if service.beforeNextFile != nil {
			service.beforeNextFile()
		}
		batch = append(batch, storage.DiscoveredFile{ScanID: job.ID, LibraryID: job.LibraryID,
			SourceID: task.source.ID, RelativePath: task.relativePath, Size: task.info.Size(),
			ModifiedAt: task.info.ModTime().UTC(), ObservedAt: time.Now().UTC()})
		queued = append(queued, task)
		if len(batch) >= batchSize {
			if err := flush(); err != nil {
				stopWork()
				walkers.Wait()
				return err
			}
		}
	}
	if err := flush(); err != nil {
		stopWork()
		walkers.Wait()
		return err
	}
	var terminalError error
	for err := range walkErrors {
		progress.record(func(counters *storage.ScanCounters) { counters.FailedFiles++ })
		terminalError = err
	}
	if terminalError != nil {
		if err := progress.publishSnapshot(); err != nil {
			return err
		}
	}
	return terminalError
}

func (service *Service) consumeHashResults(ctx context.Context, progress *scanProgress, results <-chan scanResult) error {
	batch := make([]storage.ObservedFile, 0, service.batchSize)
	flush := func() error {
		if len(batch) == 0 {
			return progress.publishPending()
		}
		if err := service.repository.CommitObservedFiles(ctx, batch); err != nil {
			return err
		}
		if progress.priority != nil {
			for _, file := range batch {
				progress.priority.finish(locationKey(file.SourceID, file.RelativePath), false)
			}
		}
		batch = batch[:0]
		if service.inspections != nil {
			service.inspections.Notify()
		}
		return progress.publishSnapshot()
	}
	var terminalError error
	checkpoint := time.NewTicker(service.checkpointInterval)
	defer checkpoint.Stop()
	checkpointC := checkpoint.C
	for results != nil {
		select {
		case result, open := <-results:
			if !open {
				results = nil
				continue
			}
			if result.err != nil {
				progress.record(func(counters *storage.ScanCounters) { counters.FailedFiles++ })
				if terminalError == nil || result.fatal {
					terminalError = result.err
				}
				continue
			}
			progress.record(func(counters *storage.ScanCounters) {
				if result.observed {
					counters.ObservedFiles++
				}
				if result.unchanged {
					counters.UnchangedFiles++
				} else {
					counters.HashedFiles++
					if result.newFile {
						counters.NewFiles++
					}
					if result.changedFile {
						counters.ChangedFiles++
					}
					counters.BytesHashed += result.file.Size
				}
			})
			if result.skipCommit {
				continue
			}
			batch = append(batch, *result.file)
			if result.priority || len(batch) >= service.batchSize {
				if err := flush(); err != nil {
					terminalError = err
					checkpoint.Stop()
					checkpointC = nil
				}
			}
		case <-checkpointC:
			progress.reads.sample(time.Now())
			if err := flush(); err != nil {
				terminalError = err
				checkpoint.Stop()
				checkpointC = nil
			}
		}
	}
	if err := flush(); err != nil {
		terminalError = err
	}
	return terminalError
}

func (service *Service) verify(ctx context.Context, job storage.ScanJob, sources []storage.LibrarySource, counters *storage.ScanCounters) error {
	sourceByID := make(map[string]storage.LibrarySource, len(sources))
	for _, source := range sources {
		sourceByID[source.ID] = source
	}
	discovered := make(chan scanTask, service.workerCount*2)
	tasks := make(chan scanTask, service.workerCount*2)
	results := make(chan scanResult, service.workerCount*2)
	workContext, stopWork := context.WithCancel(ctx)
	defer stopWork()
	go func() {
		defer close(discovered)
		afterID := ""
		for {
			page, err := service.repository.ListScanInventoryFiles(workContext, job.ID, afterID, 1000)
			if err != nil {
				sendResult(workContext, results, scanResult{err: err, fatal: true})
				return
			}
			for _, item := range page.Items {
				afterID = item.ID
				source, found := sourceByID[item.SourceID]
				if !found {
					sendResult(workContext, results, scanResult{err: errors.New("scan inventory source is unavailable")})
					continue
				}
				fullPath, err := sourceroot.Path(source.Locator, item.RelativePath)
				var info os.FileInfo
				if err == nil {
					info, err = os.Stat(fullPath)
				}
				if err != nil || !info.Mode().IsRegular() {
					if err == nil {
						err = errors.New("discovered media is no longer a regular file")
					}
					sendResult(workContext, results, scanResult{err: err})
					continue
				}
				task := scanTask{source: source, fullPath: fullPath, relativePath: item.RelativePath,
					info: info, alreadyObserved: true}
				select {
				case discovered <- task:
				case <-workContext.Done():
					return
				}
			}
			if !page.HasMore {
				return
			}
		}
	}()
	go func() {
		defer close(tasks)
		if err := service.hydrateTasks(workContext, job.LibraryID, discovered, tasks); err != nil && !errors.Is(err, context.Canceled) {
			sendResult(workContext, results, scanResult{err: err, fatal: true})
			stopWork()
		}
	}()
	service.startHashWorkers(workContext, job.ID, job.LibraryID, tasks, results, false)
	batch := make([]storage.ObservedFile, 0, service.batchSize)
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		if err := service.repository.CommitObservedFiles(workContext, batch); err != nil {
			return err
		}
		batch = batch[:0]
		if service.inspections != nil {
			service.inspections.Notify()
		}
		return service.repository.UpdateScanJobProgress(workContext, job.ID, *counters)
	}
	var terminalError error
	checkpoint := time.NewTicker(service.checkpointInterval)
	defer checkpoint.Stop()
	checkpointC := checkpoint.C
	for results != nil {
		select {
		case result, open := <-results:
			if !open {
				results = nil
				continue
			}
			if result.observed {
				counters.ObservedFiles++
			}
			if result.err != nil {
				counters.FailedFiles++
				if terminalError == nil || result.fatal {
					terminalError = result.err
				}
				continue
			}
			if result.unchanged {
				counters.UnchangedFiles++
			} else {
				counters.HashedFiles++
				if result.newFile {
					counters.NewFiles++
				}
				if result.changedFile {
					counters.ChangedFiles++
				}
				counters.BytesHashed += result.file.Size
			}
			if result.skipCommit {
				continue
			}
			batch = append(batch, *result.file)
			if len(batch) >= service.batchSize {
				if err := flush(); err != nil {
					terminalError = err
					stopWork()
					checkpoint.Stop()
					checkpointC = nil
				}
			}
		case <-checkpointC:
			if err := flush(); err != nil {
				terminalError = err
				stopWork()
				checkpoint.Stop()
				checkpointC = nil
			}
		}
	}
	if err := flush(); err != nil {
		terminalError = err
	}
	return terminalError
}

// startHashWorkers verifies tasks into results. A targeted path scan (RunPath)
// refreshes managed catalog fields and records no scan presence.
func (service *Service) startHashWorkers(ctx context.Context, scanID, libraryID string,
	tasks <-chan scanTask, results chan<- scanResult, targeted bool) {
	var reads *atomic.Int64
	var priority *titlePriority
	var wake <-chan struct{}
	count := service.workerCount
	cephOnly := false
	if run := service.running(scanID); !targeted && run != nil {
		run.progress.reads.sample(time.Now())
		reads = &run.progress.reads.bytes
		priority = &run.priority
		wake = priority.wake
		// On Ceph-only scans, avoid queueing extra open files behind the
		// descriptor gate. Pick the next title when a reader actually frees up.
		cephOnly = priority.cephOnly(sourceroot.IsCephPath)
		if cephOnly {
			count = min(count, maxCephReaders)
		}
	}
	var workers sync.WaitGroup
	for range count {
		workers.Add(1)
		go func() {
			defer workers.Done()
			var ordinary *scanTask
			for {
				if ordinary == nil {
					select {
					case <-ctx.Done():
						return
					case <-wake:
					case task, open := <-tasks:
						if !open {
							return
						}
						ordinary = &task
					}
				}
				gate, err := service.processingControl.Wait(ctx, processing.Gate, nil)
				if err != nil {
					return
				}
				gate()
				if ordinary != nil && service.canSkipHash(*ordinary) {
					if priority == nil || !priority.consumePromoted(*ordinary) {
						service.sendUnchangedWithoutHash(ctx, scanID, libraryID, *ordinary, results, targeted)
					}
					ordinary = nil
					continue
				}
				var release func()
				if cephOnly {
					release, err = service.readGate.pace.acquire(ctx, service.processingControl)
				} else {
					release, err = service.processingControl.Wait(ctx, processing.Hashing, nil)
				}
				if err != nil {
					return
				}
				var title storage.ProvisionalTitle
				if priority != nil {
					var ok bool
					title, ok = priority.next(ordinary)
					if !ok {
						release()
						ordinary = nil
						continue
					}
				}
				var task scanTask
				if title.ID != "" {
					// A regular hash may have committed between Play and admission.
					current, lookupErr := service.repository.(titleStore).ProvisionalTitle(ctx, libraryID, title.ID)
					if lookupErr != nil || current.Status != "queued" || current.ScanID != title.ScanID {
						consumed := priority.abandon(title)
						release()
						// If another worker already consumed the ordinary turn, losing a
						// promoted read must not silently reconcile an incomplete scan.
						if consumed && lookupErr != nil {
							sendResult(ctx, results, scanResult{err: lookupErr})
						}
						continue
					}
					task, err = priority.task(current)
					if err != nil {
						priority.finish(locationKey(title.SourceID, title.RelativePath), true)
						release()
						sendResult(ctx, results, scanResult{err: err})
						continue
					}
				} else {
					task = *ordinary
					ordinary = nil
				}
				task.readBytes = reads
				task.cephAdmitted = cephOnly
				if priority != nil {
					key := locationKey(task.source.ID, task.relativePath)
					task.viewerWaiting = func() bool { return priority.waitingForHash(key) }
				}
				file, err := service.hashFile(ctx, scanID, libraryID, task)
				release()
				if file != nil {
					file.RefreshManaged = targeted
				}
				var requested bool
				if priority != nil {
					key := locationKey(task.source.ID, task.relativePath)
					if err != nil {
						priority.finish(key, true)
					} else {
						requested = priority.flushImmediately(key)
					}
				}
				newFile := task.existing == nil && task.existingTimedAction == nil
				changedFile := task.existing != nil && (task.existing.Size != task.info.Size() || !task.existing.ModifiedAt.Equal(task.info.ModTime())) ||
					task.existingTimedAction != nil && (task.existingTimedAction.Size != task.info.Size() || !task.existingTimedAction.ModifiedAt.Equal(task.info.ModTime()))
				if !sendResult(ctx, results, scanResult{priority: requested, file: file, err: err, observed: !task.alreadyObserved, newFile: newFile, changedFile: changedFile}) {
					return
				}
			}
		}()
	}
	go func() {
		workers.Wait()
		close(results)
	}()
}

// sendUnchangedWithoutHash records a file whose size, modification time and
// current fingerprints match its existing location, without hashing it. It
// reports whether the task was handled this way.
//
// When the stored rows are already current, nothing is rewritten: a library
// scan has recorded the file as present during discovery, and a targeted path
// scan records no presence. Such a file is committed only to reconcile the
// catalog, and not at all when the catalog needs nothing.
func (service *Service) sendUnchangedWithoutHash(ctx context.Context, scanID, libraryID string, task scanTask,
	results chan<- scanResult, targeted bool) bool {
	if timedActionCanSkipHash(task.existingTimedAction, task.info) {
		_, axis, _ := timedactions.AxisForSidecar(task.relativePath)
		now := time.Now().UTC()
		file := &storage.ObservedFile{ScanID: scanID, LocationID: task.existingTimedAction.ID,
			LibraryID: libraryID, SourceID: task.source.ID, RelativePath: task.relativePath,
			BlobID: task.existingTimedAction.BlobID, Size: task.info.Size(), ModifiedAt: task.info.ModTime().UTC(),
			ObservedAt: now, TimedAction: &storage.ObservedTimedAction{Axis: string(axis)}}
		current := task.existingTimedAction.ScanRecordCurrent && (task.recordCurrent || targeted)
		sendResult(ctx, results, scanResult{file: file, observed: !task.alreadyObserved, unchanged: true,
			skipCommit: current})
		return true
	}
	if mediaCanSkipHash(task.existing, task.info, service.compatibilityMD5) {
		now := time.Now().UTC()
		current := task.existing.ScanRecordCurrent && (task.recordCurrent || targeted)
		file := &storage.ObservedFile{
			ScanID: scanID, LocationID: task.existing.ID, LibraryID: libraryID, SourceID: task.source.ID,
			RelativePath: task.relativePath, BlobID: task.existing.BlobID, Size: task.info.Size(),
			ModifiedAt: task.info.ModTime().UTC(), ObservedAt: now,
			ReconcileCatalog: targeted || !task.existing.Cataloged,
			RefreshManaged:   targeted,
			LocationCurrent:  current,
		}
		sendResult(ctx, results, scanResult{file: file, observed: !task.alreadyObserved, unchanged: true,
			skipCommit: current && !file.ReconcileCatalog})
		return true
	}
	return false
}

func (service *Service) canSkipHash(task scanTask) bool {
	return timedActionCanSkipHash(task.existingTimedAction, task.info) || mediaCanSkipHash(task.existing, task.info, service.compatibilityMD5)
}

func timedActionCanSkipHash(existing *storage.TimedActionLocation, info fs.FileInfo) bool {
	return existing != nil && existing.Size == info.Size() && existing.ModifiedAt.Equal(info.ModTime()) &&
		existing.SummaryVersion == timedactions.SummaryVersion
}

func mediaCanSkipHash(existing *storage.FileLocation, info fs.FileInfo, requireMD5 bool) bool {
	return existing != nil && existing.Size == info.Size() && existing.ModifiedAt.Equal(info.ModTime()) &&
		existing.CheapFingerprintsCurrent && (!requireMD5 || existing.MD5FingerprintCurrent)
}

func newTerminalTransition(job storage.ScanJob, sourceIDs []string, status storage.ScanJobStatus, counters storage.ScanCounters, message string) terminalTransition {
	return terminalTransition{scanID: job.ID, libraryID: job.LibraryID,
		sourceIDs: append([]string(nil), sourceIDs...), status: status, counters: counters, message: message}
}

func (service *Service) finishBackground(transition terminalTransition) {
	if service.suspending.Load() && transition.status != storage.ScanJobCompleted {
		return
	}
	if err := service.finish(transition); err != nil {
		// finish retains the failed transition for retry and for Close to report.
		return
	}
}

func (service *Service) finish(transition terminalTransition) error {
	return service.finishWithContext(context.Background(), transition)
}

func (service *Service) finishWithContext(parent context.Context, transition terminalTransition) error {
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		if transition.status == storage.ScanJobCompleted {
			ctx, cancel := context.WithTimeout(parent, scanReconciliationTimeout)
			_, err = service.repository.CompleteScanJob(ctx, transition.scanID, transition.libraryID,
				transition.sourceIDs, transition.counters)
			cancel()
			if err != nil && parent.Err() != nil && service.suspending.Load() {
				// The transaction rolled back. Recovery resumes the running scan.
				return nil
			}
			if errors.Is(err, storage.ErrScanCancellationRequested) || (err != nil && parent.Err() != nil) {
				transition.status = storage.ScanJobCancelled
				transition.sourceIDs = nil
				transition.message = ""
			}
		}
		if transition.status != storage.ScanJobCompleted {
			// A cancellation must be durable even though the scan was stopped.
			ctx, cancel := context.WithTimeout(context.Background(), scanStatusTimeout)
			err = service.repository.FinishScanJob(ctx, transition.scanID, transition.status,
				transition.counters, transition.message)
			cancel()
		}
		if err == nil {
			if (transition.counters.HashedFiles > 0 || transition.counters.UnchangedFiles > 0) && service.inspections != nil {
				service.inspections.Notify()
			}
			service.mutex.Lock()
			delete(service.active, transition.scanID)
			delete(service.terminalFailures, transition.scanID)
			service.mutex.Unlock()
			return nil
		}
	}
	transition.err = err
	service.mutex.Lock()
	service.terminalFailures[transition.scanID] = transition
	service.mutex.Unlock()
	return err
}

func (service *Service) hydrateTasks(ctx context.Context, libraryID string, discovered <-chan scanTask, tasks chan<- scanTask) error {
	batch := make([]scanTask, 0, service.batchSize)
	send := func(task scanTask) error {
		select {
		case tasks <- task:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		if err := service.lookupExisting(ctx, libraryID, batch); err != nil {
			return err
		}
		for _, task := range batch {
			if err := send(task); err != nil {
				return err
			}
		}
		batch = batch[:0]
		return nil
	}
	for task := range discovered {
		if task.hydrated {
			if err := send(task); err != nil {
				return err
			}
			continue
		}
		batch = append(batch, task)
		if len(batch) == service.batchSize {
			if err := flush(); err != nil {
				return err
			}
		}
	}
	return flush()
}

// lookupExisting attaches each task's stored location, in lookup batches of at
// most batchSize, and marks the tasks hydrated.
func (service *Service) lookupExisting(ctx context.Context, libraryID string, batch []scanTask) error {
	size := service.batchSize
	if size < 1 {
		size = defaultBatchSize
	}
	for start := 0; start < len(batch); start += size {
		if err := service.lookupExistingBatch(ctx, libraryID, batch[start:min(start+size, len(batch))]); err != nil {
			return err
		}
	}
	return nil
}

func (service *Service) lookupExistingBatch(ctx context.Context, libraryID string, batch []scanTask) error {
	lookups := make([]storage.FileLocationLookup, 0, len(batch))
	timedLookups := make([]storage.FileLocationLookup, 0, len(batch))
	for _, task := range batch {
		lookup := storage.FileLocationLookup{
			SourceID: task.source.ID, RelativePath: task.relativePath,
		}
		if timedactions.IsSidecarPath(task.relativePath) {
			timedLookups = append(timedLookups, lookup)
		} else {
			lookups = append(lookups, lookup)
		}
	}
	locations := []storage.FileLocation{}
	if len(lookups) > 0 {
		var err error
		locations, err = service.repository.FindFileLocations(ctx, libraryID, lookups)
		if err != nil {
			return err
		}
	}
	known := make(map[string]storage.FileLocation, len(locations))
	for _, location := range locations {
		known[locationKey(location.SourceID, location.RelativePath)] = location
	}
	knownTimed := make(map[string]storage.TimedActionLocation, len(timedLookups))
	if len(timedLookups) > 0 {
		if repository, ok := service.repository.(interface {
			FindTimedActionLocations(context.Context, string, []storage.FileLocationLookup) ([]storage.TimedActionLocation, error)
		}); ok {
			locations, err := repository.FindTimedActionLocations(ctx, libraryID, timedLookups)
			if err != nil {
				return err
			}
			for _, location := range locations {
				knownTimed[locationKey(location.SourceID, location.RelativePath)] = location
			}
		}
	}
	for index := range batch {
		key := locationKey(batch[index].source.ID, batch[index].relativePath)
		batch[index].existing, batch[index].existingTimedAction = nil, nil
		if existing, found := knownTimed[key]; found {
			batch[index].existingTimedAction = &existing
		} else if existing, found := known[key]; found {
			batch[index].existing = &existing
		}
		batch[index].hydrated = true
	}
	return nil
}

// recordIsCurrent reports a file that passes the unchanged fast path and whose
// stored location and inventory rows already match it, so observing it would
// rewrite nothing but timestamps and the scan stamp.
func (service *Service) recordIsCurrent(task scanTask) bool {
	if task.existingTimedAction != nil {
		return timedActionCanSkipHash(task.existingTimedAction, task.info) && task.existingTimedAction.ScanRecordCurrent
	}
	return mediaCanSkipHash(task.existing, task.info, service.compatibilityMD5) && task.existing.ScanRecordCurrent
}

func walkSource(ctx context.Context, source storage.LibrarySource, tasks chan<- scanTask) error {
	root, err := sourceroot.Resolve(source.Locator)
	if err != nil {
		return err
	}
	return filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() && entry.Name() == ".velvet-trash" {
			return filepath.SkipDir
		}
		if entry.IsDir() || (!isMediaPath(path) && !timedactions.IsSidecarPath(path)) {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		relativePath, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		normalizedPath := filepath.ToSlash(relativePath)
		select {
		case tasks <- scanTask{source: source, fullPath: path, relativePath: normalizedPath, info: info}:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
}

// fileHashStarted, when set, runs once a scan has opened and checked a file and
// before it reads a byte of it.
var fileHashStarted atomic.Pointer[func(ctx context.Context, path string)]

// HoldFileHashForTest runs hook, until the test ends, each time a scan has
// opened a file and is about to hash it, with the scan's context and the
// file's path. A hook that blocks holds that hash in flight with the file open,
// so a test can act while a scan is certainly reading. Production code never
// calls it.
func HoldFileHashForTest(t interface{ Cleanup(func()) }, hook func(ctx context.Context, path string)) {
	previous := fileHashStarted.Swap(&hook)
	t.Cleanup(func() { fileHashStarted.Store(previous) })
}

func hashTask(ctx context.Context, scanID, libraryID string, task scanTask) (*storage.ObservedFile, error) {
	return hashTaskWithOptions(ctx, scanID, libraryID, task, true)
}

func hashTaskWithOptions(ctx context.Context, scanID, libraryID string, task scanTask,
	compatibilityMD5 bool) (*storage.ObservedFile, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	root, err := confinedfile.OpenRoot(task.source.Locator)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	file, info, err := confinedfile.OpenRegular(root, filepath.FromSlash(task.relativePath))
	if err != nil {
		return nil, err
	}
	defer file.Close()
	if !os.SameFile(task.info, info) || info.Size() != task.info.Size() || !info.ModTime().Equal(task.info.ModTime()) {
		return nil, errors.New("media file changed since discovery")
	}
	if hook := fileHashStarted.Load(); hook != nil {
		(*hook)(ctx, task.fullPath)
	}
	_, timedAxis, isTimedAction := timedactions.AxisForSidecar(task.relativePath)
	var snapshotDigest string
	sha256Value := ""
	cheap := fingerprint.CheapResult{}
	var input io.ReadSeeker = file
	if task.readBytes != nil {
		input = meteredReader{file, task.readBytes}
	}
	if isTimedAction {
		digest := sha256.New()
		read, hashErr := io.Copy(digest, &contextReader{ctx: ctx, reader: input})
		if hashErr != nil {
			return nil, hashErr
		}
		if read != task.info.Size() {
			return nil, errors.New("media file size changed while it was being hashed")
		}
		sha256Value = hex.EncodeToString(digest.Sum(nil))
	} else {
		reader := gatedHashReader{ReadSeeker: input, ctx: ctx, gate: task.readGate}
		if task.readGate != nil && sourceroot.IsCephFile(file) {
			// Mixed roots and targeted scans can only identify Ceph on the open descriptor.
			if !task.cephAdmitted {
				free, err := task.readGate.pace.acquire(ctx, nil)
				if err != nil {
					return nil, err
				}
				defer free()
			}
			reader.ceph = &cephHashWindow{
				size: info.Size(), advise: sourceroot.ScanReadAhead(file), viewerWaiting: task.viewerWaiting,
			}
			if info.Size() >= largeCephFile {
				reader.ceph.pace = &task.readGate.pace
				finish := reader.ceph.pace.startLarge()
				defer finish()
			}
		}
		source, finishSnapshot := task.snapshotReader(reader, info)
		if finishSnapshot != nil {
			defer func() { finishSnapshot(snapshotDigest) }()
		}
		cheap, err = fingerprint.ComputeCheap(ctx, source, task.info.Size(), compatibilityMD5)
		if err != nil {
			return nil, err
		}
		sha256Value = cheap.SHA256
	}
	finalInfo, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if finalInfo.Size() != task.info.Size() || !finalInfo.ModTime().Equal(task.info.ModTime()) {
		return nil, errors.New("media file changed while it was being hashed")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	snapshotDigest = sha256Value
	now := time.Now().UTC()
	locationID := ""
	if task.existing != nil {
		locationID = task.existing.ID
	}
	observed := &storage.ObservedFile{
		ScanID: scanID, LocationID: locationID, LibraryID: libraryID, SourceID: task.source.ID,
		RelativePath: task.relativePath,
		SHA256:       sha256Value, Size: task.info.Size(),
		ModifiedAt: task.info.ModTime().UTC(), ObservedAt: now,
	}
	if !isTimedAction {
		observed.Fingerprints = []storage.MediaFingerprintInput{
			{Algorithm: storage.FingerprintOSHash, AlgorithmVersion: storage.FingerprintOSHashVersion, Value: cheap.OSHash},
		}
		if compatibilityMD5 {
			observed.Fingerprints = append(observed.Fingerprints, storage.MediaFingerprintInput{
				Algorithm: storage.FingerprintMD5, AlgorithmVersion: storage.FingerprintMD5Version, Value: cheap.MD5})
		}
	}
	if isTimedAction {
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			return nil, fmt.Errorf("rewind timed-action sidecar: %w", err)
		}
		parsed, parseErr := timedactions.Parse(&contextReader{ctx: ctx, reader: file},
			timedactions.Limits{MaxBytes: maxTimedActionBytes, MaxActions: maxTimedActionActions}, 0)
		timed := &storage.ObservedTimedAction{Axis: string(timedAxis), ParseStatus: string(timedactions.StatusInvalid),
			DiagnosticCode: timedactions.DiagnosticCode(parseErr), ParserVersion: timedactions.ParserVersion,
			NormalizedActionsJSON: "[]", SummaryVersion: timedactions.SummaryVersion, HeatmapJSON: "[]"}
		if parseErr == nil {
			actions, marshalErr := timedactions.CanonicalJSON(parsed)
			if marshalErr != nil {
				return nil, fmt.Errorf("encode normalized timed actions: %w", marshalErr)
			}
			timed.DetectedVersion = parsed.Version
			timed.ParseStatus = string(parsed.Status)
			timed.ActionCount = int64(parsed.ActionCount)
			timed.FirstAtMS = parsed.FirstAtMS
			timed.LastAtMS = parsed.LastAtMS
			timed.PositionMin = int64(parsed.MinPosition)
			timed.PositionMax = int64(parsed.MaxPosition)
			timed.NormalizedActionsJSON = string(actions)
			heatmap, marshalErr := json.Marshal(parsed.Summary.Heatmap)
			if marshalErr != nil {
				return nil, fmt.Errorf("encode timed-action heatmap: %w", marshalErr)
			}
			timed.SummaryVersion = parsed.Summary.Version
			timed.HeatmapJSON = string(heatmap)
			timed.AverageSpeed = parsed.Summary.AverageSpeed
			timed.PeakSpeed = parsed.Summary.PeakSpeed
			timed.ActiveDurationMS = parsed.Summary.ActiveDurationMS
		}
		observed.TimedAction = timed
		observed.SkipInspection = true
		return observed, nil
	}
	if strings.EqualFold(filepath.Ext(task.relativePath), ".zip") {
		observed.SkipInspection = true
		observed.ArchiveMembers, err = inspectArchiveImages(ctx, file, finalInfo.Size())
		if err != nil {
			return nil, err
		}
	}
	return observed, nil
}

func inspectArchiveImages(ctx context.Context, file io.ReaderAt, size int64) ([]storage.ObservedArchiveMember, error) {
	archive, err := zip.NewReader(file, size)
	if err != nil {
		return nil, fmt.Errorf("open image archive: %w", err)
	}
	members := make([]storage.ObservedArchiveMember, 0)
	seenNames := make(map[string]struct{})
	var total int64
	for _, entry := range archive.File {
		if entry.FileInfo().IsDir() || !isImageArchivePath(entry.Name) {
			continue
		}
		name := filepath.ToSlash(filepath.Clean(entry.Name))
		if name == "." || strings.HasPrefix(name, "../") || filepath.IsAbs(name) {
			return nil, errors.New("image archive contains an unsafe member path")
		}
		if _, duplicate := seenNames[name]; duplicate {
			return nil, errors.New("image archive contains duplicate normalized member paths")
		}
		seenNames[name] = struct{}{}
		if len(members) >= maxArchiveImageMembers || entry.UncompressedSize64 > maxArchiveMemberBytes {
			return nil, errors.New("image archive exceeds the supported bounds")
		}
		total += int64(entry.UncompressedSize64)
		if total > maxArchiveImagesBytes {
			return nil, errors.New("image archive exceeds the supported bounds")
		}
		reader, err := entry.Open()
		if err != nil {
			return nil, fmt.Errorf("open image archive member: %w", err)
		}
		digest := sha256.New()
		size, copyErr := io.Copy(digest, &contextReader{ctx: ctx, reader: io.LimitReader(reader, maxArchiveMemberBytes+1)})
		closeErr := reader.Close()
		if copyErr != nil {
			return nil, fmt.Errorf("hash image archive member: %w", copyErr)
		}
		if closeErr != nil {
			return nil, fmt.Errorf("close image archive member: %w", closeErr)
		}
		if size != int64(entry.UncompressedSize64) || size > maxArchiveMemberBytes {
			return nil, errors.New("image archive member size changed or exceeds the supported bounds")
		}
		members = append(members, storage.ObservedArchiveMember{RelativePath: name,
			SHA256: hex.EncodeToString(digest.Sum(nil)), Size: size, Position: int64(len(members))})
	}
	if len(members) == 0 {
		return nil, errors.New("image archive does not contain supported images")
	}
	return members, nil
}

func isImageArchivePath(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".jpg", ".jpeg", ".png", ".webp", ".gif", ".avif", ".heic", ".heif", ".bmp", ".tif", ".tiff":
		return true
	default:
		return false
	}
}

func locationKey(sourceID, relativePath string) string {
	return sourceID + "\x00" + relativePath
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (reader *contextReader) Read(buffer []byte) (int, error) {
	if err := reader.ctx.Err(); err != nil {
		return 0, err
	}
	return reader.reader.Read(buffer)
}

func sendResult(ctx context.Context, results chan<- scanResult, result scanResult) bool {
	select {
	case results <- result:
		return true
	case <-ctx.Done():
		return false
	}
}

func isMediaPath(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".mp4", ".mkv", ".webm", ".mov", ".m4v", ".avi", ".wmv", ".flv", ".mpg", ".mpeg", ".ts", ".m2ts", ".mts", ".vob", ".3gp", ".ogv", ".asf", ".divx", ".rm", ".rmvb":
		return true
	case ".jpg", ".jpeg", ".png", ".webp", ".gif", ".avif", ".heic", ".heif", ".bmp", ".tif", ".tiff":
		return true
	case ".zip":
		return true
	default:
		return false
	}
}

// SetProcessingController shares the background budget with media and metadata jobs.
func (service *Service) SetProcessingController(control *processing.Controller) {
	service.processingControl = control
}
