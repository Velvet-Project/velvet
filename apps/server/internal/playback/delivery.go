package playback

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Velvet-Project/velvet-server/internal/sourceroot"
	"io"
	"log/slog"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	serverconfig "github.com/Velvet-Project/velvet-server/internal/config"
	"github.com/Velvet-Project/velvet-server/internal/generatedassets"
	"github.com/Velvet-Project/velvet-server/internal/hardwarestall"
	"github.com/Velvet-Project/velvet-server/internal/hwgraph"
	"github.com/Velvet-Project/velvet-server/internal/mediaexec"
	"github.com/Velvet-Project/velvet-server/internal/remotedevice"
	"github.com/Velvet-Project/velvet-server/internal/remotetranscode"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/timedactions"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

const (
	defaultPlaybackConcurrency   = 2
	defaultPlaybackTimeout       = 45 * time.Minute
	defaultPlaybackQueueCapacity = 1000
	playbackCleanupInterval      = 2 * time.Minute
	playbackCleanupCallTimeout   = 30 * time.Second
	// downloadPackagingTimeout bounds a device download's conversion, which
	// may take longer than a viewer's.
	downloadPackagingTimeout = 2 * time.Hour
)

var hlsMapURI = regexp.MustCompile(`URI="([^"]+)"`)

type DeliveryRepository interface {
	ClaimPlaybackSession(context.Context, string) (storage.PlaybackSessionWork, error)
	CompletePlaybackSession(context.Context, string, []storage.CreatePlaybackResourceParams) ([]storage.PlaybackResource, error)
	FailPlaybackSession(context.Context, string) error
	ResetPlaybackSession(context.Context, string) error
	RecoverPlaybackSessions(context.Context, string, int) ([]string, error)
	ListRetiredPlaybackPackages(context.Context, time.Time) ([]string, error)
	ListExpiredPlaybackSessions(context.Context) ([]string, error)
	DeleteExpiredPlaybackSession(context.Context, string) error
}

type timedActionDeliveryRepository interface {
	ListRenditionTimedActions(context.Context, string, string) ([]storage.TimedActionTrack, error)
	ResolveTimedActionContent(context.Context, string, string, string) (storage.TimedActionContent, error)
}

type DeliveryConfig struct {
	// PausedIdle ends an on-demand run paused ahead of its viewers after this
	// long without a request from any of them (defaultPausedIdle when zero).
	PausedIdle                                           time.Duration
	FFmpegPath, FFprobePath, PersistentRoot, RuntimeRoot string
	Concurrency                                          int
	Timeout                                              time.Duration
	CapabilityResults                                    CapabilityResultRecorder
	// CopySlots bounds interactive stream copies. Zero keeps the caller's concurrency.
	CopySlots int
	// Startup receives per-session pipeline and first-publication marks.
	Startup *StartupTracker
	// HardwareStall is the process's stall breaker, shared with generated
	// assets: a hardware run that stalls trips it, and while it is open
	// delivery transcodes in software (see hardware_stall.go).
	HardwareStall *hardwarestall.Breaker
	// FirstOutputDeadline bounds a hardware run before its first segment;
	// zero is config.DefaultPlaybackFirstOutputDeadline.
	FirstOutputDeadline time.Duration
	// QuickSyncEarlyRetry allows a frame-less local GPU decode to give way to CPU decode.
	QuickSyncEarlyRetry bool
	// StallWindow bounds a hardware run without a new segment while a viewer
	// waits at its live edge; zero is config.DefaultPlaybackStallWindow.
	StallWindow time.Duration
	// Demand tells which viewers wait at the live edge. Without it a
	// published hardware run is never counted as stalled.
	Demand *DemandTracker
	// SoftwareVRMaxWidth, SoftwarePreset and SoftwareThreads shape a
	// software transcode so it keeps up (see software_frame.go); zero values
	// are config.DefaultPlaybackSoftwareVRMaxWidth,
	// config.DefaultPlaybackSoftwarePreset and every CPU the server may use.
	SoftwareVRMaxWidth int
	SoftwarePreset     string
	SoftwareThreads    int
	// Streaming, when set, counts every running encode as a stream, so
	// background work that backs off for viewers (the pHash backfill) also
	// backs off while a viewer waits for its package.
	Streaming *StreamingMonitor
	// GraphBuild is what this host's FFmpeg offers, so a hardware transcode
	// whose GPU scaler is missing scales on the CPU (hwgraph); nil is an
	// unknown build, every scaler assumed and the probe trusted to say.
	GraphBuild func() hwgraph.Build
	// EncodeMode is the encoder mode (hwgraph.EncodeModes) the capability
	// probe proved for a hardware executor's device; nil, or "" from it, is
	// the encoder's defaults.
	EncodeMode func(executor, device string) string
	// VOD lists an eligible transcode's whole duration up front and encodes
	// segments on demand (vod.go).
	VOD bool
	// CPUDecodeReady reports whether a device passed its CPU-decode GPU-encode
	// probe; nil means never.
	CPUDecodeReady func(executor, selector string) bool
	// HEVCClass reports the HEVC size class each device proved for each playback graph.
	HEVCClass func(executor, selector string, operation hwgraph.Operation) hwgraph.HEVCClass
	// HEVCHDRClass reports each local device's Main10 HDR class per playback graph, none while its Main10 failed.
	HEVCHDRClass func(executor, selector string, operation hwgraph.Operation) hwgraph.HEVCClass
	// Main10Failed is told the device key of a hardware Main10 encode that stalled or failed its check.
	Main10Failed func(device string)
	// Remote, when set, runs playback transcodes targeted at a remote worker
	// (or software video transcodes when remote software encoding is enabled).
	Remote RemoteRunner
	// AACEncoder is the AAC encoder of a local conversion's audio, as
	// mediaexec.ResolveAACEncoder settled it at startup; anything but
	// libfdk_aac, the zero value included, is aac. A remote worker's run
	// always uses aac.
	AACEncoder string
}

type CapabilityResultRecorder interface {
	RecordGeneratedAssetCapabilityResult(string, bool)
}

type DeliveryService struct {
	repository DeliveryRepository
	config     DeliveryConfig
	ctx        context.Context
	cancel     context.CancelFunc
	queue      chan string
	cleanupNow chan struct{} // Recover asks for a cleanup before the next tick.
	// removeFiles replaces os.RemoveAll for evicted and expired packages in tests; nil otherwise.
	removeFiles func(string) error
	pruning     sync.Mutex
	waiters     sync.WaitGroup
	mu          sync.Mutex
	closed      bool
	active      map[string]context.CancelFunc
	flights     map[string]*packageFlight
	encoders    chan struct{}
	remuxers    chan struct{}
	// Interactive sessions waiting for a video encoder, excluding remuxes.
	encoderQueue    encoderQueue
	encoderWaiters  atomic.Int32
	encoderHandoffs atomic.Int32
	encoderStarts   atomic.Int32
	warmSources     sourceWarmups
	queuedHint      atomic.Bool
	// paths is each file's working fallback per device (workingPaths).
	paths     *workingPaths
	pathsOnce sync.Once
	// downloadEncoders bounds the encoder slots device downloads may hold,
	// so viewers always keep one.
	downloadEncoders chan struct{}
	subscribers      chan struct{}
	closeErr         error
	// startCommand starts a playback FFmpeg; nil is hardwarestall.Start.
	// Tests replace it to stand for a process that never exits.
	startCommand func(*exec.Cmd) (*hardwarestall.Command, error)
	// vodSessions maps a viewer's session ID to its on-demand runner.
	vodSessions sync.Map
	// cachedSessions maps a viewer's session ID to its cached package's
	// publication (cached_publish.go).
	cachedSessions sync.Map
	// keyframes are copied sources' keyframe indexes (keyframe_index.go).
	keyframes     keyframeCache
	resumeIndexes resumeIndexCache
	// printedErrors are the stages whose FFmpeg printed an error, whatever its exit code.
	printedErrors sync.Map
	// masterWatches are master requests waiting for a first publication.
	masterWatches masterWatches
}

func NewDeliveryService(repository DeliveryRepository, config DeliveryConfig) (*DeliveryService, error) {
	if repository == nil || strings.TrimSpace(config.FFmpegPath) == "" ||
		strings.TrimSpace(config.PersistentRoot) == "" {
		return nil, errors.New("playback delivery configuration is incomplete")
	}
	if config.RuntimeRoot == "" {
		config.RuntimeRoot = os.TempDir()
	}
	if err := os.MkdirAll(config.RuntimeRoot, 0o750); err != nil {
		return nil, fmt.Errorf("create playback runtime root: %w", err)
	}
	if config.FFprobePath == "" {
		config.FFprobePath = "ffprobe"
	}
	if config.Concurrency == 0 {
		config.Concurrency = defaultPlaybackConcurrency
	}
	if config.Timeout == 0 {
		config.Timeout = defaultPlaybackTimeout
	}
	if config.Concurrency < 1 || config.Concurrency > 8 || config.Timeout < time.Minute || config.Timeout > 2*time.Hour {
		return nil, errors.New("playback delivery bounds are invalid")
	}
	copySlots := config.CopySlots
	if copySlots != 0 && !serverconfig.ValidPlaybackCopySlots(copySlots) {
		return nil, errors.New("playback copy slot limit is invalid")
	}
	if copySlots == 0 {
		copySlots = config.Concurrency
	}
	ctx, cancel := context.WithCancel(context.Background())
	service := &DeliveryService{repository: repository, config: config, ctx: ctx, cancel: cancel,
		queue: make(chan string, defaultPlaybackQueueCapacity), cleanupNow: make(chan struct{}, 1),
		active:  map[string]context.CancelFunc{},
		flights: map[string]*packageFlight{}, encoders: make(chan struct{}, config.Concurrency),
		remuxers:         make(chan struct{}, copySlots),
		downloadEncoders: make(chan struct{}, max(1, config.Concurrency/2)),
		subscribers:      make(chan struct{}, defaultPlaybackQueueCapacity)}
	service.resumeIndexes.root = filepath.Join(config.PersistentRoot, "playback-indexes", "v1")
	for range config.Concurrency {
		service.waiters.Add(1)
		go service.worker()
	}
	service.waiters.Add(1)
	go service.cleanupExpired()
	return service, nil
}

func (service *DeliveryService) Start(ctx context.Context, sessionID string) error {
	if strings.TrimSpace(sessionID) == "" {
		return storage.ErrPlaybackSessionInvalid
	}
	service.mu.Lock()
	defer service.mu.Unlock()
	if service.closed {
		return ErrDeliveryUnavailable
	}
	if _, exists := service.active[sessionID]; exists {
		return nil
	}
	if len(service.active) >= defaultPlaybackQueueCapacity {
		return ErrDeliveryUnavailable
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
	}
	select {
	case service.queue <- sessionID:
		service.active[sessionID] = nil
		return nil
	default:
		return ErrDeliveryUnavailable
	}
}

func (service *DeliveryService) Close() error {
	service.mu.Lock()
	if service.closed {
		service.mu.Unlock()
		return nil
	}
	service.closed = true
	service.cancel()
	service.mu.Unlock()
	service.waiters.Wait()
	service.mu.Lock()
	defer service.mu.Unlock()
	return service.closeErr
}

func (service *DeliveryService) Recover(ctx context.Context) error {
	// No request needs the expired packages gone, and there can be many.
	select {
	case service.cleanupNow <- struct{}{}:
	default:
	}
	after := ""
	for {
		ids, err := service.repository.RecoverPlaybackSessions(ctx, after, 500)
		if err != nil {
			return fmt.Errorf("recover playback sessions: %w", err)
		}
		for _, id := range ids {
			if err := service.enqueueRecovery(ctx, id); err != nil {
				return fmt.Errorf("restart playback session: %w", err)
			}
			after = id
		}
		if len(ids) < 500 {
			break
		}
	}
	return nil
}

func (service *DeliveryService) enqueueRecovery(ctx context.Context, sessionID string) error {
	service.mu.Lock()
	if service.closed {
		service.mu.Unlock()
		return ErrDeliveryUnavailable
	}
	if _, exists := service.active[sessionID]; exists {
		service.mu.Unlock()
		return nil
	}
	service.active[sessionID] = nil
	service.mu.Unlock()
	select {
	case service.queue <- sessionID:
		return nil
	case <-ctx.Done():
		service.mu.Lock()
		delete(service.active, sessionID)
		service.mu.Unlock()
		return ctx.Err()
	}
}

