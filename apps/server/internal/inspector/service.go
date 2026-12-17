package inspector

import (
	"bytes"
	"context"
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
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/assetstore"
	"github.com/Velvet-Project/velvet-server/internal/mediaexec"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

const maxProbeOutputBytes = 4 << 20

// defaultPollInterval is how often an otherwise idle inspector looks for work
// it was not told about. It matches the job service's recovery pass, so an
// idle server scans no more often than that safety net.
const defaultPollInterval = 5 * time.Second

type Config struct {
	AssetStore  *assetstore.Store
	RuntimeRoot string
	Path        string
	Concurrency int
	Timeout     time.Duration
	// PollInterval is how often one worker looks for missed work; zero means
	// defaultPollInterval.
	PollInterval time.Duration
}

type Repository interface {
	ClaimPendingInspection(context.Context) (storage.InspectionWork, error)
	CompleteInspection(context.Context, storage.InspectionResult) error
	FailInspection(context.Context, string, string, string) error
	// DeferInspection returns a running inspection to pending until a time,
	// without using one of its attempts.
	DeferInspection(context.Context, string, storage.InspectionDeferral) error
}

type Service struct {
	repository Repository
	config     Config
	ctx        context.Context
	cancel     context.CancelFunc
	wake       chan struct{}
	claimMutex sync.Mutex
	waiters    sync.WaitGroup
	available  atomic.Bool
	// ffprobeMutex guards the FFprobe-missing backoff: while FFprobe is
	// missing, workers claim nothing before ffprobeRetryAt.
	ffprobeMutex   sync.Mutex
	ffprobeMissing int
	ffprobeRetryAt time.Time
	failureMutex   sync.Mutex
	notifyMutex    sync.Mutex
	inspected      func(string)
	failures       []error
}

type Capabilities struct {
	Configured                   bool
	Available                    bool
	MaxConcurrency               int
	Timeout                      time.Duration
	HardwareAccelerationRequired bool
}

func New(repository Repository, configuration Config) *Service {
	ctx, cancel := context.WithCancel(context.Background())
	service := &Service{
		repository: repository,
		config:     configuration,
		ctx:        ctx,
		cancel:     cancel,
		wake:       make(chan struct{}, max(configuration.Concurrency, 1)),
	}
	if strings.TrimSpace(configuration.Path) != "" {
		_, err := exec.LookPath(configuration.Path)
		service.available.Store(err == nil)
		if err == nil {
			// Inspections a previous run held for a missing FFprobe wait no longer:
			// it is here now, and the next poll claims them.
			service.releaseFFprobeHolds(false)
		}
	}
	if strings.TrimSpace(configuration.Path) == "" || configuration.Concurrency < 1 || configuration.Timeout <= 0 {
		return service
	}
	if service.config.PollInterval <= 0 {
		service.config.PollInterval = defaultPollInterval
	}
	for range configuration.Concurrency {
		service.waiters.Add(1)
		go service.worker()
	}
	service.waiters.Add(1)
	go service.poll()
	return service
}

func (service *Service) Capabilities() Capabilities {
	return Capabilities{
		Configured: strings.TrimSpace(service.config.Path) != "", Available: service.available.Load(),
		MaxConcurrency: service.config.Concurrency, Timeout: service.config.Timeout,
		HardwareAccelerationRequired: false,
	}
}

func (service *Service) Ready(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := service.ctx.Err(); err != nil {
		return errors.New("media inspection service is closed")
	}
	if strings.TrimSpace(service.config.Path) != "" {
		// Looked up on every check: a binary removed since startup is seen.
		_, err := exec.LookPath(service.config.Path)
		service.available.Store(err == nil)
		if err != nil {
			return errors.New("media inspection runtime is unavailable")
		}
	}
	return nil
}

// WaitingForFFprobe reports inspections held back because FFprobe is
// missing: one was deferred for it and it is still missing.
func (service *Service) WaitingForFFprobe(context.Context) bool {
	service.ffprobeMutex.Lock()
	missing := service.ffprobeMissing > 0
	service.ffprobeMutex.Unlock()
	if !missing {
		return false
	}
	_, err := exec.LookPath(service.config.Path)
	return err != nil
}

// ffprobeTurn reports whether a worker may claim now. FFprobe is looked up
// first. While it is found every worker claims, and when it comes back after
// being missing, the inspections held for it are released at once. While it
// is missing, one claim per round: the first worker past the round's time
// reserves the next round before it claims, so a round claims one file
// whatever the concurrency.
//
// A reserved round is given back (undo) when its claim finds nothing or
// fails, so only a real deferral advances the backoff.
func (service *Service) ffprobeTurn() (bool, func()) {
	_, lookErr := exec.LookPath(service.config.Path)
	service.ffprobeMutex.Lock()
	if lookErr == nil {
		returned := service.ffprobeMissing > 0
		service.ffprobeMissing, service.ffprobeRetryAt = 0, time.Time{}
		service.ffprobeMutex.Unlock()
		if returned {
			service.releaseFFprobeHolds(true)
		}
		return true, nil
	}
	defer service.ffprobeMutex.Unlock()
	now := mediaPathResolver.now()
	if now.Before(service.ffprobeRetryAt) {
		return false, nil
	}
	previousMissing, previousRetryAt := service.ffprobeMissing, service.ffprobeRetryAt
	service.reserveFFprobeRound(now)
	reservedMissing, reservedRetryAt := service.ffprobeMissing, service.ffprobeRetryAt
	return true, func() {
		service.ffprobeMutex.Lock()
		defer service.ffprobeMutex.Unlock()
		if service.ffprobeMissing == reservedMissing && service.ffprobeRetryAt.Equal(reservedRetryAt) {
			service.ffprobeMissing, service.ffprobeRetryAt = previousMissing, previousRetryAt
		}
	}
}

// reserveFFprobeRound starts the next round without FFprobe: 3 minutes,
// doubling each round to 6 hours. The caller holds ffprobeMutex.
func (service *Service) reserveFFprobeRound(now time.Time) {
	service.ffprobeRetryAt = now.Add(deferralBackoff(service.ffprobeMissing))
	service.ffprobeMissing++
}

// ffprobeMissingWait is how long an inspection that found FFprobe missing
// waits: until the round's end. It never counts toward a file's deferrals.
func (service *Service) ffprobeMissingWait() time.Duration {
	service.ffprobeMutex.Lock()
	defer service.ffprobeMutex.Unlock()
	now := mediaPathResolver.now()
	if !now.Before(service.ffprobeRetryAt) {
		service.reserveFFprobeRound(now) // FFprobe went missing after this claim's turn
	}
	return service.ffprobeRetryAt.Sub(now)
}

// deferralReleaser makes inspections deferred with a code claimable at once.
type deferralReleaser interface {
	ReleaseDeferredInspections(context.Context, string) (int64, error)
}

// releaseFFprobeHolds makes the inspections held for FFprobe claimable now,
// and wakes the workers when asked.
func (service *Service) releaseFFprobeHolds(wake bool) {
	if releaser, ok := service.repository.(deferralReleaser); ok {
		if _, err := releaser.ReleaseDeferredInspections(service.ctx, "ffprobe_unavailable"); err != nil {
			slog.Warn("release inspections held for FFprobe", "error", err)
		}
	}
	if wake {
		service.Notify()
	}
}

func (service *Service) ffprobeFound() {
	service.ffprobeMutex.Lock()
	service.ffprobeMissing, service.ffprobeRetryAt = 0, time.Time{}
	service.ffprobeMutex.Unlock()
}

// SetInspectedNotifier registers a function called with the blob of each
// stored inspection, since a stored inspection can add a rendition that needs
// generated presentation assets and a pHash.
func (service *Service) SetInspectedNotifier(notify func(string)) {
	service.notifyMutex.Lock()
	service.inspected = notify
	service.notifyMutex.Unlock()
}

func (service *Service) Notify() {
	if strings.TrimSpace(service.config.Path) == "" {
		return
	}
	for range service.config.Concurrency {
		select {
		case service.wake <- struct{}{}:
		default:
			return
		}
	}
}

func (service *Service) Close() error {
	service.cancel()
	service.waiters.Wait()
	service.failureMutex.Lock()
	defer service.failureMutex.Unlock()
	return errors.Join(service.failures...)
}

func (service *Service) worker() {
	defer service.waiters.Done()
	for {
		select {
		case <-service.ctx.Done():
			return
		case <-service.wake:
			service.drain()
		}
	}
}

// poll wakes one worker every poll interval. Notifications keep discovery
// responsive; polling recovers missed wakes, transient claim failures and
// sources re-enabled without another scan. A worker that finds work wakes
// another (see drain), so an idle inspector makes one claim per interval
// whatever its concurrency.
func (service *Service) poll() {
	defer service.waiters.Done()
	ticker := time.NewTicker(service.config.PollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-service.ctx.Done():
			return
		case <-ticker.C:
			service.wakeOne()
		}
	}
}

