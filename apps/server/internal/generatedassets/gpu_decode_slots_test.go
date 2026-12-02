package generatedassets

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/hardwarestall"
	"github.com/Velvet-Project/velvet-server/internal/hwgraph"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// writeOutputRule makes the fake FFmpeg write its last argument (the output)
// and succeed.
const writeOutputRule = logArgsRule + "for argument do output=$argument; done; : > \"$output\"; exit 0\n"

// intelSlotsBreaker is a process breaker whose decode slots read
// /dev/dri/renderD128 as an Intel GPU and renderD129 as an AMD one.
func intelSlotsBreaker() *hardwarestall.Breaker {
	shared := hardwarestall.New(0)
	shared.DecodeSlots().SetVendorResolver(func(device string) hardwarestall.Vendor {
		switch device {
		case "/dev/dri/renderD128":
			return hardwarestall.VendorIntel
		case "/dev/dri/renderD129":
			return hardwarestall.VendorAMD
		}
		return hardwarestall.DeviceVendor(device)
	})
	return shared
}

var eightKHEVC = hwgraph.Source{Codec: "hevc", Width: 7680, Height: 3840}

// TestABusyDecodeSlotSendsGeneratedWorkToSoftware checks that
// while another decode of a beyond-UHD HEVC source holds an
// Intel GPU's one slot, a generated decode of another waits at most its
// bound and then is refused before FFmpeg starts, as on a paused device, so
// software redoes it. Nothing is blamed: no trip, no quarantine. An AMD GPU
// and a UHD source are not bounded.
func TestABusyDecodeSlotSendsGeneratedWorkToSoftware(t *testing.T) {
	captureWarnings(t)
	shared := intelSlotsBreaker()
	breaker := &hardwareDecodeBreaker{shared: shared, stallTimeout: time.Minute, slotWait: 50 * time.Millisecond}
	ffmpeg, _ := fakeFrameFFmpeg(t, writeOutputRule)
	generator := stalledHardwareGenerator(ffmpeg, breaker)
	generator.source = eightKHEVC
	hold, err := shared.DecodeSlots().AcquireInteractive(context.Background(), "/dev/dri/renderD128",
		hardwarestall.DecodeClassHEVCBeyondUHD, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer hold()
	ctx := hardwarestall.WithFile(context.Background(), hardwarestall.File{BlobID: "blob-8k"})
	tile := func(generator ffmpegGenerator) error {
		_, err := generator.grabSpriteFrame(ctx, "scene.mp4", filepath.Join(t.TempDir(), "tile.jpg"), 1,
			GenerateThumbnailParams{Width: 160, Height: 90})
		return err
	}
	err = tile(generator)
	if !errors.Is(err, errDecodeSlotBusy) || !errors.Is(err, errHardwareDecodeStalled) || !errors.Is(err, errDecodePaused) ||
		!errors.Is(err, hardwarestall.ErrDecodeSlotBusy) {
		t.Fatalf("a tile beside a held slot = %v; want a refusal software redoes", err)
	}
	if code, _ := classifyGenerationFailure(err); code != "hardware_decode_stalled" {
		t.Fatalf("refusal code = %s", code)
	}
	if calls := argsLog(t, ffmpeg); len(calls) != 0 {
		t.Fatalf("FFmpeg ran beside a held slot: %q", calls)
	}
	shared.Wait()
	if shared.FileExcluded("blob-8k") || shared.Open("/dev/dri/renderD128") {
		t.Fatal("a busy slot blamed the file or the device")
	}
	if err := generator.runSeekVideo(ctx, []string{"-hwaccel", "vaapi", "-i", "scene.mp4", "-y",
		filepath.Join(t.TempDir(), "seek.mp4")}); !errors.Is(err, errDecodeSlotBusy) {
		t.Fatalf("a seek video beside a held slot = %v", err)
	}
	uhd := generator
	uhd.source = hwgraph.Source{Codec: "hevc", Width: 3840, Height: 2160}
	if err := tile(uhd); err != nil {
		t.Fatalf("a UHD tile = %v; want it unbounded", err)
	}
	amd := generator
	amd.device = "/dev/dri/renderD129"
	if err := tile(amd); err != nil {
		t.Fatalf("an AMD tile = %v; want it unbounded", err)
	}
	nvidia := generator
	nvidia.hwaccel, nvidia.device = "cuda", "0"
	if err := tile(nvidia); err != nil {
		t.Fatalf("an NVIDIA tile = %v; want it unbounded", err)
	}
}

// TestPlaybackStopsAGeneratedDecodeForItsSlot: a generated decode running in
// the slot is stopped when playback asks for it, ends as a refusal software
// redoes (never a stall), and playback has the slot at once.
func TestPlaybackStopsAGeneratedDecodeForItsSlot(t *testing.T) {
	captureWarnings(t)
	shortKillGrace(t, 200*time.Millisecond)
	shared := intelSlotsBreaker()
	breaker := &hardwareDecodeBreaker{shared: shared, stallTimeout: time.Minute}
	ffmpeg, _ := fakeFrameFFmpeg(t, hardwareExitsOnKillRule)
	generator := stalledHardwareGenerator(ffmpeg, breaker)
	generator.source = eightKHEVC
	ctx := hardwarestall.WithFile(context.Background(), hardwarestall.File{BlobID: "blob-8k"})
	done := make(chan error, 1)
	go func() {
		_, err := generator.grabSpriteFrame(ctx, "scene.mp4", filepath.Join(t.TempDir(), "tile.jpg"), 1,
			GenerateThumbnailParams{Width: 160, Height: 90})
		done <- err
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		limits := shared.DecodeSlots().Limits([]string{"/dev/dri/renderD128"})
		if len(limits) == 1 && limits[0].InUse == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the generated decode never took the slot")
		}
		time.Sleep(10 * time.Millisecond)
	}
	started := time.Now()
	playback, err := shared.DecodeSlots().AcquireInteractive(context.Background(), "/dev/dri/renderD128",
		hardwarestall.DecodeClassHEVCBeyondUHD, 2*hardwarestall.KillGrace)
	if err != nil || time.Since(started) > 2*time.Second {
		t.Fatalf("playback = %v after %s", err, time.Since(started))
	}
	defer playback()
	err = <-done
	if !errors.Is(err, errDecodeYielded) || !errors.Is(err, errHardwareDecodeStalled) || !errors.Is(err, errDecodePaused) {
		t.Fatalf("the stopped decode = %v; want a yield software redoes", err)
	}
	shared.Wait()
	if shared.FileExcluded("blob-8k") || shared.Open("/dev/dri/renderD128") {
		t.Fatal("a yield blamed the file or the device")
	}
}