func (service *DeliveryService) Cancel(sessionID string) {
	service.mu.Lock()
	cancel := service.active[sessionID]
	service.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// Interactive stream copies need disk bandwidth but no video encoder.
// Bound them independently so a conversion can also start while a copy is playing.
func (service *DeliveryService) packagingPool(session storage.PlaybackSession, plan transcode.Plan) chan struct{} {
	if session.Purpose != storage.PlaybackPurposeDownload && plan.Video.Action == transcode.ActionCopy &&
		(plan.Audio.Action == transcode.ActionCopy || plan.Audio.Action == transcode.ActionOmit) &&
		plan.Subtitle.Action != transcode.ActionTranscode && !plan.ToneMapHDR {
		return service.remuxers
	}
	return service.encoders
}

func (service *DeliveryService) worker() {
	defer service.waiters.Done()
	for {
		select {
		case <-service.ctx.Done():
			return
		default:
		}
		select {
		case sessionID := <-service.queue:
			// Subscribers wait independently of the bounded encoder slots. Otherwise
			// a second viewer could queue behind the entire first movie's encode.
			select {
			case service.subscribers <- struct{}{}:
			case <-service.ctx.Done():
				return
			}
			service.waiters.Add(1)
			go func() {
				defer service.waiters.Done()
				defer func() { <-service.subscribers }()
				service.run(sessionID)
			}()
		case <-service.ctx.Done():
			return
		}
	}
}

func (service *DeliveryService) run(sessionID string) {
	// Last: master waiters read the session as its delivery left it.
	defer service.notifyMaster(sessionID)
	defer service.endCachedPublication(sessionID)
	defer func() {
		service.mu.Lock()
		delete(service.active, sessionID)
		service.mu.Unlock()
	}()
	// packageSession sets the deadline once it knows the session's purpose.
	ctx, cancel := context.WithCancel(service.ctx)
	defer cancel()
	service.mu.Lock()
	if _, active := service.active[sessionID]; active {
		service.active[sessionID] = cancel
	}
	service.mu.Unlock()
	if err := service.packageSession(ctx, sessionID); err != nil {
		failureCtx, failureCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer failureCancel()
		if errors.Is(err, context.Canceled) {
			if service.ctx.Err() == nil {
				return
			}
			if resetErr := service.repository.ResetPlaybackSession(failureCtx, sessionID); resetErr != nil {
				service.recordCloseError(fmt.Errorf("reset interrupted playback session: %w", resetErr))
			}
			return
		}
		slog.Warn("playback packaging failed", "session", sessionID, "error", err,
			"restart_required", errors.Is(err, ErrRestartRequired), "busy", errors.Is(err, ErrEncoderSlotsBusy),
			"timed_out", errors.Is(err, context.DeadlineExceeded))
		if failureErr := service.failSession(failureCtx, sessionID, err); failureErr != nil &&
			!errors.Is(failureErr, storage.ErrPlaybackSessionInvalid) &&
			!errors.Is(failureErr, storage.ErrPlaybackSessionNotFound) {
			service.recordCloseError(fmt.Errorf("persist failed playback session: %w", failureErr))
		}
	}
}

// restartRecorder is the store that can end a session with a client-visible
// failure code.
type restartRecorder interface {
	FailPlaybackSessionWithCode(context.Context, string, string) error
}

// failSession ends a session whose packaging failed. One the client must
// replace (ErrRestartRequired) keeps RestartRequiredCode, so its manifest
// and resources answer 409 playback_restart_required.
func (service *DeliveryService) failSession(ctx context.Context, sessionID string, cause error) error {
	if recorder, ok := service.repository.(restartRecorder); ok && errors.Is(cause, ErrRestartRequired) {
		return recorder.FailPlaybackSessionWithCode(ctx, sessionID, RestartRequiredCode)
	}
	if recorder, ok := service.repository.(restartRecorder); ok && errors.Is(cause, ErrEncoderSlotsBusy) {
		return recorder.FailPlaybackSessionWithCode(ctx, sessionID, BusyCode)
	}
	return service.repository.FailPlaybackSession(ctx, sessionID)
}

func (service *DeliveryService) cleanupExpired() {
	defer service.waiters.Done()
	ticker := time.NewTicker(playbackCleanupInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
		case <-service.cleanupNow:
		case <-service.ctx.Done():
			return
		}
		if err := service.removeExpired(service.ctx); err != nil && !errors.Is(err, context.Canceled) {
			slog.Warn("expired playback packages could not be removed; trying again", "error", err)
			service.recordCloseError(err)
		}
	}
}

func (service *DeliveryService) recordCloseError(err error) {
	service.mu.Lock()
	defer service.mu.Unlock()
	service.closeErr = errors.Join(service.closeErr, err)
}

// removeExpired goes on until nothing expired is left, however long that takes: after a pause there can be thousands
// of packages. Only a database call that does not come back is given up.
func (service *DeliveryService) removeExpired(ctx context.Context) error {
	// Let revoked encoders wind down before unlinking their private output.
	// Shared cache entries and other viewers' hard links have their own lifetimes.
	callCtx, cancel := context.WithTimeout(ctx, playbackCleanupCallTimeout)
	retired, err := service.repository.ListRetiredPlaybackPackages(callCtx, time.Now().Add(-time.Minute))
	cancel()
	if err != nil {
		return err
	}
	for _, id := range retired {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !filepath.IsLocal(id) || filepath.Base(id) != id || id == "." {
			return fmt.Errorf("invalid playback package id")
		}
		if err := os.RemoveAll(filepath.Join(service.config.PersistentRoot, "playback", id)); err != nil {
			return fmt.Errorf("remove retired playback package: %w", err)
		}
	}

	sweepPlaybackStages(service.config.RuntimeRoot, time.Now().Add(-time.Minute))
	service.prunePackageCache()
	// Files that cannot be deleted keep their session, and the others go on. A page that begins like the last one
	// says that nothing more can be done now: the next round tries again.
	first, failed := "", 0
	var failure error
	for {
		callCtx, cancel := context.WithTimeout(ctx, playbackCleanupCallTimeout)
		expired, err := service.repository.ListExpiredPlaybackSessions(callCtx) // A page at a time.
		cancel()
		if err != nil {
			return fmt.Errorf("purge expired playback sessions: %w", err)
		}
		if len(expired) == 0 || expired[0] == first {
			if failure != nil {
				return fmt.Errorf("remove %d expired playback packages: %w", failed, failure)
			}
			if len(expired) > 0 {
				return errors.New("expired playback sessions stay after their deletion")
			}
			return nil
		}
		first, failed, failure = expired[0], 0, nil
		for _, id := range expired {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := service.removePackage(filepath.Join(service.config.PersistentRoot, "playback", id)); err != nil {
				failed++
				failure = err
				continue
			}
			callCtx, cancel := context.WithTimeout(ctx, playbackCleanupCallTimeout)
			err := service.repository.DeleteExpiredPlaybackSession(callCtx, id)
			cancel()
			if err != nil {
				return fmt.Errorf("delete expired playback session: %w", err)
			}
		}
	}
}

func (service *DeliveryService) packageSession(ctx context.Context, sessionID string) error {
	// A lease its plan took on a cached package ends with the session's
	// delivery, however that ends (claim, staging, lock, a joined flight).
	defer releaseSessionLeases(sessionID)
	if err := generatedassets.CheckMediaSpace(service.config.PersistentRoot); err != nil {
		return err
	}

	started := time.Now()
	claimCtx, cancelClaim := context.WithTimeout(ctx, service.config.Timeout)
	work, err := service.repository.ClaimPlaybackSession(claimCtx, sessionID)
	cancelClaim()
	if err != nil {
		return fmt.Errorf("claim playback session: %w", err)
	}
	ctx, cancel := context.WithDeadline(ctx, started.Add(service.packagingTimeout(work.Session)))
	defer cancel()
	if _, progressive := service.repository.(progressiveDeliveryRepository); progressive {
		return service.followPackage(ctx, work)
	}
	return service.packageWork(ctx, work, nil)
}

// packagingTimeout bounds one session's packaging.
func (service *DeliveryService) packagingTimeout(session storage.PlaybackSession) time.Duration {
	if session.Purpose == storage.PlaybackPurposeDownload {
		return max(service.config.Timeout, downloadPackagingTimeout)
	}
	return service.config.Timeout
}

// Software routing happens later. If it could go to a worker, let the
// actual local FFmpeg invocation signal pressure instead.
func (service *DeliveryService) localViewerStart(session storage.PlaybackSession, plan transcode.Plan) bool {
	if session.Purpose == storage.PlaybackPurposeDownload {
		return false
	}
	if copiesVideo(plan) {
		return true
	}
	_, _, remote := remotedevice.Split(session.ExecutorDevice)
	return plan.Video.Action == transcode.ActionTranscode && !remote &&
		(session.Executor != "software" || service.config.Remote == nil)
}

