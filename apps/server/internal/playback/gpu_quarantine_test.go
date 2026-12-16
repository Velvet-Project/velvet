package playback

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/hardwarestall"
	"github.com/Velvet-Project/velvet-server/internal/hwgraph"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// quarantineGraph is one scene with an 8K HEVC VR rendition in blob.
func quarantineGraph(blob string) storage.CanonicalSceneGraph {
	return storage.CanonicalSceneGraph{Scene: storage.Scene{ID: "scene-8k", LibraryID: "library-1"},
		Editions: []storage.EditionGraph{{Edition: storage.Edition{ID: "edition-1"},
			Presentations: []storage.PresentationGraph{{Presentation: storage.Presentation{ID: "presentation-1",
				Kind: "flat", Projection: "rectilinear", StereoLayout: "mono", EyeOrder: "not_applicable"},
				Renditions: []storage.RenditionGraph{{Rendition: storage.Rendition{ID: "rendition-1", BlobID: blob,
					Container: "matroska", VideoCodec: "hevc", AudioCodec: "aac", Width: 8192, Height: 4096,
					Bitrate: 60_000_000, FrameRate: "60/1"},
					Availability: storage.BlobAvailability{AvailableLocations: []storage.AvailableLocation{{ID: "location-1",
						SourceID: "source-1", SourceName: "Primary", SourceKind: storage.LibrarySourceKindFilesystem,
						Available: true, SourceEnabled: true}}}}}}}}}}
}

// quarantinedBreaker is a breaker whose quarantine holds blob, after a strong
// decode error (only that quarantines a file).
func quarantinedBreaker(t *testing.T, blob string) *hardwarestall.Breaker {
	t.Helper()
	breaker := hardwarestall.New(0)
	if breaker.Trip(hardwarestall.Stall{Source: hardwarestall.SourceGeneratedAssets, Device: intelNode,
		Trigger: hardwarestall.TriggerHardwareDecodeError, Operation: hardwarestall.OperationStereoPreview,
		File: hardwarestall.File{BlobID: blob}}) {
		t.Fatal("one file's decode error paused the device")
	}
	if !breaker.FileExcluded(blob) {
		t.Fatal("the decode error did not quarantine the file")
	}
	return breaker
}

// assertPlannedOnTheGPU fails unless a new session of blob, planned with
// breaker, converts on a GPU with no quarantine reason.
func assertPlannedOnTheGPU(t *testing.T, breaker *hardwarestall.Breaker, blob string) {
	t.Helper()
	graph := quarantineGraph(blob)
	catalog := &sessionCatalogStub{graph: graph}
	service := New(catalog, hardwareCapabilitySource{})
	service.SetDelivery(&deliveryStarterStub{})
	service.SetHardwareStallBreaker(breaker)
	plan, err := service.Resolve(context.Background(), graph.Scene.ID, headsetConversion)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Executor.Preferred == "software" || catalog.created.Executor == "software" ||
		slices.Contains(plan.ReasonCodes, ReasonFileGPUQuarantined) {
		t.Fatalf("the next session of %s: executor %#v reasons %v; want the GPU", blob, plan.Executor,
			plan.ReasonCodes)
	}
}

