package generatedassets

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/config"
	"github.com/Velvet-Project/velvet-server/internal/hardwarestall"
	"github.com/Velvet-Project/velvet-server/internal/hwgraph"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// An Intel iGPU can wedge its video engine: after an i915 GPU hang a
// hardware decode can block in the kernel (i915_request_wait_timeout) with no
// CPU time and no bytes read, for as long as anyone waits. pHash frame grabs
// can sit there for 15 minutes and more, on several different files, until
// the job's own deadline. The kernel counts that wait as iowait,
// so the server cgroup's io PSI stays high and background admission defers
// every other background job meanwhile.
//
// Two things bound it. Every hardware pHash frame grab with a fast seek,
// sprite tile, preview and thumbnail decode runs under a stall timer of its
// own, independent of the job's deadline: one still running when it fires is
// killed and trips the process's stall breaker (hardwarestall.Breaker, which
// playback transcodes share: they trip it and obey it too). A sprite's
// single pass over the whole file re-arms its timer at each
// tile it writes, so it stalls when it goes the timeout without one. A hardware
// accurate-seek pHash grab, which decodes from the start of the file, has no
// fixed bound and trips the breaker when the job's deadline kills it, and so
// does a hardware thumbnail capability probe killed at its own deadline. A
// stalled decode fails its attempt as hardware_decode_stalled, never as
// damage. A pHash attempt then ends (see Service.Run): its job is retried at
// once and admitted again, into a software fingerprint slot, so a pHash never
// mixes GPU and CPU frames and a software pHash in the fingerprint lane
// always holds a software slot. A sprite, preview or thumbnail is redone by
// the software executor in the same attempt. While the breaker is open, for
// hardwarestall.DefaultCooldown, every fingerprint, sprite, preview,
// thumbnail and playback transcode uses software; then the GPU is tried
// again.

// errHardwareDecodeStalled is the cause of a hardware decode killed at the
// stall timeout. It is an infrastructure outcome: it never says anything
// about the content.
var errHardwareDecodeStalled = errors.New("hardware decode stalled")

// hangEvidenceError is hang evidence other than a stall: errors.Is matches
// it to errHardwareDecodeStalled too, so every path that sends a stalled
// decode to software, keeps it from counting as the executor's failure, and
// never reads it as damage, does the same for it.
type hangEvidenceError string

func (err hangEvidenceError) Error() string { return string(err) }

func (err hangEvidenceError) Is(target error) bool { return target == errHardwareDecodeStalled }

// errHardwareDecodeError is the cause of a hardware decode whose FFmpeg
// printed an error a GPU reset leaves behind (hardwarestall.ClassifyDecodeError):
// it failed or limped on rather than stalling. Like a stall it
// says nothing about the content: software redoes the work, and only a
// strong error blames the GPU (decodeErrorFound).
var errHardwareDecodeError error = hangEvidenceError("the GPU failed the decode")

// hardwareDecodeBreaker is the generated-asset view of the process's stall
// breaker: it adds the stall timeout of a bounded decode. Without a shared
// breaker it keeps one of its own, so its zero value is ready to use.
type hardwareDecodeBreaker struct {
	stallTimeout time.Duration
	// slotWait, when set, replaces defaultDecodeSlotWait.
	slotWait time.Duration
	shared   *hardwarestall.Breaker
	once     sync.Once
	// beforeStallTrip, when set, runs once a stall watchdog has fired and
	// before it publishes the stall (publishStall), with the decode's
	// context. Tests use it to land a yield in that window.
	beforeStallTrip func(decodeCtx context.Context)
	// stallTimerFired, when set, runs as a stall timer fires, before its
	// callback takes the run's lock. Tests use it to land progress in that
	// window.
	stallTimerFired func()
}

