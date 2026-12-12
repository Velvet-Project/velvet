package jobs

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/processing"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// recordingProber answers every probe with one nominal rate, in call order.
type recordingProber struct {
	mutex sync.Mutex
	rate  string
	blobs []string
}

func (prober *recordingProber) ProbeNominalFrameRate(_ context.Context, work storage.InspectionWork) (string, error) {
	prober.mutex.Lock()
	defer prober.mutex.Unlock()
	prober.blobs = append(prober.blobs, work.BlobID)
	return prober.rate, nil
}

func (prober *recordingProber) probed() []string {
	prober.mutex.Lock()
	defer prober.mutex.Unlock()
	return append([]string(nil), prober.blobs...)
}

func nominalFrameRateOf(t *testing.T, fixture backfillFixture, sceneID string) string {
	t.Helper()
	graph, err := fixture.database.GetCanonicalSceneGraph(context.Background(), sceneID)
	if err != nil {
		t.Fatal(err)
	}
	return graph.Editions[0].Presentations[0].Renditions[0].Rendition.NominalFrameRate
}

// Inspections completed before the nominal frame
// rate was recorded get it from a low-priority pass that probes the file again
// for that one value: immersive renditions first, behind background admission
// and a Backfill permit, so nothing is probed while background processing is
// paused, and every such inspection is filled once it is resumed.
func TestNominalFrameRateBackfillFillsOlderInspectionsAndWaitsWhilePaused(t *testing.T) {
	ctx := context.Background()
	fixture := newPipelineFixture(t)
	// Recorded before nominal rates were: neither has one.
	flatScene, flatBlob, _ := fixture.addInspectedVideo(t, "flat.mp4", 'b', flatSeekVideoSource)
	vrScene, vrBlob, _ := fixture.addInspectedVideo(t, "vr_180_sbs.mp4", 'a', vrSeekVideoSource)
	if nominalFrameRateOf(t, fixture, vrScene) != "" || nominalFrameRateOf(t, fixture, flatScene) != "" {
		t.Fatal("the fixture already has nominal frame rates")
	}
	if err := fixture.database.SetProcessingPolicy(ctx, storage.ProcessingPolicy{Paused: true, Mode: "low"}); err != nil {
		t.Fatal(err)
	}
	prober := &recordingProber{rate: "90/1"}
	service := newPipelineService(t, fixture.database, parkedAssetRunner{})
	service.SetNominalFrameRateProber(prober)
	service.nominalFrameRateWaitScale = 0.0001
	passCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	service.startNominalFrameRateBackfill(passCtx)

	time.Sleep(600 * time.Millisecond)
	if probed := prober.probed(); len(probed) != 0 {
		t.Fatalf("probed %v while background processing was paused", probed)
	}
	if err := fixture.database.SetProcessingPolicy(ctx, storage.ProcessingPolicy{Mode: "low"}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && (nominalFrameRateOf(t, fixture, vrScene) == "" ||
		nominalFrameRateOf(t, fixture, flatScene) == "") {
		time.Sleep(20 * time.Millisecond)
	}
	if got := nominalFrameRateOf(t, fixture, vrScene); got != "90/1" {
		t.Fatalf("VR nominal frame rate = %q", got)
	}
	if got := nominalFrameRateOf(t, fixture, flatScene); got != "90/1" {
		t.Fatalf("flat nominal frame rate = %q", got)
	}
	probed := prober.probed()
	if len(probed) < 2 || probed[0] != vrBlob || probed[1] != flatBlob {
		t.Fatalf("probe order = %v, want the immersive blob %s first, then %s", probed, vrBlob, flatBlob)
	}
}

// Recover starts the backfill, as on a server start; and it yields to every
// other kind of work, so here nothing else runs (no asset runner).
func TestRecoverStartsTheNominalFrameRateBackfill(t *testing.T) {
	ctx := context.Background()
	fixture := newPipelineFixture(t)
	_, vrBlob, _ := fixture.addInspectedVideo(t, "vr_180_sbs.mp4", 'a', vrSeekVideoSource)
	service, err := New(fixture.database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.Close() })
	prober := &recordingProber{rate: "60/1"}
	service.SetNominalFrameRateProber(prober)
	if err := service.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && len(prober.probed()) == 0 {
		time.Sleep(20 * time.Millisecond)
	}
	if probed := prober.probed(); len(probed) == 0 || probed[0] != vrBlob {
		t.Fatalf("Recover did not start the nominal frame rate backfill: probed %v", probed)
	}
}

