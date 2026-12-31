package transcode

import (
	"strings"
	"testing"
)

func TestResolveCopiesCompatibleStreamsForDirectHLS(t *testing.T) {
	plan, ok := Resolve(Source{Container: "mp4", VideoCodec: "h264", AudioCodec: "aac",
		SubtitleCodec: "webvtt", HDRFormat: "hdr10", Width: 3840, Height: 2160, Bitrate: 18_000_000}, Client{
		Containers: []string{"mp4"}, VideoCodecs: []string{"h264"}, AudioCodecs: []string{"aac"},
		SubtitleFormats: []string{"webvtt"}, HDRFormats: []string{"hdr10"}, MaxWidth: 3840,
		MaxHeight: 2160, MaxBitrate: 20_000_000, AllowRemux: true, AllowTranscode: true})
	if !ok || plan.Intent != IntentDirect || plan.Video.Action != ActionCopy ||
		plan.Audio.Action != ActionCopy || plan.Subtitle.Action != ActionCopy || plan.ToneMapHDR {
		t.Fatalf("unexpected direct HLS plan: %#v ok=%t", plan, ok)
	}
}

func TestResolveRemuxesWithoutChangingCompatibleStreams(t *testing.T) {
	plan, ok := Resolve(Source{Container: "matroska", VideoCodec: "h264", AudioCodec: "aac"}, Client{
		Containers: []string{"mp4"}, VideoCodecs: []string{"h264"}, AudioCodecs: []string{"aac"},
		MaxWidth: 1920, MaxHeight: 1080, MaxBitrate: 20_000_000, AllowRemux: true})
	if !ok || plan.Intent != IntentRemux || plan.Video.Action != ActionCopy || plan.Audio.Action != ActionCopy {
		t.Fatalf("unexpected remux plan: %#v ok=%t", plan, ok)
	}
}

func TestResolveTranscodesOnlyIncompatibleAudioAndSubtitle(t *testing.T) {
	plan, ok := Resolve(Source{Container: "mp4", VideoCodec: "h264", AudioCodec: "dts",
		SubtitleCodec: "subrip", Width: 1920, Height: 1080, Bitrate: 8_000_000}, Client{
		Containers: []string{"mp4"}, VideoCodecs: []string{"h264"}, AudioCodecs: []string{"aac"},
		SubtitleFormats: []string{"webvtt"}, MaxWidth: 1920, MaxHeight: 1080,
		MaxBitrate: 10_000_000, AllowRemux: true, AllowTranscode: true})
	if !ok || plan.Intent != IntentTranscode || plan.Video.Action != ActionCopy ||
		plan.Audio.Action != ActionTranscode || plan.Audio.OutputCodec != "aac" ||
		plan.Subtitle.Action != ActionTranscode || plan.Subtitle.OutputCodec != "webvtt" {
		t.Fatalf("unexpected selective transcode plan: %#v ok=%t", plan, ok)
	}
}

func TestResolveToneMapsHDRWithoutChangingCompatibleAudio(t *testing.T) {
	plan, ok := Resolve(Source{Container: "mp4", VideoCodec: "hevc", AudioCodec: "aac",
		HDRFormat: "hdr10", Width: 3840, Height: 2160, Bitrate: 30_000_000}, Client{
		Containers: []string{"mp4"}, VideoCodecs: []string{"hevc", "h264"}, AudioCodecs: []string{"aac"},
		MaxWidth: 3840, MaxHeight: 2160, MaxBitrate: 40_000_000, AllowTranscode: true})
	if !ok || plan.Intent != IntentTranscode || plan.Video.Action != ActionTranscode ||
		plan.Audio.Action != ActionCopy || !plan.ToneMapHDR {
		t.Fatalf("unexpected HDR conversion plan: %#v ok=%t", plan, ok)
	}
}

func TestResolveRejectsRequiredConversionWhenTranscodeIsDisabled(t *testing.T) {
	_, ok := Resolve(Source{Container: "mp4", VideoCodec: "hevc", AudioCodec: "aac"}, Client{
		Containers: []string{"mp4"}, VideoCodecs: []string{"h264"}, AudioCodecs: []string{"aac"},
		MaxWidth: 1920, MaxHeight: 1080, MaxBitrate: 20_000_000})
	if ok {
		t.Fatal("conversion was accepted without transcode permission")
	}
}

func TestResolveRejectsAudioConversionWhenClientCannotDecodeImplementedOutput(t *testing.T) {
	_, ok := Resolve(Source{Container: "mp4", VideoCodec: "h264", AudioCodec: "dts", Width: 1920,
		Height: 1080, Bitrate: 8_000_000}, Client{Containers: []string{"mp4"}, VideoCodecs: []string{"h264"},
		AudioCodecs: []string{"opus"}, MaxWidth: 1920, MaxHeight: 1080, MaxBitrate: 10_000_000,
		AllowRemux: true, AllowTranscode: true})
	if ok {
		t.Fatal("planner accepted AAC output for a client that cannot decode AAC")
	}
}

