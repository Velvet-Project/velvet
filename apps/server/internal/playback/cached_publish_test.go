package playback

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// cachedRepository holds each publication until the test lets it through.
type cachedRepository struct {
	deliveryRepositoryStub
	calls   chan cachedCall
	outcome chan string
}

type cachedCall struct {
	session   string
	resources []storage.CreatePlaybackResourceParams
	final     bool
	result    chan error
}

func (r *cachedRepository) ClaimPlaybackSession(_ context.Context, id string) (storage.PlaybackSessionWork, error) {
	work := r.work
	work.Session.ID = id
	return work, nil
}

func (r *cachedRepository) publish(ctx context.Context, id string, resources []storage.CreatePlaybackResourceParams, final bool) error {
	call := cachedCall{session: id, resources: resources, final: final, result: make(chan error, 1)}
	select {
	case r.calls <- call:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-call.result:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *cachedRepository) PublishPlaybackResources(ctx context.Context, id string,
	resources []storage.CreatePlaybackResourceParams) ([]storage.PlaybackResource, error) {
	return nil, r.publish(ctx, id, resources, false)
}

func (r *cachedRepository) CompletePlaybackSession(ctx context.Context, id string,
	resources []storage.CreatePlaybackResourceParams) ([]storage.PlaybackResource, error) {
	return nil, r.publish(ctx, id, resources, true)
}

func (r *cachedRepository) FailPlaybackSession(context.Context, string) error {
	r.outcome <- "failed"
	return nil
}

func (r *cachedRepository) FailPlaybackSessionWithCode(_ context.Context, _, code string) error {
	r.outcome <- code
	return nil
}

func (r *cachedRepository) next(t *testing.T) cachedCall {
	t.Helper()
	select {
	case call := <-r.calls:
		return call
	case outcome := <-r.outcome:
		t.Fatalf("the session ended as %q", outcome)
	case <-time.After(30 * time.Second):
		t.Fatal("no publication")
	}
	return cachedCall{}
}

// cachedDelivery is a service whose cache holds one package of count segments.
func cachedDelivery(t *testing.T, count int) (*DeliveryService, *cachedRepository, string) {
	t.Helper()
	// Only the tests of the time limits depend on time.
	batchTime, waiterTime := cachedBatchTime, cachedWaiterTime
	cachedBatchTime, cachedWaiterTime = time.Hour, time.Hour
	t.Cleanup(func() { cachedBatchTime, cachedWaiterTime = batchTime, waiterTime })
	repository := &cachedRepository{calls: make(chan cachedCall), outcome: make(chan string, 4),
		deliveryRepositoryStub: deliveryRepositoryStub{work: storage.PlaybackSessionWork{
			Session: storage.PlaybackSession{Intent: "direct"}, SourceSHA256: strings.Repeat("a", 64)}}}
	service, err := NewDeliveryService(repository, DeliveryConfig{FFmpegPath: "unused", FFprobePath: "unused",
		RuntimeRoot: t.TempDir(), PersistentRoot: t.TempDir(), Timeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.Close() })
	stage := t.TempDir()
	playlist := "#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-TARGETDURATION:2\n#EXT-X-PLAYLIST-TYPE:EVENT\n#EXT-X-MAP:URI=\"init.mp4\"\n"
	files := map[string]string{"init.mp4": "init"}
	for number := range count {
		name := fmt.Sprintf("segment-%06d.m4s", number)
		files[name] = name
		playlist += "#EXTINF:2.000,\n" + name + "\n"
	}
	files["media.m3u8"] = playlist + "#EXT-X-ENDLIST\n"
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(stage, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	key := playbackPackageKey(repository.work)
	if err := service.cacheCompletedPackage(t.Context(), key, stage, nil); err != nil {
		t.Fatal(err)
	}
	return service, repository, key
}

// listedSegments are the resource IDs the published media playlist lists.
func listedSegments(t *testing.T, service *DeliveryService, opening cachedCall) []string {
	t.Helper()
	for _, resource := range opening.resources {
		if resource.Kind != "media" {
			continue
		}
		body, err := os.ReadFile(filepath.Join(service.config.PersistentRoot, resource.StorageKey))
		if err != nil || !strings.Contains(string(body), "#EXT-X-ENDLIST") || !strings.Contains(string(body), "PLAYLIST-TYPE:VOD") {
			t.Fatalf("opening playlist is not complete: %v", err)
		}
		var ids []string
		for _, line := range strings.Split(string(body), "\n") {
			if strings.HasPrefix(line, "/") {
				ids = append(ids, filepath.Base(line))
			}
		}
		return ids
	}
	t.Fatal("the opening has no media playlist")
	return nil
}

func TestCachedPackageOpensFirstAndServesASeekNext(t *testing.T) {
	const count = 3500
	service, repository, key := cachedDelivery(t, count)
	if err := service.Start(t.Context(), "viewer"); err != nil {
		t.Fatal(err)
	}
	opening := repository.next(t)
	ids := listedSegments(t, service, opening)
	kinds := map[string]int{}
	for _, resource := range opening.resources {
		kinds[resource.Kind]++
	}
	if len(ids) != count || opening.final || kinds["master"] != 1 || kinds["init"] != 1 || kinds["segment"] != cachedOpeningSegments {
		t.Fatalf("opening lists %d segments and publishes %v", len(ids), kinds)
	}
	opening.result <- nil

	// The next batch is under way when the viewer seeks to the end.
	calls := []cachedCall{opening, repository.next(t)}
	seek := make(chan error, 1)
	go func() { seek <- service.AwaitSegment(context.Background(), "viewer", ids[count-1]) }()
	value, _ := service.cachedSessions.Load("viewer")
	publication := value.(*cachedPublication)
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		publication.mu.Lock()
		want := publication.want
		publication.mu.Unlock()
		if want >= 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the seek never asked for its batch")
		}
	}
	// Retention runs meanwhile: the package has expired, but is in use.
	old := time.Now().Add(-2 * packageCacheTTL)
	if err := os.Chtimes(service.packagePath(key), old, old); err != nil {
		t.Fatal(err)
	}
	service.prunePackageCache()
	select {
	case err := <-seek:
		t.Fatalf("an unpublished segment did not wait: %v", err)
	default:
	}
	calls[1].result <- nil
	wanted := repository.next(t)
	if first := wanted.resources[0]; first.ID != ids[count-1] || wanted.final {
		t.Fatalf("the batch after a seek starts at %s", first.ID)
	}
	wanted.result <- nil
	if err := <-seek; err != nil {
		t.Fatalf("seek: %v", err)
	}
	calls = append(calls, wanted)
	for !calls[len(calls)-1].final {
		call := repository.next(t)
		call.result <- nil
		calls = append(calls, call)
	}
	// Every listed segment is published once, with its bytes in place.
	published := map[string]bool{}
	for _, call := range calls {
		for _, resource := range call.resources {
			if resource.Kind != "segment" {
				continue
			}
			info, err := os.Stat(filepath.Join(service.config.PersistentRoot, resource.StorageKey))
			if err != nil || info.Size() != resource.SizeBytes || published[resource.ID] {
				t.Fatalf("segment %d: %v, published before: %t", resource.SequenceNumber, err, published[resource.ID])
			}
			published[resource.ID] = true
		}
	}
	for _, id := range ids {
		if !published[id] {
			t.Fatalf("listed segment %s was never published", id)
		}
	}
	// A request that missed its row just before the last batch still finds it.
	if err := service.AwaitSegment(t.Context(), "viewer", ids[200]); err != nil {
		t.Fatalf("a published segment: %v", err)
	}
	if err := service.AwaitSegment(t.Context(), "viewer", "unknown"); !errors.Is(err, ErrSegmentUnknown) {
		t.Fatalf("an unknown resource: %v", err)
	}
}

