package playback

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/generatedassets"
	"github.com/Velvet-Project/velvet-server/internal/hwgraph"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// directPlayCatalog is one scene with one presentation and the given
// renditions, each on an available local replica. It also stands in for the
// direct-play memory, the plan recorder, and the session store.
type directPlayCatalog struct {
	presentation storage.Presentation
	renditions   []storage.Rendition

	mu         sync.Mutex
	failures   map[string]map[storage.DirectPlayFailureKey]string
	recorded   []storage.PlaybackPlanRecord
	sessions   int
	recordedAt []time.Time
}

func (catalog *directPlayCatalog) GetCanonicalSceneGraph(context.Context, string) (storage.CanonicalSceneGraph, error) {
	graphs := make([]storage.RenditionGraph, 0, len(catalog.renditions))
	for _, rendition := range catalog.renditions {
		graphs = append(graphs, storage.RenditionGraph{Rendition: rendition, Availability: storage.BlobAvailability{
			BlobID: rendition.BlobID, SHA256: "sha-" + rendition.ID,
			AvailableLocations: []storage.AvailableLocation{{ID: "location-" + rendition.ID, SourceID: "source",
				SourceName: "Source", SourceKind: storage.LibrarySourceKindFilesystem, SourceEnabled: true, Available: true}},
		}})
	}
	return storage.CanonicalSceneGraph{Scene: storage.Scene{ID: "scene", LibraryID: "library"},
		Editions: []storage.EditionGraph{{Edition: storage.Edition{ID: "edition"},
			Presentations: []storage.PresentationGraph{{Presentation: catalog.presentation, Renditions: graphs}}}}}, nil
}

func (catalog *directPlayCatalog) ActiveDirectPlayFailures(_ context.Context, deviceKey string, _ time.Time) ([]storage.DirectPlayFailureKey, error) {
	catalog.mu.Lock()
	defer catalog.mu.Unlock()
	keys := make([]storage.DirectPlayFailureKey, 0)
	for key := range catalog.failures[deviceKey] {
		keys = append(keys, key)
	}
	return keys, nil
}

var (
	_ DirectPlayMemory = (*directPlayCatalog)(nil)
	_ PlanRecorder     = (*directPlayCatalog)(nil)
)

func (catalog *directPlayCatalog) RecordDirectPlayFailure(_ context.Context, _ string, deviceKey string,
	key storage.DirectPlayFailureKey, reason string, now time.Time) error {
	catalog.mu.Lock()
	defer catalog.mu.Unlock()
	if catalog.failures == nil {
		catalog.failures = map[string]map[storage.DirectPlayFailureKey]string{}
	}
	if catalog.failures[deviceKey] == nil {
		catalog.failures[deviceKey] = map[storage.DirectPlayFailureKey]string{}
	}
	catalog.failures[deviceKey][key] = reason
	catalog.recordedAt = append(catalog.recordedAt, now)
	return nil
}

func (catalog *directPlayCatalog) RecordPlaybackPlan(_ context.Context, record storage.PlaybackPlanRecord) error {
	catalog.mu.Lock()
	defer catalog.mu.Unlock()
	catalog.recorded = append(catalog.recorded, record)
	return nil
}

func (catalog *directPlayCatalog) CreatePlaybackSession(_ context.Context, params storage.CreatePlaybackSessionParams) (storage.PlaybackSession, error) {
	catalog.mu.Lock()
	defer catalog.mu.Unlock()
	catalog.sessions++
	return storage.PlaybackSession{ID: "session-" + params.RenditionID}, nil
}

func (catalog *directPlayCatalog) FailPlaybackSession(context.Context, string) error { return nil }

type noAccelerators struct{}

func (noAccelerators) GeneratedAssetCapabilities(context.Context) ([]generatedassets.Capability, error) {
	return nil, nil
}

type startedDelivery struct{}

func (startedDelivery) Start(context.Context, string) error { return nil }

func vrPresentation() storage.Presentation {
	return storage.Presentation{ID: "presentation", Kind: "vr180", Projection: "equirectangular_180",
		StereoLayout: "side_by_side", HorizontalFOV: 180, VerticalFOV: 180}
}

func hevc8K(id string) storage.Rendition {
	return storage.Rendition{ID: id, BlobID: "blob-" + id, Container: "mov,mp4,m4a,3gp,3g2,mj2", VideoCodec: "hevc",
		AudioCodec: "aac", Width: 8192, Height: 4096, Bitrate: 90_000_000, DurationMS: 60_000, FrameRate: "60/1",
		VideoProfile: "Main 10", VideoLevel: "183", BitDepth: 10}
}

func webCapabilities(maxWidth, maxHeight int64, codecs ...string) ClientCapabilities {
	return ClientCapabilities{Containers: []string{"mp4", "mov", "hls", "fmp4"}, VideoCodecs: codecs,
		AudioCodecs: []string{"aac"}, SubtitleFormats: []string{"webvtt"},
		Projections:   []string{"rectilinear", "equirectangular_180", "equirectangular_360"},
		StereoLayouts: []string{"mono", "side_by_side", "top_bottom"}, VRViewModes: []string{"viewport_2d"},
		MaxWidth: maxWidth, MaxHeight: maxHeight, MaxBitrate: 200_000_000, AllowRemux: true, AllowTranscode: true}
}

const testOwner = "0000000000000000000000000000000000000000000000000000000000000001"

func newDirectPlayService(catalog *directPlayCatalog) *Service {
	service := New(catalog, noAccelerators{})
	service.SetDelivery(startedDelivery{})
	return service
}

func TestPlannerPrefersDirectThenRemuxThenAudioOnlyBeforeVideoTranscodeAcrossRenditions(t *testing.T) {
	flat := storage.Presentation{ID: "presentation", Kind: "flat", Projection: "rectilinear", StereoLayout: "mono"}
	videoTranscode := storage.Rendition{ID: "a-video", BlobID: "blob-a", Container: "mp4", VideoCodec: "av1",
		AudioCodec: "aac", Width: 3840, Height: 2160, Bitrate: 20_000_000}
	audioOnly := storage.Rendition{ID: "b-audio", BlobID: "blob-b", Container: "mp4", VideoCodec: "h264",
		AudioCodec: "dts", Width: 1920, Height: 1080, Bitrate: 8_000_000}
	remux := storage.Rendition{ID: "c-remux", BlobID: "blob-c", Container: "matroska,webm", VideoCodec: "h264",
		AudioCodec: "aac", Width: 1280, Height: 720, Bitrate: 4_000_000}
	direct := storage.Rendition{ID: "d-direct", BlobID: "blob-d", Container: "mp4", VideoCodec: "h264",
		AudioCodec: "aac", Width: 854, Height: 480, Bitrate: 2_000_000}
	capabilities := webCapabilities(3840, 2160, "h264")
	for _, test := range []struct {
		name       string
		renditions []storage.Rendition
		want       string
		intent     Intent
	}{
		{"direct beats taller remux, audio-only and transcode", []storage.Rendition{videoTranscode, audioOnly, remux, direct}, "d-direct", IntentDirect},
		{"remux beats taller audio-only and transcode", []storage.Rendition{videoTranscode, audioOnly, remux}, "c-remux", IntentRemux},
		{"audio-only beats taller video transcode", []storage.Rendition{videoTranscode, audioOnly}, "b-audio", IntentTranscode},
	} {
		t.Run(test.name, func(t *testing.T) {
			catalog := &directPlayCatalog{presentation: flat, renditions: test.renditions}
			plan, err := newDirectPlayService(catalog).Resolve(context.Background(), "scene",
				Request{ClientXRMode: "theater", Capabilities: capabilities})
			if err != nil || plan.Rendition.ID != test.want || plan.Intent != test.intent {
				t.Fatalf("selected %s/%s, want %s/%s (err=%v)", plan.Rendition.ID, plan.Intent, test.want, test.intent, err)
			}
		})
	}
}

