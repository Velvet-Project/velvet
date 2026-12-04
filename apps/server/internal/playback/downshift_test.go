package playback

import (
	"math"
	"testing"
)

func TestDownshiftCapHalvesTheSessionOrTakes80PercentOfTheMeasure(t *testing.T) {
	for _, test := range []struct {
		name              string
		session, measured int64
		immersive         bool
		want              int64
	}{
		{"half the session", 20_000_000, 0, false, 10_000_000},
		{"80% of a slower measure", 20_000_000, 5_000_000, false, 4_000_000},
		{"half when the measure is faster", 20_000_000, 50_000_000, false, 10_000_000},
		{"the measure alone", 0, 5_000_000, false, 4_000_000},
		{"large measurement", 0, math.MaxInt64, false, 7_378_697_629_483_820_645},
		{"flat floor", 2_000_000, 0, false, 1_500_000},
		{"VR floor", 6_000_000, 0, true, 4_000_000},
		{"nothing known stays at the floor", 0, 0, false, 1_500_000},
	} {
		if got := DownshiftCap(test.session, test.measured, test.immersive); got != test.want {
			t.Errorf("%s: DownshiftCap = %d, want %d", test.name, got, test.want)
		}
	}
}

func TestStepUpCapDoublesUntilTheVersionsOwnBitrate(t *testing.T) {
	for _, test := range []struct{ current, version, want int64 }{
		{5_000_000, 40_000_000, 10_000_000}, {20_000_000, 40_000_000, 0}, {25_000_000, 40_000_000, 0},
		{5_000_000, 0, 0}, {0, 40_000_000, 0},
		{math.MaxInt64/2 + 1, math.MaxInt64, 0},
	} {
		if got := StepUpCap(test.current, test.version); got != test.want {
			t.Errorf("StepUpCap(%d, %d) = %d, want %d", test.current, test.version, got, test.want)
		}
	}
}

func TestTheOutputSizeFollowsTheCap(t *testing.T) {
	for bitrate, want := range map[int64]int64{16_000_000: 2160, 15_999_999: 1440, 9_000_000: 1440,
		5_000_000: 1080, 2_500_000: 720, 2_499_999: 480} {
		if got := NetworkFlatHeight(bitrate); got != want {
			t.Errorf("NetworkFlatHeight(%d) = %d, want %d", bitrate, got, want)
		}
	}
	for bitrate, want := range map[int64]int64{60_000_000: 8192, 40_000_000: 5760, 25_000_000: 4096,
		14_000_000: 2880, 8_000_000: 2160, 5_000_000: 1440, 4_999_999: 1080} {
		if got := NetworkVRWidth(bitrate); got != want {
			t.Errorf("NetworkVRWidth(%d) = %d, want %d", bitrate, got, want)
		}
	}
}
