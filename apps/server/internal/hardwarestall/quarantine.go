package hardwarestall

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"
)

// The GPU quarantine list: "one heavy file
// stalling ... should get marked into a list for manual approval". A strong
// decode error that one source file explains (a GPU reset's trace,
// TriggerHardwareDecodeError) quarantines that file, not the device; a run
// that only timed out goes to software once and the file keeps the GPU.
// Every GPU then refuses a quarantined file:
// its previews, sprites, covers and seek videos run in software on their
// usual budgets, and playback of it transcodes in software, at a rung
// software can keep up with, when it cannot play directly. The rest of the
// GPU's work goes on. An administrator reviews the list: "allow GPU again"
// releases the file (a new decode error brings it straight back, its count
// one higher), "keep on CPU" is the final answer. Entries are added without any
// approval; every decision is audited.
//
// The list lives in the database and is mirrored here, so the hot paths
// (choosing a device for a decode, planning playback) never wait on it.
//
// Every change to a file is serialized by that file's lock:
// its stalls, its administrator's decisions and its "GPU was
// failing" mark each take the lock, write the row, and then set the mirror to
// the row the store returns, the store's own state after the write, never one
// computed here. Nothing for a file is in flight outside its
// lock, so the store and the mirror agree after every change, in the order
// the store applied them. Locks of different files never wait on each other.
//
// Nothing leaves the list on its own: every file on it waits for an
// administrator. A file marked "GPU was
// failing" stays off the GPU after its device recovers; the list says when
// the device has (Breaker.DeviceRecovered), so "Allow GPU again" is likely
// safe.
//
//   - A stall keeps its file off the GPU from the moment it is seen until it
//     is written: the file's outstanding stalls count separately from its
//     decision, so no decision, not even one saved while the stall waits, lets
//     the GPU take the file back early. The goroutine that saw
//     it writes it within stallTimeout, unless the file's lock is busy: then
//     it joins the file's dirty record and returns, so a file has one writer
//     at a time and no goroutine waits per stall. A failed write leaves the
//     dirty record (its unwritten stalls coalesced), which a retrier writes
//     again under the file's lock, with backoff per file. A permanent refusal
//     (a constraint or a validation, not a connection or a timeout) is logged
//     once and left dirty for the shutdown drain to report; a file the store
//     no longer holds is dropped, from the mirror too.
//   - A decision or a mark locks its files in sorted order, writes each
//     file's dirty record first (failing when it cannot), then applies the
//     change in one transaction.
//
// Every lock wait honors its deadline and cancellation: a file's lock is a
// one-slot channel, and each change's budget starts before it waits.
//
// A revision still numbers each change, so the store refuses one older than
// the row, as a second guard.

// Quarantine decisions.
const (
	// DecisionPending is a file the system quarantined that an
	// administrator has not reviewed yet. It stays off every GPU.
	DecisionPending = "pending"
	// DecisionKeepCPU is a file an administrator keeps off every GPU for good.
	DecisionKeepCPU = "keep_cpu"
	// DecisionAllowGPU is a file an administrator released: the next GPU
	// attempt is allowed, and a new stall quarantines it again.
	DecisionAllowGPU = "allow_gpu"
	// DecisionGPUFailing is a file that stalled on a device shortly before
	// the device itself was found failing (DeviceFileThreshold files, a
	// failed or silent probe, an FFmpeg the driver held): the GPU, not the
	// file, was probably to blame. It stays off the GPU with its evidence and
	// waits for an administrator like any other entry, after the device
	// recovers too.
	DecisionGPUFailing = "gpu_failing"
)

// File names the source file a hardware run decoded. The zero value is a
// run no single file explains (a capability probe's synthetic clip, a caller
// that does not know its source).
type File struct {
	// BlobID is the media blob (the file's content) the run decoded.
	BlobID string
}

type fileContextKey struct{}

// WithFile marks ctx as work on file, so a stall of a hardware run under it
// is attributed to that file.
func WithFile(ctx context.Context, file File) context.Context {
	if file.BlobID == "" {
		return ctx
	}
	return context.WithValue(ctx, fileContextKey{}, file)
}

// FileFrom is the file ctx works on (WithFile), or the zero File.
func FileFrom(ctx context.Context) File {
	if ctx == nil {
		return File{}
	}
	file, _ := ctx.Value(fileContextKey{}).(File)
	return file
}

// SourceClass names what a stalled source was, vendor-neutrally: codec, bit
// depth, size (hd up to 1920x1088, uhd up to 4096x2304, beyond_uhd above,
// the background speed rule's classes) and VR. Unknown parts say unknown.
func SourceClass(media Media) string {
	codec := media.Codec
	if codec == "" {
		codec = "unknown"
	}
	depth := "unknown"
	if media.BitDepth > 0 {
		depth = fmt.Sprintf("%dbit", media.BitDepth)
	}
	size := "unknown"
	if pixels := media.Width * media.Height; pixels > 0 {
		switch {
		case pixels <= 1920*1088:
			size = "hd"
		case pixels <= 4096*2304:
			size = "uhd"
		default:
			size = "beyond_uhd"
		}
	}
	class := codec + "-" + depth + "-" + size
	if media.VR {
		class += "-vr"
	}
	return class
}

