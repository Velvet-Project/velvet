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
