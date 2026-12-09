package generatedassets

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/hardwarestall"
	"github.com/Velvet-Project/velvet-server/internal/hwgraph"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

var backgroundDecodeTypes = []string{string(storage.SeekAssetVideo), string(storage.SeekAssetSprite),
	string(storage.SeekAssetPreview), string(storage.SeekAssetStereoPreview)}

// TestOneFilesStallFallsBackAndKeepsTheFileAndTheDeviceOnTheGPU holds on
// every vendor alike: a seek video of one heavy file stalls on a healthy GPU,
// which may only have been busy. That run goes to software; the GPU is not
// paused and its speed measurements are left alone, and the file is not
// quarantined: its next decodes plan the GPU as before.
func TestOneFilesStallFallsBackAndKeepsTheFileAndTheDeviceOnTheGPU(t *testing.T) {
	captureWarnings(t)
	shortKillGrace(t, 100*time.Millisecond)
	stalled := writeStalledFFmpeg(t)
	for _, device := range []Capability{fakeNVIDIA, fakeIntel} {
		t.Run(device.Backend, func(t *testing.T) {
			shared := hardwarestall.New(0)
			service, _ := newTwoDeviceService(t, Config{HardwareStall: shared,
				HardwareDecodeStallTimeout: 200 * time.Millisecond})
			heavy := hardwarestall.WithFile(context.Background(), hardwarestall.File{BlobID: "blob-8k"})
			before := planDevice(service.hardwareDecodePlan(heavy, string(storage.SeekAssetPreview)))
			if before == "software" {
				t.Fatal("the heavy file planned software before any stall")
			}

			generator := service.hardwareGenerator(backgroundCandidate{capability: device,
				backend: hwgraph.Backend(device.Backend)})
			generator.path = stalled
			demoted := false
			generator.onStall = func() { demoted = true }
			if err := generator.runSeekVideo(heavy, []string{"-i", "in.mp4"}); !errors.Is(err, errHardwareDecodeStalled) {
				t.Fatalf("stalled seek video: %v; want a stall software redoes", err)
			}
			key := hardwarestall.DeviceKey(device.Backend, device.RuntimeSelector)
			if shared.Open(key) || demoted {
				t.Fatalf("one file's stall paused %s (open %t) or demoted its measurements (%t)", key,
					shared.Open(key), demoted)
			}
			shared.Wait()
			if shared.FileExcluded("blob-8k") || shared.Quarantine().Counts().Files != 0 {
				t.Fatal("a stall quarantined the file")
			}
			if got := planDevice(service.hardwareDecodePlan(heavy, string(storage.SeekAssetPreview))); got != before {
				t.Fatalf("the file's next preview plan = %s; want %s as before the stall", got, before)
			}
			for _, assetType := range []string{"thumbnail", "transcoded_rendition"} {
				if allowed, reason := service.plannerDeviceRule(heavy, assetType)(device); !allowed {
					t.Fatalf("%s rule refused the file after its stall: %q", assetType, reason)
				}
			}
		})
	}
}