func (service *DeliveryService) packageWork(ctx context.Context, work storage.PlaybackSessionWork, flight *packageFlight) error {
	sessionID := work.Session.ID
	stageRoot, err := os.MkdirTemp(service.config.RuntimeRoot, stagePrefix)
	if err != nil {
		return fmt.Errorf("create playback staging directory: %w", err)
	}
	lock, err := lockStage(stageRoot)
	if err != nil {
		_ = os.Remove(stageRoot)
		// Filesystems without advisory locks can still play, but their
		// scratch directories must stay outside the automatic sweep.
		stageRoot, err = os.MkdirTemp(service.config.RuntimeRoot, "velvet-playback-")
		if err != nil {
			return fmt.Errorf("create unlocked playback staging directory: %w", err)
		}
	} else {
		defer lock.Close()
	}
	defer os.RemoveAll(stageRoot)
	defer forgetStage(stageRoot)
	defer service.printedErrors.Delete(stageRoot)
	var key string
	if flight == nil {
		key = playbackPackageKey(work)
	} else {
		key = flight.packageKey
	}
	if key != "" {
		unlock, err := lockPackage(ctx, filepath.Join(service.config.PersistentRoot, "playback-packages", key), sessionID)
		if err != nil {
			return err
		}
		defer unlock()
	}
	publisher := newPackagePublisher(service, work, stageRoot)
	if publisher != nil {
		publisher.broadcast = flight
	}
	cachedRoot := service.cachedPackageRoot(key)
	cached := cachedRoot != ""
	if cached && publisher != nil {
		publisher.raw = cachedRoot
		publisher.cached = true
		publisher.checksums = cachedChecksums(cachedRoot)
	} else if cached {
		cached = service.loadCachedPackage(ctx, key, stageRoot)
	}
	var packageErr error
	softwareFallback, toneMapped := false, false
	if cached {
		service.config.Startup.PipelineStarted(sessionID, "cached")
		if flight != nil {
			flight.markStarted()
		}
	} else {
		// The encoder slot is held for the encode only. It is released before
		// the package is cached: a software fallback caches under the
		// software key, whose lock a software session may hold while it waits
		// for this very slot (lock order: package lock, then slot).
		releaseSlot := func() {}
		if work.Session.Purpose == storage.PlaybackPurposeDownload && service.downloadEncoders != nil {
			// A viewer that joins promotes the encode past the download queue.
			select {
			case service.downloadEncoders <- struct{}{}:
				var once sync.Once
				releaseDownload := func() { once.Do(func() { <-service.downloadEncoders }) }
				defer releaseDownload()
				releaseSlot = releaseDownload
			case <-flight.promotedSignal():
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		// A streaming session waits a bounded time, so a viewer is told the
		// server is busy instead of waiting on a session that never starts.
		plan := playbackStreamPlan(work.Session)
		slot := newEncoderSlot(service.packagingPool(work.Session, plan), sessionID, work.Session.Purpose != storage.PlaybackPurposeDownload)
		if slot.pool == service.encoders {
			slot.queue = &service.encoderQueue
			slot.waiters = &service.encoderWaiters
			slot.handoffs = &service.encoderHandoffs
			slot.starts = &service.encoderStarts
		}
		var warmed <-chan os.FileInfo
		step := service.transcodeStep(plan, work.Session.Executor, SessionImmersive(work.Session))
		if slot.bounded {
			service.warmSources.prioritize(work.Session.OwnerSubjectDigest, work.Session.BlobID)
		}
		// A queued transcode can overlap its first source read with its wait.
		if publisher != nil && flight != nil && slot.bounded &&
			service.config.VOD && plan.Video.Action == transcode.ActionTranscode {
			if slot.pool != nil && slot.queue != nil && len(slot.pool) == cap(slot.pool) {
				service.config.Streaming.prioritizeStartup()
				warmed = service.warmQueuedStart(ctx, work, step)
			}
		}
		beforeSlot := time.Now()
		if err := slot.acquire(ctx); err != nil {
			releaseSlot()
			return err
		}
		service.config.Startup.detail(sessionID, "slot_wait_ms", time.Since(beforeSlot).Milliseconds())
		service.config.Startup.detail(sessionID, "executor", work.Session.Executor)
		service.config.Startup.detail(sessionID, "output_width", plan.ExpectedWidth)
		service.config.Startup.detail(sessionID, "output_height", plan.ExpectedHeight)
		releaseDownload := releaseSlot
		releaseSlot = func() { slot.release(); releaseDownload() }
		defer releaseSlot()
		if publisher != nil {
			publisher.slot = slot
		}
		if flight != nil {
			flight.markStarted()
		}
		defer service.config.Streaming.Begin()()
		pipelineMode := "copy"
		if plan.Video.Action == transcode.ActionTranscode {
			pipelineMode = "transcode"
		}
		service.config.Startup.PipelineStarted(sessionID, pipelineMode)
		// A runner wakes its waiters when this delivery ends, however it ends.
		defer func() {
			if publisher != nil && publisher.vod != nil {
				publisher.vod.close()
			}
		}()
		localStart := publisher != nil && service.localViewerStart(work.Session, plan)
		for _, location := range work.Locations {
			publisher.resetUnpublished()
			if err := clearPlaybackStage(stageRoot); err != nil {
				return err
			}
			var monitor *StreamingMonitor
			if localStart {
				monitor = service.config.Streaming
			}
			finishLookup := monitor.beginSourceLookup(ctx)
			beforeSource := time.Now()
			input, sourceInfo, err := lookupPlaybackInput(location, service.config.Startup, sessionID)
			finishLookup()
			service.config.Startup.detail(sessionID, "source_resolve_ms", time.Since(beforeSource).Milliseconds())
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil {
				packageErr = err
				continue
			}
			if publisher != nil {
				publisher.input = input
				publisher.sourceInfo = sourceInfo
				// Direct and remux sessions usually have no VOD runner. Give
				// copied video the same active opening hint before probing it.
				if localStart && copiesVideo(plan) {
					service.hintCopyStart(ctx, input, sourceInfo, work)
				}
				if publisher.vod != nil {
					publisher.vod.close()
				}
				publisher.vod = nil
				if flight != nil {
					if plan, ok := service.vodPlanFor(ctx, work.Session, input); ok {
						var openingHint chan struct{}
						if plan.parts == nil {
							service.config.Startup.detail(sessionID, "grid_ms", step)
							startMS := work.Session.StartPositionMS
							hinted, info := time.Now(), publisher.sourceInfo
							if !queuedHintMatches(warmed, info) {
								openingHint = make(chan struct{})
								go func() {
									defer close(openingHint)
									sourceroot.HintCephPlayback(ctx, input, info, false, func(f *os.File) {
										prefix := coldPrefix(info.Size(), work.Session.Bitrate, startMS)
										service.hintPlaybackStart(ctx, f, info, func() int64 { return startMS }, step, prefix, sessionID, work.SourceSHA256, hinted, work.SourceSHA256 != "")
									})
								}()
							}
						}
						publisher.vod = newVODRunner(stageRoot, work.Session, plan, service.config.Demand)
						publisher.vod.sourceDigest = work.SourceSHA256
						publisher.vod.openingHint = openingHint
						publisher.vod.waiters = slot.waiters
						publisher.vod.slot = slot
						publisher.vod.queuedStarts = slot.starts
						publisher.vod.idle = service.config.PausedIdle
						if publisher.vod.idle <= 0 {
							publisher.vod.idle = defaultPausedIdle
						}
					}
				}
			}
			packaged, fellBack, err := service.packageFFmpeg(ctx, input, stageRoot, work.Session, publisher)
			softwareFallback = fellBack
			if packaged.StreamPlanJSON != work.Session.StreamPlanJSON &&
				packaged.StreamPlanJSON != softwareFallbackSession(work.Session).StreamPlanJSON {
				// A tone map in place of Main10 on the GPU is a one-off package that no key describes; it stays.
				toneMapped, work.Session = true, toneMapSession(work.Session)
			}
			// A late software fallback or a tone map packaged another plan, which the package is validated against.
			if publisher != nil && publisher.vod != nil {
				// An on-demand package covers the title from 0.
				packaged.StartPositionMS = 0
			}
			if err != nil {
				if publisher != nil && publisher.started {
					return err
				}
				packageErr = err
				continue
			}
			err = service.validateHLSPackage(ctx, stageRoot, packaged, 0)
			if publisher != nil && errors.Is(err, errHLSPackageShort) {
				err = service.validateLongerSound(ctx, input, stageRoot, packaged, err)
			}
			if err != nil {
				if publisher != nil && publisher.started {
					return err
				}
				packageErr = err
				continue
			}
			// Progressive delivery extracted captions before publication. Never rewrite
			// those bytes: published immutable resources may share their inode.
			if publisher == nil {
				if err := service.extractCaption(ctx, input, stageRoot, work.Session); err != nil {
					packageErr = err
					continue
				}
			}
			if work.SourceSHA256 != "" {
				digest, digestErr := fileSHA256(ctx, input)
				if digestErr != nil || digest != work.SourceSHA256 {
					packageErr = errors.New("playback source changed while packaging")
					if publisher != nil && publisher.started {
						return packageErr
					}
					continue
				}
			}
			packageErr = nil
			break
		}
		if packageErr != nil {
			return fmt.Errorf("package playback replicas: %w", packageErr)
		}
		releaseSlot()
		var known map[string]string
		if publisher != nil {
			known = publisher.checksums
		}
		// An on-demand package from a later start covers the title from 0,
		// which its start's key does not describe: it is not cached.
		cacheKey := key
		if toneMapped || publisher != nil && publisher.vod != nil && work.Session.StartPositionMS > 0 {
			cacheKey = ""
		}
		if err := service.cacheProducedPackage(ctx, work, cacheKey, softwareFallback, stageRoot, known); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			slog.Warn("completed HLS package could not be cached", "error", err)
		}
	}
	if publisher != nil {
		return publisher.publish(ctx, true)
	}
	stageChapters(stageRoot, service.sessionChapters(ctx, work.Session))
	resources, err := rewritePlaybackSnapshot(ctx, sessionID, stageRoot, expectedBandwidth(work.Session),
		make(map[string]namedPlaybackResource), cachedChecksums(cachedRoot), nil, playbackStreamPlan(work.Session).ExpectedDurationMS,
		work.Session.StartPositionMS)
	if err != nil {
		return err
	}
	timedResources, err := service.materializeTimedActionResources(ctx, stageRoot, work.Session)
	if err != nil {
		return err
	}
	resources = append(resources, timedResources...)
	storageRoot, err := publishPlaybackPackage(ctx, service.config.PersistentRoot, sessionID, stageRoot)
	if err != nil {
		return err
	}
	for index := range resources {
		resources[index].StorageKey = filepath.ToSlash(filepath.Join("playback", sessionID,
			filepath.Base(resources[index].StorageKey)))
	}
	if _, err := service.repository.CompletePlaybackSession(ctx, sessionID, resources); err != nil {
		_ = os.RemoveAll(storageRoot)
		return fmt.Errorf("publish playback session catalog: %w", err)
	}
	service.config.Startup.FirstSegmentPublished(sessionID)
	service.notifyMaster(sessionID)
	return nil
}

func (service *DeliveryService) materializeTimedActionResources(ctx context.Context, root string,
	session storage.PlaybackSession) ([]storage.CreatePlaybackResourceParams, error) {
	repository, ok := service.repository.(timedActionDeliveryRepository)
	if !ok {
		return []storage.CreatePlaybackResourceParams{}, nil
	}
	tracks, err := repository.ListRenditionTimedActions(ctx, session.LibraryID, session.RenditionID)
	if err != nil {
		return nil, fmt.Errorf("list playback timed actions: %w", err)
	}
	resources := make([]storage.CreatePlaybackResourceParams, 0, len(tracks))
	for sequence, track := range tracks {
		if !track.Enabled || track.ParseStatus != "playable" {
			continue
		}
		content, err := repository.ResolveTimedActionContent(ctx, session.LibraryID, session.RenditionID, track.AssetID)
		if err != nil {
			return nil, fmt.Errorf("resolve playback timed action: %w", err)
		}
		input, err := secureTimedActionInput(content.SourceRoot, content.RelativePath)
		if err != nil {
			return nil, err
		}
		sourceDigest, err := fileSHA256(ctx, input)
		if err != nil || sourceDigest != track.ChecksumSHA256 {
			return nil, errors.New("timed-action source bytes did not match the catalog")
		}
		resourceID, err := opaquePlaybackID()
		if err != nil {
			return nil, err
		}
		storageKey := resourceID + ".funscript"
		destination := filepath.Join(root, storageKey)
		durationMS := playbackStreamPlan(session).ExpectedDurationMS
		if err := normalizeTimedActionFile(ctx, input, destination, durationMS); err != nil {
			return nil, fmt.Errorf("stage timed-action resource: %w", err)
		}
		info, err := os.Stat(destination)
		if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 {
			return nil, errors.New("staged timed-action resource is invalid")
		}
		digest, err := fileSHA256(ctx, destination)
		if err != nil {
			return nil, fmt.Errorf("hash timed-action playback resource: %w", err)
		}
		metadata, err := json.Marshal(map[string]any{"assetId": track.AssetID, "axis": track.Axis,
			"variant": track.Variant, "label": track.Label, "isDefault": track.IsDefault,
			"bindingOffsetMs": track.BindingOffsetMS, "parserVersion": track.ParserVersion,
			"detectedVersion": track.DetectedVersion})
		if err != nil {
			return nil, fmt.Errorf("encode timed-action resource metadata: %w", err)
		}
		resources = append(resources, storage.CreatePlaybackResourceParams{ID: resourceID, Kind: "timed_action",
			SequenceNumber: sequence, StorageKey: storageKey, ContentType: "application/prs.funscript+json",
			SizeBytes: info.Size(), ChecksumSHA256: digest, MetadataJSON: string(metadata)})
	}
	return resources, nil
}

func normalizeTimedActionFile(ctx context.Context, source, destination string, durationMS int64) error {
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	parsed, err := timedactions.Parse(&contextReader{ctx: ctx, reader: input},
		timedactions.Limits{MaxBytes: 8 << 20, MaxActions: 200_000}, durationMS)
	if err != nil {
		return fmt.Errorf("validate timed-action playback timeline: %w", err)
	}
	payload, err := timedactions.CanonicalJSON(parsed)
	if err != nil {
		return fmt.Errorf("encode timed-action playback resource: %w", err)
	}
	output, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o640)
	if err != nil {
		return err
	}
	if _, err = output.Write(payload); err == nil {
		err = output.Sync()
	}
	if closeErr := output.Close(); err == nil {
		err = closeErr
	}
	return err
}

func secureTimedActionInput(sourceRoot, relativePath string) (string, error) {
	return securePlaybackInput(storage.PlaybackLocation{SourceRoot: sourceRoot, RelativePath: relativePath})
}

func copyBoundedFile(ctx context.Context, source, destination string, maximum int64) error {
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	info, err := input.Stat()
	if err != nil || info.Size() <= 0 || info.Size() > maximum {
		return errors.New("source exceeds its supported bounds")
	}
	output, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o640)
	if err != nil {
		return err
	}
	written, copyErr := io.Copy(output, &contextReader{ctx: ctx, reader: io.LimitReader(input, maximum+1)})
	closeErr := output.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	if written != info.Size() || written > maximum {
		return errors.New("source changed or exceeded its supported bounds")
	}
	return nil
}

func (service *DeliveryService) extractCaption(ctx context.Context, input, outputRoot string,
	session storage.PlaybackSession) error {
	plan := playbackStreamPlan(session)
	// A saved plan can predate the planner's bitmap guard. Older sessions
	// without a recorded codec still get a best-effort extraction.
	if plan.Subtitle.Action == transcode.ActionOmit ||
		(plan.Subtitle.SourceCodec != "" && !transcode.CanExtractWebVTT(plan.Subtitle.SourceCodec)) {
		return nil
	}
	captionPath := filepath.Join(outputRoot, "captions.vtt")
	codec := "webvtt"
	if plan.Subtitle.Action == transcode.ActionCopy && plan.Subtitle.SourceCodec == "webvtt" {
		codec = "copy"
	}
	command := mediaexec.FFmpeg(ctx, service.config.FFmpegPath, "-hide_banner", "-loglevel", "error", "-nostdin",
		"-y", "-i", input, "-map", "0:s:0", "-c:s", codec, captionPath)
	err := command.Run()
	if err == nil {
		info, statErr := os.Stat(captionPath)
		if statErr == nil && info.Mode().IsRegular() && info.Size() > 0 && info.Size() <= 16<<20 {
			return nil
		}
		if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
			return fmt.Errorf("inspect selected caption track: %w", statErr)
		}
	}
	// A partial file must never reach a progressive snapshot or the cache.
	if removeErr := os.Remove(captionPath); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
		return fmt.Errorf("discard incomplete caption track: %w", removeErr)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		return fmt.Errorf("start caption extraction: %w", err)
	}
	// Retrying the same optional track on another GPU or in software cannot
	// repair it. Continue packaging video and audio without this track.
	slog.Warn("optional caption extraction failed; continuing without captions")
	return nil
}

func clearPlaybackStage(root string) error {
	entries, err := os.ReadDir(root)
	if err != nil {
		return fmt.Errorf("list playback staging directory: %w", err)
	}
	for _, entry := range entries {
		if err := os.RemoveAll(filepath.Join(root, entry.Name())); err != nil {
			return fmt.Errorf("reset playback staging directory: %w", err)
		}
	}
	return nil
}