// publishStall makes a stall the cancellation cause of decodeCtx and reports
// whether it took. The first cancellation cause sticks, so the stall does not
// take when playback asked for the device's slot first (the decode, stopped
// for playback, is never blamed), or when the decode had already printed a GPU
// error (that error is classified by its own tier, never recorded as a stall
// timeout). A decode whose job was canceled or ran out of time and that is
// still running when the timer fires is still a stall: the driver is holding
// it. The GPU error is compared by identity, since it also Is a stall.
func (breaker *hardwareDecodeBreaker) publishStall(decodeCtx context.Context, cancel context.CancelCauseFunc) bool {
	if breaker != nil && breaker.beforeStallTrip != nil {
		breaker.beforeStallTrip(decodeCtx)
	}
	cancel(errHardwareDecodeStalled)
	cause := context.Cause(decodeCtx)
	return !errors.Is(cause, errDecodeYielded) && cause != errHardwareDecodeError // identity: a GPU error Is a stall too
}

// defaultDecodeSlotWait bounds how long a generated decode waits for its
// device's slot for its decode class (hardwarestall.DecodeSlots)
// before the work goes to software, as for a paused device. Another
// generated decode holds a slot for one FFmpeg run, seconds to minutes (a
// sprite's single pass holds it for the whole file's key
// frames, longer than any one tile did); a playback session holds it while
// it plays, so the wait is not open-ended.
const defaultDecodeSlotWait = time.Minute

func (breaker *hardwareDecodeBreaker) decodeSlotWait() time.Duration {
	if breaker.slotWait > 0 {
		return breaker.slotWait
	}
	return defaultDecodeSlotWait
}

// slots are the process's per-device decode class limits, shared with
// playback through the breaker.
func (breaker *hardwareDecodeBreaker) slots() *hardwarestall.DecodeSlots {
	return breaker.process().DecodeSlots()
}

// errDecodeSlotBusy is a hardware decode that could not have its device's
// slot for its decode class in time. Like a paused device it says nothing
// about the run: the next executor, software, does the work.
var errDecodeSlotBusy = fmt.Errorf("%w: %w", hardwarestall.ErrDecodeSlotBusy, errDecodePaused)

// errDecodeYielded is a hardware decode stopped so that playback could have
// its device's slot (playback never waits behind generated work). It says
// nothing about the run either, and software redoes it.
var errDecodeYielded = fmt.Errorf("playback needed the device's decode slot: %w", errDecodePaused)

func (breaker *hardwareDecodeBreaker) timeout() time.Duration {
	if breaker.stallTimeout > 0 {
		return breaker.stallTimeout
	}
	return config.DefaultHardwareDecodeStallTimeout
}

// process is the breaker this one reports to and obeys.
func (breaker *hardwareDecodeBreaker) process() *hardwarestall.Breaker {
	breaker.once.Do(func() {
		if breaker.shared == nil {
			breaker.shared = &hardwarestall.Breaker{}
		}
	})
	return breaker.shared
}

// open reports whether decodes on device (a hardwarestall.DeviceKey) must
// use software now. A stall on another device does not pause this one.
func (breaker *hardwareDecodeBreaker) open(device string) bool {
	return breaker.process().Open(device)
}

// trip reports a stall to the breaker and reports whether it paused the
// device. The decode's file, when ctx works on one (hardwarestall.WithFile,
// set by Service.Run), takes the blame instead of the device; only a strong
// decode error quarantines it.
// Decodes already running when the device pauses stall on the
// same wedged GPU, so they neither log again nor extend the cooldown. A
// stall at the stall timeout records that timeout.
func (breaker *hardwareDecodeBreaker) trip(ctx context.Context, stall hardwarestall.Stall) bool {
	stall.Source = hardwarestall.SourceGeneratedAssets
	if stall.Trigger != hardwarestall.TriggerHardwareDecodeError {
		stall.Reason += " (stall timeout " + breaker.timeout().String() + ")"
	}
	if stall.Trigger == hardwarestall.TriggerStallTimeout && stall.Timeout == 0 {
		stall.Timeout = breaker.timeout()
	}
	if stall.File.BlobID == "" {
		stall.File = hardwarestall.FileFrom(ctx)
	}
	return breaker.process().Trip(stall)
}

// tripAbandoned pauses device after a stalled decode's FFmpeg did not exit
// once killed: it is blocked in the driver, which no single file explains.
func (breaker *hardwareDecodeBreaker) tripAbandoned(stall hardwarestall.Stall) {
	stall.Trigger, stall.File = hardwarestall.TriggerProcessAbandoned, hardwarestall.File{}
	stall.Reason += "; the killed FFmpeg did not exit"
	breaker.trip(context.Background(), stall)
}