func (service *Service) wakeOne() {
	select {
	case service.wake <- struct{}{}:
	default:
	}
}

func (service *Service) drain() {
	for service.ctx.Err() == nil {
		turn, undoRound := service.ffprobeTurn()
		if !turn {
			return // FFprobe is missing: nothing is claimed until its backoff passes
		}
		service.claimMutex.Lock()
		work, err := service.repository.ClaimPendingInspection(service.ctx)
		service.claimMutex.Unlock()
		if err != nil && undoRound != nil {
			undoRound() // nothing was claimed: the round is not spent
		}
		if errors.Is(err, storage.ErrInspectionNotFound) || errors.Is(err, context.Canceled) {
			return
		}
		if err != nil {
			slog.Error("claim media inspection", "error", err)
			service.recordFailure(fmt.Errorf("claim media inspection: %w", err))
			return
		}
		// There is work, so an idle worker may find more.
		service.wakeOne()
		result, failure := service.inspect(work)
		if service.ctx.Err() != nil {
			// Shutting down: the claim's attempt is given back (a canceled
			// deferral), recorded with a short detached context since the
			// service's own is done.
			ctx, cancel := context.WithTimeout(context.WithoutCancel(service.ctx), shutdownPersistTimeout)
			interrupted := canceledFailure
			if err := service.persistFailureWith(ctx, work, &interrupted); err != nil {
				slog.Warn("record interrupted media inspection", "error", err)
			}
			cancel()
			return
		}
		if failure != nil {
			if err := service.persistFailure(work, failure); err != nil {
				slog.Error("persist media inspection failure", "error", err)
				service.recordFailure(err)
			}
			continue
		}
		if err := service.persistResult(result); err != nil {
			slog.Error("persist media inspection", "error", err)
			service.recordFailure(err)
			continue
		}
		service.notifyMutex.Lock()
		inspected := service.inspected
		service.notifyMutex.Unlock()
		if inspected != nil {
			inspected(result.BlobID)
		}
	}
}