// FileStall is one stall attributed to a file, as the quarantine list
// records it.
type FileStall struct {
	BlobID      string
	SourceClass string
	Media       Media
	// Operation, Device, Trigger and Source are the stall's (Stall).
	Operation, Device, Trigger, Source string
	At                                 time.Time
	// Revision orders the stall among the file's stalls and decisions.
	Revision int64
	// Count is how many stalls this write records, more than one when the
	// writer coalesced repeated stalls of the file (0 counts as 1), and
	// FirstAt the first of them (zero is At).
	Count   int
	FirstAt time.Time
}

// ErrFileGone is a store's answer for a stall of a file it no longer holds
// (its blob was removed): the write can never succeed, so the writer drops
// it rather than retrying.
var ErrFileGone = errors.New("the quarantined file no longer exists")

// QuarantineEntry is a file's row as the store holds it.
type QuarantineEntry struct {
	Decision string
	Revision int64
	// Device is the device of the file's latest stall, or the failing device
	// of a DecisionGPUFailing file.
	Device string
}

// ErrPermanent wraps a store's refusal that retrying cannot change (a
// constraint or a validation): the file stays dirty but is not retried.
var ErrPermanent = errors.New("the quarantine store refused the change")

// QuarantineStore persists the list. Callers hold the file's lock; every
// write carries the revision of its change, changes nothing a newer revision
// decided, and returns the rows it touched as they are after it.
type QuarantineStore interface {
	// RecordGPUFileStall adds the file, or counts its stalls, and returns
	// its row after the write. A stall newer than the file's revision makes a
	// released file pending again; a kept file stays kept; an older stall
	// only counts.
	RecordGPUFileStall(context.Context, FileStall) (QuarantineEntry, error)
	// GPUQuarantineState is every file's decision and revision, and the
	// highest revision stored.
	GPUQuarantineState(context.Context) (map[string]QuarantineEntry, int64, error)
	// MarkGPUFailing sets blobs to DecisionGPUFailing for device in one
	// transaction, except files kept on the CPU and files a newer revision
	// changed, and returns every blob's row after it (a blob with no row is
	// absent).
	MarkGPUFailing(ctx context.Context, blobs []string, device string, revision int64) (map[string]QuarantineEntry, error)
}

// Decided is what a decision's transaction did: the files it changed, and
// every requested file's row after it (a file with no row is absent).
type Decided struct {
	Changed []string
	Rows    map[string]QuarantineEntry
}

// DecisionApply saves a decision on its files at revision, in one
// transaction (the store's DecideGPUQuarantine, with its audit).
type DecisionApply func(ctx context.Context, revision int64) (Decided, error)

// The quarantine's bounds.
const (
	// defaultStallWriteTimeout bounds the stalling goroutine's write.
	defaultStallWriteTimeout = 2 * time.Second
	// defaultDecisionTimeout bounds a decision's or a mark's lock waits and
	// transaction.
	defaultDecisionTimeout = 30 * time.Second
	// The retrier's backoff per dirty file, from first to most, and how soon
	// a dirty file whose lock was busy is tried again.
	defaultRetryBackoff    = time.Second
	defaultMaxRetryBackoff = 5 * time.Minute
	busyRetry              = 20 * time.Millisecond
	// defaultShutdownBudget bounds the whole shutdown, the retrier's end
	// included.
	defaultShutdownBudget = 20 * time.Second
	// The stored list's load is retried, after a failure, from the first
	// backoff to the most, until it succeeds.
	defaultLoadBackoff    = time.Second
	defaultMaxLoadBackoff = time.Minute
)

// Quarantine is the process's GPU quarantine list. Its zero value keeps the
// list in memory only; a nil Quarantine quarantines nothing.
type Quarantine struct {
	store QuarantineStore

	mu sync.Mutex
	// entries are every file's decision and the revision it was set at,
	// released files included.
	entries map[string]QuarantineEntry
	// outstanding counts, per file, the stalls seen and not yet written: the
	// file is excluded while any are, whatever its decision.
	outstanding map[string]int
	// last is the highest revision handed out or loaded.
	last int64
	now  func() time.Time
	// loaded is set once the stored list has loaded. A list with a store
	// keeps every file off the GPU until then (fail closed).
	loaded bool

	files fileLocks

	// dirty are the files whose stalls are not written yet, one record each;
	// the retrier writes them.
	dirtyMu  sync.Mutex
	dirty    map[string]*dirtyFile
	retrying bool
	wake     chan struct{}
	closed   bool
	// retryCtx ends the retrier's writes at Shutdown.
	retryCtx    context.Context
	retryCancel context.CancelFunc
	// retrier is the running retrier goroutine.
	retrier sync.WaitGroup
	// loadCancel ends, and loader is, the background retry of a failed load
	// (Start).
	loadCancel context.CancelFunc
	loader     sync.WaitGroup

	// Bounds, zero meaning the defaults above (tests set them).
	stallTimeout, decisionTimeout, retryBackoff, maxRetryBackoff, shutdownBudget time.Duration
	loadBackoff, maxLoadBackoff                                                  time.Duration
}

// dirtyFile is one file's stalls not yet written, coalesced, and its retry
// state.
type dirtyFile struct {
	stall     FileStall
	attempts  int
	next      time.Time
	permanent error
	// err is the last write's error, for the shutdown's report.
	err error
}

// NewQuarantine returns a list persisted in store; nil keeps it in memory.
func NewQuarantine(store QuarantineStore) *Quarantine {
	return &Quarantine{store: store}
}

// fileLocks are the per-file locks, in shards, each kept only while someone
// holds or waits for it, so memory is bounded by the files being changed. A
// lock is a one-slot channel, so a wait can end with its context.
type fileLocks struct {
	shards [32]fileLockShard
}

