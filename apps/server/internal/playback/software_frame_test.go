package playback

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

func transcodePlan(sourceWidth, sourceHeight, boxWidth, boxHeight int64) transcode.Plan {
	return transcode.Plan{Intent: transcode.IntentTranscode,
		Video:       transcode.Stream{Action: transcode.ActionTranscode, SourceCodec: "hevc", OutputCodec: "h264"},
		SourceWidth: sourceWidth, SourceHeight: sourceHeight, ExpectedWidth: boxWidth, ExpectedHeight: boxHeight}
}

// TestSoftwareVRFrameRules are the software size rules: a software
// transcode of a VR frame keeps its longer edge within the cap and its area
// within a 2:1 frame of that width, never upscales, and leaves flat video
// and derived 2D eyes (an exact client geometry) alone.
func TestSoftwareVRFrameRules(t *testing.T) {
	sbs := storage.PlaybackSession{ViewMode: string(ViewModeViewport2D), Projection: "equirectangular_180", StereoLayout: "side_by_side"}
	tb := storage.PlaybackSession{ViewMode: string(ViewModeViewport2D), Projection: "equirectangular_360", StereoLayout: "top_bottom"}
	fisheye := storage.PlaybackSession{ViewMode: string(ViewModeNative), Projection: "fisheye_190", StereoLayout: "side_by_side"}
	flat := storage.PlaybackSession{ViewMode: string(ViewModeNative), Projection: "rectilinear", StereoLayout: "mono"}
	derived := storage.PlaybackSession{ViewMode: string(ViewModeDerived2D), Projection: "equirectangular_180", StereoLayout: "side_by_side"}
	for _, test := range []struct {
		name          string
		session       storage.PlaybackSession
		plan          transcode.Plan
		width, height int64
		capped        bool
	}{
		{"8K SBS 180 at the 4096 client cap", sbs, transcodePlan(8192, 4096, 4096, 2048), 2880, 1440, true},
		{"7K SBS 180 without a client box", sbs, transcodePlan(7200, 3600, 0, 0), 2880, 1440, true},
		{"square top-bottom 360 keeps the area cap", tb, transcodePlan(4096, 4096, 4096, 4096), 2036, 2036, true},
		{"fisheye SBS", fisheye, transcodePlan(5760, 2880, 4096, 2048), 2880, 1440, true},
		{"VR already within the cap", sbs, transcodePlan(8192, 4096, 1920, 960), 1920, 960, false},
		{"VR source below the cap is never upscaled", sbs, transcodePlan(2560, 1280, 4096, 2048), 4096, 2048, false},
		{"unknown source uses the client box", sbs, transcodePlan(0, 0, 4096, 2048), 2880, 1440, true},
		{"nothing known keeps edge and area caps", sbs, transcodePlan(0, 0, 0, 0), 2036, 2036, true},
		{"flat 4K is unchanged", flat, transcodePlan(3840, 2160, 3840, 2160), 3840, 2160, false},
		{"derived 2D eye geometry is exact", derived, transcodePlan(8192, 4096, 3840, 2160), 3840, 2160, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			width, height, capped := softwareVRFrame(test.session, test.plan, 2880)
			if width != test.width || height != test.height || capped != test.capped {
				t.Fatalf("frame = %dx%d capped %t; want %dx%d capped %t", width, height, capped,
					test.width, test.height, test.capped)
			}
		})
	}
	if width, height, capped := softwareVRFrame(sbs, transcodePlan(8192, 4096, 4096, 2048), 2048); width != 2048 ||
		height != 1024 || !capped {
		t.Fatalf("a configured 2048 cap gave %dx%d capped %t", width, height, capped)
	}
	copyPlan := transcodePlan(8192, 4096, 4096, 2048)
	copyPlan.Video.Action = transcode.ActionCopy
	if _, _, capped := softwareVRFrame(sbs, copyPlan, 2880); capped {
		t.Fatal("a copied video stream was resized")
	}
}

// TestSoftwareVRTranscodeUsesTheSustainableFrameAndFastPreset checks the
// FFmpeg arguments: software gets the capped frame, the configured preset
// and threads; the GPU keeps the client's box.
func TestSoftwareVRTranscodeUsesTheSustainableFrameAndFastPreset(t *testing.T) {
	plan, err := json.Marshal(transcode.Plan{Intent: transcode.IntentTranscode,
		Video:    transcode.Stream{Action: transcode.ActionTranscode, SourceCodec: "hevc", OutputCodec: "h264"},
		Audio:    transcode.Stream{Action: transcode.ActionCopy, SourceCodec: "aac", OutputCodec: "aac"},
		Subtitle: transcode.Stream{Action: transcode.ActionOmit}, ExpectedWidth: 4096, ExpectedHeight: 2048,
		SourceWidth: 8192, SourceHeight: 4096, ExpectedBitrate: 20_000_000})
	if err != nil {
		t.Fatal(err)
	}
	session := storage.PlaybackSession{Intent: "transcode", StreamPlanJSON: string(plan), ExecutorDevice: "/dev/dri/renderD128",
		ViewMode: string(ViewModeViewport2D), Projection: "equirectangular_180", StereoLayout: "side_by_side"}
	arguments := func(config DeliveryConfig, executor string) string {
		t.Helper()
		capturePath := filepath.Join(t.TempDir(), "arguments.txt")
		ffmpegPath := filepath.Join(t.TempDir(), "ffmpeg")
		if err := os.WriteFile(ffmpegPath, []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" > "+shellQuote(capturePath)+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		config.FFmpegPath = ffmpegPath
		service := &DeliveryService{config: config}
		if err := service.invokeFFmpegExecutor(context.Background(), "input.mp4", t.TempDir(), session, executor, decodeOnDevice); err != nil {
			t.Fatal(err)
		}
		body, err := os.ReadFile(capturePath)
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	software := arguments(DeliveryConfig{SoftwareThreads: 6}, "software")
	if !strings.Contains(software, "scale=w='min(iw,2880)':h='min(ih,1440)'") ||
		!strings.Contains(software, "-preset superfast") || strings.Contains(software, "veryfast") ||
		!strings.Contains(software, "-tune zerolatency") || !strings.Contains(software, "-threads 4 -protocol_whitelist file,crypto,data -i input.mp4") ||
		!strings.Contains(software, "-c:v libx264 -preset superfast -tune zerolatency -threads 2") {
		t.Fatalf("software VR arguments: %s", software)
	}
	configured := arguments(DeliveryConfig{SoftwareVRMaxWidth: 2048, SoftwarePreset: "ultrafast", SoftwareThreads: 2}, "software")
	if !strings.Contains(configured, "scale=w='min(iw,2048)':h='min(ih,1024)'") || !strings.Contains(configured, "-preset ultrafast") {
		t.Fatalf("configured software VR arguments: %s", configured)
	}
	if automatic := arguments(DeliveryConfig{}, "software"); !strings.Contains(automatic, "-threads ") {
		t.Fatalf("software threads were not set: %s", automatic)
	}
	hardware := arguments(DeliveryConfig{SoftwareThreads: 6}, "vaapi")
	// A hardware decode has one decoder thread and none of the
	// software budget.
	if !strings.Contains(hardware, "scale_vaapi=w='min(iw,4096)':h='min(ih,2048)'") ||
		strings.Count(hardware, "-threads") != 1 || !strings.Contains(hardware, "-threads 1 -hwaccel vaapi") ||
		strings.Contains(hardware, "-preset") {
		t.Fatalf("hardware VR arguments changed: %s", hardware)
	}
}