func TestShortCachedPackageCompletesAtOnce(t *testing.T) {
	service, repository, _ := cachedDelivery(t, cachedOpeningSegments)
	if err := service.Start(t.Context(), "viewer"); err != nil {
		t.Fatal(err)
	}
	call := repository.next(t)
	if !call.final || len(listedSegments(t, service, call)) != cachedOpeningSegments {
		t.Fatal("a short cached package was not completed in one publication")
	}
	call.result <- nil
}

func TestCachedPublicationThatFailsAfterItsOpeningRestarts(t *testing.T) {
	service, repository, _ := cachedDelivery(t, 100)
	if err := service.Start(t.Context(), "viewer"); err != nil {
		t.Fatal(err)
	}
	opening := repository.next(t)
	ids := listedSegments(t, service, opening)
	opening.result <- nil
	rest := repository.next(t)
	seek := make(chan error, 1)
	go func() { seek <- service.AwaitSegment(context.Background(), "viewer", ids[99]) }()
	rest.result <- errors.New("disk full")
	// The waiter wakes only once the outcome is stored, so it never reads "running".
	if err := <-seek; err != nil {
		t.Fatalf("waiter: %v", err)
	}
	select {
	case outcome := <-repository.outcome:
		if outcome != RestartRequiredCode {
			t.Fatalf("outcome = %q", outcome)
		}
	default:
		t.Fatal("the waiter woke before the session's outcome was stored")
	}
}

