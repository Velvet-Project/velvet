package playback

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/hwgraph"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// A live transcode keeps its frames on the GPU from decode
// through the GPU scaler to the hardware encoder on every vendor with a GPU
// scaler (hwgraph PlaybackTranscode), not only on VAAPI; AMD AMF and ARM
// decode on the GPU and scale on the CPU. A missing GPU scaler and an HDR
// tone map keep the decode on the GPU but scale on the CPU.
func TestLiveTranscodeUsesEachVendorsGraph(t *testing.T) {
	plan := transcode.Plan{Intent: transcode.IntentTranscode,
		Video:         transcode.Stream{Action: transcode.ActionTranscode, SourceCodec: "hevc", OutputCodec: "h264"},
		Audio:         transcode.Stream{Action: transcode.ActionOmit},
		Subtitle:      transcode.Stream{Action: transcode.ActionOmit},
		ExpectedWidth: 1920, ExpectedHeight: 1080, ExpectedFrameRate: 30}
	toneMapped := plan
	toneMapped.ToneMapHDR = true
	noScaler := hwgraph.NewBuild([]string{"scale"}, []string{"h264_nvenc"}, nil)
	for _, test := range []struct {
		name, executor, device string
		plan                   transcode.Plan
		build                  func() hwgraph.Build
		want, absent           []string
	}{
		{name: "NVIDIA", executor: "nvidia", device: "0", plan: plan, want: []string{
			"-hwaccel cuda -hwaccel_device 0 -hwaccel_output_format cuda -protocol_whitelist file,crypto,data -i input.mp4",
			"-vf scale_cuda=w='min(iw,1920)':h='min(ih,1080)':force_original_aspect_ratio=decrease:force_divisible_by=2:format=nv12 -c:v h264_nvenc -gpu 0",
			"-r 30"}, absent: []string{"fps=", "hwupload"}},
		{name: "Intel QSV", executor: "qsv", device: "/dev/dri/renderD128", plan: plan, want: []string{
			"-hwaccel qsv -qsv_device /dev/dri/renderD128 -hwaccel_output_format qsv -protocol_whitelist file,crypto,data -i input.mp4",
			"-vf vpp_qsv=w='trunc(min(min(iw,1920),min(ih,1080)*iw/ih)/2)*2':h='trunc(min(min(ih,1080),min(iw,1920)*ih/iw)/2)*2':format=nv12 -c:v h264_qsv"}},
		{name: "VAAPI", executor: "vaapi", device: "/dev/dri/renderD128", plan: plan, want: []string{
			"-hwaccel vaapi -hwaccel_device /dev/dri/renderD128 -hwaccel_output_format vaapi -protocol_whitelist file,crypto,data -i input.mp4",
			"scale_vaapi=w='min(iw,1920)':h='min(ih,1080)':force_original_aspect_ratio=decrease:force_divisible_by=2:format=nv12 -c:v h264_vaapi"}},
		{name: "Apple VideoToolbox", executor: "videotoolbox", plan: plan, want: []string{
			"-hwaccel videotoolbox -hwaccel_output_format videotoolbox_vld -protocol_whitelist file,crypto,data -i input.mp4",
			"-vf scale_vt=w='trunc(min(min(iw,1920),min(ih,1080)*iw/ih)/2)*2':h='trunc(min(min(ih,1080),min(iw,1920)*ih/iw)/2)*2' -c:v h264_videotoolbox"}},
		{name: "AMD AMF", executor: "amf", device: "0", plan: plan, want: []string{
			"-hwaccel d3d11va -hwaccel_device 0 -protocol_whitelist file,crypto,data -i input.mp4",
			"fps=30,scale=w='min(iw,1920)':h='min(ih,1080)':force_original_aspect_ratio=decrease:force_divisible_by=2 -c:v h264_amf -usage transcoding"},
			absent: []string{"-hwaccel_output_format"}},
		{name: "ARM v4l2m2m", executor: "v4l2m2m", plan: plan, want: []string{
			"-c:v hevc_v4l2m2m -protocol_whitelist file,crypto,data -i input.mp4", "-c:v h264_v4l2m2m"}, absent: []string{"-hwaccel"}},
		{name: "NVIDIA without a CUDA scaler", executor: "nvidia", device: "0", plan: plan,
			build: func() hwgraph.Build { return noScaler }, want: []string{
				"-hwaccel cuda -hwaccel_device 0 -protocol_whitelist file,crypto,data -i input.mp4",
				"fps=30,scale=w='min(iw,1920)':h='min(ih,1080)':force_original_aspect_ratio=decrease:force_divisible_by=2 -c:v h264_nvenc"},
			absent: []string{"-hwaccel_output_format", "scale_cuda"}},
		{name: "VideoToolbox tone map", executor: "videotoolbox", plan: toneMapped, want: []string{
			"-hwaccel videotoolbox -protocol_whitelist file,crypto,data -i input.mp4", "zscale=t=linear", "-c:v h264_videotoolbox"},
			absent: []string{"-hwaccel_output_format", "scale_vt"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			capturePath := filepath.Join(t.TempDir(), "arguments.txt")
			ffmpegPath := filepath.Join(t.TempDir(), "ffmpeg")
			script := "#!/bin/sh\nprintf '%s\\n' \"$*\" > " + shellQuote(capturePath) + "\n"
			if err := os.WriteFile(ffmpegPath, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(test.plan)
			if err != nil {
				t.Fatal(err)
			}
			service := &DeliveryService{config: DeliveryConfig{FFmpegPath: ffmpegPath, GraphBuild: test.build}}
			if err := service.invokeFFmpegExecutor(context.Background(), "input.mp4", t.TempDir(), storage.PlaybackSession{
				Intent: "transcode", Executor: test.executor, ExecutorDevice: test.device, StreamPlanJSON: string(encoded),
			}, test.executor, decodeOnDevice); err != nil {
				t.Fatal(err)
			}
			captured, err := os.ReadFile(capturePath)
			if err != nil {
				t.Fatal(err)
			}
			arguments := string(captured)
			for _, want := range test.want {
				if !strings.Contains(arguments, want) {
					t.Errorf("%s live transcode lacks %q:\n%s", test.name, want, arguments)
				}
			}
			for _, absent := range test.absent {
				if strings.Contains(arguments, absent) {
					t.Errorf("%s live transcode has %q:\n%s", test.name, absent, arguments)
				}
			}
		})
	}
}

// A live transcode encodes in the mode its device's capability
// probe proved (DeliveryConfig.EncodeMode), after the encoder's own options
// and with live playback's rate control; software never asks for a mode.
func TestLiveTranscodeEncodesInTheProvenMode(t *testing.T) {
	plan := transcode.Plan{Intent: transcode.IntentTranscode,
		Video:         transcode.Stream{Action: transcode.ActionTranscode, SourceCodec: "h264", OutputCodec: "h264"},
		Audio:         transcode.Stream{Action: transcode.ActionOmit},
		Subtitle:      transcode.Stream{Action: transcode.ActionOmit},
		ExpectedWidth: 1280, ExpectedHeight: 720, ExpectedBitrate: 4_000_000}
	encoded, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		executor, device, mode, want string
	}{
		{"qsv", "/dev/dri/renderD128", "low_power_on", "-c:v h264_qsv -low_power 1 "},
		{"qsv", "/dev/dri/renderD128", "low_power_off", "-c:v h264_qsv -low_power 0 "},
		{"vaapi", "/dev/dri/renderD128", "low_power_on", "-c:v h264_vaapi -low_power 1 "},
		{"qsv", "/dev/dri/renderD128", "", "-c:v h264_qsv"},
		{"software", "", "low_power_on", "-c:v libx264 -preset"},
	} {
		capturePath := filepath.Join(t.TempDir(), "arguments.txt")
		ffmpegPath := filepath.Join(t.TempDir(), "ffmpeg")
		script := "#!/bin/sh\nprintf '%s\\n' \"$*\" > " + shellQuote(capturePath) + "\n"
		if err := os.WriteFile(ffmpegPath, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		var asked []string
		service := &DeliveryService{config: DeliveryConfig{FFmpegPath: ffmpegPath,
			EncodeMode: func(executor, device string) string {
				asked = append(asked, executor+" "+device)
				return test.mode
			}}}
		if err := service.invokeFFmpegExecutor(context.Background(), "input.mp4", t.TempDir(), storage.PlaybackSession{
			Intent: "transcode", Executor: test.executor, ExecutorDevice: test.device, StreamPlanJSON: string(encoded),
		}, test.executor, decodeOnDevice); err != nil {
			t.Fatal(err)
		}
		captured, err := os.ReadFile(capturePath)
		if err != nil {
			t.Fatal(err)
		}
		arguments := string(captured)
		if !strings.Contains(arguments, test.want) ||
			!strings.Contains(arguments, "-b:v 4000000 -maxrate 4000000 -bufsize 8000000") {
			t.Errorf("%s in mode %q: live transcode lacks %q or its rate control:\n%s", test.executor, test.mode, test.want,
				arguments)
		}
		if test.mode == "" && strings.Contains(arguments, "-low_power") {
			t.Errorf("the defaults added a mode option:\n%s", arguments)
		}
		if test.executor == "software" && (len(asked) != 0 || strings.Contains(arguments, "-low_power")) {
			t.Errorf("software asked for a mode (%v):\n%s", asked, arguments)
		}
		if test.executor != "software" && (len(asked) != 1 || asked[0] != test.executor+" "+test.device) {
			t.Errorf("mode asked for %v", asked)
		}
	}
}

// A live HEVC conversion signals Main and hvc1 and sends its encoder 8-bit frames.
func TestLiveHEVCTranscodeUsesEachVendorsEncoder(t *testing.T) {
	plan := transcode.Plan{Intent: transcode.IntentTranscode,
		Video:         transcode.Stream{Action: transcode.ActionTranscode, SourceCodec: "hevc", OutputCodec: "hevc"},
		Audio:         transcode.Stream{Action: transcode.ActionOmit},
		Subtitle:      transcode.Stream{Action: transcode.ActionOmit},
		ExpectedWidth: 3840, ExpectedHeight: 2160, ExpectedFrameRate: 30, OutputLevel: "5.1", LevelCeiling: "5.1"}
	for _, test := range []struct {
		name, executor, device string
		want, absent           []string
		build                  func() hwgraph.Build
	}{
		{"NVIDIA", "nvidia", "0", []string{"-c:v hevc_nvenc -gpu 0", "-profile:v main -level:v 5.1 -tag:v hvc1",
			"-hwaccel_output_format cuda"}, nil, func() hwgraph.Build {
			return hwgraph.NewBuild([]string{"scale_cuda"}, []string{"hevc_nvenc"}, nil)
		}},
		{"NVIDIA without a CUDA scaler", "nvidia", "0", []string{
			"force_divisible_by=2,format=nv12 -c:v hevc_nvenc -gpu 0",
		}, []string{"-hwaccel_output_format"}, func() hwgraph.Build {
			return hwgraph.NewBuild([]string{"scale"}, []string{"hevc_nvenc"}, nil)
		}},
		{"Intel QSV", "qsv", "/dev/dri/renderD128", []string{"-c:v hevc_qsv", "-level:v 51 -tier:v main -tag:v hvc1"}, nil, nil},
		{"VAAPI", "vaapi", "/dev/dri/renderD128", []string{"-c:v hevc_vaapi", "-level:v 5.1 -tag:v hvc1"}, nil, nil},
		{"Apple VideoToolbox", "videotoolbox", "", []string{"-c:v hevc_videotoolbox", "-profile:v main -tag:v hvc1"},
			[]string{"-level:v"}, nil},
		{"AMD AMF", "amf", "0", []string{"format=nv12 -c:v hevc_amf -usage transcoding", "-level:v 5.1 -tag:v hvc1"}, nil, nil},
		{"ARM v4l2m2m", "v4l2m2m", "", []string{"format=yuv420p -c:v hevc_v4l2m2m", "-tag:v hvc1"},
			[]string{"-profile:v", "-level:v"}, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			ffmpegPath, capturePath := captureFFmpeg(t)
			encoded, err := json.Marshal(plan)
			if err != nil {
				t.Fatal(err)
			}
			service := &DeliveryService{config: DeliveryConfig{FFmpegPath: ffmpegPath, GraphBuild: test.build}}
			if err := service.invokeFFmpegExecutor(context.Background(), "input.mp4", t.TempDir(), storage.PlaybackSession{
				Intent: "transcode", Executor: test.executor, ExecutorDevice: test.device, StreamPlanJSON: string(encoded),
			}, test.executor, decodeOnDevice); err != nil {
				t.Fatal(err)
			}
			command := capturedRuns(t, capturePath)[0]
			for _, want := range test.want {
				if !strings.Contains(command, want) {
					t.Errorf("command lacks %q:\n%s", want, command)
				}
			}
			for _, absent := range test.absent {
				if strings.Contains(command, absent) {
					t.Errorf("command has %q:\n%s", absent, command)
				}
			}
		})
	}
	encoded, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	ffmpegPath, _ := captureFFmpeg(t)
	service := &DeliveryService{config: DeliveryConfig{FFmpegPath: ffmpegPath}}
	if err := service.invokeFFmpegExecutor(context.Background(), "input.mp4", t.TempDir(), storage.PlaybackSession{
		Intent: "transcode", Executor: "software", StreamPlanJSON: string(encoded)}, "software", decodeOnDevice); err == nil {
		t.Fatal("software encoded an HEVC plan")
	}

	ffmpegPath, capturePath := captureFFmpeg(t)
	service.config.FFmpegPath = ffmpegPath
	service.config.GraphBuild = func() hwgraph.Build {
		return hwgraph.NewBuild([]string{"vpp_qsv"}, []string{"hevc_qsv"}, nil)
	}
	if err := service.invokeFFmpegExecutor(context.Background(), "input.mp4", t.TempDir(), storage.PlaybackSession{
		Intent: "transcode", Executor: "qsv", ExecutorDevice: "/dev/dri/renderD128", StreamPlanJSON: string(encoded),
	}, "qsv", decodeOnCPU); err != nil {
		t.Fatal(err)
	}
	command := capturedRuns(t, capturePath)[0]
	if !strings.Contains(command, ",format=nv12,hwupload=extra_hw_frames=64 -c:v hevc_qsv") ||
		!strings.Contains(command, "-filter_hw_device velvet") {
		t.Fatalf("CPU-decoded HEVC did not upload frames to QSV:\n%s", command)
	}
}
