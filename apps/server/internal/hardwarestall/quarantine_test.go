package hardwarestall

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var heavyVR = Media{Codec: "hevc", Width: 8192, Height: 4096, BitDepth: 8, VR: true}

// timeoutTriggers are the stalls that only show a run went without output.
var timeoutTriggers = []string{TriggerStallTimeout, TriggerJobDeadline, TriggerPlaybackFirstOutput,
	TriggerPlaybackMidStream}

// TestOneFileTimeoutKeepsTheFileAndTheDeviceOnTheGPU: a stereo preview of one
// 8K HEVC VR file outlives the stall timeout on a healthy GPU, which may only
// have been busy. The run goes to software; the device keeps running and is
// checked, and the file stays on the GPU for later runs, on every backend.
func TestOneFileTimeoutKeepsTheFileAndTheDeviceOnTheGPU(t *testing.T) {
	for _, trigger := range timeoutTriggers {
		for _, device := range []string{DeviceKey("vaapi", renderNode), DeviceKey("nvidia", cudaDevice),
			DeviceKey("amf", "0"), DeviceKey("videotoolbox", ""), DeviceKey("v4l2m2m", "")} {
			store := &memoryQuarantineStore{}
			quarantine := NewQuarantine(store)
			if err := quarantine.Load(context.Background()); err != nil {
				t.Fatal(err)
			}
			breaker := New(0)
			breaker.SetQuarantine(quarantine)
			checked := make(chan Stall, 1)
			breaker.SetFileStallCheck(func(stall Stall) { checked <- stall })
			if breaker.Trip(Stall{Source: SourceGeneratedAssets, Device: device, Trigger: trigger,
				Operation: OperationStereoPreview, Media: heavyVR, File: File{BlobID: "blob-8k"},
				Reason: "stereo preview decode still running after the stall timeout"}) {
				t.Fatalf("%s on %s: one file's stall paused the device", trigger, device)
			}
			if breaker.Open(device) || len(breaker.State().Open) != 0 {
				t.Fatalf("%s on %s: the device is paused: %+v", trigger, device, breaker.State())
			}
			select {
			case stall := <-checked:
				if stall.Device != device || stall.Operation != OperationStereoPreview {
					t.Fatalf("%s on %s: checked %+v", trigger, device, stall)
				}
			case <-time.After(time.Second):
				t.Fatalf("%s on %s: the device was not checked after the file's stall", trigger, device)
			}
			breaker.Wait()
			if breaker.FileExcluded("blob-8k") || quarantine.Decision("blob-8k") != "" {
				t.Fatalf("%s on %s: a timeout quarantined the file", trigger, device)
			}
			if counts := quarantine.Counts(); counts.Files != 0 || len(store.writes()) != 0 {
				t.Fatalf("%s on %s: counts %+v, writes %v", trigger, device, counts, store.writes())
			}
			if status := breaker.Status(); strings.Contains(status, "kept off every GPU") {
				t.Fatalf("%s on %s: status = %q", trigger, device, status)
			}
		}
	}
}

// TestAStrongDecodeErrorQuarantinesTheFileAndKeepsTheDevice: a decode that
// printed a GPU reset's trace is evidence the file breaks the GPU. The file
// goes on the quarantine list; the GPU keeps serving every other file, on
// every backend alike.
func TestAStrongDecodeErrorQuarantinesTheFileAndKeepsTheDevice(t *testing.T) {
	for _, device := range []string{DeviceKey("vaapi", renderNode), DeviceKey("nvidia", cudaDevice),
		DeviceKey("amf", "0"), DeviceKey("videotoolbox", ""), DeviceKey("v4l2m2m", "")} {
		breaker := New(0)
		checked := make(chan Stall, 1)
		breaker.SetFileStallCheck(func(stall Stall) { checked <- stall })
		if breaker.Trip(Stall{Source: SourceGeneratedAssets, Device: device, Trigger: TriggerHardwareDecodeError,
			Operation: OperationStereoPreview, Media: heavyVR, File: File{BlobID: "blob-8k"},
			Reason: "Failed to sync surface"}) {
			t.Fatalf("%s: one file's decode error paused the device", device)
		}
		if breaker.Open(device) || len(breaker.State().Open) != 0 {
			t.Fatalf("%s: the device is paused: %+v", device, breaker.State())
		}
		if !breaker.FileExcluded("blob-8k") || breaker.FileExcluded("blob-other") {
			t.Fatalf("%s: quarantine excluded the wrong files", device)
		}
		select {
		case stall := <-checked:
			if stall.Device != device || stall.Operation != OperationStereoPreview {
				t.Fatalf("%s: checked %+v", device, stall)
			}
		case <-time.After(time.Second):
			t.Fatalf("%s: the device was not checked after the file's decode error", device)
		}
		if counts := breaker.Quarantine().Counts(); counts.Files != 1 || counts.AwaitingReview != 1 {
			t.Fatalf("%s: counts = %+v", device, counts)
		}
		if status := breaker.Status(); !strings.Contains(status, "1 files are kept off every GPU") {
			t.Fatalf("%s: status = %q", device, status)
		}
	}
}

// TestTimeoutsPauseTheDeviceWithoutQuarantiningTheirFiles: three different
// files timing out on one device within the window still pause it, but none
// of them is quarantined or marked "GPU was failing", and a file an
// administrator allowed stays allowed. In a mixed window only the file with a
// strong decode error is marked.
func TestTimeoutsPauseTheDeviceWithoutQuarantiningTheirFiles(t *testing.T) {
	for _, trigger := range timeoutTriggers {
		store := &memoryQuarantineStore{stored: map[string]QuarantineEntry{
			"blob-allowed": {Decision: DecisionAllowGPU, Revision: 1, Device: renderNode}}}
		quarantine, breaker := fastQuarantine(store)
		for index, blob := range []string{"blob-allowed", "blob-b", "blob-c"} {
			paused := breaker.Trip(Stall{Source: SourceGeneratedAssets, Device: renderNode, Trigger: trigger,
				Operation: OperationPreview, File: File{BlobID: blob}})
			if paused != (index == 2) {
				t.Fatalf("%s: stall %d of %s paused %t", trigger, index+1, blob, paused)
			}
		}
		breaker.Wait()
		if state := breaker.State(); len(state.Open) != 1 || state.Open[0].Cause.DistinctFiles != 3 {
			t.Fatalf("%s: state = %+v", trigger, state)
		}
		for _, blob := range []string{"blob-allowed", "blob-b", "blob-c"} {
			if quarantine.Excluded(blob) {
				t.Fatalf("%s: %s is off the GPU (%s)", trigger, blob, quarantine.Decision(blob))
			}
		}
		if store.row("blob-allowed").Decision != DecisionAllowGPU || len(store.writes()) != 0 || len(store.order) != 0 {
			t.Fatalf("%s: stored %+v, writes %v, order %v", trigger, store.row("blob-allowed"), store.writes(), store.order)
		}
		if counts := quarantine.Counts(); counts.Files != 0 || counts.GPUFailing != 0 {
			t.Fatalf("%s: counts = %+v", trigger, counts)
		}
	}

	// A memory-only list marks nothing either.
	breaker := New(0)
	for _, blob := range []string{"blob-a", "blob-b", "blob-c"} {
		breaker.Trip(Stall{Source: SourcePlayback, Device: renderNode, Trigger: TriggerPlaybackFirstOutput,
			Operation: OperationPlaybackTranscode, File: File{BlobID: blob}})
	}
	breaker.Wait()
	if !breaker.Open(renderNode) || breaker.FileExcluded("blob-a") || breaker.Quarantine().Counts().Files != 0 {
		t.Fatalf("memory only: open %t, blob-a excluded %t, counts %+v", breaker.Open(renderNode),
			breaker.FileExcluded("blob-a"), breaker.Quarantine().Counts())
	}

	// One strong decode error and two timeouts: the device pauses and only
	// the decode error's file is marked.
	store := &memoryQuarantineStore{}
	quarantine, breaker := fastQuarantine(store)
	breaker.Trip(Stall{Source: SourceGeneratedAssets, Device: renderNode, Trigger: TriggerHardwareDecodeError,
		Operation: OperationPreview, File: File{BlobID: "blob-reset"}})
	breaker.Trip(Stall{Source: SourceGeneratedAssets, Device: renderNode, Trigger: TriggerStallTimeout,
		Operation: OperationPreview, File: File{BlobID: "blob-b"}})
	if !breaker.Trip(Stall{Source: SourceGeneratedAssets, Device: renderNode, Trigger: TriggerJobDeadline,
		Operation: OperationFingerprint, File: File{BlobID: "blob-c"}}) {
		t.Fatal("mixed: the third file did not pause the device")
	}
	breaker.Wait()
	if got := quarantine.Decision("blob-reset"); got != DecisionGPUFailing || store.row("blob-reset").Decision != got {
		t.Fatalf("mixed: blob-reset = %s, stored %+v", got, store.row("blob-reset"))
	}
	for _, blob := range []string{"blob-b", "blob-c"} {
		if quarantine.Excluded(blob) || store.row(blob) != (QuarantineEntry{}) {
			t.Fatalf("mixed: %s excluded %t, stored %+v", blob, quarantine.Excluded(blob), store.row(blob))
		}
	}
}

