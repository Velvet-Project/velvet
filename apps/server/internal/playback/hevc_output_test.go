package playback

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/generatedassets"
	"github.com/Velvet-Project/velvet-server/internal/hardwarestall"
	"github.com/Velvet-Project/velvet-server/internal/hwgraph"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// hevcHeadset plays HEVC up to 6.1 within 40 Mbit/s, so 8K 60 Mbit/s HEVC is converted.
var hevcHeadset = Request{Capabilities: ClientCapabilities{Containers: []string{"mp4"},
	VideoCodecs: []string{"h264", "hevc"}, AudioCodecs: []string{"aac"}, Projections: []string{"rectilinear"},
	StereoLayouts: []string{"mono"}, MaxWidth: 8192, MaxHeight: 4096, MaxBitrate: 40_000_000, MaxH264Level: 52,
	MaxHEVCLevel: 61, AllowRemux: true, AllowTranscode: true}}

// classes answers the VAAPI device's HEVC classes: onGPU for the transcode graph, onCPU for CPU decoding.
func classes(onGPU, onCPU hwgraph.HEVCClass) func(string, string, hwgraph.Operation) hwgraph.HEVCClass {
	return func(executor, selector string, operation hwgraph.Operation) hwgraph.HEVCClass {
		if executor != "vaapi" || selector != intelNode {
			return hwgraph.HEVCNone
		}
		if operation == hwgraph.PlaybackEncode {
			return onCPU
		}
		return onGPU
	}
}

func resolveHEVC(t *testing.T, blob string, request Request, class func(string, string, hwgraph.Operation) hwgraph.HEVCClass,
	configure func(*Service)) (Plan, storage.CreatePlaybackSessionParams, error) {
	t.Helper()
	return resolveHEVCGraph(t, quarantineGraph(blob), request, class, configure)
}

func resolveHEVCGraph(t *testing.T, graph storage.CanonicalSceneGraph, request Request,
	class func(string, string, hwgraph.Operation) hwgraph.HEVCClass,
	configure func(*Service)) (Plan, storage.CreatePlaybackSessionParams, error) {
	t.Helper()
	catalog := &sessionCatalogStub{graph: graph}
	service := New(catalog, hardwareCapabilitySource{})
	service.SetDelivery(&deliveryStarterStub{})
	service.SetHEVCClass(class)
	if configure != nil {
		configure(service)
	}
	plan, err := service.Resolve(context.Background(), graph.Scene.ID, request)
	return plan, catalog.created, err
}

func TestAProvenGPUConvertsToHEVCForAClientThatPlaysIt(t *testing.T) {
	plan, created, err := resolveHEVC(t, "blob-hevc", hevcHeadset, classes(hwgraph.HEVC8K, hwgraph.HEVCNone), nil)
	if err != nil {
		t.Fatal(err)
	}
	streams := plan.Streams
	if plan.Executor.Preferred != "vaapi" || streams.Video.OutputCodec != "hevc" || streams.ExpectedWidth != 5792 ||
		streams.ExpectedHeight != 2896 || streams.OutputLevel != "6.0" || !slices.Contains(plan.ReasonCodes, ReasonHEVCOutput) ||
		!strings.Contains(created.StreamPlanJSON, `"outputCodec":"hevc"`) || playbackStreamPlan(created.PendingSession()).HEVCFrameRate() != 60 {
		t.Fatalf("executor %s plan %s %dx%d level %s reasons %v", plan.Executor.Preferred, streams.Video.OutputCodec,
			streams.ExpectedWidth, streams.ExpectedHeight, streams.OutputLevel, plan.ReasonCodes)
	}
	// Without a declared level the client is held to 5.1.
	undeclared := hevcHeadset
	undeclared.Capabilities.MaxHEVCLevel = 0
	plan, _, err = resolveHEVC(t, "blob-hevc", undeclared, classes(hwgraph.HEVC8K, hwgraph.HEVCNone), nil)
	if err != nil || plan.Streams.Video.OutputCodec != "hevc" || plan.Streams.ExpectedWidth != 4096 || plan.Streams.OutputLevel != "5.1" {
		t.Fatalf("undeclared level: %s %dx%d %s", plan.Streams.Video.OutputCodec, plan.Streams.ExpectedWidth,
			plan.Streams.ExpectedHeight, plan.Streams.OutputLevel)
	}
	// A 4K class caps the frame.
	plan, _, err = resolveHEVC(t, "blob-hevc", hevcHeadset, classes(hwgraph.HEVC4K, hwgraph.HEVCNone), nil)
	if err != nil || plan.Streams.Video.OutputCodec != "hevc" || plan.Streams.ExpectedWidth != 2974 || plan.Streams.ExpectedHeight != 1486 {
		t.Fatalf("4K class: %dx%d", plan.Streams.ExpectedWidth, plan.Streams.ExpectedHeight)
	}
}

func TestAGPUWithoutHEVCProofConvertsToH264(t *testing.T) {
	plan, _, err := resolveHEVC(t, "blob-hevc", hevcHeadset, classes(hwgraph.HEVCNone, hwgraph.HEVCNone), nil)
	if err != nil || plan.Executor.Preferred != "vaapi" || plan.Streams.Video.OutputCodec != "h264" ||
		plan.Streams.ExpectedWidth > 4096 || slices.Contains(plan.ReasonCodes, ReasonHEVCOutput) {
		t.Fatalf("err %v executor %s plan %s %dx%d", err, plan.Executor.Preferred, plan.Streams.Video.OutputCodec,
			plan.Streams.ExpectedWidth, plan.Streams.ExpectedHeight)
	}
	// A client that plays only HEVC gets nothing it cannot decode.
	hevcOnly := hevcHeadset
	hevcOnly.Capabilities.VideoCodecs = []string{"hevc"}
	if _, _, err := resolveHEVC(t, "blob-hevc", hevcOnly, classes(hwgraph.HEVCNone, hwgraph.HEVCNone), nil); !errors.Is(err,
		ErrNoPlayableRendition) {
		t.Fatalf("an HEVC-only client without an HEVC GPU: %v", err)
	}
}

