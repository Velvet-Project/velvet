package scanner

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/fingerprint"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestHashReadGateRespondsMidFile(t *testing.T) {
	active := false
	gate := &scanReadGate{streaming: func() bool { return active }, slot: make(chan struct{}, 1)}
	gate.slot <- struct{}{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := gatedHashReader{bytes.NewReader([]byte("abc")), ctx, gate, nil}
	b := make([]byte, 1)
	if _, err := r.Read(b); err != nil || b[0] != 'a' {
		t.Fatal("idle read blocked")
	}
	active = true
	cancel()
	if _, err := r.Read(b); !errors.Is(err, context.Canceled) {
		t.Fatalf("queued read: %v", err)
	}
	<-gate.slot
	r.ctx = context.Background()
	if _, err := r.Read(b); err != nil || b[0] != 'b' || len(gate.slot) != 0 {
		t.Fatal("lost position or leaked slot")
	}
}

func TestCephReadYieldsWithoutHoldingSharedSlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		gate := &scanReadGate{slot: make(chan struct{}, 1), streaming: func() bool { return true }, startupRemaining: func() time.Duration { return 12 * time.Second }}
		src := bytes.NewReader([]byte("ab"))
		r := gatedHashReader{src, ctx, gate, &cephHashWindow{}}
		done := make(chan error, 1)
		go func() { _, err := r.Read(make([]byte, 1)); done <- err }()
		synctest.Wait()
		if src.Len() != 2 || len(gate.slot) != 0 {
			t.Fatal("read started during priority window")
		}
		local := gatedHashReader{bytes.NewReader([]byte("x")), ctx, gate, nil}
		before := time.Now()
		if _, err := local.Read(make([]byte, 1)); err != nil || time.Since(before) != 0 {
			t.Fatal("local read delayed")
		}
		if err := <-done; err != nil || time.Since(before) != 12*time.Second || src.Len() != 1 {
			t.Fatal("hash did not resume at original offset")
		}
		go func() { _, err := r.Read(make([]byte, 1)); done <- err }()
		synctest.Wait()
		cancel()
		if !errors.Is(<-done, context.Canceled) || src.Len() != 1 {
			t.Fatal("canceled read advanced")
		}
	})
}

func TestHashWindowTracksSeekAndShrinksDuringStreaming(t *testing.T) {
	const mib = 1 << 20
	var ranges [][2]int64
	window := &cephHashWindow{size: 48*mib + 17, advise: func(off, n int64) error {
		ranges = append(ranges, [2]int64{off, n})
		return nil
	}}
	window.fill(false)
	window.offset = mib
	window.fill(false)
	window.offset = 24 * mib
	window.fill(true)
	if len(ranges) != 2 {
		t.Fatalf("extended idle lookahead while streaming: %v", ranges)
	}
	window.offset = 32 * mib
	window.fill(true)
	window.offset = 40 * mib
	window.fill(true)
	window.offset = 48 * mib
	window.fill(true)
	window.offset = window.size
	window.fill(true)
	r := gatedHashReader{ReadSeeker: bytes.NewReader(nil), ctx: t.Context(), ceph: window}
	if _, err := r.Seek(mib, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	window.fill(true)
	want := [][2]int64{
		{0, 16 * mib}, {16 * mib, 16 * mib},
		{32 * mib, 8 * mib}, {40 * mib, 8 * mib}, {48 * mib, 17},
		{mib, 8 * mib},
	}
	if !slices.Equal(ranges, want) {
		t.Fatalf("ranges: %v", ranges)
	}
}

func TestCephHashBudgetSharedUntilPlaybackEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		active := true
		g := &scanReadGate{slot: make(chan struct{}, 1), streaming: func() bool { return active }}
		const mib = 1 << 20
		data := make([]byte, 5*mib)
		buf := make([]byte, mib)
		reader := func() *gatedHashReader {
			return &gatedHashReader{ReadSeeker: bytes.NewReader(data), ctx: t.Context(), gate: g, ceph: &cephHashWindow{}}
		}
		a, b := reader(), reader()
		start := time.Now()
		read := func(r *gatedHashReader, want time.Duration) {
			t.Helper()
			if n, err := r.Read(buf); n != len(buf) || err != nil || time.Since(start) != want {
				t.Fatalf("n=%d, err=%v after %v, want %v", n, err, time.Since(start), want)
			}
		}
		const interval = time.Second / 32
		read(a, 0)
		read(b, interval)
		time.Sleep(3 * interval)
		read(a, 4*interval)
		read(b, 5*interval)
		priority := &titlePriority{active: map[string]bool{"file": true}}
		b.ceph.viewerWaiting = func() bool { return priority.waitingForHash("file") }
		read(b, 5*interval)
		priority.active["file"] = false
		priority.pending = append(priority.pending, storage.ProvisionalTitle{})
		read(b, 5*interval)
		priority.pending = nil
		read(b, 6*interval)
		active = false
		read(a, 6*interval)
	})
}

func TestHashQueuedAtPlaybackStartYieldsBeforeAdvice(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var delay time.Duration
		g := &scanReadGate{slot: make(chan struct{}, 1), streaming: func() bool { return true }, startupRemaining: func() time.Duration { return delay }}
		g.slot <- struct{}{}
		src := bytes.NewReader([]byte("a"))
		var hints int
		r := gatedHashReader{src, ctx, g, &cephHashWindow{size: 1, advise: func(int64, int64) error { hints++; return nil }}}
		done := make(chan error, 1)
		go func() { _, err := r.Read(make([]byte, 1)); done <- err }()
		synctest.Wait()
		delay = time.Second
		<-g.slot
		synctest.Wait()
		if hints != 0 || src.Len() != 1 || len(g.slot) != 0 {
			t.Fatal("queued scanner did not yield")
		}
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	})
}

func TestCephHashAdviceFailurePreservesContent(t *testing.T) {
	buf := bytes.Repeat([]byte("abcdefgh"), (1<<20)+1)
	var hints int
	ctx := t.Context()
	g := &scanReadGate{slot: make(chan struct{}, 1), streaming: func() bool { return true }}
	r := gatedHashReader{bytes.NewReader(buf), ctx, g, &cephHashWindow{size: int64(len(buf)), advise: func(int64, int64) error { hints++; return errors.New("unsupported") }}}
	want, err := fingerprint.ComputeCheap(ctx, bytes.NewReader(buf), int64(len(buf)), true)
	if err != nil {
		t.Fatal(err)
	}
	got, err := fingerprint.ComputeCheap(ctx, r, int64(len(buf)), true)
	if err != nil || got != want || hints != 1 {
		t.Fatalf("hash mismatch or advisory retries: %v %d", err, hints)
	}
}