func TestPlannerDirectPlaysUnknownClientSizeAndNeverTranscodesForIt(t *testing.T) {
	catalog := &directPlayCatalog{presentation: vrPresentation(), renditions: []storage.Rendition{hevc8K("r8k")}}
	plan, err := newDirectPlayService(catalog).Resolve(context.Background(), "scene",
		Request{ClientXRMode: "theater", Capabilities: webCapabilities(0, 0, "h264", "hevc")})
	if err != nil || plan.Intent != IntentDirect || plan.Streams.Video.Action != transcode.ActionCopy {
		t.Fatalf("unknown size did not direct play: %#v err=%v", plan, err)
	}
}

func TestPlannerAutoPicksTheLargestVersionWithinTheDeclaredHEVCLevel(t *testing.T) {
	large, small := hevc8K("8k"), hevc8K("4k")
	small.Width, small.Height = 4096, 2048
	catalog := &directPlayCatalog{presentation: vrPresentation(), renditions: []storage.Rendition{large, small}}
	service := newDirectPlayService(catalog)
	capabilities := webCapabilities(8192, 8192, "h264", "hevc")
	for _, test := range []struct {
		level int64
		want  string
	}{{60, small.ID}, {61, large.ID}} {
		capabilities.MaxHEVCLevel = test.level
		plan, err := service.Resolve(context.Background(), "scene", Request{ClientXRMode: "theater", Capabilities: capabilities})
		if err != nil || plan.Rendition.ID != test.want || plan.Intent != IntentDirect {
			t.Fatalf("level %d selected %s/%s, want %s/direct (err=%v)", test.level, plan.Rendition.ID, plan.Intent, test.want, err)
		}
	}
}

func TestPlannerChecksTheHEVCLevelAtTheNominalFrameRate(t *testing.T) {
	large, small := hevc8K("8k"), hevc8K("4k")
	large.FrameRate, large.NominalFrameRate = "30/1", "60/1"
	small.Width, small.Height = 4096, 2048
	catalog := &directPlayCatalog{presentation: vrPresentation(), renditions: []storage.Rendition{large, small}}
	capabilities := webCapabilities(8192, 8192, "h264", "hevc")
	capabilities.MaxHEVCLevel = 60
	plan, err := newDirectPlayService(catalog).Resolve(context.Background(), "scene",
		Request{ClientXRMode: "theater", Capabilities: capabilities})
	if err != nil || plan.Rendition.ID != small.ID || plan.Intent != IntentDirect {
		t.Fatalf("selected %s/%s, want %s/direct (err=%v)", plan.Rendition.ID, plan.Intent, small.ID, err)
	}
}

func TestPlannerRecordsSpecificReasonsForVRTranscodes(t *testing.T) {
	catalog := &directPlayCatalog{presentation: vrPresentation(), renditions: []storage.Rendition{hevc8K("r8k")}}
	plan, err := newDirectPlayService(catalog).Resolve(context.Background(), "scene",
		Request{ClientXRMode: "theater", Capabilities: webCapabilities(4096, 2160, "h264", "hevc")})
	if err != nil || plan.Intent != IntentTranscode || !slices.Contains(plan.ReasonCodes, transcode.ReasonResolutionExceedsClient) {
		t.Fatalf("VR transcode reason missing: %#v err=%v", plan.ReasonCodes, err)
	}
	if slices.Contains(plan.ReasonCodes, "eligible_hardware_selected") && plan.Executor.Preferred == "software" {
		t.Fatalf("software executor reported as hardware: %#v", plan)
	}
}

func TestPlannerAudioOnlyConversionDoesNotClaimHardware(t *testing.T) {
	flat := storage.Presentation{ID: "presentation", Kind: "flat", Projection: "rectilinear", StereoLayout: "mono"}
	catalog := &directPlayCatalog{presentation: flat, renditions: []storage.Rendition{{ID: "r", BlobID: "b",
		Container: "mp4", VideoCodec: "h264", AudioCodec: "dts", Width: 1920, Height: 1080, Bitrate: 8_000_000}}}
	plan, err := newDirectPlayService(catalog).Resolve(context.Background(), "scene",
		Request{ClientXRMode: "theater", Capabilities: webCapabilities(1920, 1080, "h264")})
	if err != nil || plan.Executor.Preferred != "none" || slices.Contains(plan.ReasonCodes, "eligible_hardware_selected") ||
		slices.Contains(plan.ReasonCodes, "eligible_hardware_unavailable") {
		t.Fatalf("audio-only conversion claimed an executor: %#v err=%v", plan, err)
	}
}

func TestPlannerDerived2DNamesProjectionOrEyeConversion(t *testing.T) {
	for _, test := range []struct {
		name         string
		presentation storage.Presentation
		want         string
	}{
		{"projection", vrPresentation(), transcode.ReasonProjectionConversion},
		{"eye", storage.Presentation{ID: "presentation", Kind: "flat", Projection: "rectilinear", StereoLayout: "side_by_side"},
			transcode.ReasonEyeConversion},
	} {
		t.Run(test.name, func(t *testing.T) {
			rendition := hevc8K("r")
			rendition.Width, rendition.Height = 3840, 1920
			catalog := &directPlayCatalog{presentation: test.presentation, renditions: []storage.Rendition{rendition}}
			capabilities := webCapabilities(3840, 2160, "h264", "hevc")
			capabilities.VRViewModes = nil
			plan, err := newDirectPlayService(catalog).Resolve(context.Background(), "scene", Request{ClientXRMode: "theater", Capabilities: capabilities})
			if err != nil || plan.Presentation.ViewMode != ViewModeDerived2D || !slices.Contains(plan.ReasonCodes, test.want) {
				t.Fatalf("derived plan reasons %v (mode %s, err %v), want %s", plan.ReasonCodes, plan.Presentation.ViewMode, err, test.want)
			}
		})
	}
}