// pausingProber pauses background processing during its first probe, as an
// administrator could while a file is being probed.
type pausingProber struct {
	recordingProber
	database *storage.Database
	paused   atomic.Bool
}

func (prober *pausingProber) ProbeNominalFrameRate(ctx context.Context, work storage.InspectionWork) (string, error) {
	if prober.paused.CompareAndSwap(false, true) {
		if err := prober.database.SetProcessingPolicy(ctx, storage.ProcessingPolicy{Paused: true, Mode: "low"}); err != nil {
			return "", err
		}
	}
	return prober.recordingProber.ProbeNominalFrameRate(ctx, work)
}

// The pass checks pause, resource admission and
// playback before every file, not once a page: a pause made while file #1 is
// probed keeps file #2 from starting, and playback holds the pass.
func TestNominalFrameRateBackfillChecksBeforeEveryFile(t *testing.T) {
	ctx := context.Background()
	fixture := newPipelineFixture(t)
	fixture.addInspectedVideo(t, "vr_one_180_sbs.mp4", 'a', vrSeekVideoSource)
	fixture.addInspectedVideo(t, "vr_two_180_sbs.mp4", 'b', vrSeekVideoSource)
	prober := &pausingProber{recordingProber: recordingProber{rate: "60/1"}, database: fixture.database}
	service := newPipelineService(t, fixture.database, parkedAssetRunner{})
	service.SetNominalFrameRateProber(prober)
	service.nominalFrameRateWaitScale = 0.01
	passCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	service.startNominalFrameRateBackfill(passCtx)

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && len(prober.probed()) == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(600 * time.Millisecond)
	if probed := prober.probed(); len(probed) != 1 {
		t.Fatalf("probed %v: file #2 started after a pause made during file #1", probed)
	}
	// Playback holds the pass even once processing is resumed.
	var streaming atomic.Bool
	streaming.Store(true)
	service.mutex.Lock()
	service.streamingActive = streaming.Load
	service.mutex.Unlock()
	if err := fixture.database.SetProcessingPolicy(ctx, storage.ProcessingPolicy{Mode: "low"}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(600 * time.Millisecond)
	if probed := prober.probed(); len(probed) != 1 {
		t.Fatalf("probed %v while someone was streaming", probed)
	}
	streaming.Store(false)
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && len(prober.probed()) < 2 {
		time.Sleep(10 * time.Millisecond)
	}
	if probed := prober.probed(); len(probed) != 2 {
		t.Fatalf("probed %v after playback ended and processing resumed", probed)
	}
}

// File #2 passes resource
// admission, then waits for its Backfill permit; an I/O stall starts while it
// waits. Once it holds the permit it asks admission again, and does not probe.
func TestNominalFrameRateBackfillAsksAdmissionAgainAfterThePermit(t *testing.T) {
	ctx := context.Background()
	fixture := newPipelineFixture(t)
	fixture.addInspectedVideo(t, "vr_180_sbs.mp4", 'a', vrSeekVideoSource)
	if err := fixture.database.SetProcessingPolicy(ctx, storage.ProcessingPolicy{Mode: "low"}); err != nil {
		t.Fatal(err)
	}
	prober := &recordingProber{rate: "60/1"}
	service := newPipelineService(t, fixture.database, parkedAssetRunner{})
	service.SetNominalFrameRateProber(prober)
	service.nominalFrameRateWaitScale = 0.01
	var stalled atomic.Bool
	service.SetBackgroundAdmission(func(context.Context) string {
		if stalled.Load() {
			return "Disk I/O is stalled: background work is waiting."
		}
		return ""
	}, 5*time.Millisecond)
	// Another backfill holds the only Backfill permit (low mode).
	held, err := service.processingControl.Wait(ctx, processing.Backfill, nil)
	if err != nil {
		t.Fatal(err)
	}
	passCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	service.startNominalFrameRateBackfill(passCtx)
	time.Sleep(300 * time.Millisecond) // admitted, now waiting for the permit
	stalled.Store(true)
	held()
	time.Sleep(500 * time.Millisecond)
	if probed := prober.probed(); len(probed) != 0 {
		t.Fatalf("probed %v after an I/O stall began while it waited for its permit", probed)
	}
	stalled.Store(false)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && len(prober.probed()) == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	if len(prober.probed()) != 1 {
		t.Fatalf("probed %v once the stall ended", prober.probed())
	}
}

// Opening a scene queues exactly one nominal frame
// rate probe per H.264 rendition without one, even while background
// processing is paused; it stores the rate, so the next read is fitted at it.
// Requests are bounded per account.
func TestOpeningASceneProbesItsNominalFrameRateOnce(t *testing.T) {
	ctx := context.Background()
	fixture := newPipelineFixture(t)
	scene, blob, _ := fixture.addInspectedVideo(t, "flat.mp4", 'b', flatSeekVideoSource)
	if err := fixture.database.SetProcessingPolicy(ctx, storage.ProcessingPolicy{Paused: true, Mode: "low"}); err != nil {
		t.Fatal(err)
	}
	prober := &recordingProber{rate: "30/1"}
	service := newPipelineService(t, fixture.database, parkedAssetRunner{})
	service.SetNominalFrameRateProber(prober)
	passCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	service.startNominalFrameRateOpen(passCtx)

	if queued := service.RequestNominalFrameRates("account-a", []string{blob, blob}); queued != 1 {
		t.Fatalf("queued %d probes for one blob", queued)
	}
	if queued := service.RequestNominalFrameRates("account-b", []string{blob}); queued != 0 {
		t.Fatalf("a second open queued %d more probes", queued)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && nominalFrameRateOf(t, fixture, scene) == "" {
		time.Sleep(10 * time.Millisecond)
	}
	if got := nominalFrameRateOf(t, fixture, scene); got != "30/1" {
		t.Fatalf("nominal frame rate after the probe on open = %q (background processing is paused)", got)
	}
	if probed := prober.probed(); len(probed) != 1 || probed[0] != blob {
		t.Fatalf("probed %v; want exactly one probe of %s", probed, blob)
	}
	// One account cannot fill the lane: it is held to its share.
	many := make([]string, 0, 2*nominalFrameRateOpenAccount)
	for index := range 2 * nominalFrameRateOpenAccount {
		many = append(many, fmt.Sprintf("00000000-0000-4000-8000-%012d", index))
	}
	queued := service.RequestNominalFrameRates("account-c", many[:nominalFrameRateOpenQueue/2])
	queued += service.RequestNominalFrameRates("account-c", many[nominalFrameRateOpenQueue/2:])
	if queued > nominalFrameRateOpenAccount {
		t.Fatalf("one account queued %d probes, more than its %d", queued, nominalFrameRateOpenAccount)
	}
}

// blockingProber holds its first probe until released (or its context ends),
// counting every probe; later probes answer at once.
type blockingProber struct {
	recordingProber
	first       chan struct{}
	release     chan struct{}
	calls       atomic.Int32
	deferAll    bool // every probe answers that its mount is not answering
	releaseOnce sync.Once
}

// newBlockingProber is a blockingProber released, at the latest, when the test ends.
func newBlockingProber(t *testing.T, deferAll bool) *blockingProber {
	prober := &blockingProber{first: make(chan struct{}), release: make(chan struct{}), deferAll: deferAll}
	t.Cleanup(prober.releaseProbe)
	return prober
}

func (prober *blockingProber) releaseProbe() {
	prober.releaseOnce.Do(func() { close(prober.release) })
}

func (prober *blockingProber) ProbeNominalFrameRate(ctx context.Context, work storage.InspectionWork) (string, error) {
	rate, err := prober.recordingProber.ProbeNominalFrameRate(ctx, work)
	if prober.calls.Add(1) == 1 {
		close(prober.first)
		select {
		case <-prober.release:
		case <-ctx.Done():
		}
	}
	if prober.deferAll {
		return "", deferredProbe{}
	}
	return rate, err
}

func awaitCondition(t *testing.T, condition func() bool, format string, args ...any) {
	t.Helper()
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if condition() {
			return
		}
	}
	t.Fatalf(format, args...)
}

// openShares is how many on-open probes account has, and the server has, in
// the window.
func openShares(service *Service, account string) (int, int) {
	service.mutex.Lock()
	defer service.mutex.Unlock()
	if service.nominalFrameRateOpen == nil {
		return 0, 0
	}
	return len(service.nominalFrameRateOpen.accounts[account]), len(service.nominalFrameRateOpen.global)
}

func probing(service *Service, blobID string) bool {
	service.mutex.Lock()
	defer service.mutex.Unlock()
	_, held := service.nominalFrameRateProbing[blobID]
	return held
}

// recordWaits records every wait the backfill asks for.
func recordWaits(service *Service) func() []time.Duration {
	var mutex sync.Mutex
	var waits []time.Duration
	service.mutex.Lock()
	service.nominalFrameRateWaited = func(wait time.Duration) {
		mutex.Lock()
		defer mutex.Unlock()
		waits = append(waits, wait)
	}
	service.mutex.Unlock()
	return func() []time.Duration {
		mutex.Lock()
		defer mutex.Unlock()
		return append([]time.Duration(nil), waits...)
	}
}

func waited(waits []time.Duration, wait time.Duration) bool {
	for _, each := range waits {
		if each == wait {
			return true
		}
	}
	return false
}

// An open that finds the backfill probing its file
// gives back its turn and its share, so when the backfill's probe defers, the
// next open asks again.
func TestAnOpenThatLostTheClaimAsksAgainWhenTheBackfillDefers(t *testing.T) {
	ctx := context.Background()
	fixture := newPipelineFixture(t)
	_, blob, _ := fixture.addInspectedVideo(t, "flat.mp4", 'b', flatSeekVideoSource)
	if err := fixture.database.SetProcessingPolicy(ctx, storage.ProcessingPolicy{Mode: "low"}); err != nil {
		t.Fatal(err)
	}
	prober := newBlockingProber(t, true)
	service := newPipelineService(t, fixture.database, parkedAssetRunner{})
	service.SetNominalFrameRateProber(prober)
	service.nominalFrameRateWaitScale = 0.01
	passCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	service.startNominalFrameRateOpen(passCtx)
	service.startNominalFrameRateBackfill(passCtx)
	select {
	case <-prober.first: // the backfill is probing the file
	case <-time.After(5 * time.Second):
		t.Fatal("the backfill never probed")
	}
	if queued := service.RequestNominalFrameRates("account-a", []string{blob}); queued != 1 {
		t.Fatalf("queued %d", queued)
	}
	awaitCondition(t, func() bool { account, global := openShares(service, "account-a"); return account+global == 0 },
		"the open that lost the claim kept its share")
	prober.releaseProbe() // the backfill's probe defers: its mount is not answering
	awaitCondition(t, func() bool { return !probing(service, blob) }, "the backfill kept the claim")
	if queued := service.RequestNominalFrameRates("account-a", []string{blob}); queued != 1 {
		t.Fatalf("the next open queued %d; it must ask again once the backfill deferred", queued)
	}
}

// A probe deferred because its mount is not
// answering gives back the account's and the server's share.
func TestADeferredProbeGivesBackItsShare(t *testing.T) {
	ctx := context.Background()
	fixture := newPipelineFixture(t)
	_, blob, _ := fixture.addInspectedVideo(t, "flat.mp4", 'b', flatSeekVideoSource)
	prober := &deferringProber{}
	service := newPipelineService(t, fixture.database, parkedAssetRunner{})
	service.SetNominalFrameRateProber(prober)
	passCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	service.startNominalFrameRateOpen(passCtx)
	if queued := service.RequestNominalFrameRates("account-a", []string{blob}); queued != 1 {
		t.Fatalf("queued %d", queued)
	}
	awaitCondition(t, func() bool { return len(prober.probed()) == 1 }, "never probed")
	awaitCondition(t, func() bool { account, global := openShares(service, "account-a"); return account+global == 0 },
		"a deferred probe kept its share")
}

// A deferred probe is not a failure, so the
// backfill does not back off for it and goes on with the other files.
func TestADeferredBackfillProbeDoesNotBackOff(t *testing.T) {
	ctx := context.Background()
	fixture := newPipelineFixture(t)
	fixture.addInspectedVideo(t, "flat.mp4", 'b', flatSeekVideoSource)
	fixture.addInspectedVideo(t, "vr_180_sbs.mp4", 'a', vrSeekVideoSource)
	if err := fixture.database.SetProcessingPolicy(ctx, storage.ProcessingPolicy{Mode: "low"}); err != nil {
		t.Fatal(err)
	}
	prober := &deferringProber{}
	service := newPipelineService(t, fixture.database, parkedAssetRunner{})
	service.SetNominalFrameRateProber(prober)
	service.nominalFrameRateWaitScale = 0.0001
	waits := recordWaits(service)
	passCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	service.startNominalFrameRateBackfill(passCtx)
	awaitCondition(t, func() bool { return len(prober.probed()) == 2 && waited(waits(), nominalFrameRateIdle) },
		"the walk did not finish with every file probed")
	if waited(waits(), nominalFrameRateBackoff) {
		t.Fatalf("waits %v; a deferred probe backed the backfill off", waits())
	}
}

// A file the backfill skipped because the on-open
// lane held it is probed later in the same walk, once that probe ends without
// recording a rate.
func TestAFileHeldByTheOpenLaneIsProbedLaterInTheSameWalk(t *testing.T) {
	ctx := context.Background()
	fixture := newPipelineFixture(t)
	_, blob, _ := fixture.addInspectedVideo(t, "flat.mp4", 'b', flatSeekVideoSource)
	if err := fixture.database.SetProcessingPolicy(ctx, storage.ProcessingPolicy{Mode: "low"}); err != nil {
		t.Fatal(err)
	}
	prober := newBlockingProber(t, true)
	service := newPipelineService(t, fixture.database, parkedAssetRunner{})
	service.SetNominalFrameRateProber(prober)
	service.nominalFrameRateWaitScale = 0.01
	passCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	service.startNominalFrameRateOpen(passCtx)
	if queued := service.RequestNominalFrameRates("account-a", []string{blob}); queued != 1 {
		t.Fatalf("queued %d", queued)
	}
	select {
	case <-prober.first: // the open lane is probing the file
	case <-time.After(5 * time.Second):
		t.Fatal("the open lane never probed")
	}
	service.startNominalFrameRateBackfill(passCtx)
	time.Sleep(150 * time.Millisecond) // the backfill comes to the held file
	if probed := prober.probed(); len(probed) != 1 {
		t.Fatalf("probed %v while the open lane held the file", probed)
	}
	prober.releaseProbe() // the open lane's probe defers
	awaitCondition(t, func() bool { return len(prober.probed()) == 2 },
		"the backfill never came back to the file it skipped")
}

// deferringProber answers that the mount is not answering.
type deferringProber struct{ recordingProber }

type deferredProbe struct{}

func (deferredProbe) Error() string   { return "probe deferred: mount_stalled" }
func (deferredProbe) Temporary() bool { return true }

func (prober *deferringProber) ProbeNominalFrameRate(ctx context.Context, work storage.InspectionWork) (string, error) {
	_, _ = prober.recordingProber.ProbeNominalFrameRate(ctx, work)
	return "", deferredProbe{}
}

// The backfill and the on-open lane never probe one
// file at once, whichever starts first.
func TestTheTwoNominalFrameRateLanesNeverProbeOneFileTwice(t *testing.T) {
	for _, openFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("open-first=%v", openFirst), func(t *testing.T) {
			twoLanesProbeOnce(t, openFirst)
		})
	}
}