// TestQuarantinedFilePlaysWithoutAGPU covers the playback rule: a file
// on the GPU quarantine list never transcodes on a GPU, yet always plays.
// Direct play still comes first; a conversion runs in software, scaled to a
// rung software can keep up with; another file keeps its GPU.
func TestQuarantinedFilePlaysWithoutAGPU(t *testing.T) {
	breaker := quarantinedBreaker(t, "blob-8k")
	resolve := func(graph storage.CanonicalSceneGraph, request Request) (Plan, storage.CreatePlaybackSessionParams) {
		t.Helper()
		catalog := &sessionCatalogStub{graph: graph}
		service := New(catalog, hardwareCapabilitySource{})
		service.SetDelivery(&deliveryStarterStub{})
		service.SetHardwareStallBreaker(breaker)
		plan, err := service.Resolve(context.Background(), graph.Scene.ID, request)
		if err != nil {
			t.Fatal(err)
		}
		return plan, catalog.created
	}
	// An 8K headset that decodes H.264 up to level 6.2 only.
	convert := Request{Capabilities: ClientCapabilities{Containers: []string{"mp4"}, VideoCodecs: []string{"h264"},
		AudioCodecs: []string{"aac"}, Projections: []string{"rectilinear"}, StereoLayouts: []string{"mono"},
		MaxWidth: 8192, MaxHeight: 4096, MaxBitrate: 200_000_000, MaxH264Level: 62, AllowRemux: true,
		AllowTranscode: true}}
	plan, created := resolve(quarantineGraph("blob-8k"), convert)
	if plan.Intent != IntentTranscode || plan.Executor.Preferred != "software" || created.Executor != "software" ||
		created.ExecutorDevice != "" || !slices.Contains(plan.ReasonCodes, ReasonFileGPUQuarantined) ||
		slices.Contains(plan.ReasonCodes, "hardware_stall_breaker_open") {
		t.Fatalf("quarantined conversion: intent %s executor %#v reasons %v session %#v", plan.Intent,
			plan.Executor, plan.ReasonCodes, created)
	}
	if !slices.Contains(plan.ReasonCodes, ReasonQuarantinedSoftwareRung) || plan.Streams.ExpectedWidth > 4096 ||
		plan.Streams.ExpectedWidth == 0 || plan.Streams.OutputLevel > "5.1" {
		t.Fatalf("quarantined conversion rung: %dx%d level %s reasons %v", plan.Streams.ExpectedWidth,
			plan.Streams.ExpectedHeight, plan.Streams.OutputLevel, plan.ReasonCodes)
	}
	// Another file plans its GPU as before.
	if plan, _ := resolve(quarantineGraph("blob-other"), convert); plan.Executor.Preferred == "software" ||
		slices.Contains(plan.ReasonCodes, ReasonFileGPUQuarantined) {
		t.Fatalf("another file: executor %#v reasons %v", plan.Executor, plan.ReasonCodes)
	}
	// A client that plays HEVC plays the quarantined file directly.
	direct := convert
	direct.Capabilities.VideoCodecs = []string{"hevc", "h264"}
	direct.Capabilities.Containers = []string{"matroska", "mp4"}
	if plan, _ := resolve(quarantineGraph("blob-8k"), direct); plan.Intent != IntentDirect {
		t.Fatalf("direct-capable client: intent %s streams %+v", plan.Intent, plan.Streams.Video)
	}
	if plan.Streams.Video.Action != transcode.ActionTranscode {
		t.Fatalf("the conversion request did not convert: %+v", plan.Streams.Video)
	}
}