// TestDistinctFilesWithinTheWindowPauseTheDevice pauses a device once three
// different files stall on it within ten minutes: that is the GPU, not the
// files. The same file stalling again, or files further apart, never does.
func TestDistinctFilesWithinTheWindowPauseTheDevice(t *testing.T) {
	now := time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC)
	breaker := New(30 * time.Minute)
	breaker.SetClock(func() time.Time { return now })
	stall := func(blob string) bool {
		return breaker.Trip(Stall{Source: SourceGeneratedAssets, Device: renderNode, Trigger: TriggerStallTimeout,
			Operation: OperationPreview, Media: heavyVR, File: File{BlobID: blob}})
	}
	for range 3 {
		if stall("blob-a") {
			t.Fatal("the same file stalling again paused the device")
		}
		now = now.Add(time.Minute)
	}
	if stall("blob-b") {
		t.Fatal("a second file paused the device")
	}
	now = now.Add(11 * time.Minute) // blob-a and blob-b leave the window
	if stall("blob-c") || stall("blob-d") {
		t.Fatal("files outside the window counted toward the pause")
	}
	now = now.Add(9 * time.Minute)
	if !stall("blob-e") {
		t.Fatal("a third file within the window did not pause the device")
	}
	state := breaker.State()
	if len(state.Open) != 1 || state.Open[0].Cause.DistinctFiles != 3 ||
		state.Open[0].Cause.File.BlobID != "blob-e" {
		t.Fatalf("state = %+v", state)
	}
	// A run already on the paused GPU does not quarantine its file.
	if stall("blob-f") || breaker.FileExcluded("blob-f") {
		t.Fatal("a stall on a paused device quarantined its file")
	}
	// After the cooldown the window starts again.
	now = now.Add(31 * time.Minute)
	if stall("blob-g") || breaker.Open(renderNode) {
		t.Fatal("the window did not start again after the cooldown")
	}
}

// TestDeviceEvidenceStillPausesTheDevice: a stall no file explains, a probe
// that fails or produces nothing, and an FFmpeg the driver will not release
// pause the device, with or without a file, and quarantine nothing.
func TestDeviceEvidenceStillPausesTheDevice(t *testing.T) {
	for _, stall := range []Stall{
		{Trigger: TriggerStallTimeout},
		{Trigger: TriggerProbeTimeout, File: File{BlobID: "blob-a"}},
		{Trigger: TriggerProbeFailed, File: File{BlobID: "blob-a"}},
		{Trigger: TriggerProcessAbandoned, File: File{BlobID: "blob-a"}},
	} {
		breaker := New(0)
		stall.Device, stall.Source = DeviceKey("nvidia", cudaDevice), SourceGeneratedAssets
		if !breaker.Trip(stall) || !breaker.Open(stall.Device) {
			t.Fatalf("%s did not pause the device", stall.Trigger)
		}
		if breaker.FileExcluded("blob-a") {
			t.Fatalf("%s quarantined the file", stall.Trigger)
		}
	}
}

// memoryQuarantineStore is a store with the database's revision rules, a
// log of the order its writes arrive in, and failures a test can inject.
type memoryQuarantineStore struct {
	mu      sync.Mutex
	stalls  []FileStall
	stored  map[string]QuarantineEntry
	order   []string
	loadErr error
	// failStalls fails that many stall writes of a blob before saving them;
	// failAll fails every one; permanent refuses a blob's stalls for good;
	// gone are blobs the store no longer holds.
	failStalls map[string]int
	failAll    bool
	permanent  map[string]bool
	gone       map[string]bool
	// blocked holds a blob's stall writes until release is closed (or their
	// deadline ends).
	blocked map[string]chan struct{}
	// attempts counts every stall write tried, per blob.
	attempts map[string]int
	// writing, when set, is called inside a stall write before it is
	// applied.
	writing func(blob string)
}

func (store *memoryQuarantineStore) RecordGPUFileStall(ctx context.Context, stall FileStall) (QuarantineEntry, error) {
	store.mu.Lock()
	if store.attempts == nil {
		store.attempts = map[string]int{}
	}
	store.attempts[stall.BlobID]++
	block := store.blocked[stall.BlobID]
	store.mu.Unlock()
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return QuarantineEntry{}, ctx.Err()
		}
	}
	if store.writing != nil {
		store.writing(stall.BlobID)
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	switch {
	case store.gone[stall.BlobID]:
		return QuarantineEntry{}, ErrFileGone
	case store.permanent[stall.BlobID]:
		return QuarantineEntry{}, fmt.Errorf("check constraint: %w", ErrPermanent)
	case store.failAll || store.failStalls[stall.BlobID] > 0:
		if store.failStalls[stall.BlobID] > 0 {
			store.failStalls[stall.BlobID]--
		}
		return QuarantineEntry{}, errors.New("database unavailable")
	}
	store.stalls = append(store.stalls, stall)
	store.order = append(store.order, "stall:"+stall.BlobID)
	if store.stored == nil {
		store.stored = make(map[string]QuarantineEntry)
	}
	current, known := store.stored[stall.BlobID]
	switch {
	case !known:
		store.stored[stall.BlobID] = QuarantineEntry{Decision: DecisionPending, Revision: stall.Revision,
			Device: stall.Device}
	case stall.Revision > current.Revision:
		if current.Decision != DecisionKeepCPU {
			current.Decision = DecisionPending
		}
		current.Revision, current.Device = stall.Revision, stall.Device
		store.stored[stall.BlobID] = current
	}
	return store.stored[stall.BlobID], nil
}

// rowsLocked are blobs' rows, those the store holds.
func (store *memoryQuarantineStore) rowsLocked(blobs []string) map[string]QuarantineEntry {
	rows := map[string]QuarantineEntry{}
	for _, blob := range blobs {
		if row, known := store.stored[blob]; known {
			rows[blob] = row
		}
	}
	return rows
}

func (store *memoryQuarantineStore) decide(blobs []string, decision string, revision int64) Decided {
	store.mu.Lock()
	defer store.mu.Unlock()
	store.order = append(store.order, "decide:"+decision)
	var changed []string
	for _, blob := range blobs {
		if current, known := store.stored[blob]; known && current.Revision < revision && current.Decision != decision {
			current.Decision, current.Revision = decision, revision
			store.stored[blob] = current
			changed = append(changed, blob)
		}
	}
	return Decided{Changed: changed, Rows: store.rowsLocked(blobs)}
}

// row is blob's stored row.
func (store *memoryQuarantineStore) row(blob string) QuarantineEntry {
	store.mu.Lock()
	defer store.mu.Unlock()
	return store.stored[blob]
}

func (store *memoryQuarantineStore) GPUQuarantineState(context.Context) (map[string]QuarantineEntry, int64, error) {
	store.mu.Lock()
	defer store.mu.Unlock()
	entries := make(map[string]QuarantineEntry, len(store.stored))
	var highest int64
	for blob, entry := range store.stored {
		entries[blob] = entry
		highest = max(highest, entry.Revision)
	}
	return entries, highest, store.loadErr
}

func (store *memoryQuarantineStore) MarkGPUFailing(_ context.Context, blobs []string, device string,
	revision int64) (map[string]QuarantineEntry, error) {
	store.mu.Lock()
	defer store.mu.Unlock()
	store.order = append(store.order, "failing:"+device)
	for _, blob := range blobs {
		if current, known := store.stored[blob]; known && current.Revision < revision && current.Decision != DecisionKeepCPU {
			current.Decision, current.Revision, current.Device = DecisionGPUFailing, revision, device
			store.stored[blob] = current
		}
	}
	return store.rowsLocked(blobs), nil
}

// decideIn is a DecisionApply on store.
func decideIn(store *memoryQuarantineStore, decision string, blobs ...string) DecisionApply {
	return func(_ context.Context, revision int64) (Decided, error) {
		return store.decide(blobs, decision, revision), nil
	}
}

// awaitLockWaiter waits until someone besides the holder waits for blob's
// lock: a stall racing a decision has reached it.
func awaitLockWaiter(t *testing.T, quarantine *Quarantine, blob string) {
	t.Helper()
	awaitLockWaiters(t, quarantine, blob, 1)
}

// awaitLockWaiters waits until waiters goroutines wait for blob's lock,
// which the caller holds.
func awaitLockWaiters(t *testing.T, quarantine *Quarantine, blob string, waiters int) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		for index := range quarantine.files.shards {
			shard := &quarantine.files.shards[index]
			shard.mu.Lock()
			held := shard.locks[blob]
			refs := 0
			if held != nil {
				refs = held.refs
			}
			shard.mu.Unlock()
			if refs >= waiters+1 {
				return
			}
		}
	}
	t.Fatalf("fewer than %d waited for %s's lock", waiters, blob)
}

