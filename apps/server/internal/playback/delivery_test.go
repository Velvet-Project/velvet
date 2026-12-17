package playback

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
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

type deliveryRepositoryStub struct {
	work      storage.PlaybackSessionWork
	completed []storage.CreatePlaybackResourceParams
	failed    bool
	tracks    []storage.TimedActionTrack
	contents  map[string]storage.TimedActionContent
}

func (repository *deliveryRepositoryStub) ListRenditionTimedActions(context.Context, string,
	string) ([]storage.TimedActionTrack, error) {
	return append([]storage.TimedActionTrack(nil), repository.tracks...), nil
}

func (repository *deliveryRepositoryStub) ResolveTimedActionContent(_ context.Context, _, _, assetID string) (storage.TimedActionContent, error) {
	content, ok := repository.contents[assetID]
	if !ok {
		return storage.TimedActionContent{}, storage.ErrTimedActionNotFound
	}
	return content, nil
}

type blockingDeliveryRepository struct {
	claimed chan struct{}
	reset   chan string
}

func TestHLSManifestRejectsInvalidSegmentDurations(t *testing.T) {
	for _, duration := range []string{"NaN", "+Inf", "-1", "0", "invalid"} {
		t.Run(duration, func(t *testing.T) {
			root := t.TempDir()
			for name, body := range map[string]string{
				"media.m3u8": "#EXTM3U\n#EXT-X-MAP:URI=\"init.mp4\"\n#EXTINF:" + duration + ",\nsegment-000000.m4s\n",
				"init.mp4":   "init", "segment-000000.m4s": "segment",
			} {
				if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := rewritePlaybackPackage(context.Background(), "session", root, 0); err == nil {
				t.Fatal("invalid segment duration was published")
			}
		})
	}
}

type capabilityResultRecorderStub struct {
	keys      []string
	succeeded []bool
}

func (recorder *capabilityResultRecorderStub) RecordGeneratedAssetCapabilityResult(key string, succeeded bool) {
	recorder.keys = append(recorder.keys, key)
	recorder.succeeded = append(recorder.succeeded, succeeded)
}

func (repository *blockingDeliveryRepository) ClaimPlaybackSession(ctx context.Context, _ string) (storage.PlaybackSessionWork, error) {
	select {
	case repository.claimed <- struct{}{}:
	default:
	}
	<-ctx.Done()
	return storage.PlaybackSessionWork{}, ctx.Err()
}
func (*blockingDeliveryRepository) CompletePlaybackSession(context.Context, string,
	[]storage.CreatePlaybackResourceParams) ([]storage.PlaybackResource, error) {
	return nil, nil
}
func (*blockingDeliveryRepository) FailPlaybackSession(context.Context, string) error { return nil }
func (repository *blockingDeliveryRepository) ResetPlaybackSession(_ context.Context, id string) error {
	repository.reset <- id
	return nil
}
func (*blockingDeliveryRepository) RecoverPlaybackSessions(context.Context, string, int) ([]string, error) {
	return nil, nil
}
func (*blockingDeliveryRepository) ListRetiredPlaybackPackages(context.Context, time.Time) ([]string, error) {
	return nil, nil
}
func (*blockingDeliveryRepository) ListExpiredPlaybackSessions(context.Context) ([]string, error) {
	return nil, nil
}
func (*blockingDeliveryRepository) DeleteExpiredPlaybackSession(context.Context, string) error {
	return nil
}

func TestPlaybackDeliveryAdmissionIsBoundedBeforeStartingGoroutines(t *testing.T) {
	repository := &blockingDeliveryRepository{claimed: make(chan struct{}, 1), reset: make(chan string, defaultPlaybackQueueCapacity)}
	service, err := NewDeliveryService(repository, DeliveryConfig{FFmpegPath: "ffmpeg",
		PersistentRoot: t.TempDir(), RuntimeRoot: t.TempDir(), Concurrency: 1, Timeout: time.Minute})
	if err != nil {
		t.Fatalf("create bounded delivery service: %v", err)
	}
	t.Cleanup(func() { _ = service.Close() })
	if err := service.Start(context.Background(), "running"); err != nil {
		t.Fatalf("start running delivery: %v", err)
	}
	select {
	case <-repository.claimed:
	case <-time.After(time.Second):
		t.Fatal("worker did not claim the first delivery")
	}
	for index := 1; index < defaultPlaybackQueueCapacity; index++ {
		if err := service.Start(context.Background(), fmt.Sprintf("queued-%d", index)); err != nil {
			t.Fatalf("fill bounded queue: %v", err)
		}
	}
	if err := service.Start(context.Background(), "overflow"); !errors.Is(err, ErrDeliveryUnavailable) {
		t.Fatalf("unbounded delivery admission was accepted: %v", err)
	}
}

func TestNewDeliveryServiceCreatesPlaybackRuntimeRoot(t *testing.T) {
	runtimeRoot := filepath.Join(t.TempDir(), "generated", ".playback-runtime")
	repository := &blockingDeliveryRepository{claimed: make(chan struct{}, 1), reset: make(chan string, 1)}
	service, err := NewDeliveryService(repository, DeliveryConfig{FFmpegPath: "ffmpeg",
		PersistentRoot: t.TempDir(), RuntimeRoot: runtimeRoot, Concurrency: 1, Timeout: time.Minute})
	if err != nil {
		t.Fatalf("create delivery service: %v", err)
	}
	t.Cleanup(func() { _ = service.Close() })
	info, err := os.Stat(runtimeRoot)
	if err != nil || !info.IsDir() {
		t.Fatalf("playback runtime root was not created: %v", err)
	}
}

func TestPlaybackDeliveryShutdownReturnsClaimedSessionToPending(t *testing.T) {
	repository := &blockingDeliveryRepository{claimed: make(chan struct{}, 1), reset: make(chan string, 1)}
	service, err := NewDeliveryService(repository, DeliveryConfig{FFmpegPath: "ffmpeg",
		PersistentRoot: t.TempDir(), RuntimeRoot: t.TempDir(), Concurrency: 1, Timeout: time.Minute})
	if err != nil {
		t.Fatalf("create delivery service: %v", err)
	}
	if err := service.Start(context.Background(), "interrupted"); err != nil {
		t.Fatalf("start delivery: %v", err)
	}
	<-repository.claimed
	if err := service.Close(); err != nil {
		t.Fatalf("close delivery service: %v", err)
	}
	select {
	case id := <-repository.reset:
		if id != "interrupted" {
			t.Fatalf("reset wrong playback session %q", id)
		}
	default:
		t.Fatal("shutdown did not return interrupted playback to pending")
	}
}

type sessionCatalogStub struct {
	graph   storage.CanonicalSceneGraph
	created storage.CreatePlaybackSessionParams
}

func (stub *sessionCatalogStub) GetCanonicalSceneGraph(context.Context, string) (storage.CanonicalSceneGraph, error) {
	return stub.graph, nil
}

func (stub *sessionCatalogStub) CreatePlaybackSession(_ context.Context,
	params storage.CreatePlaybackSessionParams) (storage.PlaybackSession, error) {
	stub.created = params
	return storage.PlaybackSession{ID: "00000000-0000-4000-8000-000000000099"}, nil
}

func (stub *sessionCatalogStub) FailPlaybackSession(context.Context, string) error { return nil }

type deliveryStarterStub struct{ started string }

func (stub *deliveryStarterStub) Start(_ context.Context, sessionID string) error {
	stub.started = sessionID
	return nil
}

func TestPlaybackPlanCreatesAndStartsOpaqueHLSSession(t *testing.T) {
	graph := storage.CanonicalSceneGraph{Scene: storage.Scene{ID: "scene-1", LibraryID: "library-1"},
		Editions: []storage.EditionGraph{{Edition: storage.Edition{ID: "edition-1"},
			Presentations: []storage.PresentationGraph{{Presentation: storage.Presentation{ID: "presentation-1",
				Kind: "flat", Projection: "rectilinear", StereoLayout: "mono", EyeOrder: "not_applicable"},
				Renditions: []storage.RenditionGraph{{Rendition: storage.Rendition{ID: "rendition-1", BlobID: "blob-1",
					Container: "mp4", VideoCodec: "h264", AudioCodec: "aac", Width: 1920, Height: 1080},
					Availability: storage.BlobAvailability{AvailableLocations: []storage.AvailableLocation{{ID: "location-1",
						SourceID: "source-1", SourceName: "Primary", SourceKind: storage.LibrarySourceKindFilesystem,
						Available: true, SourceEnabled: true}}}}}}}}}}
	catalog := &sessionCatalogStub{graph: graph}
	delivery := &deliveryStarterStub{}
	service := New(catalog, playbackCapabilitySourceStub{})
	service.SetDelivery(delivery)
	plan, err := service.Resolve(context.Background(), graph.Scene.ID, Request{Capabilities: ClientCapabilities{
		Containers: []string{"mp4"}, VideoCodecs: []string{"h264"}, AudioCodecs: []string{"aac"},
		Projections: []string{"rectilinear"}, StereoLayouts: []string{"mono"},
		MaxWidth: 1920, MaxHeight: 1080, MaxBitrate: 20_000_000,
	}})
	if err != nil {
		t.Fatalf("resolve opaque playback plan: %v", err)
	}
	if plan.SessionID == "" || plan.MasterManifestURL != "/api/v1/playback-sessions/"+plan.SessionID+"/master.m3u8" ||
		delivery.started != plan.SessionID || catalog.created.BlobID != "blob-1" ||
		catalog.created.SelectedLocationID != "location-1" {
		t.Fatalf("opaque playback session was not started: plan=%#v created=%#v started=%q",
			plan, catalog.created, delivery.started)
	}
}

func TestPlaybackPlanPersistsSelectiveStreamRequirements(t *testing.T) {
	graph := storage.CanonicalSceneGraph{Scene: storage.Scene{ID: "scene-hdr", LibraryID: "library-1"},
		Editions: []storage.EditionGraph{{Edition: storage.Edition{ID: "edition-1"},
			Presentations: []storage.PresentationGraph{{Presentation: storage.Presentation{ID: "presentation-1",
				Kind: "flat", Projection: "rectilinear", StereoLayout: "mono", EyeOrder: "not_applicable"},
				Renditions: []storage.RenditionGraph{{Rendition: storage.Rendition{ID: "rendition-hdr", BlobID: "blob-1",
					Container: "matroska", VideoCodec: "hevc", AudioCodec: "aac", SubtitleCodec: "subrip",
					HDRFormat: "hdr10", BitDepth: 10, Width: 3840, Height: 2160, Bitrate: 18_000_000},
					Availability: storage.BlobAvailability{AvailableLocations: []storage.AvailableLocation{{ID: "location-1",
						SourceID: "source-1", SourceName: "Primary", SourceKind: storage.LibrarySourceKindFilesystem,
						Available: true, SourceEnabled: true}}}}}}}}}}
	catalog := &sessionCatalogStub{graph: graph}
	delivery := &deliveryStarterStub{}
	service := New(catalog, playbackCapabilitySourceStub{})
	service.SetDelivery(delivery)
	plan, err := service.Resolve(context.Background(), graph.Scene.ID, Request{Capabilities: ClientCapabilities{
		Containers: []string{"mp4"}, VideoCodecs: []string{"h264"}, AudioCodecs: []string{"aac"},
		SubtitleFormats: []string{"webvtt"}, Projections: []string{"rectilinear"}, StereoLayouts: []string{"mono"},
		MaxWidth: 3840, MaxHeight: 2160, MaxBitrate: 20_000_000, AllowRemux: true, AllowTranscode: true,
	}})
	if err != nil {
		t.Fatalf("resolve selective playback plan: %v", err)
	}
	if plan.Streams.Video.Action != transcode.ActionTranscode || plan.Streams.Audio.Action != transcode.ActionCopy ||
		plan.Streams.Subtitle.Action != transcode.ActionTranscode || !plan.Streams.ToneMapHDR {
		t.Fatalf("unexpected selective stream plan: %#v", plan.Streams)
	}
	var persisted transcode.Plan
	if err := json.Unmarshal([]byte(catalog.created.StreamPlanJSON), &persisted); err != nil ||
		persisted.Video.Action != transcode.ActionTranscode || !persisted.ToneMapHDR {
		t.Fatalf("stream plan was not persisted with the session: %#v, %v", persisted, err)
	}
}

func TestPlaybackPublicationReplacesInterruptedUncatalogedPackage(t *testing.T) {
	persistentRoot := t.TempDir()
	stageOne := t.TempDir()
	if err := os.WriteFile(filepath.Join(stageOne, "master.m3u8"), []byte("old"), 0o600); err != nil {
		t.Fatalf("write first stage: %v", err)
	}
	if _, err := publishPlaybackPackage(context.Background(), persistentRoot, "session-retry", stageOne); err != nil {
		t.Fatalf("publish first package: %v", err)
	}
	stageTwo := t.TempDir()
	if err := os.WriteFile(filepath.Join(stageTwo, "master.m3u8"), []byte("replacement"), 0o600); err != nil {
		t.Fatalf("write replacement stage: %v", err)
	}
	path, err := publishPlaybackPackage(context.Background(), persistentRoot, "session-retry", stageTwo)
	if err != nil {
		t.Fatalf("replace interrupted package: %v", err)
	}
	contents, err := os.ReadFile(filepath.Join(path, "master.m3u8"))
	if err != nil || string(contents) != "replacement" {
		t.Fatalf("replacement package mismatch: %q, %v", contents, err)
	}
}

type playbackCapabilitySourceStub struct{}

func (playbackCapabilitySourceStub) GeneratedAssetCapabilities(context.Context) ([]generatedassets.Capability, error) {
	return nil, nil
}

func (repository *deliveryRepositoryStub) ClaimPlaybackSession(context.Context, string) (storage.PlaybackSessionWork, error) {
	return repository.work, nil
}

func (repository *deliveryRepositoryStub) CompletePlaybackSession(_ context.Context, _ string,
	resources []storage.CreatePlaybackResourceParams) ([]storage.PlaybackResource, error) {
	repository.completed = append([]storage.CreatePlaybackResourceParams(nil), resources...)
	return make([]storage.PlaybackResource, len(resources)), nil
}

func (repository *deliveryRepositoryStub) FailPlaybackSession(context.Context, string) error {
	repository.failed = true
	return nil
}

func (repository *deliveryRepositoryStub) ResetPlaybackSession(context.Context, string) error {
	return nil
}

func (repository *deliveryRepositoryStub) RecoverPlaybackSessions(context.Context, string, int) ([]string, error) {
	return nil, nil
}

func (*deliveryRepositoryStub) ListRetiredPlaybackPackages(context.Context, time.Time) ([]string, error) {
	return nil, nil
}
func (repository *deliveryRepositoryStub) ListExpiredPlaybackSessions(context.Context) ([]string, error) {
	return nil, nil
}
func (repository *deliveryRepositoryStub) DeleteExpiredPlaybackSession(context.Context, string) error {
	return nil
}

func TestPlaybackDeliveryUsesCodecCopyFailsOverAndPublishesOnlyOpaqueURLs(t *testing.T) {
	sourceRoot := t.TempDir()
	if err := os.WriteFile(filepath.Join(sourceRoot, "usable.mp4"), []byte("fixture"), 0o600); err != nil {
		t.Fatalf("write source: %v", err)
	}
	capturePath := filepath.Join(t.TempDir(), "arguments.txt")
	ffmpegPath := filepath.Join(t.TempDir(), "ffmpeg")
	script := "#!/bin/sh\ncase \"$*\" in *'-c:s webvtt'*) for last do :; done; printf 'WEBVTT\\n\\n00:00:00.000 --> 00:00:01.000\\nCaption\\n' > \"$last\"; exit 0;; esac\n" +
		"printf '%s\\n' \"$*\" > " + shellQuote(capturePath) + "\n" +
		"printf '#EXTM3U\\n#EXT-X-VERSION:7\\n#EXT-X-MAP:URI=\"init.mp4\"\\n#EXTINF:6.0,\\nsegment-000000.m4s\\n#EXT-X-ENDLIST\\n' > media.m3u8\n" +
		"printf 'init-bytes' > init.mp4\nprintf 'segment-bytes' > segment-000000.m4s\n"
	if err := os.WriteFile(ffmpegPath, []byte(script), 0o700); err != nil {
		t.Fatalf("write ffmpeg stub: %v", err)
	}
	ffprobePath := filepath.Join(t.TempDir(), "ffprobe")
	probeScript := "#!/bin/sh\nprintf '%s' '{\"streams\":[{\"codec_type\":\"video\",\"codec_name\":\"h264\",\"width\":1920,\"height\":1080},{\"codec_type\":\"audio\",\"codec_name\":\"aac\"}],\"format\":{\"duration\":\"6.0\",\"bit_rate\":\"1000000\"}}'\n"
	if err := os.WriteFile(ffprobePath, []byte(probeScript), 0o700); err != nil {
		t.Fatalf("write ffprobe stub: %v", err)
	}
	repository := &deliveryRepositoryStub{work: storage.PlaybackSessionWork{
		Session:      storage.PlaybackSession{ID: "session-opaque", Intent: "direct"},
		SourceSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte("fixture"))),
		Locations: []storage.PlaybackLocation{{SourceRoot: sourceRoot, RelativePath: "missing.mp4"},
			{SourceRoot: sourceRoot, RelativePath: "usable.mp4"}},
	}}
	persistentRoot, runtimeRoot := t.TempDir(), t.TempDir()
	service, err := NewDeliveryService(repository, DeliveryConfig{FFmpegPath: ffmpegPath, FFprobePath: ffprobePath,
		PersistentRoot: persistentRoot, RuntimeRoot: runtimeRoot, Timeout: time.Minute})
	if err != nil {
		t.Fatalf("create delivery service: %v", err)
	}
	t.Cleanup(func() { _ = service.Close() })
	if err := service.packageSession(context.Background(), "session-opaque"); err != nil {
		t.Fatalf("package playback: %v", err)
	}
	arguments, err := os.ReadFile(capturePath)
	if err != nil || !strings.Contains(string(arguments), "-c:v copy -c:a copy") {
		t.Fatalf("direct packaging did not preserve codecs: %q err=%v", arguments, err)
	}
	if repository.failed || len(repository.completed) != 6 {
		t.Fatalf("unexpected publication: failed=%t resources=%#v", repository.failed, repository.completed)
	}
	var master, media storage.CreatePlaybackResourceParams
	for _, resource := range repository.completed {
		if strings.Contains(resource.StorageKey, "usable.mp4") || strings.Contains(resource.StorageKey, "segment-000000") {
			t.Fatalf("resource leaked an internal path: %#v", resource)
		}
		if resource.Kind == "master" {
			master = resource
		}
		if resource.Kind == "media" {
			media = resource
		}
	}
	masterBytes, err := os.ReadFile(filepath.Join(persistentRoot, filepath.FromSlash(master.StorageKey)))
	if err != nil || strings.Contains(string(masterBytes), "media.m3u8") ||
		!strings.Contains(string(masterBytes), "/resources/") ||
		// The complete package's measured rate: 13 bytes over 6 s.
		!strings.Contains(string(masterBytes), "BANDWIDTH=18,AVERAGE-BANDWIDTH=18") {
		t.Fatalf("master manifest was not rewritten: %q err=%v", masterBytes, err)
	}
	mediaBytes, err := os.ReadFile(filepath.Join(persistentRoot, filepath.FromSlash(media.StorageKey)))
	if err != nil || strings.Contains(string(mediaBytes), "init.mp4") || strings.Contains(string(mediaBytes), "segment-000000") ||
		strings.Count(string(mediaBytes), "/resources/") != 2 {
		t.Fatalf("media manifest was not fully rewritten: %q err=%v", mediaBytes, err)
	}
	// A new authorized session must reuse completed bytes even across delivery
	// service instances, while retaining its own opaque resource URLs.
	if err := os.Remove(ffmpegPath); err != nil {
		t.Fatal(err)
	}
	repository.work.Session.ID = "session-second"
	second, err := NewDeliveryService(repository, service.config)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if err := second.packageSession(context.Background(), "session-second"); err != nil {
		t.Fatalf("completed package was not reusable without FFmpeg: %v", err)
	}
	for _, resource := range repository.completed {
		if resource.Kind == "media" {
			body, err := os.ReadFile(filepath.Join(persistentRoot, resource.StorageKey))
			if err != nil || strings.Contains(string(body), "session-opaque") || !strings.Contains(string(body), "session-second") {
				t.Fatalf("cached package leaked another session: %s, %v", body, err)
			}
		}
	}
	repository.work.Session.Bitrate = 2_000_000
	if err := second.packageSession(context.Background(), "session-different-plan"); err == nil {
		t.Fatal("a changed stream envelope incorrectly reused the cached package")
	}
}