func TestCachedPublicationCanceledMidwayStops(t *testing.T) {
	service, repository, key := cachedDelivery(t, 2500)
	if err := service.Start(t.Context(), "viewer"); err != nil {
		t.Fatal(err)
	}
	opening := repository.next(t)
	ids := listedSegments(t, service, opening)
	opening.result <- nil
	repository.next(t) // never answered: the viewer leaves meanwhile
	service.Cancel("viewer")
	if err := service.AwaitSegment(t.Context(), "viewer", ids[2499]); err != nil {
		t.Fatalf("waiter of a canceled session: %v", err)
	}
	// The package is free again and serves the next viewer.
	if err := service.Start(t.Context(), "next"); err != nil {
		t.Fatal(err)
	}
	for final := false; !final; {
		call := repository.next(t)
		if call.session != "next" {
			t.Fatal("a canceled publication went on")
		}
		final = call.final
		call.result <- nil
	}
	if service.cachedPackageRoot(key) == "" {
		t.Fatal("the cancel damaged the cached package")
	}
}

// waitFor polls a condition that another goroutine is about to make true.
func waitFor(t *testing.T, what string, reached func() bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !reached(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal(what)
		}
	}
}

func deliveryIdle(service *DeliveryService) bool {
	service.mu.Lock()
	defer service.mu.Unlock()
	return len(service.active) == 0 && len(service.flights) == 0
}

// On storage without hard links every file is a slow copy: a waiting viewer
// must not wait for a batch of them.
func TestCachedPublicationCutsASlowBatchShortForAViewer(t *testing.T) {
	const count = 400
	service, repository, _ := cachedDelivery(t, count)
	cachedWaiterTime = 0
	files := make(chan struct{}, count+10)
	testHookCachedFile = func() { <-files }
	t.Cleanup(func() { _ = service.Close(); testHookCachedFile = nil })
	t.Cleanup(func() { close(files) })
	allow := func(number int) {
		for range number {
			files <- struct{}{}
		}
	}
	if err := service.Start(t.Context(), "viewer"); err != nil {
		t.Fatal(err)
	}
	allow(1 + cachedOpeningSegments)
	opening := repository.next(t)
	ids := listedSegments(t, service, opening)
	opening.result <- nil
	allow(5)
	waitFor(t, "the batch never began", func() bool { return len(files) == 0 })
	seek := make(chan error, 1)
	go func() { seek <- service.AwaitSegment(context.Background(), "viewer", ids[count-1]) }()
	value, _ := service.cachedSessions.Load("viewer")
	publication := value.(*cachedPublication)
	waitFor(t, "the seek never asked", func() bool {
		publication.mu.Lock()
		defer publication.mu.Unlock()
		return publication.want >= 0
	})
	allow(1)
	cut := repository.next(t)
	// The seek arrives during the fifth copy or the sixth.
	if len(cut.resources) < 5 || len(cut.resources) > 6 || cut.final {
		t.Fatalf("a waiting viewer waited for %d copies", len(cut.resources))
	}
	cut.result <- nil
	allow(count) // the rest is fast again
	wanted := repository.next(t)
	if len(wanted.resources) != 1 || wanted.resources[0].ID != ids[count-1] {
		t.Fatalf("a waited batch holds %d segments from %d", len(wanted.resources), wanted.resources[0].SequenceNumber)
	}
	wanted.result <- nil
	if err := <-seek; err != nil {
		t.Fatal(err)
	}
	for final := wanted.final; !final; {
		call := repository.next(t)
		final = call.final
		call.result <- nil
	}
}

func TestCachedPublicationOfAViewerThatLeftEnds(t *testing.T) {
	service, _, _ := cachedDelivery(t, 100)
	reached, resume := make(chan struct{}), make(chan struct{})
	testHookCachedOpening = func() { close(reached); <-resume }
	t.Cleanup(func() { _ = service.Close(); testHookCachedOpening = nil })
	if err := service.Start(t.Context(), "viewer"); err != nil {
		t.Fatal(err)
	}
	<-reached
	service.Cancel("viewer")
	waitFor(t, "the viewer never left", func() bool {
		service.mu.Lock()
		defer service.mu.Unlock()
		return len(service.active) == 0
	})
	close(resume)
	waitFor(t, "the flight never ended", func() bool { return deliveryIdle(service) })
	service.cachedSessions.Range(func(id, value any) bool {
		publication := value.(*cachedPublication)
		publication.mu.Lock()
		defer publication.mu.Unlock()
		if !publication.ended {
			t.Errorf("the publication of %v never ends", id)
		}
		return true
	})
}

