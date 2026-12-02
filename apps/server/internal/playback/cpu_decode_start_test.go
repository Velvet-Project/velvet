package playback

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

var readyOnIntel = func(executor, selector string) bool { return executor == "vaapi" && selector == intelNode }

// headsetConversion is an 8K headset that decodes H.264 up to level 6.2 only.
var headsetConversion = Request{Capabilities: ClientCapabilities{Containers: []string{"mp4"},
	VideoCodecs: []string{"h264"}, AudioCodecs: []string{"aac"}, Projections: []string{"rectilinear"},
	StereoLayouts: []string{"mono"}, MaxWidth: 8192, MaxHeight: 4096, MaxBitrate: 200_000_000, MaxH264Level: 62,
	AllowRemux: true, AllowTranscode: true}}

func resolveWith(t *testing.T, graph storage.CanonicalSceneGraph, ready func(string, string) bool,
	quarantined string) (Plan, storage.CreatePlaybackSessionParams) {
	t.Helper()
	catalog := &sessionCatalogStub{graph: graph}
	service := New(catalog, hardwareCapabilitySource{})
	service.SetDelivery(&deliveryStarterStub{})
	if quarantined != "" {
		service.SetHardwareStallBreaker(quarantinedBreaker(t, quarantined))
	}
	service.SetCPUDecodeReady(ready)
	plan, err := service.Resolve(context.Background(), graph.Scene.ID, headsetConversion)
	if err != nil {
		t.Fatal(err)
	}
	return plan, catalog.created
}

// A quarantined file keeps its GPU's encoder at full size when that GPU
// passed its CPU-decode probe; delivery then decodes it on the CPU.
func TestQuarantinedFileKeepsItsGPUEncoderWithAProvenCPUDecode(t *testing.T) {
	plan, created := resolveWith(t, quarantineGraph("blob-8k"), readyOnIntel, "blob-8k")
	if plan.Executor.Preferred != "vaapi" || created.Executor != "vaapi" || created.ExecutorDevice != intelNode ||
		!slices.Contains(plan.ReasonCodes, ReasonFileGPUQuarantined) ||
		!slices.Contains(plan.ReasonCodes, ReasonQuarantinedCPUDecoding) ||
		slices.Contains(plan.ReasonCodes, ReasonQuarantinedSoftwareRung) {
		t.Fatalf("executor %#v reasons %v session %s %s", plan.Executor, plan.ReasonCodes, created.Executor,
			created.ExecutorDevice)
	}
	// The size of any other file's GPU encode, not the software rung.
	other, _ := resolveWith(t, quarantineGraph("blob-other"), readyOnIntel, "blob-8k")
	if plan.Streams.ExpectedWidth != other.Streams.ExpectedWidth || plan.Streams.ExpectedWidth == 0 {
		t.Fatalf("quarantined GPU encode %dx%d; another file's %dx%d", plan.Streams.ExpectedWidth,
			plan.Streams.ExpectedHeight, other.Streams.ExpectedWidth, other.Streams.ExpectedHeight)
	}
	// No proven CPU decode on the chosen GPU: software, as before.
	elsewhere := func(_, selector string) bool { return selector == "/dev/dri/renderD129" }
	if plan, _ := resolveWith(t, quarantineGraph("blob-8k"), elsewhere, "blob-8k"); plan.Executor.Preferred != "software" ||
		!slices.Contains(plan.ReasonCodes, ReasonQuarantinedSoftwareRung) {
		t.Fatalf("unproven device: executor %#v reasons %v", plan.Executor, plan.ReasonCodes)
	}
}

// The plan marks a source the chosen GPU's decoder is not trusted with; an
// unknown profile keeps the GPU decode.
func TestThePlanMarksASourceTheGPUCannotDecode(t *testing.T) {
	for _, test := range []struct {
		codec, profile string
		width, height  int64
		want           bool
	}{
		{"hevc", "Main 10", 8192, 4096, false},
		{"hevc", "Rext", 3840, 2160, true},
		{"h264", "High 10", 1920, 1080, true},
		{"h264", "High", 7680, 3840, true},
		{"hevc", "", 8192, 4096, false},
	} {
		graph := quarantineGraph("blob-1")
		rendition := &graph.Editions[0].Presentations[0].Renditions[0].Rendition
		rendition.VideoCodec, rendition.VideoProfile = test.codec, test.profile
		rendition.Width, rendition.Height = test.width, test.height
		// Over the client's bitrate, so every source converts.
		rendition.Bitrate = 400_000_000
		plan, _ := resolveWith(t, graph, readyOnIntel, "")
		if plan.Executor.Preferred != "vaapi" {
			t.Fatalf("%s %s: executor %#v", test.codec, test.profile, plan.Executor)
		}
		if plan.Streams.GPUDecodeUnsupported != test.want {
			t.Fatalf("%s %s %dx%d: unsupported %t; want %t", test.codec, test.profile, test.width, test.height,
				plan.Streams.GPUDecodeUnsupported, test.want)
		}
	}
}