func TestPlaybackDeliveryMaterializesValidatedTimedActionsAsOpaqueResources(t *testing.T) {
	sourceRoot := t.TempDir()
	payload := []byte(`{"version":"1.0","actions":[{"at":100,"pos":10},{"at":500,"pos":90}]}`)
	if err := os.WriteFile(filepath.Join(sourceRoot, "scene.funscript"), payload, 0o600); err != nil {
		t.Fatalf("write funscript: %v", err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(payload))
	track := storage.TimedActionTrack{AssetID: "asset-stroke", RenditionID: "rendition-1", Axis: "stroke",
		BindingOffsetMS: 125, Enabled: true, ParseStatus: "playable", ParserVersion: "funscript-v1",
		DetectedVersion: "1.0", ChecksumSHA256: digest}
	repository := &deliveryRepositoryStub{tracks: []storage.TimedActionTrack{track},
		contents: map[string]storage.TimedActionContent{"asset-stroke": {Track: track, SourceRoot: sourceRoot,
			RelativePath: "scene.funscript"}}}
	service := &DeliveryService{repository: repository}
	root := t.TempDir()
	resources, err := service.materializeTimedActionResources(context.Background(), root,
		storage.PlaybackSession{LibraryID: "library-1", RenditionID: "rendition-1",
			StreamPlanJSON: `{"video":{"action":"copy"},"expectedDurationMs":300}`})
	if err != nil {
		t.Fatalf("materialize timed actions: %v", err)
	}
	if len(resources) != 1 || resources[0].Kind != "timed_action" ||
		resources[0].ContentType != "application/prs.funscript+json" ||
		!strings.Contains(resources[0].MetadataJSON, `"axis":"stroke"`) ||
		strings.Contains(resources[0].StorageKey, "scene") {
		t.Fatalf("unexpected timed-action resource: %#v", resources)
	}
	served, err := os.ReadFile(filepath.Join(root, resources[0].StorageKey))
	expected := `{"version":"1.0","inverted":false,"range":100,"actions":[{"at":100,"pos":10}]}`
	if err != nil || string(served) != expected || resources[0].ChecksumSHA256 != fmt.Sprintf("%x", sha256.Sum256(served)) {
		t.Fatalf("opaque timed-action timeline was not normalized: %q %v", served, err)
	}
}

func TestPlaybackHardwareExecutorBindsSelectedNVIDIADevice(t *testing.T) {
	capturePath := filepath.Join(t.TempDir(), "arguments.txt")
	ffmpegPath := filepath.Join(t.TempDir(), "ffmpeg")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" > " + shellQuote(capturePath) + "\n"
	if err := os.WriteFile(ffmpegPath, []byte(script), 0o700); err != nil {
		t.Fatalf("write ffmpeg argument capture: %v", err)
	}
	service := &DeliveryService{config: DeliveryConfig{FFmpegPath: ffmpegPath}}
	err := service.invokeFFmpegExecutor(context.Background(), "input.mp4", t.TempDir(), storage.PlaybackSession{
		Intent: "transcode", Executor: "nvidia", ExecutorDevice: "2",
	}, "nvidia", decodeOnDevice)
	if err != nil {
		t.Fatalf("invoke selected NVIDIA executor: %v", err)
	}
	arguments, err := os.ReadFile(capturePath)
	if err != nil || !strings.Contains(string(arguments), "-hwaccel_device 2") ||
		!strings.Contains(string(arguments), "-c:v h264_nvenc -gpu 2") {
		t.Fatalf("selected NVIDIA device was not bound for decode and encode: %q, %v", arguments, err)
	}
}

// TestPlaybackAACEncoderIsAACUnlessOptedIn: a local conversion encodes with
// aac by default, even on an FFmpeg that lists libfdk_aac, and with
// libfdk_aac only when DeliveryConfig.AACEncoder (the startup-resolved
// VELVET_AAC_ENCODER) says so. The bitrate argument is the same either way.
func TestPlaybackAACEncoderIsAACUnlessOptedIn(t *testing.T) {
	streamPlan, err := json.Marshal(transcode.Plan{Intent: transcode.IntentTranscode, ExpectedAudioBitrate: 192_000,
		Video:    transcode.Stream{Action: transcode.ActionCopy, SourceCodec: "h264", OutputCodec: "h264"},
		Audio:    transcode.Stream{Action: transcode.ActionTranscode, SourceCodec: "dts", OutputCodec: "aac"},
		Subtitle: transcode.Stream{Action: transcode.ActionOmit}})
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ configured, want string }{
		{"", "aac"}, {"aac", "aac"}, {"libfdk_aac", "libfdk_aac"},
	} {
		capturePath := filepath.Join(t.TempDir(), "arguments.txt")
		ffmpegPath := filepath.Join(t.TempDir(), "ffmpeg")
		// The binary lists libfdk_aac: listing it never selects it.
		script := "#!/bin/sh\ncase \"$*\" in\n*-encoders*) printf '%s\\n' ' A....D libfdk_aac AAC' ;;\n" +
			"*) printf '%s\\n' \"$*\" > " + shellQuote(capturePath) + " ;;\nesac\n"
		if err := os.WriteFile(ffmpegPath, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		service := &DeliveryService{config: DeliveryConfig{FFmpegPath: ffmpegPath, AACEncoder: test.configured}}
		if err := service.invokeFFmpegExecutor(context.Background(), "input.mkv", t.TempDir(), storage.PlaybackSession{
			Intent: "transcode", StreamPlanJSON: string(streamPlan)}, "software", decodeOnDevice); err != nil {
			t.Fatal(err)
		}
		arguments, err := os.ReadFile(capturePath)
		if want := "-c:v copy -c:a " + test.want + " -b:a 192000 "; err != nil || !strings.Contains(string(arguments), want) {
			t.Fatalf("AACEncoder %q: want %q in %q, %v", test.configured, want, arguments, err)
		}
	}
}

// TestRemotePlaybackAlwaysEncodesAAC: a remote worker's FFmpeg was never
// checked for libfdk_aac, so its run gets aac even when the server opted in.
func TestRemotePlaybackAlwaysEncodesAAC(t *testing.T) {
	t.Parallel()
	arguments := recordedRemoteArgumentsWith(t, transcode.Plan{Intent: transcode.IntentTranscode,
		Video:       transcode.Stream{Action: transcode.ActionTranscode, SourceCodec: "hevc", OutputCodec: "h264"},
		Audio:       transcode.Stream{Action: transcode.ActionTranscode, SourceCodec: "dts", OutputCodec: "aac"},
		Subtitle:    transcode.Stream{Action: transcode.ActionOmit},
		SourceWidth: 1920, SourceHeight: 1080, ExpectedWidth: 1280, ExpectedHeight: 720, ExpectedBitrate: 4_000_000,
		ExpectedDurationMS: 6000,
	}, DeliveryConfig{AACEncoder: "libfdk_aac"})
	position := slices.Index(arguments, "-c:a")
	if position < 0 || position+1 >= len(arguments) || arguments[position+1] != "aac" ||
		slices.Contains(arguments, "libfdk_aac") {
		t.Fatalf("remote audio encoder in %q, want aac", arguments)
	}
}

func TestPlaybackTranscodeChangesOnlyIncompatibleStreams(t *testing.T) {
	capturePath := filepath.Join(t.TempDir(), "arguments.txt")
	ffmpegPath := filepath.Join(t.TempDir(), "ffmpeg")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" > " + shellQuote(capturePath) + "\n"
	if err := os.WriteFile(ffmpegPath, []byte(script), 0o700); err != nil {
		t.Fatalf("write selective transcode fixture: %v", err)
	}
	streamPlan, err := json.Marshal(transcode.Plan{Intent: transcode.IntentTranscode,
		Video:    transcode.Stream{Action: transcode.ActionCopy, SourceCodec: "h264", OutputCodec: "h264"},
		Audio:    transcode.Stream{Action: transcode.ActionTranscode, SourceCodec: "dts", OutputCodec: "aac"},
		Subtitle: transcode.Stream{Action: transcode.ActionOmit}})
	if err != nil {
		t.Fatalf("encode stream plan: %v", err)
	}
	service := &DeliveryService{config: DeliveryConfig{FFmpegPath: ffmpegPath}}
	if err := service.invokeFFmpegExecutor(context.Background(), "input.mkv", t.TempDir(), storage.PlaybackSession{
		Intent: "transcode", StreamPlanJSON: string(streamPlan)}, "software", decodeOnDevice); err != nil {
		t.Fatalf("execute selective transcode: %v", err)
	}
	arguments, err := os.ReadFile(capturePath)
	if err != nil || !strings.Contains(string(arguments), "-c:v copy -c:a aac") ||
		strings.Contains(string(arguments), "libx264") {
		t.Fatalf("compatible video was unnecessarily transcoded: %q, %v", arguments, err)
	}
}

func TestPlaybackVideoTranscodeAppliesNegotiatedGeometryAndBitrate(t *testing.T) {
	for _, test := range []struct {
		name, executor, viewMode string
		toneMap, gpuScale        bool
	}{
		{"software", "software", string(ViewModeNative), false, false},
		{"vaapi panorama", "vaapi", string(ViewModeViewport2D), false, true},
		{"vaapi eye conversion", "vaapi", string(ViewModeDerived2D), false, false},
		{"software eye conversion", "software", string(ViewModeDerived2D), false, false},
		{"vaapi tone mapping", "vaapi", string(ViewModeNative), true, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			capturePath := filepath.Join(t.TempDir(), "arguments.txt")
			ffmpegPath := filepath.Join(t.TempDir(), "ffmpeg")
			script := "#!/bin/sh\nprintf '%s\\n' \"$*\" > " + shellQuote(capturePath) + "\n"
			if err := os.WriteFile(ffmpegPath, []byte(script), 0o700); err != nil {
				t.Fatalf("write bounded transcode fixture: %v", err)
			}
			streamPlan, err := json.Marshal(transcode.Plan{Intent: transcode.IntentTranscode, ToneMapHDR: test.toneMap,
				Video:    transcode.Stream{Action: transcode.ActionTranscode, SourceCodec: "hevc", OutputCodec: "h264"},
				Audio:    transcode.Stream{Action: transcode.ActionCopy, SourceCodec: "aac", OutputCodec: "aac"},
				Subtitle: transcode.Stream{Action: transcode.ActionOmit}, ExpectedWidth: 1920, ExpectedHeight: 960,
				SourceWidth: 8192, SourceHeight: 4096, ExpectedBitrate: 10_000_000})
			if err != nil {
				t.Fatalf("encode bounded plan: %v", err)
			}
			service := &DeliveryService{config: DeliveryConfig{FFmpegPath: ffmpegPath}}
			if err := service.invokeFFmpegExecutor(context.Background(), "input.mp4", t.TempDir(), storage.PlaybackSession{
				Intent: "transcode", StreamPlanJSON: string(streamPlan), ExecutorDevice: "/dev/dri/renderD128",
				ViewMode: test.viewMode, StereoLayout: "side_by_side", Projection: "equirectangular_180", HorizontalFOV: 180, VerticalFOV: 180,
			}, test.executor, decodeOnDevice); err != nil {
				t.Fatalf("execute bounded transcode: %v", err)
			}
			body, err := os.ReadFile(capturePath)
			if err != nil {
				t.Fatal(err)
			}
			arguments := string(body)
			// A derived 2D view is scaled to exactly its planned size, which
			// validation requires; every other view fits
			// within its box.
			scale := "force_original_aspect_ratio=decrease:force_divisible_by=2"
			if test.viewMode == string(ViewModeDerived2D) {
				scale = ",scale=1920:960"
			}
			if !strings.Contains(arguments, scale) ||
				!strings.Contains(arguments, "-b:v 10000000 -maxrate 10000000 -bufsize 20000000") ||
				!strings.Contains(arguments, "-c:a copy") {
				t.Fatalf("negotiated output envelope was not executed: %q", arguments)
			}
			derivedOnGPU := test.viewMode == string(ViewModeDerived2D) && test.executor == "vaapi"
			if derivedOnGPU {
				// Only the view's region of the eye leaves the GPU, and v360
				// renders straight at the planned size.
				for _, want := range []string{"-hwaccel_output_format vaapi",
					"-init_hw_device vaapi=velvetup:/dev/dri/renderD128 -filter_hw_device velvetup",
					",scale_vaapi=w=", "format=nv12,hwdownload,format=nv12,v360=input=equirect:",
					":w=1920:h=960,scale=1920:960,format=nv12,hwupload -c:v h264_vaapi"} {
					if !strings.Contains(arguments, want) {
						t.Fatalf("eye conversion lacks %q: %q", want, arguments)
					}
				}
			} else if test.gpuScale {
				if !strings.Contains(arguments, "-hwaccel_output_format vaapi") ||
					!strings.Contains(arguments, "scale_vaapi=w='min(iw,1920)':h='min(ih,960)'") ||
					!strings.Contains(arguments, "format=nv12 -c:v h264_vaapi") ||
					strings.Contains(arguments, "hwupload") || strings.Contains(arguments, "hwdownload") {
					t.Fatalf("panorama must remain on the decoder device through scaling and encoding: %q", arguments)
				}
			} else if strings.Contains(arguments, "-hwaccel_output_format") || strings.Contains(arguments, "scale_vaapi") {
				t.Fatalf("software filters must retain compatible memory frames: %q", arguments)
			}
			if test.viewMode == string(ViewModeDerived2D) && !strings.Contains(arguments, "crop=") {
				t.Fatalf("eye conversion was bypassed: %q", arguments)
			}
			if test.viewMode == string(ViewModeDerived2D) && !derivedOnGPU &&
				!strings.Contains(arguments, "-vf crop=2292:1420:902:1338,v360=input=equirect:") {
				t.Fatalf("software eye conversion must crop the view's region before v360: %q", arguments)
			}
			if test.toneMap && !strings.Contains(arguments, "tonemap=hable") {
				t.Fatalf("tone mapping was bypassed: %q", arguments)
			}
			if test.executor == "software" && !strings.Contains(arguments, "-tune zerolatency") {
				t.Fatalf("software low latency encode was lost: %q", arguments)
			}
		})
	}
}