func TestDirectPlayFailedPlansNextOptionAndIsRememberedForThatDeviceOnly(t *testing.T) {
	catalog := &directPlayCatalog{presentation: vrPresentation(), renditions: []storage.Rendition{hevc8K("r8k")}}
	service := newDirectPlayService(catalog)
	ctx := context.Background()
	direct := Request{ClientXRMode: "theater", RenditionID: "r8k", DeviceKey: "device-a", OwnerSubjectDigest: testOwner, Capabilities: webCapabilities(8192, 8192, "h264", "hevc")}

	first, err := service.Resolve(ctx, "scene", direct)
	if err != nil || first.Intent != IntentDirect {
		t.Fatalf("first plan was not direct: %#v err=%v", first, err)
	}

	failed := direct
	failed.DirectPlayFailed = &DirectPlayFailure{Reason: DirectPlayFailedDecodeError}
	// A browser re-asks declaring the H.264 level it decodes.
	failed.Capabilities.MaxH264Level = 52
	fallback, err := service.Resolve(ctx, "scene", failed)
	if err != nil || fallback.Streams.Video.Action != transcode.ActionTranscode ||
		!slices.Contains(fallback.ReasonCodes, transcode.ReasonClientRequested) ||
		!slices.Contains(fallback.ReasonCodes, ReasonDirectPlayFailedReported) {
		t.Fatalf("fallback did not convert the video: %#v err=%v", fallback, err)
	}
	if fallback.Streams.ExpectedWidth > 4096 {
		t.Fatalf("fallback conversion is not decodable H.264: %dx%d", fallback.Streams.ExpectedWidth, fallback.Streams.ExpectedHeight)
	}

	again, err := service.Resolve(ctx, "scene", direct)
	if err != nil || again.Streams.Video.Action != transcode.ActionTranscode ||
		!slices.Contains(again.ReasonCodes, ReasonDirectPlayFailureRemembered) {
		t.Fatalf("remembered failure was not planned first: %#v err=%v", again, err)
	}
	if len(catalog.recordedAt) != 1 {
		t.Fatalf("recorded %d failures, want 1", len(catalog.recordedAt))
	}

	otherDevice := direct
	otherDevice.DeviceKey = "device-b"
	other, err := service.Resolve(ctx, "scene", otherDevice)
	if err != nil || other.Intent != IntentDirect {
		t.Fatalf("a remembered failure blocked another device: %#v err=%v", other, err)
	}
	anonymous := direct
	anonymous.DeviceKey = ""
	unknown, err := service.Resolve(ctx, "scene", anonymous)
	if err != nil || unknown.Intent != IntentDirect {
		t.Fatalf("a remembered failure blocked a request without a device: %#v err=%v", unknown, err)
	}
}

func TestDirectPlayFailureMatchesCodecProfileAndSizeBucketNotTheRendition(t *testing.T) {
	sibling := hevc8K("other-8k")
	sibling.BlobID = "blob-other"
	smaller := hevc8K("r4k")
	smaller.Width, smaller.Height, smaller.VideoLevel = 3840, 1920, "153"
	catalog := &directPlayCatalog{presentation: vrPresentation(), renditions: []storage.Rendition{hevc8K("r8k"), sibling, smaller}}
	service := newDirectPlayService(catalog)
	ctx := context.Background()
	failed := Request{ClientXRMode: "theater", RenditionID: "r8k", DeviceKey: "device-a", OwnerSubjectDigest: testOwner, Capabilities: webCapabilities(8192, 8192, "h264", "hevc"),
		DirectPlayFailed: &DirectPlayFailure{Reason: DirectPlayFailedStalled}}
	if _, err := service.Resolve(ctx, "scene", failed); err != nil {
		t.Fatal(err)
	}
	same, err := service.Resolve(ctx, "scene", Request{ClientXRMode: "theater", RenditionID: "other-8k", DeviceKey: "device-a", OwnerSubjectDigest: testOwner,
		Capabilities: webCapabilities(8192, 8192, "h264", "hevc")})
	if err != nil || same.Streams.Video.Action != transcode.ActionTranscode {
		t.Fatalf("same codec/profile/size was not blocked: %#v err=%v", same, err)
	}
	different, err := service.Resolve(ctx, "scene", Request{ClientXRMode: "theater", RenditionID: "r4k", DeviceKey: "device-a", OwnerSubjectDigest: testOwner,
		Capabilities: webCapabilities(8192, 8192, "h264", "hevc")})
	if err != nil || different.Intent != IntentDirect {
		t.Fatalf("a smaller bucket was blocked: %#v err=%v", different, err)
	}
	unrestricted, err := service.Resolve(ctx, "scene", Request{ClientXRMode: "theater", DeviceKey: "device-a", OwnerSubjectDigest: testOwner,
		Capabilities: webCapabilities(8192, 8192, "h264", "hevc")})
	if err != nil || unrestricted.Rendition.ID != "r4k" || unrestricted.Intent != IntentDirect {
		t.Fatalf("planner did not prefer the playable rendition: %s/%s err=%v", unrestricted.Rendition.ID, unrestricted.Intent, err)
	}
}

func TestDirectPlayProbeVerdictsConvertOnlyThisSession(t *testing.T) {
	catalog := &directPlayCatalog{presentation: vrPresentation(), renditions: []storage.Rendition{hevc8K("r8k")}}
	service := newDirectPlayService(catalog)
	ctx := context.Background()
	for reason, code := range map[string]string{
		DirectPlayFailedNotSmooth:   transcode.ReasonClientRequested,
		DirectPlayFailedUnsupported: transcode.ReasonVideoProfileOrLevelUnsupported,
	} {
		plan, err := service.Resolve(ctx, "scene", Request{ClientXRMode: "theater", RenditionID: "r8k", DeviceKey: "device-a", OwnerSubjectDigest: testOwner,
			Capabilities: webCapabilities(8192, 8192, "h264", "hevc"), DirectPlayFailed: &DirectPlayFailure{Reason: reason}})
		if err != nil || plan.Streams.Video.Action != transcode.ActionTranscode || !slices.Contains(plan.ReasonCodes, code) {
			t.Fatalf("%s: %#v err=%v", reason, plan.ReasonCodes, err)
		}
	}
	if len(catalog.recordedAt) != 0 {
		t.Fatalf("a probe verdict was remembered as a failure")
	}
}

func TestDirectPlayFailedRejectsUnknownReasonAndMissingRendition(t *testing.T) {
	catalog := &directPlayCatalog{presentation: vrPresentation(), renditions: []storage.Rendition{hevc8K("r8k")}}
	service := newDirectPlayService(catalog)
	for _, request := range []Request{
		{RenditionID: "r8k", Capabilities: webCapabilities(8192, 8192, "hevc", "h264"), DirectPlayFailed: &DirectPlayFailure{Reason: "bored"}},
		{Capabilities: webCapabilities(8192, 8192, "hevc", "h264"), DirectPlayFailed: &DirectPlayFailure{Reason: DirectPlayFailedStalled}},
	} {
		if _, err := service.Resolve(context.Background(), "scene", request); err != ErrInvalidRequest {
			t.Fatalf("request %#v err=%v, want invalid", request.DirectPlayFailed, err)
		}
	}
}