// TestOneFilesDecodeErrorQuarantinesTheFileNotTheDevice holds on every
// vendor alike: a seek video of one heavy file fails with a GPU reset's
// error on a healthy GPU. The file goes on the quarantine list and every one
// of its background decodes, and any cover or rendition plan, is software on
// every GPU; every other file keeps the same GPU, which is not paused and
// whose speed measurements are left alone.
func TestOneFilesDecodeErrorQuarantinesTheFileNotTheDevice(t *testing.T) {
	captureWarnings(t)
	shortKillGrace(t, 100*time.Millisecond)
	failing := filepath.Join(t.TempDir(), "ffmpeg")
	if err := os.WriteFile(failing, []byte("#!/bin/sh\n"+
		"echo '[AVHWFramesContext @ 0x1] Failed to sync surface 0x12: 1 (operation failed).' >&2\nexit 1\n"),
		0o700); err != nil {
		t.Fatal(err)
	}
	for _, device := range []Capability{fakeNVIDIA, fakeIntel} {
		t.Run(device.Backend, func(t *testing.T) {
			shared := hardwarestall.New(0)
			service, _ := newTwoDeviceService(t, Config{HardwareStall: shared,
				// This exercises an error response, not the stall deadline.
				// Allow process startup on a loaded host before classifying that response.
				HardwareDecodeStallTimeout: 2 * time.Second})
			heavy := hardwarestall.WithFile(context.Background(), hardwarestall.File{BlobID: "blob-8k"})
			other := hardwarestall.WithFile(context.Background(), hardwarestall.File{BlobID: "blob-1080p"})
			before := planDevice(service.hardwareDecodePlan(other, string(storage.SeekAssetPreview)))

			generator := service.hardwareGenerator(backgroundCandidate{capability: device,
				backend: hwgraph.Backend(device.Backend)})
			generator.path = failing
			demoted := false
			generator.onStall = func() { demoted = true }
			if err := generator.runSeekVideo(heavy, []string{"-i", "in.mp4"}); !errors.Is(err, errHardwareDecodeError) ||
				!errors.Is(err, errHardwareDecodeStalled) {
				t.Fatalf("seek video with a GPU reset error: %v", err)
			}
			key := hardwarestall.DeviceKey(device.Backend, device.RuntimeSelector)
			if shared.Open(key) || demoted {
				t.Fatalf("one file's decode error paused %s (open %t) or demoted its measurements (%t)", key,
					shared.Open(key), demoted)
			}
			if !shared.FileExcluded("blob-8k") || shared.FileExcluded("blob-1080p") {
				t.Fatal("the quarantine holds the wrong files")
			}
			for _, assetType := range backgroundDecodeTypes {
				if got := planDevice(service.hardwareDecodePlan(heavy, assetType)); got != "software" {
					t.Fatalf("%s plan of the quarantined file = %s; want software", assetType, got)
				}
			}
			if got := planDevice(service.hardwareDecodePlan(other, string(storage.SeekAssetPreview))); got != before {
				t.Fatalf("another file's preview plan = %s; want %s as before the error", got, before)
			}
			for _, assetType := range []string{"thumbnail", "transcoded_rendition"} {
				if allowed, reason := service.plannerDeviceRule(heavy, assetType)(device); allowed ||
					reason != "file_gpu_quarantined" {
					t.Fatalf("%s rule for the quarantined file = %t %q", assetType, allowed, reason)
				}
				if allowed, _ := service.plannerDeviceRule(other, assetType)(device); !allowed {
					t.Fatalf("%s rule refused another file", assetType)
				}
			}
		})
	}
}

// TestADriverThatHoldsAKilledDecodePausesTheDevice: a stalled decode whose
// FFmpeg never exits is the driver's, whichever file it was decoding. The
// stall alone neither pauses the device nor quarantines the file.
func TestADriverThatHoldsAKilledDecodePausesTheDevice(t *testing.T) {
	captureWarnings(t)
	shared := hardwarestall.New(0)
	breaker := &hardwareDecodeBreaker{shared: shared}
	stall := hardwarestall.Stall{Device: "cuda:0", Trigger: hardwarestall.TriggerStallTimeout,
		Operation: hardwarestall.OperationPreview, File: hardwarestall.File{BlobID: "blob-8k"}}
	if breaker.trip(context.Background(), stall) || shared.Open("cuda:0") || shared.FileExcluded("blob-8k") {
		t.Fatal("the stall alone paused the device or quarantined the file")
	}
	breaker.tripAbandoned(stall)
	state := shared.State()
	if len(state.Open) != 1 || state.Open[0].Device != "cuda:0" ||
		state.Open[0].Cause.Trigger != hardwarestall.TriggerProcessAbandoned {
		t.Fatalf("state = %+v", state)
	}
	if shared.FileExcluded("blob-8k") {
		t.Fatal("the driver's fault quarantined the file")
	}
}

