package transcode

import (
	"crypto/sha256"
	"encoding/json"
	"testing"
)

func TestResolveHDRLadder(t *testing.T) {
	hdr10Client := []string{"hdr10"}
	for _, test := range []struct {
		name             string
		format, transfer string
		profile, compat  int64
		formats, blocked []string
		codec            string
		videoCodecs      []string
		audioCodec       string
		allowRemux       bool
		intent           Intent
		delivered        string
		strip, toneMap   bool
	}{
		{"hdr10 listed", "hdr10", "smpte2084", 0, 0, hdr10Client, nil, "", nil, "", true, IntentDirect, "hdr10", false, false},
		{"hdr10 unlisted", "hdr10", "smpte2084", 0, 0, nil, nil, "", nil, "", true, IntentTranscode, "sdr", false, true},
		{"hdr10 blocked", "hdr10", "smpte2084", 0, 0, hdr10Client, []string{"hdr10"}, "", nil, "", true, IntentTranscode, "sdr", false, true},
		{"8.1 explicit", "dolby_vision", "smpte2084", 8, 1, []string{"dolby_vision_8"}, nil, "", nil, "", true, IntentDirect, "dolby_vision", false, false},
		{"8.1 bare", "dolby_vision", "smpte2084", 8, 1, []string{"dolby_vision"}, nil, "", nil, "", true, IntentDirect, "dolby_vision", false, false},
		{"8.1 hdr10 only", "dolby_vision", "smpte2084", 8, 1, hdr10Client, nil, "", nil, "", true, IntentRemux, "hdr10", true, false},
		{"8.1 hdr10 only, no remux", "dolby_vision", "smpte2084", 8, 1, hdr10Client, nil, "", nil, "", false, IntentTranscode, "hdr10", true, false},
		{"8.1 hdr10 only, codec unsupported", "dolby_vision", "smpte2084", 8, 1, hdr10Client, nil, "", []string{"h264"}, "", true, IntentTranscode, "sdr", false, true},
		{"8.1 hdr10 only, audio converted", "dolby_vision", "smpte2084", 8, 1, hdr10Client, nil, "", nil, "dts", true, IntentTranscode, "hdr10", true, false},
		{"8.1 sdr client", "dolby_vision", "smpte2084", 8, 1, nil, nil, "", nil, "", true, IntentTranscode, "sdr", false, true},
		{"8.1 dv blocked", "dolby_vision", "smpte2084", 8, 1, []string{"dolby_vision_8", "hdr10"}, []string{"dolby_vision_8"}, "", nil, "", true, IntentRemux, "hdr10", true, false},
		{"8.1 legacy block", "dolby_vision", "smpte2084", 8, 1, []string{"dolby_vision", "hdr10"}, []string{"dolby_vision"}, "", nil, "", true, IntentRemux, "hdr10", true, false},
		{"8.1 id disagrees", "dolby_vision", "arib-std-b67", 8, 1, hdr10Client, nil, "", nil, "", true, IntentTranscode, "sdr", false, true},
		{"8.4 hlg client", "dolby_vision", "arib-std-b67", 8, 4, []string{"hlg"}, nil, "", nil, "", true, IntentRemux, "hlg", true, false},
		{"8.2 sdr client", "dolby_vision", "bt709", 8, 2, nil, nil, "", nil, "", true, IntentRemux, "sdr", true, false},
		{"5 bare", "dolby_vision", "smpte2084", 5, 0, []string{"dolby_vision", "hdr10"}, nil, "", nil, "", true, IntentTranscode, "sdr", false, true},
		{"5 explicit", "dolby_vision", "smpte2084", 5, 0, []string{"dolby_vision_5"}, nil, "", nil, "", true, IntentDirect, "dolby_vision", false, false},
		{"7 bare", "dolby_vision", "smpte2084", 7, 6, []string{"dolby_vision", "hdr10"}, nil, "", nil, "", true, IntentRemux, "hdr10", true, false},
		{"7 explicit", "dolby_vision", "smpte2084", 7, 6, []string{"dolby_vision_7"}, nil, "", nil, "", true, IntentDirect, "dolby_vision", false, false},
		{"10.0 bare", "dolby_vision", "smpte2084", 10, 0, []string{"dolby_vision", "hdr10"}, nil, "", nil, "", true, IntentTranscode, "sdr", false, true},
		{"10.1 bare", "dolby_vision", "smpte2084", 10, 1, []string{"dolby_vision"}, nil, "", nil, "", true, IntentDirect, "dolby_vision", false, false},
		{"unknown, partial list", "dolby_vision", "smpte2084", -1, -1, []string{"dolby_vision", "dolby_vision_7", "hdr10"}, nil, "", nil, "", true, IntentTranscode, "sdr", false, true},
		{"9 sdr client", "dolby_vision", "bt709", 9, 2, nil, nil, "h264", nil, "", true, IntentTranscode, "sdr", false, true},
		{"9 bare", "dolby_vision", "bt709", 9, 2, []string{"dolby_vision"}, nil, "h264", nil, "", true, IntentDirect, "dolby_vision", false, false},
		{"4 sdr client", "dolby_vision", "bt709", 4, 2, nil, nil, "", nil, "", true, IntentRemux, "sdr", true, false},
		{"unknown, every profile", "dolby_vision", "smpte2084", -1, -1, []string{"dolby_vision_5", "dolby_vision_7", "dolby_vision_8", "dolby_vision_10"}, nil, "", nil, "", true, IntentDirect, "dolby_vision", false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			codec := test.codec
			switch {
			case codec != "":
			case test.profile == 10:
				codec = "av1"
			default:
				codec = "hevc"
			}
			videoCodecs := test.videoCodecs
			if videoCodecs == nil {
				videoCodecs = []string{"hevc", "av1", "h264"}
			}
			audioCodec := test.audioCodec
			if audioCodec == "" {
				audioCodec = "aac"
			}
			plan, ok := Resolve(Source{Container: "mp4", VideoCodec: codec, AudioCodec: audioCodec, HDRFormat: test.format,
				Transfer: test.transfer, DolbyVisionProfile: test.profile, DolbyVisionCompatibility: test.compat,
				Width: 3840, Height: 2160, Bitrate: 20_000_000},
				Client{Containers: []string{"mp4"}, VideoCodecs: videoCodecs, AudioCodecs: []string{"aac"},
					HDRFormats: test.formats, HDRBlocked: test.blocked, AllowRemux: test.allowRemux, AllowTranscode: true})
			if !ok || plan.Intent != test.intent || plan.DeliveredHDRFormat != test.delivered ||
				plan.StripDolbyVision != test.strip || plan.ToneMapHDR != test.toneMap {
				t.Fatalf("intent %s delivered %q strip %t tone map %t reasons %v (ok=%t)", plan.Intent,
					plan.DeliveredHDRFormat, plan.StripDolbyVision, plan.ToneMapHDR, plan.ReasonCodes, ok)
			}
			if test.strip && (!contains(plan.ReasonCodes, ReasonDolbyVisionUnsupported) ||
				!contains(plan.ReasonCodes, ReasonDolbyVisionBaseLayer) || plan.DolbyVisionProfile != test.profile) {
				t.Fatalf("strip plan reasons %v profile %d", plan.ReasonCodes, plan.DolbyVisionProfile)
			}
		})
	}
}