func TestPlannerRecordsDeliveryClassForAdminShare(t *testing.T) {
	catalog := &directPlayCatalog{presentation: vrPresentation(), renditions: []storage.Rendition{hevc8K("r8k")}}
	service := newDirectPlayService(catalog)
	ctx := context.Background()
	if _, err := service.Resolve(ctx, "scene", Request{ClientXRMode: "theater", Capabilities: webCapabilities(8192, 8192, "h264", "hevc")}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Resolve(ctx, "scene", Request{ClientXRMode: "theater", Capabilities: webCapabilities(4096, 2160, "h264", "hevc")}); err != nil {
		t.Fatal(err)
	}
	if len(catalog.recorded) != 2 || catalog.recorded[0].DeliveryClass != storage.PlaybackDeliveryDirect ||
		catalog.recorded[1].DeliveryClass != storage.PlaybackDeliveryVideoTranscode || !catalog.recorded[1].Immersive ||
		!slices.Contains(catalog.recorded[1].ReasonCodes, transcode.ReasonResolutionExceedsClient) {
		t.Fatalf("recorded plans: %#v", catalog.recorded)
	}
	for _, reason := range catalog.recorded[1].ReasonCodes {
		if reason == "local_replica_selected" {
			t.Fatalf("recorded a descriptive reason as a transcode reason: %v", catalog.recorded[1].ReasonCodes)
		}
	}
}

func TestDirectPlayMemoryKeepsOnlyDecodeErrorsAndStallsOfInspectedFiles(t *testing.T) {
	uninspected := hevc8K("plain")
	uninspected.VideoProfile, uninspected.VideoLevel = "", ""
	for _, test := range []struct {
		name      string
		rendition storage.Rendition
		reason    string
		remember  bool
	}{
		{"decode error", hevc8K("r"), DirectPlayFailedDecodeError, true},
		{"decoder stall", hevc8K("r"), DirectPlayFailedStalled, true},
		{"slow first frame", hevc8K("r"), DirectPlayFailedNoFirstFrame, false},
		{"clock-only stall", hevc8K("r"), DirectPlayFailedStalledUnverified, false},
		{"not inspected", uninspected, DirectPlayFailedDecodeError, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			catalog := &directPlayCatalog{presentation: vrPresentation(), renditions: []storage.Rendition{test.rendition}}
			plan, err := newDirectPlayService(catalog).Resolve(context.Background(), "scene", Request{ClientXRMode: "theater",
				RenditionID: test.rendition.ID, DeviceKey: "device-a", OwnerSubjectDigest: testOwner,
				Capabilities:     webCapabilities(4096, 2160, "h264", "hevc"),
				DirectPlayFailed: &DirectPlayFailure{Reason: test.reason}})
			if err != nil || plan.Streams.Video.Action != transcode.ActionTranscode {
				t.Fatalf("this session was not converted: %#v err=%v", plan.ReasonCodes, err)
			}
			if remembered := len(catalog.recordedAt) == 1; remembered != test.remember {
				t.Fatalf("remembered = %t, want %t", remembered, test.remember)
			}
		})
	}
}

func TestDirectPlayFailureOfAnUnplayableRequestIsNotRemembered(t *testing.T) {
	catalog := &directPlayCatalog{presentation: vrPresentation(), renditions: []storage.Rendition{hevc8K("r")}}
	capabilities := webCapabilities(4096, 2160, "h264", "hevc")
	capabilities.AllowTranscode = false
	_, err := newDirectPlayService(catalog).Resolve(context.Background(), "scene", Request{ClientXRMode: "theater",
		RenditionID: "r", DeviceKey: "device-a", OwnerSubjectDigest: testOwner, Capabilities: capabilities,
		DirectPlayFailed: &DirectPlayFailure{Reason: DirectPlayFailedDecodeError}})
	if err != ErrNoPlayableRendition || len(catalog.recordedAt) != 0 {
		t.Fatalf("err=%v remembered=%d", err, len(catalog.recordedAt))
	}
}

type nvidiaAccelerator struct{}

func (nvidiaAccelerator) GeneratedAssetCapabilities(context.Context) ([]generatedassets.Capability, error) {
	return []generatedassets.Capability{{Key: "nvidia-0", Backend: "nvidia", Operation: "transcode", Packaged: true,
		Visible: true, Usable: true, Healthy: true, Eligible: true, RuntimeSelector: "0"}}, nil
}

func hdr10Rendition(id string) storage.Rendition {
	rendition := hevc8K(id)
	rendition.Width, rendition.Height, rendition.HDRFormat = 3840, 2160, "hdr10"
	return rendition
}

func TestColorsLookWrongToneMapsThisSessionAndIsRememberedForTheDevice(t *testing.T) {
	flat := storage.Presentation{ID: "presentation", Kind: "flat", Projection: "rectilinear", StereoLayout: "mono"}
	uninspected := hdr10Rendition("hdr")
	uninspected.VideoProfile, uninspected.VideoLevel = "", ""
	catalog := &directPlayCatalog{presentation: flat, renditions: []storage.Rendition{uninspected}}
	service := newDirectPlayService(catalog)
	ctx := context.Background()
	capabilities := webCapabilities(3840, 2160, "h264", "hevc")
	capabilities.HDRFormats = []string{"hdr10"}
	request := Request{ClientXRMode: "theater", RenditionID: "hdr", DeviceKey: "device-a",
		OwnerSubjectDigest: testOwner, Capabilities: capabilities}

	direct, err := service.Resolve(ctx, "scene", request)
	if err != nil || direct.Intent != IntentDirect {
		t.Fatalf("HDR10 the browser decodes was not direct: %#v err=%v", direct.ReasonCodes, err)
	}
	wrong := request
	wrong.DirectPlayFailed = &DirectPlayFailure{Reason: DirectPlayFailedHDRDisplay}
	toneMapped, err := service.Resolve(ctx, "scene", wrong)
	if err != nil || !toneMapped.Streams.ToneMapHDR ||
		!slices.Contains(toneMapped.ReasonCodes, transcode.ReasonClientRequested) ||
		!slices.Contains(toneMapped.ReasonCodes, transcode.ReasonHDRUnsupported) {
		t.Fatalf("colors-look-wrong did not tone-map: %#v err=%v", toneMapped.ReasonCodes, err)
	}
	if len(catalog.recordedAt) != 1 {
		t.Fatalf("hdr_display remembered %d times, want 1 (even for an uninspected file)", len(catalog.recordedAt))
	}
	later, err := service.Resolve(ctx, "scene", request)
	if err != nil || !later.Streams.ToneMapHDR || !slices.Contains(later.ReasonCodes, ReasonDirectPlayFailureRemembered) {
		t.Fatalf("a later session did not tone-map: %#v err=%v", later.ReasonCodes, err)
	}
	otherDevice := request
	otherDevice.DeviceKey = "device-b"
	if other, err := service.Resolve(ctx, "scene", otherDevice); err != nil || other.Intent != IntentDirect {
		t.Fatalf("another device was tone-mapped: %#v err=%v", other.ReasonCodes, err)
	}
	hlg := hdr10Rendition("hlg")
	hlg.HDRFormat = "hlg"
	catalog.renditions = []storage.Rendition{hlg}
	hlgCapabilities := capabilities
	hlgCapabilities.HDRFormats = []string{"hlg"}
	if other, err := service.Resolve(ctx, "scene", Request{ClientXRMode: "theater", RenditionID: "hlg",
		DeviceKey: "device-a", OwnerSubjectDigest: testOwner, Capabilities: hlgCapabilities}); err != nil ||
		other.Intent != IntentDirect {
		t.Fatalf("another HDR format was tone-mapped: %#v err=%v", other.ReasonCodes, err)
	}
}

