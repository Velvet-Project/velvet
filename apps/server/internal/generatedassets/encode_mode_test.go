package generatedassets

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/hwgraph"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// fakeQSV is an Intel iGPU sensed through QSV.
var fakeQSV = Capability{Backend: "qsv", DeviceID: "qsv-igpu", RuntimeSelector: "/dev/dri/renderD128"}

// modeFFmpeg writes a fake FFmpeg that logs every command line to the
// returned log and refuses to open h264_qsv, as FFmpeg reports it, unless
// the command line holds accept (never, when accept is empty). Every other
// command succeeds.
func modeFFmpeg(t *testing.T, accept string) (ffmpeg, log string) {
	t.Helper()
	directory := t.TempDir()
	ffmpeg, log = filepath.Join(directory, "ffmpeg"), filepath.Join(directory, "commands.log")
	acceptCase := ""
	if accept != "" {
		acceptCase = `case " $* " in *" ` + accept + ` "*) exit 0 ;; esac` + "\n"
	}
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '" + log + "'\n" +
		`case " $* " in *" -c:v h264_qsv "*) ;; *) exit 0 ;; esac` + "\n" + acceptCase +
		"echo '[vost#0:0/h264_qsv] Error while opening encoder - maybe incorrect parameters such as bit_rate, rate, width or height.' >&2\n" +
		"exit 1\n"
	if err := os.WriteFile(ffmpeg, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return ffmpeg, log
}

// modeService is a service on one QSV device whose playback probe runs the
// real transcode builder through ffmpeg; the output check is taken as
// passed.
func modeService(t *testing.T, ffmpeg string) *Service {
	t.Helper()
	planner := &twoDevicePlanner{devices: []Capability{fakeQSV}, digest: "build-a"}
	service := NewWithPlanner(&generatedAssetRepositoryStub{}, Config{PersistentRoot: t.TempDir(), FFmpegPath: ffmpeg},
		planner)
	prober := newGraphProber(ffmpeg, "ffprobe", t.TempDir())
	prober.sourceDir = t.TempDir() // the probe clip is "made"
	prober.validate = func(context.Context, ffmpegGenerator, hwgraph.Operation, graphWorkload, string) error {
		return nil
	}
	service.graphs = prober
	t.Cleanup(func() { _ = prober.close() })
	return service
}

func readCommands(t *testing.T, log string) []string {
	t.Helper()
	payload, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(payload)), "\n")
}

