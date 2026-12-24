package scanner

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/fingerprint"
	"github.com/Velvet-Project/velvet-server/internal/processing"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestCephReaderTrialsGrowAndRollBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &Service{}
		p := &s.readGate.pace
		check := func(readers, media int) {
			t.Helper()
			if r, m := s.VerificationLimits(); r != readers || m != media {
				t.Fatalf("got %d readers and %d media, want %d and %d", r, m, readers, media)
			}
		}
		add := func() func() {
			release, err := p.acquire(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			stop := p.startLarge()
			return func() { stop(); release() }
		}
		sample := func(mib int, elapsed time.Duration) {
			time.Sleep(samplePeriod)
			p.observe(time.Now(), mib<<20, elapsed, false)
		}
		check(0, 0)
		a := add()
		sample(60, time.Millisecond)
		check(2, 2) // no new reader for an unsaturated pool
		b := add()
		sample(100, time.Millisecond)
		check(3, 2)
		c := add()
		sample(104, time.Millisecond)
		check(2, 2) // no gain, allow c to drain
		c()
		sample(120, time.Millisecond)
		check(2, 2)
		sample(120, time.Millisecond)
		check(2, 2)
		sample(120, time.Millisecond)
		check(3, 2)
		var more []func()
		for i, mib := range []int{180, 240, 300, 360, 420} {
			if i < 4 {
				more = append(more, add())
			}
			sample(mib, time.Millisecond)
			check(min(4+i, 6), 2)
		}
		if !strings.Contains(s.VerificationReading(), "42.0 MiB/s") {
			t.Fatal(s.VerificationReading())
		}
		sample(10, time.Second)
		check(2, 1)
		if !strings.Contains(s.VerificationReading(), "slow storage reads") {
			t.Fatal(s.VerificationReading())
		}
		for _, done := range more {
			done()
		}
		sample(25, time.Millisecond)
		check(2, 2)
		time.Sleep(samplePeriod)
		check(2, 1) // no completed reads
		a()
		b()
		check(0, 0)
		if p.open != 0 || s.VerificationReading() != "" {
			t.Fatal("stale scan feedback")
		}
	})
}

func TestCephReaderWakeCancelAndPlayback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		streaming := false
		s := NewWithOptions(nil, Options{Streaming: func() bool { return streaming }})
		p := &s.readGate.pace
		for range 2 {
			free, err := p.acquire(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer free()
			defer p.startLarge()()
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		acquired := make(chan func(), 1)
		errCh := make(chan error, 1)
		wait := func() {
			free, err := p.acquire(ctx, nil)
			if err != nil {
				errCh <- err
				return
			}
			acquired <- free
		}
		go wait()
		synctest.Wait()
		if len(acquired) != 0 {
			t.Fatal("exceeded initial reader limit")
		}
		time.Sleep(samplePeriod)
		p.observe(time.Now(), 100<<20, time.Millisecond, false)
		third := <-acquired
		streaming = true
		p.observe(time.Now(), 1<<20, time.Millisecond, true)
		third()
		if readers, media := s.VerificationLimits(); readers != 2 || media != 1 {
			t.Fatalf("playback limits %d/%d", readers, media)
		}
		go wait()
		synctest.Wait()
		cancel()
		if !errors.Is(<-errCh, context.Canceled) || p.open != 2 {
			t.Fatal("leaked reader after cancel")
		}
		streaming = false
		if p.limit(time.Now()) != 2 {
			t.Fatal("resumed with pre-playback parallelism")
		}
	})
}

func TestAdaptiveWindowKeepsMediaIdentityAndBounds(t *testing.T) {
	const mib = 1 << 20
	data := bytes.Repeat([]byte("abcdefgh"), (largeCephFile+2*mib)/8)
	want, err := fingerprint.ComputeCheap(t.Context(), bytes.NewReader(data), int64(len(data)), true)
	if err != nil {
		t.Fatal(err)
	}
	g := &scanReadGate{slot: make(chan struct{}, 1)}
	p := &g.pace
	p.open = 2
	defer p.startLarge()()
	var through int64
	w := &cephHashWindow{size: int64(len(data)), pace: p}
	w.advise = func(start, n int64) error {
		if start != through || n <= 0 || start+n > w.size || start+n-w.offset > 64*mib {
			t.Fatalf("invalid advice %d + %d at %d", start, n, w.offset)
		}
		through = start + n
		p.open = min(6, p.open+1)
		return nil
	}
	r := gatedHashReader{bytes.NewReader(data), t.Context(), g, w}
	got, err := fingerprint.ComputeCheap(t.Context(), r, w.size, true)
	if err != nil || got != want || through != w.size {
		t.Fatalf("hash or read-ahead mismatch %v %d", err, through)
	}
	for i := 2; i <= 6; i++ {
		p.open = i
		if 2*p.chunk(true)*int64(i) > 32*mib || 2*p.chunk(false)*int64(i) > 128*mib {
			t.Fatalf("window too large with %d readers", i)
		}
	}
}

func TestCephWaiterChecksPauseAndPendingPlayAfterAdmission(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &switchablePolicy{policy: storage.ProcessingPolicy{Mode: "high"}}
		control := processing.New(store)
		var p cephPacing
		var priority titlePriority
		src := storage.LibrarySource{ID: "vr"}
		priority.init("scan", []storage.LibrarySource{src})
		first, err := p.acquire(t.Context(), control)
		if err != nil {
			t.Fatal(err)
		}
		second, err := p.acquire(t.Context(), control)
		if err != nil {
			t.Fatal(err)
		}
		defer second()
		done := make(chan string, 1)
		go func() {
			release, err := p.acquire(t.Context(), control)
			if err != nil {
				t.Error(err)
				return
			}
			defer release()
			title, _ := priority.next(&scanTask{source: src, relativePath: "ordinary.mp4"})
			done <- title.ID
		}()
		synctest.Wait()
		if len(done) != 0 {
			t.Fatal("selected a file before a free reader")
		}
		priority.pending = []storage.ProvisionalTitle{{ID: "play", SourceID: "vr", RelativePath: "play.mp4"}}
		store.set(storage.ProcessingPolicy{Mode: "high", Paused: true})
		time.Sleep(time.Second)
		first()
		synctest.Wait()
		if len(done) != 0 {
			t.Fatal("reader retained stale permission after operator paused verification")
		}
		store.set(storage.ProcessingPolicy{Mode: "high"})
		if got := <-done; got != "play" {
			t.Fatalf("lost priority %q", got)
		}
	})
}

func TestCephPacingWithActualReadLatency(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var s Service
		p := &s.readGate.pace
		finish := p.startLarge()
		defer finish()
		r := gatedHashReader{ReadSeeker: bytes.NewReader([]byte("abcd")), ctx: t.Context(), gate: &s.readGate, ceph: &cephHashWindow{
			pace: p, size: 64 << 20, advise: func(off, n int64) error { time.Sleep(11 * time.Second); return nil },
		}}
		if n, err := r.Read(make([]byte, 1)); err != nil || n != 1 {
			t.Fatal(n, err)
		}
		if _, media := s.VerificationLimits(); media != 1 {
			t.Fatal("slow advice did not reduce competing work")
		}
		if !strings.Contains(s.VerificationReading(), "slow storage reads") {
			t.Fatal(s.VerificationReading())
		}
	})
}