func TestPlaybackHDRPlanAppliesToneMappingBeforeHLS(t *testing.T) {
	capturePath := filepath.Join(t.TempDir(), "arguments.txt")
	ffmpegPath := filepath.Join(t.TempDir(), "ffmpeg")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" > " + shellQuote(capturePath) + "\n"
	if err := os.WriteFile(ffmpegPath, []byte(script), 0o700); err != nil {
		t.Fatalf("write HDR transcode fixture: %v", err)
	}
	streamPlan, err := json.Marshal(transcode.Plan{Intent: transcode.IntentTranscode, ToneMapHDR: true,
		Video:    transcode.Stream{Action: transcode.ActionTranscode, SourceCodec: "hevc", OutputCodec: "h264"},
		Audio:    transcode.Stream{Action: transcode.ActionCopy, SourceCodec: "aac", OutputCodec: "aac"},
		Subtitle: transcode.Stream{Action: transcode.ActionOmit}})
	if err != nil {
		t.Fatalf("encode HDR stream plan: %v", err)
	}
	service := &DeliveryService{config: DeliveryConfig{FFmpegPath: ffmpegPath}}
	if err := service.invokeFFmpegExecutor(context.Background(), "input.mp4", t.TempDir(), storage.PlaybackSession{
		Intent: "transcode", StreamPlanJSON: string(streamPlan)}, "software", decodeOnDevice); err != nil {
		t.Fatalf("execute HDR transcode: %v", err)
	}
	arguments, err := os.ReadFile(capturePath)
	if err != nil || !strings.Contains(string(arguments), "tonemap=hable") ||
		!strings.Contains(string(arguments), "-c:v libx264") || !strings.Contains(string(arguments), "-c:a copy") {
		t.Fatalf("HDR selective transcode arguments are incomplete: %q, %v", arguments, err)
	}
}