type fileLockShard struct {
	mu    sync.Mutex
	locks map[string]*fileLock
}

type fileLock struct {
	slot chan struct{}
	refs int
}

func (locks *fileLocks) shard(blob string) *fileLockShard {
	hash := fnv.New32a()
	_, _ = hash.Write([]byte(blob))
	return &locks.shards[hash.Sum32()%uint32(len(locks.shards))]
}

func (locks *fileLocks) acquire(blob string) (*fileLockShard, *fileLock) {
	shard := locks.shard(blob)
	shard.mu.Lock()
	defer shard.mu.Unlock()
	if shard.locks == nil {
		shard.locks = make(map[string]*fileLock)
	}
	held := shard.locks[blob]
	if held == nil {
		held = &fileLock{slot: make(chan struct{}, 1)}
		shard.locks[blob] = held
	}
	held.refs++
	return shard, held
}

func (shard *fileLockShard) drop(blob string, held *fileLock) {
	shard.mu.Lock()
	defer shard.mu.Unlock()
	held.refs--
	if held.refs == 0 {
		delete(shard.locks, blob)
	}
}

// lock takes blob's lock, waiting at most until ctx ends.
func (locks *fileLocks) lock(ctx context.Context, blob string) (func(), error) {
	shard, held := locks.acquire(blob)
	select {
	case held.slot <- struct{}{}:
	case <-ctx.Done():
		shard.drop(blob, held)
		return nil, fmt.Errorf("wait for the file's quarantine lock: %w", ctx.Err())
	}
	return func() {
		<-held.slot
		shard.drop(blob, held)
	}, nil
}

// tryLock takes blob's lock only when it is free.
func (locks *fileLocks) tryLock(blob string) (func(), bool) {
	shard, held := locks.acquire(blob)
	select {
	case held.slot <- struct{}{}:
		return func() {
			<-held.slot
			shard.drop(blob, held)
		}, true
	default:
		shard.drop(blob, held)
		return nil, false
	}
}

// lockAll locks blobs in sorted order, each once, so two changes over the
// same files never wait on each other in a cycle; it gives up when ctx ends.
func (locks *fileLocks) lockAll(ctx context.Context, blobs []string) ([]string, func(), error) {
	sorted := slices.Clone(blobs)
	slices.Sort(sorted)
	sorted = slices.Compact(sorted)
	unlocks := make([]func(), 0, len(sorted))
	unlockAll := func() {
		for index := len(unlocks) - 1; index >= 0; index-- {
			unlocks[index]()
		}
	}
	for _, blob := range sorted {
		unlock, err := locks.lock(ctx, blob)
		if err != nil {
			unlockAll()
			return nil, nil, err
		}
		unlocks = append(unlocks, unlock)
	}
	return sorted, unlockAll, nil
}

// nextRevision is the next revision: the clock in nanoseconds, so revisions
// keep rising across restarts, and always above every one before.
func (quarantine *Quarantine) nextRevision() int64 {
	quarantine.mu.Lock()
	defer quarantine.mu.Unlock()
	now := time.Now
	if quarantine.now != nil {
		now = quarantine.now
	}
	revision := now().UnixNano()
	if revision <= quarantine.last {
		revision = quarantine.last + 1
	}
	quarantine.last = revision
	return revision
}

func (quarantine *Quarantine) entry(blob string) QuarantineEntry {
	quarantine.mu.Lock()
	defer quarantine.mu.Unlock()
	return quarantine.entries[blob]
}

// excludedDecision reports whether a file with decision stays off the GPU.
func excludedDecision(decision string) bool {
	return decision == DecisionPending || decision == DecisionKeepCPU || decision == DecisionGPUFailing
}

func durationOr(value, fallback time.Duration) time.Duration {
	if value > 0 {
		return value
	}
	return fallback
}

// Load merges the stored list into the mirror: for each file the newer of
// the stored and the remembered revision wins, so a stall seen since the
// process started is kept. Once a load succeeds, files are kept off the GPU
// by their own entries only (Excluded).
func (quarantine *Quarantine) Load(ctx context.Context) error {
	if quarantine == nil || quarantine.store == nil {
		return nil
	}
	stored, highest, err := quarantine.store.GPUQuarantineState(ctx)
	if err != nil {
		return fmt.Errorf("load the GPU quarantine list: %w", err)
	}
	quarantine.mu.Lock()
	defer quarantine.mu.Unlock()
	if quarantine.entries == nil {
		quarantine.entries = make(map[string]QuarantineEntry)
	}
	for blob, entry := range stored {
		entry.Device = CanonicalDeviceKey(entry.Device)
		if current, known := quarantine.entries[blob]; !known || entry.Revision > current.Revision {
			quarantine.entries[blob] = entry
		}
	}
	if highest > quarantine.last {
		quarantine.last = highest
	}
	quarantine.loaded = true
	return nil
}

// Start loads the stored list. When the load fails the process still starts,
// failing closed: every file stays off the GPU (Excluded), so hardware
// decodes run in software and playback converts in software, while the load
// is retried in the background, with backoff, until it succeeds or
// Shutdown. It returns the first attempt's error.
func (quarantine *Quarantine) Start(ctx context.Context) error {
	if quarantine == nil {
		return nil
	}
	err := quarantine.Load(ctx)
	if err == nil {
		return nil
	}
	slog.Error("the GPU quarantine list could not be loaded; every file decodes in software until it loads",
		"error", err)
	quarantine.dirtyMu.Lock()
	defer quarantine.dirtyMu.Unlock()
	if quarantine.closed || quarantine.loadCancel != nil {
		return err
	}
	loadCtx, cancel := context.WithCancel(context.Background())
	quarantine.loadCancel = cancel
	quarantine.loader.Add(1)
	go quarantine.keepLoading(loadCtx)
	return err
}