func TestResolveCarriesClientOutputEnvelopeIntoVideoTranscode(t *testing.T) {
	for _, test := range []struct {
		name                                                      string
		width, height, maxWidth, maxHeight, wantWidth, wantHeight int64
	}{
		{"16:9", 3840, 2160, 1920, 1080, 1920, 1080},
		{"VR panorama", 8192, 4096, 4096, 2160, 4096, 2048},
	} {
		t.Run(test.name, func(t *testing.T) {
			plan, ok := Resolve(Source{Container: "mp4", VideoCodec: "hevc", AudioCodec: "aac", Width: test.width,
				Height: test.height, Bitrate: 30_000_000}, Client{Containers: []string{"mp4"}, VideoCodecs: []string{"h264"},
				AudioCodecs: []string{"aac"}, MaxWidth: test.maxWidth, MaxHeight: test.maxHeight, MaxBitrate: 10_000_000,
				AllowTranscode: true})
			if !ok || plan.Intent != IntentTranscode || plan.ExpectedWidth != test.wantWidth || plan.ExpectedHeight != test.wantHeight ||
				plan.ExpectedBitrate+plan.ExpectedAudioBitrate != 10_000_000 {
				t.Fatalf("client output envelope was not preserved: %#v ok=%t", plan, ok)
			}
		})
	}
}

func TestResolveDirectCopyKeepsSourceFrameWhenClientDisplayIsSmaller(t *testing.T) {
	plan, ok := Resolve(Source{Container: "mp4", VideoCodec: "hevc", AudioCodec: "aac",
		Width: 5400, Height: 2700, Bitrate: 32_768_750}, Client{
		Containers: []string{"mp4"}, VideoCodecs: []string{"hevc"}, AudioCodecs: []string{"aac"},
		MaxWidth: 4112, MaxHeight: 2658, MaxBitrate: 40_000_000,
		AllowRemux: true, AllowTranscode: true, IgnoreFrameSize: true})
	if !ok || plan.Intent != IntentDirect || plan.Video.Action != ActionCopy ||
		plan.ExpectedWidth != 5400 || plan.ExpectedHeight != 2700 {
		t.Fatalf("copied frame was clamped to the client display: %#v ok=%t", plan, ok)
	}
}

// Every non-direct plan names the specific reason it is not direct.
func TestResolveRecordsSpecificReasonForEachNonDirectPlan(t *testing.T) {
	base := func() (Source, Client) {
		return Source{Container: "mp4", VideoCodec: "hevc", AudioCodec: "aac", Width: 3840, Height: 2160,
				Bitrate: 20_000_000, FrameRate: 30},
			Client{Containers: []string{"mp4"}, VideoCodecs: []string{"hevc", "h264"}, AudioCodecs: []string{"aac"},
				SubtitleFormats: []string{"webvtt"}, MaxWidth: 3840, MaxHeight: 2160, MaxBitrate: 40_000_000,
				AllowRemux: true, AllowTranscode: true}
	}
	for _, test := range []struct {
		name   string
		change func(*Source, *Client)
		want   string
		intent Intent
	}{
		{"codec", func(_ *Source, client *Client) { client.VideoCodecs = []string{"h264"} }, ReasonVideoCodecUnsupported, IntentTranscode},
		{"profile or level", func(_ *Source, client *Client) { client.RejectVideoCopy = ReasonVideoProfileOrLevelUnsupported },
			ReasonVideoProfileOrLevelUnsupported, IntentTranscode},
		{"client resolution", func(_ *Source, client *Client) { client.MaxWidth, client.MaxHeight = 1920, 1080 },
			ReasonResolutionExceedsClient, IntentTranscode},
		{"policy resolution", func(_ *Source, client *Client) { client.PolicyMaxWidth, client.PolicyMaxHeight = 1920, 1080 },
			ReasonResolutionExceedsPolicy, IntentTranscode},
		{"frame rate", func(source *Source, client *Client) { source.FrameRate, client.MaxFrameRate = 60, 30 },
			ReasonFrameRateExceedsClient, IntentTranscode},
		{"client bitrate", func(_ *Source, client *Client) { client.MaxBitrate = 10_000_000 }, ReasonBitrateExceedsClient, IntentTranscode},
		{"policy bitrate", func(_ *Source, client *Client) { client.PolicyMaxBitrate = 10_000_000 }, ReasonBitrateExceedsPolicy, IntentTranscode},
		{"container remux", func(source *Source, _ *Client) { source.Container = "matroska,webm" }, ReasonContainerUnsupported, IntentRemux},
		{"container without remux", func(source *Source, client *Client) { source.Container, client.AllowRemux = "matroska,webm", false },
			ReasonContainerUnsupported, IntentTranscode},
		{"hdr", func(source *Source, _ *Client) { source.HDRFormat = "hdr10" }, ReasonHDRUnsupported, IntentTranscode},
		{"projection", func(_ *Source, client *Client) {
			client.ForceVideoTranscode, client.ForceVideoReason = true, ReasonProjectionConversion
		}, ReasonProjectionConversion, IntentTranscode},
		{"eye", func(_ *Source, client *Client) {
			client.ForceVideoTranscode, client.ForceVideoReason = true, ReasonEyeConversion
		},
			ReasonEyeConversion, IntentTranscode},
		{"client requested", func(_ *Source, client *Client) { client.RejectVideoCopy = ReasonClientRequested },
			ReasonClientRequested, IntentTranscode},
	} {
		t.Run(test.name, func(t *testing.T) {
			source, client := base()
			test.change(&source, &client)
			plan, ok := Resolve(source, client)
			if !ok || plan.Intent != test.intent || !contains(plan.ReasonCodes, test.want) {
				t.Fatalf("plan lacks %s/%s: %#v ok=%t", test.intent, test.want, plan, ok)
			}
			if contains(plan.ReasonCodes, "video_conversion_required") {
				t.Fatalf("plan still uses the generic video reason: %#v", plan.ReasonCodes)
			}
		})
	}
}

