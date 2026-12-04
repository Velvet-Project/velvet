package playback

import (
	"context"
	"slices"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

func av1(id string, width, height, bitrate int64) storage.Rendition {
	return storage.Rendition{ID: id, BlobID: "blob-" + id, Container: "mp4", VideoCodec: "av1", AudioCodec: "aac",
		Width: width, Height: height, Bitrate: bitrate, DurationMS: 60_000, FrameRate: "30/1"}
}

func flatLimit(height int64) ClientCapabilities {
	capabilities := webCapabilities(3840, 2160, "h264")
	capabilities.PolicyMaxTranscodeHeight = height
	return capabilities
}

func TestATranscodePicksTheSmallestVersionThatFillsTheTarget(t *testing.T) {
	catalog := &directPlayCatalog{presentation: flatPresentation(), renditions: []storage.Rendition{
		av1("r720", 1280, 720, 3_000_000), av1("r1080", 1920, 1080, 8_000_000), av1("r2160", 3840, 2160, 40_000_000)}}
	for _, test := range []struct {
		name    string
		limit   int64
		want    string
		height  int64
		limited bool
	}{
		{"no limit", 0, "r2160", 2160, false},
		{"fills the target within the limit", 1080, "r1080", 1080, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			plan := resolveScene(t, newDirectPlayService(catalog), flatLimit(test.limit))
			if plan.Rendition.ID != test.want || plan.Streams.ExpectedHeight != test.height ||
				slices.Contains(plan.ReasonCodes, transcode.ReasonTranscodeResolutionLimited) != test.limited {
				t.Fatalf("selected %s %dp %v", plan.Rendition.ID, plan.Streams.ExpectedHeight, plan.ReasonCodes)
			}
		})
	}
}

func TestATranscodePicksAnUnderLimitVersionBeforeAnOverLimitVersion(t *testing.T) {
	catalog := &directPlayCatalog{presentation: flatPresentation(), renditions: []storage.Rendition{
		av1("r720", 1280, 720, 3_000_000), av1("r2160", 3840, 2160, 40_000_000)}}
	plan := resolveScene(t, newDirectPlayService(catalog), flatLimit(1080))
	if plan.Rendition.ID != "r720" || !slices.Contains(plan.ReasonCodes, transcode.ReasonTranscodeResolutionLimited) {
		t.Fatalf("selected %s %v", plan.Rendition.ID, plan.ReasonCodes)
	}
}

func TestATranscodeUsesTheLargestVersionWhenNoneFills(t *testing.T) {
	catalog := &directPlayCatalog{presentation: flatPresentation(), renditions: []storage.Rendition{
		av1("r720", 1280, 720, 3_000_000), av1("r1080", 1920, 1080, 8_000_000)}}
	plan := resolveScene(t, newDirectPlayService(catalog), flatLimit(2160))
	if plan.Rendition.ID != "r1080" || slices.Contains(plan.ReasonCodes, transcode.ReasonTranscodeResolutionLimited) {
		t.Fatalf("selected %s %v", plan.Rendition.ID, plan.ReasonCodes)
	}
}

func TestAnOverLimitVersionIsTranscodedDown(t *testing.T) {
	only := &directPlayCatalog{presentation: flatPresentation(), renditions: []storage.Rendition{
		av1("r2160", 3840, 2160, 40_000_000)}}
	plan := resolveScene(t, newDirectPlayService(only), flatLimit(1080))
	if plan.Rendition.ID != "r2160" || plan.Streams.ExpectedWidth != 1920 || plan.Streams.ExpectedHeight != 1080 ||
		!slices.Contains(plan.ReasonCodes, transcode.ReasonTranscodeResolutionLimited) {
		t.Fatalf("only version: %s %dx%d %v", plan.Rendition.ID, plan.Streams.ExpectedWidth, plan.Streams.ExpectedHeight,
			plan.ReasonCodes)
	}
	both := &directPlayCatalog{presentation: flatPresentation(), renditions: []storage.Rendition{
		av1("r1440", 2560, 1440, 16_000_000), av1("r2160", 3840, 2160, 40_000_000)}}
	if plan = resolveScene(t, newDirectPlayService(both), flatLimit(1080)); plan.Rendition.ID != "r1440" ||
		plan.Streams.ExpectedHeight != 1080 {
		t.Fatalf("over-limit versions: %s %dp", plan.Rendition.ID, plan.Streams.ExpectedHeight)
	}
}