func (service *Service) persistResult(result storage.InspectionResult) error {
	service.ffprobeFound()
	var err error
	for range 3 {
		err = service.repository.CompleteInspection(service.ctx, result)
		if err == nil || service.ctx.Err() != nil {
			return err
		}
	}
	return fmt.Errorf("persist completed media inspection: %w", err)
}

// Deferrals. A failure that is not the
// file's returns its inspection to pending without using an attempt, and the
// worker claims other files meanwhile:
//   - mount_stalled: the file's mount is not answering. Consecutive ones are
//     counted and back off, stalledMountCooldown doubling each time up to
//     maxDeferralBackoff; after maxConsecutiveDeferrals in a row, FFprobe
//     timing out on the file is taken as the file's again and spends an
//     attempt, so a mount that only reads slowly cannot defer a file forever.
//   - ffprobe_unavailable: FFprobe is missing on this server.
//   - canceled: the server is shutting down.
//
// The last two are the server's condition, not counted, and retried after
// stalledMountCooldown. A successful inspection resets the count.
const (
	maxConsecutiveDeferrals = 10
	maxDeferralBackoff      = 6 * time.Hour
)

func isDeferral(code string) bool {
	return code == "mount_stalled" || code == "ffprobe_unavailable" || code == "canceled"
}

// deferralBackoff is how long a file deferred deferrals times in a row waits.
func deferralBackoff(deferrals int) time.Duration {
	wait := stalledMountCooldown
	for range deferrals {
		wait *= 2
		if wait >= maxDeferralBackoff {
			return maxDeferralBackoff
		}
	}
	return wait
}

var canceledFailure = inspectionFailure{code: "canceled",
	message: "The inspection was interrupted; it is tried again later."}

// shutdownPersistTimeout bounds recording an inspection interrupted by shutdown.
const shutdownPersistTimeout = 2 * time.Second

func (service *Service) persistFailure(work storage.InspectionWork, failure *inspectionFailure) error {
	return service.persistFailureWith(service.ctx, work, failure)
}

func (service *Service) persistFailureWith(ctx context.Context, work storage.InspectionWork,
	failure *inspectionFailure) error {
	var deferral storage.InspectionDeferral
	if isDeferral(failure.code) {
		wait := stalledMountCooldown
		switch failure.code {
		case "mount_stalled":
			wait = deferralBackoff(work.Deferrals)
		case "ffprobe_unavailable":
			wait = service.ffprobeMissingWait()
		}
		deferral = storage.InspectionDeferral{Code: failure.code, Message: failure.message,
			Until: mediaPathResolver.now().Add(wait), Counted: failure.code == "mount_stalled"}
	}
	var err error
	for range 3 {
		if deferral.Code != "" {
			err = service.repository.DeferInspection(ctx, work.BlobID, deferral)
		} else {
			err = service.repository.FailInspection(ctx, work.BlobID, failure.code, failure.message)
		}
		if err == nil || ctx.Err() != nil {
			return err
		}
	}
	return fmt.Errorf("persist failed media inspection: %w", err)
}

func (service *Service) recordFailure(err error) {
	if err == nil || errors.Is(err, context.Canceled) {
		return
	}
	service.failureMutex.Lock()
	// Periodic recovery must not retain an unbounded history during an outage.
	// Keep the latest diagnostics; individual failures are still logged above.
	if len(service.failures) == 32 {
		copy(service.failures, service.failures[1:])
		service.failures = service.failures[:31]
	}
	service.failures = append(service.failures, err)
	service.failureMutex.Unlock()
}

type inspectionFailure struct {
	code    string
	message string
}

func (service *Service) inspect(work storage.InspectionWork) (storage.InspectionResult, *inspectionFailure) {
	ctx, cancel := context.WithTimeout(service.ctx, service.config.Timeout)
	defer cancel()
	return service.inspectLocations(mediaexec.WithThreadLimit(ctx, mediaexec.BackgroundThreadCap), work)
}

// inspectLocations tries a file's locations in turn until one is inspected.
// When none is, any deferral wins over every failure, a stalled mount first:
// the file is deferred, not failed, since that replica may be fine.
// FFprobe missing ends the loop at once, but still
// does not erase an earlier deferral.
func (service *Service) inspectLocations(ctx context.Context,
	work storage.InspectionWork) (storage.InspectionResult, *inspectionFailure) {
	var failure, deferred *inspectionFailure
	for _, location := range work.Locations {
		result, candidate := service.inspectLocation(ctx, work, location)
		if candidate == nil {
			return result, nil
		}
		if isDeferral(candidate.code) {
			if deferred == nil || candidate.code == "mount_stalled" {
				deferred = candidate
			}
		} else {
			failure = candidate
		}
		if ctx.Err() != nil || candidate.code == "ffprobe_unavailable" {
			break
		}
	}
	if deferred != nil {
		return storage.InspectionResult{}, deferred
	}
	if failure == nil {
		failure = &inspectionFailure{code: "invalid_location", message: "No available media location could be inspected safely."}
	}
	return storage.InspectionResult{}, failure
}