// TestAFileStallProbesTheDeviceAgain: after a file's stall leaves its device
// running, the operation's probe runs again on its synthetic clip. A GPU
// that passes keeps working; one whose graph passed before and now fails is
// paused as probe_failed; a graph never proven is not probed.
func TestAFileStallProbesTheDeviceAgain(t *testing.T) {
	captureWarnings(t)
	shared := hardwarestall.New(0)
	service, _ := newTwoDeviceService(t, Config{HardwareStall: shared})
	fake := &fakeProber{fail: map[string]bool{}}
	fake.install(t, service)
	ctx := context.Background()
	key := hardwarestall.DeviceKey(fakeNVIDIA.Backend, fakeNVIDIA.RuntimeSelector)
	stall := hardwarestall.Stall{Device: key, Operation: hardwarestall.OperationPreview,
		Trigger: hardwarestall.TriggerStallTimeout, File: hardwarestall.File{BlobID: "blob-8k"}}

	service.checkDeviceAfterFileStall(stall)
	if fake.count("nvidia/preview_segments") != 0 {
		t.Fatal("a graph never proven on the device was probed")
	}
	if !service.graphProbePassed(ctx, fakeNVIDIA, hwgraph.PreviewSegments, true) {
		t.Fatal("the first probe failed")
	}
	service.checkDeviceAfterFileStall(stall)
	if fake.count("nvidia/preview_segments") != 2 || shared.Open(key) {
		t.Fatalf("a passing recheck: runs %v, open %t", fake.runs, shared.Open(key))
	}
	fake.mu.Lock()
	fake.fail["nvidia/preview_segments"] = true
	fake.mu.Unlock()
	service.checkDeviceAfterFileStall(stall)
	state := shared.State()
	if !shared.Open(key) || len(state.Open) != 1 || state.Open[0].Cause.Trigger != hardwarestall.TriggerProbeFailed {
		t.Fatalf("a failing recheck did not pause the device: %+v", state)
	}
	intel := hardwarestall.DeviceKey(fakeIntel.Backend, fakeIntel.RuntimeSelector)
	if shared.Open(intel) {
		t.Fatal("the other GPU was paused")
	}
}

// TestRecheckProbesTheBackendThatStalled is a regression test: QSV
// and VAAPI on one render node share a device key, and background work is
// pinned to VAAPI. A QSV capability listed first must not hide the VAAPI
// recheck: the backend that stalled is rechecked, and without one every
// capability of the device is tried until a graph that passed before is.
func TestRecheckProbesTheBackendThatStalled(t *testing.T) {
	captureWarnings(t)
	node := "/dev/dri/renderD128"
	qsv := Capability{Backend: "qsv", DeviceID: "qsv-igpu", RuntimeSelector: node}
	vaapi := Capability{Backend: "vaapi", DeviceID: "vaapi-igpu", RuntimeSelector: node}
	for _, test := range []struct {
		name, backend string
		paused        bool
	}{
		{"the stall names VAAPI", "vaapi", true},
		{"the stall names no backend", "", true},
		{"the stall names QSV, which the pin keeps idle", "qsv", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			shared := hardwarestall.New(0)
			service, planner := newTwoDeviceService(t, Config{HardwareStall: shared,
				BackgroundDevice: hwgraph.DeviceSelector{Backend: hwgraph.VAAPI, Selector: node}})
			planner.devices = []Capability{qsv, vaapi}
			fake := &fakeProber{fail: map[string]bool{}}
			fake.install(t, service)
			if !service.graphProbePassed(context.Background(), vaapi, hwgraph.PreviewSegments, true) {
				t.Fatal("the VAAPI preview probe failed")
			}
			fake.mu.Lock()
			fake.fail["vaapi/preview_segments"] = true
			fake.mu.Unlock()
			service.checkDeviceAfterFileStall(hardwarestall.Stall{Device: node, Backend: test.backend,
				Operation: hardwarestall.OperationPreview, Trigger: hardwarestall.TriggerStallTimeout,
				File: hardwarestall.File{BlobID: "blob-8k"}})
			state := shared.State()
			if shared.Open(node) != test.paused {
				t.Fatalf("paused %t, want %t; VAAPI probes %d, QSV probes %d", shared.Open(node), test.paused,
					fake.count("vaapi/preview_segments"), fake.count("qsv/preview_segments"))
			}
			if test.paused && (state.Open[0].Cause.Trigger != hardwarestall.TriggerProbeFailed ||
				state.Open[0].Cause.Backend != "vaapi") {
				t.Fatalf("cause = %+v", state.Open[0].Cause)
			}
			if fake.count("qsv/preview_segments") != 0 {
				t.Fatal("the QSV graph the pin keeps idle was probed")
			}
		})
	}
}