// keepLoading retries the load until it succeeds or ctx ends, each wait
// twice the last up to the most.
func (quarantine *Quarantine) keepLoading(ctx context.Context) {
	defer quarantine.loader.Done()
	backoff := durationOr(quarantine.loadBackoff, defaultLoadBackoff)
	for attempt := 1; ; attempt++ {
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		loadCtx, cancel := context.WithTimeout(ctx, durationOr(quarantine.decisionTimeout, defaultDecisionTimeout))
		err := quarantine.Load(loadCtx)
		cancel()
		if err == nil {
			slog.Warn("the GPU quarantine list loaded; only the files on it are kept off the GPU now",
				"attempts", attempt+1)
			return
		}
		if ctx.Err() != nil {
			return
		}
		backoff = min(2*backoff, durationOr(quarantine.maxLoadBackoff, defaultMaxLoadBackoff))
		slog.Error("the GPU quarantine list still could not be loaded; every file decodes in software until it loads",
			"error", err, "retry_in", backoff.String())
	}
}

// Loaded reports whether the stored list has loaded (always, for a list in
// memory only). Until it has, every file is kept off the GPU.
func (quarantine *Quarantine) Loaded() bool {
	if quarantine == nil {
		return true
	}
	quarantine.mu.Lock()
	defer quarantine.mu.Unlock()
	return quarantine.loadedLocked()
}

func (quarantine *Quarantine) loadedLocked() bool {
	return quarantine.store == nil || quarantine.loaded
}

// Excluded reports whether blob must not decode on any GPU: its decision
// keeps it off, a stall of it is not written yet, or the stored list has not
// loaded yet (every file then, fail closed).
func (quarantine *Quarantine) Excluded(blob string) bool {
	if quarantine == nil || blob == "" {
		return false
	}
	quarantine.mu.Lock()
	defer quarantine.mu.Unlock()
	return !quarantine.loadedLocked() || quarantine.outstanding[blob] > 0 ||
		excludedDecision(quarantine.entries[blob].Decision)
}

// Decision is blob's decision in the mirror, "" for a file never quarantined.
func (quarantine *Quarantine) Decision(blob string) string {
	if quarantine == nil {
		return ""
	}
	return quarantine.entry(blob).Decision
}

// QuarantineCounts are the files kept off the GPU, by decision.
type QuarantineCounts struct {
	// Files are every file kept off the GPU; the others count them by
	// decision.
	Files, AwaitingReview, KeptOnCPU, GPUFailing int
	// NotLoaded is set while the stored list has not loaded yet: every file
	// is kept off the GPU meanwhile, and the counts are what is known so far.
	NotLoaded bool
}

// Counts are the files kept off the GPU, by decision.
func (quarantine *Quarantine) Counts() QuarantineCounts {
	var counts QuarantineCounts
	if quarantine == nil {
		return counts
	}
	quarantine.mu.Lock()
	defer quarantine.mu.Unlock()
	counts.NotLoaded = !quarantine.loadedLocked()
	for _, entry := range quarantine.entries {
		switch entry.Decision {
		case DecisionPending:
			counts.AwaitingReview++
		case DecisionKeepCPU:
			counts.KeptOnCPU++
		case DecisionGPUFailing:
			counts.GPUFailing++
		default:
			continue
		}
		counts.Files++
	}
	return counts
}

// observe counts a stall of blob as seen and not yet written: the file is
// excluded from this moment until the stall's own write completes (record).
func (quarantine *Quarantine) observe(blob string) {
	quarantine.mu.Lock()
	defer quarantine.mu.Unlock()
	if quarantine.outstanding == nil {
		quarantine.outstanding = make(map[string]int)
	}
	quarantine.outstanding[blob]++
}

// written settles a stall record of count stalls that the store now holds:
// they are no longer outstanding, and the file's mirror entry becomes row,
// the store's row after the write. The caller holds the file's lock.
func (quarantine *Quarantine) written(stall FileStall, row QuarantineEntry) {
	quarantine.mu.Lock()
	defer quarantine.mu.Unlock()
	quarantine.settleLocked(stall.BlobID, max(stall.Count, 1))
	quarantine.adoptLocked(stall.BlobID, row, true)
}

// adoptLocked sets blob's mirror entry to row, the store's row after a write
// (or, without a store, the row the store's rules give), or drops it when the
// store holds no row (present false). The caller holds mu.
func (quarantine *Quarantine) adoptLocked(blob string, row QuarantineEntry, present bool) {
	if !present {
		delete(quarantine.entries, blob)
		return
	}
	if quarantine.entries == nil {
		quarantine.entries = make(map[string]QuarantineEntry)
	}
	// A row written before stable keys still names its render node.
	row.Device = CanonicalDeviceKey(row.Device)
	quarantine.entries[blob] = row
	quarantine.last = max(quarantine.last, row.Revision)
}