// ProbeNominalFrameRate probes a completed inspection's file again for its
// nominal frame rate (FFprobe r_frame_rate) only, for one recorded before the
// nominal rate was. Nothing else is stored. It
// returns "" when the file has no nominal rate.
func (service *Service) ProbeNominalFrameRate(ctx context.Context, work storage.InspectionWork) (string, error) {
	if strings.TrimSpace(service.config.Path) == "" || service.config.Timeout <= 0 {
		return "", errors.New("FFprobe is not configured")
	}
	ctx, cancel := context.WithTimeout(ctx, service.config.Timeout)
	defer cancel()
	if len(work.Locations) == 0 {
		return "", errors.New("no available media location could be probed")
	}
	result, failure := service.inspectLocations(ctx, work)
	if failure == nil {
		return result.NominalFrameRate, nil
	}
	if isDeferral(failure.code) {
		return "", ProbeDeferredError{Code: failure.code}
	}
	return "", fmt.Errorf("probe nominal frame rate: %s", failure.code)
}

func (service *Service) inspectLocation(ctx context.Context, work storage.InspectionWork,
	location storage.InspectionLocation) (storage.InspectionResult, *inspectionFailure) {
	blobID := work.BlobID
	mediaPath, err := resolveMediaPathWithin(ctx, location.SourceRoot, location.RelativePath)
	if errors.Is(err, context.Canceled) {
		failure := canceledFailure
		return storage.InspectionResult{}, &failure
	}
	// A path lookup that outlived its caller, or was refused, is the mount not
	// answering, not the file: transient.
	if (errors.Is(err, errMountStalled) || errors.Is(err, context.DeadlineExceeded) || mountIOError(err)) &&
		!assetstore.IsRemoteSource(location.SourceRoot) {
		return storage.InspectionResult{}, &inspectionFailure{code: "mount_stalled",
			message: "The media's storage is not answering; it is tried again later."}
	}
	if ctx.Err() == context.DeadlineExceeded {
		return storage.InspectionResult{}, &inspectionFailure{code: "timeout", message: "Technical media inspection timed out."}
	}
	if assetstore.IsRemoteSource(location.SourceRoot) {
		root := service.config.RuntimeRoot
		if root == "" {
			root = os.TempDir()
		}
		var cleanup func()
		mediaPath, cleanup, err = service.config.AssetStore.Materialize(ctx, location.SourceRoot, location.RelativePath, root)
		if err != nil {
			return storage.InspectionResult{}, &inspectionFailure{code: "asset_storage_unavailable", message: "Managed artwork storage could not provide the inspection input."}
		}
		defer cleanup()
	}
	if err != nil {
		return storage.InspectionResult{}, &inspectionFailure{code: "invalid_location", message: "The media location could not be inspected safely."}
	}
	command := mediaexec.FFprobe(ctx, service.config.Path, "-v", "error", "-print_format", "json",
		"-show_format", "-show_streams", mediaPath)
	output := &limitedBuffer{limit: maxProbeOutputBytes}
	command.Stdout = output
	var diagnostic probeDiagnostic
	command.Stderr = &diagnostic
	err = command.Run()
	if errors.Is(ctx.Err(), context.Canceled) {
		failure := canceledFailure
		return storage.InspectionResult{}, &failure
	}
	if ctx.Err() == context.DeadlineExceeded {
		if !assetstore.IsRemoteSource(location.SourceRoot) && work.Deferrals < maxConsecutiveDeferrals &&
			!service.mountAnswers(location.SourceRoot, mediaPath) {
			return storage.InspectionResult{}, &inspectionFailure{code: "mount_stalled",
				message: "The media's storage is not answering; it is tried again later."}
		}
		return storage.InspectionResult{}, &inspectionFailure{code: "timeout", message: "Technical media inspection timed out."}
	}
	if errors.Is(err, exec.ErrNotFound) || os.IsNotExist(err) {
		return storage.InspectionResult{}, &inspectionFailure{code: "ffprobe_unavailable", message: "FFprobe is not available on this server."}
	}
	if errors.Is(err, errProbeOutputTooLarge) {
		return storage.InspectionResult{}, &inspectionFailure{code: "output_too_large", message: "FFprobe returned more metadata than Velvet can safely process."}
	}
	if err != nil {
		return storage.InspectionResult{}, diagnostic.failure()
	}
	result, err := parseProbeOutput(blobID, output.Bytes())
	if err != nil {
		return storage.InspectionResult{}, &inspectionFailure{code: "invalid_output", message: "FFprobe returned invalid technical metadata."}
	}
	return result, nil
}

// FFprobe reaching its deadline on a file whose path resolved is either the
// file (it is broken, or slow to parse) or its mount (it stopped answering
// mid-read). mountAnswers tells them apart: it
// reads a sample of the file within mountCheckTimeout, on a resolver slot of
// its mount, so a read that blocks is accounted as a stuck lookup and stalls
// the mount like any other. A mount that reads back is answering, and the
// timeout is the file's: it fails and spends an attempt, so a broken file is
// never deferred forever.
var mountCheckTimeout = 5 * time.Second

// mediaSampleBytes is how much of a file the mount check reads, from its end
// (the part least likely to be cached by the probe that just ran).
const mediaSampleBytes = 64 << 10