func twoLanesProbeOnce(t *testing.T, openFirst bool) {
	ctx := context.Background()
	fixture := newPipelineFixture(t)
	_, blob, _ := fixture.addInspectedVideo(t, "flat.mp4", 'b', flatSeekVideoSource)
	if err := fixture.database.SetProcessingPolicy(ctx, storage.ProcessingPolicy{Mode: "low"}); err != nil {
		t.Fatal(err)
	}
	prober := &blockingProber{recordingProber: recordingProber{rate: "30/1"}, first: make(chan struct{}),
		release: make(chan struct{})}
	var released sync.Once
	releaseProbe := func() { released.Do(func() { close(prober.release) }) }
	t.Cleanup(releaseProbe)
	service := newPipelineService(t, fixture.database, parkedAssetRunner{})
	service.SetNominalFrameRateProber(prober)
	service.nominalFrameRateWaitScale = 0.01
	passCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	service.startNominalFrameRateOpen(passCtx)
	open := func() {
		if queued := service.RequestNominalFrameRates("account-a", []string{blob}); queued != 1 {
			t.Fatalf("queued %d", queued)
		}
	}
	if openFirst {
		open()
	} else {
		service.startNominalFrameRateBackfill(passCtx)
	}
	select {
	case <-prober.first: // the first lane is probing the file
	case <-time.After(5 * time.Second):
		t.Fatal("the first lane never probed")
	}
	// The other lane comes to the file while the first one's probe runs.
	if openFirst {
		service.startNominalFrameRateBackfill(passCtx)
	} else {
		open()
	}
	time.Sleep(300 * time.Millisecond)
	if probed := prober.probed(); len(probed) != 1 {
		t.Fatalf("probed %v while the other lane held the file", probed)
	}
	releaseProbe()
	time.Sleep(200 * time.Millisecond)
	if probed := prober.probed(); len(probed) != 1 {
		t.Fatalf("probed %v; one file, one probe", probed)
	}
}