func TestAQuarantinedFileKeepsHEVCOnlyWhereTheCPUDecodeGraphProvedIt(t *testing.T) {
	quarantine := func(service *Service) {
		service.SetHardwareStallBreaker(quarantinedBreaker(t, "blob-q"))
		service.SetCPUDecodeReady(func(string, string) bool { return true })
	}
	plan, _, err := resolveHEVC(t, "blob-q", hevcHeadset, classes(hwgraph.HEVC8K, hwgraph.HEVC4K), quarantine)
	if err != nil || plan.Executor.Preferred != "vaapi" || plan.Streams.Video.OutputCodec != "hevc" ||
		plan.Streams.ExpectedWidth != 2974 || !slices.Contains(plan.ReasonCodes, ReasonQuarantinedCPUDecoding) {
		t.Fatalf("CPU-decode HEVC: err %v executor %s %s %dx%d reasons %v", err, plan.Executor.Preferred,
			plan.Streams.Video.OutputCodec, plan.Streams.ExpectedWidth, plan.Streams.ExpectedHeight, plan.ReasonCodes)
	}
	plan, _, err = resolveHEVC(t, "blob-q", hevcHeadset, classes(hwgraph.HEVC8K, hwgraph.HEVCNone), quarantine)
	if err != nil || plan.Executor.Preferred != "vaapi" || plan.Streams.Video.OutputCodec != "h264" {
		t.Fatalf("unproven CPU-decode HEVC: %s %s", plan.Executor.Preferred, plan.Streams.Video.OutputCodec)
	}
	// Without a ready CPU-decode graph the file converts in software, as H.264 at the software rung.
	software := func(service *Service) { service.SetHardwareStallBreaker(quarantinedBreaker(t, "blob-q")) }
	plan, _, err = resolveHEVC(t, "blob-q", hevcHeadset, classes(hwgraph.HEVC8K, hwgraph.HEVC8K), software)
	if err != nil || plan.Executor.Preferred != "software" || plan.Streams.Video.OutputCodec != "h264" ||
		!slices.Contains(plan.ReasonCodes, ReasonQuarantinedSoftwareRung) {
		t.Fatalf("quarantined software: %s %s %v", plan.Executor.Preferred, plan.Streams.Video.OutputCodec, plan.ReasonCodes)
	}
}

func TestAGPUThatLosesItsHEVCProofBeforeTheSessionGetsH264(t *testing.T) {
	calls := 0
	flaky := func(executor, selector string, operation hwgraph.Operation) hwgraph.HEVCClass {
		calls++
		if calls <= 2 { // the class the candidates were planned with
			return classes(hwgraph.HEVC8K, hwgraph.HEVC8K)(executor, selector, operation)
		}
		return hwgraph.HEVCNone
	}
	graph := quarantineGraph("blob-hevc")
	presentation := &graph.Editions[0].Presentations[0]
	alternative := presentation.Renditions[0]
	alternative.Rendition.ID, alternative.Rendition.BlobID = "rendition-2", "blob-alt"
	alternative.Availability.AvailableLocations = []storage.AvailableLocation{alternative.Availability.AvailableLocations[0]}
	alternative.Availability.AvailableLocations[0].ID = "location-2"
	presentation.Renditions = append(presentation.Renditions, alternative)
	plan, _, err := resolveHEVCGraph(t, graph, hevcHeadset, flaky, nil)
	if err != nil || plan.Executor.Preferred != "vaapi" || plan.Streams.Video.OutputCodec != "h264" ||
		plan.Streams.ExpectedWidth > 4096 || slices.Contains(plan.ReasonCodes, ReasonHEVCOutput) {
		t.Fatalf("err %v executor %s %s %dx%d reasons %v", err, plan.Executor.Preferred, plan.Streams.Video.OutputCodec,
			plan.Streams.ExpectedWidth, plan.Streams.ExpectedHeight, plan.ReasonCodes)
	}
	if len(plan.Fallbacks) != 1 || plan.Fallbacks[0].Rendition.ID != "rendition-2" ||
		plan.Fallbacks[0].Streams.Video.OutputCodec != "h264" ||
		plan.Fallbacks[0].Executor.Preferred != "software" {
		t.Fatalf("fallbacks after losing HEVC proof: %+v", plan.Fallbacks)
	}
}

func TestAnHEVCProofThatFallsBelowThePlannedRateGetsH264(t *testing.T) {
	calls := 0
	class := func(executor, selector string, operation hwgraph.Operation) hwgraph.HEVCClass {
		calls++
		proven := hwgraph.HEVC8K
		if calls > 2 {
			proven = hwgraph.HEVC4K
		}
		return classes(proven, proven)(executor, selector, operation)
	}
	request := hevcHeadset
	request.Capabilities.MaxWidth, request.Capabilities.MaxHeight = 4096, 2160
	plan, _, err := resolveHEVC(t, "blob-hevc", request, class, nil)
	if err != nil || plan.Streams.Video.OutputCodec != "h264" {
		t.Fatalf("expected H.264 when the final proof cannot sustain 4096x2048 at 60 fps, got %s: %v",
			plan.Streams.Video.OutputCodec, err)
	}
}

func TestHEVCFallbacksFitTheFinalProofAndNeedAKnownFrame(t *testing.T) {
	graph := quarantineGraph("blob-q")
	presentation := &graph.Editions[0].Presentations[0]
	for _, id := range []string{"sized", "unmeasured"} {
		alternative := presentation.Renditions[0]
		alternative.Rendition.ID, alternative.Rendition.BlobID = "rendition-"+id, "blob-"+id
		alternative.Availability.AvailableLocations = []storage.AvailableLocation{alternative.Availability.AvailableLocations[0]}
		alternative.Availability.AvailableLocations[0].ID = "location-" + id
		if id == "unmeasured" {
			alternative.Rendition.Width, alternative.Rendition.Height = 0, 0
		}
		presentation.Renditions = append(presentation.Renditions, alternative)
	}
	calls := 0
	class := func(executor, selector string, operation hwgraph.Operation) hwgraph.HEVCClass {
		calls++
		onGPU := hwgraph.HEVC4K
		if calls <= 2 {
			onGPU = hwgraph.HEVC8K
		}
		return classes(onGPU, hwgraph.HEVC4K)(executor, selector, operation)
	}
	plan, _, err := resolveHEVCGraph(t, graph, hevcHeadset, class, func(service *Service) {
		service.SetHardwareStallBreaker(quarantinedBreaker(t, "blob-q"))
		service.SetCPUDecodeReady(readyOnIntel)
	})
	if err != nil || plan.Rendition.ID != "rendition-1" || plan.Streams.Video.OutputCodec != "hevc" {
		t.Fatalf("selected rendition: %s %s, err %v", plan.Rendition.ID, plan.Streams.Video.OutputCodec, err)
	}
	if len(plan.Fallbacks) != 1 {
		t.Fatalf("fallbacks: %+v", plan.Fallbacks)
	}
	alternative := plan.Fallbacks[0]
	if alternative.Rendition.ID != "rendition-sized" || alternative.Executor.Preferred != "vaapi" ||
		alternative.Streams.Video.OutputCodec != "hevc" || alternative.Streams.ExpectedWidth != 2974 {
		t.Fatalf("fallback from the final proof: %+v", alternative)
	}
}

func TestAnHEVCLevelAbove62IsInvalid(t *testing.T) {
	invalid := hevcHeadset
	invalid.Capabilities.MaxHEVCLevel = 63
	if _, _, err := resolveHEVC(t, "blob-hevc", invalid, classes(hwgraph.HEVC8K, hwgraph.HEVCNone), nil); !errors.Is(err,
		ErrInvalidRequest) {
		t.Fatalf("level 63: %v", err)
	}
}