// TestQuarantineWritesThroughLoadsAndFollowsDecisions persists each stall
// with its source class, loads the stored list at start without losing a
// stall seen first, and follows an administrator's decisions: allow GPU
// releases the file until it stalls again, keep on CPU holds it.
func TestQuarantineWritesThroughLoadsAndFollowsDecisions(t *testing.T) {
	store := &memoryQuarantineStore{stored: map[string]QuarantineEntry{
		"blob-kept": {Decision: DecisionKeepCPU, Revision: 5}}}
	quarantine := NewQuarantine(store)
	breaker := New(0)
	breaker.SetQuarantine(quarantine)
	breaker.Trip(Stall{Source: SourcePlayback, Device: renderNode, Trigger: TriggerHardwareDecodeError,
		Operation: OperationPlaybackTranscode, Media: heavyVR, File: File{BlobID: "blob-8k"}})
	quarantine.Wait()
	if len(store.stalls) != 1 || store.stalls[0].SourceClass != "hevc-8bit-beyond_uhd-vr" ||
		store.stalls[0].Operation != OperationPlaybackTranscode || store.stalls[0].Device != renderNode ||
		store.stalls[0].Source != SourcePlayback || store.stalls[0].Revision <= 0 {
		t.Fatalf("stored stalls = %+v", store.stalls)
	}
	if err := quarantine.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !quarantine.Excluded("blob-kept") || !quarantine.Excluded("blob-8k") {
		t.Fatal("load lost a stored or a fresh entry")
	}
	if counts := quarantine.Counts(); counts.Files != 2 || counts.AwaitingReview != 1 || counts.KeptOnCPU != 1 {
		t.Fatalf("counts = %+v", counts)
	}
	ctx := context.Background()
	if changed, err := quarantine.Decide(ctx, DecisionAllowGPU,
		[]string{"blob-8k"}, decideIn(store, DecisionAllowGPU, "blob-8k")); err != nil || len(changed) != 1 {
		t.Fatalf("allow = %v, %v", changed, err)
	}
	if quarantine.Excluded("blob-8k") {
		t.Fatal("allow GPU did not release the file")
	}
	breaker.Trip(Stall{Source: SourceGeneratedAssets, Device: renderNode, Trigger: TriggerHardwareDecodeError,
		File: File{BlobID: "blob-8k"}})
	breaker.Trip(Stall{Source: SourceGeneratedAssets, Device: renderNode, Trigger: TriggerHardwareDecodeError,
		File: File{BlobID: "blob-kept"}})
	quarantine.Wait()
	if !quarantine.Excluded("blob-8k") || len(store.stalls) != 3 || store.stored["blob-8k"].Decision != DecisionPending {
		t.Fatal("a released file that stalled again did not come back")
	}
	if counts := quarantine.Counts(); counts.Files != 2 || counts.AwaitingReview != 1 {
		t.Fatalf("a kept file became pending again: %+v", counts)
	}
}

// TestAStallDuringADecisionIsNotUndone checks that a
// stall that lands while "Allow GPU again" is being saved keeps the file
// off the GPU, in memory as in the store.
func TestAStallDuringADecisionIsNotUndone(t *testing.T) {
	store := &memoryQuarantineStore{}
	quarantine := NewQuarantine(store)
	breaker := New(0)
	breaker.SetQuarantine(quarantine)
	stall := Stall{Source: SourceGeneratedAssets, Device: renderNode, Trigger: TriggerHardwareDecodeError,
		File: File{BlobID: "blob-8k"}}
	breaker.Trip(stall)
	quarantine.Wait()
	saving, release := make(chan struct{}), make(chan struct{})
	decided := make(chan []string, 1)
	go func() {
		changed, _ := quarantine.Decide(context.Background(), DecisionAllowGPU, []string{"blob-8k"},
			func(ctx context.Context, revision int64) (Decided, error) {
				close(saving)
				<-release
				return store.decide([]string{"blob-8k"}, DecisionAllowGPU, revision), nil
			})
		decided <- changed
	}()
	<-saving
	// The file stalls again while the decision is saved: its lock is busy,
	// so the stall joins the file's dirty record and returns at once.
	breaker.Trip(stall)
	close(release)
	if changed := <-decided; len(changed) != 1 {
		t.Fatalf("the decision changed %v", changed)
	}
	quarantine.Wait()
	if !quarantine.Excluded("blob-8k") || store.stored["blob-8k"].Decision != DecisionPending {
		t.Fatalf("memory excluded %t, store %+v; want the later stall to stand in both",
			quarantine.Excluded("blob-8k"), store.stored["blob-8k"])
	}
}

// TestAStallBeforeADecisionIsWrittenBeforeIt checks that
// a stall whose write is still queued when an administrator decides is
// written first, so it can never reopen the file after the decision.
func TestAStallBeforeADecisionIsWrittenBeforeIt(t *testing.T) {
	store := &memoryQuarantineStore{stored: map[string]QuarantineEntry{"blob-8k": {Decision: DecisionPending, Revision: 1}}}
	quarantine := NewQuarantine(store)
	if err := quarantine.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	breaker := New(0)
	breaker.SetQuarantine(quarantine)
	breaker.Trip(Stall{Source: SourceGeneratedAssets, Device: renderNode, Trigger: TriggerHardwareDecodeError,
		File: File{BlobID: "blob-8k"}})
	if _, err := quarantine.Decide(context.Background(), DecisionAllowGPU,
		[]string{"blob-8k"}, decideIn(store, DecisionAllowGPU, "blob-8k")); err != nil {
		t.Fatal(err)
	}
	quarantine.Wait()
	if strings.Join(store.order, ",") != "stall:blob-8k,decide:allow_gpu" {
		t.Fatalf("store writes = %v", store.order)
	}
	if quarantine.Excluded("blob-8k") || store.stored["blob-8k"].Decision != DecisionAllowGPU {
		t.Fatalf("memory excluded %t, store %+v; want the decision in both", quarantine.Excluded("blob-8k"),
			store.stored["blob-8k"])
	}
}

// TestRevisionsKeepRisingAcrossARestart: a list loaded from the store hands
// out revisions above every stored one, even with a clock behind them.
func TestRevisionsKeepRisingAcrossARestart(t *testing.T) {
	store := &memoryQuarantineStore{stored: map[string]QuarantineEntry{"blob-a": {Decision: DecisionPending, Revision: 1 << 62}}}
	quarantine := NewQuarantine(store)
	quarantine.now = func() time.Time { return time.Unix(0, 1000) }
	if err := quarantine.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	revision := quarantine.nextRevision()
	if revision <= 1<<62 {
		t.Fatalf("revision %d is not above the stored one", revision)
	}
}

func TestSourceClassNamesWhatIsKnown(t *testing.T) {
	for media, want := range map[Media]string{
		heavyVR: "hevc-8bit-beyond_uhd-vr",
		{Codec: "h264", Width: 1920, Height: 1080, BitDepth: 8}: "h264-8bit-hd",
		{Codec: "av1", Width: 3840, Height: 2160, BitDepth: 10}: "av1-10bit-uhd",
		{}: "unknown-unknown-unknown",
	} {
		if got := SourceClass(media); got != want {
			t.Errorf("SourceClass(%+v) = %q, want %q", media, got, want)
		}
	}
	if FileFrom(context.Background()) != (File{}) ||
		FileFrom(WithFile(context.Background(), File{BlobID: "blob-a"})).BlobID != "blob-a" ||
		FileFrom(WithFile(context.Background(), File{})) != (File{}) {
		t.Fatal("the file does not travel in the context")
	}
}

// failingFixture is a breaker on clock with a store, and a recovery check
// whose answer the test sets.
type failingFixture struct {
	breaker *Breaker
	store   *memoryQuarantineStore
	now     *time.Time
	checks  *[]string
	healthy *bool
}

func newFailingFixture(t *testing.T) failingFixture {
	t.Helper()
	now := time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC)
	store := &memoryQuarantineStore{}
	breaker := New(30 * time.Minute)
	breaker.SetClock(func() time.Time { return now })
	quarantine := NewQuarantine(store)
	if err := quarantine.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	breaker.SetQuarantine(quarantine)
	var mu sync.Mutex
	checks, healthy := []string{}, true
	breaker.SetRecoveryCheck(func(device string) bool {
		mu.Lock()
		defer mu.Unlock()
		checks = append(checks, device)
		return healthy
	})
	return failingFixture{breaker: breaker, store: store, now: &now, checks: &checks, healthy: &healthy}
}

func (fixture failingFixture) stall(blob string) bool {
	return fixture.breaker.Trip(Stall{Source: SourceGeneratedAssets, Device: renderNode, Trigger: TriggerHardwareDecodeError,
		Operation: OperationPreview, File: File{BlobID: blob}})
}

func (fixture failingFixture) decision(blob string) string {
	fixture.breaker.Wait()
	return fixture.breaker.Quarantine().Decision(blob)
}