// stallRow is the row a store holds after stall on current (known false for
// a file it holds no row of): the store's rules, for the list kept in memory
// only. A stall newer than the row makes the file pending, unless it is kept
// on the CPU; an older one only counts.
func stallRow(current QuarantineEntry, known bool, stall FileStall) QuarantineEntry {
	switch {
	case !known:
		return QuarantineEntry{Decision: DecisionPending, Revision: stall.Revision, Device: stall.Device}
	case stall.Revision <= current.Revision:
		return current
	case current.Decision != DecisionKeepCPU:
		current.Decision = DecisionPending
	}
	current.Revision, current.Device = stall.Revision, stall.Device
	return current
}

// writtenInMemory settles stall for the list kept in memory only, by the
// store's rules. The caller holds the file's lock.
func (quarantine *Quarantine) writtenInMemory(stall FileStall) {
	current, known := quarantine.entryKnown(stall.BlobID)
	quarantine.written(stall, stallRow(current, known, stall))
}

func (quarantine *Quarantine) entryKnown(blob string) (QuarantineEntry, bool) {
	quarantine.mu.Lock()
	defer quarantine.mu.Unlock()
	entry, known := quarantine.entries[blob]
	return entry, known
}

func (quarantine *Quarantine) settleLocked(blob string, count int) {
	if left := quarantine.outstanding[blob] - count; left > 0 {
		quarantine.outstanding[blob] = left
	} else {
		delete(quarantine.outstanding, blob)
	}
}

// gone drops blob, whose file the store no longer holds, from the mirror and
// from the dirty records: nothing is left to keep off the GPU or to write.
func (quarantine *Quarantine) gone(blob string) {
	slog.Info("a stalled file was removed before its quarantine entry was saved", "blob_id", blob)
	quarantine.dirtyMu.Lock()
	delete(quarantine.dirty, blob)
	quarantine.dirtyMu.Unlock()
	quarantine.mu.Lock()
	defer quarantine.mu.Unlock()
	delete(quarantine.entries, blob)
	delete(quarantine.outstanding, blob)
}

// takeDirty removes and returns blob's dirty record joined before stall (the
// zero FileStall for none), and the attempts made on it.
func (quarantine *Quarantine) takeDirty(blob string, stall *FileStall) (FileStall, int, bool) {
	quarantine.dirtyMu.Lock()
	defer quarantine.dirtyMu.Unlock()
	record := quarantine.dirty[blob]
	if record == nil {
		if stall == nil {
			return FileStall{}, 0, false
		}
		return *stall, 0, true
	}
	delete(quarantine.dirty, blob)
	if stall == nil {
		return record.stall, record.attempts, true
	}
	return joinStalls(record.stall, *stall), record.attempts, true
}

// record writes stall, which observe counted, under its file's lock, within
// stallTimeout, and settles it. When the file's lock is busy it joins the
// file's dirty record instead (due at once) and returns: whoever holds the
// lock, or the retrier after them, writes it. A failed write leaves the file
// dirty for the retrier.
func (quarantine *Quarantine) record(stall FileStall) {
	stall.Revision, stall.Device = quarantine.nextRevision(), CanonicalDeviceKey(stall.Device)
	attributes := []any{"source_class", stall.SourceClass, "operation", stall.Operation, "trigger", stall.Trigger}
	if stall.Source != SourcePlayback {
		attributes = append(attributes, "blob_id", stall.BlobID, "device", stall.Device)
	}
	slog.Warn("a GPU run stalled on one file; the file is quarantined to software and the GPU keeps serving other work",
		attributes...)
	unlock, locked := quarantine.files.tryLock(stall.BlobID)
	if !locked {
		quarantine.joinDirty(stall)
		return
	}
	defer unlock()
	if quarantine.store == nil {
		quarantine.writtenInMemory(stall)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), durationOr(quarantine.stallTimeout, defaultStallWriteTimeout))
	defer cancel()
	quarantine.writeLocked(ctx, stall.BlobID, &stall)
}

// writeLocked writes blob's dirty record, joined before stall when there is
// one, and settles it; on failure the record stays dirty. The caller holds
// the file's lock. It reports the write's error (nil when nothing was
// waiting or the file is gone).
func (quarantine *Quarantine) writeLocked(ctx context.Context, blob string, stall *FileStall) error {
	record, attempts, waiting := quarantine.takeDirty(blob, stall)
	if !waiting {
		return nil
	}
	if quarantine.store == nil {
		quarantine.writtenInMemory(record)
		return nil
	}
	row, err := quarantine.store.RecordGPUFileStall(ctx, record)
	switch {
	case err == nil:
		quarantine.written(record, row)
		return nil
	case errors.Is(err, ErrFileGone):
		quarantine.gone(blob)
		return nil
	}
	quarantine.keepDirty(record, err, attempts)
	return err
}

// joinDirty adds stall, whose file's lock is busy, to the file's dirty
// record, due at once.
func (quarantine *Quarantine) joinDirty(stall FileStall) {
	quarantine.dirtyMu.Lock()
	defer quarantine.dirtyMu.Unlock()
	if quarantine.dirty == nil {
		quarantine.dirty = make(map[string]*dirtyFile)
	}
	record := quarantine.dirty[stall.BlobID]
	if record == nil {
		record = &dirtyFile{stall: stall}
		quarantine.dirty[stall.BlobID] = record
	} else {
		record.stall = joinStalls(record.stall, stall)
	}
	if record.permanent == nil {
		record.next = time.Now()
	}
	quarantine.startRetrierLocked()
}