// hevcSession is a full-frame 8K HEVC conversion planned on the VAAPI device.
func hevcSession(t *testing.T, fps float64) storage.PlaybackSession {
	t.Helper()
	plan := transcode.Plan{Intent: transcode.IntentTranscode,
		Video:         transcode.Stream{Action: transcode.ActionTranscode, SourceCodec: "hevc", OutputCodec: "hevc"},
		Audio:         transcode.Stream{Action: transcode.ActionOmit},
		ExpectedWidth: 8192, ExpectedHeight: 4096, ExpectedFrameRate: fps, ExpectedBitrate: 39_000_000,
		OutputLevel: "6.1", LevelCeiling: "6.1", ExpectedDurationMS: 60_000}
	encoded, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	return storage.PlaybackSession{ID: "session-hevc", Intent: "transcode", Executor: "vaapi", ExecutorDevice: intelNode,
		BlobID: "blob-hevc", ViewMode: "native", Projection: "rectilinear", StereoLayout: "mono",
		RenditionWidth: 8192, RenditionHeight: 4096, StreamPlanJSON: string(encoded)}
}

func TestTheSoftwareFallbackOfAnHEVCSessionIsH264(t *testing.T) {
	fallback := softwareFallbackSession(hevcSession(t, 60))
	plan := playbackStreamPlan(fallback)
	if fallback.Executor != "software" || plan.Video.OutputCodec != "h264" || plan.LevelCeiling != "5.1" ||
		plan.OutputLevel != "5.1" || plan.ExpectedWidth > 2896 || plan.ExpectedWidth == 0 {
		t.Fatalf("software fallback = %s %s %dx%d level %s ceiling %s", fallback.Executor, plan.Video.OutputCodec,
			plan.ExpectedWidth, plan.ExpectedHeight, plan.OutputLevel, plan.LevelCeiling)
	}
	if again := softwareFallbackSession(hevcSession(t, 60)); again.StreamPlanJSON != fallback.StreamPlanJSON {
		t.Fatal("the fallback plan is not deterministic")
	}
}

func TestHEVCSoftwareFallbackHonorsTheStoredH264Ceiling(t *testing.T) {
	request := hevcHeadset
	request.Capabilities.MaxH264Level = 41
	plan, created, err := resolveHEVC(t, "blob-hevc", request, classes(hwgraph.HEVC8K, hwgraph.HEVCNone), nil)
	if err != nil || plan.Streams.Video.OutputCodec != "hevc" {
		t.Fatalf("initial plan = %+v, err %v", plan.Streams, err)
	}
	fallback := playbackStreamPlan(softwareFallbackSession(created.PendingSession()))
	blocks := ((fallback.ExpectedWidth + 15) / 16) * ((fallback.ExpectedHeight + 15) / 16)
	if fallback.Video.OutputCodec != "h264" || fallback.LevelCeiling != "4.1" || fallback.OutputLevel != "4.1" ||
		blocks == 0 || blocks > 8192 || blocks*60 > 245760 {
		t.Fatalf("software fallback exceeds H.264 level 4.1 at 60 fps: %+v", fallback)
	}
}

func TestTheCPUDecodeStepKeepsHEVCOnlyWhereItsProbeHoldsThePlan(t *testing.T) {
	session := hevcSession(t, 30)
	ready := func(string, string) bool { return true }
	for _, test := range []struct {
		name  string
		class func(string, string, hwgraph.Operation) hwgraph.HEVCClass
		want  bool
	}{
		{"8K CPU-decode HEVC", classes(hwgraph.HEVC8K, hwgraph.HEVC8K), true},
		{"4K CPU-decode HEVC under an 8K plan", classes(hwgraph.HEVC8K, hwgraph.HEVC4K), false},
		{"no CPU-decode HEVC", classes(hwgraph.HEVC8K, hwgraph.HEVCNone), false},
		{"no HEVC knowledge", nil, false},
	} {
		service := &DeliveryService{config: DeliveryConfig{CPUDecodeReady: ready, HEVCClass: test.class}}
		if got := service.cpuDecodeReady(session); got != test.want {
			t.Errorf("%s: ready = %t, want %t", test.name, got, test.want)
		}
	}
	h264 := flat4K60Session(t)
	if !(&DeliveryService{config: DeliveryConfig{CPUDecodeReady: ready}}).cpuDecodeReady(h264) {
		t.Fatal("an H.264 session should be ready for CPU decoding without HEVC proof")
	}
}

func TestHEVCForAnUnsupportedSourceUsesTheGraphThatStartsDelivery(t *testing.T) {
	class := classes(hwgraph.HEVC8K, hwgraph.HEVC4K)
	for _, test := range []struct {
		name                  string
		ready                 func(string, string) bool
		wantWidth, wantHeight int64
		wantHardwareDecode    bool
	}{
		{"without proven CPU decoding", func(string, string) bool { return false }, 5792, 2896, true},
		{"with proven CPU decoding", readyOnIntel, 2974, 1486, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			graph := quarantineGraph("blob-rext")
			graph.Editions[0].Presentations[0].Renditions[0].Rendition.VideoProfile = "Rext"
			plan, created, err := resolveHEVCGraph(t, graph, hevcHeadset, class, func(service *Service) {
				service.SetCPUDecodeReady(test.ready)
			})
			if err != nil {
				t.Fatal(err)
			}
			if plan.Streams.Video.OutputCodec != "hevc" || !plan.Streams.GPUDecodeUnsupported ||
				plan.Streams.ExpectedWidth != test.wantWidth || plan.Streams.ExpectedHeight != test.wantHeight {
				t.Fatalf("planned streams: %+v", plan.Streams)
			}
			ffmpegPath, capturePath := captureFFmpeg(t)
			service := &DeliveryService{repository: newStallRepository(storage.PlaybackSessionWork{}),
				config: DeliveryConfig{FFmpegPath: ffmpegPath, FFprobePath: "false", HardwareStall: intelBreaker(),
					CPUDecodeReady: test.ready, HEVCClass: class}}
			session := storage.PlaybackSession{ID: plan.SessionID, Intent: created.Intent, Executor: created.Executor,
				ExecutorDevice: created.ExecutorDevice, BlobID: created.BlobID, StreamPlanJSON: created.StreamPlanJSON}
			_, _ = service.invokeFFmpeg(context.Background(), "input.mp4", t.TempDir(), session)
			run := capturedRuns(t, capturePath)[0]
			if !strings.Contains(run, "-c:v hevc_vaapi") || strings.Contains(run, "-hwaccel ") != test.wantHardwareDecode {
				t.Fatalf("first FFmpeg run: %s", run)
			}
		})
	}
}