// TestFilesStalledOnAFailingGPUWaitForAnAdministrator covers the GPU-failing
// mark, without its automatic retry. When three files pause a device, those files were the failing
// GPU's victims: they are kept off it as "GPU was failing" with their
// evidence, not left awaiting review. After the cooldown the device's probes
// pass again and it is recovered, but the files stay on the list until an
// administrator allows them; a file kept on the CPU is never touched.
func TestFilesStalledOnAFailingGPUWaitForAnAdministrator(t *testing.T) {
	fixture := newFailingFixture(t)
	quarantine := fixture.breaker.Quarantine()
	fixture.stall("blob-kept")
	fixture.breaker.Wait()
	if _, err := quarantine.Decide(context.Background(), DecisionKeepCPU,
		[]string{"blob-kept"}, decideIn(fixture.store, DecisionKeepCPU, "blob-kept")); err != nil {
		t.Fatal(err)
	}
	fixture.stall("blob-a")
	if !fixture.stall("blob-b") {
		t.Fatal("the third different file did not pause the device")
	}
	want := map[string]string{"blob-a": DecisionGPUFailing, "blob-b": DecisionGPUFailing, "blob-kept": DecisionKeepCPU}
	for blob, decision := range want {
		if got := fixture.decision(blob); got != decision || fixture.store.row(blob) != quarantine.entry(blob) {
			t.Fatalf("%s = %s in memory (%+v), %+v stored; want %s in both", blob, got, quarantine.entry(blob),
				fixture.store.row(blob), decision)
		}
	}
	if counts := quarantine.Counts(); counts.GPUFailing != 2 || counts.KeptOnCPU != 1 || counts.AwaitingReview != 0 {
		t.Fatalf("counts = %+v", counts)
	}
	if fixture.breaker.DeviceRecovered(renderNode) {
		t.Fatal("a paused device counted as recovered")
	}

	// The cooldown ends and the device's probes pass: it is recovered, and
	// the files still wait for an administrator.
	*fixture.now = fixture.now.Add(31 * time.Minute)
	if fixture.breaker.Open(renderNode) {
		t.Fatal("the device stayed paused after its cooldown")
	}
	fixture.breaker.Wait()
	if len(*fixture.checks) != 1 || (*fixture.checks)[0] != renderNode || !fixture.breaker.DeviceRecovered(renderNode) {
		t.Fatalf("recovery checks = %v, recovered %t", *fixture.checks, fixture.breaker.DeviceRecovered(renderNode))
	}
	for blob, decision := range want {
		if got := fixture.decision(blob); got != decision || !quarantine.Excluded(blob) ||
			fixture.store.row(blob).Decision != decision {
			t.Fatalf("%s = %s after the device recovered; want %s, still off the GPU", blob, got, decision)
		}
	}
	if strings.Contains(strings.Join(fixture.store.order, ","), "decide:allow_gpu") {
		t.Fatalf("something allowed a file on its own: %v", fixture.store.order)
	}

	// An administrator allows blob-a; it stalls again on the healthy device
	// and is back awaiting review.
	if _, err := quarantine.Decide(context.Background(), DecisionAllowGPU, []string{"blob-a"},
		decideIn(fixture.store, DecisionAllowGPU, "blob-a")); err != nil || quarantine.Excluded("blob-a") {
		t.Fatalf("allow = %v, excluded %t", err, quarantine.Excluded("blob-a"))
	}
	fixture.stall("blob-a")
	if fixture.decision("blob-a") != DecisionPending {
		t.Fatalf("an allowed file that stalled again = %s", fixture.decision("blob-a"))
	}
	// The device fails again: it is no longer recovered, and blob-b is
	// marked again with the new failure.
	fixture.stall("blob-b")
	fixture.stall("blob-c")
	if !fixture.breaker.Open(renderNode) || fixture.breaker.DeviceRecovered(renderNode) ||
		fixture.decision("blob-b") != DecisionGPUFailing || fixture.decision("blob-c") != DecisionGPUFailing {
		t.Fatalf("second failure: open %t, recovered %t, blob-b %s, blob-c %s", fixture.breaker.Open(renderNode),
			fixture.breaker.DeviceRecovered(renderNode), fixture.decision("blob-b"), fixture.decision("blob-c"))
	}
}

// TestFilesWaitWhileTheRecoveredGPUFailsItsCheck: a device whose probes fail
// after its cooldown is not recovered, and is checked again after the next
// cooldown; its files stay on the list throughout.
func TestFilesWaitWhileTheRecoveredGPUFailsItsCheck(t *testing.T) {
	fixture := newFailingFixture(t)
	*fixture.healthy = false
	fixture.stall("blob-a")
	fixture.stall("blob-b")
	fixture.stall("blob-c")
	*fixture.now = fixture.now.Add(31 * time.Minute)
	fixture.breaker.Open(renderNode)
	fixture.breaker.Wait()
	if fixture.breaker.DeviceRecovered(renderNode) || fixture.decision("blob-a") != DecisionGPUFailing {
		t.Fatalf("a device that failed its check: recovered %t, blob-a %s", fixture.breaker.DeviceRecovered(renderNode),
			fixture.decision("blob-a"))
	}
	// The check failed without pausing the device itself here; the next
	// pause and cooldown check it again.
	fixture.breaker.Trip(Stall{Source: SourceGeneratedAssets, Device: renderNode, Trigger: TriggerProbeFailed})
	*fixture.healthy = true
	*fixture.now = fixture.now.Add(31 * time.Minute)
	fixture.breaker.Open(renderNode)
	fixture.breaker.Wait()
	if !fixture.breaker.DeviceRecovered(renderNode) || len(*fixture.checks) != 2 ||
		fixture.decision("blob-a") != DecisionGPUFailing {
		t.Fatalf("recovered %t after %d checks, blob-a %s", fixture.breaker.DeviceRecovered(renderNode),
			len(*fixture.checks), fixture.decision("blob-a"))
	}
}

// TestWithoutARecoveryCheckFilesWaitForAnAdministrator: no probe can prove
// the GPU healthy, so nothing is retried automatically.
func TestWithoutARecoveryCheckFilesWaitForAnAdministrator(t *testing.T) {
	now := time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC)
	breaker := New(30 * time.Minute)
	breaker.SetClock(func() time.Time { return now })
	for _, blob := range []string{"blob-a", "blob-b", "blob-c"} {
		breaker.Trip(Stall{Source: SourceGeneratedAssets, Device: renderNode, Trigger: TriggerHardwareDecodeError,
			File: File{BlobID: blob}})
	}
	now = now.Add(31 * time.Minute)
	breaker.Open(renderNode)
	breaker.Wait()
	if got := breaker.Quarantine().Decision("blob-a"); got != DecisionGPUFailing {
		t.Fatalf("blob-a = %s", got)
	}
}

// TestAStaleRecoveryCheckRecoversNothing: a recovery check that started after
// one pause and passed after the device paused again says nothing of the
// device now. The check is bound to its pause; a newer pause discards its
// result, and the check after the next cooldown counts.
func TestAStaleRecoveryCheckRecoversNothing(t *testing.T) {
	fixture := newFailingFixture(t)
	started, answer := make(chan struct{}, 4), make(chan bool)
	fixture.breaker.SetRecoveryCheck(func(string) bool {
		started <- struct{}{}
		return <-answer
	})
	for _, blob := range []string{"blob-a", "blob-b", "blob-c"} {
		fixture.stall(blob)
	}
	*fixture.now = fixture.now.Add(31 * time.Minute)
	fixture.breaker.Open(renderNode) // the cooldown ends; the check starts
	<-started
	for _, blob := range []string{"blob-d", "blob-e", "blob-f"} {
		fixture.stall(blob) // the device fails again while it is checked
	}
	answer <- true // the stale check passes
	fixture.breaker.Wait()
	if fixture.breaker.DeviceRecovered(renderNode) {
		t.Fatal("a stale check recovered the device")
	}
	*fixture.now = fixture.now.Add(31 * time.Minute)
	fixture.breaker.Open(renderNode)
	<-started
	answer <- true
	fixture.breaker.Wait()
	if !fixture.breaker.DeviceRecovered(renderNode) {
		t.Fatal("the current check did not recover the device")
	}
	for _, blob := range []string{"blob-a", "blob-d"} {
		if got := fixture.decision(blob); got != DecisionGPUFailing {
			t.Fatalf("%s = %s; want it still waiting for an administrator", blob, got)
		}
	}
	// After a restart the startup probes, from the same pause count, recover
	// the device; probes from before a pause do not.
	breaker := New(0)
	generation := breaker.Generation("cuda:0")
	breaker.Trip(Stall{Source: SourceGeneratedAssets, Device: "cuda:0", Trigger: TriggerProbeTimeout})
	if breaker.DeviceProbesPassed("cuda:0", generation) || breaker.DeviceRecovered("cuda:0") {
		t.Fatal("probes from before a pause recovered the device")
	}
	if !breaker.DeviceProbesPassed(renderNode, breaker.Generation(renderNode)) || !breaker.DeviceRecovered(renderNode) {
		t.Fatal("startup probes that passed did not recover the device")
	}
}

// TestAPauseMarksOnlyFilesWithinTheWindow is a regression test: a file stall older than the window, never pruned because no
// later file stalled, was marked "GPU was failing" by an unrelated pause.
func TestAPauseMarksOnlyFilesWithinTheWindow(t *testing.T) {
	fixture := newFailingFixture(t)
	fixture.stall("blob-old")
	*fixture.now = fixture.now.Add(DeviceFileWindow - time.Minute)
	fixture.stall("blob-recent")
	*fixture.now = fixture.now.Add(2 * time.Minute)
	fixture.breaker.Trip(Stall{Source: SourceGeneratedAssets, Device: renderNode, Trigger: TriggerProbeTimeout})
	if got := fixture.decision("blob-old"); got != DecisionPending {
		t.Fatalf("a stall from before the window = %s; want it left awaiting review", got)
	}
	if got := fixture.decision("blob-recent"); got != DecisionGPUFailing {
		t.Fatalf("a stall within the window = %s", got)
	}
}

