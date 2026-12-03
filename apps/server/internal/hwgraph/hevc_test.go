package hwgraph

import "testing"

func TestHEVCClassesHoldTheirFramesInEitherOrientation(t *testing.T) {
	for _, test := range []struct {
		class         HEVCClass
		width, height int64
		holds         bool
	}{
		{HEVC8K, 8192, 4096, true},
		{HEVC8K, 7680, 4320, true},
		{HEVC8K, 4096, 8192, true},
		{HEVC8K, 8192, 4098, false},
		{HEVC8K, 8194, 2000, false},
		{HEVC4K, 4096, 2160, true},
		{HEVC4K, 4096, 2048, true},
		{HEVC4K, 2160, 4096, true},
		{HEVC4K, 4096, 2304, false},
		{HEVC4K, 0, 0, false},
		{HEVCNone, 640, 360, false},
	} {
		if got := test.class.Holds(test.width, test.height, HEVCProbeFrameRate); got != test.holds {
			t.Errorf("%s holds %dx%d = %t, want %t", test.class, test.width, test.height, got, test.holds)
		}
	}
	if len(HEVCClasses) != 2 || HEVCClasses[0] != HEVC8K || HEVCClasses[1] != HEVC4K {
		t.Fatalf("classes are tried largest first: %v", HEVCClasses)
	}
	if HEVC8K.String() != "8192x4096" || HEVCNone.String() != "none" {
		t.Fatalf("names: %s %s", HEVC8K, HEVCNone)
	}
}