// keepDirty remembers stall, whose write failed with err after attempts
// failed before, for the retrier, joined under any stall that came since.
// The caller holds the file's lock.
func (quarantine *Quarantine) keepDirty(stall FileStall, err error, attempts int) {
	quarantine.dirtyMu.Lock()
	defer quarantine.dirtyMu.Unlock()
	if quarantine.dirty == nil {
		quarantine.dirty = make(map[string]*dirtyFile)
	}
	record := &dirtyFile{stall: stall, attempts: attempts + 1, err: err}
	if since := quarantine.dirty[stall.BlobID]; since != nil {
		record.stall = joinStalls(stall, since.stall)
	}
	if errors.Is(err, ErrPermanent) {
		record.permanent = err
		slog.Warn("the quarantine store refused this file's stall; it is not retried and stays in memory",
			"blob_id", stall.BlobID, "error", err)
	} else {
		backoff := durationOr(quarantine.retryBackoff, defaultRetryBackoff) << min(record.attempts-1, 16)
		record.next = time.Now().Add(min(backoff, durationOr(quarantine.maxRetryBackoff, defaultMaxRetryBackoff)))
		if record.attempts == 1 {
			slog.Warn("the GPU quarantine entry could not be saved; it is kept and saved again",
				"blob_id", stall.BlobID, "error", err)
		}
	}
	quarantine.dirty[stall.BlobID] = record
	quarantine.startRetrierLocked()
}

// joinStalls is one write for two of a file's stall records, the later one
// last: its evidence and revision, both counts, the first stall's time.
func joinStalls(earlier, later FileStall) FileStall {
	first := earlier.FirstAt
	if first.IsZero() {
		first = earlier.At
	}
	joined := later
	joined.Count = max(earlier.Count, 1) + max(later.Count, 1)
	joined.FirstAt = first
	joined.Revision = max(earlier.Revision, later.Revision)
	joined.Media = mergeMedia(earlier.Media, later.Media)
	joined.SourceClass = SourceClass(joined.Media)
	return joined
}

// mergeMedia is what two stalls of one file knew of it together, the later
// one first.
func mergeMedia(earlier, later Media) Media {
	merged := later
	if merged.Codec == "" {
		merged.Codec = earlier.Codec
	}
	if merged.Width <= 0 || merged.Height <= 0 {
		merged.Width, merged.Height = earlier.Width, earlier.Height
	}
	if merged.BitDepth <= 0 {
		merged.BitDepth = earlier.BitDepth
	}
	merged.VR = merged.VR || earlier.VR
	return merged
}

// flushLocked writes blob's dirty record, if it has one; the caller holds the
// file's lock. It fails when the record still cannot be written, which keeps
// it dirty.
func (quarantine *Quarantine) flushLocked(ctx context.Context, blob string) error {
	if err := quarantine.writeLocked(ctx, blob, nil); err != nil {
		return fmt.Errorf("save the file's earlier stalls first: %w", err)
	}
	return nil
}

// startRetrierLocked starts the retrier, or wakes it for a new dirty file.
// The caller holds dirtyMu.
func (quarantine *Quarantine) startRetrierLocked() {
	if quarantine.closed {
		return
	}
	if quarantine.wake == nil {
		quarantine.wake = make(chan struct{}, 1)
	}
	if quarantine.retrying {
		select {
		case quarantine.wake <- struct{}{}:
		default:
		}
		return
	}
	if quarantine.retryCtx == nil {
		quarantine.retryCtx, quarantine.retryCancel = context.WithCancel(context.Background())
	}
	quarantine.retrying = true
	quarantine.retrier.Add(1)
	go quarantine.retry()
}

// retry writes each dirty file again when it is due, under the file's lock,
// taken only when free (a busy file is tried again shortly). A file that
// keeps failing waits longer each time; a permanent refusal is not retried.
// It stops between files once Shutdown closed it, and ends when nothing is
// left to retry.
func (quarantine *Quarantine) retry() {
	defer quarantine.retrier.Done()
	for {
		quarantine.dirtyMu.Lock()
		if quarantine.closed {
			quarantine.retrying = false
			quarantine.dirtyMu.Unlock()
			return
		}
		now := time.Now()
		var due []string
		var wait time.Duration = -1
		for blob, record := range quarantine.dirty {
			if record.permanent != nil {
				continue
			}
			if !record.next.After(now) {
				due = append(due, blob)
			} else if until := record.next.Sub(now); wait < 0 || until < wait {
				wait = until
			}
		}
		if len(due) == 0 && wait < 0 {
			quarantine.retrying = false
			quarantine.dirtyMu.Unlock()
			return
		}
		wake, ctx := quarantine.wake, quarantine.retryCtx
		quarantine.dirtyMu.Unlock()
		slices.Sort(due)
		for _, blob := range due {
			if ctx.Err() != nil {
				break // shut down: the drain writes what is left
			}
			quarantine.retryFile(ctx, blob)
		}
		if len(due) == 0 {
			select {
			case <-time.After(wait):
			case <-wake:
			case <-ctx.Done():
			}
		}
	}
}

// retryFile writes one dirty file again, under its lock when it is free.
func (quarantine *Quarantine) retryFile(ctx context.Context, blob string) {
	unlock, locked := quarantine.files.tryLock(blob)
	if !locked {
		quarantine.dirtyMu.Lock()
		if record := quarantine.dirty[blob]; record != nil && record.permanent == nil {
			record.next = time.Now().Add(busyRetry)
		}
		quarantine.dirtyMu.Unlock()
		return
	}
	defer unlock()
	quarantine.dirtyMu.Lock()
	record := quarantine.dirty[blob]
	quarantine.dirtyMu.Unlock()
	if record == nil || record.permanent != nil || record.next.After(time.Now()) {
		return
	}
	writeCtx, cancel := context.WithTimeout(ctx, durationOr(quarantine.stallTimeout, defaultStallWriteTimeout))
	defer cancel()
	_ = quarantine.writeLocked(writeCtx, blob, nil)
}