// TestARecoveredGPUIsSaidToHaveRecovered: three files pause the Intel GPU
// and are kept off it as "GPU was failing". After the cooldown its graphs
// that passed before run again: when they pass, the device has recovered;
// when one fails, the device pauses again. Either way the files stay on the
// list for an administrator.
func TestARecoveredGPUIsSaidToHaveRecovered(t *testing.T) {
	captureWarnings(t)
	for _, healthy := range []bool{true, false} {
		t.Run(map[bool]string{true: "probes pass", false: "a probe fails"}[healthy], func(t *testing.T) {
			now := time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC)
			shared := hardwarestall.New(30 * time.Minute)
			shared.SetClock(func() time.Time { return now })
			service, _ := newTwoDeviceService(t, Config{HardwareStall: shared})
			fake := &fakeProber{fail: map[string]bool{}}
			fake.install(t, service)
			shared.SetRecoveryCheck(service.checkDeviceRecovered)
			if !service.graphProbePassed(context.Background(), fakeIntel, hwgraph.SpriteTile, true) {
				t.Fatal("the sprite probe failed")
			}
			key := hardwarestall.DeviceKey(fakeIntel.Backend, fakeIntel.RuntimeSelector)
			for _, blob := range []string{"blob-a", "blob-b", "blob-c"} {
				shared.Trip(hardwarestall.Stall{Source: hardwarestall.SourceGeneratedAssets, Device: key,
					Backend: "vaapi", Trigger: hardwarestall.TriggerHardwareDecodeError,
					Operation: hardwarestall.OperationSprite, File: hardwarestall.File{BlobID: blob}})
			}
			shared.Wait()
			if !shared.Open(key) || shared.Quarantine().Decision("blob-a") != hardwarestall.DecisionGPUFailing {
				t.Fatalf("open %t, blob-a %s", shared.Open(key), shared.Quarantine().Decision("blob-a"))
			}
			if !healthy {
				fake.mu.Lock()
				fake.fail["vaapi/sprite_tile"] = true
				fake.mu.Unlock()
			}
			now = now.Add(31 * time.Minute)
			shared.Open(key)
			shared.Wait()
			if got := shared.Quarantine().Decision("blob-a"); got != hardwarestall.DecisionGPUFailing ||
				shared.Open(key) == healthy || shared.DeviceRecovered(key) != healthy {
				t.Fatalf("after the cooldown: blob-a %s, device open %t, recovered %t", got, shared.Open(key),
					shared.DeviceRecovered(key))
			}
			if fake.count("vaapi/sprite_tile") != 2 {
				t.Fatalf("the recovery check ran the sprite graph %d times in all", fake.count("vaapi/sprite_tile"))
			}
		})
	}
}

// quarantineLaunches is every kind of hardware launch (sprite tiles,
// thumbnails and the cover planner's probes, preview segments, VR eye crops,
// seek video, packaged renditions) on a fake FFmpeg that logs its calls, each
// gated by breaker.
func quarantineLaunches(t *testing.T, breaker *hardwareDecodeBreaker) (string, map[string]func(context.Context) error) {
	t.Helper()
	ffmpeg, _ := fakeFrameFFmpeg(t, logArgsRule)
	watched := stalledHardwareGenerator(ffmpeg, breaker)
	gated := watched
	gated.decode, gated.gate = nil, breaker
	output := func(name string) string { return filepath.Join(t.TempDir(), name) }
	build := func(ctx context.Context) *exec.Cmd { return exec.CommandContext(ctx, ffmpeg, "-hwaccel", "vaapi") }
	launches := map[string]func(context.Context) error{
		"sprite tile": func(ctx context.Context) error {
			_, err := watched.grabSpriteFrame(ctx, "scene.mp4", output("tile.jpg"), 1,
				GenerateThumbnailParams{Width: 160, Height: 90})
			return err
		},
		"thumbnail": func(ctx context.Context) error {
			return watched.Generate(ctx, "scene.mp4", output("cover.jpg"),
				GenerateThumbnailParams{AssetType: "thumbnail", Width: 320, Height: 180, TimestampMS: 1000})
		},
		"cover planner probe": func(ctx context.Context) error {
			return watched.Generate(ctx, "scene.mp4", output("probe.jpg"), GenerateThumbnailParams{
				AssetType: "thumbnail", Width: 320, Height: 180, TimestampMS: 1000, capabilityProbe: true})
		},
		"preview segments": func(ctx context.Context) error {
			_, err := watched.runWatchedDecode(ctx, "preview decode", hardwarestall.OperationPreview, true, build)
			return err
		},
		"VR eye crop": func(ctx context.Context) error {
			_, err := watched.runWatchedDecode(ctx, "stereo preview decode", hardwarestall.OperationStereoPreview,
				true, build)
			return err
		},
		"seek video": func(ctx context.Context) error {
			return watched.runSeekVideo(ctx, []string{"-i", "scene.mp4"})
		},
		"packaged rendition": func(ctx context.Context) error {
			return gated.generateTranscodedRendition(ctx, "scene.mp4", output("rendition.mp4"),
				GenerateThumbnailParams{AssetType: "transcoded_rendition", StreamPlan: transcode.Plan{
					Intent: transcode.IntentTranscode, Video: transcode.Stream{Action: transcode.ActionTranscode,
						SourceCodec: "hevc", OutputCodec: "h264"}, Audio: transcode.Stream{Action: transcode.ActionOmit}}})
		},
	}
	return ffmpeg, launches
}

