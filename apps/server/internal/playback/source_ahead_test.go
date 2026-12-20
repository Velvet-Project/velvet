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
