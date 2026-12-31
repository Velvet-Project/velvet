package playback

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

func aheadIndex(t *testing.T) *resumeIndex {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "source")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err = f.Truncate(100 << 20); err != nil {
		t.Fatal(err)
	}
	info, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	e := &resumeIndex{info: info, moovStart: 32, moovLen: 1<<20 - 32}
	for i := range int64(25) {
		e.times = append(e.times, i*1000)
		e.offsets = append(e.offsets, (1+4*i)<<20)
	}
	return e
}

func TestCephProbeRanges(t *testing.T) {
	e := aheadIndex(t)
	if got := e.probeRanges(50<<20, 5<<20, true); !slices.Equal(got, []sourceRange{{0, 2 << 20}}) {
		t.Fatalf("front moov and first packets: %v", got)
	}
	if got := e.probeRanges(0, 4<<20, true); len(got) > 0 {
		t.Fatalf("advised opening twice: %v", got)
	}
	e.moovStart, e.moovLen = 99<<20, 1<<20
	e.offsets[0] = 64 << 10
	if got := e.probeRanges(50<<20, 5<<20, true); !slices.Equal(got, []sourceRange{{0, 1088 << 10}, {99 << 20, 1 << 20}}) {
		t.Fatalf("tail moov: %v", got)
	}
	if got := e.probeRanges(0, 4<<20, false); len(got) > 0 {
		t.Fatalf("fresh index: %v", got)
	}
}

func TestCephAheadWindow(t *testing.T) {
	e := aheadIndex(t)
	for _, tc := range []struct{ ms, through, start, length int64 }{
		{1000, 0, 5, 32}, {2000, 37, 37, 4}, {2000, 41, 0, 0}, {24000, 99, 99, 1}, {24000, 100, 0, 0},
	} {
		if got := e.aheadRange(tc.ms, tc.through<<20); got != (sourceRange{tc.start << 20, tc.length << 20}) {
			t.Errorf("%v => %v", tc, got)
		}
	}
	e.times = []int64{0, 4000, 8000}
	e.offsets = []int64{1 << 20, 3 << 20, 5 << 20}
	if r := e.aheadRange(0, 0); r.length != 4<<20 {
		t.Fatalf("time cap: %v", r)
	}
	if r := e.aheadRange(4000, 0); r.length != 32<<20 {
		t.Fatalf("sparse byte cap: %v", r)
	}
}

func TestCephLongGOPPreroll(t *testing.T) {
	const mb = 1 << 20
	e := aheadIndex(t)
	e.times = []int64{0, 24024, 30030, 36036, 42042}
	e.offsets = []int64{mb, 5 * mb, 52 * mb, 80 * mb, 90 * mb}
	offset := e.offset(29000)
	// The output cursor cannot advance until FFmpeg reads through nearly
	// all 47 MiB from the previous keyframe. Cover the first segment too.
	start, n := e.startupRange(29000, offset, 1000, mb, true)
	if start != offset-256*1024 || n != 64*mb || start+n < e.offsets[2] {
		t.Fatalf("insufficient preroll: %d+%d", start, n)
	}
	if r := e.aheadRange(29000, start+n); r.length != 0 {
		t.Fatalf("repeated opening: %v", r)
	}
	// A follower already reading the same GOP needs only the extension.
	if r := e.aheadRange(29000, offset+32*mb); r != (sourceRange{37 * mb, 32 * mb}) {
		t.Fatalf("extension: %v", r)
	}
	if _, n := e.startupRange(29000, offset, 1000, mb, false); n > 12*mb {
		t.Fatal("speculative read expanded")
	}
	if _, n := e.startupRange(25000, offset, 1000, mb, true); n != 32*mb {
		t.Fatal("short preroll expanded")
	}
	e.offsets[2] = 99 * mb
	e.offsets, e.times = e.offsets[:3], e.times[:3]
	if r := e.aheadRange(29000, 0); r.length != 64*mb {
		t.Fatalf("oversized GOP uncapped: %v", r)
	}
	if r := e.aheadRange(34000, 0); r.length != mb {
		t.Fatalf("advice past EOF: %v", r)
	}
}