func TestPlaybackHardwarePreflightRejectsWrongStreamGraph(t *testing.T) {
	payload := []byte(`{"streams":[{"codec_type":"video","codec_name":"hevc","width":1920,"height":1080},{"codec_type":"audio","codec_name":"aac"}],"format":{"duration":"2.0","bit_rate":"1000000"}}`)
	plan := transcode.Plan{Video: transcode.Stream{Action: transcode.ActionTranscode, OutputCodec: "h264"},
		Audio:    transcode.Stream{Action: transcode.ActionCopy, OutputCodec: "aac"},
		Subtitle: transcode.Stream{Action: transcode.ActionOmit}, ExpectedWidth: 1920, ExpectedHeight: 1080,
		ExpectedBitrate: 2_000_000, ExpectedDurationMS: 2_000}
	if err := validateHLSStreamGraph(payload, plan, string(ViewModeNative), "mono", 2*time.Second, false); err == nil {
		t.Fatal("wrong hardware HLS codec was accepted")
	}
}

func TestPlaybackHardwarePreflightRejectsUncroppedTopBottomDerivedOutput(t *testing.T) {
	payload := []byte(`{"streams":[{"codec_type":"video","codec_name":"h264","width":1920,"height":1080}],"format":{"duration":"2.0","bit_rate":"1000000"}}`)
	plan := transcode.Plan{Video: transcode.Stream{Action: transcode.ActionTranscode, OutputCodec: "h264"},
		Audio: transcode.Stream{Action: transcode.ActionOmit}, Subtitle: transcode.Stream{Action: transcode.ActionOmit},
		ExpectedWidth: 1920, ExpectedHeight: 540, SourceWidth: 3840, SourceHeight: 2160,
		ExpectedBitrate: 2_000_000, ExpectedDurationMS: 2_000}
	if err := validateHLSStreamGraph(payload, plan, string(ViewModeDerived2D), "top_bottom", 2*time.Second, false); err == nil {
		t.Fatal("uncropped top-bottom hardware output was accepted")
	}
}