// On a GPU whose h264_qsv refuses FFmpeg's defaults and opens
// with -low_power 1 (as an Intel Raptor Lake iGPU does), the playback probe
// tries the defaults, then low_power_on, and stops: the device's playback
// graph passes in low_power_on, the defaults' refusal is kept with its
// reason, one INFO line names the mode, and live playback and a packaged
// rendition both encode in it. A second probe reads the cache.
func TestPlaybackProbeChoosesTheFirstEncoderModeThatOpens(t *testing.T) {
	logs := &lockedBuffer{}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelInfo})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	ffmpeg, log := modeFFmpeg(t, "-low_power 1")
	service := modeService(t, ffmpeg)

	if !service.graphProbePassed(context.Background(), fakeQSV, hwgraph.PlaybackTranscode, true) {
		t.Fatal("the playback graph failed in every mode")
	}
	commands := readCommands(t, log)
	if len(commands) != 2 || strings.Contains(commands[0], "-low_power") ||
		!strings.Contains(commands[1], "-c:v h264_qsv -low_power 1 -b:v 2000000 -maxrate 2000000 -bufsize 4000000") {
		t.Fatalf("probe commands = %q; want the defaults, then low_power_on, with live rate control, and nothing more",
			commands)
	}
	result, known := service.graphProbeResult(fakeQSV, hwgraph.PlaybackTranscode)
	if !known || !result.Passed || result.EncodeMode != "low_power_on" || len(result.ModeFailures) != 1 ||
		result.ModeFailures[0] != (EncodeModeFailure{Mode: "default", Reason: "encoder_open_failed"}) {
		t.Fatalf("probe result = %+v", result)
	}
	if strings.Contains(logs.String(), "WARN") || strings.Count(logs.String(), "hardware graph probe") != 1 ||
		!strings.Contains(logs.String(), "encode_mode=low_power_on encode_modes_failed=default:encoder_open_failed") {
		t.Fatalf("want one INFO line naming the mode and the refused defaults:\n%s", logs.String())
	}

	// Cached: no probe runs again.
	if !service.graphProbePassed(context.Background(), fakeQSV, hwgraph.PlaybackTranscode, true) ||
		len(readCommands(t, log)) != 2 {
		t.Fatalf("a second probe ran: %q", readCommands(t, log))
	}

	// Live playback and a packaged rendition ask for the device's mode.
	mode := service.PlaybackEncodeMode("qsv", fakeQSV.RuntimeSelector)
	if mode != "low_power_on" {
		t.Fatalf("playback encode mode = %q", mode)
	}
	if other := service.PlaybackEncodeMode("qsv", "/dev/dri/renderD129"); other != "" {
		t.Fatalf("an unprobed device's mode = %q; want the defaults", other)
	}
	encoder, extra, err := transcode.VideoEncoder("qsv", fakeQSV.RuntimeSelector, true, mode)
	if err != nil || encoder != "h264_qsv" || strings.Join(extra, " ") != "-low_power 1" {
		t.Fatalf("live encoder = %s %v %v", encoder, extra, err)
	}
	planner := newFFmpegPlanner(ffmpeg, "ffprobe")
	planner.encodeMode = service.PlaybackEncodeMode
	renditionMode := planner.renditionEncodeMode(hardwareCandidate{backend: "qsv", hwaccel: "qsv"},
		hardwareDevice{argument: fakeQSV.RuntimeSelector}, "transcode")
	if renditionMode != "low_power_on" ||
		planner.renditionEncodeMode(hardwareCandidate{backend: "qsv", hwaccel: "qsv"},
			hardwareDevice{argument: fakeQSV.RuntimeSelector}, "thumbnail") != "" {
		t.Fatalf("rendition encode mode = %q", renditionMode)
	}
	rendition := ffmpegGenerator{path: ffmpeg, hwaccel: "qsv", device: fakeQSV.RuntimeSelector}.withEncodeMode(renditionMode)
	params := GenerateThumbnailParams{AssetType: "transcoded_rendition", Width: 1280, Height: 720, Bitrate: 3_000_000,
		StreamPlan: transcode.Plan{Intent: transcode.IntentTranscode,
			Video:    transcode.Stream{Action: transcode.ActionTranscode, OutputCodec: "h264"},
			Audio:    transcode.Stream{Action: transcode.ActionOmit},
			Subtitle: transcode.Stream{Action: transcode.ActionOmit}}}
	if err := rendition.generateTranscodedRendition(context.Background(), "in.mp4", filepath.Join(t.TempDir(), "out.mp4"),
		params); err != nil {
		t.Fatal(err)
	}
	commands = readCommands(t, log)
	packaged := commands[len(commands)-1]
	if !strings.Contains(packaged, "-c:v h264_qsv -low_power 1 ") || !strings.Contains(packaged, "-b:v 3000000") ||
		strings.Contains(packaged, "-maxrate") {
		t.Fatalf("rendition command = %s; want the proven mode and the rendition's own rate control", packaged)
	}

	// The administrator's page shows the mode and the refused defaults.
	devices, err := service.MediaDevices(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, graph := range devices[0].Graphs {
		if graph.Operation == string(hwgraph.PlaybackTranscode) && (graph.EncodeMode != "low_power_on" ||
			len(graph.EncodeModeFailures) != 1 || graph.EncodeModeFailures[0].Reason != "encoder_open_failed") {
			t.Fatalf("playback graph report = %+v", graph)
		}
	}
}