// fileExcluded reports whether ctx's file is on the GPU quarantine list.
func (breaker *hardwareDecodeBreaker) fileExcluded(ctx context.Context) bool {
	file := hardwarestall.FileFrom(ctx)
	return file.BlobID != "" && breaker.process().FileExcluded(file.BlobID)
}

// stallOperation names the GPU work an asset type's decode does, for the
// operator (hardwarestall.Operation*); an unknown type is named as it is.
func stallOperation(assetType string) string {
	switch storage.SeekAssetKind(assetType) {
	case storage.SeekAssetFingerprint:
		return hardwarestall.OperationFingerprint
	case storage.SeekAssetSprite, storage.SeekAssetVTT:
		return hardwarestall.OperationSprite
	case storage.SeekAssetPreview:
		return hardwarestall.OperationPreview
	case storage.SeekAssetStereoPreview:
		return hardwarestall.OperationStereoPreview
	case storage.SeekAssetVideo:
		return hardwarestall.OperationSeekVideo
	}
	if assetType == "thumbnail" {
		return hardwarestall.OperationThumbnail
	}
	return assetType
}

// graphStallOperation names the GPU work a backend graph does, for the
// operator.
func graphStallOperation(operation hwgraph.Operation) string {
	switch operation {
	case hwgraph.PreviewSegments:
		return hardwarestall.OperationPreview
	case hwgraph.SpriteTile:
		return hardwarestall.OperationSprite
	case hwgraph.CoverFrame:
		return hardwarestall.OperationThumbnail
	case hwgraph.StereoEyeCrop:
		return hardwarestall.OperationStereoPreview
	case hwgraph.SeekVideo:
		return hardwarestall.OperationSeekVideo
	case hwgraph.PHashFrame:
		return hardwarestall.OperationFingerprint
	case hwgraph.PlaybackTranscode, hwgraph.PlaybackEncode:
		return hardwarestall.OperationPlaybackTranscode
	}
	return string(operation)
}

// stallMedia is what the generator knows of its source, for the operator and
// the quarantine list's source class: a stereo preview's source is always VR.
func (generator ffmpegGenerator) stallMedia(operation string) hardwarestall.Media {
	return hardwarestall.Media{Codec: generator.source.Codec, Width: generator.source.Width,
		Height: generator.source.Height, BitDepth: pixelFormatBitDepth(generator.source.PixelFormat),
		VR: operation == hardwarestall.OperationStereoPreview}
}

// pixelFormatBitDepth is a pixel format's sample depth, 0 when unknown.
func pixelFormatBitDepth(format string) int {
	switch {
	case format == "":
		return 0
	case strings.Contains(format, "12"):
		return 12
	case strings.Contains(format, "10") || format == "p010le" || format == "p010":
		return 10
	}
	return 8
}

// status is the operator-facing line for the worker's resource readings.
func (breaker *hardwareDecodeBreaker) status() string {
	return breaker.process().Status()
}

// HardwareDecodeStatus reports, for the worker's resource readings, that
// hardware decoding is paused after a stall, the last playback stall, or
// that a killed FFmpeg is still running, or "" when none of these.
func (service *Service) HardwareDecodeStatus() string {
	return service.hardwareDecode.status()
}

// killableCommand is a started FFmpeg whose exit is awaited in the
// background, so that a process that cannot be killed never holds its job.
type killableCommand = hardwarestall.Command

// errCommandAbandoned marks an FFmpeg that did not exit after it was killed.
var errCommandAbandoned = hardwarestall.ErrAbandoned

func startKillableCommand(command *exec.Cmd, onExit func()) (*killableCommand, error) {
	return hardwarestall.Start(command, onExit)
}

// runKillableCommand runs command, made with exec.CommandContext, so that a
// killed process cannot hold the job.
func runKillableCommand(ctx context.Context, command *exec.Cmd) error {
	run, err := startKillableCommand(command, nil)
	if err != nil {
		return err
	}
	err, _ = run.Wait(ctx)
	return err
}