func TestHardwareConversionStaysWithinH264Level52(t *testing.T) {
	vp9 := hevc8K("r")
	vp9.VideoCodec = "vp9"
	catalog := &directPlayCatalog{presentation: vrPresentation(), renditions: []storage.Rendition{vp9}}
	service := New(catalog, nvidiaAccelerator{})
	service.SetDelivery(startedDelivery{})
	capabilities := webCapabilities(8192, 8192, "h264")
	capabilities.MaxH264Level = 62
	plan, err := service.Resolve(context.Background(), "scene", Request{ClientXRMode: "theater", Capabilities: capabilities})
	if err != nil || plan.Executor.Preferred != "nvidia" || plan.Streams.OutputLevel == "" ||
		plan.Streams.OutputLevel > "5.2" || plan.Streams.ExpectedWidth > 4096 {
		t.Fatalf("hardware plan %s %dx%d level %q err=%v", plan.Executor.Preferred, plan.Streams.ExpectedWidth,
			plan.Streams.ExpectedHeight, plan.Streams.OutputLevel, err)
	}
	software, err := newDirectPlayService(catalog).Resolve(context.Background(), "scene",
		Request{ClientXRMode: "theater", Capabilities: capabilities})
	if err != nil || software.Streams.OutputLevel <= "5.2" {
		t.Fatalf("a software conversion lost its declared 6.x envelope: %q err=%v", software.Streams.OutputLevel, err)
	}
}

func TestPlannerCountsCopiedAudioAtItsInspectedBitrate(t *testing.T) {
	rendition := hevc8K("r")
	rendition.AudioCodec, rendition.AudioBitrate = "dts", 4_500_000
	catalog := &directPlayCatalog{presentation: vrPresentation(), renditions: []storage.Rendition{rendition}}
	capabilities := webCapabilities(4096, 2160, "h264")
	capabilities.AudioCodecs = []string{"aac", "dts"}
	capabilities.PolicyMaxBitrate = 20_000_000
	plan, err := newDirectPlayService(catalog).Resolve(context.Background(), "scene",
		Request{ClientXRMode: "theater", Capabilities: capabilities})
	if err != nil || plan.Streams.Audio.Action != transcode.ActionCopy || plan.Streams.ExpectedAudioBitrate != 4_500_000 ||
		plan.Streams.ExpectedBitrate+plan.Streams.ExpectedAudioBitrate > 20_000_000 {
		t.Fatalf("audio %s %d + video %d err=%v", plan.Streams.Audio.Action, plan.Streams.ExpectedAudioBitrate,
			plan.Streams.ExpectedBitrate, err)
	}
}

func TestPlannerNamesTheBudgetWhenNoRenditionCanFitItsAudio(t *testing.T) {
	rendition := hevc8K("r")
	rendition.Width, rendition.Height, rendition.AudioCodec, rendition.AudioBitrate = 3840, 2160, "eac3", 1_536_000
	catalog := &directPlayCatalog{presentation: vrPresentation(), renditions: []storage.Rendition{rendition}}
	capabilities := webCapabilities(4096, 2160, "h264")
	capabilities.AudioCodecs = []string{"eac3"}
	capabilities.PolicyMaxBitrate = 1_000_000
	_, err := newDirectPlayService(catalog).Resolve(context.Background(), "scene",
		Request{ClientXRMode: "theater", Capabilities: capabilities})
	if !errors.Is(err, ErrBitrateBudget) {
		t.Fatalf("err = %v, want the bitrate budget", err)
	}
	if catalog.sessions != 0 {
		t.Fatal("a plan that would be revoked at once was created")
	}
}

func TestColorsLookWrongOnANonHDRSourceIsNeverRemembered(t *testing.T) {
	flat := storage.Presentation{ID: "presentation", Kind: "flat", Projection: "rectilinear", StereoLayout: "mono"}
	rendition := hevc8K("sdr")
	rendition.Width, rendition.Height = 3840, 2160
	catalog := &directPlayCatalog{presentation: flat, renditions: []storage.Rendition{rendition}}
	plan, err := newDirectPlayService(catalog).Resolve(context.Background(), "scene", Request{ClientXRMode: "theater",
		RenditionID: "sdr", DeviceKey: "device-a", OwnerSubjectDigest: testOwner,
		Capabilities:     webCapabilities(3840, 2160, "h264", "hevc"),
		DirectPlayFailed: &DirectPlayFailure{Reason: DirectPlayFailedHDRDisplay}})
	if err != nil || plan.Streams.Video.Action != transcode.ActionTranscode {
		t.Fatalf("this session was not converted: %#v err=%v", plan.ReasonCodes, err)
	}
	if len(catalog.recordedAt) != 0 {
		t.Fatal("hdr_display on a non-HDR source was stored as a video-copy failure")
	}
}

type videoToolboxAccelerator struct{}

func (videoToolboxAccelerator) GeneratedAssetCapabilities(context.Context) ([]generatedassets.Capability, error) {
	return []generatedassets.Capability{{Key: "videotoolbox", Backend: "videotoolbox", Operation: "transcode",
		Packaged: true, Visible: true, Usable: true, Healthy: true, Eligible: true}}, nil
}

func TestHardwareEncoderWithoutTheLevelFallsBackToSoftware(t *testing.T) {
	vp9 := hevc8K("r")
	vp9.VideoCodec, vp9.Width, vp9.Height, vp9.Bitrate = "vp9", 640, 360, 1_000_000
	catalog := &directPlayCatalog{presentation: storage.Presentation{ID: "presentation", Kind: "flat",
		Projection: "rectilinear", StereoLayout: "mono"}, renditions: []storage.Rendition{vp9}}
	service := New(catalog, videoToolboxAccelerator{})
	service.SetDelivery(startedDelivery{})
	capabilities := webCapabilities(640, 360, "h264")
	capabilities.MaxH264Level = 21
	capabilities.MaxBitrate = 2_000_000
	plan, err := service.Resolve(context.Background(), "scene", Request{ClientXRMode: "theater", Capabilities: capabilities})
	if err != nil || plan.Executor.Preferred != "software" {
		t.Fatalf("VideoToolbox cannot name level 2.1, yet the plan used %q (err=%v)", plan.Executor.Preferred, err)
	}
	capabilities.MaxH264Level = 52
	plan, err = service.Resolve(context.Background(), "scene", Request{ClientXRMode: "theater", Capabilities: capabilities})
	if err != nil || plan.Executor.Preferred != "videotoolbox" || plan.Streams.OutputLevel < "3.0" {
		t.Fatalf("VideoToolbox plan %q at %q (err=%v)", plan.Executor.Preferred, plan.Streams.OutputLevel, err)
	}
}

func TestPlannerNamesTheClientCapAndLetsOtherRejectionsWin(t *testing.T) {
	budgeted := hevc8K("budget")
	budgeted.Width, budgeted.Height, budgeted.AudioCodec, budgeted.AudioBitrate = 3840, 2160, "eac3", 1_536_000
	capabilities := webCapabilities(4096, 2160, "h264")
	capabilities.AudioCodecs = []string{"eac3"}
	capabilities.MaxBitrate = 1_000_000
	catalog := &directPlayCatalog{presentation: vrPresentation(), renditions: []storage.Rendition{budgeted}}
	_, err := newDirectPlayService(catalog).Resolve(context.Background(), "scene",
		Request{ClientXRMode: "theater", Capabilities: capabilities})
	var budget *BitrateBudgetError
	if !errors.As(err, &budget) || budget.Reason != transcode.ReasonBitrateExceedsClient {
		t.Fatalf("err = %v, want the client's cap named", err)
	}
	unplayable := hevc8K("dts")
	unplayable.BlobID, unplayable.AudioCodec = "blob-dts", "dts"
	catalog.renditions = []storage.Rendition{budgeted, unplayable}
	_, err = newDirectPlayService(catalog).Resolve(context.Background(), "scene",
		Request{ClientXRMode: "theater", Capabilities: capabilities})
	if !errors.Is(err, ErrNoPlayableRendition) || errors.Is(err, ErrBitrateBudget) {
		t.Fatalf("one budget rejection among others won the answer: %v", err)
	}
}