// hardwareTranscode reports whether session converts its video on a GPU.
func hardwareTranscode(session storage.PlaybackSession) bool {
	return playbackStreamPlan(session).Video.Action == transcode.ActionTranscode && session.Executor != "" &&
		session.Executor != "software"
}

// hardwareRefused reports whether session's GPU must not start an encode of
// it now: its device is paused, or its file went on the GPU quarantine list
// after the session chose the GPU.
func (service *DeliveryService) hardwareRefused(session storage.PlaybackSession) bool {
	return service.config.HardwareStall.Open(hardwarestall.DeviceKey(session.Executor, session.ExecutorDevice)) ||
		service.config.HardwareStall.FileExcluded(session.BlobID)
}

// acquireDecodeSlot takes session's device slot for its source's decode
// class (hardwarestall.DecodeSlots) for its hardware run.
// Playback never waits behind generated work: generated decodes holding the
// slot are stopped (software redoes them) and only their exit is waited for,
// at most twice hardwarestall.KillGrace. It fails with
// hardwarestall.ErrDecodeSlotBusy when other playback holds every slot. A
// decode no class bounds on its device holds nothing.
func (service *DeliveryService) acquireDecodeSlot(ctx context.Context, session storage.PlaybackSession) (func(), error) {
	device, class := decodeKey(session)
	return service.config.HardwareStall.DecodeSlots().AcquireInteractive(ctx, device, class, 2*hardwarestall.KillGrace)
}

// invokeFFmpeg packages session into outputRoot. softwareFallback reports
// that a hardware session was packaged in software instead (its device was
// paused, or its run failed before publishing anything), so the package
// belongs to the software executor.
func (service *DeliveryService) invokeFFmpeg(ctx context.Context, input, outputRoot string,
	session storage.PlaybackSession, publishers ...*packagePublisher) (softwareFallback bool, err error) {
	_, softwareFallback, err = service.packageFFmpeg(ctx, input, outputRoot, session, publishers...)
	return softwareFallback, err
}

// packageFFmpeg is invokeFFmpeg returning the session packaged; a Main10 run failing unpublished tone-maps on its GPU.
func (service *DeliveryService) packageFFmpeg(ctx context.Context, input, outputRoot string,
	session storage.PlaybackSession, publishers ...*packagePublisher) (storage.PlaybackSession, bool, error) {
	fellBack, err := service.runFFmpeg(ctx, input, outputRoot, session, publishers...)
	if errors.Is(err, errToneMapInstead) {
		if err := clearPlaybackStage(outputRoot); err != nil {
			return session, false, err
		}
		var publisher *packagePublisher
		if len(publishers) > 0 {
			publisher = publishers[0]
		}
		slog.Info("a Main10 HDR encode failed; playback tone-maps on the same GPU", "executor", session.Executor)
		session = service.beginToneMap(session, publisher)
		fellBack, err = service.runFFmpeg(ctx, input, outputRoot, session, publishers...)
	}
	if fellBack {
		return softwareFallbackSession(session), true, err
	}
	return session, false, err
}

// runFFmpeg is invokeFFmpeg's hardware and fallback ladder; a Main10 run failing unpublished ends errToneMapInstead.
func (service *DeliveryService) runFFmpeg(ctx context.Context, input, outputRoot string,
	session storage.PlaybackSession, publishers ...*packagePublisher) (softwareFallback bool, err error) {
	var publisher *packagePublisher
	if len(publishers) > 0 {
		publisher = publishers[0]
	}
	hardware := hardwareTranscode(session)
	validateHardwareOutput := func() error {
		validated := session
		if publisher != nil && publisher.vod != nil {
			// The completed on-demand playlist covers the whole title.
			validated.StartPositionMS = 0
		}
		return service.validateHLSPackage(ctx, outputRoot, validated, 0)
	}
	inSoftware := func(cause fallbackCause) (bool, error) {
		slog.Info("playback transcodes in software", "executor", session.Executor, "cause", cause.String())
		fallback := service.beginSoftwareFallback(session, publisher)
		if err := service.invokeFFmpegExecutor(ctx, input, outputRoot, fallback, "software", decodeOnDevice, publishers...); err != nil {
			if ctx.Err() != nil {
				return true, ctx.Err()
			}
			// A new session can still be planned: on another GPU, or in software.
			return true, fmt.Errorf("%w: software in place of a paused GPU failed: %w", ErrRestartRequired, err)
		}
		if cause.remembered() {
			service.workingPaths().remember(session, decodeInSoftware)
		}
		return true, nil
	}
	// onCPUDecode runs the session's GPU encoder with the CPU decoding. If it
	// fails before publishing, software follows.
	onCPUDecode := func(cause fallbackCause) (bool, error) {
		slog.Info("playback decodes on the CPU and encodes on the GPU", "executor", session.Executor, "cause", cause.String())
		err := service.invokeFFmpegExecutor(ctx, input, outputRoot, session, session.Executor, decodeOnCPU, publishers...)
		if err == nil {
			err = validateHardwareOutput()
		}
		if err == nil {
			if cause.remembered() {
				service.workingPaths().remember(session, decodeOnCPU)
			}
			return false, nil
		}
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		// Trip only on device evidence: the CPU decoder is the likely cause
		// of a plain stall.
		var stall *hardwareStallError
		if errors.As(err, &stall) && (stall.abandoned || stall.decodeError != nil) {
			service.tripHardwareStall(session, stall)
		}
		if plannedMain10(session) {
			return false, service.main10Failed(session, publisher, err)
		}
		if publisher != nil && publisher.started {
			return false, fmt.Errorf("%w: %w", ErrRestartRequired, err)
		}
		if err := clearPlaybackStage(outputRoot); err != nil {
			return false, err
		}
		if errors.Is(err, remotetranscode.ErrUnavailable) {
			cause = causeRemoteUnavailable
		}
		return inSoftware(cause)
	}
	// Not "fallback": that name is the software session further down.
	fallBackFrom := func(cause fallbackCause) (bool, error) {
		if cpuDecodeFirst(cause, service.cpuDecodeReady(session)) {
			return onCPUDecode(cause)
		}
		return inSoftware(cause)
	}
	refusedCause := func() fallbackCause {
		if service.config.HardwareStall.Open(hardwarestall.DeviceKey(session.Executor, session.ExecutorDevice)) {
			return causeDevicePaused
		}
		return causeFileQuarantined
	}
	if !hardware {
		return false, service.invokeFFmpegExecutor(ctx, input, outputRoot, session, "software", decodeOnDevice, publishers...)
	}
	start := service.hardwareStart(session)
	switch start.site {
	case decodeInSoftware:
		return inSoftware(start.cause)
	case decodeOnCPU:
		return onCPUDecode(start.cause)
	}
	// A CPU-decode flight keeps that route even if quarantine or a remembered path expires while waiting.
	if publisher != nil && publisher.broadcast != nil && publisher.broadcast.start.site == decodeOnCPU {
		return fallBackFrom(publisher.broadcast.start.cause)
	}
	beforeDecoder := time.Now()
	releaseSlot, slotErr := service.acquirePlaybackDecoder(ctx, session)
	service.config.Startup.detail(session.ID, "decoder_wait_ms", time.Since(beforeDecoder).Milliseconds())
	if slotErr != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		// Other playback holds the device's every slot for this source's
		// decode class: no GPU decode, as on a paused device.
		slog.Info("the GPU already plays as many sources of this kind as it safely can; playback falls back from GPU decode",
			"executor", session.Executor)
		return fallBackFrom(causeDecodeSlotBusy)
	}
	// Keep the deferred release attached to the current lease across pauses.
	if publisher != nil && publisher.vod != nil {
		vod := publisher.vod
		vod.holdDecoder(session, releaseSlot)
		releaseSlot = func() { vod.releaseDecoder() }
	}
	defer releaseSlot()
	if service.hardwareRefused(session) {
		// A generated decode stopped for this session may have left the
		// device paused (an FFmpeg the driver held).
		releaseSlot()
		slog.Info("hardware stall breaker open or file quarantined; playback falls back from GPU decode",
			"executor", session.Executor)
		return fallBackFrom(refusedCause())
	}
	hardwareErr := service.invokeFFmpegExecutor(ctx, input, outputRoot, session, session.Executor, decodeOnDevice, publishers...)
	// The software fallback below needs no GPU slot.
	releaseSlot()
	if errors.Is(hardwareErr, ErrRestartRequired) && errors.Is(hardwareErr, hardwarestall.ErrDecodeSlotBusy) {
		return false, hardwareErr
	}
	if hardwareErr == nil {
		hardwareErr = validateHardwareOutput()
	}
	if hardwareErr == nil {
		if service.config.CapabilityResults != nil && session.CapabilityKey != "" {
			service.config.CapabilityResults.RecordGeneratedAssetCapabilityResult(session.CapabilityKey, true)
		}
		return false, nil
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	// An empty startup window alone is not proof of a bad device or file.
	if errors.Is(hardwareErr, errQuickSyncNoFrame) {
		if err := clearPlaybackStage(outputRoot); err != nil {
			return false, err
		}
		return fallBackFrom(causeStalled)
	}
	var stall *hardwareStallError
	if errors.As(hardwareErr, &stall) {
		service.tripHardwareStall(session, stall)
	}
	if service.config.CapabilityResults != nil && session.CapabilityKey != "" {
		service.config.CapabilityResults.RecordGeneratedAssetCapabilityResult(session.CapabilityKey, false)
	}
	if plannedMain10(session) {
		return false, service.main10Failed(session, publisher, hardwareErr)
	}
	if publisher != nil && publisher.started {
		// Viewers already have hardware segments, and a software encode
		// cannot join them seamlessly (a new init, restarted fragment
		// numbers, a different frame). The session ends with
		// playback_restart_required; the client starts a new one at its
		// position, which the paused device sends to another GPU or software.
		slog.Info("playback must restart after a hardware failure in a published stream",
			"executor", session.Executor, "stalled", stall != nil)
		return false, fmt.Errorf("%w: %w", ErrRestartRequired, hardwareErr)
	}
	cause := causeOutputFailed
	switch {
	case service.config.HardwareStall.Open(hardwarestall.DeviceKey(session.Executor, session.ExecutorDevice)):
		cause = causeDevicePaused
	case stall != nil && stall.decodeError != nil:
		cause = causeDecodeError
	case stall != nil:
		cause = causeStalled
	case errors.Is(hardwareErr, remotetranscode.ErrUnavailable):
		cause = causeRemoteUnavailable
	}
	if err := clearPlaybackStage(outputRoot); err != nil {
		return false, err
	}
	if cpuDecodeFirst(cause, service.cpuDecodeReady(session)) {
		return onCPUDecode(cause)
	}
	fallback := service.beginSoftwareFallback(session, publisher)
	if err := service.invokeFFmpegExecutor(ctx, input, outputRoot, fallback, "software", decodeOnDevice, publishers...); err != nil {
		if ctx.Err() != nil {
			return true, ctx.Err()
		}
		// The client can still start again: in software, or on another GPU.
		return true, fmt.Errorf("%w: software fallback failed: %w", ErrRestartRequired, err)
	}
	if cause.remembered() {
		service.workingPaths().remember(session, decodeInSoftware)
	}
	return true, nil
}