// combinedOutputKillable is exec.Cmd.CombinedOutput through
// runKillableCommand. An abandoned process's output is not returned, as its
// copy may still be running.
func combinedOutputKillable(ctx context.Context, command *exec.Cmd) ([]byte, error) {
	var output bytes.Buffer
	command.Stdout, command.Stderr = &output, &output
	if err := runKillableCommand(ctx, command); err != nil {
		if errors.Is(err, errCommandAbandoned) {
			return nil, err
		}
		return output.Bytes(), err
	}
	return output.Bytes(), nil
}

// decodeWatch is how one FFmpeg decode is watched for a stalled GPU. Its
// zero value watches nothing: a software decode.
type decodeWatch struct {
	breaker *hardwareDecodeBreaker
	device  string
	// backend is the backend the decode runs on (hwgraph.Backend).
	backend string
	// what names the decode in the breaker's log line; operation and media
	// are what the operator is told it was decoding.
	what      string
	operation string
	media     hardwarestall.Media
	// class is the media's decode class (hardwarestall.DecodeClass), whose
	// per-device slot the decode holds while it runs; "" holds none.
	class string
	// bounded arms the stall timer. Without it the decode trips the breaker
	// only when the job's deadline kills it while it runs.
	bounded bool
	// progress, when set on a bounded watch, re-arms the stall timer on each
	// receive: the decode stalls when it goes the stall
	// timeout without progress, not when it runs that long.
	progress <-chan struct{}
	// stalled, when set, is told when this decode trips the breaker
	// (ffmpegGenerator.onStall).
	stalled func()
}

// hardwareWatch is the watch for one of generator's decodes, or none when
// it decodes in software or has no breaker.
func (generator ffmpegGenerator) hardwareWatch(what, operation string, bounded bool) decodeWatch {
	if generator.hwaccel == "" || generator.decode == nil {
		return decodeWatch{}
	}
	media := generator.stallMedia(operation)
	return decodeWatch{breaker: generator.decode, device: hardwarestall.DeviceKey(generator.hwaccel, generator.device),
		backend: string(hwgraph.ForHWAccel(generator.hwaccel)), what: what, operation: operation, media: media,
		class: hardwarestall.DecodeClass(media), bounded: bounded, stalled: generator.onStall}
}

// acquireSlot takes the watch's device slot for its decode class, waiting at
// most the breaker's decodeSlotWait; yield is called if playback needs the
// slot back. A slot that stays busy fails the decode before it starts, as
// errHardwareDecodeStalled and errDecodeSlotBusy, so software redoes it. It
// holds nothing for a decode no class bounds on its device. Every hardware
// decode that holds a slot (a watched decode, a seek video, a rendition)
// takes it here, so each is checked again once it has it (refusedAfterSlot).
func (watch decodeWatch) acquireSlot(ctx context.Context, yield func()) (func(), error) {
	release, err := watch.breaker.slots().Acquire(ctx, watch.device, watch.class, watch.breaker.decodeSlotWait(), yield)
	if errors.Is(err, hardwarestall.ErrDecodeSlotBusy) {
		slog.Info("a GPU's decode slot for this kind of source stayed busy; the decode runs in software",
			"device", watch.device, "backend", watch.backend, "operation", watch.operation, "class", watch.class)
		return nil, fmt.Errorf("%s: %w: %w", watch.what, errHardwareDecodeStalled, errDecodeSlotBusy)
	}
	if err != nil {
		return nil, err
	}
	if refused := watch.refusedAfterSlot(ctx); refused != nil {
		release()
		return nil, refused
	}
	return release, nil
}