func TestHEVCDeliveryReplansWhenCPUDecodingCannotHoldAQuarantinedSession(t *testing.T) {
	for _, test := range []struct {
		name  string
		class hwgraph.HEVCClass
		fps   float64
		want  string
	}{
		{"CPU-decode proof covers the plan", hwgraph.HEVC8K, 30, "-c:v hevc_vaapi"},
		{"CPU-decode proof is too small", hwgraph.HEVC4K, 30, "-c:v libx264"},
		{"CPU-decode proof cannot sustain 8K60", hwgraph.HEVC8K, 60, "-c:v libx264"},
	} {
		t.Run(test.name, func(t *testing.T) {
			session := hevcSession(t, test.fps)
			ffmpegPath, capturePath := captureFFmpeg(t)
			service := &DeliveryService{repository: newStallRepository(storage.PlaybackSessionWork{}),
				config: DeliveryConfig{FFmpegPath: ffmpegPath, FFprobePath: "false",
					HardwareStall: quarantinedBreaker(t, session.BlobID), CPUDecodeReady: readyOnIntel,
					HEVCClass: classes(hwgraph.HEVC8K, test.class)}}
			_, _ = service.invokeFFmpeg(context.Background(), "input.mp4", t.TempDir(), session)
			run := capturedRuns(t, capturePath)[0]
			if strings.Contains(run, "-hwaccel ") || !strings.Contains(run, test.want) {
				t.Fatalf("first FFmpeg run after quarantine: %s", run)
			}
		})
	}
}