func TestVRVersionsAreComparedByWidth(t *testing.T) {
	vr := func(id string, width, height int64) storage.Rendition {
		rendition := hevc8K(id)
		rendition.Width, rendition.Height = width, height
		return rendition
	}
	catalog := &directPlayCatalog{presentation: vrPresentation(), renditions: []storage.Rendition{
		vr("r8k", 8192, 4096), vr("r6k", 5760, 2880), vr("r4k", 4096, 1920)}}
	capabilities := webCapabilities(4096, 2048, "h264")
	capabilities.PolicyMaxVRTranscodeWidth = 5760
	plan := resolveScene(t, newDirectPlayService(catalog), capabilities)
	if plan.Rendition.ID != "r4k" || slices.Contains(plan.ReasonCodes, transcode.ReasonTranscodeResolutionLimited) {
		t.Fatalf("selected %s %v", plan.Rendition.ID, plan.ReasonCodes)
	}
}

func TestTranscodeSizeRankingDistinguishesNearbySizes(t *testing.T) {
	catalog := &directPlayCatalog{presentation: flatPresentation(), renditions: []storage.Rendition{
		av1("a1084", 1920, 1084, 8_000_000), av1("z1082", 1920, 1082, 8_000_000)}}
	plan := resolveScene(t, newDirectPlayService(catalog), webCapabilities(1920, 1080, "h264"))
	if plan.Rendition.ID != "z1082" {
		t.Fatalf("selected %s", plan.Rendition.ID)
	}
}

func TestDirectPlayStillBeatsATranscodeOfABiggerVersion(t *testing.T) {
	direct := storage.Rendition{ID: "r720", BlobID: "blob-r720", Container: "mp4", VideoCodec: "h264", AudioCodec: "aac",
		Width: 1280, Height: 720, Bitrate: 3_000_000, DurationMS: 60_000}
	catalog := &directPlayCatalog{presentation: flatPresentation(), renditions: []storage.Rendition{
		direct, av1("r1080", 1920, 1080, 8_000_000)}}
	if plan := resolveScene(t, newDirectPlayService(catalog), flatLimit(1080)); plan.Rendition.ID != "r720" ||
		plan.Intent != IntentDirect {
		t.Fatalf("selected %s %s", plan.Rendition.ID, plan.Intent)
	}
}

func TestTranscodeSizeRankingPreservesViewAndSourcePriority(t *testing.T) {
	flat := flatPresentation()
	vr := vrPresentation()
	vr.ID = "vr"
	for _, test := range []struct {
		name         string
		other        storage.Presentation
		vrModes      []string
		preferredIDs []string
		largeHeight  int64
	}{
		{name: "native before viewport", other: vr, vrModes: []string{"viewport_2d"}, largeHeight: 21600},
		{name: "native before derived", other: vr, largeHeight: 21600},
		{name: "preferred source before other local source", other: flat, preferredIDs: []string{"source"}, largeHeight: 4096},
	} {
		t.Run(test.name, func(t *testing.T) {
			base := &directPlayCatalog{presentation: flat, renditions: []storage.Rendition{
				av1("small", 640, 360, 1_000_000), av1("large", 32768, test.largeHeight, 40_000_000)}}
			graph, err := base.GetCanonicalSceneGraph(context.Background(), "scene")
			if err != nil {
				t.Fatal(err)
			}
			edition := &graph.Editions[0]
			renditions := edition.Presentations[0].Renditions
			renditions[1].Availability.AvailableLocations[0].SourceID = "other"
			if test.other.ID != flat.ID {
				edition.Presentations[0].Renditions = renditions[:1]
				edition.Presentations = append(edition.Presentations, storage.PresentationGraph{
					Presentation: test.other, Renditions: renditions[1:],
				})
			}
			service := New(&countingCatalog{graph: graph}, noAccelerators{})
			service.SetDelivery(startedDelivery{})
			capabilities := flatLimit(0)
			capabilities.VRViewModes, capabilities.PreferredSourceIDs = test.vrModes, test.preferredIDs
			plan := resolveScene(t, service, capabilities)
			if plan.Rendition.ID != "small" || plan.Presentation.ViewMode != ViewModeNative ||
				plan.Streams.Video.Action != transcode.ActionTranscode {
				t.Fatalf("selected %s %s %s", plan.Rendition.ID, plan.Presentation.ViewMode, plan.Streams.Video.Action)
			}
		})
	}
}