// When the encoder opens in no mode, the playback graph is
// disabled on the device, the report lists every mode with its reason, one
// WARN line says so, and playback is not offered the device.
func TestPlaybackProbeFailingEveryEncoderModeDisablesTheGraph(t *testing.T) {
	logs := captureWarnings(t)
	ffmpeg, log := modeFFmpeg(t, "")
	service := modeService(t, ffmpeg)

	if service.graphProbePassed(context.Background(), fakeQSV, hwgraph.PlaybackTranscode, true) {
		t.Fatal("the playback graph passed with an encoder that never opens")
	}
	if commands := readCommands(t, log); len(commands) != 3 {
		t.Fatalf("probe commands = %q; want each of the three QSV modes once", commands)
	}
	result, _ := service.graphProbeResult(fakeQSV, hwgraph.PlaybackTranscode)
	want := []EncodeModeFailure{{"default", "encoder_open_failed"}, {"low_power_on", "encoder_open_failed"},
		{"low_power_off", "encoder_open_failed"}}
	if result.Passed || result.EncodeMode != "" || result.Reason != "encoder_open_failed" ||
		len(result.ModeFailures) != len(want) {
		t.Fatalf("probe result = %+v", result)
	}
	for index := range want {
		if result.ModeFailures[index] != want[index] {
			t.Fatalf("mode failures = %+v; want %+v", result.ModeFailures, want)
		}
	}
	if !service.graphProbeFailed(fakeQSV, hwgraph.PlaybackTranscode) {
		t.Fatal("the failed graph is not disabled")
	}
	if encoders, _ := service.SensedPlaybackEncoders(context.Background()); len(encoders) != 0 {
		t.Fatalf("playback is offered %+v", encoders)
	}
	if mode := service.PlaybackEncodeMode("qsv", fakeQSV.RuntimeSelector); mode != "" {
		t.Fatalf("a failed device's mode = %q", mode)
	}
	if warnings := strings.Count(logs.String(), "hardware graph probe failed"); warnings != 1 ||
		!strings.Contains(logs.String(),
			"encode_modes_failed=default:encoder_open_failed,low_power_on:encoder_open_failed,low_power_off:encoder_open_failed") {
		t.Fatalf("want one warning naming every mode's failure:\n%s", logs.String())
	}
	devices, err := service.MediaDevices(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, graph := range devices[0].Graphs {
		if graph.Operation == string(hwgraph.PlaybackTranscode) && (graph.Probe != "failed" || graph.EncodeMode != "" ||
			len(graph.EncodeModeFailures) != 3) {
			t.Fatalf("playback graph report = %+v", graph)
		}
	}
}

// A timeout, a busy device or a missing clip is no mode's
// fault: the probe stops at it instead of trying the next mode, and only
// mode-caused failures move on.
func TestOnlyModeCausedFailuresTryTheNextMode(t *testing.T) {
	for reason, want := range map[string]bool{"encoder_open_failed": true, "probe_failed": false,
		"probe_validation_failed": false, "probe_timeout": false, "probe_source_unavailable": false,
		"source_unsupported": false, "pixel_parity_mismatch": false} {
		if modeCanCause(reason) != want {
			t.Errorf("modeCanCause(%q) = %v", reason, !want)
		}
	}
	captureWarnings(t)
	service, _ := newTwoDeviceService(t, Config{})
	fake := &fakeProber{fail: map[string]bool{"vaapi/playback_transcode": true, "nvidia/playback_transcode": true}}
	fake.install(t, service)
	service.graphProbePassed(context.Background(), fakeIntel, hwgraph.PlaybackTranscode, true)
	service.graphProbePassed(context.Background(), fakeNVIDIA, hwgraph.PlaybackTranscode, true)
	service.graphProbePassed(context.Background(), fakeNVIDIA, hwgraph.SpriteTile, true)
	// A generic device error is not the mode's: the device runs once, as a
	// reset or driver fault would fail (or harm) every mode alike.
	if runs := fake.count("vaapi/playback_transcode"); runs != 1 {
		t.Fatalf("VAAPI playback probe ran %d times after a generic error; want 1", runs)
	}
	if runs := fake.count("nvidia/playback_transcode"); runs != 1 {
		t.Fatalf("NVIDIA playback probe ran %d times; want its one mode", runs)
	}
	if result, _ := service.graphProbeResult(fakeNVIDIA, hwgraph.SpriteTile); result.EncodeMode != "" ||
		len(result.ModeFailures) != 0 {
		t.Fatalf("a CPU-encoded graph has an encoder mode: %+v", result)
	}
}

// The playback probe's cache key names the encoder modes it
// chooses among, and a rendition's per-file capability tuple names the mode
// it encodes in, so health earned in one mode never carries to another.
func TestEncoderModeIsPartOfTheCacheKeys(t *testing.T) {
	qsvKey := graphProbeKey("build-a", fakeQSV, hwgraph.PlaybackTranscode)
	if !strings.HasSuffix(qsvKey, "\x00modes=default,low_power_on,low_power_off\x00codec=h264") {
		t.Fatalf("QSV playback key = %q", qsvKey)
	}
	if key := graphProbeKey("build-a", fakeNVIDIA, hwgraph.PlaybackTranscode); !strings.HasSuffix(key, "\x00modes=default\x00codec=h264") {
		t.Fatalf("NVIDIA playback key = %q", key)
	}
	if key := graphProbeKey("build-a", fakeQSV, hwgraph.SpriteTile); strings.Contains(key, "modes=") {
		t.Fatalf("a CPU-encoded graph's key names modes: %q", key)
	}
	if graphProbeKey("build-b", fakeQSV, hwgraph.PlaybackTranscode) == qsvKey {
		t.Fatal("a new FFmpeg build reads the old playback probe")
	}

	directory := t.TempDir()
	ffprobe := filepath.Join(directory, "ffprobe")
	if err := os.WriteFile(ffprobe, []byte("#!/bin/sh\necho '{\"streams\":[{\"codec_name\":\"h264\",\"profile\":\"High\","+
		"\"level\":40,\"pix_fmt\":\"yuv420p\",\"width\":640,\"height\":320}]}'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	planner := newFFmpegPlanner(filepath.Join(directory, "ffmpeg"), ffprobe)
	device := hardwareDevice{id: "qsv-igpu", argument: fakeQSV.RuntimeSelector, fingerprint: "igpu"}
	tuple := func(mode string) string {
		t.Helper()
		digest, err := planner.mediaTupleInMode(context.Background(), "in.mp4", GenerateThumbnailParams{}, "qsv", device,
			"transcode", mode)
		if err != nil {
			t.Fatal(err)
		}
		return digest
	}
	defaults := tuple("")
	if tuple(hwgraph.DefaultEncodeMode) != defaults {
		t.Fatal("naming the defaults changed the tuple")
	}
	if lowPower, full := tuple("low_power_on"), tuple("low_power_off"); lowPower == defaults || full == defaults ||
		lowPower == full {
		t.Fatal("the rendition tuple does not change with the encoder mode")
	}
}

// An encoder with several modes is not offered before its
// probe has chosen one, since its defaults may not open on the device; an
// encoder with one mode is offered while its probe runs, as before.
func TestAMultiModeEncoderWaitsForItsProbe(t *testing.T) {
	captureWarnings(t)
	service, _ := newTwoDeviceService(t, Config{})
	fake := &fakeProber{}
	fake.install(t, service)
	if service.graphProbePassed(context.Background(), fakeIntel, hwgraph.PlaybackTranscode, false) {
		t.Fatal("an unprobed VAAPI playback graph was offered in its defaults")
	}
	if !service.graphProbePassed(context.Background(), fakeNVIDIA, hwgraph.PlaybackTranscode, false) {
		t.Fatal("an unprobed one-mode NVIDIA playback graph was not offered")
	}
	if !service.graphProbePassed(context.Background(), fakeIntel, hwgraph.SpriteTile, false) {
		t.Fatal("an unprobed CPU-encoded graph was not offered")
	}
	if !service.graphProbePassed(context.Background(), fakeIntel, hwgraph.PlaybackTranscode, true) {
		t.Fatal("the VAAPI playback graph did not pass once probed")
	}
	if !service.graphProbePassed(context.Background(), fakeIntel, hwgraph.PlaybackTranscode, false) {
		t.Fatal("the probed VAAPI playback graph is still withheld")
	}
}