// Decide applies an administrator's decision on blobs. Its budget
// (decisionTimeout, and ctx) starts before it waits for the files' locks,
// taken in sorted order; it writes each file's dirty record first (failing,
// with nothing decided, when one cannot be written), saves the decision with
// apply in one transaction at the next revision, and sets each file's mirror
// entry to the row the transaction returned. Stalls of the files seen
// meanwhile, not yet written, still keep them off the GPU until written; the
// store orders them by revision when they are. Without a store, apply is
// still called (the caller's own record) and the files it changed are decided
// in memory. It returns the files changed.
func (quarantine *Quarantine) Decide(ctx context.Context, decision string, blobs []string,
	apply DecisionApply) ([]string, error) {
	if quarantine == nil {
		decided, err := apply(ctx, time.Now().UnixNano())
		return decided.Changed, err
	}
	saveCtx, cancel := context.WithTimeout(ctx, durationOr(quarantine.decisionTimeout, defaultDecisionTimeout))
	defer cancel()
	sorted, unlock, err := quarantine.files.lockAll(saveCtx, blobs)
	if err != nil {
		return nil, err
	}
	defer unlock()
	for _, blob := range sorted {
		if err := quarantine.flushLocked(saveCtx, blob); err != nil {
			return nil, err
		}
	}
	revision := quarantine.nextRevision()
	decided, err := apply(saveCtx, revision)
	if err != nil {
		return nil, err
	}
	quarantine.mu.Lock()
	defer quarantine.mu.Unlock()
	if quarantine.store == nil {
		for _, blob := range decided.Changed {
			entry := quarantine.entries[blob]
			entry.Decision, entry.Revision = decision, revision
			quarantine.adoptLocked(blob, entry, true)
		}
		return decided.Changed, nil
	}
	for _, blob := range sorted {
		row, present := decided.Rows[blob]
		quarantine.adoptLocked(blob, row, present)
	}
	return decided.Changed, nil
}

// markFailing sets the files that stalled on device shortly before it was
// found failing (window) to DecisionGPUFailing, except files kept on the
// CPU: their locks in sorted order, their dirty records first, one
// transaction, then each file's mirror entry from the row it returned. The
// files keep their evidence and wait for an administrator.
func (quarantine *Quarantine) markFailing(device string, window []string) {
	device = CanonicalDeviceKey(device)
	ctx, cancel := context.WithTimeout(context.Background(), durationOr(quarantine.decisionTimeout, defaultDecisionTimeout))
	defer cancel()
	sorted, unlock, err := quarantine.files.lockAll(ctx, window)
	if err != nil {
		slog.Warn("the GPU quarantine entries could not be marked; they wait for review", "device", device, "error", err)
		return
	}
	defer unlock()
	targets := make([]string, 0, len(sorted))
	for _, blob := range sorted {
		if quarantine.entry(blob).Decision != DecisionKeepCPU {
			targets = append(targets, blob)
		}
	}
	if len(targets) == 0 {
		return
	}
	var rows map[string]QuarantineEntry
	if quarantine.store != nil {
		for _, blob := range targets {
			if err := quarantine.flushLocked(ctx, blob); err != nil {
				slog.Warn("the GPU quarantine entries could not be marked; they wait for review",
					"device", device, "error", err)
				return
			}
		}
	}
	// The mark's revision is taken after the flush, as a decision's is: a
	// stall that joined a file's dirty record while the flush ran is older
	// than the mark, so its write only counts and never erases the label.
	revision := quarantine.nextRevision()
	if quarantine.store != nil {
		if rows, err = quarantine.store.MarkGPUFailing(ctx, targets, device, revision); err != nil {
			slog.Warn("the GPU quarantine entries could not be marked; they wait for review",
				"device", device, "error", err)
			return
		}
	}
	quarantine.mu.Lock()
	newly := 0
	for _, blob := range targets {
		before, known := quarantine.entries[blob]
		row, present := rows[blob]
		if quarantine.store == nil {
			// In memory only: the store's rule, a mark newer than every row.
			row, present = before, true
			row.Decision, row.Revision, row.Device = DecisionGPUFailing, revision, device
		}
		if present && row.Decision == DecisionGPUFailing && (!known || before.Decision != DecisionGPUFailing) {
			newly++
		}
		quarantine.adoptLocked(blob, row, present)
	}
	quarantine.mu.Unlock()
	if newly > 0 {
		slog.Warn("the GPU was failing when these files stalled on it; they wait for an administrator",
			"device", device, "files", newly)
	}
}

// failingOn reports whether a file on the list is kept off device as "GPU was
// failing".
func (quarantine *Quarantine) failingOn(device string) bool {
	quarantine.mu.Lock()
	defer quarantine.mu.Unlock()
	for _, entry := range quarantine.entries {
		if entry.Decision == DecisionGPUFailing && entry.Device == device {
			return true
		}
	}
	return false
}