// firstRun is where a delivery's first FFmpeg run decoded: gpu, cpu (the GPU
// encoding) or software.
func firstRun(t *testing.T, service *DeliveryService, capturePath string, session storage.PlaybackSession) string {
	t.Helper()
	_, _ = service.invokeFFmpeg(context.Background(), "input.mp4", t.TempDir(), session)
	run := capturedRuns(t, capturePath)[0]
	switch {
	case strings.Contains(run, "-hwaccel "):
		return "gpu"
	case strings.Contains(run, "h264_vaapi"):
		return "cpu"
	}
	return "software"
}

func TestAnUnsupportedSourceStartsWithTheCPUDecoding(t *testing.T) {
	unsupported := `{"video":{"action":"transcode","outputCodec":"h264","sourceCodec":"h264"},"gpuDecodeUnsupported":true}`
	for _, test := range []struct {
		name  string
		ready func(string, string) bool
		want  string
	}{
		{"proven", readyOnIntel, "cpu"},
		{"unproven", nil, "gpu"},
	} {
		ffmpegPath, capturePath := captureFFmpeg(t)
		service := &DeliveryService{repository: newStallRepository(storage.PlaybackSessionWork{}),
			config: DeliveryConfig{FFmpegPath: ffmpegPath, FFprobePath: "false", HardwareStall: intelBreaker(),
				CPUDecodeReady: test.ready}}
		if got := firstRun(t, service, capturePath, storage.PlaybackSession{ID: "s", Intent: "transcode",
			Executor: "vaapi", ExecutorDevice: intelNode, BlobID: "blob-1", StreamPlanJSON: unsupported}); got != test.want {
			t.Fatalf("%s: first run %s; want %s", test.name, got, test.want)
		}
	}
}

func TestARememberedFallbackStartsTheNextSessionThere(t *testing.T) {
	plan := `{"video":{"action":"transcode","outputCodec":"h264","sourceCodec":"hevc"}}`
	for _, test := range []struct {
		site  decodeSite
		ready func(string, string) bool
		want  string
	}{
		{decodeOnCPU, readyOnIntel, "cpu"},
		{decodeOnCPU, nil, "gpu"},
		{decodeInSoftware, nil, "software"},
	} {
		ffmpegPath, capturePath := captureFFmpeg(t)
		service := &DeliveryService{repository: newStallRepository(storage.PlaybackSessionWork{}),
			config: DeliveryConfig{FFmpegPath: ffmpegPath, FFprobePath: "false", HardwareStall: intelBreaker(),
				CPUDecodeReady: test.ready}}
		session := storage.PlaybackSession{ID: "s", Intent: "transcode", Executor: "vaapi", ExecutorDevice: intelNode,
			BlobID: "blob-1", StreamPlanJSON: plan}
		service.workingPaths().remember(session, test.site)
		if got := firstRun(t, service, capturePath, session); got != test.want {
			t.Fatalf("remembered %d: first run %s; want %s", test.site, got, test.want)
		}
	}
}

func TestAWorkingPathIsRememberedForAnHourPerFileAndDevice(t *testing.T) {
	now := time.Unix(1_000, 0)
	paths := newWorkingPaths(func() time.Time { return now })
	session := storage.PlaybackSession{Executor: "vaapi", ExecutorDevice: intelNode, BlobID: "blob-1"}
	paths.remember(session, decodeOnCPU)
	if site, ok := paths.lookup(session); !ok || site != decodeOnCPU {
		t.Fatalf("lookup = %d, %t", site, ok)
	}
	other := session
	other.BlobID = "blob-2"
	if _, ok := paths.lookup(other); ok {
		t.Fatal("another file inherited the path")
	}
	now = now.Add(workingPathLifetime + time.Second)
	if _, ok := paths.lookup(session); ok {
		t.Fatal("the path outlived its hour")
	}
}

// Only a decode error, a stall or a failed package is remembered: a paused
// device, a busy slot and a quarantined file have their own state.
func TestOnlyDecodeFailuresAreRemembered(t *testing.T) {
	for cause, want := range map[fallbackCause]bool{
		causeDevicePaused: false, causeFileQuarantined: false, causeDecodeSlotBusy: false,
		causeDecodeError: true, causeStalled: true, causeOutputFailed: true,
		causeSourceUnsupported: false, causeRemembered: false,
	} {
		if got := cause.remembered(); got != want {
			t.Fatalf("%s remembered %t; want %t", cause, got, want)
		}
	}
}