func validateHLSStreamGraph(payload []byte, plan transcode.Plan, viewMode, stereoLayout string,
	probeDuration time.Duration, dolbyVision bool) error {
	var probe struct {
		Streams []struct {
			Level         int64  `json:"level"`
			CodecType     string `json:"codec_type"`
			CodecName     string `json:"codec_name"`
			PixelFormat   string `json:"pix_fmt"`
			Channels      int64  `json:"channels"`
			ColorTransfer string `json:"color_transfer"`
			Bitrate       string `json:"bit_rate"`
			Width         int64  `json:"width"`
			Height        int64  `json:"height"`
		} `json:"streams"`
		Format struct {
			Duration string `json:"duration"`
			Bitrate  string `json:"bit_rate"`
		} `json:"format"`
	}
	if err := json.Unmarshal(payload, &probe); err != nil {
		return fmt.Errorf("decode HLS stream graph: %w", err)
	}
	videoSeen, audioSeen := false, false
	for _, stream := range probe.Streams {
		switch stream.CodecType {
		case "video":
			if plan.Video.Action == transcode.ActionTranscode && (plan.LevelCeiling != "" || plan.OutputLevel != "") {
				if err := deliveredLevelWithin(plan, stream.Level); err != nil {
					return err
				}
			}
			videoSeen = playbackCodecMatches(stream.CodecName, plan.Video.OutputCodec) && stream.Width > 0 &&
				stream.Height > 0 && (plan.ExpectedWidth == 0 || stream.Width <= plan.ExpectedWidth) &&
				(plan.ExpectedHeight == 0 || stream.Height <= plan.ExpectedHeight)
			if viewMode == string(ViewModeDerived2D) &&
				(stream.Width != plan.ExpectedWidth || stream.Height != plan.ExpectedHeight) {
				return errors.New("derived 2D HLS does not match the computed eye geometry")
			}
			if plan.ToneMapHDR && (strings.EqualFold(stream.ColorTransfer, "smpte2084") ||
				strings.EqualFold(stream.ColorTransfer, "arib-std-b67") || strings.Contains(stream.PixelFormat, "10")) {
				return errors.New("HLS output retained HDR transfer after tone mapping")
			}
			if err := checkMain10Output(plan, stream.PixelFormat, stream.ColorTransfer); err != nil {
				return err
			}
			if plan.Video.Action == transcode.ActionCopy {
				if err := checkDeliveredHDR(plan, stream.ColorTransfer, dolbyVision); err != nil {
					return err
				}
			}
		case "audio":
			audioSeen = playbackCodecMatches(stream.CodecName, plan.Audio.OutputCodec) &&
				(plan.ExpectedAudioChannels == 0 || stream.Channels == plan.ExpectedAudioChannels)
		}
	}
	duration, durationErr := strconv.ParseFloat(probe.Format.Duration, 64)
	expectedDuration := float64(plan.ExpectedDurationMS) / 1000
	durationOK := durationErr == nil && !math.IsNaN(duration) && !math.IsInf(duration, 0) && duration > 0
	if durationOK {
		if probeDuration > 0 {
			// A copied init segment can report the source duration while the
			// playlist window is only the first fragment.
			durationOK = hlsDurationWithin(duration, probeDuration.Seconds()) ||
				hlsDurationWithin(duration, expectedDuration)
		} else if expectedDuration > 0 {
			durationOK = hlsDurationWithin(duration, expectedDuration)
		}
	}
	streamsOK := videoSeen && audioSeen == (plan.Audio.Action != transcode.ActionOmit)
	if missing := expectedDuration - duration; streamsOK && !durationOK && probeDuration == 0 && durationErr == nil &&
		duration > 0 && missing > 0 && missing <= longerSoundMaxMS/1000.0 {
		return errHLSPackageShort
	}
	if !durationOK || !streamsOK {
		return errors.New("HLS output does not match the requested stream graph")
	}
	bitrate, _ := strconv.ParseInt(probe.Format.Bitrate, 10, 64)
	// The first fragment includes a keyframe, so its bitrate is not the stream average.
	if probeDuration == 0 && plan.ExpectedBitrate > 0 && bitrate > plan.ExpectedBitrate*125/100 {
		return errors.New("HLS output exceeds the requested bitrate envelope")
	}
	return nil
}

// errMain10Output is a Main10 HDR encode that delivered 8-bit frames or another transfer.
var errMain10Output = errors.New("Main10 HDR output does not match its plan")

// checkMain10Output holds a Main10 HDR encode to 10-bit frames and its planned transfer.
func checkMain10Output(plan transcode.Plan, pixelFormat, transfer string) error {
	if plan.OutputHDR == "" || plan.Video.Action != transcode.ActionTranscode {
		return nil
	}
	if !strings.Contains(pixelFormat, "10") {
		return fmt.Errorf("%w: %q frames", errMain10Output, pixelFormat)
	}
	transfer = strings.ToLower(transfer)
	want := "smpte2084"
	if plan.OutputHDR == "hlg" {
		want = "arib-std-b67"
	}
	if transfer != "" && transfer != "unknown" && transfer != want {
		return fmt.Errorf("%w: transfer %q", errMain10Output, transfer)
	}
	return nil
}

// plannedMain10 reports a hardware session planned as a Main10 HDR encode.
func plannedMain10(session storage.PlaybackSession) bool {
	plan := playbackStreamPlan(session)
	return session.Executor != "software" && plan.OutputHDR != "" && plan.Video.Action == transcode.ActionTranscode
}

// errToneMapInstead ends a Main10 HDR run that failed before publishing, for a tone map on the same GPU.
var errToneMapInstead = errors.New("Main10 HDR encode failed before publishing")

// main10Failed holds the device's Main10 with no software or remembered path: tone map if unpublished, else restart.
func (service *DeliveryService) main10Failed(session storage.PlaybackSession, publisher *packagePublisher,
	err error) error {
	service.noteMain10Failure(session, "")
	if publisher != nil && publisher.started {
		slog.Info("playback must restart after a Main10 HDR encode failed in a published stream", "executor", session.Executor)
		return fmt.Errorf("%w: Main10 HDR encode failed: %w", ErrRestartRequired, err)
	}
	return fmt.Errorf("%w: %w", errToneMapInstead, err)
}

// toneMapSession is session with its Main10 HDR conversion turned into a tone map (transcode.ToneMapInstead).
func toneMapSession(session storage.PlaybackSession) storage.PlaybackSession {
	plan := playbackStreamPlan(session)
	if plan.OutputHDR == "" {
		return session
	}
	transcode.ToneMapInstead(&plan)
	if encoded, err := json.Marshal(plan); err == nil {
		session.StreamPlanJSON = string(encoded)
	}
	return session
}

// beginToneMap switches session, its publisher and its encode's viewers to the tone map and records it on their rows.
func (service *DeliveryService) beginToneMap(session storage.PlaybackSession,
	publisher *packagePublisher) storage.PlaybackSession {
	toneMapped := toneMapSession(session)
	sessions := []storage.PlaybackSession{toneMapped}
	if publisher != nil {
		publisher.session = toneMapped
		if publisher.broadcast != nil {
			for _, follower := range publisher.broadcast.markToneMapped() {
				if follower.ID != session.ID {
					sessions = append(sessions, follower)
				}
			}
		}
	}
	service.recordStreamPlans(sessions...)
	return toneMapped
}

// streamPlanRecorder is the store that can record a running session's changed stream plan.
type streamPlanRecorder interface {
	SetPlaybackSessionStreamPlan(ctx context.Context, sessionID, streamPlanJSON string) error
}

// recordStreamPlans records each session's stream plan on its row, where the store can.
func (service *DeliveryService) recordStreamPlans(sessions ...storage.PlaybackSession) {
	recorder, ok := service.repository.(streamPlanRecorder)
	if !ok {
		return
	}
	for _, session := range sessions {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := recorder.SetPlaybackSessionStreamPlan(ctx, session.ID, session.StreamPlanJSON)
		cancel()
		if err != nil && !errors.Is(err, storage.ErrPlaybackSessionInvalid) {
			slog.Warn("playback session stream plan could not be recorded")
		}
	}
}

// noteMain10Failure tells the planner that session's device failed a Main10 HDR encode.
func (service *DeliveryService) noteMain10Failure(session storage.PlaybackSession, device string) {
	if service.config.Main10Failed == nil || session.Executor == "software" ||
		playbackStreamPlan(session).OutputHDR == "" {
		return
	}
	if device == "" {
		device = hardwarestall.DeviceKey(session.Executor, session.ExecutorDevice)
	}
	service.config.Main10Failed(device)
}

// checkDeliveredHDR holds a copied stream to its planned HDR rung.
func checkDeliveredHDR(plan transcode.Plan, transfer string, dolbyVision bool) error {
	transfer = strings.ToLower(transfer)
	known := transfer != "" && transfer != "unknown" // a missing tag is not a wrong one
	switch {
	case plan.StripDolbyVision && dolbyVision:
		return errors.New("HLS output kept Dolby Vision after stripping it")
	case known && plan.StripDolbyVision && plan.DeliveredHDRFormat == "hdr10" && transfer != "smpte2084",
		known && plan.StripDolbyVision && plan.DeliveredHDRFormat == "hlg" && transfer != "arib-std-b67":
		return fmt.Errorf("Dolby Vision base layer delivered with transfer %q", transfer)
	case plan.DeliveredHDRFormat == transcode.DolbyVision && !dolbyVision:
		return errors.New("HLS output lost its Dolby Vision configuration")
	}
	return nil
}

func hlsDurationWithin(observed, expected float64) bool {
	return expected > 0 && observed >= expected-1 && observed <= expected+2
}

func playbackCodecMatches(observed, planned string) bool {
	return transcode.VideoCodecMatches(observed, planned)
}

func (service *DeliveryService) validateHLSPackage(ctx context.Context, root string, session storage.PlaybackSession,
	probeDuration time.Duration) error {
	manifest, err := os.ReadFile(filepath.Join(root, "media.m3u8"))
	if err != nil || !strings.HasPrefix(string(manifest), "#EXTM3U") || !strings.Contains(string(manifest), "#EXT-X-MAP") {
		return errors.New("live transcode probe did not produce a valid HLS manifest")
	}
	initInfo, initErr := os.Stat(filepath.Join(root, "init.mp4"))
	segments, segmentErr := filepath.Glob(filepath.Join(root, "segment-*.m4s"))
	if initErr != nil || !initInfo.Mode().IsRegular() || initInfo.Size() == 0 || segmentErr != nil || len(segments) == 0 {
		return errors.New("live transcode probe did not produce a complete HLS package")
	}
	command := mediaexec.FFprobe(ctx, service.config.FFprobePath, "-v", "error", "-show_entries",
		"stream=codec_type,codec_name,width,height,pix_fmt,color_transfer,channels,bit_rate,level:format=duration,bit_rate", "-of", "json",
		filepath.Join(root, "media.m3u8"))
	output, err := command.Output()
	if err != nil {
		return fmt.Errorf("probe HLS stream graph: %w", err)
	}
	plan := playbackStreamPlan(session)
	if session.StartPositionMS > 0 && plan.ExpectedDurationMS > session.StartPositionMS {
		plan.ExpectedDurationMS -= session.StartPositionMS
	}
	if err := service.validateDeliveredMedia(ctx, root, session, probeDuration); err != nil {
		return err
	}
	dolbyVision := false
	if plan.Video.Action == transcode.ActionCopy && (plan.StripDolbyVision || plan.DeliveredHDRFormat == transcode.DolbyVision) {
		// The configuration record lives in the init segment's sample entry.
		sideData, err := mediaexec.FFprobe(ctx, service.config.FFprobePath, "-v", "error", "-select_streams", "V:0",
			"-show_entries", "stream_side_data=side_data_type", "-of", "csv=p=0", filepath.Join(root, "init.mp4")).Output()
		if err != nil {
			return fmt.Errorf("probe HLS Dolby Vision: %w", err)
		}
		dolbyVision = strings.Contains(strings.ToLower(string(sideData)), "dovi")
	}
	err = validateHLSStreamGraph(output, plan, session.ViewMode, session.StereoLayout, probeDuration, dolbyVision)
	if errors.Is(err, errMain10Output) {
		service.noteMain10Failure(session, "")
	}
	return err
}

// errHLSPackageShort is a finished package that only ends too early, by no more than longerSoundMaxMS. One that ends
// earlier is refused at once: reading the source's end would only delay it, and the page can then no longer ask for a
// conversion.
var errHLSPackageShort = errors.New("HLS output does not match the requested stream graph: it ends too early")

// longerSoundMaxMS is how long sound may run on after the picture. The Web takes 8 s of real time without a new
// picture for a frozen decoder and remembers it for the device.
const longerSoundMaxMS = 3_500

// sourceEndTimeout bounds the read of a source's end. Tests shorten it.
var sourceEndTimeout = 10 * time.Second

// validateLongerSound accepts a copied package refused as short only because the source's sound runs on after its
// picture: FFmpeg measures a package by its picture, the catalog by the longest stream. The picture's end is read from
// the source, so a copy that lost its source still fails, as does anything unclear. A picture track that breaks off
// early looks the same and is played to its end, as the original file would be.
func (service *DeliveryService) validateLongerSound(ctx context.Context, input, root string,
	session storage.PlaybackSession, short error) error {
	plan := playbackStreamPlan(session)
	if _, printed := service.printedErrors.Load(root); printed || !copiesVideo(plan) {
		return short
	}
	picture, sound, err := service.sourceEnds(ctx, input, plan.ExpectedDurationMS)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return fmt.Errorf("%w: %w", short, err)
	}
	if sound < plan.ExpectedDurationMS-1000 || plan.ExpectedDurationMS-picture > longerSoundMaxMS {
		return short
	}
	plan.ExpectedDurationMS = picture
	encoded, err := json.Marshal(plan)
	if err != nil {
		return err
	}
	session.StreamPlanJSON = string(encoded)
	return service.validateHLSPackage(ctx, root, session, 0)
}