func TestCephAheadStopsWithRun(t *testing.T) {
	vod, _ := vodTestRunner(t, 0, 3)
	if next, ok := vod.nextReadPosition(t.Context(), "run", 0); !ok || next != 3 {
		t.Fatal(next, ok)
	}
	if _, ok := vod.nextReadPosition(t.Context(), "previous", 0); ok {
		t.Fatal("read across seek")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, ok := vod.nextReadPosition(ctx, "run", 0); ok {
		t.Fatal("cancelled run advanced")
	}
	vod.endRun(false)
	if _, ok := vod.nextReadPosition(t.Context(), "run", 0); ok {
		t.Fatal("finished run advanced")
	}
}

func TestWarmResumeAfterSample(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var w sourceWarmups
		sampled := make(chan int64, 2)
		release := make(chan struct{})
		run := func(ctx context.Context, i *sourceIntent) { sampled <- w.sample(i); <-release }
		w.schedule(t.Context(), &sourceIntent{owner: "a", blob: "one", run: run})
		if <-sampled != 0 {
			t.Fatal("unexpected initial seek")
		}
		next := &sourceIntent{owner: "a", blob: "one", run: run}
		next.position.Store(90000)
		w.schedule(t.Context(), next)
		close(release)
		synctest.Wait()
		if len(sampled) != 1 || <-sampled != 90000 || w.lastPosition != 90000 {
			t.Fatal("late resume lost")
		}
	})
}

func TestVODEdgeProbeOnlyWhileWaiting(t *testing.T) {
	vod, ids := vodTestRunner(t, 0, 0, "viewer")
	service := &DeliveryService{}
	service.vodSessions.Store("viewer", vod)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- service.AwaitSegment(ctx, "viewer", ids["viewer"][0]) }()
	select {
	case <-vod.edge:
	case <-time.After(time.Second):
		t.Fatal("no probe wake")
	}
	if vod.reading.Load() != 1 {
		t.Fatal("missing pending request")
	}
	cancel()
	if !errors.Is(<-done, context.Canceled) || vod.reading.Load() != 0 {
		t.Fatal("probe did not drain on cancellation")
	}
	vod.markPublished("viewer", []int{0})
	if err := service.AwaitSegment(t.Context(), "viewer", ids["viewer"][0]); err != nil || len(vod.edge) != 0 {
		t.Fatalf("buffered hit signalled probe: %v", err)
	}
}

func TestCephStartupRange(t *testing.T) {
	e := aheadIndex(t)
	for _, ms := range []int64{0, 9250, 24000} {
		offset := e.offsets[ms/1000]
		start, n := e.startupRange(ms, offset, 1000, 12<<20, true)
		if start != offset-(256<<10) || n != min(32<<20, e.info.Size()-start) {
			t.Fatalf("position %d: range %d+%d", ms, start, n)
		}
		if r := e.aheadRange(ms, start+n); r.length != 0 {
			t.Fatalf("opening repeated by follower: %v", r)
		}
		if _, n := e.startupRange(ms, offset, 1000, 12<<20, false); n > 12<<20 {
			t.Fatal("speculative read expanded")
		}
	}
	e.moovLen = 0
	if _, n := e.startupRange(0, e.offsets[0], 1000, 12<<20, true); n > 12<<20 {
		t.Fatal("unvalidated index expanded")
	}
}

func TestCephOpeningExtendsOnlyContiguousRecentAdvice(t *testing.T) {
	e := aheadIndex(t)
	e.advisedAt, e.advisedStart, e.advisedEnd = time.Now(), 5<<20, 17<<20
	for _, tc := range []struct{ start, length, from, n int64 }{
		{5, 32, 17, 20}, {7, 3, 10, 0}, {1, 25, 1, 25}, {19, 4, 19, 4},
	} {
		if got := e.missingOpening(tc.start<<20, tc.length<<20); got != (sourceRange{tc.from << 20, tc.n << 20}) {
			t.Fatalf("%v => %v", tc, got)
		}
	}
	e.advisedAt = time.Now().Add(-time.Minute)
	if got := e.missingOpening(5<<20, 32<<20); got.length != 32<<20 {
		t.Fatal("stale advice suppressed the opening")
	}
}