// TestBoundedPreviewsDecodeOneCutPerRun: a preview opens one decoder per cut,
// so on a device that runs one beyond-UHD HEVC decode at a time each FFmpeg
// run decodes one cut; an unbounded device keeps one run for every cut.
func TestBoundedPreviewsDecodeOneCutPerRun(t *testing.T) {
	captureWarnings(t)
	params := GenerateThumbnailParams{AssetType: string(storage.SeekAssetPreview), Width: 320, Height: 180,
		SegmentMS: 1000, SegmentStarts: []int64{0, 5000, 10000}}
	for _, test := range []struct {
		name, hwaccel, device string
		runs, inputs          int
	}{
		{"Intel", "vaapi", "/dev/dri/renderD128", 3, 1},
		{"AMD", "vaapi", "/dev/dri/renderD129", 1, 3},
		{"NVIDIA", "cuda", "0", 1, 3},
	} {
		t.Run(test.name, func(t *testing.T) {
			ffmpeg, _ := fakeFrameFFmpeg(t, writeOutputRule)
			generator := ffmpegGenerator{path: ffmpeg, hwaccel: test.hwaccel, device: test.device, source: eightKHEVC,
				decode: &hardwareDecodeBreaker{shared: intelSlotsBreaker(), stallTimeout: time.Minute}}
			if err := generator.generatePreviewParts(context.Background(), "scene.mp4",
				filepath.Join(t.TempDir(), "preview.mp4"), params, hardwarestall.OperationPreview,
				segmentedPreviewArgs); err != nil {
				t.Fatal(err)
			}
			calls := argsLog(t, ffmpeg)
			if hardwareCalls(calls) != test.runs {
				t.Fatalf("hardware runs = %d; want %d: %q", hardwareCalls(calls), test.runs, calls)
			}
			for _, call := range calls {
				if strings.Contains(call, "-hwaccel") && strings.Count(call, " -i ") != test.inputs {
					t.Fatalf("a run decodes %d cuts; want %d: %s", strings.Count(call, " -i "), test.inputs, call)
				}
			}
		})
	}
}