func TestPlaybackCopyPreflightAcceptsSourceFrameOnPartialProbe(t *testing.T) {
	payload := []byte(`{"streams":[{"codec_type":"video","codec_name":"hevc","width":5400,"height":2700},{"codec_type":"audio","codec_name":"aac"}],"format":{"duration":"2531.179","bit_rate":"80000000"}}`)
	plan := transcode.Plan{Intent: transcode.IntentDirect,
		Video:         transcode.Stream{Action: transcode.ActionCopy, OutputCodec: "hevc"},
		Audio:         transcode.Stream{Action: transcode.ActionCopy, OutputCodec: "aac"},
		Subtitle:      transcode.Stream{Action: transcode.ActionOmit},
		ExpectedWidth: 5400, ExpectedHeight: 2700, SourceWidth: 5400, SourceHeight: 2700,
		ExpectedBitrate: 32_768_750, ExpectedDurationMS: 2_531_179}
	if err := validateHLSStreamGraph(payload, plan, string(ViewModeViewport2D), "mono", 2*time.Second, false); err != nil {
		t.Fatalf("copied source frame was rejected on the first fragment: %v", err)
	}
	if err := validateHLSStreamGraph(payload, plan, string(ViewModeViewport2D), "mono", 0, false); err == nil {
		t.Fatal("finished package was allowed to exceed its bitrate envelope")
	}
}