// dirtyCount is how many files still have unwritten stalls, and of them how
// many the store refused for good.
func (quarantine *Quarantine) dirtyCount() (files, permanent int) {
	quarantine.dirtyMu.Lock()
	defer quarantine.dirtyMu.Unlock()
	for _, record := range quarantine.dirty {
		files++
		if record.permanent != nil {
			permanent++
		}
	}
	return files, permanent
}

// Wait waits until every stall seen is written, except those of files the
// store refused for good, which stay dirty: none is waiting or in flight.
// For tests; shutdown uses Shutdown.
func (quarantine *Quarantine) Wait() {
	if quarantine == nil {
		return
	}
	for !quarantine.settled() {
		time.Sleep(5 * time.Millisecond)
	}
}

// settled reports whether every outstanding stall belongs to a file whose
// dirty record the store refused for good.
func (quarantine *Quarantine) settled() bool {
	quarantine.mu.Lock()
	outstanding := make([]string, 0, len(quarantine.outstanding))
	for blob := range quarantine.outstanding {
		outstanding = append(outstanding, blob)
	}
	quarantine.mu.Unlock()
	quarantine.dirtyMu.Lock()
	defer quarantine.dirtyMu.Unlock()
	for _, record := range quarantine.dirty {
		if record.permanent == nil {
			return false
		}
	}
	for _, blob := range outstanding {
		if record := quarantine.dirty[blob]; record == nil || record.permanent == nil {
			return false
		}
	}
	return true
}

// Shutdown ends the background load and the retrier, then drains: within
// one budget, it writes every dirty file whose lock is free, again and again
// while retryable writes fail, until each is written or the budget is spent.
// It waits for the retrier only for part of the budget, so a writer stuck in
// the store never keeps the other files from being written; a
// file whose lock that writer holds is skipped. Every file left unwritten is
// logged with its blob ID. Producers of stalls are stopped before it.
func (quarantine *Quarantine) Shutdown() {
	if quarantine == nil {
		return
	}
	budget := durationOr(quarantine.shutdownBudget, defaultShutdownBudget)
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()
	quarantine.dirtyMu.Lock()
	quarantine.closed = true
	if quarantine.retryCancel != nil {
		quarantine.retryCancel()
	}
	if quarantine.loadCancel != nil {
		quarantine.loadCancel()
	}
	if quarantine.wake != nil {
		select {
		case quarantine.wake <- struct{}{}:
		default:
		}
	}
	quarantine.dirtyMu.Unlock()
	quarantine.loader.Wait() // its waits and its load end with its context
	stopped := make(chan struct{})
	go func() {
		quarantine.retrier.Wait()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(budget / 4):
		slog.Warn("the GPU quarantine retrier did not stop in time; the files it does not hold are written without it")
	}
	if quarantine.store != nil {
		quarantine.drain(ctx)
	}
	quarantine.reportUnsaved()
}

// drain writes every dirty file whose lock is free until none is left that a
// retry could save, or ctx ends. A permanent refusal is tried once more.
func (quarantine *Quarantine) drain(ctx context.Context) {
	tried := map[string]bool{}
	pause := min(durationOr(quarantine.retryBackoff, defaultRetryBackoff), 250*time.Millisecond)
	for ctx.Err() == nil {
		quarantine.dirtyMu.Lock()
		blobs := make([]string, 0, len(quarantine.dirty))
		for blob, record := range quarantine.dirty {
			if record.permanent == nil || !tried[blob] {
				blobs = append(blobs, blob)
			}
		}
		quarantine.dirtyMu.Unlock()
		if len(blobs) == 0 {
			return
		}
		slices.Sort(blobs)
		written := 0
		for _, blob := range blobs {
			if ctx.Err() != nil {
				return
			}
			unlock, locked := quarantine.files.tryLock(blob)
			if !locked {
				continue // a writer holds it; it is tried again on the next pass
			}
			writeCtx, cancelWrite := context.WithTimeout(ctx, durationOr(quarantine.stallTimeout, defaultStallWriteTimeout))
			if quarantine.flushLocked(writeCtx, blob) == nil {
				written++
			}
			cancelWrite()
			unlock()
			tried[blob] = true
		}
		if written == len(blobs) {
			continue // the next pass sees whether anything joined meanwhile
		}
		select {
		case <-ctx.Done():
		case <-time.After(pause):
		}
	}
}

// reportUnsaved logs each file with stalls never saved, by its blob: those
// still dirty, and those whose write is still in flight (a writer stuck in
// the store took the file's record). A restart does not keep them off the
// GPU.
func (quarantine *Quarantine) reportUnsaved() {
	quarantine.mu.Lock()
	outstanding := maps.Clone(quarantine.outstanding)
	quarantine.mu.Unlock()
	quarantine.dirtyMu.Lock()
	defer quarantine.dirtyMu.Unlock()
	blobs := slices.Collect(maps.Keys(outstanding))
	for blob := range quarantine.dirty {
		if _, counted := outstanding[blob]; !counted {
			blobs = append(blobs, blob)
		}
	}
	slices.Sort(blobs)
	for _, blob := range blobs {
		attributes := []any{"blob_id", blob, "stalls", max(outstanding[blob], 1)}
		if record := quarantine.dirty[blob]; record != nil {
			err := record.err
			if record.permanent != nil {
				err = record.permanent
			}
			attributes = append(attributes, "device", record.stall.Device, "error", err)
		} else {
			attributes = append(attributes, "error", "its write was still in flight")
		}
		slog.Error("a GPU quarantine entry could not be saved before shutdown; a restart does not keep the file off the GPU",
			attributes...)
	}
}