// TestEveryHardwareLaunchObeysALaterQuarantine is a regression test: a job planned on a GPU before its file was quarantined must not
// decode it there afterwards. Each kind of hardware launch asks right before
// it starts and is refused (sprite tiles, thumbnails and the cover planner's
// probes, preview segments, VR eye crops, seek video, packaged renditions),
// with an error the software executor redoes; another file still launches
// on the GPU.
func TestEveryHardwareLaunchObeysALaterQuarantine(t *testing.T) {
	captureWarnings(t)
	breaker := &hardwareDecodeBreaker{}
	heavy := hardwarestall.WithFile(context.Background(), hardwarestall.File{BlobID: "blob-8k"})
	breaker.trip(heavy, hardwarestall.Stall{Device: "cuda:0", Trigger: hardwarestall.TriggerHardwareDecodeError,
		Operation: hardwarestall.OperationPreview})
	if !breaker.fileExcluded(heavy) || breaker.open("/dev/dri/renderD128") {
		t.Fatal("the file is not quarantined, or the device is paused")
	}
	ffmpeg, launches := quarantineLaunches(t, breaker)
	for name, launch := range launches {
		if err := launch(heavy); !errors.Is(err, errFileGPUQuarantined) || !errors.Is(err, errHardwareDecodeStalled) {
			t.Fatalf("%s of the quarantined file = %v; want a refusal software redoes", name, err)
		}
	}
	if calls := argsLog(t, ffmpeg); len(calls) != 0 {
		t.Fatalf("a refused launch ran FFmpeg: %q", calls)
	}
	other := hardwarestall.WithFile(context.Background(), hardwarestall.File{BlobID: "blob-1080p"})
	if err := launches["sprite tile"](other); errors.Is(err, errFileGPUQuarantined) {
		t.Fatalf("another file's sprite tile was refused: %v", err)
	}
	if calls := argsLog(t, ffmpeg); hardwareCalls(calls) != 1 {
		t.Fatalf("another file's sprite tile did not decode on the GPU: %q", calls)
	}
}

// quarantiningPlanner plans a hardware executor, then software, and puts
// the job's file on the quarantine list while the plan is being built.
type quarantiningPlanner struct {
	staticPlanner
	quarantine func()
	results    *[]string
}

func (planner quarantiningPlanner) RecordResult(key string, succeeded bool) {
	*planner.results = append(*planner.results, fmt.Sprintf("%s=%v", key, succeeded))
}

func (planner quarantiningPlanner) Plan(ctx context.Context, input string, params GenerateThumbnailParams) (ExecutionPlan, error) {
	plan, err := planner.staticPlanner.Plan(ctx, input, params)
	planner.quarantine()
	return plan, err
}