// refusedAfterSlot is why a decode that now holds its device's slot for a
// bounded decode class must not start after all: the wait for the slot can
// outlast the launch check (launchRefused), and meanwhile the slot's holder
// may have stalled and paused the device (its killed FFmpeg perhaps still in
// the driver), or a sibling decode may have put the file on the GPU
// quarantine list. Both refusals say nothing about this run, so software
// redoes it. It is nil for a class the device does not bound.
func (watch decodeWatch) refusedAfterSlot(ctx context.Context) error {
	if watch.class == "" || watch.breaker.slots().Limit(watch.device, watch.class) == 0 {
		return nil
	}
	if watch.breaker.open(watch.device) {
		slog.Info("a GPU paused while a decode waited for its slot; the decode runs in software",
			"device", watch.device, "operation", watch.operation, "class", watch.class)
		return errHardwarePaused(watch.what)
	}
	if watch.breaker.fileExcluded(ctx) {
		slog.Info("a file was quarantined while its decode waited for its GPU slot; the decode runs in software",
			"device", watch.device, "operation", watch.operation, "class", watch.class)
		return fmt.Errorf("%s: %w: %w", watch.what, errHardwareDecodeStalled, errFileGPUQuarantined)
	}
	return nil
}

// yieldedFor reports whether decodeCtx was canceled so that playback could
// have the device's slot. The first cancellation cause sticks, so a decode
// that printed a GPU error or stalled before playback asked keeps its blame,
// and one stopped for playback is never blamed for what its kill printed or
// for the stall timer firing during the kill.
func yieldedFor(decodeCtx context.Context) bool {
	return errors.Is(context.Cause(decodeCtx), errDecodeYielded)
}

// yieldedDecodeError is the error of a decode stopped for playback, nil when
// it was not. Its file is never quarantined and its device never counts the
// file; only an FFmpeg that did not exit once killed pauses the device, as a
// stalled one does, since the driver holds it whatever the file.
func (watch decodeWatch) yieldedDecodeError(decodeCtx context.Context, err error) error {
	if err == nil || !yieldedFor(decodeCtx) {
		// A decode that finished before it could be stopped keeps its output.
		return nil
	}
	if errors.Is(err, errCommandAbandoned) {
		watch.breaker.tripAbandoned(watch.stall("stopped for playback", hardwarestall.TriggerProcessAbandoned))
		if watch.stalled != nil {
			watch.stalled()
		}
	}
	slog.Info("a hardware decode gave its GPU slot to playback; it runs in software", "device", watch.device,
		"operation", watch.operation, "class", watch.class)
	return fmt.Errorf("%s: %w: %w", watch.what, errHardwareDecodeStalled, errDecodeYielded)
}

// decodeSlotLimit is how many decodes of the generator's source class its
// device runs at once, 0 for no limit (software, an unknown source, a class
// its vendor does not bound).
func (generator ffmpegGenerator) decodeSlotLimit(operation string) int {
	breaker := generator.decode
	if breaker == nil {
		breaker = generator.gate
	}
	if generator.hwaccel == "" || breaker == nil {
		return 0
	}
	return breaker.slots().Limit(hardwarestall.DeviceKey(generator.hwaccel, generator.device),
		hardwarestall.DecodeClass(generator.stallMedia(operation)))
}

// withBoundedSourceLayout is the generator with its source's layout read,
// when it decodes on a device that bounds some decode class
// (hardwarestall.DecodeSlots) and does not know the source yet, so its
// decodes hold the right slot. Paths that already read the layout
// (checkHardwareSource) do not need it; an unreadable layout stays unknown.
func (generator ffmpegGenerator) withBoundedSourceLayout(ctx context.Context, input string) ffmpegGenerator {
	breaker := generator.decode
	if breaker == nil {
		breaker = generator.gate
	}
	if generator.hwaccel == "" || breaker == nil || generator.probePath == "" || generator.source.Codec != "" ||
		!breaker.slots().Bounded(hardwarestall.DeviceKey(generator.hwaccel, generator.device)) {
		return generator
	}
	layout := probeVideoLayout(ctx, generator.probePath, input)
	if layout.codec == "" {
		return generator
	}
	return generator.withSourceLayout(layout)
}

// stall is the breaker's record of this watch's decode tripping it.
func (watch decodeWatch) stall(reason, trigger string) hardwarestall.Stall {
	return hardwarestall.Stall{Device: watch.device, Backend: watch.backend, Reason: watch.what + " " + reason,
		Trigger: trigger, Operation: watch.operation, Media: watch.media}
}