// sourceEnds is when (ms) input's last picture and last sound end, read from its last keyframe on.
func (service *DeliveryService) sourceEnds(ctx context.Context, input string, durationMS int64) (picture, sound int64, err error) {
	ctx, cancel := context.WithTimeout(ctx, sourceEndTimeout)
	defer cancel()
	command := mediaexec.FFprobe(ctx, service.config.FFprobePath, "-v", "error", "-read_intervals", startSeconds(durationMS)+"%",
		"-show_entries", "packet=codec_type,pts_time,duration_time,flags:format=start_time", "-of", "csv", input)
	printed := &boundedCommandOutput{}
	command.Stderr = printed
	output, err := command.Output()
	if err != nil || printed.String() != "" {
		return 0, 0, errors.New("the picture's end could not be read") // What FFprobe printed names the file.
	}
	start := 0.0
	ends := map[string]float64{}
	for line := range strings.Lines(string(output)) {
		// A packet with side data ends with a comma more.
		fields := strings.Split(strings.TrimRight(strings.TrimSpace(line), ","), ",")
		if len(fields) == 2 && fields[0] == "format" {
			start, _ = strconv.ParseFloat(fields[1], 64)
		}
		if len(fields) != 5 || strings.Contains(fields[4], "D") { // D: the file's edit list drops it.
			continue
		}
		if at, err := strconv.ParseFloat(fields[2], 64); err == nil {
			length, _ := strconv.ParseFloat(fields[3], 64)
			ends[fields[1]] = max(ends[fields[1]], at+length)
		}
	}
	if ends["video"] <= start || ends["audio"] <= start {
		return 0, 0, errors.New("the source's end has no picture or no sound")
	}
	return int64(math.Round((ends["video"] - start) * 1000)), int64(math.Round((ends["audio"] - start) * 1000)), nil
}

// invokeFFmpegExecutor packages session with executor into outputRoot.
func (service *DeliveryService) invokeFFmpegExecutor(ctx context.Context, input, outputRoot string,
	session storage.PlaybackSession, executor string, decode decodeSite, publishers ...*packagePublisher) error {
	return service.invokeFFmpegExecutorWithRemote(ctx, input, outputRoot, session, executor, decode, true, publishers...)
}

func (service *DeliveryService) invokeFFmpegExecutorWithRemote(ctx context.Context, input, outputRoot string,
	session storage.PlaybackSession, executor string, decode decodeSite, allowRemote bool,
	publishers ...*packagePublisher) error {
	plan := playbackStreamPlan(session)
	noteStageExecutor(outputRoot, executor)
	videoTranscode := plan.Video.Action == transcode.ActionTranscode
	softwareTranscode := executor == "software" && videoTranscode

	ffmpegInput := input
	var remote *remoteRun
	softwareThreads := service.softwareThreads()

	if videoTranscode && executor != "software" {
		if workerName, _, isRemote := remotedevice.Split(session.ExecutorDevice); isRemote {
			if service.config.Remote == nil {
				return fmt.Errorf("%w: remote transcode pool is not configured", remotetranscode.ErrUnavailable)
			}
			if need := remoteFeatures(plan); len(need) > 0 && !service.config.Remote.Supports(workerName, need...) {
				return fmt.Errorf("%w: remote worker %s is unavailable or lacks %v", remotetranscode.ErrUnavailable, workerName, need)
			}
			ffmpegInput = mediaexec.RemoteSourceInput
			remote = &remoteRun{worker: workerName, executor: executor, source: input}
		}
	} else if softwareTranscode && allowRemote && service.config.Remote != nil {
		if workerName, workerThreads, ok := service.config.Remote.SoftwareWorker(remoteFeatures(plan)); ok {
			if workerThreads > 0 {
				softwareThreads = workerThreads
			}
			ffmpegInput = mediaexec.RemoteSourceInput
			remote = &remoteRun{worker: workerName, executor: "software", source: input}
		}
	}

	if softwareTranscode {
		plan.ExpectedWidth, plan.ExpectedHeight, _ = softwareVRFrame(session, plan, service.softwareVRMaxWidth())
	}

	cpuDecode := decode == decodeOnCPU && executor != "software" && videoTranscode
	derived := session.ViewMode == string(ViewModeDerived2D) && videoTranscode
	var view transcode.Derived2DView
	if derived {
		var err error
		if view, err = derived2DView(session, plan); err != nil {
			return err
		}
	}
	var vod *vodRunner
	if len(publishers) > 0 && publishers[0] != nil {
		vod = publishers[0].vod
	}
	// build completes the arguments for a run; an on-demand run starts at
	// segment vodStart (see vod.go).
	buildFor := func(vodStart int, modeSelector string, threads int) ([]string, error) {
		deviceSelector := modeSelector
		if _, local, isRemote := remotedevice.Split(modeSelector); isRemote {
			if executor != "software" && !service.remoteHEVCFits(plan, executor, modeSelector, decode) {
				return nil, fmt.Errorf("%w: worker device has no current proof for the planned HEVC output", remotetranscode.ErrUnavailable)
			}
			deviceSelector = local
		}
		var decodeThreads, encodeThreads int
		if softwareTranscode {
			decodeThreads, encodeThreads = splitSoftwareThreads(threads)
		}

		// Keep decoded frames on the GPU when the graph and output filters allow it.
		main10 := plan.OutputHDR != "" && videoTranscode
		graph := service.playbackGraph(executor, deviceSelector, plan.Video.SourceCodec, plan.Video.OutputCodec, decode,
			view.SourceWidth(), view.SourceHeight(), main10)
		gpuScale := graph.Resident() && videoTranscode &&
			!derived && !plan.ToneMapHDR &&
			plan.ExpectedWidth > 0 && plan.ExpectedHeight > 0 &&
			(!main10 || graph.HDRScale(plan.ExpectedWidth, plan.ExpectedHeight) != "")
		// A derived 2D view crops (and shrinks) its region on the GPU, so only
		// that region is copied off for the CPU projection.
		// A Main10 view crops on the CPU: the GPU copy-off is 8-bit.
		viewCrop := ""
		if derived && !plan.ToneMapHDR && !main10 && plan.ExpectedWidth > 0 && plan.ExpectedHeight > 0 {
			viewCrop = graph.EyeCrop(view.Region, view.ScaledWidth, view.ScaledHeight)
		}
		gpuFrames := gpuScale || executor == "vaapi"
		arguments := []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-y"}
		if videoTranscode {
			if cpuDecode {
				arguments = append(arguments, "-threads", strconv.Itoa(service.softwareThreads()))
				arguments = append(arguments, graph.EncodeDeviceArgs()...)
			} else {
				decodeArgs, err := transcode.HardwareDecodeArgsFor(executor, deviceSelector, plan.Video.SourceCodec)
				if err != nil {
					return nil, err
				}
				arguments = append(arguments, decodeArgs...)
				if gpuScale || viewCrop != "" {
					arguments = append(arguments, graph.KeepOnDevice()...)
				}
				if !gpuScale {
					arguments = append(arguments, graph.ReuploadDeviceArgs()...)
				}
			}
		}
		if softwareTranscode {
			arguments = append(arguments, "-threads", strconv.Itoa(decodeThreads))
		}
		startMS := session.StartPositionMS
		if vod != nil {
			startMS = vod.starts[vodStart]
		}
		startAt := startMS > 0 && (plan.Video.Action == transcode.ActionTranscode || copiesVideo(plan))
		if startAt && copiesVideo(plan) {
			// Copied video starts on the planned keyframe (copy_start.go).
			arguments = append(arguments, "-ss", copySeekSeconds(startMS))
		} else if startAt {
			// A frame-accurate input seek (the video is decoded anyway); -copyts
			// below keeps the source timestamps, so segments carry scene time.
			arguments = append(arguments, "-ss", startSeconds(startMS))
		}
		if main10 {
			// Before -i: a Dolby Vision source's layer is stripped before it is decoded.
			arguments = append(arguments, transcode.HDRInputArgs(plan, plan.HDRFormat)...)
		}
		arguments = append(arguments, "-i", ffmpegInput, "-map", "0:V:0")
		if plan.Audio.Action != transcode.ActionOmit {
			arguments = append(arguments, "-map", "0:a:"+strconv.FormatInt(plan.AudioStreamIndex, 10))
		}
		segmentTime := "2"
		if vod != nil && vod.shortGrid() {
			segmentTime = "1"
		} else if vod == nil && remote == nil && len(publishers) > 0 && publishers[0] != nil && shortEventCopy(session, plan) {
			segmentTime = "1"
		}
		if plan.Video.Action == transcode.ActionCopy {
			arguments = append(arguments, transcode.VideoCopyArgs(plan)...)
			if vod != nil {
				// Every run keeps scene time from the same origin (vod.go).
				arguments = append(arguments, "-copyts", "-start_at_zero", "-avoid_negative_ts", "disabled")
			} else if startAt {
				// Scene time, as a package from 0 has it.
				arguments = append(arguments, "-copyts", "-start_at_zero")
			}
		} else {
			filters := make([]string, 0, 2)
			if main10 {
				// Ahead of the scale, on hardware frames too: no HDR10+ or Dolby Vision data, and the output's color.
				filters = append(filters, transcode.HDRFrameFilters(plan.OutputHDR)...)
			}
			filters = append(filters, deliveryLimitFilters(plan, executor, gpuFrames)...)
			if viewCrop != "" {
				filters = append(filters, viewCrop)
				if project := view.Project(view.ScaledWidth, view.ScaledHeight); project != "" {
					filters = append(filters, project)
				}
			} else if derived {
				filter, err := view.CPUFilter()
				if err != nil {
					return nil, err
				}
				filters = append(filters, filter)
			}
			if plan.ToneMapHDR {
				filters = append(filters, transcode.HDRToneMapFilter())
			}
			if gpuScale && main10 {
				filters = append(filters, graph.HDRScale(plan.ExpectedWidth, plan.ExpectedHeight))
			} else if gpuScale {
				filters = append(filters, graph.TranscodeScale(plan.ExpectedWidth, plan.ExpectedHeight))
			} else {
				if session.ViewMode == string(ViewModeDerived2D) && plan.ExpectedWidth > 0 && plan.ExpectedHeight > 0 {
					// A derived 2D view is validated at exactly its planned size
					// (validateHLSStreamGraph). The eye geometry already is that size
					// unless a software fallback capped the plan, which scales both
					// sides by one factor; scale to it exactly.
					filters = append(filters, fmt.Sprintf("scale=%d:%d", plan.ExpectedWidth, plan.ExpectedHeight))
				} else if plan.ExpectedWidth > 0 && plan.ExpectedHeight > 0 {
					filters = append(filters, fmt.Sprintf("scale=w='min(iw,%d)':h='min(ih,%d)':force_original_aspect_ratio=decrease:force_divisible_by=2",
						plan.ExpectedWidth, plan.ExpectedHeight))
				}
				if main10 {
					filters = append(filters, transcode.HEVCHDRMemoryFilters(graph)...)
				} else if transcode.HEVCOutput(plan) {
					filters = append(filters, transcode.HEVCPlaybackMemoryFilters(graph)...)
				} else if cpuDecode {
					filters = append(filters, graph.UploadFilters()...)
				} else {
					filters = append(filters, transcode.HardwareFilterSuffix(executor)...)
				}
			}
			if len(filters) > 0 {
				arguments = append(arguments, "-vf", strings.Join(filters, ","))
			}
			videoEncoder, extraEncoderArguments, err := transcode.VideoEncoderFor(plan.Video.OutputCodec, executor,
				deviceSelector, true, service.encodeMode(executor, modeSelector))
			if err != nil {
				return nil, err
			}
			if softwareTranscode {
				extraEncoderArguments = service.softwareEncoderArguments(extraEncoderArguments, encodeThreads)
			}
			arguments = append(arguments, "-c:v", videoEncoder)
			arguments = append(arguments, extraEncoderArguments...)
			arguments = append(arguments, deliveryLevelArguments(plan, executor, gpuFrames)...)
			// Keyframes on the segment grid. The expression's t counts from the first output
			// frame even with -copyts, so a start on the grid keeps the grid
			// of a package from the beginning.
			keyframes := "expr:gte(t,n_forced*2)"
			if vod != nil {
				// Every run keeps scene time from the same origin, without the
				// shift that would differ between a run from 0 and one later.
				arguments = append(arguments, "-copyts", "-start_at_zero", "-avoid_negative_ts", "disabled")
				// No cut after the last listed segment: it holds the tail.
				keyframes = fmt.Sprintf("expr:gte(t,n_forced*%s)*lt(n_forced,%d)", segmentTime, len(vod.layout)-vodStart)
			} else if startAt {
				arguments = append(arguments, "-copyts")
			}
			// QSV may encode a forced I-frame without marking it as a random
			// access point. HLS then waits for a later IDR to cut the segment.
			if videoEncoder == "h264_qsv" && remote == nil {
				arguments = append(arguments, "-forced_idr", "1")
			}
			arguments = append(arguments, "-force_key_frames", keyframes)
			rate := transcode.RateControlArgs(plan.ExpectedBitrate, true)
			if (executor == "qsv" || executor == "vaapi") && remote == nil && vod != nil && vod.shortGrid() && plan.ExpectedBitrate >= 20_000_000 {
				// Limit burst capacity to one segment on high-rate local Intel/VAAPI
				// streams without reducing the target or changing the grid.
				rate = transcode.LiveRateControlArgs(plan.ExpectedBitrate, plan.ExpectedBitrate)
			}
			arguments = append(arguments, rate...)
		}
		switch plan.Audio.Action {
		case transcode.ActionCopy:
			arguments = append(arguments, "-c:a", "copy")
			if startAt && copiesVideo(plan) {
				// The seek lands audio before the keyframe, and hls.js takes its
				// time base from the earliest track: drop audio before the start.
				arguments = append(arguments, "-copypriorss:a", "0")
			}
		case transcode.ActionTranscode:
			// A remote worker runs this argument list on its own FFmpeg, whose
			// encoders the server never checked: it always gets FFmpeg's own.
			encoder := mediaexec.AACEncoderNative
			if remote == nil {
				encoder = service.config.AACEncoder
			}
			arguments = append(arguments, audioTranscodeArguments(plan, encoder)...)
		case transcode.ActionOmit:
			arguments = append(arguments, "-an")
		}
		if vod != nil && plan.Audio.Action != transcode.ActionOmit &&
			mediaexec.SupportsNegativeAudioDrop(ctx, service.config.FFmpegPath) {
			// On-demand runs keep negative timestamps (scene time from one origin), so a
			// run from the start would write the audio priming, timed before 0, as a
			// fragment decode time with its top bit set. Drop those packets; a later
			// run has none. A worker without this FFmpeg option is sent none.
			arguments = append(arguments, mediaexec.NegativeAudioDropArgs...)
		}
		startNumber := vodStart
		if vod != nil && vod.parts != nil {
			// A fragment per keyframe, numbered by keyframe (vod.go).
			segmentTime, startNumber = "0.001", vod.parts[vodStart]
		}
		arguments = append(arguments, "-f", "hls", "-hls_time", segmentTime, "-hls_playlist_type", "event",
			"-hls_segment_type", "fmp4", "-hls_flags", "independent_segments+temp_file")
		if vod != nil {
			arguments = append(arguments, "-start_number", strconv.Itoa(startNumber))
		}
		if startAt || vod != nil {
			// Without frag_discont the fragments' decode times (tfdt) start at 0 and
			// only an edit list carries the start. hls.js ignores the edit list: it
			// would place video correctly from the playlist but offset every WebVTT
			// cue by the start. With it, tfdt is scene time like the playlist.
			arguments = append(arguments, "-hls_segment_options", "movflags=+frag_discont")
		}
		return append(arguments, "-hls_fmp4_init_filename", "init.mp4", "-hls_segment_filename", "segment-%06d.m4s",
			"media.m3u8"), nil
	}
	build := func(vodStart int) ([]string, error) {
		return buildFor(vodStart, session.ExecutorDevice, softwareThreads)
	}
	if remote != nil {
		remote.build = buildFor
		remote.decode = decode
	}

	watch := ffmpegWatch{hardware: executor != "software" && videoTranscode,
		outputRoot: outputRoot, session: session, remote: remote}
	if watch.hardware {
		watch.device = hardwarestall.DeviceKey(executor, session.ExecutorDevice)
	}
	if len(publishers) > 0 && publishers[0] != nil {
		watch.publisher = publishers[0]
		watch.publisher.resetUnpublished()
		beforeCaption := time.Now()
		if err := service.extractCaption(ctx, input, outputRoot, session); err != nil {
			return err
		}
		service.config.Startup.detail(session.ID, "caption_ms", time.Since(beforeCaption).Milliseconds())
	}
	var runErr error
	if vod != nil {
		runErr = service.runVOD(ctx, watch, build)
	} else {
		arguments, err := build(0)
		if err != nil {
			return err
		}
		runErr = service.superviseFFmpeg(ctx, arguments, watch)
		// A worker that exits 0 with a package that fails validation is a
		// failed remote run: while nothing is published, it is retried locally
		// below. (An on-demand run's package is validated as it publishes.)
		if runErr == nil && softwareTranscode && remote != nil &&
			(watch.publisher == nil || !watch.publisher.started) {
			runErr = service.validateHLSPackage(ctx, outputRoot, session, 0)
		}
	}
	if runErr != nil && softwareTranscode && remote != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if watch.publisher != nil && watch.publisher.started {
			return fmt.Errorf("%w: %w", ErrRestartRequired, runErr)
		}
		slog.Warn("remote software playback transcode failed before publication; retrying locally",
			"worker", remote.worker, "session_id", session.ID, "error", runErr)
		if err := clearPlaybackStage(outputRoot); err != nil {
			return err
		}
		return service.invokeFFmpegExecutorWithRemote(ctx, input, outputRoot, session, "software", decodeOnDevice, false, publishers...)
	}
	return runErr
}