func TestPlannerToneMapsDolbyVisionProfile7WithAnUnverifiableBaseLayer(t *testing.T) {
	flat := storage.Presentation{ID: "presentation", Kind: "flat", Projection: "rectilinear", StereoLayout: "mono"}
	rendition := hdr10Rendition("dv7")
	rendition.HDRFormat, rendition.DolbyVisionProfile, rendition.DolbyVisionCompatibility = "dolby_vision", 7, 6
	catalog := &directPlayCatalog{presentation: flat, renditions: []storage.Rendition{rendition}}
	capabilities := webCapabilities(3840, 2160, "h264", "hevc")
	capabilities.HDRFormats = []string{"hdr10", "dolby_vision"}
	plan, err := newDirectPlayService(catalog).Resolve(context.Background(), "scene",
		Request{ClientXRMode: "theater", Capabilities: capabilities})
	if err != nil || !plan.Streams.ToneMapHDR || plan.Intent == IntentDirect {
		t.Fatalf("dual-layer Dolby Vision 7 was copied: %#v err=%v", plan.ReasonCodes, err)
	}
}

func TestPlannerPlaysDolbyVisionProfile7BaseLayerWhenTheTransferIsKnown(t *testing.T) {
	flat := storage.Presentation{ID: "presentation", Kind: "flat", Projection: "rectilinear", StereoLayout: "mono"}
	rendition := hdr10Rendition("dv7")
	rendition.HDRFormat, rendition.DolbyVisionProfile, rendition.DolbyVisionCompatibility = "dolby_vision", 7, 6
	rendition.Colour.Transfer = "smpte2084"
	catalog := &directPlayCatalog{presentation: flat, renditions: []storage.Rendition{rendition}}
	capabilities := webCapabilities(3840, 2160, "h264", "hevc")
	capabilities.HDRFormats = []string{"hdr10", "dolby_vision"}
	plan, err := newDirectPlayService(catalog).Resolve(context.Background(), "scene",
		Request{ClientXRMode: "theater", RenditionID: "dv7", Capabilities: capabilities})
	if err != nil || plan.Intent != IntentRemux || !plan.Streams.StripDolbyVision || plan.Streams.ToneMapHDR ||
		plan.Streams.DeliveredHDRFormat != "hdr10" {
		t.Fatalf("intent %s strip %t tone map %t delivered %q err=%v", plan.Intent, plan.Streams.StripDolbyVision,
			plan.Streams.ToneMapHDR, plan.Streams.DeliveredHDRFormat, err)
	}
}

func dolbyVision81(id string) storage.Rendition {
	rendition := hdr10Rendition(id)
	rendition.HDRFormat = "dolby_vision"
	rendition.DolbyVisionProfile, rendition.DolbyVisionCompatibility = 8, 1
	rendition.Colour.Transfer = "smpte2084"
	return rendition
}

func TestDolbyVisionPlaysItsBaseLayerOnAnHDR10Client(t *testing.T) {
	flat := storage.Presentation{ID: "presentation", Kind: "flat", Projection: "rectilinear", StereoLayout: "mono"}
	catalog := &directPlayCatalog{presentation: flat, renditions: []storage.Rendition{dolbyVision81("dv")}}
	capabilities := webCapabilities(3840, 2160, "h264", "hevc")
	capabilities.HDRFormats = []string{"hdr10"}
	plan, err := newDirectPlayService(catalog).Resolve(context.Background(), "scene", Request{ClientXRMode: "theater",
		RenditionID: "dv", OwnerSubjectDigest: testOwner, Capabilities: capabilities})
	if err != nil || plan.Intent != IntentRemux || !plan.Streams.StripDolbyVision || plan.Streams.DeliveredHDRFormat != "hdr10" ||
		!slices.Contains(plan.ReasonCodes, transcode.ReasonDolbyVisionUnsupported) {
		t.Fatalf("intent %s strip %t delivered %q reasons %v err=%v", plan.Intent, plan.Streams.StripDolbyVision,
			plan.Streams.DeliveredHDRFormat, plan.ReasonCodes, err)
	}
}

func TestColorsLookWrongStepsDownOneRungPerReport(t *testing.T) {
	flat := storage.Presentation{ID: "presentation", Kind: "flat", Projection: "rectilinear", StereoLayout: "mono"}
	catalog := &directPlayCatalog{presentation: flat, renditions: []storage.Rendition{dolbyVision81("dv")}}
	service := newDirectPlayService(catalog)
	ctx := context.Background()
	capabilities := webCapabilities(3840, 2160, "h264", "hevc")
	capabilities.HDRFormats = []string{"dolby_vision_8", "hdr10"}
	request := Request{ClientXRMode: "theater", RenditionID: "dv", DeviceKey: "device-a",
		OwnerSubjectDigest: testOwner, Capabilities: capabilities}
	wrong := request
	wrong.DirectPlayFailed = &DirectPlayFailure{Reason: DirectPlayFailedHDRDisplay}

	if plan, err := service.Resolve(ctx, "scene", request); err != nil || plan.Streams.DeliveredHDRFormat != "dolby_vision" {
		t.Fatalf("first play delivered %q err=%v", plan.Streams.DeliveredHDRFormat, err)
	}
	if plan, err := service.Resolve(ctx, "scene", wrong); err != nil || plan.Streams.DeliveredHDRFormat != "hdr10" ||
		!plan.Streams.StripDolbyVision {
		t.Fatalf("after one report delivered %q strip %t err=%v", plan.Streams.DeliveredHDRFormat, plan.Streams.StripDolbyVision, err)
	}
	if plan, err := service.Resolve(ctx, "scene", request); err != nil || plan.Streams.DeliveredHDRFormat != "hdr10" ||
		!slices.Contains(plan.ReasonCodes, ReasonDirectPlayFailureRemembered) {
		t.Fatalf("the report was not remembered: %q %v err=%v", plan.Streams.DeliveredHDRFormat, plan.ReasonCodes, err)
	}
	if plan, err := service.Resolve(ctx, "scene", wrong); err != nil || !plan.Streams.ToneMapHDR {
		t.Fatalf("after two reports tone map %t err=%v", plan.Streams.ToneMapHDR, err)
	}
	keys, _ := catalog.ActiveDirectPlayFailures(ctx, "device-a", time.Now())
	stored := []string{}
	for _, key := range keys {
		stored = append(stored, key.ProfileLevel)
	}
	slices.Sort(stored)
	if !slices.Equal(stored, []string{"dolby_vision_8", "hdr10"}) {
		t.Fatalf("stored keys %v", stored)
	}
}