// run runs the command build makes, under a context of its own. A bounded
// watch arms a stall timer that is independent of ctx's deadline: if the
// process is still running when it fires, even after ctx ended, the decode
// is killed and the breaker trips; stalled reports that. With progress set
// the timer re-arms on each receive (rearmOnProgress). An unbounded watch
// trips the breaker when ctx's deadline kills the running decode. A decode
// that prints a hardware decode error (hardwarestall.ClassifyDecodeError) is
// killed at once and reported as hang evidence (decodeErrorFound); its error
// is errHardwareDecodeError. Without a watch this is runKillableCommand.
func (watch decodeWatch) run(ctx context.Context, build func(context.Context) *exec.Cmd) (stalled bool, err error) {
	if watch.breaker == nil {
		return false, runKillableCommand(ctx, build(ctx))
	}
	decodeCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	// The device's slot for the source's decode class is held
	// for the whole run; playback can ask for it back.
	releaseSlot, err := watch.acquireSlot(ctx, func() { cancel(errDecodeYielded) })
	if err != nil {
		return false, err
	}
	defer releaseSlot()
	var mu sync.Mutex
	exited := false
	var timer *time.Timer
	// Under mu: progress counts receives from watch.progress, armedAt is
	// what it was when the timer was last armed, and lastProgress is when
	// it last grew (rearmOnProgress).
	var progress, armedAt uint64
	var lastProgress time.Time
	command := build(decodeCtx)
	decodeErrors := watchDecodeErrors(command, func(hardwarestall.DecodeError) { cancel(errHardwareDecodeError) })
	run, err := startKillableCommand(command, func() {
		mu.Lock()
		defer mu.Unlock()
		exited = true
		if timer != nil {
			timer.Stop()
		}
	})
	if err != nil {
		return false, err
	}
	if watch.bounded {
		mu.Lock()
		if !exited {
			timer = time.AfterFunc(watch.breaker.timeout(), func() {
				if hook := watch.breaker.stallTimerFired; hook != nil {
					hook()
				}
				mu.Lock()
				defer mu.Unlock()
				if exited {
					return
				}
				if progress != armedAt {
					// Progress came after this timer was armed, too late to
					// stop it (Stop reports false once the timer fires, before
					// this callback has the lock): the decode stalls only a
					// full timeout after that progress.
					armedAt = progress
					if remaining := watch.breaker.timeout() - time.Since(lastProgress); remaining > 0 {
						timer.Reset(remaining)
						return
					}
				}
				if !watch.breaker.publishStall(decodeCtx, cancel) {
					// A decode stopped for playback that is slow to die is not
					// a stall.
					return
				}
				stalled = true
				reason := "still running after the stall timeout"
				if watch.progress != nil {
					reason = "made no progress for the stall timeout"
				}
				// A stall one file explains leaves the device (and its
				// speed measurements) alone, and the file on the GPU.
				if watch.breaker.trip(ctx, watch.stall(reason, hardwarestall.TriggerStallTimeout)) && watch.stalled != nil {
					watch.stalled() // takes only the prober's lock
				}
			})
		}
		mu.Unlock()
		if watch.progress != nil {
			go watch.rearmOnProgress(decodeCtx, &mu, func() {
				progress++
				lastProgress = time.Now()
				if timer != nil && timer.Stop() {
					armedAt = progress
					timer.Reset(watch.breaker.timeout())
				}
			})
		}
	}
	err, killed := run.Wait(decodeCtx)
	mu.Lock()
	defer mu.Unlock()
	if yielded := watch.yieldedDecodeError(decodeCtx, err); yielded != nil && !stalled {
		return false, yielded
	}
	if found, ok := decodeErrors.Found(); ok && !stalled {
		return false, watch.decodeErrorFound(ctx, found, errors.Is(err, errCommandAbandoned))
	}
	deadlineStall := !watch.bounded && killed && errors.Is(ctx.Err(), context.DeadlineExceeded)
	if deadlineStall && watch.breaker.trip(ctx, watch.stall("killed at the job's deadline",
		hardwarestall.TriggerJobDeadline)) && watch.stalled != nil {
		watch.stalled()
	}
	if (stalled || deadlineStall) && errors.Is(err, errCommandAbandoned) {
		// Killed and still running: the driver holds it, whatever file it was.
		watch.breaker.tripAbandoned(watch.stall("stalled", hardwarestall.TriggerProcessAbandoned))
		if watch.stalled != nil {
			watch.stalled()
		}
	}
	return stalled, err
}