func TestResolveTreatsUnknownClientLimitsAsDirectPlayable(t *testing.T) {
	plan, ok := Resolve(Source{Container: "mp4", VideoCodec: "hevc", AudioCodec: "aac", Width: 8192, Height: 4096,
		Bitrate: 120_000_000}, Client{Containers: []string{"mp4"}, VideoCodecs: []string{"hevc", "h264"},
		AudioCodecs: []string{"aac"}, AllowRemux: true, AllowTranscode: true})
	if !ok || plan.Intent != IntentDirect || plan.Video.Action != ActionCopy {
		t.Fatalf("unknown client limits did not try direct: %#v ok=%t", plan, ok)
	}
}

func TestResolveKeepsH264ConversionWithinDecodableEnvelope(t *testing.T) {
	for _, test := range []struct {
		name                    string
		width, height, maxWidth int64
		maxHeight               int64
		wantWidth, wantHeight   int64
	}{
		{"unknown limits", 8192, 4096, 0, 0, 4096, 2048},
		{"an 8K frame limit alone stays in 5.2", 7200, 3600, 32768, 32768, 4096, 2048},
		{"4K-declaring client stays in 5.2", 7200, 3600, 4096, 4096, 4096, 2048},
		{"portrait 4K stays", 2160, 3840, 32768, 32768, 2160, 3840},
	} {
		t.Run(test.name, func(t *testing.T) {
			plan, ok := Resolve(Source{Container: "mp4", VideoCodec: "vp9", AudioCodec: "aac", Width: test.width,
				Height: test.height, Bitrate: 50_000_000}, Client{Containers: []string{"mp4"}, VideoCodecs: []string{"h264"},
				AudioCodecs: []string{"aac"}, MaxWidth: test.maxWidth, MaxHeight: test.maxHeight, AllowTranscode: true})
			if !ok || plan.ExpectedWidth != test.wantWidth || plan.ExpectedHeight != test.wantHeight {
				t.Fatalf("H.264 envelope = %dx%d, want %dx%d (ok=%t)", plan.ExpectedWidth, plan.ExpectedHeight,
					test.wantWidth, test.wantHeight, ok)
			}
		})
	}
}

func TestResolveRejectedVideoCopyStillCopiesAudio(t *testing.T) {
	plan, ok := Resolve(Source{Container: "mp4", VideoCodec: "hevc", AudioCodec: "aac", Width: 8192, Height: 4096,
		Bitrate: 100_000_000}, Client{Containers: []string{"mp4"}, VideoCodecs: []string{"hevc", "h264"},
		AudioCodecs: []string{"aac"}, MaxWidth: 4096, MaxHeight: 2160, AllowRemux: true, AllowTranscode: true,
		RejectVideoCopy: ReasonClientRequested})
	if !ok || plan.Video.Action != ActionTranscode || plan.Audio.Action != ActionCopy ||
		plan.ExpectedWidth != 4096 || plan.ExpectedHeight != 2048 {
		t.Fatalf("rejected copy plan: %#v ok=%t", plan, ok)
	}
}

func TestApplyDerived2DEnvelopeComputesPostCropAspectFit(t *testing.T) {
	for _, testCase := range []struct {
		layout        string
		width, height int64
	}{{"side_by_side", 960, 1080}, {"top_bottom", 1920, 540}} {
		plan := Plan{ExpectedWidth: 1920, ExpectedHeight: 1080, SourceWidth: 3840, SourceHeight: 2160}
		if !ApplyDerived2DEnvelope(&plan, Presentation{StereoLayout: testCase.layout}) ||
			plan.ExpectedWidth != testCase.width || plan.ExpectedHeight != testCase.height {
			t.Fatalf("unexpected %s derived envelope: %#v", testCase.layout, plan)
		}
	}
}

// An H.264 conversion fits its level including frame rate and
// bitrate, and the encoder is told the level.
func TestResolveBoundsH264ConversionByLevelIncludingFrameRate(t *testing.T) {
	for _, test := range []struct {
		name                    string
		width, height           int64
		frameRate               float64
		client                  Client
		ceiling                 int64
		exactWidth, exactHeight int64
	}{
		{"4096x2304 at 60 exceeds 5.2", 4096, 2304, 60, Client{MaxWidth: 4096, MaxHeight: 2304}, 52, 0, 0},
		{"unknown frame rate assumes 60", 4096, 2304, 0, Client{}, 52, 0, 0},
		{"an 8K frame limit without a level stays in 5.2", 8192, 4096, 30, Client{MaxWidth: 7680, MaxHeight: 4320}, 52, 4096, 2048},
		{"Jellyfin's 7680x4320 floor stays in 5.2", 8192, 4096, 30, Client{MaxWidth: 7680, MaxHeight: 4320}, 52, 4096, 2048},
		{"a declared 6.2 allows 8K", 8192, 4096, 30, Client{MaxWidth: 7680, MaxHeight: 4320, MaxH264Level: 62}, 62, 7680, 3840},
		{"explicit 5.2 wins over large limits", 8192, 4096, 30, Client{MaxWidth: 16384, MaxHeight: 16384, MaxH264Level: 52}, 52, 4096, 2048},
		{"a declared 3.1 is not rounded up to 4.0", 1920, 1080, 30, Client{MaxH264Level: 31}, 31, 0, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := test.client
			client.Containers, client.VideoCodecs, client.AudioCodecs, client.AllowTranscode = []string{"mp4"}, []string{"h264"}, []string{"aac"}, true
			plan, ok := Resolve(Source{Container: "mp4", VideoCodec: "vp9", AudioCodec: "aac", Width: test.width,
				Height: test.height, FrameRate: test.frameRate, Bitrate: 12_000_000}, client)
			key := h264Table.key(plan.OutputLevel)
			if !ok || key == 0 || key > test.ceiling {
				t.Fatalf("level %q above the ceiling %d (ok=%t)", plan.OutputLevel, test.ceiling, ok)
			}
			fps := test.frameRate
			if fps == 0 {
				fps = 60
			}
			if !h264Table.fits(h264Table.levels[key], plan.ExpectedWidth, plan.ExpectedHeight, fps) ||
				plan.ExpectedBitrate > h264Table.levels[key].maxBitrate {
				t.Fatalf("%dx%d@%g %d bps does not fit its tagged level %s", plan.ExpectedWidth, plan.ExpectedHeight,
					fps, plan.ExpectedBitrate, plan.OutputLevel)
			}
			if test.exactWidth > 0 && (plan.ExpectedWidth != test.exactWidth || plan.ExpectedHeight != test.exactHeight) {
				t.Fatalf("envelope %dx%d, want %dx%d", plan.ExpectedWidth, plan.ExpectedHeight, test.exactWidth, test.exactHeight)
			}
		})
	}
}