// TestKeepOnCPUStaysThroughAStallDuringItsSave is a regression test: a stall, or a failing GPU's mark, that lands while "Keep on CPU"
// is being saved left the mirror pending (or gpu_failing) while the store,
// which keeps a kept file through later stalls and marks, said keep_cpu.
func TestKeepOnCPUStaysThroughAStallDuringItsSave(t *testing.T) {
	for _, during := range []string{"a stall", "a failing GPU's mark"} {
		t.Run(during, func(t *testing.T) {
			store := &memoryQuarantineStore{}
			quarantine := NewQuarantine(store)
			breaker := New(0)
			breaker.SetQuarantine(quarantine)
			stall := func(blob string) {
				breaker.Trip(Stall{Source: SourceGeneratedAssets, Device: renderNode, Trigger: TriggerHardwareDecodeError,
					File: File{BlobID: blob}})
			}
			stall("blob-8k")
			quarantine.Wait()
			saving, release := make(chan struct{}), make(chan struct{})
			decided := make(chan error, 1)
			go func() {
				_, err := quarantine.Decide(context.Background(), DecisionKeepCPU, []string{"blob-8k"},
					func(ctx context.Context, revision int64) (Decided, error) {
						close(saving)
						<-release
						return store.decide([]string{"blob-8k"}, DecisionKeepCPU, revision), nil
					})
				decided <- err
			}()
			<-saving
			stalled := make(chan struct{})
			go func() {
				// The pause's mark waits for blob-8k's lock, which the
				// decision holds; the stall itself joins the dirty record.
				defer close(stalled)
				if during == "a failing GPU's mark" {
					stall("blob-b")
					stall("blob-c")
					stall("blob-8k") // the third file pauses the device and marks blob-8k
				} else {
					stall("blob-8k")
				}
			}()
			if during == "a failing GPU's mark" {
				awaitLockWaiter(t, quarantine, "blob-8k")
			} else {
				<-stalled
			}
			close(release)
			if err := <-decided; err != nil {
				t.Fatal(err)
			}
			<-stalled
			breaker.Wait()
			if got := quarantine.Decision("blob-8k"); got != DecisionKeepCPU ||
				store.stored["blob-8k"].Decision != DecisionKeepCPU {
				t.Fatalf("memory %s, store %+v; want keep_cpu in both", got, store.stored["blob-8k"])
			}
		})
	}
}

// writes are the stall writes the store saved, as blob:count.
func (store *memoryQuarantineStore) writes() []string {
	store.mu.Lock()
	defer store.mu.Unlock()
	var writes []string
	for _, stall := range store.stalls {
		writes = append(writes, fmt.Sprintf("%s:%d", stall.BlobID, max(stall.Count, 1)))
	}
	return writes
}

func (store *memoryQuarantineStore) tries(blob string) int {
	store.mu.Lock()
	defer store.mu.Unlock()
	return store.attempts[blob]
}

// fastQuarantine is a list on store with short bounds, and its breaker.
func fastQuarantine(store *memoryQuarantineStore) (*Quarantine, *Breaker) {
	quarantine := NewQuarantine(store)
	quarantine.stallTimeout, quarantine.decisionTimeout = 200*time.Millisecond, time.Second
	quarantine.retryBackoff, quarantine.maxRetryBackoff = 5*time.Millisecond, 20*time.Millisecond
	if err := quarantine.Load(context.Background()); err != nil {
		panic(err) // a fixture's store loads; a test of a failing load builds its own
	}
	breaker := New(0)
	breaker.SetQuarantine(quarantine)
	return quarantine, breaker
}

// stallAlone stalls blob on a device of its own, so no device sees three
// files.
func stallAlone(breaker *Breaker, blob string) {
	breaker.Trip(Stall{Source: SourceGeneratedAssets, Device: "cuda:" + blob, Trigger: TriggerHardwareDecodeError,
		Operation: OperationPreview, File: File{BlobID: blob}})
}

func stallOn(breaker *Breaker, blob string) {
	breaker.Trip(Stall{Source: SourceGeneratedAssets, Device: renderNode, Trigger: TriggerHardwareDecodeError,
		Operation: OperationPreview, File: File{BlobID: blob}})
}

// TestStallsTheStoreRefusedCoalesceIntoOneWrite: a file's stalls that could
// not be written stay one dirty record counting them all, and are saved in
// one write when the store is back.
func TestStallsTheStoreRefusedCoalesceIntoOneWrite(t *testing.T) {
	store := &memoryQuarantineStore{failStalls: map[string]int{"blob-a": 3}}
	quarantine, breaker := fastQuarantine(store)
	quarantine.retryBackoff = time.Hour // only the stalls themselves write
	for range 3 {
		stallAlone(breaker, "blob-a")
	}
	if files, _ := quarantine.dirtyCount(); files != 1 {
		t.Fatalf("%d dirty files; want blob-a's one record", files)
	}
	stallAlone(breaker, "blob-a") // the store is back: one write for all four
	if got := strings.Join(store.writes(), ","); got != "blob-a:4" {
		t.Fatalf("writes = %s; want one write counting every stall", got)
	}
	if files, _ := quarantine.dirtyCount(); files != 0 {
		t.Fatal("blob-a stayed dirty after its write")
	}
}

// TestAStallWriteIsBoundedAndNeverBlocksOtherFiles: a stall whose write
// hangs gives up at its deadline and stays dirty, and while it hangs other
// files' stalls and decisions go on.
func TestAStallWriteIsBoundedAndNeverBlocksOtherFiles(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	store := &memoryQuarantineStore{blocked: map[string]chan struct{}{"blob-slow": release},
		stored: map[string]QuarantineEntry{"blob-z": {Decision: DecisionPending, Revision: 1}}}
	quarantine, breaker := fastQuarantine(store)
	quarantine.retryBackoff = time.Hour
	if err := quarantine.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	slow := make(chan struct{})
	go func() {
		stallAlone(breaker, "blob-slow")
		close(slow)
	}()
	stallAlone(breaker, "blob-other")
	if changed, err := quarantine.Decide(context.Background(), DecisionAllowGPU, []string{"blob-z"},
		decideIn(store, DecisionAllowGPU, "blob-z")); err != nil || len(changed) != 1 {
		t.Fatalf("a decision on another file = %v, %v", changed, err)
	}
	select {
	case <-slow:
	case <-time.After(5 * time.Second):
		t.Fatal("a hanging stall write was not bounded")
	}
	if !quarantine.Excluded("blob-slow") || strings.Join(store.writes(), ",") != "blob-other:1" {
		t.Fatalf("excluded %t, writes %v", quarantine.Excluded("blob-slow"), store.writes())
	}
	if files, _ := quarantine.dirtyCount(); files != 1 {
		t.Fatalf("%d dirty files; want the slow one", files)
	}
}

// TestADecisionCannotHoldAFileLongerThanItsDeadline: a decision's save is
// bounded, and the file's next change goes on after it.
func TestADecisionCannotHoldAFileLongerThanItsDeadline(t *testing.T) {
	store := &memoryQuarantineStore{}
	quarantine, breaker := fastQuarantine(store)
	quarantine.decisionTimeout = 100 * time.Millisecond
	started := time.Now()
	_, err := quarantine.Decide(context.Background(), DecisionKeepCPU, []string{"blob-a"},
		func(ctx context.Context, _ int64) (Decided, error) {
			<-ctx.Done()
			return Decided{}, ctx.Err()
		})
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(started) > 5*time.Second {
		t.Fatalf("a hanging save = %v after %s", err, time.Since(started))
	}
	stallOn(breaker, "blob-a")
	if got := strings.Join(store.writes(), ","); got != "blob-a:1" {
		t.Fatalf("the file's next stall was not written: %s", got)
	}
}

// TestADecisionWritesItsFilesStallsFirst: a decision writes its file's
// unwritten stalls just before itself; a stall after it is written after it.
func TestADecisionWritesItsFilesStallsFirst(t *testing.T) {
	store := &memoryQuarantineStore{failStalls: map[string]int{"blob-b": 1}}
	quarantine, breaker := fastQuarantine(store)
	quarantine.retryBackoff = time.Hour
	stallOn(breaker, "blob-b") // its write fails: dirty
	if _, err := quarantine.Decide(context.Background(), DecisionKeepCPU, []string{"blob-b"},
		decideIn(store, DecisionKeepCPU, "blob-b")); err != nil {
		t.Fatal(err)
	}
	stallOn(breaker, "blob-b")
	if got := strings.Join(store.order, ","); got != "stall:blob-b,decide:keep_cpu,stall:blob-b" {
		t.Fatalf("store order = %s", got)
	}
	if quarantine.Decision("blob-b") != DecisionKeepCPU || store.stored["blob-b"].Decision != DecisionKeepCPU {
		t.Fatalf("blob-b = %s in memory, %+v stored", quarantine.Decision("blob-b"), store.stored["blob-b"])
	}
}

