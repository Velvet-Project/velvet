package storage

import "testing"

func TestPreviewUsesSourceSamplesOnlyForTheLegacyStartClip(t *testing.T) {
	t.Parallel()
	legacy := SeekAssetParameters{StartMS: 0, DurationMS: 10_000}
	if !previewUsesSourceSamples(legacy, 60_000) {
		t.Fatal("legacy 10s start clip was not replaced with source samples")
	}
	custom := SeekAssetParameters{StartMS: 12_000, DurationMS: 7_000}
	if previewUsesSourceSamples(custom, 60_000) {
		t.Fatal("custom range was treated as source samples")
	}
	wholeFile := SeekAssetParameters{StartMS: 0, DurationMS: 5_000}
	if !previewUsesSourceSamples(wholeFile, 5_000) {
		t.Fatal("short file requested at its full duration was not sampled")
	}
}

func TestWindowedPreviewSamplesFitBetweenBothSkips(t *testing.T) {
	t.Parallel()
	defaults := (ProcessingPolicy{}).PreviewWindow()
	mixed := PreviewSampling{Start: PreviewSkip{Unit: PreviewSkipPercent, Value: 25},
		End: PreviewSkip{Unit: PreviewSkipSeconds, Value: 8}}
	narrow := PreviewSampling{Start: PreviewSkip{Unit: PreviewSkipPercent, Value: 45},
		End: PreviewSkip{Unit: PreviewSkipPercent, Value: 45}}
	for _, test := range []struct {
		name                      string
		source                    int64
		policy                    PreviewSampling
		count                     int
		first, lastEnd, segmentMS int64
	}{
		{"long default", 600_000, defaults, 12, 10_000, 590_000, 750},
		{"short default", 20_000, defaults, 12, 1_000, 19_000, 750},
		{"short percent", 20_000, narrow, 12, 1_000, 19_000, 750},
		{"short fewer segments", 5_000, defaults, 6, 250, 4_750, 750},
		{"tiny uses remaining window", 500, defaults, 1, 25, 475, 450},
		{"millisecond", 1, defaults, 1, 0, 1, 1},
		{"unknown duration", 0, defaults, 0, 0, 0, 0},
		{"mixed units", 120_000, mixed, 12, 30_000, 114_000, 750},
		{"narrow percent window", 25_000, narrow, 3, 11_250, 13_750, 750},
	} {
		t.Run(test.name, func(t *testing.T) {
			samples := windowedPreviewSamples(test.source, test.policy)
			if len(samples) != test.count {
				t.Fatalf("got %d samples, want %d", len(samples), test.count)
			}
			if len(samples) == 0 {
				return
			}
			last := samples[len(samples)-1]
			if samples[0].StartMS != test.first || last.StartMS+last.DurationMS != test.lastEnd {
				t.Fatalf("preview does not fill the expected window: %#v", samples)
			}
			for i, sample := range samples {
				if sample.DurationMS != test.segmentMS {
					t.Fatalf("sample %d has duration %d, want %d", i, sample.DurationMS, test.segmentMS)
				}
				if i > 0 {
					previous := samples[i-1]
					if sample.StartMS < previous.StartMS+previous.DurationMS {
						t.Fatalf("samples overlap: #%d %#v, #%d %#v", i-1, previous, i, sample)
					}
					spacing := (last.StartMS - samples[0].StartMS) / int64(len(samples)-1)
					if gap := sample.StartMS - previous.StartMS; gap < spacing || gap > spacing+1 {
						t.Fatalf("samples are uneven: %#v", samples)
					}
				}
			}
		})
	}
}