func TestResolveTagsTheLowestLevelThatHoldsTheConversion(t *testing.T) {
	plan, ok := Resolve(Source{Container: "mp4", VideoCodec: "vp9", AudioCodec: "aac", Width: 1920, Height: 1080,
		FrameRate: 30, Bitrate: 8_000_000}, Client{Containers: []string{"mp4"}, VideoCodecs: []string{"h264"},
		AudioCodecs: []string{"aac"}, MaxH264Level: 62, AllowTranscode: true})
	if !ok || plan.OutputLevel != "4.0" {
		t.Fatalf("1080p30 at 8 Mbps tagged %q, want 4.0", plan.OutputLevel)
	}
}

func TestFitH264LevelScalesAHardwareConversionIntoLevel52(t *testing.T) {
	plan, ok := Resolve(Source{Container: "mp4", VideoCodec: "vp9", AudioCodec: "aac", Width: 8192, Height: 4096,
		FrameRate: 30, Bitrate: 60_000_000}, Client{Containers: []string{"mp4"}, VideoCodecs: []string{"h264"},
		AudioCodecs: []string{"aac"}, MaxH264Level: 62, AllowTranscode: true})
	if !ok || h264Table.key(plan.OutputLevel) <= 52 {
		t.Fatalf("fixture did not need 6.x: %q", plan.OutputLevel)
	}
	FitH264Level(&plan, 52, 30)
	if h264Table.key(plan.OutputLevel) > 52 || plan.ExpectedWidth > 4096 ||
		!h264Table.fits(h264Table.levels[h264Table.key(plan.OutputLevel)], plan.ExpectedWidth, plan.ExpectedHeight, 30) {
		t.Fatalf("hardware plan %dx%d at %q", plan.ExpectedWidth, plan.ExpectedHeight, plan.OutputLevel)
	}
}

func TestResolveBudgetsTheTotalBitrateIncludingAudio(t *testing.T) {
	for _, test := range []struct {
		name          string
		sourceBitrate int64
	}{{"known source bitrate", 60_000_000}, {"unknown source bitrate", 0}} {
		t.Run(test.name, func(t *testing.T) {
			plan, ok := Resolve(Source{Container: "mp4", VideoCodec: "hevc", AudioCodec: "dts", Width: 3840, Height: 2160,
				Bitrate: test.sourceBitrate}, Client{Containers: []string{"mp4"}, VideoCodecs: []string{"h264"},
				AudioCodecs: []string{"aac"}, PolicyMaxBitrate: 20_000_000, AllowTranscode: true})
			total := plan.ExpectedBitrate + plan.ExpectedAudioBitrate
			if !ok || plan.ExpectedAudioBitrate <= 0 || plan.ExpectedBitrate <= 0 || total > 20_000_000 {
				t.Fatalf("video %d + audio %d exceeds the 20 Mbps policy (ok=%t)", plan.ExpectedBitrate,
					plan.ExpectedAudioBitrate, ok)
			}
		})
	}
}

func TestResolveFrameRateConversionCarriesTheClientFrameRate(t *testing.T) {
	plan, ok := Resolve(Source{Container: "mp4", VideoCodec: "h264", AudioCodec: "aac", Width: 1920, Height: 1080,
		FrameRate: 120, Bitrate: 20_000_000}, Client{Containers: []string{"mp4"}, VideoCodecs: []string{"h264"},
		AudioCodecs: []string{"aac"}, MaxFrameRate: 60, AllowTranscode: true})
	if !ok || plan.ExpectedFrameRate != 60 || plan.Video.Action != ActionTranscode {
		t.Fatalf("frame rate plan: %#v ok=%t", plan, ok)
	}
}