// TestAFailedReStallThenAllowGPUAgain is a regression test: a file the store has as allow_gpu re-stalls and the stall's
// write fails once, so memory says pending. "Allow GPU again" used to be
// overtaken by the stall's retry: it changed nothing and the retry then
// saved pending. The decision now writes the stall first, under the file's
// lock, then decides: allow_gpu in memory and in the store, and nothing left
// to retry. The round 3 flood (more stalls than the old queue held) changes
// nothing.
func TestAFailedReStallThenAllowGPUAgain(t *testing.T) {
	store := &memoryQuarantineStore{failStalls: map[string]int{"blob-8k": 1},
		stored: map[string]QuarantineEntry{"blob-8k": {Decision: DecisionAllowGPU, Revision: 1, Device: renderNode}}}
	quarantine, breaker := fastQuarantine(store)
	quarantine.retryBackoff = time.Hour // the retrier must not be what saves it
	if err := quarantine.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	for index := range 5000 {
		stallAlone(breaker, fmt.Sprintf("blob-%d", index))
	}
	breaker.Trip(Stall{Source: SourceGeneratedAssets, Device: "cuda:re-stall", Trigger: TriggerHardwareDecodeError,
		File: File{BlobID: "blob-8k"}})
	// The mirror's decision is what the store holds; the unwritten stall
	// keeps the file excluded meanwhile.
	if !quarantine.Excluded("blob-8k") || quarantine.Decision("blob-8k") != DecisionAllowGPU ||
		store.stored["blob-8k"].Decision != DecisionAllowGPU {
		t.Fatalf("after the failed re-stall: excluded %t, memory %s, store %+v", quarantine.Excluded("blob-8k"),
			quarantine.Decision("blob-8k"), store.stored["blob-8k"])
	}
	changed, err := quarantine.Decide(context.Background(), DecisionAllowGPU, []string{"blob-8k"},
		decideIn(store, DecisionAllowGPU, "blob-8k"))
	if err != nil || len(changed) != 1 || changed[0] != "blob-8k" {
		t.Fatalf("allow GPU again changed %v, %v; want the re-stalled file", changed, err)
	}
	if quarantine.Decision("blob-8k") != DecisionAllowGPU || store.stored["blob-8k"].Decision != DecisionAllowGPU {
		t.Fatalf("memory %s, store %+v; want allow_gpu in both", quarantine.Decision("blob-8k"), store.stored["blob-8k"])
	}
	if files, _ := quarantine.dirtyCount(); files != 0 {
		t.Fatal("the re-stall is still waiting to be written; a retry would reopen the file")
	}
	if got := len(store.writes()); got != 5001 {
		t.Fatalf("%d stall writes; want every stall written", got)
	}

	// A re-stall left dirty is written by the shutdown drain, so a restart
	// keeps it pending.
	store.mu.Lock()
	store.failStalls = map[string]int{"blob-8k": 1}
	store.mu.Unlock()
	breaker.Trip(Stall{Source: SourceGeneratedAssets, Device: "cuda:re-stall-2", Trigger: TriggerHardwareDecodeError,
		File: File{BlobID: "blob-8k"}})
	breaker.Shutdown()
	restarted := NewQuarantine(store)
	if err := restarted.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := restarted.Decision("blob-8k"); got != DecisionPending {
		t.Fatalf("after the drain and a restart blob-8k = %s; want the re-stall kept", got)
	}
}

// TestAPermanentRefusalOfOneFileNeverHoldsTheOthers: the store refuses one
// file's stalls for good. It is logged once, kept dirty and not retried, and
// every other file's stalls are written meanwhile; the shutdown drain tries
// it once more and ends.
func TestAPermanentRefusalOfOneFileNeverHoldsTheOthers(t *testing.T) {
	store := &memoryQuarantineStore{permanent: map[string]bool{"blob-bad": true}}
	quarantine, breaker := fastQuarantine(store)
	stallAlone(breaker, "blob-bad")
	for index := range 20 {
		stallAlone(breaker, fmt.Sprintf("blob-%d", index))
	}
	time.Sleep(100 * time.Millisecond) // many backoff periods
	if tries := store.tries("blob-bad"); tries != 1 {
		t.Fatalf("the refused file was tried %d times; want once", tries)
	}
	if got := len(store.writes()); got != 20 {
		t.Fatalf("%d other files written; want all 20", got)
	}
	if files, permanent := quarantine.dirtyCount(); files != 1 || permanent != 1 {
		t.Fatalf("dirty = %d (%d permanent)", files, permanent)
	}
	quarantine.Wait() // returns: a refused file is not waited for
	breaker.Shutdown()
	if tries := store.tries("blob-bad"); tries != 2 {
		t.Fatalf("the shutdown drain tried the refused file %d times in all; want once more", tries)
	}
	if !quarantine.Excluded("blob-bad") {
		t.Fatal("the refused file went back to the GPU")
	}
}

// TestAFailedStallWriteIsSavedAgain: a stall the store refuses for now is
// saved by the retrier, with backoff, counted once.
func TestAFailedStallWriteIsSavedAgain(t *testing.T) {
	store := &memoryQuarantineStore{failStalls: map[string]int{"blob-a": 2}}
	quarantine, breaker := fastQuarantine(store)
	stallOn(breaker, "blob-a")
	quarantine.Wait()
	if got := strings.Join(store.writes(), ","); got != "blob-a:1" || store.stored["blob-a"].Decision != DecisionPending {
		t.Fatalf("writes = %s, stored %+v", got, store.stored["blob-a"])
	}
	if tries := store.tries("blob-a"); tries != 3 {
		t.Fatalf("tries = %d; want the stall and two retries", tries)
	}
}

// TestADecisionWhoseStallsCannotBeSavedIsRefused: a decision is not made
// over a row missing its stalls; the stall stays dirty and is saved later.
func TestADecisionWhoseStallsCannotBeSavedIsRefused(t *testing.T) {
	store := &memoryQuarantineStore{failStalls: map[string]int{"blob-b": 2}}
	quarantine, breaker := fastQuarantine(store)
	quarantine.retryBackoff = 50 * time.Millisecond
	stallOn(breaker, "blob-b")
	if _, err := quarantine.Decide(context.Background(), DecisionAllowGPU, []string{"blob-b"},
		decideIn(store, DecisionAllowGPU, "blob-b")); err == nil {
		t.Fatal("a decision over an unsaved stall was made")
	}
	quarantine.Wait()
	if quarantine.Decision("blob-b") != DecisionPending || store.stored["blob-b"].Decision != DecisionPending {
		t.Fatalf("blob-b = %s in memory, %+v stored; want its stall saved and the decision not made",
			quarantine.Decision("blob-b"), store.stored["blob-b"])
	}
}

// TestShutdownEndsWhileTheStoreRefuses: the shutdown drain keeps trying a
// dirty file the store refuses for now until its budget is spent, and ends.
func TestShutdownEndsWhileTheStoreRefuses(t *testing.T) {
	store := &memoryQuarantineStore{failAll: true}
	quarantine, breaker := fastQuarantine(store)
	quarantine.retryBackoff, quarantine.shutdownBudget = time.Hour, 300*time.Millisecond
	stallOn(breaker, "blob-a")
	done := make(chan struct{})
	go func() {
		breaker.Shutdown()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown waited on a store that refuses")
	}
	if tries := store.tries("blob-a"); tries < 3 {
		t.Fatalf("the drain tried the refused file %d times in all; want it retried within its budget", tries)
	}
	if !quarantine.Excluded("blob-a") {
		t.Fatal("the file went back to the GPU")
	}
}

// TestAStallOfARemovedFileIsDropped: a stall the store can never save (its
// file was removed) is dropped, not kept dirty or retried.
func TestAStallOfARemovedFileIsDropped(t *testing.T) {
	store := &memoryQuarantineStore{gone: map[string]bool{"blob-gone": true}}
	quarantine, breaker := fastQuarantine(store)
	stallOn(breaker, "blob-gone")
	if files, _ := quarantine.dirtyCount(); files != 0 {
		t.Fatal("a removed file's stall was kept to retry")
	}
	if got := quarantine.Decision("blob-gone"); got != "" || quarantine.Counts().Files != 0 {
		t.Fatalf("the mirror kept a removed file: %q, %+v", got, quarantine.Counts())
	}
	quarantine.Wait()
	if tries := store.tries("blob-gone"); tries != 1 {
		t.Fatalf("tries = %d", tries)
	}
}

// TestFileLocksAreReleased: the per-file locks are kept only while held, so
// memory is bounded by the files being changed.
func TestFileLocksAreReleased(t *testing.T) {
	quarantine, breaker := fastQuarantine(&memoryQuarantineStore{})
	for index := range 100 {
		stallAlone(breaker, fmt.Sprintf("blob-%d", index))
	}
	for index := range quarantine.files.shards {
		shard := &quarantine.files.shards[index]
		shard.mu.Lock()
		held := len(shard.locks)
		shard.mu.Unlock()
		if held != 0 {
			t.Fatalf("shard %d keeps %d locks", index, held)
		}
	}
}

// TestAStallDuringABulkAllowLeavesMemoryAsTheStoreHasIt is a regression test:
// "Allow GPU again" on A and B writes A's waiting
// stalls, then B's; while B's are written, A stalls again and joins A's dirty
// record. The decision, at a later revision, allows both; A's stall, older
// than it, is written after and only counts. The store keeps allow_gpu; the
// mirror said pending. Every write now returns its row, and the mirror is
// that row, so memory and the store agree.
func TestAStallDuringABulkAllowLeavesMemoryAsTheStoreHasIt(t *testing.T) {
	store := &memoryQuarantineStore{failStalls: map[string]int{"blob-b": 1}, stored: map[string]QuarantineEntry{
		"blob-a": {Decision: DecisionPending, Revision: 1, Device: renderNode},
		"blob-b": {Decision: DecisionPending, Revision: 2, Device: renderNode},
	}}
	quarantine, breaker := fastQuarantine(store)
	quarantine.retryBackoff = time.Hour // B's stall waits for the decision's flush
	if err := quarantine.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	stallAlone(breaker, "blob-b") // its write fails: B is dirty
	if files, _ := quarantine.dirtyCount(); files != 1 {
		t.Fatal("B's stall was not left to write")
	}
	var once sync.Once
	store.mu.Lock()
	store.writing = func(blob string) {
		if blob == "blob-b" {
			// A stalls while the decision, holding A's lock, flushes B.
			once.Do(func() { stallAlone(breaker, "blob-a") })
		}
	}
	store.mu.Unlock()
	changed, err := quarantine.Decide(context.Background(), DecisionAllowGPU, []string{"blob-a", "blob-b"},
		decideIn(store, DecisionAllowGPU, "blob-a", "blob-b"))
	if err != nil || len(changed) != 2 {
		t.Fatalf("allow = %v, %v", changed, err)
	}
	quarantine.Wait()
	if got := strings.Join(store.writes(), ","); got != "blob-b:1,blob-a:1" {
		t.Fatalf("stall writes = %s; want B's flush, then A's stall after the decision", got)
	}
	for _, blob := range []string{"blob-a", "blob-b"} {
		if memory, stored := quarantine.entry(blob), store.row(blob); memory != stored {
			t.Fatalf("%s is %+v in memory, %+v in the store; want the store's row", blob, memory, stored)
		}
		if quarantine.Excluded(blob) != excludedDecision(store.row(blob).Decision) {
			t.Fatalf("%s excluded %t with %s stored", blob, quarantine.Excluded(blob), store.row(blob).Decision)
		}
	}
	if store.row("blob-a").Decision != DecisionAllowGPU {
		t.Fatalf("A = %+v; want the decision, newer than A's stall, to stand", store.row("blob-a"))
	}
}