func TestColorsLookWrongStoredBeforeProfilesKeepsTheBaseLayer(t *testing.T) {
	flat := storage.Presentation{ID: "presentation", Kind: "flat", Projection: "rectilinear", StereoLayout: "mono"}
	catalog := &directPlayCatalog{presentation: flat, renditions: []storage.Rendition{dolbyVision81("dv")},
		failures: map[string]map[storage.DirectPlayFailureKey]string{"device-a": {
			{VideoCodec: DirectPlayFailedHDRDisplay, ProfileLevel: "dolby_vision", SizeBucket: "any"}: DirectPlayFailedHDRDisplay}}}
	capabilities := webCapabilities(3840, 2160, "h264", "hevc")
	capabilities.HDRFormats = []string{"dolby_vision", "hdr10"}
	plan, err := newDirectPlayService(catalog).Resolve(context.Background(), "scene", Request{ClientXRMode: "theater",
		RenditionID: "dv", DeviceKey: "device-a", OwnerSubjectDigest: testOwner, Capabilities: capabilities})
	if err != nil || plan.Streams.DeliveredHDRFormat != "hdr10" || !plan.Streams.StripDolbyVision {
		t.Fatalf("legacy block delivered %q strip %t err=%v", plan.Streams.DeliveredHDRFormat, plan.Streams.StripDolbyVision, err)
	}
}

func TestColorsLookWrongStoredProfileBlocksAnUnknownProfileDolbyVision(t *testing.T) {
	flat := storage.Presentation{ID: "presentation", Kind: "flat", Projection: "rectilinear", StereoLayout: "mono"}
	rendition := dolbyVision81("dv")
	rendition.DolbyVisionProfile, rendition.DolbyVisionLevel, rendition.DolbyVisionCompatibility =
		storage.DolbyVisionUnprobed, -1, -1
	catalog := &directPlayCatalog{presentation: flat, renditions: []storage.Rendition{rendition},
		failures: map[string]map[storage.DirectPlayFailureKey]string{"device-a": {
			{VideoCodec: DirectPlayFailedHDRDisplay, ProfileLevel: "dolby_vision_5", SizeBucket: "any"}: DirectPlayFailedHDRDisplay}}}
	capabilities := webCapabilities(3840, 2160, "h264", "hevc")
	capabilities.HDRFormats = []string{"dolby_vision_5", "dolby_vision_7", "dolby_vision_8", "dolby_vision_10", "hdr10"}
	plan, err := newDirectPlayService(catalog).Resolve(context.Background(), "scene", Request{ClientXRMode: "theater",
		RenditionID: "dv", DeviceKey: "device-a", OwnerSubjectDigest: testOwner, Capabilities: capabilities})
	if err != nil || plan.Streams.DeliveredHDRFormat == "dolby_vision" || !plan.Streams.ToneMapHDR ||
		!slices.Contains(plan.ReasonCodes, ReasonDirectPlayFailureRemembered) {
		t.Fatalf("delivered %q tone map %t reasons %v err=%v", plan.Streams.DeliveredHDRFormat, plan.Streams.ToneMapHDR,
			plan.ReasonCodes, err)
	}
}

func TestEncodeEnvelopeSeparatesMain10(t *testing.T) {
	source := storage.Rendition{VideoCodec: "hevc", HDRFormat: "hdr10", BitDepth: 10, FrameRate: "30/1"}
	sdr := transcode.Plan{Video: transcode.Stream{Action: transcode.ActionTranscode, OutputCodec: "hevc"}, ToneMapHDR: true,
		ExpectedWidth: 3840, ExpectedHeight: 2160}
	main10 := sdr
	main10.ToneMapHDR, main10.OutputHDR = false, "hdr10"
	if encodeEnvelope(sdr, source) == encodeEnvelope(main10, source) {
		t.Fatal("a Main10 encode shares the tone-mapped encode's overshoot memory")
	}
	untoned := sdr
	untoned.ToneMapHDR = false
	if encodeEnvelope(untoned, source) == encodeEnvelope(main10, source) {
		t.Fatal("a Main10 encode shares an 8-bit encode's overshoot memory")
	}
	// An 8-bit envelope keeps its stored key.
	if got := encodeEnvelope(untoned, source); strings.Contains(got, "|o") {
		t.Fatalf("8-bit envelope %q names an output HDR format", got)
	}
}

// main10DirectPlayService is a VAAPI service whose HEVC and Main10 proof is hdrClass on both graphs.
func main10DirectPlayService(catalog *directPlayCatalog, hdrClass hwgraph.HEVCClass) *Service {
	service := New(catalog, hardwareCapabilitySource{})
	service.SetDelivery(startedDelivery{})
	service.SetHEVCClass(classes(hwgraph.HEVC8K, hwgraph.HEVC8K))
	service.SetHEVCHDRClass(classes(hdrClass, hdrClass))
	return service
}

// main10Request asks for rendition id on an HDR10 HEVC Main10 client below its bitrate, so it is re-encoded.
func main10Request(id string) Request {
	capabilities := webCapabilities(3840, 2160, "h264", "hevc")
	capabilities.MaxBitrate, capabilities.MaxH264Level, capabilities.MaxHEVCLevel = 40_000_000, 52, 61
	capabilities.HDRFormats, capabilities.HEVCHDR = []string{"hdr10"}, true
	return Request{ClientXRMode: "theater", RenditionID: id, DeviceKey: "device-a",
		OwnerSubjectDigest: testOwner, Capabilities: capabilities}
}

func storedHDRDisplayKeys(t *testing.T, catalog *directPlayCatalog) []string {
	t.Helper()
	keys, _ := catalog.ActiveDirectPlayFailures(context.Background(), "device-a", time.Now())
	stored := []string{}
	for _, key := range keys {
		if key.VideoCodec == DirectPlayFailedHDRDisplay {
			stored = append(stored, key.ProfileLevel)
		}
	}
	return stored
}

func TestColorsLookWrongOnAMain10ReencodeIsRememberedAndToneMaps(t *testing.T) {
	flat := storage.Presentation{ID: "presentation", Kind: "flat", Projection: "rectilinear", StereoLayout: "mono"}
	rendition := hdr10Rendition("hdr")
	rendition.Colour.Transfer = "smpte2084"
	catalog := &directPlayCatalog{presentation: flat, renditions: []storage.Rendition{rendition}}
	service := main10DirectPlayService(catalog, hwgraph.HEVC8K)
	ctx := context.Background()
	request := main10Request("hdr")

	first, err := service.Resolve(ctx, "scene", request)
	if err != nil || first.Streams.OutputHDR != "hdr10" {
		t.Fatalf("first play output %q reasons %v err=%v", first.Streams.OutputHDR, first.ReasonCodes, err)
	}
	wrong := request
	wrong.DirectPlayFailed = &DirectPlayFailure{Reason: DirectPlayFailedHDRDisplay}
	reported, err := service.Resolve(ctx, "scene", wrong)
	if err != nil || !reported.Streams.ToneMapHDR || reported.Streams.OutputHDR != "" {
		t.Fatalf("report tone map %t output %q err=%v", reported.Streams.ToneMapHDR, reported.Streams.OutputHDR, err)
	}
	if stored := storedHDRDisplayKeys(t, catalog); !slices.Equal(stored, []string{"hdr10"}) {
		t.Fatalf("stored keys %v; want hdr10", stored)
	}
	later, err := service.Resolve(ctx, "scene", request)
	if err != nil || !later.Streams.ToneMapHDR || !slices.Contains(later.ReasonCodes, ReasonDirectPlayFailureRemembered) {
		t.Fatalf("later tone map %t reasons %v err=%v", later.Streams.ToneMapHDR, later.ReasonCodes, err)
	}
}