func TestResolveKeepsTheOriginalAudioUnlessItsKnownBitrateCannotFit(t *testing.T) {
	for _, test := range []struct {
		name            string
		codec           string
		audioBitrate    int64
		policy          int64
		audioCodecs     []string
		wantOK          bool
		wantAudioAction Action
	}{
		{"known DTS-HD that fits is copied", "dts", 4_500_000, 20_000_000, []string{"aac", "dts"}, true, ActionCopy},
		{"known DTS-HD that leaves no video room becomes AAC", "dts", 4_500_000, 5_000_000, []string{"aac", "dts"}, true, ActionTranscode},
		{"Jellyfin dts+aac at 40 Mbps with an unknown DTS bitrate keeps the track", "dts", 0, 40_000_000, []string{"dts", "aac"}, true, ActionCopy},
		{"an unknown bitrate never converts, even on a small budget", "eac3", 0, 2_000_000, []string{"eac3", "aac"}, true, ActionCopy},
		{"1 Mbps with known 1.536 Mbps E-AC-3 converts when AAC plays", "eac3", 1_536_000, 1_000_000, []string{"eac3", "aac"}, true, ActionTranscode},
		{"1 Mbps with known 1.536 Mbps E-AC-3 and no AAC has no plan", "eac3", 1_536_000, 1_000_000, []string{"eac3"}, false, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			plan, ok := Resolve(Source{Container: "mkv", VideoCodec: "hevc", AudioCodec: test.codec, Width: 3840, Height: 2160,
				FrameRate: 24, Bitrate: 60_000_000, AudioBitrate: test.audioBitrate}, Client{Containers: []string{"mp4"},
				VideoCodecs: []string{"h264"}, AudioCodecs: test.audioCodecs, PolicyMaxBitrate: test.policy,
				AllowRemux: true, AllowTranscode: true})
			if ok != test.wantOK {
				t.Fatalf("ok=%t, want %t (%#v)", ok, test.wantOK, plan)
			}
			if !ok {
				if !BudgetExceeded(plan) || !contains(plan.ReasonCodes, ReasonBitrateExceedsPolicy) {
					t.Fatalf("an impossible budget did not say so: %v", plan.ReasonCodes)
				}
				return
			}
			if plan.Audio.Action != test.wantAudioAction || DeliveredBitrateLimit(plan) != test.policy {
				t.Fatalf("audio %s, budget %d", plan.Audio.Action, DeliveredBitrateLimit(plan))
			}
			if test.audioBitrate > 0 || plan.Audio.Action == ActionTranscode {
				if total := plan.ExpectedBitrate + plan.ExpectedAudioBitrate; total > test.policy {
					t.Fatalf("video %d + audio %d over %d", plan.ExpectedBitrate, plan.ExpectedAudioBitrate, test.policy)
				}
			}
			if test.wantAudioAction == ActionCopy && test.audioBitrate > 0 && plan.ExpectedAudioBitrate != test.audioBitrate {
				t.Fatalf("copied audio counted at %d, want %d", plan.ExpectedAudioBitrate, test.audioBitrate)
			}
		})
	}
}

func TestLiveOutputLimitsGiveEachEncoderItsOwnProfileAndLevel(t *testing.T) {
	plan := func(level string) Plan {
		return Plan{Video: Stream{Action: ActionTranscode, OutputCodec: "h264"}, OutputLevel: level}
	}
	for _, test := range []struct {
		backend, level string
		filter         string
		want           []string
	}{
		{"software", "5.2", "", []string{"-profile:v", "high", "-pix_fmt", "yuv420p", "-level:v", "5.2"}},
		{"nvidia", "5.2", "", []string{"-profile:v", "high", "-level:v", "5.2"}},
		{"qsv", "5.2", "", []string{"-profile:v", "high", "-level:v", "52"}},
		{"qsv", "4.0", "", []string{"-profile:v", "high", "-level:v", "40"}},
		{"vaapi", "4.0", "", []string{"-profile:v", "high", "-level:v", "4"}},
		{"vaapi", "5.1", "", []string{"-profile:v", "high", "-level:v", "5.1"}},
		{"videotoolbox", "4.0", "", []string{"-profile:v", "high", "-level:v", "4.0"}},
		{"videotoolbox", "2.1", "", []string{"-profile:v", "high"}},
	} {
		filter, args := LiveOutputLimits(plan(test.level), test.backend)
		if filter != test.filter || strings.Join(args, " ") != strings.Join(test.want, " ") {
			t.Fatalf("%s %s: %q %v, want %v", test.backend, test.level, filter, args, test.want)
		}
	}
	rated := plan("5.1")
	rated.ExpectedFrameRate = 30
	if filter, args := LiveOutputLimits(rated, "software"); filter != "fps=30" || args[0] != "-profile:v" {
		t.Fatalf("software frame rate = %q %v", filter, args)
	}
	if filter, args := LiveOutputLimits(rated, "vaapi"); filter != "" || args[0] != "-r" || args[1] != "30" {
		t.Fatalf("vaapi frame rate = %q %v", filter, args)
	}
	if filter, args := LiveOutputLimits(Plan{Video: Stream{Action: ActionCopy}, ExpectedFrameRate: 30, OutputLevel: "5.2"},
		"software"); filter != "" || len(args) != 0 {
		t.Fatalf("a copied video got encoder limits: %q %v", filter, args)
	}
}

func TestFitHardwareLevelMovesToALevelTheEncoderNamesWithinTheCeiling(t *testing.T) {
	small := Plan{Video: Stream{Action: ActionTranscode, OutputCodec: "h264"}, OutputLevel: "2.1",
		ExpectedWidth: 480, ExpectedHeight: 270}
	if !FitHardwareLevel(&small, "videotoolbox", 0, 30) || small.OutputLevel != "3.0" {
		t.Fatalf("VideoToolbox 2.1 plan became %q", small.OutputLevel)
	}
	tight := Plan{Video: Stream{Action: ActionTranscode, OutputCodec: "h264"}, OutputLevel: "2.1",
		ExpectedWidth: 480, ExpectedHeight: 270}
	if FitHardwareLevel(&tight, "videotoolbox", 21, 30) {
		t.Fatalf("a 2.1 ceiling VideoToolbox cannot name was accepted: %q", tight.OutputLevel)
	}
	nvenc := Plan{Video: Stream{Action: ActionTranscode, OutputCodec: "h264"}, OutputLevel: "2.1"}
	if !FitHardwareLevel(&nvenc, "nvidia", 0, 30) || nvenc.OutputLevel != "2.1" {
		t.Fatalf("NVENC kept %q", nvenc.OutputLevel)
	}
}