// encodeMode is the proven encoder mode of executor's device, "" (the
// encoder's defaults) for software or when nothing was proven.
func (service *DeliveryService) encodeMode(executor, device string) string {
	if executor == "software" || service.config.EncodeMode == nil {
		return ""
	}
	return service.config.EncodeMode(executor, device)
}

// playbackGraph is a live transcode's graph on executor's device, from the
// backend graph table (hwgraph PlaybackTranscode) and this host's build.
func (service *DeliveryService) playbackGraph(executor, device, sourceCodec, outputCodec string, decode decodeSite,
	sourceWidth, sourceHeight int64, tenBit bool) hwgraph.Graph {
	build := hwgraph.AnyBuild
	if service.config.GraphBuild != nil {
		build = service.config.GraphBuild()
	}
	operation := hwgraph.PlaybackTranscode
	if decode == decodeOnCPU {
		operation = hwgraph.PlaybackEncode
	}
	source := hwgraph.Source{Codec: strings.ToLower(strings.TrimSpace(sourceCodec)), Width: sourceWidth, Height: sourceHeight}
	if tenBit {
		// A Main10 encode's source is 10-bit: no 8-bit-only GPU scaler, and 10-bit copies off the device.
		source.PixelFormat = "yuv420p10le"
	}
	return hwgraph.PlanOutput(hwgraph.ForHWAccel(executor), device, operation, build, source, outputCodec)
}

func playbackStreamPlan(session storage.PlaybackSession) transcode.Plan {
	var plan transcode.Plan
	if json.Unmarshal([]byte(session.StreamPlanJSON), &plan) == nil && plan.Video.Action != "" {
		return plan
	}
	action := transcode.ActionCopy
	if session.Intent == string(IntentTranscode) {
		action = transcode.ActionTranscode
	}
	return transcode.Plan{Intent: transcode.Intent(session.Intent),
		Video:    transcode.Stream{Action: action, OutputCodec: "h264"},
		Audio:    transcode.Stream{Action: action, OutputCodec: "aac"},
		Subtitle: transcode.Stream{Action: transcode.ActionTranscode, OutputCodec: "webvtt"}}
}

// EVENT copies only split on real keyframes. Use the first available
// boundary from one second for clips. Keep longer flat packages on the
// normal cadence to bound playlist growth and request volume.
func shortEventCopy(session storage.PlaybackSession, plan transcode.Plan) bool {
	return session.Purpose != storage.PlaybackPurposeDownload && copiesVideo(plan) &&
		(portraitOutput(plan) || (session.RenditionWidth > 0 && session.RenditionHeight > session.RenditionWidth) ||
			(plan.ExpectedDurationMS > 0 && plan.ExpectedDurationMS <= 600_000))
}

// derived2DView is session's derived 2D conversion at plan's size.
func derived2DView(session storage.PlaybackSession, plan transcode.Plan) (transcode.Derived2DView, error) {
	size := transcode.Derived2DSize{SourceWidth: plan.SourceWidth, SourceHeight: plan.SourceHeight,
		Width: plan.ExpectedWidth, Height: plan.ExpectedHeight}
	if size.SourceWidth < 1 || size.SourceHeight < 1 {
		size.SourceWidth, size.SourceHeight = session.RenditionWidth, session.RenditionHeight
	}
	return transcode.PlanDerived2DView(transcode.Presentation{
		Projection: session.Projection, StereoLayout: session.StereoLayout,
		HorizontalFOV: session.HorizontalFOV, VerticalFOV: session.VerticalFOV, EyeRegion: plan.EyeRegion,
	}, size)
}

func securePlaybackInput(location storage.PlaybackLocation) (string, error) {
	path, _, err := playbackInputInfo(location)
	return path, err
}

func playbackInputInfo(location storage.PlaybackLocation) (string, os.FileInfo, error) {
	return lookupPlaybackInput(location, nil, "")
}

func lookupPlaybackInput(location storage.PlaybackLocation, tracker *StartupTracker, sessionID string) (string, os.FileInfo, error) {
	if path, info := sourceroot.RegularFile(location.SourceRoot, location.RelativePath); info != nil {
		tracker.detail(sessionID, "source_lookup", "no_links")
		return path, info, nil
	}
	tracker.detail(sessionID, "source_lookup", "walk")
	root, err := sourceroot.Resolve(location.SourceRoot)
	if err != nil {
		return "", nil, fmt.Errorf("resolve playback source root: %w", err)
	}
	path, err := sourceroot.Path(root, location.RelativePath)
	if err != nil {
		return "", nil, fmt.Errorf("build playback source path: %w", err)
	}
	candidate, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", nil, fmt.Errorf("resolve playback source: %w", err)
	}
	relative, err := filepath.Rel(root, candidate)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", nil, errors.New("playback source escaped its configured root")
	}
	info, err := os.Stat(candidate)
	if err != nil || !info.Mode().IsRegular() {
		return "", nil, errors.New("playback source is unavailable")
	}
	return candidate, info, nil
}

func rewritePlaybackPackage(ctx context.Context, sessionID, root string, bitrate int64) ([]storage.CreatePlaybackResourceParams, error) {
	return rewritePlaybackSnapshot(ctx, sessionID, root, bitrate, make(map[string]namedPlaybackResource), make(map[string]string), nil, 0, 0)
}

type namedPlaybackResource struct {
	id, kind, oldName, newName, contentType string
	sequence                                int
}

func hlsSegmentDuration(line string) (float64, error) {
	value, _, _ := strings.Cut(strings.TrimPrefix(line, "#EXTINF:"), ",")
	duration, err := strconv.ParseFloat(value, 64)
	if err != nil || duration <= 0 || math.IsNaN(duration) || math.IsInf(duration, 0) {
		return 0, errors.New("generated HLS segment duration is invalid")
	}
	return duration, nil
}

// rewritePlaybackSnapshot publishes the package in root; expected is the
// output's expected average bitrate (expectedBandwidth), zero unknown.
func rewritePlaybackSnapshot(ctx context.Context, sessionID, root string, expected int64,
	names map[string]namedPlaybackResource, checksums map[string]string, iframes *iframeIndex,
	durationMS, startMS int64) ([]storage.CreatePlaybackResourceParams, error) {
	named := func(kind string, sequence int, name string) (namedPlaybackResource, error) {
		if known, ok := names[name]; ok {
			return known, nil
		}
		resource, err := playbackNamedResource(kind, sequence, name)
		if err == nil {
			names[name] = resource
		}
		return resource, err
	}
	playlistPath := filepath.Join(root, "media.m3u8")
	// What the produced segments measure; unmeasurable media keeps the
	// expected rate.
	measured, _ := measureHLSSegments(root)
	listed, err := namePlaybackPlaylist(sessionID, playlistPath, startMS, named)
	if err != nil {
		return nil, err
	}
	lines := listed.lines
	// Built before the renames below, from the stage names. A failure only
	// omits it: the master never lists a playlist that is not published.
	iframeVariant, iframeErr := buildIFramePlaylist(root, lines, listed.inits, listed.segments, iframes)
	attrs := streamAttributes(root, listed.inits, iframes)
	if err := os.Remove(playlistPath); err != nil {
		return nil, fmt.Errorf("remove internal media manifest: %w", err)
	}
	rate := masterBandwidth(expected, measured, slices.Contains(lines, "#EXT-X-ENDLIST"))
	return finishPlaybackSnapshot(ctx, sessionID, root, rate, named, lines, listed.resources, iframeVariant, iframeErr,
		attrs, checksums, listed.seconds, durationMS)
}

// namedPlaylist is a stage's media playlist with its files under one
// session's opaque names. inits and segments are stage names by line.
type namedPlaylist struct {
	lines           []string
	inits, segments map[int]string
	resources       map[string]namedPlaybackResource
	seconds         float64
}