// TestAJobPlannedBeforeItsFileWasQuarantinedFinishesInSoftware: Run's plan
// names the GPU, the file goes on the list before the decode starts, and the
// attempt finishes in software without launching FFmpeg on the GPU or
// blaming the device.
func TestAJobPlannedBeforeItsFileWasQuarantinedFinishesInSoftware(t *testing.T) {
	captureWarnings(t)
	mediaRoot := t.TempDir()
	if err := os.WriteFile(filepath.Join(mediaRoot, "scene.mp4"), []byte("media"), 0o600); err != nil {
		t.Fatal(err)
	}
	repository := &generatedAssetRepositoryStub{work: storage.GeneratedAssetWork{
		Asset: storage.GeneratedAsset{ID: "asset-1", BlobID: "blob-8k", Type: "thumbnail",
			Parameters: []byte(`{"width":640,"height":360,"timestampMs":1000}`)},
		Locations: []storage.InspectionLocation{{SourceRoot: mediaRoot, RelativePath: "scene.mp4"}}, StorageKey: "asset-1.jpg",
	}}
	ffmpeg, _ := fakeFrameFFmpeg(t, logArgsRule)
	shared := hardwarestall.New(0)
	var results []string
	planner := quarantiningPlanner{staticPlanner: staticPlanner{executors: []PlannedExecutor{
		{Name: "vaapi", CapabilityKey: "vaapi:test:thumbnail:ffmpeg",
			Generator: ffmpegGenerator{path: ffmpeg, hwaccel: "vaapi", device: "/dev/dri/renderD128"}},
		{Name: "software", Generator: generatedAssetGeneratorStub{payload: []byte("jpeg fallback")}},
	}}, results: &results, quarantine: func() {
		shared.Trip(hardwarestall.Stall{Source: hardwarestall.SourceGeneratedAssets, Device: "cuda:0",
			Trigger: hardwarestall.TriggerHardwareDecodeError, File: hardwarestall.File{BlobID: "blob-8k"}})
	}}
	service := NewWithPlanner(repository, Config{PersistentRoot: t.TempDir(), HardwareStall: shared}, planner)
	asset, err := service.Run(context.Background(), "asset-1", "job-1")
	if err != nil || asset.Status != string(storage.GeneratedAssetReady) {
		t.Fatalf("run = %#v, %v", asset, err)
	}
	if calls := argsLog(t, ffmpeg); len(calls) != 0 {
		t.Fatalf("the GPU executor ran FFmpeg after the file was quarantined: %q", calls)
	}
	for _, result := range results {
		if strings.HasPrefix(result, "vaapi:") {
			t.Fatalf("executor health results = %v, want none for the refused GPU", results)
		}
	}
}

// TestRecoveryProbesAGraphThatFailedItsRecheck is a regression test: a graph that passed, then failed the recheck after a file's
// stall (pausing the device), lost its pass, and the recovery check after
// the cooldown skipped it, so the GPU was never found recovered. The set of
// graphs that passed is kept apart from the latest results, and recovery
// runs it again.
func TestRecoveryProbesAGraphThatFailedItsRecheck(t *testing.T) {
	captureWarnings(t)
	now := time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC)
	shared := hardwarestall.New(30 * time.Minute)
	shared.SetClock(func() time.Time { return now })
	service, _ := newTwoDeviceService(t, Config{HardwareStall: shared})
	fake := &fakeProber{fail: map[string]bool{}}
	fake.install(t, service)
	shared.SetFileStallCheck(service.checkDeviceAfterFileStall)
	shared.SetRecoveryCheck(service.checkDeviceRecovered)
	if !service.graphProbePassed(context.Background(), fakeIntel, hwgraph.SpriteTile, true) {
		t.Fatal("the sprite probe failed")
	}
	key := hardwarestall.DeviceKey(fakeIntel.Backend, fakeIntel.RuntimeSelector)
	fake.mu.Lock()
	fake.fail["vaapi/sprite_tile"] = true
	fake.mu.Unlock()
	shared.Trip(hardwarestall.Stall{Source: hardwarestall.SourceGeneratedAssets, Device: key, Backend: "vaapi",
		Trigger: hardwarestall.TriggerHardwareDecodeError, Operation: hardwarestall.OperationSprite,
		File: hardwarestall.File{BlobID: "blob-a"}})
	shared.Wait()
	if !shared.Open(key) || shared.Quarantine().Decision("blob-a") != hardwarestall.DecisionGPUFailing {
		t.Fatalf("after the failed recheck: open %t, blob-a %s", shared.Open(key),
			shared.Quarantine().Decision("blob-a"))
	}
	fake.mu.Lock()
	delete(fake.fail, "vaapi/sprite_tile")
	fake.mu.Unlock()
	now = now.Add(31 * time.Minute)
	shared.Open(key)
	shared.Wait()
	if got := shared.Quarantine().Decision("blob-a"); got != hardwarestall.DecisionGPUFailing || !shared.DeviceRecovered(key) {
		t.Fatalf("after the GPU recovered: blob-a %s, recovered %t; want it recovered, the file still listed", got,
			shared.DeviceRecovered(key))
	}
	if runs := fake.count("vaapi/sprite_tile"); runs != 3 {
		t.Fatalf("the sprite graph ran %d times; want the pass, the failed recheck and the recovery", runs)
	}
}