func TestOutputLevelWithinChecksThePackagedLevelAgainstTheCeiling(t *testing.T) {
	plan := Plan{Video: Stream{Action: ActionTranscode, OutputCodec: "h264"}, OutputLevel: "5.1", LevelCeiling: "5.2"}
	if !OutputLevelWithin(plan, 52) || OutputLevelWithin(plan, 60) {
		t.Fatal("measured level check")
	}
	if OutputLevelWithin(plan, 0) {
		t.Fatal("a stream whose level could not be measured passed the ceiling")
	}
	if !OutputLevelWithin(Plan{Video: Stream{Action: ActionCopy}}, 62) {
		t.Fatal("a copied stream was level-checked")
	}
}

func TestResolveTreatsLevelsBelowTenAsUndeclared(t *testing.T) {
	plan, ok := Resolve(Source{Container: "mp4", VideoCodec: "vp9", AudioCodec: "aac", Width: 1920, Height: 1080,
		FrameRate: 30, Bitrate: 8_000_000}, Client{Containers: []string{"mp4"}, VideoCodecs: []string{"h264"},
		AudioCodecs: []string{"aac"}, MaxH264Level: 5, AllowTranscode: true})
	if !ok || plan.LevelCeiling != "5.2" || plan.ExpectedWidth != 1920 {
		t.Fatalf("level 5 read as %q, %dx%d", plan.LevelCeiling, plan.ExpectedWidth, plan.ExpectedHeight)
	}
}

func TestResolveNeverCopiesDolbyVisionProfile7UnlessTheClientDeclaresIt(t *testing.T) {
	source := Source{Container: "mp4", VideoCodec: "hevc", AudioCodec: "aac", HDRFormat: "dolby_vision",
		DolbyVisionProfile: 7, Width: 3840, Height: 2160, Bitrate: 40_000_000}
	client := Client{Containers: []string{"mp4"}, VideoCodecs: []string{"hevc", "h264"}, AudioCodecs: []string{"aac"},
		HDRFormats: []string{"hdr10", "dolby_vision"}, AllowRemux: true, AllowTranscode: true}
	plan, ok := Resolve(source, client)
	if !ok || plan.Video.Action != ActionTranscode || !plan.ToneMapHDR || !contains(plan.ReasonCodes, ReasonHDRUnsupported) {
		t.Fatalf("dual-layer profile 7 was not tone-mapped: %#v ok=%t", plan, ok)
	}
	client.HDRFormats = append(client.HDRFormats, DolbyVisionProfile7)
	if plan, ok := Resolve(source, client); !ok || plan.Intent != IntentDirect {
		t.Fatalf("a client declaring profile 7 was not sent it as is: %#v ok=%t", plan, ok)
	}
	source.DolbyVisionProfile = 8
	source.DolbyVisionCompatibility, source.Transfer = 1, "smpte2084"
	client.HDRFormats = []string{"dolby_vision"}
	if plan, ok := Resolve(source, client); !ok || plan.Intent != IntentDirect {
		t.Fatalf("profile 8 lost direct play: %#v ok=%t", plan, ok)
	}
}

func TestBudgetReasonNamesWhoseLimitWasMissed(t *testing.T) {
	for _, test := range []struct {
		name   string
		client Client
		want   string
	}{
		{"client cap", Client{MaxBitrate: 1_000_000}, ReasonBitrateExceedsClient},
		{"policy cap", Client{PolicyMaxBitrate: 1_000_000}, ReasonBitrateExceedsPolicy},
		{"tighter policy", Client{MaxBitrate: 5_000_000, PolicyMaxBitrate: 1_000_000}, ReasonBitrateExceedsPolicy},
		{"tighter client", Client{MaxBitrate: 1_000_000, PolicyMaxBitrate: 5_000_000}, ReasonBitrateExceedsClient},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := test.client
			client.Containers, client.VideoCodecs, client.AudioCodecs = []string{"mp4"}, []string{"h264"}, []string{"eac3"}
			client.AllowTranscode = true
			plan, ok := Resolve(Source{Container: "mkv", VideoCodec: "hevc", AudioCodec: "eac3", Width: 1920, Height: 1080,
				Bitrate: 8_000_000, AudioBitrate: 1_536_000}, client)
			if ok || BudgetReason(plan) != test.want {
				t.Fatalf("budget reason %q, want %q (ok=%t)", BudgetReason(plan), test.want, ok)
			}
		})
	}
}