// TestARacingAllowNeverLetsTheGPUTakeTheFileEarly is a regression test: a stall arrives while "Allow GPU again" holds the file's
// lock. The file was excluded at once, then the decision wrote allow_gpu to
// the mirror, and until the waiting stall was written the GPU could take it.
// The file's outstanding stalls now keep it excluded whatever its decision,
// until their own write completes.
func TestARacingAllowNeverLetsTheGPUTakeTheFileEarly(t *testing.T) {
	writeHeld := make(chan struct{})
	store := &memoryQuarantineStore{stored: map[string]QuarantineEntry{"blob-8k": {Decision: DecisionPending, Revision: 1}},
		blocked: map[string]chan struct{}{}}
	quarantine, breaker := fastQuarantine(store)
	quarantine.retryBackoff = 5 * time.Millisecond
	quarantine.stallTimeout = 5 * time.Second
	if err := quarantine.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	saving, release := make(chan struct{}), make(chan struct{})
	decided := make(chan []string, 1)
	go func() {
		changed, err := quarantine.Decide(context.Background(), DecisionAllowGPU, []string{"blob-8k"},
			func(_ context.Context, revision int64) (Decided, error) {
				close(saving)
				<-release
				return store.decide([]string{"blob-8k"}, DecisionAllowGPU, revision), nil
			})
		if err != nil {
			t.Error(err)
		}
		decided <- changed
	}()
	<-saving
	// The stall's write will hang once it runs.
	store.mu.Lock()
	store.blocked["blob-8k"] = writeHeld
	store.mu.Unlock()
	stallAlone(breaker, "blob-8k")
	if !quarantine.Excluded("blob-8k") {
		t.Fatal("the stall did not exclude the file at once")
	}
	close(release)
	if changed := <-decided; len(changed) != 1 || quarantine.Decision("blob-8k") != DecisionAllowGPU {
		t.Fatalf("the decision changed %v, mirror %s", changed, quarantine.Decision("blob-8k"))
	}
	// allow_gpu is saved and the stall's write hangs: still excluded.
	for deadline := time.Now().Add(200 * time.Millisecond); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if !quarantine.Excluded("blob-8k") {
			t.Fatal("the GPU could take the file back while its stall was being written")
		}
	}
	close(writeHeld)
	quarantine.Wait()
	if !quarantine.Excluded("blob-8k") || quarantine.Decision("blob-8k") != DecisionPending ||
		store.stored["blob-8k"].Decision != DecisionPending {
		t.Fatalf("after the stall was written: excluded %t, mirror %s, store %+v", quarantine.Excluded("blob-8k"),
			quarantine.Decision("blob-8k"), store.stored["blob-8k"])
	}
}