// rearmOnProgress calls advance, holding mu, on each receive from
// watch.progress, until decodeCtx ends (run returns). advance counts the
// progress and restarts the stall timer for a full stall timeout when Stop
// catches it before it fires. A timer that fired as the progress came, its
// callback not yet holding mu, sees the count grown and re-arms itself for
// the rest of a timeout from that progress instead of tripping; one stopped
// because the decode exited stays stopped. Progress never revives a stall
// that was published: the callback publishes it holding mu.
func (watch decodeWatch) rearmOnProgress(decodeCtx context.Context, mu *sync.Mutex, advance func()) {
	for {
		select {
		case <-decodeCtx.Done():
			return
		case _, ok := <-watch.progress:
			if !ok {
				return
			}
			mu.Lock()
			advance()
			mu.Unlock()
		}
	}
}

// watchDecodeErrors routes command's stderr (and its stdout too, when the two
// share one writer, as a combined output does) through a
// hardwarestall.DecodeErrorWatch that tells onError of the first hardware
// decode error. Set it before the command starts.
func watchDecodeErrors(command *exec.Cmd, onError func(hardwarestall.DecodeError)) *hardwarestall.DecodeErrorWatch {
	shared := command.Stdout != nil && command.Stdout == command.Stderr
	watch := hardwarestall.NewDecodeErrorWatch(command.Stderr, onError)
	command.Stderr = watch
	if shared {
		command.Stdout = watch
	}
	return watch
}

// decodeErrorFound reports found, a hardware decode error the watched decode
// printed, and returns the decode's error,
// which the caller's next executor, software, redoes. A strong error is hang
// evidence at once: like a stall it trips the breaker, so the decode's file
// goes on the GPU quarantine list, with TriggerHardwareDecodeError so an
// administrator can tell it from a stall, and the device pauses under the
// stall policy (DeviceFileThreshold files, a failing recheck). A weak one
// (a picture the GPU failed, which a damaged file explains as well) only
// sends this operation to software: it never quarantines the file and the
// device never counts it, however the redo ends. A killed decode that never
// exited pauses the device either way, as a stalled one does.
func (watch decodeWatch) decodeErrorFound(ctx context.Context, found hardwarestall.DecodeError, abandoned bool) error {
	if found.Strong() {
		slog.Warn("a hardware decode reported a GPU error; it is redone in software", "device", watch.device,
			"backend", watch.backend, "operation", watch.operation, "signature", found.Signature,
			"tier", string(found.Tier), "outcome", "software_redo_quarantine", "line", found.Line)
		stall := watch.stall("printed a GPU decode error: "+found.Line, hardwarestall.TriggerHardwareDecodeError)
		if watch.breaker.trip(ctx, stall) && watch.stalled != nil {
			watch.stalled()
		}
	} else {
		slog.Warn("a hardware decode failed a picture; it is redone in software and nothing is blamed",
			"device", watch.device, "backend", watch.backend, "operation", watch.operation, "signature", found.Signature,
			"tier", string(found.Tier), "outcome", "software_redo", "line", found.Line)
	}
	if abandoned {
		watch.breaker.tripAbandoned(watch.stall("failed with a GPU decode error", hardwarestall.TriggerProcessAbandoned))
		if watch.stalled != nil {
			watch.stalled()
		}
	}
	return hardwareDecodeErrorFor(watch.what, found)
}

// hardwareDecodeErrorFor is the error of what, a hardware decode that printed
// found.
func hardwareDecodeErrorFor(what string, found hardwarestall.DecodeError) error {
	return fmt.Errorf("%s: %w: %s", what, errHardwareDecodeError, found.Line)
}

// hardwareFingerprintAdmissionKey marks a fingerprint job admitted to decode
// on the GPU, without a software fingerprint slot.
type hardwareFingerprintAdmissionKey struct{}