// sampleMediaFile reads a sample of a media file; tests replace it.
var sampleMediaFile = readMediaSample

func readMediaSample(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	offset := max(info.Size()-mediaSampleBytes, 0)
	_, err = file.ReadAt(make([]byte, mediaSampleBytes), offset)
	if errors.Is(err, io.EOF) {
		err = nil
	}
	return err
}

func (service *Service) mountAnswers(root, mediaPath string) bool {
	ctx, cancel := context.WithTimeout(service.ctx, mountCheckTimeout)
	defer cancel()
	sample := sampleMediaFile
	_, err := runOnMount(ctx, root, func() (string, error) { return "", sample(mediaPath) })
	return !mountNotAnswering(err)
}

// mountNotAnswering reports a mount check that says nothing about the file:
// the mount is stalled or did not answer in time, the read failed the way a
// network mount fails (mountIOError), or the server is shutting down.
func mountNotAnswering(err error) bool {
	return errors.Is(err, errMountStalled) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, context.Canceled) || mountIOError(err)
}

// mountIOError reports an error a failing network mount gives: timed out,
// I/O error, stale handle, or the platform's own (platformMountError). An
// operation on a mount that fails so cools the mount down for
// stalledMountCooldown.
func mountIOError(err error) bool {
	return errors.Is(err, syscall.ETIMEDOUT) || errors.Is(err, syscall.EIO) || errors.Is(err, syscall.ESTALE) ||
		platformMountError(err)
}

var errProbeOutputTooLarge = errors.New("FFprobe output exceeds limit")

type limitedBuffer struct {
	buffer bytes.Buffer
	limit  int
}

func (buffer *limitedBuffer) Write(value []byte) (int, error) {
	remaining := buffer.limit - buffer.buffer.Len()
	if remaining <= 0 {
		return 0, errProbeOutputTooLarge
	}
	if len(value) > remaining {
		_, _ = buffer.buffer.Write(value[:remaining])
		return remaining, errProbeOutputTooLarge
	}
	return buffer.buffer.Write(value)
}

func (buffer *limitedBuffer) Bytes() []byte {
	return buffer.buffer.Bytes()
}

type probeDocument struct {
	Format struct {
		Name     string `json:"format_name"`
		Duration string `json:"duration"`
		BitRate  string `json:"bit_rate"`
	} `json:"format"`
	Streams []struct {
		CodecType      string            `json:"codec_type"`
		CodecName      string            `json:"codec_name"`
		Profile        string            `json:"profile"`
		Level          json.Number       `json:"level"`
		Duration       string            `json:"duration"`
		Width          int64             `json:"width"`
		Height         int64             `json:"height"`
		BitRate        string            `json:"bit_rate"`
		AverageRate    string            `json:"avg_frame_rate"`
		RealRate       string            `json:"r_frame_rate"`
		Channels       int64             `json:"channels"`
		ChannelLayout  string            `json:"channel_layout"`
		PixelFormat    string            `json:"pix_fmt"`
		ColorTransfer  string            `json:"color_transfer"`
		ColorPrimaries string            `json:"color_primaries"`
		ColorSpace     string            `json:"color_space"`
		ColorRange     string            `json:"color_range"`
		BitsPerSample  string            `json:"bits_per_raw_sample"`
		Tags           map[string]string `json:"tags"`
		Disposition    struct {
			Default     int `json:"default"`
			AttachedPic int `json:"attached_pic"`
		} `json:"disposition"`
		SideData []struct {
			Type       string `json:"side_data_type"`
			Rotation   *int   `json:"rotation"`
			Projection string `json:"projection"`
			// The Dolby Vision configuration record.
			DVProfile       *int64 `json:"dv_profile"`
			DVLevel         *int64 `json:"dv_level"`
			DVCompatibility *int64 `json:"dv_bl_signal_compatibility_id"`
		} `json:"side_data_list"`
	} `json:"streams"`
}