func TestPlaybackHardwarePreflightAcceptsCroppedDerivedOutputAtClientEnvelope(t *testing.T) {
	for _, testCase := range []struct {
		name, layout  string
		width, height int64
	}{{"side-by-side", "side_by_side", 960, 1080}, {"top-bottom", "top_bottom", 1920, 540}} {
		t.Run(testCase.name, func(t *testing.T) {
			payload := []byte(fmt.Sprintf(`{"streams":[{"codec_type":"video","codec_name":"h264","width":%d,"height":%d}],"format":{"duration":"2.0","bit_rate":"1000000"}}`, testCase.width, testCase.height))
			plan := transcode.Plan{Video: transcode.Stream{Action: transcode.ActionTranscode, OutputCodec: "h264"},
				Audio: transcode.Stream{Action: transcode.ActionOmit}, Subtitle: transcode.Stream{Action: transcode.ActionOmit},
				ExpectedWidth: testCase.width, ExpectedHeight: testCase.height, SourceWidth: 3840, SourceHeight: 2160,
				ExpectedBitrate: 2_000_000, ExpectedDurationMS: 2_000}
			if err := validateHLSStreamGraph(payload, plan, string(ViewModeDerived2D), testCase.layout, 2*time.Second, false); err != nil {
				t.Fatalf("valid derived output at the client envelope was rejected: %v", err)
			}
		})
	}
}

func TestHardwareLabLiveHLSConformance(t *testing.T) {
	backend := strings.TrimSpace(os.Getenv("VELVET_HARDWARE_BACKEND"))
	if backend == "" {
		t.Skip("VELVET_HARDWARE_BACKEND is not set")
	}
	ffmpegPath, ffmpegErr := exec.LookPath("ffmpeg")
	ffprobePath, ffprobeErr := exec.LookPath("ffprobe")
	if ffmpegErr != nil || ffprobeErr != nil {
		t.Fatal("hardware lab requires FFmpeg and FFprobe")
	}
	root := t.TempDir()
	input := filepath.Join(root, "live-source.mp4")
	create := exec.Command(ffmpegPath, "-nostdin", "-v", "error", "-f", "lavfi", "-i",
		"testsrc=size=1280x720:rate=30", "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000",
		"-t", "3", "-c:v", "libx264", "-c:a", "aac", "-pix_fmt", "yuv420p", "-y", input)
	if combined, err := create.CombinedOutput(); err != nil {
		t.Fatalf("create live hardware fixture: %v: %s", err, combined)
	}
	selector := strings.TrimSpace(os.Getenv("VELVET_HARDWARE_DEVICE"))
	if selector == "" {
		switch backend {
		case "nvidia":
			selector = "0"
		case "qsv", "vaapi":
			selector = "/dev/dri/renderD128"
		}
	}
	plan := transcode.Plan{Intent: transcode.IntentTranscode,
		Video:    transcode.Stream{Action: transcode.ActionTranscode, SourceCodec: "h264", OutputCodec: "h264"},
		Audio:    transcode.Stream{Action: transcode.ActionTranscode, SourceCodec: "aac", OutputCodec: "aac"},
		Subtitle: transcode.Stream{Action: transcode.ActionOmit}, ExpectedWidth: 1280, ExpectedHeight: 720,
		ExpectedBitrate: 4_000_000, ExpectedDurationMS: 3_000}
	streamPlan, err := json.Marshal(plan)
	if err != nil {
		t.Fatalf("encode live hardware plan: %v", err)
	}
	service := &DeliveryService{config: DeliveryConfig{FFmpegPath: ffmpegPath, FFprobePath: ffprobePath}}
	output := t.TempDir()
	session := storage.PlaybackSession{Intent: "transcode", Executor: backend, ExecutorDevice: selector,
		StreamPlanJSON: string(streamPlan), ViewMode: string(ViewModeNative)}
	if err := service.invokeFFmpegExecutor(context.Background(), input, output, session, backend, decodeOnDevice); err != nil {
		t.Fatalf("execute live hardware HLS graph: %v", err)
	}
	if err := service.validateHLSPackage(context.Background(), output, session, 0); err != nil {
		t.Fatalf("validate live hardware HLS graph: %v", err)
	}
}

func TestPlaybackHardwareFailureUpdatesCapabilityHealthBeforeSoftwareFallback(t *testing.T) {
	ffmpegPath := filepath.Join(t.TempDir(), "ffmpeg")
	script := "#!/bin/sh\ncase \"$*\" in *h264_nvenc*) exit 1 ;; *) exit 0 ;; esac\n"
	if err := os.WriteFile(ffmpegPath, []byte(script), 0o700); err != nil {
		t.Fatalf("write ffmpeg fallback fixture: %v", err)
	}
	recorder := &capabilityResultRecorderStub{}
	service := &DeliveryService{config: DeliveryConfig{FFmpegPath: ffmpegPath, CapabilityResults: recorder}}
	_, err := service.invokeFFmpeg(context.Background(), "input.mp4", t.TempDir(), storage.PlaybackSession{
		Intent: "transcode", Executor: "nvidia", ExecutorDevice: "2", CapabilityKey: "nvidia-device-tuple",
	})
	if err != nil {
		t.Fatalf("software fallback should succeed: %v", err)
	}
	if len(recorder.keys) != 1 || recorder.keys[0] != "nvidia-device-tuple" || recorder.succeeded[0] {
		t.Fatalf("hardware failure was not recorded: keys=%v succeeded=%v", recorder.keys, recorder.succeeded)
	}
}

