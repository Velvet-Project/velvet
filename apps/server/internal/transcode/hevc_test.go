package transcode

import (
	"reflect"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/hwgraph"
)

// hevc8KSource is 8K VR at 60 fps that a 40 Mbit/s client must have converted.
var hevc8KSource = Source{Container: "matroska", VideoCodec: "hevc", AudioCodec: "aac", Width: 8192, Height: 4096,
	FrameRate: 60, Bitrate: 120_000_000}

func hevcClient(class hwgraph.HEVCClass, level int64, codecs ...string) Client {
	return Client{Containers: []string{"mp4"}, VideoCodecs: codecs, AudioCodecs: []string{"aac"},
		MaxWidth: 8192, MaxHeight: 8192, MaxBitrate: 40_000_000, MaxH264Level: 52, MaxHEVCLevel: level,
		HEVCClass: class, AllowRemux: true, AllowTranscode: true}
}

func TestResolveConvertsToHEVCOnlyWithAProvenClass(t *testing.T) {
	for _, test := range []struct {
		name          string
		client        Client
		ok            bool
		codec         string
		width, height int64
		level         string
	}{
		{"8K class, level 6.1", hevcClient(hwgraph.HEVC8K, 61, "h264", "hevc"), true, "hevc", 5792, 2896, "6.0"},
		{"no level declared is 5.1", hevcClient(hwgraph.HEVC8K, 0, "h264", "hevc"), true, "hevc", 4096, 2048, "5.1"},
		{"HEVC only with no level declared is 5.1", hevcClient(hwgraph.HEVC8K, 0, "hevc"), true, "hevc", 4096, 2048, "5.1"},
		{"the 4K class caps the frame", hevcClient(hwgraph.HEVC4K, 61, "h264", "hevc"), true, "hevc", 2974, 1486, "5.1"},
		{"no class stays H.264", hevcClient(hwgraph.HEVCNone, 61, "h264", "hevc"), true, "h264", 4096, 2048, "5.2"},
		{"a client without hevc stays H.264", hevcClient(hwgraph.HEVC8K, 61, "h264"), true, "h264", 4096, 2048, "5.2"},
		{"HEVC alone with a class", hevcClient(hwgraph.HEVC8K, 61, "hevc"), true, "hevc", 5792, 2896, "6.0"},
		{"HEVC alone without a class", hevcClient(hwgraph.HEVCNone, 61, "hevc"), false, "", 0, 0, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			plan, ok := Resolve(hevc8KSource, test.client)
			if ok != test.ok {
				t.Fatalf("ok = %t, want %t (%+v)", ok, test.ok, plan)
			}
			if !ok {
				return
			}
			if plan.Video.Action != ActionTranscode || plan.Video.OutputCodec != test.codec ||
				plan.ExpectedWidth != test.width || plan.ExpectedHeight != test.height || plan.OutputLevel != test.level {
				t.Fatalf("plan = %s %dx%d level %s, want %s %dx%d level %s", plan.Video.OutputCodec,
					plan.ExpectedWidth, plan.ExpectedHeight, plan.OutputLevel, test.codec, test.width, test.height, test.level)
			}
		})
	}
}

func TestResolveFitsHEVCToTheProvenFrameRate(t *testing.T) {
	for _, test := range []struct {
		name          string
		class         hwgraph.HEVCClass
		width, height int64
		rate, limit   float64
		wantW, wantH  int64
	}{
		{"8K30", hwgraph.HEVC8K, 8192, 4096, 30, 0, 8192, 4096},
		{"8K at an unknown rate", hwgraph.HEVC8K, 8192, 4096, 0, 0, 8192, 4096},
		{"8K60 with a 30 fps limit", hwgraph.HEVC8K, 8192, 4096, 60, 30, 8192, 4096},
		{"4K60", hwgraph.HEVC4K, 4096, 2160, 60, 0, 2896, 1526},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := hevc8KSource
			source.Width, source.Height, source.FrameRate = test.width, test.height, test.rate
			client := hevcClient(test.class, 61, "hevc")
			client.MaxFrameRate = test.limit
			plan, ok := Resolve(source, client)
			if !ok || !HEVCOutput(plan) || plan.ExpectedWidth != test.wantW || plan.ExpectedHeight != test.wantH {
				t.Fatalf("plan = %s %dx%d, want HEVC %dx%d", plan.Video.OutputCodec, plan.ExpectedWidth,
					plan.ExpectedHeight, test.wantW, test.wantH)
			}
		})
	}
}