// Without Main10 proof the re-encode is already SDR, so a report is this session's only and nothing is stored.
func TestColorsLookWrongOnAToneMappedReencodeIsNotRemembered(t *testing.T) {
	flat := storage.Presentation{ID: "presentation", Kind: "flat", Projection: "rectilinear", StereoLayout: "mono"}
	rendition := hdr10Rendition("hdr")
	rendition.Colour.Transfer = "smpte2084"
	catalog := &directPlayCatalog{presentation: flat, renditions: []storage.Rendition{rendition}}
	service := main10DirectPlayService(catalog, hwgraph.HEVCNone)
	request := main10Request("hdr")
	request.DirectPlayFailed = &DirectPlayFailure{Reason: DirectPlayFailedHDRDisplay}
	plan, err := service.Resolve(context.Background(), "scene", request)
	if err != nil || !plan.Streams.ToneMapHDR {
		t.Fatalf("tone map %t err=%v", plan.Streams.ToneMapHDR, err)
	}
	if stored := storedHDRDisplayKeys(t, catalog); len(stored) != 0 {
		t.Fatalf("stored keys %v for a re-encode already delivered as SDR", stored)
	}
}

func TestRenditionBlockKeepsHDRReportsBesideACopyBlock(t *testing.T) {
	rendition := hdr10Rendition("hdr")
	capabilities := webCapabilities(3840, 2160, "h264", "hevc")
	capabilities.HDRFormats, capabilities.HEVCHDR = []string{"hdr10"}, true
	capabilities.hevcClass, capabilities.hevcHDRClass = hwgraph.HEVC8K, hwgraph.HEVC8K
	copyBlock := blockedCopy{conversionReason: transcode.ReasonClientRequested, planReason: ReasonDirectPlayFailureRemembered}
	blocks := map[storage.DirectPlayFailureKey]blockedCopy{
		DirectPlayKey(rendition): copyBlock,
		hdrDisplayKey("hdr10"):   {planReason: ReasonDirectPlayFailureRemembered},
	}
	block, blocked, adjusted := renditionBlock(blocks, rendition, capabilities)
	if !blocked || block.conversionReason != copyBlock.conversionReason || len(block.extraReasons) != 0 {
		t.Fatalf("copy block = %+v blocked %t", block, blocked)
	}
	if !slices.Equal(adjusted.hdrBlocked, []string{"hdr10"}) {
		t.Fatalf("hdrBlocked = %v; want [hdr10]", adjusted.hdrBlocked)
	}
}

func TestCandidateScoreRanksKnownWrongColorsBelowEveryOtherVersion(t *testing.T) {
	location := storage.AvailableLocation{SourceKind: storage.LibrarySourceKindFilesystem}
	rendition := hdr10Rendition("dv")
	capabilities := webCapabilities(3840, 2160, "h264", "hevc")
	wrong := candidateScore(IntentDirect, transcode.Plan{ColorWarning: true}, ViewModeNative, true, location,
		rendition, capabilities, false)
	sdr := candidateScore(IntentTranscode, transcode.Plan{Video: transcode.Stream{Action: transcode.ActionTranscode}},
		ViewModeDerived2D, false, storage.AvailableLocation{}, storage.Rendition{Width: 640, Height: 360}, capabilities, false)
	if wrong >= sdr {
		t.Fatalf("known-wrong colors scored %d, SDR re-encode %d", wrong, sdr)
	}
}

// copyBlockedCatalog is one rendition whose copy device-a already reported as a decoder failure.
func copyBlockedCatalog(rendition storage.Rendition) *directPlayCatalog {
	flat := storage.Presentation{ID: "presentation", Kind: "flat", Projection: "rectilinear", StereoLayout: "mono"}
	return &directPlayCatalog{presentation: flat, renditions: []storage.Rendition{rendition},
		failures: map[string]map[storage.DirectPlayFailureKey]string{"device-a": {
			DirectPlayKey(rendition): DirectPlayFailedDecodeError}}}
}

// A blocked copy without Main10 proof is re-encoded as SDR, so a report is this session's only.
func TestColorsLookWrongOnABlockedCopyToneMappedIsNotRemembered(t *testing.T) {
	rendition := hdr10Rendition("hdr")
	rendition.Colour.Transfer = "smpte2084"
	catalog := copyBlockedCatalog(rendition)
	request := main10Request("hdr")
	request.Capabilities.MaxBitrate = 200_000_000
	request.DirectPlayFailed = &DirectPlayFailure{Reason: DirectPlayFailedHDRDisplay}
	plan, err := main10DirectPlayService(catalog, hwgraph.HEVCNone).Resolve(context.Background(), "scene", request)
	if err != nil || plan.Streams.Video.Action != transcode.ActionTranscode || !plan.Streams.ToneMapHDR {
		t.Fatalf("action %s tone map %t err=%v", plan.Streams.Video.Action, plan.Streams.ToneMapHDR, err)
	}
	if stored := storedHDRDisplayKeys(t, catalog); len(stored) != 0 || len(catalog.recordedAt) != 0 {
		t.Fatalf("stored keys %v (%d records) for a re-encode already delivered as SDR", stored, len(catalog.recordedAt))
	}
}

// A blocked Dolby Vision copy is a Main10 HDR10 re-encode, so a report is keyed hdr10 and the next play tone-maps.
func TestColorsLookWrongOnABlockedDolbyVisionCopyKeysTheMain10Reencode(t *testing.T) {
	catalog := copyBlockedCatalog(dolbyVision81("dv"))
	service := main10DirectPlayService(catalog, hwgraph.HEVC8K)
	ctx := context.Background()
	request := main10Request("dv")
	request.Capabilities.MaxBitrate = 200_000_000
	request.Capabilities.HDRFormats = []string{"dolby_vision_8", "hdr10"}
	first, err := service.Resolve(ctx, "scene", request)
	if err != nil || first.Streams.Video.Action != transcode.ActionTranscode || first.Streams.OutputHDR != "hdr10" {
		t.Fatalf("first play %s output %q err=%v", first.Streams.Video.Action, first.Streams.OutputHDR, err)
	}
	wrong := request
	wrong.DirectPlayFailed = &DirectPlayFailure{Reason: DirectPlayFailedHDRDisplay}
	reported, err := service.Resolve(ctx, "scene", wrong)
	if err != nil || !reported.Streams.ToneMapHDR {
		t.Fatalf("report tone map %t output %q err=%v", reported.Streams.ToneMapHDR, reported.Streams.OutputHDR, err)
	}
	if stored := storedHDRDisplayKeys(t, catalog); !slices.Equal(stored, []string{"hdr10"}) {
		t.Fatalf("stored keys %v; want hdr10", stored)
	}
	later, err := service.Resolve(ctx, "scene", request)
	if err != nil || !later.Streams.ToneMapHDR {
		t.Fatalf("later tone map %t output %q err=%v", later.Streams.ToneMapHDR, later.Streams.OutputHDR, err)
	}
}