// TestStartupProbesSayWhichFailingGPUHasRecovered: after a restart, the
// Intel GPU whose stored "GPU was failing" file is on the list has
// recovered once its startup probes all pass; the NVIDIA card, whose probe
// fails, has not. Both files stay on the list.
func TestStartupProbesSayWhichFailingGPUHasRecovered(t *testing.T) {
	captureWarnings(t)
	intel := hardwarestall.DeviceKey(fakeIntel.Backend, fakeIntel.RuntimeSelector)
	nvidia := hardwarestall.DeviceKey(fakeNVIDIA.Backend, fakeNVIDIA.RuntimeSelector)
	quarantine := hardwarestall.NewQuarantine(nil)
	shared := hardwarestall.New(0)
	shared.SetQuarantine(quarantine)
	for blob, device := range map[string]string{"blob-intel": intel, "blob-nvidia": nvidia} {
		shared.Trip(hardwarestall.Stall{Source: hardwarestall.SourceGeneratedAssets, Device: device,
			Trigger: hardwarestall.TriggerHardwareDecodeError, File: hardwarestall.File{BlobID: blob}})
		shared.Trip(hardwarestall.Stall{Source: hardwarestall.SourceGeneratedAssets, Device: device,
			Trigger: hardwarestall.TriggerProbeTimeout})
	}
	shared.Wait()
	// A new process over the same list: nothing paused, nothing recovered.
	restarted := hardwarestall.New(0)
	restarted.SetQuarantine(quarantine)
	if restarted.DeviceRecovered(intel) || restarted.DeviceRecovered(nvidia) {
		t.Fatal("a device counted as recovered before any probe")
	}
	service, _ := newTwoDeviceService(t, Config{HardwareStall: restarted})
	fake := &fakeProber{fail: map[string]bool{"nvidia/preview_segments": true}}
	fake.install(t, service)
	service.WarmGraphProbes(context.Background())
	deadline := time.Now().Add(10 * time.Second)
	for !restarted.DeviceRecovered(intel) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	restarted.Wait()
	if !restarted.DeviceRecovered(intel) || restarted.DeviceRecovered(nvidia) {
		t.Fatalf("recovered: Intel %t, NVIDIA %t; want only the Intel GPU", restarted.DeviceRecovered(intel),
			restarted.DeviceRecovered(nvidia))
	}
	for _, blob := range []string{"blob-intel", "blob-nvidia"} {
		if got := quarantine.Decision(blob); got != hardwarestall.DecisionGPUFailing {
			t.Fatalf("%s = %s after the startup probes; want it still waiting for an administrator", blob, got)
		}
	}
}

// TestAGPUThisProcessNeverSawPassIsCheckedInFullAfterItsCooldown is the ship
// review's recovery finding: the check after a cooldown ran only the graphs
// that had passed on the device in this process, so a device whose startup
// probes all failed was never checked, and "The GPU has recovered since"
// never showed. With nothing to run again, the device's full startup probe
// set runs (its cached failures forgotten), and the device is recovered when
// every graph passes; a graph that still fails leaves it not recovered.
func TestAGPUThisProcessNeverSawPassIsCheckedInFullAfterItsCooldown(t *testing.T) {
	captureWarnings(t)
	for _, healthy := range []bool{true, false} {
		t.Run(map[bool]string{true: "its probes pass", false: "a probe still fails"}[healthy], func(t *testing.T) {
			now := time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC)
			shared := hardwarestall.New(30 * time.Minute)
			shared.SetClock(func() time.Time { return now })
			service, _ := newTwoDeviceService(t, Config{HardwareStall: shared})
			fake := &fakeProber{fail: map[string]bool{"vaapi/sprite_tile": true}}
			fake.install(t, service)
			shared.SetRecoveryCheck(service.checkDeviceRecovered)
			key := hardwarestall.DeviceKey(fakeIntel.Backend, fakeIntel.RuntimeSelector)
			if service.graphProbePassed(context.Background(), fakeIntel, hwgraph.SpriteTile, true) {
				t.Fatal("the startup sprite probe passed; the device would have a graph to run again")
			}
			for _, blob := range []string{"blob-a", "blob-b", "blob-c"} {
				shared.Trip(hardwarestall.Stall{Source: hardwarestall.SourceGeneratedAssets, Device: key,
					Backend: "vaapi", Trigger: hardwarestall.TriggerHardwareDecodeError,
					Operation: hardwarestall.OperationSprite, File: hardwarestall.File{BlobID: blob}})
			}
			shared.Wait()
			if !shared.Open(key) || shared.Quarantine().Decision("blob-a") != hardwarestall.DecisionGPUFailing {
				t.Fatalf("open %t, blob-a %s", shared.Open(key), shared.Quarantine().Decision("blob-a"))
			}
			if healthy {
				fake.mu.Lock()
				delete(fake.fail, "vaapi/sprite_tile")
				fake.mu.Unlock()
			}
			before := fake.count("vaapi/sprite_tile")
			now = now.Add(31 * time.Minute)
			shared.Open(key)
			shared.Wait()
			if runs := fake.count("vaapi/sprite_tile") - before; runs != 1 {
				t.Fatalf("the check after the cooldown ran the sprite graph %d times; want the full set once", runs)
			}
			if shared.DeviceRecovered(key) != healthy || shared.Quarantine().Decision("blob-a") != hardwarestall.DecisionGPUFailing {
				t.Fatalf("recovered %t (want %t), blob-a %s", shared.DeviceRecovered(key), healthy,
					shared.Quarantine().Decision("blob-a"))
			}
		})
	}
}