// TestLockWaitsHonourTheirDeadline checks that a
// decision waiting for a busy file waits within its own budget, started
// before the wait, and a canceled one stops waiting; the stalls that come
// while the file is busy join its dirty record instead of each holding a
// goroutine, and are written in one write after.
func TestLockWaitsHonourTheirDeadline(t *testing.T) {
	store := &memoryQuarantineStore{stored: map[string]QuarantineEntry{"blob-a": {Decision: DecisionPending, Revision: 1}}}
	quarantine, breaker := fastQuarantine(store)
	quarantine.decisionTimeout = 100 * time.Millisecond
	quarantine.retryBackoff = 5 * time.Millisecond
	if err := quarantine.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	unlock, err := quarantine.files.lock(context.Background(), "blob-a")
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	_, err = quarantine.Decide(context.Background(), DecisionKeepCPU, []string{"blob-a"},
		decideIn(store, DecisionKeepCPU, "blob-a"))
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(started) > 2*time.Second {
		t.Fatalf("a decision waiting on a busy file = %v after %s", err, time.Since(started))
	}
	cancelled, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()
	quarantine.decisionTimeout = time.Hour
	if _, err := quarantine.Decide(cancelled, DecisionKeepCPU, []string{"blob-a"},
		decideIn(store, DecisionKeepCPU, "blob-a")); !errors.Is(err, context.Canceled) {
		t.Fatalf("a canceled decision = %v", err)
	}
	done := make(chan struct{})
	go func() {
		for range 100 {
			stallAlone(breaker, "blob-a")
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("stalls waited for the busy file")
	}
	unlock()
	quarantine.Wait()
	if got := strings.Join(store.writes(), ","); got != "blob-a:100" {
		t.Fatalf("writes = %s; want the hundred stalls in one write", got)
	}
	if quarantine.outstanding["blob-a"] != 0 || !quarantine.Excluded("blob-a") {
		t.Fatalf("outstanding %d, excluded %t", quarantine.outstanding["blob-a"], quarantine.Excluded("blob-a"))
	}
}

// TestShutdownStopsTheRetrierBetweenFiles is a regression test: shutdown waited for the retrier's whole due batch. The retrier
// now stops between files, and its end counts within the shutdown budget.
func TestShutdownStopsTheRetrierBetweenFiles(t *testing.T) {
	store := &memoryQuarantineStore{failAll: true}
	quarantine, breaker := fastQuarantine(store)
	quarantine.retryBackoff, quarantine.maxRetryBackoff = time.Millisecond, time.Millisecond
	quarantine.shutdownBudget = 500 * time.Millisecond
	for index := range 300 {
		stallAlone(breaker, fmt.Sprintf("blob-%03d", index))
	}
	// Every retry now takes 20 ms: the due batch alone would take 6 s.
	store.mu.Lock()
	store.writing = func(string) { time.Sleep(20 * time.Millisecond) }
	store.mu.Unlock()
	time.Sleep(50 * time.Millisecond) // the retrier is inside its batch
	started := time.Now()
	breaker.Shutdown()
	if took := time.Since(started); took > 2*time.Second {
		t.Fatalf("shutdown took %s; want it within its budget", took)
	}
	// Shutdown gives up on a retrier that outlives the budget; this one must
	// already have stopped, between two files, not be still in its batch.
	stopped := make(chan struct{})
	go func() {
		quarantine.retrier.Wait()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("the retrier was still writing after shutdown; want it stopped between files")
	}
}

// TestAFileRemovedAfterAFailedWriteIsCleared is a regression test: a file whose stall write failed and that was then removed stayed
// quarantined in memory. Every "gone" answer clears its dirty record and its
// mirror entry: the retrier's, and a decision's flush. "listed" is a file
// already on the list (its mirror entry loaded) that stalls again.
func TestAFileRemovedAfterAFailedWriteIsCleared(t *testing.T) {
	for _, path := range []string{"retry", "flush", "listed"} {
		t.Run(path, func(t *testing.T) {
			store := &memoryQuarantineStore{failStalls: map[string]int{"blob-gone": 1}}
			quarantine, breaker := fastQuarantine(store)
			quarantine.retryBackoff = time.Hour
			if path != "flush" {
				quarantine.retryBackoff = 5 * time.Millisecond
			}
			if path == "listed" {
				store.stored = map[string]QuarantineEntry{"blob-gone": {Decision: DecisionPending, Revision: 1}}
				if err := quarantine.Load(context.Background()); err != nil || quarantine.Decision("blob-gone") != DecisionPending {
					t.Fatalf("load = %v, decision %q", err, quarantine.Decision("blob-gone"))
				}
			}
			stallAlone(breaker, "blob-gone") // the write fails: dirty, excluded
			if files, _ := quarantine.dirtyCount(); files != 1 || !quarantine.Excluded("blob-gone") {
				t.Fatal("the failed write did not leave the file dirty and excluded")
			}
			store.mu.Lock()
			store.gone = map[string]bool{"blob-gone": true} // then the file is removed
			store.mu.Unlock()
			if path == "flush" {
				if _, err := quarantine.Decide(context.Background(), DecisionKeepCPU, []string{"blob-gone"},
					decideIn(store, DecisionKeepCPU, "blob-gone")); err != nil {
					t.Fatal(err)
				}
			}
			quarantine.Wait()
			if files, _ := quarantine.dirtyCount(); files != 0 || quarantine.Excluded("blob-gone") ||
				quarantine.Decision("blob-gone") != "" || quarantine.Counts().Files != 0 {
				t.Fatalf("dirty %d, excluded %t, decision %q", files, quarantine.Excluded("blob-gone"),
					quarantine.Decision("blob-gone"))
			}
		})
	}
}

// lockedBuffer is a log sink several goroutines write to.
type lockedBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (buffer *lockedBuffer) Write(p []byte) (int, error) {
	buffer.mu.Lock()
	defer buffer.mu.Unlock()
	return buffer.buf.Write(p)
}

func (buffer *lockedBuffer) String() string {
	buffer.mu.Lock()
	defer buffer.mu.Unlock()
	return buffer.buf.String()
}

// captureLog sends the default logger to a buffer for the test.
func captureLog(t *testing.T) *lockedBuffer {
	t.Helper()
	buffer := &lockedBuffer{}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(buffer, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return buffer
}

// TestAListThatHasNotLoadedKeepsEveryFileOffTheGPU is a regression test: a failed startup load left the mirror empty, and every quarantined file
// went back to the GPU while the admin list still showed it. Until a load
// succeeds every file is kept off the GPU (fail closed, the process still
// starts), the state is reported, and the load is retried in the background;
// once it succeeds only the listed files are kept off.
func TestAListThatHasNotLoadedKeepsEveryFileOffTheGPU(t *testing.T) {
	logs := captureLog(t)
	store := &memoryQuarantineStore{loadErr: errors.New("database unavailable"),
		stored: map[string]QuarantineEntry{"blob-listed": {Decision: DecisionPending, Revision: 5}}}
	quarantine := NewQuarantine(store)
	quarantine.loadBackoff, quarantine.maxLoadBackoff = 5*time.Millisecond, 20*time.Millisecond
	breaker := New(0)
	breaker.SetQuarantine(quarantine)
	if err := quarantine.Start(context.Background()); err == nil {
		t.Fatal("the failed load was not reported")
	}
	for _, blob := range []string{"blob-listed", "blob-any"} {
		if !breaker.FileExcluded(blob) {
			t.Fatalf("%s may use the GPU before the list loaded", blob)
		}
	}
	if breaker.FileExcluded("") {
		t.Fatal("a run no file explains (a probe) was refused")
	}
	if !quarantine.Counts().NotLoaded || quarantine.Loaded() ||
		!strings.Contains(breaker.Status(), "has not loaded yet") {
		t.Fatalf("counts %+v, status %q", quarantine.Counts(), breaker.Status())
	}
	time.Sleep(40 * time.Millisecond) // several retries fail meanwhile
	if !strings.Contains(logs.String(), "level=ERROR") || !strings.Contains(logs.String(), "still could not be loaded") {
		t.Fatalf("the failed retries were not logged loudly:\n%s", logs)
	}
	store.mu.Lock()
	store.loadErr = nil
	store.mu.Unlock()
	for deadline := time.Now().Add(5 * time.Second); !quarantine.Loaded(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the list never loaded once the store answered")
		}
	}
	if breaker.FileExcluded("blob-any") || !breaker.FileExcluded("blob-listed") || quarantine.Counts().NotLoaded ||
		quarantine.Counts().AwaitingReview != 1 {
		t.Fatalf("after the load: any %t, listed %t, counts %+v", breaker.FileExcluded("blob-any"),
			breaker.FileExcluded("blob-listed"), quarantine.Counts())
	}
	breaker.Shutdown()

	// A list that never loads still shuts down at once, its retries ended.
	never := NewQuarantine(&memoryQuarantineStore{loadErr: errors.New("database unavailable")})
	never.loadBackoff = time.Hour
	_ = never.Start(context.Background())
	done := make(chan struct{})
	go func() {
		never.Shutdown()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown waited for the load's retries")
	}
}

// TestShutdownDrainsTheFilesAStuckWriterDoesNotHold is a regression test: when the retrier did not stop within the budget, the
// drain was skipped and every other dirty file's stalls were lost. The drain
// now runs after a share of the budget whatever the retrier does, writes
// every file whose lock is free, retries a write that fails for now until it
// lands, and logs the file it could not write with its blob ID.
func TestShutdownDrainsTheFilesAStuckWriterDoesNotHold(t *testing.T) {
	logs := captureLog(t)
	var armed atomic.Bool
	stuck, entered := make(chan struct{}), make(chan struct{}, 1)
	defer close(stuck)
	store := &memoryQuarantineStore{failStalls: map[string]int{"blob-1": 1 << 20, "blob-2": 1 << 20,
		"blob-3": 1 << 20, "blob-stuck": 1}}
	store.writing = func(blob string) {
		if blob == "blob-stuck" && armed.Load() {
			select {
			case entered <- struct{}{}:
			default:
			}
			<-stuck // a write that ignores its deadline, holding the file's lock
		}
	}
	quarantine, breaker := fastQuarantine(store)
	quarantine.shutdownBudget = 2 * time.Second
	for _, blob := range []string{"blob-1", "blob-2", "blob-3", "blob-stuck"} {
		stallAlone(breaker, blob) // every first write fails: dirty
	}
	armed.Store(true)
	select {
	case <-entered: // the retrier is stuck in blob-stuck's write
	case <-time.After(5 * time.Second):
		t.Fatal("the retrier never reached the stuck file")
	}
	store.mu.Lock()
	store.failStalls = map[string]int{"blob-1": 2} // blob-1 fails twice more in the drain
	store.mu.Unlock()
	started := time.Now()
	breaker.Shutdown()
	if took := time.Since(started); took > 4*time.Second {
		t.Fatalf("shutdown took %s with a stuck writer", took)
	}
	written := strings.Join(store.writes(), ",")
	for _, blob := range []string{"blob-1", "blob-2", "blob-3"} {
		if !strings.Contains(written, blob+":") {
			t.Fatalf("%s was not written by the drain: %s", blob, written)
		}
	}
	var unsaved []string
	for _, line := range strings.Split(logs.String(), "\n") {
		if strings.Contains(line, "could not be saved before shutdown") {
			unsaved = append(unsaved, line)
		}
	}
	if len(unsaved) != 1 || !strings.Contains(unsaved[0], "blob_id=blob-stuck") || !strings.Contains(unsaved[0], "level=ERROR") {
		t.Fatalf("unsaved files logged = %q; want the stuck file alone, by its blob", unsaved)
	}
}

// TestAStallDuringTheFailingGPUMarkKeepsTheLabel is a regression test: the
// mark took its revision before flushing its files, so a stall that joined a
// file's dirty record during the flush was newer than the mark and its write
// made the file pending, erasing "GPU was failing". The mark's revision is
// now taken after the flush, as a decision's is.
func TestAStallDuringTheFailingGPUMarkKeepsTheLabel(t *testing.T) {
	store := &memoryQuarantineStore{failStalls: map[string]int{"blob-b": 1}}
	quarantine, breaker := fastQuarantine(store)
	quarantine.retryBackoff = time.Hour // blob-b waits for the mark's flush
	var once sync.Once
	store.writing = func(blob string) {
		if blob == "blob-b" && store.tries("blob-b") == 2 {
			// blob-a stalls again, on another GPU, while the mark flushes
			// blob-b and holds blob-a's lock.
			once.Do(func() { stallAlone(breaker, "blob-a") })
		}
	}
	stallOn(breaker, "blob-a")
	stallOn(breaker, "blob-b") // its write fails: dirty
	if !breaker.Trip(Stall{Source: SourceGeneratedAssets, Device: renderNode, Trigger: TriggerHardwareDecodeError,
		Operation: OperationPreview, File: File{BlobID: "blob-c"}}) {
		t.Fatal("the third file did not pause the device")
	}
	quarantine.Wait()
	if got := strings.Join(store.writes(), ","); !strings.HasSuffix(got, "blob-a:1") || strings.Count(got, "blob-a") != 2 {
		t.Fatalf("stall writes = %s; want blob-a's second stall written after the mark", got)
	}
	for _, blob := range []string{"blob-a", "blob-b", "blob-c"} {
		if memory, stored := quarantine.entry(blob), store.row(blob); stored.Decision != DecisionGPUFailing || memory != stored {
			t.Fatalf("%s is %+v in memory, %+v stored; want gpu_failing in both", blob, memory, stored)
		}
	}
}

func TestRemotePlaybackStallPausesOnlyTheRemoteDevice(t *testing.T) {
	for _, trigger := range []string{TriggerPlaybackFirstOutput, TriggerPlaybackMidStream, TriggerHardwareDecodeError} {
		t.Run(trigger, func(t *testing.T) {
			breaker := New(time.Minute)
			local := DeviceKey("vaapi", renderNode)
			remote := DeviceKey("vaapi", "remote:gpu1:"+renderNode)
			otherWorker := DeviceKey("vaapi", "remote:gpu2:"+renderNode)
			paused := breaker.Trip(Stall{Source: SourcePlayback, Device: remote, Trigger: trigger,
				Operation: OperationPlaybackTranscode, Media: heavyVR, File: File{BlobID: "blob-8k"}})
			if !paused || !breaker.Open(remote) {
				t.Errorf("remote stall did not pause %s", remote)
			}
			if breaker.Open(local) || breaker.Open(otherWorker) || breaker.FileExcluded("blob-8k") {
				t.Errorf("remote stall excluded the file or another device: %+v", breaker.State())
			}
		})
	}
}

func TestRemoteDeviceWaitsForWorkerRecovery(t *testing.T) {
	breaker := New(time.Minute)
	now := time.Now()
	breaker.SetClock(func() time.Time { return now })
	device := "remote:gpu1:/dev/dri/renderD128"
	localChecks := make(chan string, 1)
	breaker.SetRecoveryCheck(func(key string) bool {
		localChecks <- key
		return false
	})
	breaker.Trip(Stall{Source: SourcePlayback, Device: device, Trigger: TriggerPlaybackFirstOutput})
	now = now.Add(2 * time.Minute)
	if breaker.Open(device) {
		t.Fatal("remote cooldown did not expire")
	}
	breaker.Wait()
	select {
	case key := <-localChecks:
		t.Fatalf("local recovery check ran for %q", key)
	default:
	}
	if _, inOutage := breaker.DeviceOutage(device); !inOutage {
		t.Fatal("cooldown alone cleared the remote outage")
	}
}