func TestUnsupportedHEVCSourceReservesOnlyItsSoftwarePackage(t *testing.T) {
	graph := quarantineGraph("blob-rext")
	graph.Editions[0].Presentations[0].Renditions[0].Rendition.VideoProfile = "Rext"
	class := classes(hwgraph.HEVC8K, hwgraph.HEVC4K)
	plan, params, err := resolveHEVCGraph(t, graph, hevcHeadset, class, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !plan.Streams.GPUDecodeUnsupported || plan.Streams.Video.OutputCodec != "hevc" || plan.Streams.ExpectedWidth != 5792 {
		t.Fatalf("expected an unsupported source with an HEVC plan fitted to the 8K-class proof, got %+v", plan.Streams)
	}
	work := storage.PlaybackSessionWork{Session: params.PendingSession(), SourceSHA256: strings.Repeat("a", 64)}
	service := &DeliveryService{repository: newStallRepository(work), config: DeliveryConfig{
		PersistentRoot: t.TempDir(), HEVCClass: class,
	}}
	stage := t.TempDir()
	if err := os.WriteFile(filepath.Join(stage, "media.m3u8"), []byte("#EXTM3U\n#EXT-X-ENDLIST\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cache := func(key string) {
		t.Helper()
		if err := service.cacheCompletedPackage(context.Background(), key, stage, nil); err != nil {
			t.Fatal(err)
		}
	}
	gpuKey := playbackPackageKey(work)
	cache(gpuKey)
	if lease, ok := service.ReserveCompletePackage(params, work.SourceSHA256); ok {
		lease.Release()
	} else {
		t.Fatal("the GPU package was unavailable before CPU decoding became ready")
	}

	service.config.CPUDecodeReady = readyOnIntel
	if lease, ok := service.ReserveCompletePackage(params, work.SourceSHA256); ok {
		lease.Release()
		t.Errorf("reserved the GPU package after the session switched to software: %s", lease.path)
	}
	work.Session = softwareFallbackSession(work.Session)
	softwareKey := playbackPackageKey(work)
	if softwareKey == gpuKey {
		t.Fatal("the software and GPU packages share a key")
	}
	cache(softwareKey)
	lease, ok := service.ReserveCompletePackage(params, work.SourceSHA256)
	if !ok {
		t.Fatal("the software package was not offered")
	}
	defer lease.Release()
	if want := service.packagePath(softwareKey); lease.path != want {
		t.Fatalf("reserved %s, want the software package %s", lease.path, want)
	}
}

// hdrClassFor picks the Main10 proof of the graph classFor would start on.
func TestHDRClassForFollowsTheGraphThatStartsTheConversion(t *testing.T) {
	supported := storage.Rendition{VideoCodec: "hevc", VideoProfile: "Main 10", Width: 3840, Height: 2160}
	unsupported := storage.Rendition{VideoCodec: "hevc", VideoProfile: "Rext", Width: 3840, Height: 2160}
	for _, test := range []struct {
		name                  string
		rendition             storage.Rendition
		quarantined, cpuReady bool
		wantHEVC, wantMain10  hwgraph.HEVCClass
	}{
		{"GPU decode", supported, false, true, hwgraph.HEVC8K, hwgraph.HEVC4K},
		{"GPU decode without a CPU-decode graph", supported, false, false, hwgraph.HEVC8K, hwgraph.HEVC4K},
		{"unsupported source decodes on the CPU", unsupported, false, true, hwgraph.HEVC4K, hwgraph.HEVCNone},
		{"unsupported source without a CPU-decode graph", unsupported, false, false, hwgraph.HEVC8K, hwgraph.HEVC4K},
		{"quarantined file decodes on the CPU", supported, true, true, hwgraph.HEVC4K, hwgraph.HEVCNone},
		{"quarantined file without a CPU-decode graph", supported, true, false, hwgraph.HEVCNone, hwgraph.HEVCNone},
	} {
		output := hevcOutput{executor: ExecutorPlan{Preferred: "vaapi"}, onGPU: hwgraph.HEVC8K, onCPU: hwgraph.HEVC4K,
			hdrOnGPU: hwgraph.HEVC4K, hdrOnCPU: hwgraph.HEVCNone, cpuDecodeReady: test.cpuReady}
		if class := output.classFor(test.rendition, test.quarantined); class != test.wantHEVC {
			t.Errorf("%s: HEVC class %s; want %s", test.name, class, test.wantHEVC)
		}
		if class := output.hdrClassFor(test.rendition, test.quarantined); class != test.wantMain10 {
			t.Errorf("%s: Main10 class %s; want %s", test.name, class, test.wantMain10)
		}
	}
}

// The service reads each graph's Main10 proof, and none without a reader or on software.
func TestHEVCOutputOnReadsTheMain10ProofPerGraph(t *testing.T) {
	service := New(&sessionCatalogStub{}, hardwareCapabilitySource{})
	service.SetHEVCClass(classes(hwgraph.HEVC8K, hwgraph.HEVC8K))
	executor := ExecutorPlan{Preferred: "vaapi", runtimeSelector: intelNode}
	if output := service.hevcOutputOn(executor, true); output.hdrOnGPU != hwgraph.HEVCNone || output.hdrOnCPU != hwgraph.HEVCNone {
		t.Fatalf("Main10 proof without a reader: %s/%s", output.hdrOnGPU, output.hdrOnCPU)
	}
	service.SetHEVCHDRClass(classes(hwgraph.HEVC4K, hwgraph.HEVCNone))
	if output := service.hevcOutputOn(executor, true); output.hdrOnGPU != hwgraph.HEVC4K || output.hdrOnCPU != hwgraph.HEVCNone {
		t.Fatalf("Main10 proof = %s/%s; want 4K on the GPU graph only", output.hdrOnGPU, output.hdrOnCPU)
	}
	if output := service.hevcOutputOn(ExecutorPlan{Preferred: "software"}, true); output.hdrOnGPU != hwgraph.HEVCNone {
		t.Fatalf("software has Main10 proof %s", output.hdrOnGPU)
	}
}

// transcodeClient carries the Main10 proof and the client's hevcHdr to the planner.
func TestTranscodeClientCarriesTheMain10Proof(t *testing.T) {
	capabilities := hevcHeadset.Capabilities
	capabilities.HEVCHDR, capabilities.hevcClass, capabilities.hevcHDRClass = true, hwgraph.HEVC8K, hwgraph.HEVC4K
	client := transcodeClient(capabilities)
	if !client.HEVCHDR || client.HEVCHDRClass != hwgraph.HEVC4K || client.HEVCClass != hwgraph.HEVC8K ||
		client.MaxHEVCLevel != 61 || !client.AllowTranscode {
		t.Fatalf("client = %+v", client)
	}
}

// hdrHeadset is hevcHeadset that also decodes HEVC Main10 and presents HDR10 from it.
var hdrHeadset = func() Request {
	request := hevcHeadset
	request.Capabilities.HEVCHDR, request.Capabilities.HDRFormats = true, []string{"hdr10"}
	return request
}()

// hdrGraph is a 4K HDR10 HEVC scene above hdrHeadset's bitrate, so it is converted.
func hdrGraph(blob string) storage.CanonicalSceneGraph {
	graph := quarantineGraph(blob)
	rendition := &graph.Editions[0].Presentations[0].Renditions[0].Rendition
	rendition.Width, rendition.Height, rendition.FrameRate = 3840, 2160, "30/1"
	rendition.HDRFormat, rendition.BitDepth, rendition.VideoProfile = "hdr10", 10, "Main 10"
	rendition.Colour.Transfer = "smpte2084"
	return graph
}

// resolveMain10 plans graph for hdrHeadset with the HEVC and Main10 classes on service.
func resolveMain10(t *testing.T, service *Service, graph storage.CanonicalSceneGraph, request Request) Plan {
	t.Helper()
	service.catalog = &sessionCatalogStub{graph: graph}
	plan, err := service.Resolve(context.Background(), graph.Scene.ID, request)
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func main10Service(hdr func(string, string, hwgraph.Operation) hwgraph.HEVCClass) *Service {
	service := New(&sessionCatalogStub{}, hardwareCapabilitySource{})
	service.SetDelivery(&deliveryStarterStub{})
	service.SetHEVCClass(classes(hwgraph.HEVC8K, hwgraph.HEVC8K))
	service.SetHEVCHDRClass(hdr)
	return service
}

// A proven Main10 GPU keeps HDR10 as HEVC Main10.
func TestAProvenMain10GPUKeepsHDR(t *testing.T) {
	plan := resolveMain10(t, main10Service(classes(hwgraph.HEVC4K, hwgraph.HEVC4K)), hdrGraph("blob-hdr"), hdrHeadset)
	if plan.Streams.OutputHDR != "hdr10" || plan.Streams.Video.OutputCodec != "hevc" || plan.Streams.ToneMapHDR {
		t.Fatalf("proven Main10: %s output %q tone map %v", plan.Streams.Video.OutputCodec, plan.Streams.OutputHDR,
			plan.Streams.ToneMapHDR)
	}
}

// main10Candidate is hdrGraph's conversion planned with request and a 4K Main10 proof on both graphs.
func main10Candidate(t *testing.T, graph storage.CanonicalSceneGraph, request Request) candidate {
	t.Helper()
	request.hevc = hevcOutput{executor: ExecutorPlan{Preferred: "vaapi", runtimeSelector: intelNode},
		onGPU: hwgraph.HEVC8K, onCPU: hwgraph.HEVC8K, hdrOnGPU: hwgraph.HEVC4K, hdrOnCPU: hwgraph.HEVC4K,
		cpuDecodeReady: true, quarantined: func(string) bool { return false }}
	candidates, _ := collectCandidates(graph, request, nil)
	sortCandidates(candidates)
	if len(candidates) == 0 || candidates[0].streams.OutputHDR != "hdr10" {
		t.Fatalf("no Main10 candidate: %+v", candidates)
	}
	return candidates[0]
}

// A Main10 selection whose graph lacks Main10 proof tone-maps as H.264, as the 8-bit check falls back, and fails
// only for a client without H.264.
func TestAMain10SelectionWithoutItsGraphsProofTonemapsAsH264(t *testing.T) {
	lost := hevcOutput{executor: ExecutorPlan{Preferred: "vaapi", runtimeSelector: intelNode},
		onGPU: hwgraph.HEVC8K, onCPU: hwgraph.HEVC8K, cpuDecodeReady: true}
	tonemapped := func(t *testing.T, selected candidate) {
		t.Helper()
		if streams := selected.streams; streams.Video.OutputCodec != "h264" || streams.OutputHDR != "" ||
			!streams.ToneMapHDR || streams.DeliveredHDRFormat != "sdr" {
			t.Fatalf("lost Main10 proof: %s output %q tone map %v delivered %q", streams.Video.OutputCodec,
				streams.OutputHDR, streams.ToneMapHDR, streams.DeliveredHDRFormat)
		}
	}
	graph := hdrGraph("blob-hdr")
	t.Run("replanned as H.264", func(t *testing.T) {
		selected := main10Candidate(t, graph, hdrHeadset)
		if err := holdHEVCProof(graph, hdrHeadset, nil, &selected, lost, false); err != nil {
			t.Fatal(err)
		}
		tonemapped(t, selected)
	})
	t.Run("converted in place when no replan matches the replica", func(t *testing.T) {
		selected := main10Candidate(t, graph, hdrHeadset)
		moved := hdrGraph("blob-hdr")
		moved.Editions[0].Presentations[0].Renditions[0].Availability.AvailableLocations[0].ID = "location-moved"
		if err := holdHEVCProof(moved, hdrHeadset, nil, &selected, lost, false); err != nil {
			t.Fatal(err)
		}
		tonemapped(t, selected)
		if !slices.Contains(selected.streams.ReasonCodes, "hdr_tone_map_required") {
			t.Fatalf("in-place conversion reasons %v", selected.streams.ReasonCodes)
		}
	})
	t.Run("a client without H.264", func(t *testing.T) {
		hevcOnly := hdrHeadset
		hevcOnly.Capabilities.VideoCodecs = []string{"hevc"}
		selected := main10Candidate(t, graph, hevcOnly)
		if err := holdHEVCProof(graph, hevcOnly, nil, &selected, lost, false); !errors.Is(err, ErrNoPlayableRendition) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("proof held", func(t *testing.T) {
		selected := main10Candidate(t, graph, hdrHeadset)
		held := lost
		held.hdrOnGPU = hwgraph.HEVC4K
		if err := holdHEVCProof(graph, hdrHeadset, nil, &selected, held, false); err != nil ||
			selected.streams.OutputHDR != "hdr10" {
			t.Fatalf("err %v output %q", err, selected.streams.OutputHDR)
		}
	})
}

// A device whose Main10 encode stalled tone-maps HDR until it is proven again, and keeps 8-bit HEVC meanwhile.
func TestAFailedMain10DeviceTonemapsUntilItIsProvenAgain(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	main10, err := json.Marshal(main10Plan("hdr10"))
	if err != nil {
		t.Fatal(err)
	}
	session := storage.PlaybackSession{ID: "session-hdr", Intent: "transcode", Executor: "vaapi", ExecutorDevice: intelNode,
		BlobID: "blob-hdr", StreamPlanJSON: string(main10)}
	setup := func(breaker *hardwarestall.Breaker) (*Service, *DeliveryService) {
		breaker.SetClock(clock)
		service := main10Service(classes(hwgraph.HEVC4K, hwgraph.HEVC4K))
		service.SetHardwareStallBreaker(breaker)
		service.main10.now = clock
		return service, &DeliveryService{config: DeliveryConfig{HardwareStall: breaker, Main10Failed: service.Main10Failed}}
	}
	tonemapped := func(t *testing.T, service *Service) {
		t.Helper()
		plan := resolveMain10(t, service, hdrGraph("blob-hdr"), hdrHeadset)
		if plan.Streams.OutputHDR != "" || !plan.Streams.ToneMapHDR {
			t.Fatalf("after a Main10 failure: output %q tone map %v", plan.Streams.OutputHDR, plan.Streams.ToneMapHDR)
		}
	}
	main10Returns := func(t *testing.T, service *Service) {
		t.Helper()
		plan := resolveMain10(t, service, hdrGraph("blob-hdr"), hdrHeadset)
		if plan.Executor.Preferred != "vaapi" || plan.Streams.OutputHDR != "hdr10" {
			t.Fatalf("Main10 did not return: %s output %q", plan.Executor.Preferred, plan.Streams.OutputHDR)
		}
	}

	t.Run("a stall that leaves the device running", func(t *testing.T) {
		service, delivery := setup(hardwarestall.New(0))
		delivery.tripHardwareStall(session, &hardwareStallError{stage: hardwarestall.StageFirstOutput, after: time.Second})
		plan := resolveMain10(t, service, hdrGraph("blob-hdr"), hdrHeadset)
		if plan.Executor.Preferred != "vaapi" || plan.Streams.OutputHDR != "" || !plan.Streams.ToneMapHDR {
			t.Fatalf("after a Main10 stall: %s output %q tone map %v", plan.Executor.Preferred, plan.Streams.OutputHDR,
				plan.Streams.ToneMapHDR)
		}
		if plan := resolveMain10(t, service, quarantineGraph("blob-hevc"), hevcHeadset); plan.Executor.Preferred != "vaapi" ||
			plan.Streams.Video.OutputCodec != "hevc" {
			t.Fatalf("8-bit HEVC on the device: %s %s", plan.Executor.Preferred, plan.Streams.Video.OutputCodec)
		}
		// Another device keeps Main10.
		other := main10Service(func(string, string, hwgraph.Operation) hwgraph.HEVCClass { return hwgraph.HEVC4K })
		other.SetHardwareStallBreaker(hardwarestall.New(0))
		other.Main10Failed(hardwarestall.DeviceKey("nvidia", nvidiaCUDA))
		if plan := resolveMain10(t, other, hdrGraph("blob-hdr"), hdrHeadset); plan.Streams.OutputHDR != "hdr10" {
			t.Fatalf("a failure on another device stopped Main10: %q", plan.Streams.OutputHDR)
		}
		now = now.Add(hardwarestall.DefaultCooldown - time.Second)
		tonemapped(t, service)
		now = now.Add(time.Second)
		main10Returns(t, service)
	})

	t.Run("a stall that paused the device returns once its probes pass", func(t *testing.T) {
		breaker := hardwarestall.New(time.Minute)
		service, delivery := setup(breaker)
		abandoned := &hardwareStallError{stage: hardwarestall.StageMidStream, after: time.Second, abandoned: true}
		delivery.tripHardwareStall(session, abandoned)
		device := hardwarestall.DeviceKey("vaapi", intelNode)
		if !breaker.Open(device) {
			t.Fatal("an abandoned run left the device running")
		}
		// Another Main10 run on the paused device fails later, so its mark outlasts the pause.
		now = now.Add(30 * time.Second)
		delivery.tripHardwareStall(session, abandoned)
		now = now.Add(31 * time.Second)
		tonemapped(t, service)
		if !breaker.DeviceProbesPassed(device, breaker.Generation(device)) {
			t.Fatal("the probes were not recorded")
		}
		main10Returns(t, service)
	})

	t.Run("a validation failure waits for the breaker's cooldown", func(t *testing.T) {
		service, _ := setup(hardwarestall.New(time.Minute))
		service.Main10Failed(hardwarestall.DeviceKey("vaapi", intelNode))
		now = now.Add(time.Minute - time.Second)
		tonemapped(t, service)
		now = now.Add(time.Second)
		main10Returns(t, service)
	})
}

// Delivery reads the Main10 class each graph proved, none while the device's Main10 encode failed.
func TestMain10ClassHonorsTheMain10Breaker(t *testing.T) {
	service := main10Service(classes(hwgraph.HEVC4K, hwgraph.HEVCNone))
	if class := service.Main10Class("vaapi", intelNode, hwgraph.PlaybackTranscode); class != hwgraph.HEVC4K {
		t.Fatalf("GPU graph class %s", class)
	}
	if class := service.Main10Class("vaapi", intelNode, hwgraph.PlaybackEncode); class != hwgraph.HEVCNone {
		t.Fatalf("CPU-decode graph class %s", class)
	}
	service.Main10Failed(hardwarestall.DeviceKey("vaapi", intelNode))
	if class := service.Main10Class("vaapi", intelNode, hwgraph.PlaybackTranscode); class != hwgraph.HEVCNone {
		t.Fatalf("marked device class %s", class)
	}
	if class := New(&sessionCatalogStub{}, hardwareCapabilitySource{}).Main10Class("vaapi", intelNode,
		hwgraph.PlaybackTranscode); class != hwgraph.HEVCNone {
		t.Fatalf("class without a reader %s", class)
	}
}

// main10Session is a 4K HDR10 Main10 conversion on the Intel VAAPI device.
func main10Session(t *testing.T) storage.PlaybackSession {
	t.Helper()
	encoded, err := json.Marshal(main10Plan("hdr10"))
	if err != nil {
		t.Fatal(err)
	}
	return storage.PlaybackSession{ID: "s", Intent: "transcode", Executor: "vaapi", ExecutorDevice: intelNode,
		BlobID: "blob-hdr", RenditionWidth: 3840, RenditionHeight: 2160, StreamPlanJSON: string(encoded)}
}

// A remembered CPU-decode path starts a Main10 session there only where that graph proved Main10.
func TestARememberedCPUDecodePathNeedsMain10Proof(t *testing.T) {
	for _, test := range []struct {
		name     string
		hdrOnCPU hwgraph.HEVCClass
		want     string
	}{
		{"CPU-decode Main10 proven", hwgraph.HEVC4K, "cpu"},
		{"no CPU-decode Main10 proof", hwgraph.HEVCNone, "software"},
	} {
		t.Run(test.name, func(t *testing.T) {
			ffmpegPath, capturePath := captureFFmpeg(t)
			service := &DeliveryService{repository: newStallRepository(storage.PlaybackSessionWork{}),
				config: DeliveryConfig{FFmpegPath: ffmpegPath, FFprobePath: "false", HardwareStall: intelBreaker(),
					CPUDecodeReady: readyOnIntel, HEVCClass: classes(hwgraph.HEVC8K, hwgraph.HEVC8K),
					HEVCHDRClass: classes(hwgraph.HEVC4K, test.hdrOnCPU)}}
			session := main10Session(t)
			service.workingPaths().remember(session, decodeOnCPU)
			_, _ = service.invokeFFmpeg(context.Background(), "input.mp4", t.TempDir(), session)
			run := capturedRuns(t, capturePath)[0]
			got := "software"
			if strings.Contains(run, "-hwaccel ") {
				got = "gpu"
			} else if strings.Contains(run, "hevc_vaapi") {
				got = "cpu"
			}
			if got != test.want {
				t.Fatalf("first run %s; want %s: %s", got, test.want, run)
			}
			if got == "cpu" && !strings.Contains(run, "-profile:v main10") {
				t.Fatalf("CPU-decode run lost Main10: %s", run)
			}
			if got == "software" && (strings.Contains(run, "main10") || !strings.Contains(run, "tonemap=") ||
				!strings.Contains(run, "libx264")) {
				t.Fatalf("software run did not tone-map: %s", run)
			}
		})
	}
}

// A Main10 session whose GPU run stalls tone-maps on the same GPU; if that fails too, the usual fallback follows.
func TestAMain10StallTonemapsOnTheSameGPUFirst(t *testing.T) {
	capturePath := filepath.Join(t.TempDir(), "arguments.txt")
	ffmpegPath := filepath.Join(t.TempDir(), "ffmpeg")
	// The Main10 GPU run writes nothing until it is killed; every other run fails at once.
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + shellQuote(capturePath) +
		"\ncase \"$*\" in *'-hwaccel '*main10*) exec sleep 60;; esac\nexit 1\n"
	if err := os.WriteFile(ffmpegPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	service := &DeliveryService{repository: newStallRepository(storage.PlaybackSessionWork{}),
		config: DeliveryConfig{FFmpegPath: ffmpegPath, FFprobePath: "false", HardwareStall: intelBreaker(),
			FirstOutputDeadline: time.Second, CPUDecodeReady: readyOnIntel,
			HEVCClass: classes(hwgraph.HEVC8K, hwgraph.HEVC8K), HEVCHDRClass: classes(hwgraph.HEVC4K, hwgraph.HEVC4K)}}
	_, _ = service.invokeFFmpeg(context.Background(), "input.mp4", t.TempDir(), main10Session(t))
	runs := capturedRuns(t, capturePath)
	if len(runs) != 3 || !strings.Contains(runs[0], "-hwaccel ") || !strings.Contains(runs[0], "main10") ||
		!strings.Contains(runs[1], "-hwaccel ") || strings.Contains(runs[1], "main10") || !strings.Contains(runs[1], "tonemap") ||
		strings.Contains(runs[2], "-hwaccel ") || !strings.Contains(runs[2], "libx264") || !strings.Contains(runs[2], "tonemap=") {
		t.Fatalf("runs = %q; want Main10 on the GPU, a tone map on the GPU, then software", runs)
	}
}

// A Main10 package failing its check tone-maps on the same GPU, with no software or remembered path; 8-bit HEVC stays.
func TestAMain10ValidationFailureTonemapsOnTheSameGPU(t *testing.T) {
	capturePath := filepath.Join(t.TempDir(), "arguments.txt")
	ffmpegPath := filepath.Join(t.TempDir(), "ffmpeg")
	// Every run writes a small package beside its playlist; the fake ffprobe reads it as 8-bit.
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + shellQuote(capturePath) +
		"\nfor last; do :; done\ndir=$(dirname \"$last\")\n" +
		"printf '#EXTM3U\\n#EXT-X-MAP:URI=\"init.mp4\"\\n' > \"$dir/media.m3u8\"\n" +
		"printf init > \"$dir/init.mp4\"\nprintf media > \"$dir/segment-000000.m4s\"\n"
	if err := os.WriteFile(ffmpegPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	probe := `{"streams":[{"codec_type":"video","codec_name":"hevc","pix_fmt":"yuv420p","color_transfer":"bt709",` +
		`"width":3840,"height":2160}],"format":{"duration":"2.000","bit_rate":"1000"}}`
	plan := main10Plan("hdr10")
	plan.OutputLevel, plan.LevelCeiling, plan.ExpectedDurationMS = "", "", 2_000
	encoded, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	session := storage.PlaybackSession{ID: "s", Intent: "transcode", Executor: "vaapi", ExecutorDevice: intelNode,
		BlobID: "blob-hdr", RenditionWidth: 3840, RenditionHeight: 2160, StreamPlanJSON: string(encoded)}
	breaker := intelBreaker()
	planner := main10Service(classes(hwgraph.HEVC4K, hwgraph.HEVC4K))
	planner.SetHardwareStallBreaker(breaker)
	repository := &streamPlanRepository{stallRepository: newStallRepository(storage.PlaybackSessionWork{})}
	service := &DeliveryService{repository: repository,
		config: DeliveryConfig{FFmpegPath: ffmpegPath, FFprobePath: fakeFFprobe(t, "printf '%s' '"+probe+"'"),
			HardwareStall: breaker, CPUDecodeReady: readyOnIntel, HEVCClass: classes(hwgraph.HEVC8K, hwgraph.HEVC8K),
			HEVCHDRClass: planner.Main10Class, Main10Failed: planner.Main10Failed}}
	packaged, fellBack, err := service.packageFFmpeg(context.Background(), "input.mp4", t.TempDir(), session)
	if fellBack || err != nil {
		t.Fatalf("fell back %v err %v; want the tone map on the GPU", fellBack, err)
	}
	runs := capturedRuns(t, capturePath)
	if len(runs) != 2 || !strings.Contains(runs[0], "main10") || !strings.Contains(runs[1], "-hwaccel ") ||
		strings.Contains(runs[1], "main10") || !strings.Contains(runs[1], "tonemap") {
		t.Fatalf("runs = %q; want Main10 then a tone map, both on the GPU", runs)
	}
	toneMapped := playbackStreamPlan(packaged)
	if packaged.Executor != "vaapi" || toneMapped.OutputHDR != "" || !toneMapped.ToneMapHDR ||
		toneMapped.DeliveredHDRFormat != "sdr" || toneMapped.Video.OutputCodec != "hevc" {
		t.Fatalf("packaged %s %+v", packaged.Executor, toneMapped)
	}
	if len(repository.plans) != 1 || repository.plans[0] != "s "+packaged.StreamPlanJSON {
		t.Fatalf("recorded plans %q", repository.plans)
	}
	if site, ok := service.workingPaths().lookup(session); ok {
		t.Fatalf("remembered path %v", site)
	}
	if start := service.hardwareStart(session); start.site != decodeOnDevice {
		t.Fatalf("the file's next session starts at %v", start.site)
	}
	replanned := resolveMain10(t, planner, hdrGraph("blob-hdr"), hdrHeadset)
	if replanned.Executor.Preferred != "vaapi" || replanned.Streams.OutputHDR != "" || !replanned.Streams.ToneMapHDR {
		t.Fatalf("next plan: %s output %q tone map %v", replanned.Executor.Preferred, replanned.Streams.OutputHDR,
			replanned.Streams.ToneMapHDR)
	}
	if hevc := resolveMain10(t, planner, quarantineGraph("blob-hevc"), hevcHeadset); hevc.Executor.Preferred != "vaapi" ||
		hevc.Streams.Video.OutputCodec != "hevc" {
		t.Fatalf("8-bit HEVC on the device: %s %s", hevc.Executor.Preferred, hevc.Streams.Video.OutputCodec)
	}
}

// streamPlanRepository records changed stream plans.
type streamPlanRepository struct {
	*stallRepository
	plans []string
}

func (repository *streamPlanRepository) SetPlaybackSessionStreamPlan(_ context.Context, sessionID,
	streamPlanJSON string) error {
	repository.mu.Lock()
	defer repository.mu.Unlock()
	repository.plans = append(repository.plans, sessionID+" "+streamPlanJSON)
	return nil
}

// Viewers following an encode, and those joining later, switch to its tone map in place of Main10.
func TestViewersOfAToneMappedEncodeFollowItsPlan(t *testing.T) {
	flight := &packageFlight{clients: map[string]*packageClient{}, cancel: func() {}}
	first := &packageClient{publisher: &packagePublisher{session: main10Session(t)}}
	if joined, _ := flight.add(first); !joined || flight.tonesMapped() {
		t.Fatal("first join")
	}
	if sessions := flight.markToneMapped(); len(sessions) != 1 || !playbackStreamPlan(sessions[0]).ToneMapHDR {
		t.Fatalf("sessions switched at the tone map = %v", sessions)
	}
	late := &packageClient{publisher: &packagePublisher{session: main10Session(t)}}
	late.publisher.session.ID = "late"
	if joined, software := flight.add(late); !joined || software || !flight.tonesMapped() {
		t.Fatalf("late join = %t, software %t", joined, software)
	}
	for _, client := range []*packageClient{first, late} {
		if plan := playbackStreamPlan(client.publisher.session); plan.OutputHDR != "" || !plan.ToneMapHDR {
			t.Fatalf("%s plan %+v", client.publisher.session.ID, plan)
		}
	}
}

type intelPlaybackDevices struct{ listed, sensed []generatedassets.Capability }

func (d intelPlaybackDevices) GeneratedAssetCapabilities(context.Context) ([]generatedassets.Capability, error) {
	return d.listed, nil
}
func (d intelPlaybackDevices) SensedPlaybackEncoders(context.Context) ([]generatedassets.Capability, error) {
	return slices.Clone(d.sensed), nil
}

func TestQuickSyncHEVCUsesOnlyProvenSameNodeVAAPI(t *testing.T) {
	va := generatedassets.Capability{Operation: "transcode", Backend: "vaapi", RuntimeSelector: intelNode, Key: "vaapi", Packaged: true, Visible: true, Usable: true, Healthy: true, Eligible: true}
	qs := va
	qs.Key, qs.Backend = "qsv", "qsv"
	other := va
	other.RuntimeSelector = "/dev/dri/renderD129"
	unhealthy := va
	unhealthy.Healthy = false
	for _, tc := range []struct {
		name            string
		devices         intelPlaybackDevices
		client          []string
		proven          string
		executor, codec string
	}{
		{"listed", intelPlaybackDevices{listed: []generatedassets.Capability{qs, va}}, []string{"hevc"}, "vaapi", "vaapi", "hevc"},
		{"sensed", intelPlaybackDevices{sensed: []generatedassets.Capability{qs, va}}, []string{"h264", "hevc"}, "vaapi", "vaapi", "hevc"},
		{"mixed", intelPlaybackDevices{listed: []generatedassets.Capability{qs}, sensed: []generatedassets.Capability{va}}, []string{"hevc"}, "vaapi", "vaapi", "hevc"},
		{"h264 only", intelPlaybackDevices{listed: []generatedassets.Capability{qs, va}}, []string{"h264"}, "vaapi", "qsv", "h264"},
		{"proven qsv", intelPlaybackDevices{listed: []generatedassets.Capability{qs, va}}, []string{"hevc"}, "qsv", "qsv", "hevc"},
		{"unproven", intelPlaybackDevices{listed: []generatedassets.Capability{qs, va}}, []string{"h264", "hevc"}, "", "qsv", "h264"},
		{"other device", intelPlaybackDevices{listed: []generatedassets.Capability{qs, other}}, []string{"h264", "hevc"}, "vaapi", "qsv", "h264"},
		{"unhealthy", intelPlaybackDevices{listed: []generatedassets.Capability{qs, unhealthy}}, []string{"h264", "hevc"}, "vaapi", "qsv", "h264"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := hevcHeadset
			req.Capabilities.VideoCodecs = tc.client
			catalog := &sessionCatalogStub{graph: quarantineGraph("intel-hevc")}
			service := New(catalog, tc.devices)
			service.SetDelivery(&deliveryStarterStub{})
			service.SetHEVCClass(func(backend, selector string, op hwgraph.Operation) hwgraph.HEVCClass {
				if backend == tc.proven {
					return hwgraph.HEVC4K
				}
				return hwgraph.HEVCNone
			})
			plan, err := service.Resolve(context.Background(), catalog.graph.Scene.ID, req)
			if err != nil || plan.Executor.Preferred != tc.executor || plan.Streams.Video.OutputCodec != tc.codec || catalog.created.Executor != tc.executor || catalog.created.ExecutorDevice != intelNode || !strings.HasPrefix(plan.Executor.HardwareCapabilityKey, tc.executor+":live-hls:") {
				t.Fatalf("plan %+v, codec %s, stored %s/%s, err %v", plan.Executor, plan.Streams.Video.OutputCodec, catalog.created.Executor, catalog.created.ExecutorDevice, err)
			}
		})
	}
}