// A probe deferred because the mount is not
// answering records nothing, and the next open asks again.
func TestADeferredProbeRecordsNothing(t *testing.T) {
	ctx := context.Background()
	fixture := newPipelineFixture(t)
	scene, blob, _ := fixture.addInspectedVideo(t, "flat.mp4", 'b', flatSeekVideoSource)
	prober := &deferringProber{}
	service := newPipelineService(t, fixture.database, parkedAssetRunner{})
	service.SetNominalFrameRateProber(prober)
	passCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	service.startNominalFrameRateOpen(passCtx)
	if queued := service.RequestNominalFrameRates("account-a", []string{blob}); queued != 1 {
		t.Fatalf("queued %d", queued)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && len(prober.probed()) == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	if got := nominalFrameRateOf(t, fixture, scene); got != "" {
		t.Fatalf("a deferred probe recorded %q", got)
	}
	if queued := service.RequestNominalFrameRates("account-a", []string{blob}); queued != 1 {
		t.Fatalf("the next open queued %d; a deferred probe must be asked for again", queued)
	}
}

// A file the on-open lane holds past the bound is
// skipped for this walk, so the files after it are still probed.
func TestAFileHeldTooLongIsSkippedForThisWalk(t *testing.T) {
	ctx := context.Background()
	fixture := newPipelineFixture(t)
	_, heldBlob, _ := fixture.addInspectedVideo(t, "vr_180_sbs.mp4", 'a', vrSeekVideoSource)
	_, laterBlob, _ := fixture.addInspectedVideo(t, "flat.mp4", 'b', flatSeekVideoSource)
	if err := fixture.database.SetProcessingPolicy(ctx, storage.ProcessingPolicy{Mode: "low"}); err != nil {
		t.Fatal(err)
	}
	prober := newBlockingProber(t, false) // the open lane's probe never ends
	prober.rate = "30/1"
	service := newPipelineService(t, fixture.database, parkedAssetRunner{})
	service.SetNominalFrameRateProber(prober)
	// The first probe stays blocked for the entire test. Exercise all 30
	// retries without spending the assertion window sleeping between reads.
	service.nominalFrameRateWaitScale = 0.0001
	passCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	service.startNominalFrameRateOpen(passCtx)
	if queued := service.RequestNominalFrameRates("account-a", []string{heldBlob}); queued != 1 {
		t.Fatalf("queued %d", queued)
	}
	select {
	case <-prober.first: // the open lane holds the immersive file, the walk's first
	case <-time.After(5 * time.Second):
		t.Fatal("the open lane never probed")
	}
	service.startNominalFrameRateBackfill(passCtx)
	awaitCondition(t, func() bool {
		for _, blob := range prober.probed() {
			if blob == laterBlob {
				return true
			}
		}
		return false
	}, "a file held past the bound kept the walk from the files after it")
}

type failingWorkStore struct{}

func (failingWorkStore) NominalFrameRateWork(context.Context, string) (storage.InspectionWork, error) {
	return storage.InspectionWork{}, errors.New("database is busy")
}

func (failingWorkStore) SetInspectionNominalFrameRate(context.Context, string, string) error {
	return nil
}

// An open whose work could not be read probed
// nothing: it gives back its turn and its shares.
func TestAFailedWorkReadGivesBackItsShare(t *testing.T) {
	service := &Service{nominalFrameRateProber: &recordingProber{},
		nominalFrameRateOpen: &nominalFrameRateOpen{queue: make(chan nominalFrameRateOpenRequest, nominalFrameRateOpenQueue),
			attempted: map[string]time.Time{}, accounts: map[string][]time.Time{}}}
	if queued := service.RequestNominalFrameRates("account-a", []string{"blob"}); queued != 1 {
		t.Fatalf("queued %d", queued)
	}
	request := <-service.nominalFrameRateOpen.queue
	service.probeNominalFrameRateOnOpen(context.Background(), &recordingProber{}, failingWorkStore{}, request)
	if account, global := openShares(service, "account-a"); account+global != 0 {
		t.Fatalf("shares %d and %d kept after a failed work read", account, global)
	}
	if queued := service.RequestNominalFrameRates("account-a", []string{"blob"}); queued != 1 {
		t.Fatalf("the next open queued %d; want it to ask again", queued)
	}
}

// staleBackfillPages lists a backfill page, then has the on-open lane's probe
// land (the rate recorded, its claim released) before the backfill claims the
// file: the race the backfill must not probe twice through.
type staleBackfillPages struct {
	*storage.Database
	recorded atomic.Bool
}

func (pages *staleBackfillPages) ListNominalFrameRateBackfillPage(ctx context.Context,
	cursor storage.NominalFrameRateBackfillCursor, limit int) ([]storage.InspectionWork,
	storage.NominalFrameRateBackfillCursor, error) {
	works, next, err := pages.Database.ListNominalFrameRateBackfillPage(ctx, cursor, limit)
	if len(works) > 0 && pages.recorded.CompareAndSwap(false, true) {
		if err := pages.Database.SetInspectionNominalFrameRate(ctx, works[0].BlobID, "30/1"); err != nil {
			return nil, next, err
		}
	}
	return works, next, err
}

// The backfill reads a file again once it holds
// its claim, and does not probe one whose rate was recorded since its page.
func TestTheBackfillDoesNotProbeAFileRecordedSinceItsPage(t *testing.T) {
	ctx := context.Background()
	fixture := newPipelineFixture(t)
	fixture.addInspectedVideo(t, "flat.mp4", 'b', flatSeekVideoSource)
	if err := fixture.database.SetProcessingPolicy(ctx, storage.ProcessingPolicy{Mode: "low"}); err != nil {
		t.Fatal(err)
	}
	prober := &recordingProber{rate: "60/1"}
	service := newPipelineService(t, &staleBackfillPages{Database: fixture.database}, parkedAssetRunner{})
	service.SetNominalFrameRateProber(prober)
	service.nominalFrameRateWaitScale = 0.0001
	waits := recordWaits(service)
	passCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	service.startNominalFrameRateBackfill(passCtx)
	awaitCondition(t, func() bool { return waited(waits(), nominalFrameRateIdle) }, "the walk never finished")
	if probed := prober.probed(); len(probed) != 0 {
		t.Fatalf("probed %v; the rate was recorded before the claim", probed)
	}
}

// staleOpenWork serves the on-open lane its first read, then has the
// backfill's probe land (the rate recorded) before the lane claims the file.
type staleOpenWork struct {
	*storage.Database
	recorded atomic.Bool
}

func (store *staleOpenWork) NominalFrameRateWork(ctx context.Context, blobID string) (storage.InspectionWork, error) {
	work, err := store.Database.NominalFrameRateWork(ctx, blobID)
	if err == nil && store.recorded.CompareAndSwap(false, true) {
		if err := store.Database.SetInspectionNominalFrameRate(ctx, blobID, "30/1"); err != nil {
			return storage.InspectionWork{}, err
		}
	}
	return work, err
}

// The on-open lane reads a file again once it
// holds its claim, and does not probe one whose rate was recorded meanwhile.
func TestTheOpenLaneDoesNotProbeAFileRecordedSinceItsRead(t *testing.T) {
	ctx := context.Background()
	fixture := newPipelineFixture(t)
	_, blob, _ := fixture.addInspectedVideo(t, "flat.mp4", 'b', flatSeekVideoSource)
	prober := &recordingProber{rate: "60/1"}
	service := newPipelineService(t, &staleOpenWork{Database: fixture.database}, parkedAssetRunner{})
	service.SetNominalFrameRateProber(prober)
	passCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	service.startNominalFrameRateOpen(passCtx)
	if queued := service.RequestNominalFrameRates("account-a", []string{blob}); queued != 1 {
		t.Fatalf("queued %d", queued)
	}
	awaitCondition(t, func() bool { return !probing(service, blob) && queueEmpty(service) },
		"the open lane never finished")
	time.Sleep(50 * time.Millisecond)
	if probed := prober.probed(); len(probed) != 0 {
		t.Fatalf("probed %v; the rate was recorded before the claim", probed)
	}
}

func queueEmpty(service *Service) bool {
	service.mutex.Lock()
	defer service.mutex.Unlock()
	return service.nominalFrameRateOpen != nil && len(service.nominalFrameRateOpen.queue) == 0
}