func TestResolveSizesAnAudioOnlyConversionToTheBudget(t *testing.T) {
	source := Source{Container: "mp4", VideoCodec: "h264", AudioCodec: "ac3", Width: 320, Height: 180,
		Bitrate: 350_000, AudioBitrate: 192_000}
	client := Client{Containers: []string{"mp4"}, VideoCodecs: []string{"h264"}, AudioCodecs: []string{"aac"},
		MaxBitrate: 400_000, AllowRemux: true, AllowTranscode: true}
	plan, ok := Resolve(source, client)
	if !ok || plan.Video.Action != ActionCopy || plan.Audio.Action != ActionTranscode ||
		plan.BitrateBudget != 400_000 || plan.ExpectedAudioBitrate != 242_000 {
		t.Fatalf("audio-only plan: video %s audio %s budget %d aac %d (ok=%t)", plan.Video.Action,
			plan.Audio.Action, plan.BitrateBudget, plan.ExpectedAudioBitrate, ok)
	}
	if DeliveredBitrateLimit(plan) != 400_000 {
		t.Fatalf("the package check would not measure the audio-only plan: %d", DeliveredBitrateLimit(plan))
	}
}

func TestResolveConvertsCopiedVideoWhenItLeavesNoRoomForAudio(t *testing.T) {
	for _, test := range []struct {
		name                string
		bitrate, audio, cap int64
	}{
		{"known audio, tight cap", 350_000, 192_000, 200_000},
		{"unknown audio counts the whole container", 350_000, 0, 400_000},
	} {
		t.Run(test.name, func(t *testing.T) {
			plan, ok := Resolve(Source{Container: "mp4", VideoCodec: "h264", AudioCodec: "ac3", Width: 320, Height: 180,
				Bitrate: test.bitrate, AudioBitrate: test.audio}, Client{Containers: []string{"mp4"},
				VideoCodecs: []string{"h264"}, AudioCodecs: []string{"aac"}, MaxBitrate: test.cap, AllowRemux: true,
				AllowTranscode: true})
			if !ok || plan.Video.Action != ActionTranscode || !contains(plan.ReasonCodes, ReasonBitrateExceedsClient) ||
				plan.ExpectedBitrate+plan.ExpectedAudioBitrate > test.cap {
				t.Fatalf("plan %s %v video %d audio %d (ok=%t)", plan.Video.Action, plan.ReasonCodes,
					plan.ExpectedBitrate, plan.ExpectedAudioBitrate, ok)
			}
		})
	}
}

func TestResolveToneMapsDolbyVisionWhoseProfileIsUnknown(t *testing.T) {
	source := Source{Container: "mp4", VideoCodec: "hevc", AudioCodec: "aac", HDRFormat: "dolby_vision",
		Width: 3840, Height: 2160, Bitrate: 40_000_000}
	client := Client{Containers: []string{"mp4"}, VideoCodecs: []string{"hevc", "h264"}, AudioCodecs: []string{"aac"},
		HDRFormats: []string{"dolby_vision"}, AllowRemux: true, AllowTranscode: true}
	for _, profile := range []int64{-1, 0} {
		source.DolbyVisionProfile = profile
		if plan, ok := Resolve(source, client); !ok || !plan.ToneMapHDR {
			t.Fatalf("profile %d (unknown) was copied: %#v ok=%t", profile, plan, ok)
		}
	}
	client.HDRFormats = []string{DolbyVisionProfile5, DolbyVisionProfile7, DolbyVisionProfile8, DolbyVisionProfile10}
	if plan, ok := Resolve(source, client); !ok || plan.Intent != IntentDirect {
		t.Fatalf("a client that plays every profile was refused: %#v ok=%t", plan, ok)
	}
}

func TestHEVCOutputArgumentsPerBackend(t *testing.T) {
	plan := func(level string) Plan {
		return Plan{Video: Stream{Action: ActionTranscode, OutputCodec: "hevc"}, OutputLevel: level}
	}
	for _, test := range []struct {
		backend, level string
		want           []string
	}{
		{"nvidia", "6.1", []string{"-profile:v", "main", "-level:v", "6.1", "-tag:v", "hvc1"}},
		{"amf", "5.1", []string{"-profile:v", "main", "-level:v", "5.1", "-tag:v", "hvc1"}},
		{"qsv", "6.1", []string{"-profile:v", "main", "-level:v", "61", "-tier:v", "main", "-tag:v", "hvc1"}},
		{"qsv", "4.0", []string{"-profile:v", "main", "-level:v", "40", "-tier:v", "main", "-tag:v", "hvc1"}},
		{"vaapi", "6.0", []string{"-profile:v", "main", "-level:v", "6", "-tag:v", "hvc1"}},
		{"vaapi", "5.1", []string{"-profile:v", "main", "-level:v", "5.1", "-tag:v", "hvc1"}},
		{"videotoolbox", "6.1", []string{"-profile:v", "main", "-tag:v", "hvc1"}},
		{"v4l2m2m", "5.1", []string{"-tag:v", "hvc1"}},
	} {
		_, args := LiveOutputLimitsFor(plan(test.level), test.backend, false)
		if strings.Join(args, " ") != strings.Join(test.want, " ") {
			t.Errorf("%s %s: %v, want %v", test.backend, test.level, args, test.want)
		}
	}
	rated := plan("5.1")
	rated.ExpectedFrameRate = 30
	if _, args := LiveOutputLimitsFor(rated, "nvidia", true); strings.Join(args, " ") !=
		"-r 30 -profile:v main -level:v 5.1 -tag:v hvc1" {
		t.Fatalf("GPU frames: %v", args)
	}
}

