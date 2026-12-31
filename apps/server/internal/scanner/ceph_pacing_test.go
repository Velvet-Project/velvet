package scanner

import (
	"bytes"
	"context"
	"errors"
	"io"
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
			p.observe(nil, time.Now(), mib<<20, elapsed, false)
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
		p.observe(nil, time.Now(), 100<<20, time.Millisecond, false)
		third := <-acquired
		streaming = true
		p.observe(nil, time.Now(), 1<<20, time.Millisecond, true)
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
		if readers, _ := p.limits(time.Now()); readers != 2 {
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

// A Ceph request can sit in the kernel for a minute without returning a
// byte. Exercise both admission routes with no read completions to wake them.
func TestCephStallAdmitsOneIndependentFile(t *testing.T) {
	for _, mixed := range []bool{false, true} {
		name := "shared budget"
		if mixed {
			name = "already admitted"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := NewWithOptions(nil, Options{})
				p := &s.readGate.pace
				var control *processing.Controller
				if !mixed {
					control = processing.New(&switchablePolicy{policy: storage.ProcessingPolicy{Mode: "high"}})
					control.SetVerificationLimits(s.VerificationLimits)
					// Existing media jobs may be blocked on the same mount.
					for _, work := range []processing.Work{processing.Generation, processing.Fingerprinting} {
						done, err := control.Wait(t.Context(), work, nil)
						if err != nil {
							t.Fatal(err)
						}
						defer done()
					}
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				// Neither blocked hash can finish until the independent read has run.
				recoverReads := make(chan struct{})
				results := make(chan error, 2)
				for range 2 {
					free, err := p.acquire(ctx, control)
					if err != nil {
						t.Fatal(err)
					}
					defer free()
					defer p.startLarge()()
					w := &cephHashWindow{pace: p, size: largeCephFile, advise: func(int64, int64) error {
						<-recoverReads
						return nil
					}}
					r := gatedHashReader{bytes.NewReader([]byte("abc")), ctx, &s.readGate, w}
					go func() {
						got, err := io.ReadAll(r)
						if string(got) != "abc" {
							t.Errorf("lost data across a stall: %q", got)
						}
						results <- err
					}()
				}
				synctest.Wait()
				grants := make(chan func(), 3)
				for range 3 {
					go func() {
						release, err := p.acquire(ctx, control)
						if err == nil {
							grants <- release
						} else if !errors.Is(err, context.Canceled) {
							t.Error(err)
						}
					}()
				}
				synctest.Wait()
				time.Sleep(cephBlockedRead - time.Nanosecond)
				synctest.Wait()
				if len(grants) > 0 {
					t.Fatal("early admission")
				}
				time.Sleep(time.Second)
				synctest.Wait()
				if len(grants) != 1 || !strings.Contains(s.VerificationReading(), "2 blocked") {
					t.Fatalf("grants %d, %s", len(grants), s.VerificationReading())
				}
				third := <-grants
				finish := p.startLarge()
				// Even if the spare stalls, never fan out over the whole mount.
				thirdWindow := &cephHashWindow{pace: p, size: largeCephFile}
				p.beginRead(thirdWindow, time.Now())
				time.Sleep(90 * time.Second)
				synctest.Wait()
				if h, m := s.VerificationLimits(); h != 3 || m != 1 || len(grants) != 0 {
					t.Fatalf("unbounded stall response %d/%d, %d extra grants", h, m, len(grants))
				}
				p.observe(thirdWindow, time.Now(), 0, 90*time.Second, false)
				reader := gatedHashReader{bytes.NewReader([]byte("new file")), ctx, &s.readGate, thirdWindow}
				if b, err := io.ReadAll(reader); err != nil || string(b) != "new file" {
					t.Fatalf("spare read %q, %v", b, err)
				}
				close(recoverReads)
				for range 2 {
					if err := <-results; err != nil {
						t.Fatal(err)
					}
				}
				finish()
				third()
				time.Sleep(5 * time.Second)
				synctest.Wait()
				if len(grants) != 0 || len(p.inflight) != 0 || p.open != 2 {
					t.Fatalf("stale grant or read after recovery: %s", s.VerificationReading())
				}
				cancel()
				synctest.Wait()
			})
		})
	}
}

func TestCephStallRequiresTwoRealReadsAndRespectsPlayback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		streaming := false
		var startup time.Duration
		s := NewWithOptions(nil, Options{
			Streaming:        func() bool { return streaming },
			StartupRemaining: func() time.Duration { return startup },
		})
		p := &s.readGate.pace
		for range 2 {
			defer p.startLarge()()
		}
		first, second := &cephHashWindow{}, &cephHashWindow{}
		check := func(want int) {
			t.Helper()
			if r, m := s.VerificationLimits(); r != want || m != 1 {
				t.Fatalf("got %d readers, %d media; want %d readers, 1 media", r, m, want)
			}
		}
		p.beginRead(first, time.Now())
		time.Sleep(time.Minute)
		check(2)
		p.beginRead(second, time.Now())
		time.Sleep(cephBlockedRead - time.Nanosecond)
		check(2)
		startup = time.Second
		time.Sleep(time.Nanosecond)
		check(2)
		startup, streaming = 0, true
		check(2)
		streaming = false
		check(3)
		p.observe(first, time.Now(), 0, time.Minute, false)
		check(2)
		p.observe(second, time.Now(), 0, cephBlockedRead, false)
		check(2)
	})
}

func TestCephLongSingleStallKeepsTwoProductiveReaders(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		playing := false
		s := NewWithOptions(nil, Options{Streaming: func() bool { return playing }})
		p := &s.readGate.pace
		for range 2 {
			defer p.startLarge()()
		}
		slow, fast := &cephHashWindow{}, &cephHashWindow{}
		check := func(want int) {
			t.Helper()
			if n, media := s.VerificationLimits(); n != want || media != 1 {
				t.Fatalf("got %d readers and %d media, want %d and 1", n, media, want)
			}
		}
		p.beginRead(slow, time.Now())
		time.Sleep(samplePeriod - time.Millisecond)
		p.observe(fast, time.Now(), 65536, time.Millisecond, false)
		check(2)
		time.Sleep(time.Millisecond)
		check(3)
		playing = true
		check(2)
		playing = false
		time.Sleep(cephBlockedRead)
		check(2)
		p.observe(fast, time.Now(), 65536, time.Millisecond, false)
		check(3)
		p.observe(slow, time.Now(), 65536, samplePeriod, false)
		if n, _ := s.VerificationLimits(); n != 2 {
			t.Fatalf("spare remained after recovery: %d", n)
		}
	})
}
