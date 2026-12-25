package playback

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/hardwarestall"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// copyRepository gives each session its own title, named by the ID up to the
// first dash: "stuck-1" and "stuck-2" watch the same one.
type copyRepository struct {
	*vodRepository
	titles map[string]storage.PlaybackSessionWork
	mu     sync.Mutex
	codes  map[string]string
	// publishing, when set, runs before each publication is stored.
	publishing func(id string)
}

func (r *copyRepository) PublishPlaybackResources(ctx context.Context, id string,
	resources []storage.CreatePlaybackResourceParams) ([]storage.PlaybackResource, error) {
	if r.publishing != nil {
		r.publishing(id)
	}
	return r.vodRepository.PublishPlaybackResources(ctx, id, resources)
}

func (r *copyRepository) ClaimPlaybackSession(_ context.Context, id string) (storage.PlaybackSessionWork, error) {
	title, _, _ := strings.Cut(id, "-")
	work, ok := r.titles[title]
	if !ok {
		work = r.titles["long"]
		work.SourceSHA256 = "" // no package identity: a copy of its own
	}
	work.Session.ID = id
	return work, nil
}

func (r *copyRepository) FailPlaybackSessionWithCode(ctx context.Context, id, code string) error {
	r.mu.Lock()
	r.codes[id] = code
	r.mu.Unlock()
	return r.FailPlaybackSession(ctx, id)
}

func (r *copyRepository) code(id string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.codes[id]
}

// copyFixture is a delivery service whose stream copies run at real time, as
// on slow storage. Titles: long (60 s), short (6 s), changed (its bytes do not
// match the catalog), broken (fails after its first segments) and stuck (never
// writes a segment). Any other ID copies the long title on its own.
func copyFixture(t *testing.T, config DeliveryConfig) (*DeliveryService, *copyRepository) {
	t.Helper()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg unavailable")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe unavailable")
	}
	source := t.TempDir()
	repository := &copyRepository{codes: map[string]string{}, titles: map[string]storage.PlaybackSessionWork{},
		vodRepository: &vodRepository{resources: map[string]map[string]storage.CreatePlaybackResourceParams{},
			published: make(chan string, 4096), done: make(chan string, 64), failures: make(chan string, 64)}}
	encode := func(name string, seconds int) []byte {
		input := filepath.Join(source, name)
		if output, err := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=160x90:rate=10",
			"-t", fmt.Sprint(seconds), "-c:v", "libx264", "-preset", "ultrafast", "-g", "10", "-keyint_min", "10",
			"-sc_threshold", "0", "-pix_fmt", "yuv420p", input).CombinedOutput(); err != nil {
			t.Fatalf("create fixture: %v %s", err, output)
		}
		body, err := os.ReadFile(input)
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	long, short := encode("long.mp4", 60), encode("short.mp4", 6)
	add := func(title string, body []byte, seconds int64, digest string) {
		if err := os.WriteFile(filepath.Join(source, title+".mp4"), body, 0o600); err != nil {
			t.Fatal(err)
		}
		plan, _ := json.Marshal(transcode.Plan{Intent: transcode.IntentDirect,
			Video:    transcode.Stream{Action: transcode.ActionCopy, SourceCodec: "h264", OutputCodec: "h264"},
			Audio:    transcode.Stream{Action: transcode.ActionOmit},
			Subtitle: transcode.Stream{Action: transcode.ActionOmit}, ExpectedDurationMS: seconds * 1000})
		repository.titles[title] = storage.PlaybackSessionWork{SourceSHA256: digest,
			Session: storage.PlaybackSession{Intent: "direct", Executor: "none", SceneID: title,
				EditionID: "edition", StreamPlanJSON: string(plan)},
			Locations: []storage.PlaybackLocation{{SourceRoot: source, RelativePath: title + ".mp4"}}}
	}
	digest := func(body []byte) string { return fmt.Sprintf("%x", sha256.Sum256(body)) }
	add("long", long, 60, digest(long))
	add("short", short, 6, digest(short))
	add("changed", short, 6, strings.Repeat("ab", 32))
	add("broken", long, 60, digest(append([]byte("broken"), long...)))
	add("stuck", long, 60, digest(append([]byte("stuck"), long...)))
	wrapper := filepath.Join(t.TempDir(), "ffmpeg-real-time")
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\ncase \"$*\" in\n*stuck.mp4*) exec sleep 120;;\n"+
		"*broken.mp4*) "+shellQuote(ffmpeg)+" -t 3 \"$@\"; sleep 1; exit 1;;\nesac\nexec "+
		shellQuote(ffmpeg)+" -readrate 1 \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	config.FFmpegPath, config.FFprobePath = wrapper, ffprobe
	config.RuntimeRoot, config.PersistentRoot, config.Timeout = t.TempDir(), t.TempDir(), 5*time.Minute
	if config.Demand == nil {
		config.Demand = NewDemandTracker()
	}
	service, err := NewDeliveryService(repository, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.Close() })
	return service, repository
}