// failingQuarantineStore is a quarantine store whose list cannot be read
// while down.
type failingQuarantineStore struct {
	mu   sync.Mutex
	down bool
}

func (store *failingQuarantineStore) RecordGPUFileStall(_ context.Context, stall hardwarestall.FileStall) (hardwarestall.QuarantineEntry, error) {
	return hardwarestall.QuarantineEntry{Decision: hardwarestall.DecisionPending, Revision: stall.Revision,
		Device: stall.Device}, nil
}

func (store *failingQuarantineStore) GPUQuarantineState(context.Context) (map[string]hardwarestall.QuarantineEntry, int64, error) {
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.down {
		return nil, 0, errors.New("database unavailable")
	}
	return map[string]hardwarestall.QuarantineEntry{"blob-8k": {Decision: hardwarestall.DecisionPending, Revision: 1}}, 1, nil
}

func (store *failingQuarantineStore) MarkGPUFailing(context.Context, []string, string, int64) (map[string]hardwarestall.QuarantineEntry, error) {
	return map[string]hardwarestall.QuarantineEntry{}, nil
}

// TestEveryHardwareLaunchIsRefusedUntilTheListLoads is a regression test: a failed startup load left the list empty and every quarantined file went
// back to the GPU. Until the list loads every launch of every file is refused
// (fail closed) and software redoes it; after a successful load only the
// files on the list are refused.
func TestEveryHardwareLaunchIsRefusedUntilTheListLoads(t *testing.T) {
	captureWarnings(t)
	store := &failingQuarantineStore{down: true}
	quarantine := hardwarestall.NewQuarantine(store)
	if err := quarantine.Start(context.Background()); err == nil {
		t.Fatal("the failed load was not reported")
	}
	defer quarantine.Shutdown()
	shared := hardwarestall.New(0)
	shared.SetQuarantine(quarantine)
	breaker := &hardwareDecodeBreaker{shared: shared}
	ffmpeg, launches := quarantineLaunches(t, breaker)
	for _, blob := range []string{"blob-8k", "blob-1080p"} {
		ctx := hardwarestall.WithFile(context.Background(), hardwarestall.File{BlobID: blob})
		for name, launch := range launches {
			if err := launch(ctx); !errors.Is(err, errFileGPUQuarantined) || !errors.Is(err, errHardwareDecodeStalled) {
				t.Fatalf("%s of %s before the list loaded = %v; want a refusal software redoes", name, blob, err)
			}
		}
	}
	if calls := argsLog(t, ffmpeg); len(calls) != 0 {
		t.Fatalf("a launch ran FFmpeg before the list loaded: %q", calls)
	}
	store.mu.Lock()
	store.down = false
	store.mu.Unlock()
	if err := quarantine.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	listed := hardwarestall.WithFile(context.Background(), hardwarestall.File{BlobID: "blob-8k"})
	if err := launches["sprite tile"](listed); !errors.Is(err, errFileGPUQuarantined) {
		t.Fatalf("the listed file's sprite tile after the load = %v; want it still refused", err)
	}
	other := hardwarestall.WithFile(context.Background(), hardwarestall.File{BlobID: "blob-1080p"})
	if err := launches["sprite tile"](other); errors.Is(err, errFileGPUQuarantined) {
		t.Fatalf("an unlisted file's sprite tile after the load was refused: %v", err)
	}
	if calls := argsLog(t, ffmpeg); hardwareCalls(calls) != 1 {
		t.Fatalf("the unlisted file did not decode on the GPU after the load: %q", calls)
	}
}