// WithHardwareFingerprintAdmission marks ctx as a fingerprint job admitted to
// decode on the GPU (FingerprintHardwareReady was true), so it holds no
// software fingerprint slot. Run never starts a software executor for such
// a job: the attempt ends, retryable, with RunError.SoftwareRetry set, and
// the retry is admitted to a software slot.
func WithHardwareFingerprintAdmission(ctx context.Context) context.Context {
	return context.WithValue(ctx, hardwareFingerprintAdmissionKey{}, true)
}

func admittedToHardware(ctx context.Context) bool {
	admitted, _ := ctx.Value(hardwareFingerprintAdmissionKey{}).(bool)
	return admitted
}

// softwareFingerprintRetryKey marks the retry of a fingerprint attempt that
// ended rather than decode in software after a GPU attempt.
type softwareFingerprintRetryKey struct{}

// WithSoftwareFingerprintRetry marks ctx as the retry RunError.SoftwareRetry
// asked for: Run decodes its pHash in software only, never on the GPU, in
// every fingerprint lane. In the fingerprint lane the job service also
// admits it to a software fingerprint slot.
func WithSoftwareFingerprintRetry(ctx context.Context) context.Context {
	return context.WithValue(ctx, softwareFingerprintRetryKey{}, true)
}

func softwareFingerprintRetry(ctx context.Context) bool {
	retry, _ := ctx.Value(softwareFingerprintRetryKey{}).(bool)
	return retry
}

type softwareDecodeKey struct{}

// WithSoftwareDecode asks that a sprite, preview or stereo preview decode in
// software only, never on a GPU: the preview generation
// policy's backlog trickle, while it may not use the GPU. A preview or
// scrubber a viewer asked for runs without it and plans its devices as
// before. Software decodes take the background processor budget like any
// other.
func WithSoftwareDecode(ctx context.Context) context.Context {
	return context.WithValue(ctx, softwareDecodeKey{}, true)
}

func softwareDecodeOnly(ctx context.Context) bool {
	only, _ := ctx.Value(softwareDecodeKey{}).(bool)
	return only
}

// errHardwarePaused fails a hardware attempt that would start a decode on
// the GPU while the breaker is open.
func errHardwarePaused(what string) error {
	return fmt.Errorf("%s: %w: %w", what, errHardwareDecodeStalled, errDecodePaused)
}

// errDecodePaused marks a hardware decode refused because its device was
// already paused: unlike a stall, it says nothing about this run.
var errDecodePaused = errors.New("hardware decoding is paused")

// errFileGPUQuarantined marks a hardware run refused at launch because its
// source file went on the GPU quarantine list after its job was planned.
// Like a paused device it says nothing about
// the run: the next executor, software, does the work.
var errFileGPUQuarantined = fmt.Errorf("the source file is on the GPU quarantine list: %w", errDecodePaused)

// launchRefused is why a hardware run of generator must not start now: its
// device is paused, or ctx's file is on the GPU quarantine list. Every
// hardware launch asks it right before it starts, so a job planned before
// its file was quarantined never decodes it on a GPU afterwards. It is nil
// for a software generator, one without a breaker, and a launch allowed.
func (generator ffmpegGenerator) launchRefused(ctx context.Context, what string) error {
	if generator.hwaccel == "" {
		return nil
	}
	if generator.decode != nil && generator.decode.open(hardwarestall.DeviceKey(generator.hwaccel, generator.device)) {
		return errHardwarePaused(what)
	}
	gate := generator.decode
	if gate == nil {
		gate = generator.gate
	}
	if gate != nil && gate.fileExcluded(ctx) {
		return fmt.Errorf("%s: %w: %w", what, errHardwareDecodeStalled, errFileGPUQuarantined)
	}
	return nil
}

// stalledDecodeError is the error of a hardware decode killed as stalled.
func stalledDecodeError(what string, timeout time.Duration) error {
	return fmt.Errorf("%s: %w after %s", what, errHardwareDecodeStalled, timeout)
}

func formatSeconds(seconds float64) string {
	return strconv.FormatFloat(seconds, 'f', 3, 64) + "s"
}