func parseProbeOutput(blobID string, output []byte) (storage.InspectionResult, error) {
	var document probeDocument
	decoder := json.NewDecoder(bytes.NewReader(output))
	if err := decoder.Decode(&document); err != nil {
		return storage.InspectionResult{}, fmt.Errorf("decode FFprobe output: %w", err)
	}
	result := storage.InspectionResult{BlobID: blobID, Container: document.Format.Name, Audio: make([]storage.AudioStream, 0),
		DolbyVisionProfile: -1, DolbyVisionLevel: -1, DolbyVisionCompatibility: -1}
	formatDuration, formatErr := parseProbeSeconds(document.Format.Duration)
	if document.Format.Duration != "" && formatErr != nil {
		return storage.InspectionResult{}, errors.New("invalid FFprobe duration")
	}
	var videoDuration float64
	var videoDurationOK bool
	result.Bitrate = parseProbeBitrate(document.Format.BitRate)
	for _, stream := range document.Streams {
		switch stream.CodecType {
		case "video":
			// Embedded artwork can precede the movie in MP4 stream order.
			if stream.Disposition.AttachedPic != 0 {
				continue
			}
			if stream.Width < 0 || stream.Height < 0 {
				return storage.InspectionResult{}, errors.New("invalid FFprobe video dimensions")
			}
			if result.VideoCodec != "" {
				continue
			}
			result.VideoCodec = stream.CodecName
			result.VideoProfile = strings.TrimSpace(stream.Profile)
			// FFprobe reports -99 when the stream carries no level.
			if level := stream.Level.String(); level != "" && !strings.HasPrefix(level, "-") {
				result.VideoLevel = level
			}
			result.Width = stream.Width
			result.Height = stream.Height
			// Display matrices supersede the legacy rotate tag. Apply once.
			rotation, _ := strconv.Atoi(firstTag(stream.Tags, "rotate", "ROTATE"))
			for _, side := range stream.SideData {
				if side.Type == "Display Matrix" && side.Rotation != nil {
					rotation = *side.Rotation
					break
				}
			}
			if rotation%180 == 90 || rotation%180 == -90 {
				result.Width, result.Height = result.Height, result.Width
			}
			if seconds, err := parseProbeSeconds(stream.Duration); err == nil && seconds > 0 {
				videoDuration, videoDurationOK = seconds, true
			}
			if result.Bitrate == 0 {
				result.Bitrate = parseProbeBitrate(stream.BitRate)
			}
			result.FrameRate = stream.AverageRate
			if result.FrameRate == "" || result.FrameRate == "0/0" {
				result.FrameRate = stream.RealRate
			}
			// The nominal rate, which a variable frame rate file reaches though its
			// average is lower.
			result.NominalFrameRate = stream.RealRate
			result.Projection = firstTag(stream.Tags, "projection", "PROJECTION")
			result.StereoMode = firstTag(stream.Tags, "stereo_mode", "STEREO_MODE")
			result.BitDepth = probeBitDepth(stream.BitsPerSample, stream.PixelFormat)
			result.ChromaSubsampling = probeChromaSubsampling(stream.PixelFormat)
			result.Colour = storage.VideoColour{Primaries: probeColourName(stream.ColorPrimaries),
				Transfer: probeColourName(stream.ColorTransfer), Matrix: probeColourName(stream.ColorSpace),
				Range: probeColourName(stream.ColorRange)}
			switch strings.ToLower(stream.ColorTransfer) {
			case "smpte2084":
				result.HDRFormat = "hdr10"
			case "arib-std-b67":
				result.HDRFormat = "hlg"
			}
			for _, sideData := range stream.SideData {
				if strings.Contains(strings.ToLower(sideData.Type), "dovi") {
					result.HDRFormat = "dolby_vision"
					result.DolbyVisionProfile = boundedProbeInt(sideData.DVProfile, 0, 20)
					result.DolbyVisionLevel = boundedProbeInt(sideData.DVLevel, 0, 20)
					result.DolbyVisionCompatibility = boundedProbeInt(sideData.DVCompatibility, 0, 15)
				}
				if result.Projection == "" && sideData.Projection != "" {
					result.Projection = sideData.Projection
				}
			}
		case "audio":
			if stream.Channels < 0 {
				return storage.InspectionResult{}, errors.New("invalid FFprobe audio channel count")
			}
			result.Audio = append(result.Audio, storage.AudioStream{
				Codec: stream.CodecName, Channels: stream.Channels, ChannelLayout: stream.ChannelLayout,
				Language: firstTag(stream.Tags, "language", "LANGUAGE"), Bitrate: parseProbeBitrate(stream.BitRate),
				Title: firstTag(stream.Tags, "title", "TITLE"), Default: stream.Disposition.Default == 1,
			})
		case "subtitle":
			if result.SubtitleCodec == "" {
				result.SubtitleCodec = stream.CodecName
			}
		}
	}
	result.DurationMS = chooseMediaDurationMS(formatDuration, formatErr == nil && document.Format.Duration != "", videoDuration, videoDurationOK)
	return result, nil
}

func parseProbeSeconds(value string) (float64, error) {
	if strings.TrimSpace(value) == "" {
		return 0, errors.New("missing duration")
	}
	duration, err := strconv.ParseFloat(value, 64)
	milliseconds := duration * 1000
	if err != nil || duration < 0 || math.IsNaN(duration) || math.IsInf(duration, 0) ||
		milliseconds >= float64(math.MaxInt64) {
		return 0, errors.New("invalid duration")
	}
	return duration, nil
}

// chooseMediaDurationMS keeps the container duration unless a video stream
// shows that duration was inflated by another stream, such as a bogus audio length.
func chooseMediaDurationMS(formatSeconds float64, formatOK bool, videoSeconds float64, videoOK bool) int64 {
	if videoOK && (!formatOK || (formatSeconds > videoSeconds*2 && formatSeconds-videoSeconds > 30)) {
		return int64(math.Round(videoSeconds * 1000))
	}
	if formatOK {
		return int64(math.Round(formatSeconds * 1000))
	}
	return 0
}

func parseProbeBitrate(value string) int64 {
	value = strings.TrimSpace(value)
	if value == "" || strings.EqualFold(value, "N/A") {
		return 0
	}
	parsed, err := strconv.ParseInt(value, 10, 64)
	if err != nil || parsed <= 0 {
		return 0
	}
	return parsed
}

func probeBitDepth(value, pixelFormat string) int64 {
	if parsed, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64); err == nil && parsed >= 1 && parsed <= 64 {
		return parsed
	}
	format := strings.ToLower(pixelFormat)
	for _, depth := range []int64{16, 14, 12, 10, 9, 8} {
		if strings.Contains(format, fmt.Sprintf("p%d", depth)) {
			return depth
		}
	}
	return 0
}