func TestPlaybackCancellationDoesNotDegradeHardwareCapability(t *testing.T) {
	ffmpegPath := filepath.Join(t.TempDir(), "ffmpeg")
	script := "#!/bin/sh\nsleep 5\n"
	if err := os.WriteFile(ffmpegPath, []byte(script), 0o700); err != nil {
		t.Fatalf("write ffmpeg cancellation fixture: %v", err)
	}
	recorder := &capabilityResultRecorderStub{}
	service := &DeliveryService{config: DeliveryConfig{FFmpegPath: ffmpegPath, CapabilityResults: recorder}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := service.invokeFFmpeg(ctx, "input.mp4", t.TempDir(), storage.PlaybackSession{
		Intent: "transcode", Executor: "nvidia", ExecutorDevice: "2", CapabilityKey: "healthy-nvidia-tuple",
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
	if len(recorder.keys) != 0 {
		t.Fatalf("cancellation degraded hardware capability: keys=%v", recorder.keys)
	}
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

func TestCheckDeliveredHDR(t *testing.T) {
	copied := transcode.Stream{Action: transcode.ActionCopy, SourceCodec: "hevc", OutputCodec: "hevc"}
	for _, test := range []struct {
		name     string
		plan     transcode.Plan
		transfer string
		dovi     bool
		ok       bool
	}{
		{"stripped clean", transcode.Plan{Video: copied, StripDolbyVision: true, DeliveredHDRFormat: "hdr10"}, "smpte2084", false, true},
		{"strip kept DOVI", transcode.Plan{Video: copied, StripDolbyVision: true, DeliveredHDRFormat: "hdr10"}, "smpte2084", true, false},
		{"base layer lost PQ", transcode.Plan{Video: copied, StripDolbyVision: true, DeliveredHDRFormat: "hdr10"}, "bt709", false, false},
		{"base layer without a transfer", transcode.Plan{Video: copied, StripDolbyVision: true, DeliveredHDRFormat: "hdr10"}, "", false, true},
		{"base layer of unknown transfer", transcode.Plan{Video: copied, StripDolbyVision: true, DeliveredHDRFormat: "hdr10"}, "unknown", false, true},
		{"hlg base layer lost HLG", transcode.Plan{Video: copied, StripDolbyVision: true, DeliveredHDRFormat: "hlg"}, "bt709", false, false},
		{"hlg base layer", transcode.Plan{Video: copied, StripDolbyVision: true, DeliveredHDRFormat: "hlg"}, "arib-std-b67", false, true},
		{"as is kept DOVI", transcode.Plan{Video: copied, DeliveredHDRFormat: "dolby_vision"}, "smpte2084", true, true},
		{"as is lost DOVI", transcode.Plan{Video: copied, DeliveredHDRFormat: "dolby_vision"}, "smpte2084", false, false},
		{"stored plan", transcode.Plan{Video: copied, HDRFormat: "dolby_vision"}, "smpte2084", false, true},
	} {
		if err := checkDeliveredHDR(test.plan, test.transfer, test.dovi); (err == nil) != test.ok {
			t.Errorf("%s: err=%v", test.name, err)
		}
	}
}

func TestCheckMain10Output(t *testing.T) {
	main10 := transcode.Plan{Video: transcode.Stream{Action: transcode.ActionTranscode, OutputCodec: "hevc"}, OutputHDR: "hdr10"}
	hlg := main10
	hlg.OutputHDR = "hlg"
	for _, test := range []struct {
		name, pixelFormat, transfer string
		plan                        transcode.Plan
		ok                          bool
	}{
		{"10-bit PQ", "yuv420p10le", "smpte2084", main10, true},
		{"p010 PQ", "p010le", "smpte2084", main10, true},
		{"8-bit", "yuv420p", "smpte2084", main10, false},
		{"wrong transfer", "yuv420p10le", "bt709", main10, false},
		{"missing transfer", "yuv420p10le", "", main10, true},
		{"HLG", "yuv420p10le", "arib-std-b67", hlg, true},
		{"PQ for HLG", "yuv420p10le", "smpte2084", hlg, false},
		{"sdr plan", "yuv420p", "bt709", transcode.Plan{Video: main10.Video}, true},
	} {
		if err := checkMain10Output(test.plan, test.pixelFormat, test.transfer); (err == nil) != test.ok {
			t.Errorf("%s: err=%v", test.name, err)
		}
	}
}

// main10Plan is a 4K HDR10 conversion kept as HEVC Main10.
func main10Plan(sourceHDR string) transcode.Plan {
	return transcode.Plan{Intent: transcode.IntentTranscode,
		Video:     transcode.Stream{Action: transcode.ActionTranscode, SourceCodec: "hevc", OutputCodec: "hevc"},
		Audio:     transcode.Stream{Action: transcode.ActionOmit},
		Subtitle:  transcode.Stream{Action: transcode.ActionOmit},
		HDRFormat: sourceHDR, DeliveredHDRFormat: "hdr10", OutputHDR: "hdr10",
		ExpectedWidth: 3840, ExpectedHeight: 2160, ExpectedFrameRate: 30, OutputLevel: "5.1", LevelCeiling: "5.1"}
}

// A Main10 conversion drops HDR10+ and Dolby Vision data, states its color ahead of the scale, keeps 10-bit
// frames on every graph, and strips a Dolby Vision source's layer before decoding.
func TestLiveMain10TranscodeKeepsTenBitHDR(t *testing.T) {
	frameFilters := "-vf sidedata=mode=delete:type=DYNAMIC_HDR_PLUS,sidedata=mode=delete:type=DOVI_RPU_BUFFER," +
		"sidedata=mode=delete:type=DOVI_METADATA,setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc,"
	for _, test := range []struct {
		name, executor, device, sourceHDR string
		decode                            decodeSite
		build                             hwgraph.Build
		want, absent                      []string
	}{
		{"NVIDIA resident", "nvidia", "0", "hdr10", decodeOnDevice,
			hwgraph.NewBuild([]string{"scale_cuda", "scale_npp"}, []string{"hevc_nvenc"}, nil),
			[]string{"-hwaccel_output_format cuda", frameFilters + "scale_cuda=w='min(iw,3840)':h='min(ih,2160)':" +
				"force_original_aspect_ratio=decrease:force_divisible_by=2:format=p010 -c:v hevc_nvenc",
				"-profile:v main10", "-color_trc smpte2084"},
			[]string{"format=nv12"}},
		{"NVIDIA Dolby Vision source", "nvidia", "0", "dolby_vision", decodeOnDevice,
			hwgraph.NewBuild([]string{"scale_cuda"}, []string{"hevc_nvenc"}, nil),
			[]string{"format=p010 -c:v hevc_nvenc", "-tag:v hvc1 -bsf:v dovi_rpu=strip=1"}, nil},
		{"NVIDIA memory graph", "nvidia", "0", "hdr10", decodeOnDevice,
			hwgraph.NewBuild([]string{"scale"}, []string{"hevc_nvenc"}, nil),
			[]string{frameFilters + "fps=30,scale=w='min(iw,3840)'", "force_divisible_by=2,format=p010le -c:v hevc_nvenc"},
			[]string{"-hwaccel_output_format", "nv12"}},
		{"NVIDIA with an 8-bit-only scaler", "nvidia", "0", "hdr10", decodeOnDevice,
			hwgraph.NewBuild([]string{"scale_npp"}, []string{"hevc_nvenc"}, nil),
			[]string{"force_divisible_by=2,format=p010le -c:v hevc_nvenc"},
			[]string{"scale_npp", "-hwaccel_output_format", "nv12"}},
		{"VAAPI CPU decode", "vaapi", "/dev/dri/renderD128", "hdr10", decodeOnCPU,
			hwgraph.NewBuild([]string{"scale_vaapi"}, []string{"hevc_vaapi"}, nil),
			[]string{"format=p010le,hwupload -c:v hevc_vaapi", "-profile:v main10"}, []string{"nv12"}},
		{"VAAPI memory graph", "vaapi", "/dev/dri/renderD128", "hdr10", decodeOnDevice,
			hwgraph.NewBuild([]string{"scale"}, []string{"hevc_vaapi"}, nil),
			[]string{"format=p010le,hwupload -c:v hevc_vaapi", "-filter_hw_device velvetup"}, []string{"nv12"}},
		{"VideoToolbox resident", "videotoolbox", "", "hdr10", decodeOnDevice,
			hwgraph.NewBuild([]string{"scale_vt"}, []string{"hevc_videotoolbox"}, nil),
			[]string{frameFilters + "scale_vt=", "-c:v hevc_videotoolbox", "-profile:v main10"}, []string{"nv12"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			encoded, err := json.Marshal(main10Plan(test.sourceHDR))
			if err != nil {
				t.Fatal(err)
			}
			ffmpegPath, capturePath := captureFFmpeg(t)
			service := &DeliveryService{config: DeliveryConfig{FFmpegPath: ffmpegPath,
				GraphBuild: func() hwgraph.Build { return test.build }}}
			if err := service.invokeFFmpegExecutor(context.Background(), "input.mp4", t.TempDir(), storage.PlaybackSession{
				Intent: "transcode", Executor: test.executor, ExecutorDevice: test.device, StreamPlanJSON: string(encoded),
			}, test.executor, test.decode); err != nil {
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
			// The input strip is the first -bsf:v, ahead of -i, for a Dolby Vision source alone.
			stripped := strings.Index(command, "-bsf:v dovi_rpu=strip=1") < strings.Index(command, " -i ")
			if stripped != (test.sourceHDR == "dolby_vision") {
				t.Errorf("%s source stripped before -i: %v\n%s", test.sourceHDR, stripped, command)
			}
		})
	}
}

// A Main10 package with 8-bit frames fails validation and marks its device for Main10 alone.
func TestMain10ValidationFailureMarksTheDevice(t *testing.T) {
	root := t.TempDir()
	for name, body := range map[string]string{"media.m3u8": "#EXTM3U\n#EXT-X-MAP:URI=\"init.mp4\"\n",
		"init.mp4": "init", "segment-000000.m4s": "media"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	probe := `{"streams":[{"codec_type":"video","codec_name":"hevc","pix_fmt":"yuv420p","color_transfer":"bt709",` +
		`"width":3840,"height":2160}],"format":{"duration":"2.000","bit_rate":"1000"}}`
	plan := main10Plan("hdr10")
	plan.OutputLevel, plan.LevelCeiling, plan.ExpectedDurationMS = "", "", 2_000
	encoded, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	var marked []string
	service := &DeliveryService{config: DeliveryConfig{FFprobePath: fakeFFprobe(t, "printf '%s' '"+probe+"'"),
		Main10Failed: func(device string) { marked = append(marked, device) }}}
	session := storage.PlaybackSession{Intent: "transcode", Executor: "nvidia", ExecutorDevice: "0",
		StreamPlanJSON: string(encoded)}
	if err := service.validateHLSPackage(context.Background(), root, session, 0); err == nil {
		t.Fatal("an 8-bit Main10 package passed validation")
	}
	if len(marked) != 1 || marked[0] != hardwarestall.DeviceKey("nvidia", "0") {
		t.Fatalf("marked %v", marked)
	}
	// A software session marks nothing.
	marked = nil
	session.Executor, session.ExecutorDevice = "software", ""
	_ = service.validateHLSPackage(context.Background(), root, session, 0)
	if len(marked) != 0 {
		t.Fatalf("software marked %v", marked)
	}
}

func TestOptionalCaptionFailureDoesNotRestartPlayback(t *testing.T) {
	dir := t.TempDir()
	tool := filepath.Join(dir, "ffmpeg")
	marker := filepath.Join(dir, "ran")
	script := "#!/bin/sh\ntouch " + shellQuote(marker) + "\nfor last do :; done\nprintf partial > \"$last\"\nexit 234\n"
	if err := os.WriteFile(tool, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	service := DeliveryService{config: DeliveryConfig{FFmpegPath: tool}}
	session := func(codec string) storage.PlaybackSession {
		raw, err := json.Marshal(transcode.Plan{Video: transcode.Stream{Action: transcode.ActionCopy}, Subtitle: transcode.Stream{Action: transcode.ActionTranscode, SourceCodec: codec, OutputCodec: "webvtt"}})
		if err != nil {
			t.Fatal(err)
		}
		return storage.PlaybackSession{StreamPlanJSON: string(raw)}
	}
	if err := service.extractCaption(t.Context(), "input", dir, session("hdmv_pgs_subtitle")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("legacy bitmap plan launched FFmpeg")
	}
	if err := service.extractCaption(t.Context(), "input", dir, session("subrip")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("text extraction was skipped")
	}
	if _, err := os.Stat(filepath.Join(dir, "captions.vtt")); !os.IsNotExist(err) {
		t.Fatal("partial captions left for publication")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := service.extractCaption(ctx, "input", dir, session("subrip")); !errors.Is(err, context.Canceled) {
		t.Fatalf("lost cancellation: %v", err)
	}
}

type retiredPackageRepository struct{ deliveryRepositoryStub }

func (*retiredPackageRepository) ListRetiredPlaybackPackages(context.Context, time.Time) ([]string, error) {
	return []string{"retired"}, nil
}
func TestRetiredPlaybackPackagePreservesSharedSegments(t *testing.T) {
	root := t.TempDir()
	service := DeliveryService{repository: &retiredPackageRepository{}, config: DeliveryConfig{PersistentRoot: root}}
	retired := filepath.Join(root, "playback", "retired")
	active := filepath.Join(root, "playback", "active")
	for _, dir := range []string{retired, active} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	segment := filepath.Join(active, "segment.m4s")
	if err := os.WriteFile(segment, []byte("live"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(segment, filepath.Join(retired, "segment.m4s")); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := service.removeExpired(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(retired); !os.IsNotExist(err) {
		t.Fatalf("retired directory still present: %v", err)
	}
	if data, err := os.ReadFile(segment); err != nil || string(data) != "live" {
		t.Fatalf("active segment changed: %s %v", data, err)
	}
}

func TestSweepPlaybackStagesRequiresAbandonedLock(t *testing.T) {
	root := t.TempDir()
	stage, err := os.MkdirTemp(root, stagePrefix)
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := os.MkdirTemp(root, "velvet-playback-")
	if err != nil {
		t.Fatal(err)
	}
	lock, err := lockStage(stage)
	if err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(time.Minute)
	sweepPlaybackStages(root, future)
	if _, err := os.Stat(stage); err != nil {
		t.Fatal("deleted a live stage")
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	sweepPlaybackStages(root, time.Now().Add(-time.Minute))
	if _, err := os.Stat(stage); err != nil {
		t.Fatal("deleted a new stage")
	}
	sweepPlaybackStages(root, future)
	if _, err := os.Stat(stage); !os.IsNotExist(err) {
		t.Fatal("abandoned stage survived")
	}
	if _, err := os.Stat(legacy); err != nil {
		t.Fatal("removed a legacy stage")
	}
}