func TestCachedPublicationFailureDoesNotWaitForOtherViewers(t *testing.T) {
	service, repository, key := cachedDelivery(t, 100)
	if err := service.Start(t.Context(), "holder"); err != nil {
		t.Fatal(err)
	}
	held := repository.next(t) // holds the package's lock while two viewers join one flight
	for joined, id := range []string{"b", "c"} {
		if err := service.Start(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "a viewer never joined", func() bool {
			service.mu.Lock()
			flight := service.flights[key]
			service.mu.Unlock()
			return flight != nil && len(flight.sessionIDs()) == joined+1 && !strings.Contains(fmt.Sprint(flight.sessionIDs()), "holder")
		})
	}
	held.result <- nil
	repository.next(t).result <- nil
	first := repository.next(t)
	first.result <- nil
	repository.next(t).result <- errors.New("disk full")
	// The other viewer's opening is not even read yet.
	select {
	case outcome := <-repository.outcome:
		if outcome != RestartRequiredCode {
			t.Fatalf("outcome = %q", outcome)
		}
	case <-time.After(10 * time.Second):
		t.Error("a failed viewer waits for the others")
	}
	other := repository.next(t)
	if other.session == first.session {
		t.Fatal("the viewers do not share a flight")
	}
	other.result <- nil
	repository.next(t).result <- nil
}

func TestCachedPublicationBoundsABatchByTime(t *testing.T) {
	service, repository, _ := cachedDelivery(t, 40)
	cachedBatchTime = 0
	if err := service.Start(t.Context(), "viewer"); err != nil {
		t.Fatal(err)
	}
	opening := repository.next(t)
	segments := 0
	for _, resource := range opening.resources {
		if resource.Kind == "segment" {
			segments++
		}
	}
	opening.result <- nil
	batch := repository.next(t)
	if segments != 6 || len(batch.resources) != 1 {
		t.Fatalf("slow storage: %d opening segments, then a batch of %d", segments, len(batch.resources))
	}
	batch.result <- nil
}

func TestCachedPackageOpensAroundAResume(t *testing.T) {
	const count = 2000
	service, repository, key := cachedDelivery(t, count)
	path := service.packagePath(key)
	lease := &PackageLease{path: path, until: time.Now().Add(time.Hour)}
	packageLocks.Lock()
	packageLocks.leases[path] = map[*PackageLease]struct{}{lease: {}}
	packageLocks.Unlock()
	lease.ResumeAt(3_001_000) // in segment 1500, counted from 0
	lease.Bind("viewer")
	if err := service.Start(t.Context(), "viewer"); err != nil {
		t.Fatal(err)
	}
	opening := repository.next(t)
	published := map[int]bool{}
	for _, resource := range opening.resources {
		if resource.Kind == "segment" {
			published[resource.SequenceNumber] = true
		}
	}
	if len(published) != cachedOpeningSegments || !published[1] || !published[1500] || !published[1501] || !published[1520] {
		t.Fatalf("opening = %v", published)
	}
	opening.result <- nil
	rest := repository.next(t)
	if sequence := rest.resources[0].SequenceNumber; sequence != 1500+cachedOpeningSegments-3 {
		t.Fatalf("publication goes on at segment %d", sequence)
	}
	rest.result <- nil
}

func TestCachedOpeningStaysInsideTheTitle(t *testing.T) {
	for _, test := range []struct{ count, resume, want int }{{1, 0, 1}, {4, 3, 4}, {4, 90, 4}, {500, 499, 30}, {500, 2, 30}} {
		opening := cachedOpening(test.count, test.resume)
		seen := map[int]bool{}
		for _, index := range opening {
			seen[index] = index >= 0 && index < test.count
		}
		if len(opening) != test.want || len(seen) != test.want || !seen[0] || !seen[min(test.resume, test.count-1)] {
			t.Errorf("%+v: %v", test, opening)
		}
	}
}

// Without hard links the package is copied: one that cannot fit fails before
// playback begins.
func TestCachedPackageThatDoesNotFitNeverOpens(t *testing.T) {
	service, repository, key := cachedDelivery(t, 100)
	linkFile = func(string, string) error { return errors.New("no hard links") }
	t.Cleanup(func() { _ = service.Close(); linkFile = os.Link })
	root := service.packagePath(key)
	index := readPackageIndex(root)
	const huge = 8 << 40
	if err := os.Truncate(filepath.Join(root, "segment-000099.m4s"), huge); err != nil {
		t.Skipf("no sparse files: %v", err)
	}
	index["segment-000099.m4s"] = cachedPackageFile{SHA256: strings.Repeat("b", 64), Size: huge}
	body, err := json.Marshal(index)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".checksums.json"), body, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := service.Start(t.Context(), "viewer"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-repository.calls:
		t.Fatal("playback began on a disk that cannot hold the title")
	case outcome := <-repository.outcome:
		if outcome != "failed" {
			t.Fatalf("outcome = %q", outcome)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("no outcome")
	}
}