// probeChromaSubsampling reads the chroma subsampling from a pixel format
// ("yuv420p10le" is 420); empty when the format does not say.
func probeChromaSubsampling(pixelFormat string) string {
	format := strings.ToLower(strings.TrimSpace(pixelFormat))
	switch {
	case format == "":
		return ""
	// 4:1:1 (yuv411p, uyyvyy411) and 4:1:0 have no value in the API: unknown.
	case strings.Contains(format, "411") || strings.Contains(format, "410p"):
		return ""
	case strings.Contains(format, "444") || strings.HasPrefix(format, "gbr") || strings.HasPrefix(format, "rgb") ||
		strings.HasPrefix(format, "nv24") || strings.HasPrefix(format, "nv42") || strings.HasPrefix(format, "p41") ||
		strings.HasPrefix(format, "y410") || strings.HasPrefix(format, "y412") || strings.HasPrefix(format, "ayuv") ||
		strings.HasPrefix(format, "vuya") ||
		strings.HasPrefix(format, "xv3"):
		return "444"
	case strings.Contains(format, "422") || strings.HasPrefix(format, "nv16") || strings.HasPrefix(format, "nv61") ||
		strings.HasPrefix(format, "nv20") || strings.HasPrefix(format, "p21") || strings.HasPrefix(format, "y21") ||
		strings.HasPrefix(format, "yuyv") || strings.HasPrefix(format, "uyvy") || strings.HasPrefix(format, "yvyu"):
		return "422"
	// Semi-planar 4:2:0: NV12/NV21 (8-bit), P010/P012/P016 (high bit depth).
	case strings.Contains(format, "420") || strings.HasPrefix(format, "nv12") || strings.HasPrefix(format, "nv21") ||
		strings.HasPrefix(format, "p01"):
		return "420"
	case strings.HasPrefix(format, "gray"):
		return "400"
	default:
		return ""
	}
}

// probeColourName keeps FFprobe's color property name ("bt2020nc",
// "smpte2084", "tv"); "unknown", "reserved" and odd values are empty.
func probeColourName(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" || value == "unknown" || value == "reserved" || len(value) > 24 {
		return ""
	}
	for _, character := range value {
		if !(character >= 'a' && character <= 'z' || character >= '0' && character <= '9' || character == '-' ||
			character == '_') {
			return ""
		}
	}
	return value
}

// boundedProbeInt is an optional FFprobe integer within its defined range;
// -1 means absent or out of range.
func boundedProbeInt(value *int64, minimum, maximum int64) int64 {
	if value == nil || *value < minimum || *value > maximum {
		return -1
	}
	return *value
}

func firstTag(tags map[string]string, names ...string) string {
	for _, name := range names {
		if value := strings.TrimSpace(tags[name]); value != "" {
			return value
		}
	}
	return ""
}

// resolveMediaPath resolves a media path inside its source (safeMediaPath);
// tests replace it.
var resolveMediaPath = safeMediaPath

// Resolving a media path follows symlinks on the source's mount, and a dead
// network mount can block that forever, together with the OS thread doing it.
// Lookups are accounted per mount
// (mountOfRoot):
//   - at most mediaPathResolverSlots run at once, and at most
//     mediaPathResolverSlotsPerMount on one mount, so one dead mount never
//     holds the whole pool; a slot is freed only when its lookup returns,
//     not when its caller gives up;
//   - a mount is stalled while any lookup on it has outlived its caller and
//     is still blocked, and is skipped until such a lookup returns; a stuck
//     lookup that then fails adds stalledMountCooldown;
//   - a lookup that finished as its caller gave up counts as finished.
//
// A lookup on a stalled mount fails at once with errMountStalled, starting no
// thread. One that finds its mount's share or the pool taken by lookups that
// will return waits for a slot (within its context); one that finds the whole
// pool taken by stuck lookups fails at once too.
const (
	mediaPathResolverSlots         = 4
	mediaPathResolverSlotsPerMount = 2
	stalledMountCooldown           = 3 * time.Minute
)

// errMountStalled reports a lookup refused because its mount is not answering.
var errMountStalled = errors.New("media mount is not answering")

type mountLookups struct {
	inflight int       // lookups running on this mount
	stuck    int       // of those, how many outlived their callers
	cooldown time.Time // after a stuck lookup failed
}

var mediaPathResolver = struct {
	mutex   sync.Mutex
	total   int // lookups running
	stuck   int // of those, how many outlived their callers
	mounts  map[string]*mountLookups
	now     func() time.Time
	changed chan struct{} // closed and replaced whenever a slot frees
}{mounts: map[string]*mountLookups{}, now: time.Now, changed: make(chan struct{})}

// lookupGivenUpForTest, when set, runs as a caller gives up on its lookup,
// before it looks at whether the lookup finished; tests use it to make the
// lookup finish first.
var lookupGivenUpForTest func()

// resolveMediaPathWithin resolves a media path under the inspection's
// context, on a resolver slot of its mount (see above). A lookup that succeeds
// also records, on its slot, which symlinks inside mounts its locator goes
// through (learnLinks), so later lookups read them to find the mount.
func resolveMediaPathWithin(ctx context.Context, root, relativePath string) (string, error) {
	resolve := resolveMediaPath
	return runOnMount(ctx, root, func() (string, error) {
		path, err := resolve(root, relativePath)
		if err == nil {
			// A network-mount error while learning the links cools the mount
			// down like any other operation on it.
			if learnErr := learnLinks(root); learnErr != nil {
				return "", learnErr
			}
		}
		return path, err
	})
}