// TestDeliveryOfAFileQuarantinedAfterPlanningRunsInSoftware: a session that
// chose the GPU before its file went on the list is packaged in software.
func TestDeliveryOfAFileQuarantinedAfterPlanningRunsInSoftware(t *testing.T) {
	capturePath := filepath.Join(t.TempDir(), "arguments.txt")
	ffmpegPath := filepath.Join(t.TempDir(), "ffmpeg")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + shellQuote(capturePath) + "\n"
	if err := os.WriteFile(ffmpegPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	repository := newStallRepository(storage.PlaybackSessionWork{})
	service := &DeliveryService{repository: repository, config: DeliveryConfig{FFmpegPath: ffmpegPath,
		FFprobePath: "false", HardwareStall: quarantinedBreaker(t, "blob-8k")}}
	_, _ = service.invokeFFmpeg(context.Background(), "input.mp4", t.TempDir(), storage.PlaybackSession{
		ID: "session-1", Intent: "transcode", Executor: "vaapi", ExecutorDevice: intelNode, BlobID: "blob-8k",
		CapabilityKey: "vaapi-tuple"})
	body, err := os.ReadFile(capturePath)
	if err != nil {
		t.Fatal(err)
	}
	if first := strings.SplitN(string(body), "\n", 2)[0]; strings.Contains(first, "h264_vaapi") {
		t.Fatalf("a quarantined file's first run was on the GPU: %q", first)
	}
	if _, _, executors := repository.snapshot(); !slices.Equal(executors, []string{"software"}) {
		t.Fatalf("session executors = %v; want software", executors)
	}
}

// TestPlaybackFirstOutputStallFallsBackWithoutQuarantiningTheFile: a
// hardware transcode of one file that writes nothing finishes in software.
// A timeout is no proof the file breaks the GPU (the GPU may have been busy):
// the device stays in service, the file is not quarantined, and its next
// session is planned on the GPU again.
func TestPlaybackFirstOutputStallFallsBackWithoutQuarantiningTheFile(t *testing.T) {
	fixture := newStallFixture(t, "exec sleep 60")
	fixture.work.Session.Executor, fixture.work.Session.ExecutorDevice = "nvidia", nvidiaCUDA
	fixture.work.Session.CapabilityKey = "nvidia-tuple"
	fixture.work.Session.BlobID = "blob-8k"
	repository := newStallRepository(fixture.work)
	breaker := hardwarestall.New(0)
	service := fixture.service(t, repository, DeliveryConfig{CapabilityResults: &capabilityResultRecorderStub{},
		HardwareStall: breaker, FirstOutputDeadline: time.Second})
	if err := service.Start(context.Background(), "nvidia-session"); err != nil {
		t.Fatal(err)
	}
	awaitPackage(t, repository, 30*time.Second)
	if hardware, software := fixture.runs(t); hardware != 1 || software != 1 {
		t.Fatalf("runs = %d hardware, %d software; want one each", hardware, software)
	}
	if breaker.Open(nvidiaKey) || breaker.FileExcluded("blob-8k") || breaker.Quarantine().Counts().Files != 0 {
		t.Fatalf("NVIDIA open %t, file quarantined %t; want neither", breaker.Open(nvidiaKey),
			breaker.FileExcluded("blob-8k"))
	}
	if stall := breaker.State().LastPlaybackStall; stall == nil || stall.File.BlobID != "blob-8k" ||
		stall.Backend != "nvidia" || stall.Trigger != hardwarestall.TriggerPlaybackFirstOutput {
		t.Fatalf("last playback stall = %+v", stall)
	}
	assertPlannedOnTheGPU(t, breaker, "blob-8k")
}

// flat4K60Session is a flat 4K60 HEVC session planned on the Intel GPU at
// H.264 level 5.2, an example.
func flat4K60Session(t *testing.T) storage.PlaybackSession {
	t.Helper()
	plan := transcode.Plan{Intent: transcode.IntentTranscode,
		Video:         transcode.Stream{Action: transcode.ActionTranscode, SourceCodec: "hevc", OutputCodec: "h264"},
		Audio:         transcode.Stream{Action: transcode.ActionOmit},
		ExpectedWidth: 3840, ExpectedHeight: 2160, ExpectedFrameRate: 60, ExpectedBitrate: 40_000_000,
		OutputLevel: "5.2", LevelCeiling: "5.2", ExpectedDurationMS: 60_000}
	encoded, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	return storage.PlaybackSession{ID: "session-1", Intent: "transcode", Executor: "vaapi", ExecutorDevice: intelNode,
		BlobID: "blob-8k", CapabilityKey: "vaapi-tuple", ViewMode: "native", Projection: "rectilinear",
		StereoLayout: "mono", RenditionWidth: 3840, RenditionHeight: 2160, StreamPlanJSON: string(encoded)}
}

// TestALateSoftwareFallbackCapsThePlan checks that
// the capped software plan is derived whenever delivery falls back, the
// same every time, and keys the software package apart from the GPU plan.
func TestALateSoftwareFallbackCapsThePlan(t *testing.T) {
	session := flat4K60Session(t)
	fallback := softwareFallbackSession(session)
	plan := playbackStreamPlan(fallback)
	if fallback.Executor != "software" || fallback.ExecutorDevice != "" || fallback.CapabilityKey != "" ||
		plan.OutputLevel != "5.1" || plan.ExpectedWidth >= 3840 || plan.ExpectedWidth == 0 ||
		plan.ExpectedWidth*9 > plan.ExpectedHeight*16+16 {
		t.Fatalf("fallback = %s %q, plan %dx%d level %s", fallback.Executor, fallback.ExecutorDevice,
			plan.ExpectedWidth, plan.ExpectedHeight, plan.OutputLevel)
	}
	if again := softwareFallbackSession(session); again.StreamPlanJSON != fallback.StreamPlanJSON {
		t.Fatal("the fallback plan is not deterministic")
	}
	if capped := softwareFallbackSession(fallback); capped.StreamPlanJSON != fallback.StreamPlanJSON {
		t.Fatal("capping a capped plan changed it")
	}
	work := storage.PlaybackSessionWork{Session: session, SourceSHA256: strings.Repeat("a", 64)}
	uncapped := work
	uncapped.Session.Executor, uncapped.Session.ExecutorDevice, uncapped.Session.CapabilityKey = "software", "", ""
	if playbackPackageKey(storage.PlaybackSessionWork{Session: fallback, SourceSHA256: work.SourceSHA256}) ==
		playbackPackageKey(uncapped) {
		t.Fatal("the capped package shares the uncapped software package's cache key")
	}
	copied := session
	copied.StreamPlanJSON = `{"intent":"remux","video":{"action":"copy"}}`
	if softwareFallbackSession(copied).StreamPlanJSON != copied.StreamPlanJSON {
		t.Fatal("a copied stream's plan changed")
	}
}

// planRecordingRepository records late fallbacks' software plans.
type planRecordingRepository struct {
	*stallRepository
	plans []string
}

func (repository *planRecordingRepository) SetPlaybackSessionSoftwarePlan(_ context.Context, sessionID,
	streamPlanJSON string) error {
	repository.mu.Lock()
	defer repository.mu.Unlock()
	repository.plans = append(repository.plans, sessionID+" "+streamPlanJSON)
	return nil
}

// TestDeliveryOfAQuarantinedFileUsesTheCappedSoftwarePlan: a flat 4K60
// session planned at level 5.2 on the GPU, whose file is quarantined before
// delivery, is encoded in software within level 5.1, and the session row
// records that plan, for the paused-device fallback too.
func TestDeliveryOfAQuarantinedFileUsesTheCappedSoftwarePlan(t *testing.T) {
	for _, test := range []struct {
		name    string
		breaker func(*testing.T) *hardwarestall.Breaker
	}{
		{"file quarantined", func(t *testing.T) *hardwarestall.Breaker { return quarantinedBreaker(t, "blob-8k") }},
		{"device paused", func(*testing.T) *hardwarestall.Breaker {
			breaker := hardwarestall.New(0)
			breaker.Trip(hardwarestall.Stall{Source: hardwarestall.SourceGeneratedAssets, Device: intelNode})
			return breaker
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			capturePath := filepath.Join(t.TempDir(), "arguments.txt")
			ffmpegPath := filepath.Join(t.TempDir(), "ffmpeg")
			script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + shellQuote(capturePath) + "\n"
			if err := os.WriteFile(ffmpegPath, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			repository := &planRecordingRepository{stallRepository: newStallRepository(storage.PlaybackSessionWork{})}
			service := &DeliveryService{repository: repository, config: DeliveryConfig{FFmpegPath: ffmpegPath,
				FFprobePath: "false", HardwareStall: test.breaker(t)}}
			session := flat4K60Session(t)
			fellBack, _ := service.invokeFFmpeg(context.Background(), "input.mp4", t.TempDir(), session)
			if !fellBack {
				t.Fatal("delivery did not fall back")
			}
			body, err := os.ReadFile(capturePath)
			if err != nil {
				t.Fatal(err)
			}
			first := strings.SplitN(string(body), "\n", 2)[0]
			capped := playbackStreamPlan(softwareFallbackSession(session))
			wantScale := fmt.Sprintf("min(iw,%d)", capped.ExpectedWidth)
			if strings.Contains(first, "h264_vaapi") || !strings.Contains(first, "libx264") ||
				!strings.Contains(first, wantScale) || !strings.Contains(first, "-level:v 5.1") {
				t.Fatalf("software run = %q; want libx264 within %s at level 5.1", first, wantScale)
			}
			if len(repository.plans) != 1 || !strings.HasPrefix(repository.plans[0], "session-1 ") ||
				!strings.Contains(repository.plans[0], `"outputLevel":"5.1"`) {
				t.Fatalf("recorded plans = %v", repository.plans)
			}
		})
	}
}

// derived2DSession is a derived 2D view of an 8K side-by-side VR file, at
// 3840x2160 60 fps (level 5.2), planned on the Intel GPU.
func derived2DSession(t *testing.T, id string) storage.PlaybackSession {
	t.Helper()
	session := flat4K60Session(t)
	session.ID, session.ViewMode = id, string(ViewModeDerived2D)
	session.Projection, session.StereoLayout = "equirectangular_180", "side_by_side"
	session.HorizontalFOV, session.VerticalFOV = 180, 180
	session.RenditionWidth, session.RenditionHeight = 8192, 4096
	return session
}

// derivedProbe is ffprobe's answer for a derived 2D package of that size.
func derivedProbe(width, height int64) []byte {
	return []byte(fmt.Sprintf(`{"streams":[{"codec_type":"video","codec_name":"h264","level":51,"width":%d,"height":%d}],`+
		`"format":{"duration":"60.000"}}`, width, height))
}

// TestASharedDerived2DEncodeFallingBackSwitchesEveryViewer is a regression test: a derived 2D VR encode that falls back to software mid-flight was
// validated by its viewers against the GPU plan's exact eye geometry, and
// the smaller software output was rejected, even with one viewer. Every
// viewer, the one following then and one joining after, now validates
// against the capped software plan, and each session row records it.
func TestASharedDerived2DEncodeFallingBackSwitchesEveryViewer(t *testing.T) {
	repository := &planRecordingRepository{stallRepository: newStallRepository(storage.PlaybackSessionWork{})}
	service := &DeliveryService{repository: repository, flights: map[string]*packageFlight{}}
	first := derived2DSession(t, "session-1")
	original := playbackStreamPlan(first)
	capped := playbackStreamPlan(softwareFallbackSession(first))
	if capped.ExpectedWidth >= original.ExpectedWidth {
		t.Fatalf("the fallback did not cap the derived view: %dx%d", capped.ExpectedWidth, capped.ExpectedHeight)
	}
	// The software output is the capped size; the GPU plan's exact geometry
	// rejects it, which is what every viewer used to check against.
	output := derivedProbe(capped.ExpectedWidth, capped.ExpectedHeight)
	if err := validateHLSStreamGraph(output, original, first.ViewMode, first.StereoLayout, 0, false); err == nil {
		t.Fatal("the original plan accepted the capped output; the test would not show the failure")
	}

	flight := &packageFlight{clients: map[string]*packageClient{}, cancel: func() {}}
	viewer := &packageClient{publisher: &packagePublisher{session: first}, done: make(chan error, 1)}
	if joined, _ := flight.add(viewer); !joined {
		t.Fatal("the first viewer did not join")
	}
	producer := &packagePublisher{session: first, broadcast: flight}
	if fallback := service.beginSoftwareFallback(first, producer); fallback.Executor != "software" {
		t.Fatalf("fallback = %#v", fallback)
	}

	// A second viewer of the same package joins after the fallback.
	work := storage.PlaybackSessionWork{Session: derived2DSession(t, "session-2"), SourceSHA256: strings.Repeat("a", 64)}
	service.flights[playbackPackageKey(work)] = flight
	ctx, cancel := context.WithCancel(context.Background())
	followed := make(chan error, 1)
	go func() { followed <- service.followPackage(ctx, work) }()
	var joiner *packageClient
	for deadline := time.Now().Add(5 * time.Second); joiner == nil && time.Now().Before(deadline); {
		flight.mu.Lock()
		joiner = flight.clients["session-2"]
		flight.mu.Unlock()
		time.Sleep(10 * time.Millisecond)
	}
	if joiner == nil {
		t.Fatal("the second viewer never joined")
	}

	for name, publisher := range map[string]*packagePublisher{"producer": producer, "viewer": viewer.publisher,
		"joiner": joiner.publisher} {
		plan := playbackStreamPlan(publisher.session)
		if publisher.session.Executor != "software" || plan.ExpectedWidth != capped.ExpectedWidth ||
			plan.ExpectedHeight != capped.ExpectedHeight || plan.OutputLevel != "5.1" {
			t.Fatalf("%s validates against %s %dx%d level %s", name, publisher.session.Executor, plan.ExpectedWidth,
				plan.ExpectedHeight, plan.OutputLevel)
		}
		if err := validateHLSStreamGraph(output, plan, publisher.session.ViewMode, publisher.session.StereoLayout,
			0, false); err != nil {
			t.Fatalf("%s rejected the software output: %v", name, err)
		}
	}
	cancel()
	<-followed
	repository.mu.Lock()
	defer repository.mu.Unlock()
	recorded := map[string]bool{}
	for _, entry := range repository.plans {
		id, plan, _ := strings.Cut(entry, " ")
		if !strings.Contains(plan, `"outputLevel":"5.1"`) {
			t.Fatalf("%s recorded %s", id, plan)
		}
		recorded[id] = true
	}
	if !recorded["session-1"] || !recorded["session-2"] || len(recorded) != 2 {
		t.Fatalf("recorded plans = %v; want both viewers' rows", repository.plans)
	}
}

// TestADerived2DSoftwareFallbackScalesToTheExactPlannedSize: the capped
// derived view is encoded at exactly its planned size, which validation
// requires, rather than fitted within it.
func TestADerived2DSoftwareFallbackScalesToTheExactPlannedSize(t *testing.T) {
	capturePath := filepath.Join(t.TempDir(), "arguments.txt")
	ffmpegPath := filepath.Join(t.TempDir(), "ffmpeg")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + shellQuote(capturePath) + "\n"
	if err := os.WriteFile(ffmpegPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	service := &DeliveryService{repository: newStallRepository(storage.PlaybackSessionWork{}),
		config: DeliveryConfig{FFmpegPath: ffmpegPath, FFprobePath: "false",
			HardwareStall: quarantinedBreaker(t, "blob-8k")}}
	session := derived2DSession(t, "session-1")
	_, _ = service.invokeFFmpeg(context.Background(), "input.mp4", t.TempDir(), session)
	body, err := os.ReadFile(capturePath)
	if err != nil {
		t.Fatal(err)
	}
	capped := playbackStreamPlan(softwareFallbackSession(session))
	exact := fmt.Sprintf("scale=%d:%d", capped.ExpectedWidth, capped.ExpectedHeight)
	if first := strings.SplitN(string(body), "\n", 2)[0]; !strings.Contains(first, exact) ||
		strings.Contains(first, "force_original_aspect_ratio") {
		t.Fatalf("derived software run = %q; want %s", first, exact)
	}
}

// TestARunningHardwareEncodeKeepsItsViewersAndNewOnesGoToSoftware is the
// rule for a quarantined file: a healthy
// hardware encode that has published keeps running after its file is
// quarantined, since ending playback mid-stream is worse than finishing an
// encode that has not stalled. A viewer arriving afterwards, with a session
// that chose the GPU before the quarantine, never joins it: it is switched
// to the software plan and follows a software encode, and its row says so.
func TestARunningHardwareEncodeKeepsItsViewersAndNewOnesGoToSoftware(t *testing.T) {
	repository := &planRecordingRepository{stallRepository: newStallRepository(storage.PlaybackSessionWork{})}
	breaker := hardwarestall.New(0)
	service := &DeliveryService{repository: repository, flights: map[string]*packageFlight{},
		config: DeliveryConfig{HardwareStall: breaker}}
	source := strings.Repeat("a", 64)
	first := flat4K60Session(t)
	hardwareKey := playbackPackageKey(storage.PlaybackSessionWork{Session: first, SourceSHA256: source})
	running := &packageFlight{clients: map[string]*packageClient{}, cancel: func() {}}
	viewer := &packageClient{publisher: &packagePublisher{session: first, started: true}, done: make(chan error, 1)}
	if joined, _ := running.add(viewer); !joined {
		t.Fatal("the first viewer did not join")
	}
	service.flights[hardwareKey] = running

	// A decode of the file elsewhere fails with a GPU reset's error, and the
	// file goes on the list while the encode runs.
	breaker.Trip(hardwarestall.Stall{Source: hardwarestall.SourceGeneratedAssets, Device: "cuda:0",
		Trigger: hardwarestall.TriggerHardwareDecodeError, File: hardwarestall.File{BlobID: first.BlobID}})
	if !breaker.FileExcluded(first.BlobID) {
		t.Fatal("the file was not quarantined")
	}
	late := flat4K60Session(t)
	late.ID = "session-late" // planned on the GPU before the quarantine
	softwareKey := playbackPackageKey(storage.PlaybackSessionWork{Session: softwareFallbackSession(late),
		SourceSHA256: source})
	if softwareKey == hardwareKey {
		t.Fatal("the software and hardware packages share a key; the test would not show the finding")
	}
	software := &packageFlight{clients: map[string]*packageClient{}, cancel: func() {}}
	service.flights[softwareKey] = software

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	followed := make(chan error, 1)
	go func() {
		followed <- service.followPackage(ctx, storage.PlaybackSessionWork{Session: late, SourceSHA256: source})
	}()
	var joiner *packageClient
	for deadline := time.Now().Add(5 * time.Second); joiner == nil && time.Now().Before(deadline); {
		software.mu.Lock()
		joiner = software.clients["session-late"]
		software.mu.Unlock()
		time.Sleep(10 * time.Millisecond)
	}
	if joiner == nil {
		t.Fatal("the late viewer did not follow the software encode")
	}
	if joiner.publisher.session.Executor != "software" || playbackStreamPlan(joiner.publisher.session).OutputLevel != "5.1" {
		t.Fatalf("the late viewer validates against %s level %s", joiner.publisher.session.Executor,
			playbackStreamPlan(joiner.publisher.session).OutputLevel)
	}
	running.mu.Lock()
	_, joinedHardware := running.clients["session-late"]
	untouched := !running.software && len(running.clients) == 1 && viewer.publisher.session.Executor == "vaapi"
	running.mu.Unlock()
	if joinedHardware || !untouched {
		t.Fatalf("the running hardware encode changed: late viewer joined %t, untouched %t", joinedHardware, untouched)
	}
	repository.mu.Lock()
	recorded := slices.ContainsFunc(repository.plans, func(plan string) bool { return strings.HasPrefix(plan, "session-late ") })
	repository.mu.Unlock()
	if !recorded {
		t.Fatal("the late session's row does not record its software plan")
	}
	cancel()
	<-followed
}

func TestProgressiveDeliveryRoutesLateViewersAwayFromGPUDecoding(t *testing.T) {
	for _, test := range []struct {
		name        string
		ready       func(string, string) bool
		paused      bool
		unsupported bool
		want        string
		fallback    []string
	}{
		{name: "ready GPU encoder", ready: readyOnIntel, want: "-c:v hevc_vaapi"},
		{name: "no CPU-decode proof", want: "-c:v libx264", fallback: []string{"software"}},
		{name: "paused device", ready: readyOnIntel, paused: true, want: "-c:v libx264", fallback: []string{"software"}},
		{name: "unsupported source exceeds CPU-decode class", ready: readyOnIntel, unsupported: true,
			want: "-c:v libx264", fallback: []string{"software"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			input := "input.mp4"
			if err := os.WriteFile(filepath.Join(root, input), []byte("input"), 0o600); err != nil {
				t.Fatal(err)
			}
			capturePath, ffmpegPath := filepath.Join(root, "arguments.txt"), filepath.Join(root, "ffmpeg")
			script := "#!/bin/sh\ncase \"$*\" in *' -c:v '*) ;; *) exit 1;; esac\n" +
				"printf '%s\\n' \"$*\" >> " + shellQuote(capturePath) + "\nexec sleep 60\n"
			if err := os.WriteFile(ffmpegPath, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			graph := quarantineGraph("blob-hevc")
			class := classes(hwgraph.HEVC8K, hwgraph.HEVC8K)
			var cpuReady atomic.Bool
			cpuReady.Store(!test.unsupported)
			if test.unsupported {
				graph.Editions[0].Presentations[0].Renditions[0].Rendition.VideoProfile = "Rext"
				class = classes(hwgraph.HEVC8K, hwgraph.HEVC4K)
			}
			_, created, err := resolveHEVCGraph(t, graph, hevcHeadset, class, nil)
			if err != nil {
				t.Fatal(err)
			}
			session := created.PendingSession()
			repository := newStallRepository(storage.PlaybackSessionWork{
				Session: session, SourceSHA256: strings.Repeat("a", 64),
				Locations: []storage.PlaybackLocation{{SourceRoot: root, RelativePath: input}},
			})
			breaker := hardwarestall.New(0)
			service, err := NewDeliveryService(repository, DeliveryConfig{
				FFmpegPath: ffmpegPath, FFprobePath: "false",
				RuntimeRoot: root, PersistentRoot: root, Concurrency: 2, FirstOutputDeadline: 30 * time.Second,
				HardwareStall: breaker, HEVCClass: class,
				CPUDecodeReady: func(executor, device string) bool {
					return cpuReady.Load() && test.ready != nil && test.ready(executor, device)
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			defer service.Close()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			packageSession := func(id string) <-chan error {
				done := make(chan error, 1)
				go func() { done <- service.packageSession(ctx, id) }()
				return done
			}
			awaitRun := func(index int, done <-chan error) string {
				t.Helper()
				deadline := time.NewTimer(5 * time.Second)
				defer deadline.Stop()
				ticker := time.NewTicker(10 * time.Millisecond)
				defer ticker.Stop()
				for {
					select {
					case err := <-done:
						t.Fatalf("delivery ended before FFmpeg run %d: %v", index+1, err)
					case <-deadline.C:
						t.Fatalf("FFmpeg run %d did not start", index+1)
					case <-ticker.C:
						body, err := os.ReadFile(capturePath)
						if err != nil && !os.IsNotExist(err) {
							t.Fatal(err)
						}
						runs := strings.Split(string(body), "\n")
						if len(runs) > index+1 {
							return runs[index]
						}
					}
				}
			}
			first := packageSession("session-first")
			if run := awaitRun(0, first); !strings.Contains(run, "-hwaccel vaapi") || !strings.Contains(run, "-c:v hevc_vaapi") {
				t.Fatalf("initial viewer did not start GPU decoding and encoding: %s", run)
			}
			if test.unsupported {
				cpuReady.Store(true)
			} else {
				breaker.Trip(hardwarestall.Stall{Source: hardwarestall.SourceGeneratedAssets, Device: nvidiaKey,
					Trigger: hardwarestall.TriggerHardwareDecodeError, File: hardwarestall.File{BlobID: session.BlobID}})
				if !breaker.FileExcluded(session.BlobID) {
					t.Fatal("the file was not quarantined")
				}
			}
			if test.paused {
				breaker.Trip(hardwarestall.Stall{Source: hardwarestall.SourcePlayback, Device: intelNode})
			}
			late := packageSession("session-late")
			run := awaitRun(1, late)
			if strings.Contains(run, "-hwaccel ") || !strings.Contains(run, test.want) {
				t.Fatalf("late viewer FFmpeg run = %q; want %q with CPU decoding", run, test.want)
			}
			if test.want == "-c:v hevc_vaapi" && !strings.Contains(run, "-init_hw_device vaapi=velvet:"+intelNode) {
				t.Fatalf("late viewer lost its planned device: %s", run)
			}
			if _, _, executors := repository.snapshot(); !slices.Equal(executors, test.fallback) {
				t.Fatalf("session executor changes = %v; want %v", executors, test.fallback)
			}
			select {
			case err := <-first:
				t.Fatalf("the initial viewer's delivery ended: %v", err)
			default:
			}
			cancel()
			<-first
			<-late
		})
	}
}