func TestCephColdIndexOnlyAdvisesMissingPages(t *testing.T) {
	const mb = 1 << 20
	for _, tc := range []struct {
		name        string
		off, length int64
		want        []sourceRange
	}{
		{"front", 32, 3*mb - 32, []sourceRange{{mb, 2 * mb}}},
		{"tail", 95 * mb, 5 * mb, []sourceRange{{95 * mb, 2 * mb}, {97 * mb, 2 * mb}}},
		{"middle", 6 * mb, mb, []sourceRange{{6 * mb, mb}}},
		{"already primed", 32, 4096, nil},
		{"already primed tail", 99 * mb, mb, nil},
		{"large tail", 90 * mb, 10 * mb, []sourceRange{{90 * mb, 2 * mb}, {92 * mb, 2 * mb}, {94 * mb, 2 * mb}, {96 * mb, 2 * mb}, {98 * mb, mb}}},
		{"oversized box", mb, resumeMoovMax + 17, nil},
		{"past end", 99 * mb, 2 * mb, nil},
		{"overflow", 1<<63 - 1, mb, nil},
		{"negative offset", -1, mb, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got []sourceRange
			adviseColdIndex(t.Context(), 100*mb, mb, mb, tc.off, tc.length, func(start, length int64) error {
				got = append(got, sourceRange{start, length})
				return nil
			})
			if !slices.Equal(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	adviseColdIndex(ctx, 100*mb, mb, mb, 95*mb, 5*mb, func(int64, int64) error {
		calls++
		cancel()
		return nil
	})
	if calls != 1 {
		t.Fatalf("issued %d hints across cancellation", calls)
	}
}

func TestCephNegativeIndexRetainsColdPrefixOnlyAtStart(t *testing.T) {
	const mb = 1 << 20
	e := &resumeIndex{info: aheadIndex(t).info}
	for _, follow := range []bool{false, true} {
		for _, tc := range []struct{ ms, prefix, want int64 }{
			{0, 12 * mb, 12 * mb}, {0, 50 * mb, 12 * mb}, {0, 4 * mb, 4 * mb},
			{120_000, 12 * mb, 2 * mb}, {0, 0, 2 * mb},
		} {
			start, n := e.startupRange(tc.ms, 0, 1000, tc.prefix, follow)
			if start != 0 || n != tc.want {
				t.Fatalf("%v follow=%t: got %d+%d", tc, follow, start, n)
			}
		}
	}
	e.advisedAt, e.advisedEnd = time.Now(), 12*mb
	if got := e.missingOpening(0, 12*mb); got.length != 0 {
		t.Fatalf("repeated prefix %v", got)
	}
	e.advisedAt = time.Now().Add(-time.Minute)
	if got := e.missingOpening(0, 12*mb); got.length != 12*mb {
		t.Fatalf("missed cold prefix %v", got)
	}
}

func TestCephUnindexedProbeSharesCoverageWithNextStart(t *testing.T) {
	const mb = 1 << 20
	file, err := os.CreateTemp(t.TempDir(), "unknown-*.mp4")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err = file.Truncate(48 * mb); err != nil {
		t.Fatal(err)
	}
	info, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	cache := new(resumeIndexCache)
	first, kind, _ := cache.load(t.Context(), file, info, "", 4*mb)
	if kind != "unsupported" {
		t.Fatalf("probe: %s", kind)
	}
	next, kind, _ := cache.load(t.Context(), file, info, "", 12*mb)
	if kind != "negative" || first != next {
		t.Fatalf("repeat: %s", kind)
	}
	start, n := next.startupRange(0, 0, 1000, 12*mb, true)
	if got := next.missingOpening(start, n); got != (sourceRange{4 * mb, 8 * mb}) {
		t.Fatalf("wanted only the additional prefix, got %v", got)
	}
}

func TestCephHighBitrateStreamWindow(t *testing.T) {
	const mb = 1 << 20
	e := aheadIndex(t)
	e.times, e.offsets = e.times[:16], e.offsets[:16]
	for i := range e.offsets {
		e.offsets[i] = (1 + 6*int64(i)) * mb
	}
	if r := e.aheadRange(0, 0); r.length != 32*mb {
		t.Fatalf("opening changed: %v", r)
	}
	if r := e.streamRange(1000, 33*mb, true); r != (sourceRange{33 * mb, 22 * mb}) {
		t.Fatalf("want newly covered bytes up to 9s: %v", r)
	}
	if r := e.streamRange(1000, 55*mb, true); r.length != 0 {
		t.Fatalf("duplicate: %v", r)
	}
	if r := e.streamRange(14000, 0, true); r.start+r.length != e.info.Size() {
		t.Fatalf("tail: %v", r)
	}
	e.times, e.offsets = e.times[:10], e.offsets[:10]
	for i := range e.offsets {
		e.offsets[i] = (1 + 10*int64(i)) * mb
	}
	if r := e.streamRange(1000, 0, true); r.length != 64*mb {
		t.Fatalf("hard cap: %v", r)
	}
	if r := e.streamRange(2000, 0, true); r.length != 32*mb {
		t.Fatalf("unknown tail: %v", r)
	}
}