func startCopies(t *testing.T, service *DeliveryService, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if err := service.Start(context.Background(), id); err != nil {
			t.Fatal(err)
		}
	}
}

// awaitCopies waits until every session has a published segment.
func awaitCopies(t *testing.T, repository *copyRepository, ids ...string) {
	t.Helper()
	waitUntil(t, fmt.Sprintf("the first segments of %v", ids), func() bool {
		for _, id := range ids {
			if len(repository.byKind(id, "segment")) == 0 {
				return false
			}
		}
		return true
	})
}

func waitUntil(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); !done(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// TestThirdCopyStartsWhileTwoCopiesRun: a copy that already plays must not
// keep a new viewer from starting.
func TestThirdCopyStartsWhileTwoCopiesRun(t *testing.T) {
	service, repository := copyFixture(t, DeliveryConfig{Concurrency: 2})
	startCopies(t, service, "one", "two")
	awaitCopies(t, repository, "one", "two")
	startCopies(t, service, "three")
	awaitCopies(t, repository, "three")
	select {
	case id := <-repository.done:
		t.Fatalf("%s finished; the test needs two running copies", id)
	default:
	}
}

// held is how many start and run slots are taken.
func held(service *DeliveryService) [2]int {
	return [2]int{len(service.remuxers), len(service.copyRuns)}
}

func awaitHeld(t *testing.T, service *DeliveryService, start, run int) {
	t.Helper()
	waitUntil(t, fmt.Sprintf("%d start and %d run slots, have %v", start, run, held(service)),
		func() bool { return held(service) == [2]int{start, run} })
}

func awaitSession(t *testing.T, sessions <-chan string, want string) {
	t.Helper()
	select {
	case id := <-sessions:
		if id != want {
			t.Fatalf("session %s ended; want %s", id, want)
		}
	case <-time.After(30 * time.Second):
		t.Fatalf("session %s never ended", want)
	}
}

func cachedPackages(t *testing.T, service *DeliveryService) int {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(service.config.PersistentRoot, "playback-packages"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return len(entries)
}

func setForTest[T any](t *testing.T, variable *T, value T) {
	t.Helper()
	before := *variable
	*variable = value
	t.Cleanup(func() { *variable = before })
}

func TestCancelledCopiesReturnTheirSlots(t *testing.T) {
	service, repository := copyFixture(t, DeliveryConfig{Concurrency: 1})
	// Released: only the run slot is left, and it comes back once.
	startCopies(t, service, "one")
	awaitCopies(t, repository, "one")
	awaitHeld(t, service, 0, 1)
	// Opening, and waiting for the start slot.
	startCopies(t, service, "stuck")
	awaitHeld(t, service, 1, 2)
	startCopies(t, service, "waiting")
	awaitHeld(t, service, 1, 3)
	service.Cancel("waiting")
	awaitHeld(t, service, 1, 2)
	service.Cancel("one")
	awaitHeld(t, service, 1, 1)
	service.Cancel("stuck")
	awaitHeld(t, service, 0, 0)
	// Both slots still work.
	startCopies(t, service, "short")
	awaitSession(t, repository.done, "short")
	awaitHeld(t, service, 0, 0)
}

func TestCopyFailingAfterItsReleaseReturnsItsRunSlot(t *testing.T) {
	service, repository := copyFixture(t, DeliveryConfig{Concurrency: 1})
	startCopies(t, service, "broken")
	awaitSession(t, repository.failures, "broken")
	if len(repository.byKind("broken", "segment")) == 0 {
		t.Fatal("the copy failed before its first segments")
	}
	awaitHeld(t, service, 0, 0)
	if n := cachedPackages(t, service); n != 0 {
		t.Fatalf("a failed copy left %d cached packages", n)
	}
}

func TestShutdownReturnsEveryCopySlot(t *testing.T) {
	service, repository := copyFixture(t, DeliveryConfig{Concurrency: 1})
	startCopies(t, service, "one")
	awaitCopies(t, repository, "one")
	startCopies(t, service, "stuck")
	awaitHeld(t, service, 1, 2)
	startCopies(t, service, "waiting")
	awaitHeld(t, service, 1, 3)
	if err := service.Close(); err != nil {
		t.Fatal(err)
	}
	if got := held(service); got != [2]int{} {
		t.Fatalf("slots after shutdown = %v", got)
	}
}

func TestViewersOfOnePackageShareItsSlots(t *testing.T) {
	service, repository := copyFixture(t, DeliveryConfig{Concurrency: 1})
	startCopies(t, service, "long-a", "long-b")
	awaitCopies(t, repository, "long-a", "long-b")
	awaitHeld(t, service, 0, 1)
	service.Cancel("long-a")
	// The copy goes on for the other viewer.
	before := len(repository.byKind("long-b", "segment"))
	waitUntil(t, "more segments for the other viewer", func() bool {
		return len(repository.byKind("long-b", "segment")) > before
	})
	awaitHeld(t, service, 0, 1)
	service.Cancel("long-b")
	awaitHeld(t, service, 0, 0)
}

func TestRunningCopiesAreBounded(t *testing.T) {
	setForTest(t, &encoderSlotWait, 2*time.Second)
	service, repository := copyFixture(t, DeliveryConfig{Concurrency: 2})
	if cap(service.copyRuns) != maxRunningCopies {
		t.Fatalf("run slots = %d", cap(service.copyRuns))
	}
	service.copyRuns = make(chan struct{}, 2)
	startCopies(t, service, "one", "two")
	awaitCopies(t, repository, "one", "two")
	startCopies(t, service, "three")
	awaitSession(t, repository.failures, "three")
	if code := repository.code("three"); code != BusyCode {
		t.Fatalf("a viewer past the limit ended with %q; want %s", code, BusyCode)
	}
	awaitHeld(t, service, 0, 2)
	// A copy that ends makes room for a waiting viewer.
	encoderSlotWait = 30 * time.Second
	startCopies(t, service, "four")
	service.Cancel("one")
	awaitCopies(t, repository, "four")
	awaitHeld(t, service, 0, 2)
}

// The two waits of a copy share one bound.
func TestStartSlotWaitCountsTheRunSlotWait(t *testing.T) {
	setForTest(t, &encoderSlotWait, 5*time.Second)
	pool := make(chan struct{}, 1)
	pool <- struct{}{}
	slot := newEncoderSlot(pool, "late", true)
	slot.waited = 5*time.Second - 50*time.Millisecond
	began := time.Now()
	if err := slot.acquire(context.Background()); err != ErrEncoderSlotsBusy {
		t.Fatalf("acquire = %v", err)
	}
	if waited := time.Since(began); waited > 3*time.Second {
		t.Fatalf("waited %v past a spent bound", waited)
	}
}

// The checksum of the whole source still decides whether a package is
// complete and cached, after the start slot went to the next viewer.
func TestCopyOfAChangedSourceIsNeverCached(t *testing.T) {
	service, repository := copyFixture(t, DeliveryConfig{Concurrency: 1})
	startCopies(t, service, "changed")
	awaitCopies(t, repository, "changed")
	awaitSession(t, repository.failures, "changed")
	awaitHeld(t, service, 0, 0)
	if n := cachedPackages(t, service); n != 0 {
		t.Fatalf("a changed source left %d cached packages", n)
	}
	startCopies(t, service, "short")
	awaitSession(t, repository.done, "short")
	if n := cachedPackages(t, service); n != 1 {
		t.Fatalf("a verified copy left %d cached packages; want 1", n)
	}
}

// An on-demand copy paused ahead of its viewers holds no slot, and goes on
// without waiting behind opening copies.
func TestPausedOnDemandCopyHoldsNoSlot(t *testing.T) {
	setForTest(t, &vodThrottleAhead, 2)
	setForTest(t, &vodResumeWithin, 1)
	demand := NewDemandTracker()
	service, repository := copyFixture(t, DeliveryConfig{Concurrency: 1, Demand: demand, VOD: true})
	startCopies(t, service, "one")
	awaitCopies(t, repository, "one")
	awaitHeld(t, service, 0, 0)
	startCopies(t, service, "stuck")
	awaitHeld(t, service, 1, 1)
	made := len(repository.byKind("one", "segment"))
	demand.SegmentRequested("one", made)
	waitUntil(t, "the copy to go on for its viewer", func() bool {
		return len(repository.byKind("one", "segment")) > made
	})
	service.Cancel("one")
	service.Cancel("stuck")
	awaitHeld(t, service, 0, 0)
}

func TestStreamCopiesGetTimeToShareTheStorage(t *testing.T) {
	service := &DeliveryService{config: DeliveryConfig{Timeout: 45 * time.Minute},
		encoders: make(chan struct{}, 1), remuxers: make(chan struct{}, 1)}
	session := storage.PlaybackSession{Purpose: storage.PlaybackPurposeStream,
		StreamPlanJSON: `{"video":{"action":"copy"},"audio":{"action":"copy"},"subtitle":{"action":"omit"}}`}
	if got := service.packagingTimeout(session); got != downloadPackagingTimeout {
		t.Fatalf("copy timeout = %v", got)
	}
	session.StreamPlanJSON = `{"video":{"action":"transcode"},"audio":{"action":"copy"},"subtitle":{"action":"omit"}}`
	if got := service.packagingTimeout(session); got != 45*time.Minute {
		t.Fatalf("transcode timeout = %v", got)
	}
}

// A source that hangs before its first segment gives its start slot to the
// next viewer; a copy that already plays is not bound by that limit.
func TestHungOpeningReturnsItsStartSlot(t *testing.T) {
	setForTest(t, &copyOpeningLimit, 3*time.Second)
	service, repository := copyFixture(t, DeliveryConfig{Concurrency: 1})
	startCopies(t, service, "one")
	awaitCopies(t, repository, "one")
	startCopies(t, service, "stuck-a", "stuck-b")
	awaitHeld(t, service, 1, 2)
	startCopies(t, service, "two")
	awaitCopies(t, repository, "two")
	failed := map[string]bool{<-repository.failures: true, <-repository.failures: true}
	if !failed["stuck-a"] || !failed["stuck-b"] {
		t.Fatalf("failed sessions = %v; want both viewers of the hung source", failed)
	}
	awaitHeld(t, service, 0, 2)
	made := len(repository.byKind("one", "segment"))
	waitUntil(t, "the playing copy to go on past the limit", func() bool {
		return len(repository.byKind("one", "segment")) > made
	})
}

// blockProducers makes the packaging goroutine of the named titles hang where it
// starts FFmpeg, deaf to its context, as a call on a dead mount does.
func blockProducers(t *testing.T, service *DeliveryService, titles ...string) (unblock func()) {
	t.Helper()
	gate := make(chan struct{})
	unblock = sync.OnceFunc(func() { close(gate) })
	t.Cleanup(unblock) // before the service closes
	service.startCommand = func(command *exec.Cmd) (*hardwarestall.Command, error) {
		for _, title := range titles {
			if strings.Contains(strings.Join(command.Args, " "), title+".mp4") {
				<-gate
			}
		}
		return hardwarestall.Start(command, nil)
	}
	return unblock
}

// Hung sources give both slots back although their producers cannot return, and
// a late return frees no slot that others hold by then.
func TestBlockedProducersReturnBothSlotsOnce(t *testing.T) {
	setForTest(t, &copyOpeningLimit, time.Second)
	service, repository := copyFixture(t, DeliveryConfig{Concurrency: 2})
	service.copyRuns = make(chan struct{}, 2)
	unblock := blockProducers(t, service, "stuck", "broken")
	startCopies(t, service, "stuck", "broken")
	<-repository.failures
	<-repository.failures
	awaitHeld(t, service, 0, 0)
	startCopies(t, service, "one", "two")
	awaitCopies(t, repository, "one", "two")
	awaitHeld(t, service, 0, 2)
	unblock()
	waitUntil(t, "the blocked producers to return", func() bool {
		packageLocks.Lock()
		defer packageLocks.Unlock()
		for path := range packageLocks.entries {
			if strings.HasPrefix(path, service.config.PersistentRoot) {
				return false
			}
		}
		return true
	})
	if got := held(service); got != [2]int{0, 2} {
		t.Fatalf("slots after the late returns = %v; want the two playing copies'", got)
	}
	service.Cancel("one")
	service.Cancel("two")
	awaitHeld(t, service, 0, 0)
}

// A new try at a hung title waits for its package no longer than for a slot.
func TestSecondTryAtAHungTitleIsToldBusy(t *testing.T) {
	setForTest(t, &copyOpeningLimit, time.Second)
	setForTest(t, &encoderSlotWait, 2*time.Second)
	service, repository := copyFixture(t, DeliveryConfig{Concurrency: 2})
	blockProducers(t, service, "stuck")
	startCopies(t, service, "stuck-a")
	awaitSession(t, repository.failures, "stuck-a")
	startCopies(t, service, "stuck-b")
	select {
	case <-repository.failures:
	case <-time.After(8 * time.Second):
		t.Fatal("the second viewer of a hung title was told nothing")
	}
	if code := repository.code("stuck-b"); code != BusyCode {
		t.Fatalf("the second viewer ended with %q; want %s", code, BusyCode)
	}
	awaitHeld(t, service, 0, 0)
}

// The limit passes while the second viewer's first publication is still being
// stored: the first viewer already plays, so the copy goes on for both.
func TestOpeningLimitSparesACopyWithAViewer(t *testing.T) {
	setForTest(t, &copyOpeningLimit, 6*time.Second)
	service, repository := copyFixture(t, DeliveryConfig{Concurrency: 1})
	var mu sync.Mutex
	first := ""
	slow := false
	repository.publishing = func(id string) {
		mu.Lock()
		wait := first != "" && first != id && !slow
		if first == "" {
			first = id
		}
		slow = slow || wait
		mu.Unlock()
		if wait {
			time.Sleep(copyOpeningLimit)
		}
	}
	startCopies(t, service, "long-a", "long-b")
	awaitCopies(t, repository, "long-a", "long-b")
	awaitHeld(t, service, 0, 1)
	made := len(repository.byKind("long-a", "segment"))
	waitUntil(t, "the copy to go on", func() bool { return len(repository.byKind("long-a", "segment")) > made })
	select {
	case id := <-repository.failures:
		t.Fatalf("the opening limit ended %s, whose copy already had a viewer", id)
	default:
	}
}