func TestFitHardwareLevelKeepsHEVCLevelsEveryEncoderNames(t *testing.T) {
	for _, backend := range []string{"nvidia", "qsv", "vaapi", "amf", "videotoolbox", "v4l2m2m"} {
		hevc := Plan{Video: Stream{Action: ActionTranscode, OutputCodec: "hevc"}, OutputLevel: "6.1",
			ExpectedWidth: 8192, ExpectedHeight: 4096}
		if fits := FitHardwareLevel(&hevc, backend, 0, 60); !fits || hevc.OutputLevel != "6.1" || hevc.ExpectedWidth != 8192 {
			t.Errorf("%s: fits=%t level=%s frame=%dx%d", backend, fits, hevc.OutputLevel, hevc.ExpectedWidth, hevc.ExpectedHeight)
		}
	}
	software := Plan{Video: Stream{Action: ActionTranscode, OutputCodec: "hevc"}, OutputLevel: "5.1"}
	if FitHardwareLevel(&software, "software", 0, 30) {
		t.Fatal("software accepted an HEVC plan")
	}
}

func TestBitmapSubtitlesNeverRequireWebVTT(t *testing.T) {
	client := Client{Containers: []string{"mp4"}, VideoCodecs: []string{"h264"}, AudioCodecs: []string{"aac"}, SubtitleFormats: []string{"webvtt"}, AllowRemux: true, AllowTranscode: true}
	for _, codec := range []string{"hdmv_pgs_subtitle", "dvd_subtitle", "dvb_subtitle", "xsub", "unknown"} {
		for _, audio := range []string{"aac", "dts"} {
			p, ok := Resolve(Source{Container: "matroska", VideoCodec: "h264", AudioCodec: audio, SubtitleCodec: codec}, client)
			if !ok || p.Subtitle.Action != ActionOmit || p.Subtitle.OutputCodec != "" || !contains(p.ReasonCodes, ReasonSubtitleOmitted) || p.Video.Action != ActionCopy || (audio == "dts") != (p.Audio.Action == ActionTranscode) {
				t.Errorf("%s/%s: %#v", codec, audio, p)
			}
		}
	}
	client.AllowTranscode = false
	src := Source{Container: "matroska", VideoCodec: "h264", AudioCodec: "aac", SubtitleCodec: "hdmv_pgs_subtitle"}
	if p, ok := Resolve(src, client); !ok || p.Intent != IntentRemux || p.Subtitle.Action != ActionOmit {
		t.Errorf("remux without transcoding: %#v", p)
	}
	client.Containers = []string{"matroska"}
	if p, ok := Resolve(src, client); !ok || p.Subtitle.Action != ActionOmit || contains(p.ReasonCodes, "all_streams_compatible") {
		t.Errorf("unsupported bitmap reported compatible: %#v", p)
	}
	client.SubtitleFormats = append(client.SubtitleFormats, src.SubtitleCodec)
	if p, ok := Resolve(src, client); !ok || p.Intent != IntentDirect || p.Subtitle.Action != ActionCopy {
		t.Errorf("native direct playback: %#v", p)
	}
	client.AllowTranscode = true
	src.AudioCodec = "dts"
	if p, ok := Resolve(src, client); !ok || p.Subtitle.Action != ActionOmit || p.Audio.Action != ActionTranscode {
		t.Errorf("native bitmap in WebVTT package: %#v", p)
	}
}

// AAC out of a transport or program stream is converted where it would be copied; other sources keep their plans.
func TestResolveConvertsCopiedAACOfTransportStreams(t *testing.T) {
	const container, audio = "container_unsupported,container_requires_remux", "audio_conversion_required"
	for _, test := range []struct {
		name, container, video, audio string
		clientAudio                   []string
		intent                        Intent
		action                        Action
		reasons                       string
		audioBitrate                  int64
	}{
		{"transport stream", "mpegts", "h264", "aac", []string{"aac"}, IntentTranscode, ActionTranscode, audio, 640_000},
		{"program stream", "mpeg", "h264", "aac", []string{"aac"}, IntentTranscode, ActionTranscode, audio, 640_000},

		{"MP4", "mov,mp4,m4a,3gp,3g2,mj2", "h264", "aac", []string{"aac"}, IntentDirect, ActionCopy, "all_streams_compatible", 0},
		{"Matroska", "matroska,webm", "h264", "aac", []string{"aac"}, IntentRemux, ActionCopy, container, 0},
		{"AC-3 the client plays", "mpegts", "h264", "ac3", []string{"aac", "ac3"}, IntentRemux, ActionCopy, container, 0},
		{"AC-3 it does not play", "mpegts", "h264", "ac3", []string{"aac"}, IntentTranscode, ActionTranscode, audio, 640_000},
		{"AAC in LATM", "mpegts", "h264", "aac_latm", []string{"aac"}, IntentTranscode, ActionTranscode, audio, 640_000},
		{"converted picture", "mpegts", "hevc", "aac", []string{"aac"}, IntentTranscode, ActionCopy, "video_codec_unsupported", 192_000},
	} {
		t.Run(test.name, func(t *testing.T) {
			plan, ok := Resolve(Source{Container: test.container, VideoCodec: test.video, AudioCodec: test.audio, Width: 1920,
				Height: 1080, Bitrate: 8_000_000, AudioBitrate: 192_000}, Client{Containers: []string{"mp4"},
				VideoCodecs: []string{"h264"}, AudioCodecs: test.clientAudio, MaxWidth: 1920, MaxHeight: 1080,
				MaxBitrate: 20_000_000, AllowRemux: true, AllowTranscode: true})
			if !ok || plan.Intent != test.intent || plan.Audio.Action != test.action ||
				strings.Join(plan.ReasonCodes, ",") != test.reasons || plan.ExpectedAudioBitrate != test.audioBitrate {
				t.Fatalf("unexpected plan: %#v ok=%t", plan, ok)
			}
		})
	}
}