func TestResolveHoldsHEVCToTheClientsLevelCeiling(t *testing.T) {
	plan, ok := Resolve(hevc8KSource, hevcClient(hwgraph.HEVC8K, 0, "h264", "hevc"))
	if !ok || plan.LevelCeiling != "5.1" || plan.ExpectedBitrate > 40_000_000 {
		t.Fatalf("default HEVC ceiling = %q bitrate %d", plan.LevelCeiling, plan.ExpectedBitrate)
	}
	plan, ok = Resolve(hevc8KSource, hevcClient(hwgraph.HEVC8K, 62, "h264", "hevc"))
	if !ok || plan.LevelCeiling != "6.2" || plan.OutputLevel != "6.0" {
		t.Fatalf("a 6.2 client is still tagged with the lowest level that holds the conversion: %q in %q", plan.OutputLevel,
			plan.LevelCeiling)
	}
	if _, ok := Resolve(hevc8KSource, hevcClient(hwgraph.HEVC8K, 63, "h264", "hevc")); ok {
		t.Fatal("an HEVC level above 6.2 was accepted")
	}
}

func TestResolveStillCopiesAnHEVCSourceTheClientPlays(t *testing.T) {
	client := hevcClient(hwgraph.HEVC8K, 61, "h264", "hevc")
	client.MaxBitrate, client.Containers = 200_000_000, []string{"matroska", "mp4"}
	plan, ok := Resolve(hevc8KSource, client)
	if !ok || plan.Video.Action != ActionCopy {
		t.Fatalf("a playable HEVC source was converted: %+v", plan.Video)
	}
}

func TestOutputLevelWithinReadsHEVCLevelsOnTheirOwnScale(t *testing.T) {
	plan := Plan{Video: Stream{Action: ActionTranscode, OutputCodec: "hevc"}, OutputLevel: "5.1", LevelCeiling: "5.1"}
	// FFprobe reports HEVC general_level_idc: 30 times the level.
	if !OutputLevelWithin(plan, 153) || !OutputLevelWithin(plan, 120) {
		t.Fatal("levels 5.1 and 4.0 were refused under a 5.1 ceiling")
	}
	if OutputLevelWithin(plan, 156) || OutputLevelWithin(plan, 0) || OutputLevelWithin(plan, 154) {
		t.Fatal("5.2, an unmeasured level or a malformed one passed a 5.1 ceiling")
	}
}

func TestPlanAsH264ConvertsAnHEVCPlanToTheSoftwareRung(t *testing.T) {
	plan, ok := Resolve(hevc8KSource, hevcClient(hwgraph.HEVC8K, 61, "h264", "hevc"))
	if !ok || !HEVCOutput(plan) {
		t.Fatalf("setup: %+v", plan.Video)
	}
	PlanAsH264(&plan, 51, 60)
	// H.264 5.1 at 60 fps holds a 2:1 frame of about 2896x1448 (the shrink loop may land a step below).
	if HEVCOutput(plan) || plan.Video.OutputCodec != "h264" || plan.LevelCeiling != "5.1" || plan.OutputLevel != "5.1" ||
		plan.ExpectedWidth > 2896 || plan.ExpectedWidth < 2800 {
		t.Fatalf("H.264 plan = %s %dx%d level %s ceiling %s", plan.Video.OutputCodec, plan.ExpectedWidth,
			plan.ExpectedHeight, plan.OutputLevel, plan.LevelCeiling)
	}
	h264 := plan
	PlanAsH264(&h264, 51, 60)
	if !reflect.DeepEqual(h264, plan) {
		t.Fatal("PlanAsH264 changed an H.264 plan")
	}
}