// TestDevicesReportTheirDecodeLimits: the media devices view lists an Intel
// GPU's limit and what holds it; another vendor's GPU lists none.
func TestDevicesReportTheirDecodeLimits(t *testing.T) {
	captureWarnings(t)
	shared := intelSlotsBreaker()
	service, _ := newTwoDeviceService(t, Config{HardwareStall: shared})
	hold, err := shared.DecodeSlots().AcquireInteractive(context.Background(), fakeIntel.RuntimeSelector,
		hardwarestall.DecodeClassHEVCBeyondUHD, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer hold()
	reports, err := service.MediaDevices(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, report := range reports {
		switch report.Backend {
		case fakeIntel.Backend:
			if len(report.DecodeLimits) != 1 || report.DecodeLimits[0].Class != hardwarestall.DecodeClassHEVCBeyondUHD ||
				report.DecodeLimits[0].Limit != 1 || report.DecodeLimits[0].InUse != 1 || report.DecodeLimits[0].Interactive != 1 {
				t.Fatalf("Intel limits = %+v", report.DecodeLimits)
			}
		default:
			if len(report.DecodeLimits) != 0 {
				t.Fatalf("%s limits = %+v", report.Backend, report.DecodeLimits)
			}
		}
	}
}

// TestADecodeThatWaitedForItsSlotIsCheckedAgain: a seek video or a rendition
// that waited for an Intel GPU's beyond-UHD HEVC slot does not start FFmpeg
// once it has the slot if, while it waited, the device paused (the holder
// stalled, its killed FFmpeg perhaps still in the driver) or a sibling decode
// put the file on the GPU quarantine list: it is refused as on a paused
// device, so software redoes it, and the slot is free again.
func TestADecodeThatWaitedForItsSlotIsCheckedAgain(t *testing.T) {
	captureWarnings(t)
	rendition := GenerateThumbnailParams{AssetType: "transcoded_rendition", Width: 1920, Height: 960,
		StreamPlan: transcode.Plan{Intent: transcode.IntentTranscode,
			Video: transcode.Stream{Action: transcode.ActionTranscode}, Audio: transcode.Stream{Action: transcode.ActionOmit},
			Subtitle: transcode.Stream{Action: transcode.ActionOmit}}}
	launches := []struct {
		name   string
		launch func(ffmpegGenerator, context.Context) error
	}{
		{"seek video", func(generator ffmpegGenerator, ctx context.Context) error {
			return generator.runSeekVideo(ctx, []string{"-hwaccel", "vaapi", "-i", "scene.mp4", "-y",
				filepath.Join(t.TempDir(), "seek.mp4")})
		}},
		{"rendition", func(generator ffmpegGenerator, ctx context.Context) error {
			generator.decode, generator.gate = nil, generator.decode
			return generator.generateTranscodedRendition(ctx, "scene.mp4", filepath.Join(t.TempDir(), "rendition.mp4"), rendition)
		}},
	}
	changes := []struct {
		name   string
		change func(*hardwarestall.Breaker)
		want   error
	}{
		{"device paused", func(shared *hardwarestall.Breaker) {
			shared.Trip(hardwarestall.Stall{Device: "/dev/dri/renderD128", Trigger: hardwarestall.TriggerProcessAbandoned,
				Operation: hardwarestall.OperationSprite, Reason: "a sprite tile stalled"})
		}, errDecodePaused},
		{"file quarantined", func(shared *hardwarestall.Breaker) {
			shared.Trip(hardwarestall.Stall{Device: "/dev/dri/renderD128",
				Trigger: hardwarestall.TriggerHardwareDecodeError, Operation: hardwarestall.OperationSprite,
				File: hardwarestall.File{BlobID: "blob-8k"}})
		}, errFileGPUQuarantined},
	}
	for _, launch := range launches {
		for _, change := range changes {
			t.Run(launch.name+"/"+change.name, func(t *testing.T) {
				shared := intelSlotsBreaker()
				breaker := &hardwareDecodeBreaker{shared: shared, stallTimeout: time.Minute, slotWait: 10 * time.Second}
				ffmpeg, _ := fakeFrameFFmpeg(t, writeOutputRule)
				generator := stalledHardwareGenerator(ffmpeg, breaker)
				generator.source = eightKHEVC
				hold, err := shared.DecodeSlots().AcquireInteractive(context.Background(), "/dev/dri/renderD128",
					hardwarestall.DecodeClassHEVCBeyondUHD, 0)
				if err != nil {
					t.Fatal(err)
				}
				ctx := hardwarestall.WithFile(context.Background(), hardwarestall.File{BlobID: "blob-8k"})
				done := make(chan error, 1)
				go func() { done <- launch.launch(generator, ctx) }()
				// The launch check has passed; the decode waits for the slot.
				time.Sleep(200 * time.Millisecond)
				change.change(shared)
				hold()
				err = <-done
				if !errors.Is(err, change.want) || !errors.Is(err, errHardwareDecodeStalled) {
					t.Fatalf("after the wait = %v; want %v", err, change.want)
				}
				if calls := argsLog(t, ffmpeg); hardwareCalls(calls) != 0 {
					t.Fatalf("FFmpeg ran after the wait: %q", calls)
				}
				shared.Wait()
				if limits := shared.DecodeSlots().Limits([]string{"/dev/dri/renderD128"}); len(limits) != 1 || limits[0].InUse != 0 {
					t.Fatalf("the slot is still held: %+v", limits)
				}
			})
		}
	}
}