// runOnMount runs one operation that touches root's mount, on a resolver
// slot of that mount (see above).
func runOnMount(ctx context.Context, root string, operation func() (string, error)) (string, error) {
	return runOnMountKey(ctx, mountOf(ctx, root), operation)
}

// runOnMountKey runs one operation on a resolver slot of the mount keyed mount.
func runOnMountKey(ctx context.Context, mount string, operation func() (string, error)) (string, error) {
	resolver := &mediaPathResolver
	var state *mountLookups
	for {
		resolver.mutex.Lock()
		state = resolver.mounts[mount]
		if state == nil {
			state = &mountLookups{}
			resolver.mounts[mount] = state
		}
		if state.stuck > 0 || resolver.now().Before(state.cooldown) ||
			(resolver.total >= mediaPathResolverSlots && resolver.stuck >= resolver.total) {
			resolver.mutex.Unlock()
			return "", errMountStalled
		}
		if state.inflight < mediaPathResolverSlotsPerMount && resolver.total < mediaPathResolverSlots {
			break
		}
		changed := resolver.changed
		resolver.mutex.Unlock()
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-changed:
		}
	}
	state.inflight++
	resolver.total++
	var finished, abandoned bool
	resolver.mutex.Unlock()

	type resolved struct {
		path string
		err  error
	}
	done := make(chan resolved, 1)
	go func() {
		path, err := operation()
		resolver.mutex.Lock()
		finished = true
		state.inflight--
		resolver.total--
		close(resolver.changed)
		resolver.changed = make(chan struct{})
		if abandoned {
			state.stuck--
			resolver.stuck--
			if err != nil {
				state.cooldown = resolver.now().Add(stalledMountCooldown)
			}
		}
		if mountIOError(err) {
			// The mount answered with a network-mount failure: skip it for a while.
			state.cooldown = resolver.now().Add(stalledMountCooldown)
		}
		if state.inflight == 0 && state.stuck == 0 && !resolver.now().Before(state.cooldown) &&
			resolver.mounts[mount] == state {
			delete(resolver.mounts, mount)
		}
		resolver.mutex.Unlock()
		done <- resolved{path, err}
	}()
	select {
	case result := <-done:
		return result.path, result.err
	case <-ctx.Done():
		if lookupGivenUpForTest != nil {
			lookupGivenUpForTest()
		}
		resolver.mutex.Lock()
		if finished {
			// It finished as its caller gave up: use it, and never call the mount stalled.
			resolver.mutex.Unlock()
			result := <-done
			return result.path, result.err
		}
		abandoned = true
		state.stuck++
		resolver.stuck++
		// Lookups waiting for this mount's slot see it stalled now.
		close(resolver.changed)
		resolver.changed = make(chan struct{})
		resolver.mutex.Unlock()
		return "", ctx.Err()
	}
}

// ProbeDeferredError is a probe that could not run now (its mount is not
// answering): nothing about the file is known and nothing is recorded; it is
// tried again later. Temporary reports that.
type ProbeDeferredError struct{ Code string }

func (err ProbeDeferredError) Error() string { return "probe deferred: " + err.Code }

// Temporary reports that the probe may succeed later.
func (ProbeDeferredError) Temporary() bool { return true }

func safeMediaPath(root, relativePath string) (string, error) {
	if filepath.IsAbs(relativePath) {
		return "", errors.New("absolute media path")
	}
	// Never against the working directory, and resolved link by link as the
	// kernel resolves it, never cleaned first.
	rootPath, err := sourceroot.Resolve(root)
	if err != nil {
		return "", err
	}
	mediaPath, err := filepath.EvalSymlinks(rootPath + string(filepath.Separator) + filepath.FromSlash(relativePath))
	if err != nil {
		return "", err
	}
	relative, err := filepath.Rel(rootPath, mediaPath)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", errors.New("media path escapes source")
	}
	return mediaPath, nil
}

// Keep only a bounded diagnostic prefix. FFprobe may print private paths.
type probeDiagnostic struct{ prefix []byte }

func (d *probeDiagnostic) Write(p []byte) (int, error) {
	d.prefix = append(d.prefix, p[:min(len(p), 4096-len(d.prefix))]...)
	return len(p), nil
}
func (d *probeDiagnostic) failure() *inspectionFailure {
	message := strings.ToLower(string(d.prefix))
	switch {
	case strings.Contains(message, "permission denied"):
		return &inspectionFailure{code: "source_permission_denied", message: "Check read permissions for the server account before retrying."}
	case strings.Contains(message, "no such file or directory"):
		return &inspectionFailure{code: "source_missing", message: "Check the mount and file location, then rescan the source."}
	case strings.Contains(message, "moov atom not found"), strings.Contains(message, "invalid data found when processing input"):
		return &inspectionFailure{code: "invalid_media_header", message: "The media header could not be read. Check that the file is complete and playable before retrying."}
	default:
		return &inspectionFailure{code: "probe_failed", message: "FFprobe could not inspect this media file."}
	}
}