// namePlaybackPlaylist rewrites the media playlist at path for sessionID.
func namePlaybackPlaylist(sessionID, path string, startMS int64,
	named func(string, int, string) (namedPlaybackResource, error)) (listed namedPlaylist, err error) {
	file, err := os.Open(path)
	if err != nil {
		return listed, fmt.Errorf("open generated media manifest: %w", err)
	}
	defer file.Close()
	listed.resources = map[string]namedPlaybackResource{}
	listed.inits, listed.segments = map[int]string{}, map[int]string{}
	sequence, inits := 0, 0
	// A session that starts later covers 0 to its start with gap segments
	// before its first real one, so the playlist stays on scene time.
	gapsPending := startMS > 0
	scanner := bufio.NewScanner(io.LimitReader(file, 8<<20))
	for scanner.Scan() {
		line := scanner.Text()
		if line == "#EXTM3U" {
			listed.lines = append(listed.lines, line, startTag(startMS))
			continue
		}
		if strings.HasPrefix(line, "#EXTINF:") && gapsPending {
			listed.lines = append(listed.lines, gapSegments(sessionID, startMS)...)
			gapsPending = false
		}
		if strings.HasPrefix(line, "#EXTINF:") {
			duration, err := hlsSegmentDuration(line)
			if err != nil {
				return listed, err
			}
			listed.seconds += duration
		}
		if strings.HasPrefix(line, "#EXT-X-MAP:") {
			match := hlsMapURI.FindStringSubmatch(line)
			if len(match) != 2 {
				return listed, errors.New("generated HLS map is invalid")
			}
			// A playlist can name more than one map (after a
			// discontinuity): each init keeps its own sequence number.
			resource, err := named("init", inits, match[1])
			if err != nil {
				return listed, err
			}
			inits++
			listed.resources[match[1]] = resource
			listed.inits[len(listed.lines)] = match[1]
			line = hlsMapURI.ReplaceAllString(line, `URI="/api/v1/playback-sessions/`+sessionID+`/resources/`+resource.id+`"`)
		} else if line != "" && !strings.HasPrefix(line, "#") {
			sequence++
			resource, err := named("segment", sequence, line)
			if err != nil {
				return listed, err
			}
			listed.resources[line] = resource
			listed.segments[len(listed.lines)] = line
			line = "/api/v1/playback-sessions/" + sessionID + "/resources/" + resource.id
		}
		listed.lines = append(listed.lines, line)
	}
	if err := scanner.Err(); err != nil {
		return listed, fmt.Errorf("read generated media manifest: %w", err)
	}
	if sequence == 0 {
		return listed, errors.New("generated media manifest has no segments")
	}
	return listed, nil
}

// finishPlaybackSnapshot renames a snapshot's init and segments to their
// opaque names and writes its media playlist (lines), I-frame playlist,
// captions, chapters and master. attrs are the stream line's (from
// streamAttributes); the I-frame line is written only if it fits.
func finishPlaybackSnapshot(ctx context.Context, sessionID, root string, rate bandwidth,
	named func(string, int, string) (namedPlaybackResource, error), lines []string,
	resourcesByName map[string]namedPlaybackResource, iframeVariant iframeVariant, iframeErr error,
	attrs streamAttrs,
	checksums map[string]string, totalDuration float64, durationMS int64) ([]storage.CreatePlaybackResourceParams, error) {
	type namedResource = namedPlaybackResource
	if iframeErr == nil && !iframeFits(iframeVariant, attrs.codecs, attrs.width, attrs.height, attrs.videoRange) {
		iframeErr = errors.New("stream variant lacks the I-frame variant's codecs")
	}
	for oldName, resource := range resourcesByName {
		if filepath.Base(oldName) != oldName {
			return nil, errors.New("generated media manifest contains an unsafe resource path")
		}
		if err := os.Rename(filepath.Join(root, oldName), filepath.Join(root, resource.newName)); err != nil {
			return nil, fmt.Errorf("rename opaque playback resource: %w", err)
		}
	}
	media, err := named("media", 0, "media.m3u8")
	if err != nil {
		return nil, err
	}
	mediaBody := strings.Join(lines, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(root, media.newName), []byte(mediaBody), 0o640); err != nil {
		return nil, fmt.Errorf("write opaque media manifest: %w", err)
	}
	master, err := named("master", 0, "master.m3u8")
	if err != nil {
		return nil, err
	}
	all := []namedResource{master, media}
	iframeLine := ""
	if iframeErr == nil {
		iframe, err := named("iframe_manifest", 0, "iframes.m3u8")
		if err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(root, iframe.newName), []byte(iframeVariant.body), 0o640); err != nil {
			return nil, fmt.Errorf("write opaque I-frame manifest: %w", err)
		}
		iframeLine = iframeStreamInf(iframeVariant, "/api/v1/playback-sessions/"+sessionID+"/resources/"+iframe.id)
		all = append(all, iframe)
	}
	captioned := false
	masterPrefix := "#EXTM3U\n#EXT-X-VERSION:7\n"
	// Listed only when staged, valid and published with this master.
	if stagedChapters(root) {
		chapters, err := named("chapters", 0, chaptersStageName)
		if err != nil {
			return nil, err
		}
		if os.Rename(filepath.Join(root, chaptersStageName), filepath.Join(root, chapters.newName)) == nil {
			masterPrefix += chaptersSessionData("/api/v1/playback-sessions/" + sessionID + "/resources/" + chapters.id)
			all = append(all, chapters)
		}
	}
	captionPath := filepath.Join(root, "captions.vtt")
	// A full caption track must not inherit the first video snapshot's duration.
	if duration := float64(durationMS) / 1000; duration > totalDuration {
		totalDuration = duration
	}
	if captionInfo, captionErr := os.Stat(captionPath); captionErr == nil && captionInfo.Mode().IsRegular() &&
		captionInfo.Size() > 0 && captionInfo.Size() <= 16<<20 {
		captionBytes, err := os.ReadFile(captionPath)
		if err != nil || !strings.HasPrefix(string(captionBytes), "WEBVTT") ||
			strings.Contains(strings.ToLower(string(captionBytes)), "url(") {
			return nil, errors.New("generated caption resource is invalid")
		}
		caption, err := named("caption", 1, "captions.vtt")
		if err != nil {
			return nil, err
		}
		if err := os.Rename(captionPath, filepath.Join(root, caption.newName)); err != nil {
			return nil, fmt.Errorf("rename opaque caption resource: %w", err)
		}
		captionManifest, err := named("caption_manifest", 0, "captions.m3u8")
		if err != nil {
			return nil, err
		}
		if totalDuration <= 0 {
			totalDuration = 1
		}
		captionManifestBody := fmt.Sprintf("#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-TARGETDURATION:%d\n"+
			"#EXT-X-MEDIA-SEQUENCE:0\n#EXTINF:%.3f,\n/api/v1/playback-sessions/%s/resources/%s\n#EXT-X-ENDLIST\n",
			int64(totalDuration)+1, totalDuration, sessionID, caption.id)
		if err := os.WriteFile(filepath.Join(root, captionManifest.newName), []byte(captionManifestBody), 0o640); err != nil {
			return nil, fmt.Errorf("write opaque caption manifest: %w", err)
		}
		masterPrefix += "#EXT-X-MEDIA:TYPE=SUBTITLES,GROUP-ID=\"subs\",NAME=\"Captions\",DEFAULT=YES,AUTOSELECT=YES," +
			"URI=\"/api/v1/playback-sessions/" + sessionID + "/resources/" + captionManifest.id + "\"\n"
		all = append(all, captionManifest, caption)
		captioned = true
	}
	masterBody := masterPrefix + streamInf(rate.peak, rate.average, attrs, captioned) +
		"/api/v1/playback-sessions/" + sessionID + "/resources/" + media.id + "\n" + iframeLine
	if err := os.WriteFile(filepath.Join(root, master.newName), []byte(masterBody), 0o640); err != nil {
		return nil, fmt.Errorf("write opaque master manifest: %w", err)
	}
	for _, resource := range resourcesByName {
		all = append(all, resource)
	}
	sort.Slice(all, func(left, right int) bool {
		if all[left].kind != all[right].kind {
			return all[left].kind < all[right].kind
		}
		return all[left].sequence < all[right].sequence
	})
	result := make([]storage.CreatePlaybackResourceParams, 0, len(all))
	for _, resource := range all {
		resourcePath := filepath.Join(root, resource.newName)
		info, err := os.Stat(resourcePath)
		if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 {
			return nil, errors.New("generated playback resource is invalid")
		}
		immutable := resource.kind == "init" || resource.kind == "segment" || resource.kind == "caption"
		checksum := ""
		if immutable {
			checksum = checksums[resource.oldName]
		}
		if checksum == "" {
			checksum, err = fileSHA256(ctx, resourcePath)
			if err != nil {
				return nil, err
			}
			if immutable {
				checksums[resource.oldName] = checksum
			}
		}
		result = append(result, storage.CreatePlaybackResourceParams{ID: resource.id, Kind: resource.kind,
			SequenceNumber: resource.sequence, StorageKey: resource.newName, ContentType: resource.contentType,
			SizeBytes: info.Size(), ChecksumSHA256: checksum})
	}
	return result, nil
}

func playbackNamedResource(kind string, sequence int, oldName string) (struct {
	id, kind, oldName, newName, contentType string
	sequence                                int
}, error) {
	id, err := opaquePlaybackID()
	if err != nil {
		return struct {
			id, kind, oldName, newName, contentType string
			sequence                                int
		}{}, err
	}
	extension, contentType := ".m4s", "video/iso.segment"
	if kind == "init" {
		extension = ".mp4"
		contentType = "video/mp4"
	} else if kind == "master" || kind == "media" || kind == "caption_manifest" || kind == "iframe_manifest" {
		extension = ".m3u8"
		contentType = "application/vnd.apple.mpegurl"
	} else if kind == "caption" {
		extension = ".vtt"
		contentType = "text/vtt; charset=utf-8"
	} else if kind == "chapters" {
		extension = ".json"
		contentType = "application/json"
	}
	return struct {
		id, kind, oldName, newName, contentType string
		sequence                                int
	}{id: id, kind: kind, oldName: oldName, newName: id + extension, contentType: contentType,
		sequence: sequence}, nil
}

func opaquePlaybackID() (string, error) {
	value := make([]byte, 16)
	if _, err := rand.Read(value); err != nil {
		return "", fmt.Errorf("create opaque playback identifier: %w", err)
	}
	return hex.EncodeToString(value), nil
}

func fileSHA256(ctx context.Context, name string) (string, error) {
	file, err := os.Open(name)
	if err != nil {
		return "", fmt.Errorf("open playback resource for checksum: %w", err)
	}
	defer file.Close()
	digest := sha256.New()
	if _, err := io.Copy(digest, &contextReader{ctx: ctx, reader: file}); err != nil {
		return "", fmt.Errorf("checksum playback resource: %w", err)
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

func publishPlaybackPackage(ctx context.Context, persistentRoot, sessionID, stageRoot string) (string, error) {
	playbackRoot := filepath.Join(persistentRoot, "playback")
	if err := os.MkdirAll(playbackRoot, 0o750); err != nil {
		return "", fmt.Errorf("create playback storage root: %w", err)
	}
	partial, err := os.MkdirTemp(playbackRoot, sessionID+".partial-")
	if err != nil {
		return "", fmt.Errorf("create playback publication directory: %w", err)
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.RemoveAll(partial)
		}
	}()
	entries, err := os.ReadDir(stageRoot)
	if err != nil {
		return "", fmt.Errorf("list staged playback resources: %w", err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			return "", errors.New("nested playback staging directories are unsupported")
		}
		source, err := os.Open(filepath.Join(stageRoot, entry.Name()))
		if err != nil {
			return "", fmt.Errorf("open staged playback resource: %w", err)
		}
		destination, err := os.OpenFile(filepath.Join(partial, entry.Name()), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o640)
		if err != nil {
			_ = source.Close()
			return "", fmt.Errorf("create published playback resource: %w", err)
		}
		_, copyErr := io.Copy(destination, &contextReader{ctx: ctx, reader: source})
		syncErr := destination.Sync()
		closeErr := destination.Close()
		_ = source.Close()
		if copyErr != nil || syncErr != nil || closeErr != nil {
			return "", errors.New("publish playback resource bytes")
		}
	}
	destination := filepath.Join(playbackRoot, sessionID)
	if err := os.RemoveAll(destination); err != nil {
		return "", fmt.Errorf("replace interrupted playback package: %w", err)
	}
	if err := os.Rename(partial, destination); err != nil {
		return "", fmt.Errorf("activate playback package: %w", err)
	}
	cleanup = false
	return destination, nil
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (reader *contextReader) Read(buffer []byte) (int, error) {
	select {
	case <-reader.ctx.Done():
		return 0, reader.ctx.Err()
	default:
		return reader.reader.Read(buffer)
	}
}

// audioTranscodeArguments encode a plan's converted audio as AAC with
// encoder: libfdk_aac when the operator opted in and startup found it
// (DeliveryConfig.AACEncoder), otherwise aac. Only the -c:a value differs
// between them; the bitrate and layout arguments are the same. An offset
// session's plan (see offset_audio.go) gives an explicit bitrate and layout:
// a height layout folds into its bed with a verified matrix, any other is
// converted with aformat.
func audioTranscodeArguments(plan transcode.Plan, encoder string) []string {
	// One -b:a path (deliveryAudioArguments: the conversion's AAC
	// bitrate), then the layout chain.
	arguments := append([]string{"-c:a", mediaexec.AACEncoderOrNative(encoder)}, deliveryAudioArguments(plan)...)
	if filter := heightFoldFilter(plan.AudioSourceLayout); filter != "" {
		arguments = append(arguments, "-af", filter)
	} else if plan.AudioChannelLayout != "" {
		arguments = append(arguments, "-af", "aformat=channel_layouts="+plan.AudioChannelLayout)
	}
	return arguments
}
