package transcode

import "testing"

func TestATranscodeLimitBoundsOnlyConversions(t *testing.T) {
	client := Client{Containers: []string{"mp4"}, VideoCodecs: []string{"h264"}, AudioCodecs: []string{"aac"},
		MaxWidth: 3840, MaxHeight: 2160, MaxBitrate: 100_000_000, AllowRemux: true, AllowTranscode: true}
	hevc := Source{Container: "mp4", VideoCodec: "hevc", AudioCodec: "aac", Width: 3840, Height: 2160,
		Bitrate: 40_000_000, FrameRate: 30}
	limited := client
	limited.MaxTranscodeHeight = 1080
	plan, ok := Resolve(hevc, limited)
	if !ok || plan.Video.Action != ActionTranscode || plan.ExpectedWidth != 1920 || plan.ExpectedHeight != 1080 ||
		!contains(plan.ReasonCodes, ReasonTranscodeResolutionLimited) {
		t.Fatalf("limited: %dx%d %v ok=%t", plan.ExpectedWidth, plan.ExpectedHeight, plan.ReasonCodes, ok)
	}
	roomy := client
	roomy.MaxTranscodeHeight = 2160
	if plan, ok = Resolve(hevc, roomy); !ok || plan.ExpectedHeight != 2160 ||
		contains(plan.ReasonCodes, ReasonTranscodeResolutionLimited) {
		t.Fatalf("roomy: %dx%d %v", plan.ExpectedWidth, plan.ExpectedHeight, plan.ReasonCodes)
	}
	h264 := hevc
	h264.VideoCodec = "h264"
	if plan, ok = Resolve(h264, limited); !ok || plan.Video.Action != ActionCopy || plan.ExpectedHeight != 2160 ||
		contains(plan.ReasonCodes, ReasonTranscodeResolutionLimited) {
		t.Fatalf("direct play was limited: %#v", plan)
	}
	h264.Container = "matroska"
	if plan, ok = Resolve(h264, limited); !ok || plan.Intent != IntentRemux || plan.Video.Action != ActionCopy ||
		plan.ExpectedWidth != 3840 || plan.ExpectedHeight != 2160 || contains(plan.ReasonCodes, ReasonTranscodeResolutionLimited) {
		t.Fatalf("remux was limited: %#v", plan)
	}
	small := limited
	small.MaxWidth, small.MaxHeight = 1280, 720
	if plan, ok = Resolve(hevc, small); !ok || plan.ExpectedHeight != 720 ||
		contains(plan.ReasonCodes, ReasonTranscodeResolutionLimited) {
		t.Fatalf("client box: %dx%d %v", plan.ExpectedWidth, plan.ExpectedHeight, plan.ReasonCodes)
	}
}

func TestAVRTranscodeLimitBoundsTheWidth(t *testing.T) {
	source := Source{Container: "mp4", VideoCodec: "hevc", AudioCodec: "aac", Width: 8192, Height: 4096,
		Bitrate: 90_000_000, FrameRate: 30}
	client := Client{Containers: []string{"mp4"}, VideoCodecs: []string{"h264"}, AudioCodecs: []string{"aac"},
		MaxWidth: 8192, MaxHeight: 4096, MaxTranscodeWidth: 2880, AllowTranscode: true}
	plan, ok := Resolve(source, client)
	if !ok || plan.ExpectedWidth != 2880 || plan.ExpectedHeight != 1440 ||
		!contains(plan.ReasonCodes, ReasonTranscodeResolutionLimited) {
		t.Fatalf("VR: %dx%d %v ok=%t", plan.ExpectedWidth, plan.ExpectedHeight, plan.ReasonCodes, ok)
	}
	client.MaxTranscodeWidth = -1
	if _, ok := Resolve(source, client); ok {
		t.Fatal("a negative limit was accepted")
	}
	if !DecisionReason(ReasonTranscodeResolutionLimited) {
		t.Fatal("the limit is not a decision reason")
	}
}

func TestDerived2DTranscodeLimitExplainsOnlyAReducedPicture(t *testing.T) {
	source := Source{Container: "mp4", VideoCodec: "h264", Width: 3840, Height: 2160, FrameRate: 30}
	presentation := Presentation{Projection: "rectilinear", StereoLayout: "top_bottom"}
	client := Client{Containers: []string{"mp4"}, VideoCodecs: []string{"h264"}, AllowTranscode: true,
		ForceVideoTranscode: true, ForceVideoReason: ReasonEyeConversion}
	for _, test := range []struct {
		name          string
		limit         int64
		width, height int64
		limited       bool
	}{
		{"cropped picture fits", 1080, 3840, 1080, false},
		{"cropped picture is reduced", 720, 2560, 720, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			client.MaxTranscodeHeight = test.limit
			plan, ok := Resolve(source, client)
			if !ok || !ApplyDerived2DEnvelope(&plan, presentation) {
				t.Fatal("could not plan the derived 2D view")
			}
			if plan.ExpectedWidth != test.width || plan.ExpectedHeight != test.height ||
				contains(plan.ReasonCodes, ReasonTranscodeResolutionLimited) != test.limited {
				t.Fatalf("derived 2D: %dx%d %v", plan.ExpectedWidth, plan.ExpectedHeight, plan.ReasonCodes)
			}
		})
	}
}

func TestDerived2DTranscodeHeightLimitFitsTheCodecBoundPicture(t *testing.T) {
	source := Source{Container: "mp4", VideoCodec: "hevc", Width: 8192, Height: 4096, FrameRate: 30}
	presentation := Presentation{Projection: "equirectangular_180", StereoLayout: "side_by_side"}
	client := Client{Containers: []string{"mp4"}, VideoCodecs: []string{"h264"}, AllowTranscode: true,
		MaxWidth: 8192, MaxHeight: 4096, ForceVideoTranscode: true}
	for _, test := range []struct {
		name          string
		limit         int64
		width, height int64
		limited       bool
	}{
		{"no limit", 0, 4096, 2048, false},
		{"2160 limit leaves picture intact", 2160, 4096, 2048, false},
		{"1080 limit reduces picture", 1080, 2160, 1080, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			client.MaxTranscodeHeight = test.limit
			plan, ok := Resolve(source, client)
			if !ok || !ApplyDerived2DEnvelope(&plan, presentation) {
				t.Fatal("could not plan the derived 2D view")
			}
			if plan.ExpectedWidth != test.width || plan.ExpectedHeight != test.height ||
				contains(plan.ReasonCodes, ReasonTranscodeResolutionLimited) != test.limited {
				t.Fatalf("derived 2D: %dx%d %v, want %dx%d limited=%t",
					plan.ExpectedWidth, plan.ExpectedHeight, plan.ReasonCodes, test.width, test.height, test.limited)
			}
		})
	}
}