func TestHDRDisplayKeyNamesWhatWasDelivered(t *testing.T) {
	dv := Source{VideoCodec: "hevc", HDRFormat: "dolby_vision", Transfer: "smpte2084", DolbyVisionProfile: 8, DolbyVisionCompatibility: 1}
	for _, test := range []struct {
		name   string
		source Source
		client Client
		want   string
	}{
		{"as is", dv, Client{HDRFormats: []string{"dolby_vision_8"}}, "dolby_vision_8"},
		{"base layer", dv, Client{HDRFormats: []string{"hdr10"}}, "hdr10"},
		{"tone mapped", dv, Client{}, ""},
		{"hlg", Source{HDRFormat: "hlg"}, Client{HDRFormats: []string{"hlg"}}, "hlg"},
		{"sdr", Source{}, Client{}, ""},
	} {
		if got := HDRDisplayKey(test.source, test.client); got != test.want {
			t.Errorf("%s: key %q, want %q", test.name, got, test.want)
		}
	}
}

func TestIdentityPlanKeepsOlderDigests(t *testing.T) {
	client := Client{Containers: []string{"mp4"}, VideoCodecs: []string{"hevc", "h264"}, AudioCodecs: []string{"aac"},
		HDRFormats: []string{"hdr10"}, MaxWidth: 3840, MaxHeight: 2160, MaxBitrate: 40_000_000, AllowRemux: true,
		AllowTranscode: true}
	digest := func(plan Plan) [32]byte {
		data, err := json.Marshal(plan)
		if err != nil {
			t.Fatal(err)
		}
		return sha256.Sum256(data)
	}
	for _, test := range []struct {
		name   string
		source Source
		client Client
		same   bool
	}{
		{"sdr", Source{Container: "mp4", VideoCodec: "hevc", AudioCodec: "aac", Width: 1920, Height: 1080}, client, true},
		{"hdr10 as is", Source{Container: "mp4", VideoCodec: "hevc", AudioCodec: "aac", HDRFormat: "hdr10",
			Transfer: "smpte2084", Width: 1920, Height: 1080}, client, true},
		{"tone mapped", Source{Container: "mp4", VideoCodec: "hevc", AudioCodec: "aac", HDRFormat: "hlg",
			Transfer: "arib-std-b67", Width: 1920, Height: 1080}, client, true},
		{"dolby vision stripped", Source{Container: "mkv", VideoCodec: "hevc", AudioCodec: "aac", HDRFormat: "dolby_vision",
			Transfer: "smpte2084", DolbyVisionProfile: 8, DolbyVisionCompatibility: 1, Width: 1920, Height: 1080},
			client, false},
	} {
		plan, ok := Resolve(test.source, test.client)
		if !ok || plan.DeliveredHDRFormat == "" || plan.ToneMapHDR != (test.name == "tone mapped") ||
			plan.StripDolbyVision == test.same {
			t.Fatalf("%s: plan %+v ok=%t", test.name, plan, ok)
		}
		older := plan
		older.DeliveredHDRFormat, older.StripDolbyVision, older.DolbyVisionProfile, older.DolbyVisionCompatibility = "", false, 0, 0
		if same := digest(IdentityPlan(plan)) == digest(older); same != test.same {
			t.Errorf("%s: identity matches the pre-HDR-ladder plan: %t, want %t", test.name, same, test.same)
		}
	}
}

func TestDeliveredHDRFallsBackForStoredPlans(t *testing.T) {
	if got := DeliveredHDR(Plan{HDRFormat: "hdr10"}); got != "hdr10" {
		t.Fatalf("stored HDR10 plan delivered %q", got)
	}
	if got := DeliveredHDR(Plan{HDRFormat: "hdr10", ToneMapHDR: true}); got != "sdr" {
		t.Fatalf("stored tone-mapped plan delivered %q", got)
	}
	if got := DeliveredHDR(Plan{DeliveredHDRFormat: "hlg"}); got != "hlg" {
		t.Fatalf("new plan delivered %q", got)
	}
}
