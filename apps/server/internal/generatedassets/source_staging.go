package generatedassets

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// A pHash failure counts against a source's content only when it reproduces
// on a verified snapshot: a copy of the source, taken while every byte is
// read and hashed, whose SHA-256 equals the cataloged blob's. Snapshots are
// staged in sourceStagingDir under the generated asset root (persistent
// storage, so a VR source fits; the runtime root may be a small tmpfs), in a
// subdirectory each process owns through a locked lock file. On-demand
// proofs share one slot per staging directory. Optional scan copies use
// their own bounded reservations and leave room for the on-demand proof.
// When no snapshot can be staged the failure is a retryable
// source_unavailable, whatever the source's size.
const (
	sourceStagingDir    = ".phash-source-staging"
	sourceStagingPrefix = "phash-source-"
	// stagingAbandonedLimit is how many abandoned proof reads, still blocked
	// on their sources, a staging directory tolerates before it refuses
	// new snapshots.
	stagingAbandonedLimit = 2
	// stagingProcessPrefix names each process's staging subdirectory, and
	// stagingLockName the lock file in it the process holds locked.
	stagingProcessPrefix = "proc-"
	stagingLockName      = "lock"
	// stagingOrphanGrace is how old a process subdirectory without a lock
	// file must be before cleanup takes it for a crash between creating the
	// directory and its lock.
	stagingOrphanGrace = time.Hour
)

// stagingAbandonGrace is how long a canceled proof waits for its copy to
// stop before it calls the read stuck. A copy that is still progressing
// stops at its next read, well within it, and cleans up as any failed proof
// does; only a read that is truly blocked is abandoned.
var stagingAbandonGrace = 2 * time.Second

// statfsBytes converts statfs block counts to bytes. Linux counts free and
// total blocks in fragment-size units (f_frsize), which can differ from the
// preferred I/O size (f_bsize); where no fragment size is reported (0, as on
// macOS, whose f_bsize is the fundamental block size) the block size is the
// unit.
func statfsBytes(available, blocks, bsize, frsize uint64) (uint64, uint64) {
	unit := frsize
	if unit == 0 {
		unit = bsize
	}
	return available * unit, blocks * unit
}

// stagingWaitHook, when set, runs when a proof has to wait for the slot.
// Tests use it.
var stagingWaitHook func()

// stagingFreeSpace reports the bytes available to this process and the
// size of the filesystem holding dir. Tests replace it.
var stagingFreeSpace = statfsSpace

// stagingMargin is the free space a snapshot always leaves for previews,
// sprites, inspection and other writes: 5% of the filesystem, at least
// 2 GiB and at most 16 GiB.
func stagingMargin(total uint64) uint64 {
	return min(max(total/20, 2<<30), 16<<30)
}

// CheckMediaSpace leaves room for database writes on volumes shared with
// generated files. Scale down on small volumes. A missing root may be created
// by the writer, which still reports ordinary filesystem errors.
func CheckMediaSpace(root string) error {
	available, total, err := statfsSpace(root)
	if err == nil && mediaSpaceLow(available, total) {
		return fmt.Errorf("media volume reserve reached (%d bytes free)", available)
	}
	return nil
}

// CheckMediaFits fails when the filesystem holding dir has no room for size bytes.
func CheckMediaFits(dir string, size uint64) error {
	if available, _, err := statfsSpace(dir); err == nil && available < size {
		return fmt.Errorf("media volume is too full (%d bytes free, %d needed)", available, size)
	}
	return nil
}

func mediaSpaceLow(available, total uint64) bool {
	return available < min(total/20, 16<<30)
}

// stagingArea is one staging directory's process-wide state: the slot that
// lets one snapshot be staged at a time, the proof reads abandoned while
// still blocked on their sources, and this process's own subdirectory with
// its locked lock file.
type stagingArea struct {
	base      string
	slot      chan struct{}
	abandoned atomic.Int64
	mu        sync.Mutex
	dir       string
	lock      *os.File
}

// stagingSlots holds one stagingArea per canonical staging directory for the
// whole process, so services sharing a root, through any path, stage one
// snapshot at a time and share one subdirectory.
var stagingSlots sync.Map

// stagingArea resolves this service's staging directory canonically (an
// absolute path with every symlink in the root resolved) and returns its
// process-wide state. A staging directory that exists as anything but a
// plain directory, a symlink included, is refused.
func (service *Service) stagingArea() (*stagingArea, error) {
	root := service.config.PersistentRoot
	if strings.TrimSpace(root) == "" {
		root = service.runtimeRoot()
	}
	return stagingAreaForRoot(root)
}

func stagingAreaForRoot(root string) (*stagingArea, error) {
	absolute, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	canonical, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return nil, err
	}
	base := filepath.Join(canonical, sourceStagingDir)
	if err := plainDirectory(base, true); err != nil {
		return nil, err
	}
	area, _ := stagingSlots.LoadOrStore(base, &stagingArea{base: base, slot: make(chan struct{}, 1)})
	return area.(*stagingArea), nil
}

// plainDirectory requires path to be a directory and not a symlink; a
// missing path passes when missingOK.
func plainDirectory(path string, missingOK bool) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) && missingOK {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsDir() {
		return fmt.Errorf("staging directory %s is not a plain directory (%s)", path, info.Mode().Type())
	}
	return nil
}

// processDir returns this process's staging subdirectory, creating it on
// first use with a lock file the process holds locked (flock) for as long as
// it runs; a lock taken in the window between creating the file and locking
// it, or a directory removed meanwhile, is detected and retried.
func (area *stagingArea) processDir() (string, error) {
	area.mu.Lock()
	defer area.mu.Unlock()
	if area.dir != "" {
		if plainDirectory(area.dir, false) == nil {
			return area.dir, nil
		}
		_ = area.lock.Close()
		area.dir, area.lock = "", nil
	}
	if err := os.Mkdir(area.base, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	if err := plainDirectory(area.base, false); err != nil {
		return "", err
	}
	for range 3 {
		dir, err := os.MkdirTemp(area.base, stagingProcessPrefix)
		if err != nil {
			return "", err
		}
		lockPath := filepath.Join(dir, stagingLockName)
		lock, err := os.OpenFile(lockPath, os.O_RDWR|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
		if err != nil {
			continue
		}
		if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
			_ = lock.Close()
			continue
		}
		held, heldErr := lock.Stat()
		current, currentErr := os.Lstat(lockPath)
		if heldErr != nil || currentErr != nil || !os.SameFile(held, current) {
			_ = lock.Close()
			continue
		}
		area.dir, area.lock = dir, lock
		return dir, nil
	}
	return "", errors.New("could not claim a staging subdirectory")
}

// removeStaleSnapshots deletes what crashed or finished processes left in
// the staging directory: every process subdirectory whose lock it can take
// (its process is gone), and one without a lock file once it is older than
// stagingOrphanGrace. A live process, this one or another sharing the root
// through any path, holds its lock, so its snapshots stay. Deletion runs
// inside the staging directory (os.Root) and never follows a symlink: a
// symlinked staging directory is refused, symlinked entries are skipped,
// and links inside a removed directory are removed, not followed.
func (service *Service) removeStaleSnapshots() {
	area, err := service.stagingArea()
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			slog.Warn("pHash source staging cleanup skipped", "error", err)
		}
		return
	}
	root, err := os.OpenRoot(area.base)
	if err != nil {
		return
	}
	defer root.Close()
	directory, err := root.Open(".")
	if err != nil {
		return
	}
	entries, err := directory.ReadDir(-1)
	_ = directory.Close()
	if err != nil {
		return
	}
	area.mu.Lock()
	own := filepath.Base(area.dir)
	area.mu.Unlock()
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() || !strings.HasPrefix(name, stagingProcessPrefix) || name == own {
			continue
		}
		lock, err := root.OpenFile(filepath.Join(name, stagingLockName), os.O_RDWR|syscall.O_NOFOLLOW, 0)
		if errors.Is(err, os.ErrNotExist) {
			if info, infoErr := entry.Info(); infoErr == nil && time.Since(info.ModTime()) > stagingOrphanGrace {
				_ = root.RemoveAll(name)
			}
			continue
		}
		if err != nil {
			continue
		}
		if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
			if err := root.RemoveAll(name); err == nil {
				slog.Info("removed a finished process's pHash source snapshots", "directory", filepath.Join(area.base, name))
			}
		}
		_ = lock.Close()
	}
}

// stageVerifiedSnapshot copies input into the staging directory while
// hashing it and returns the snapshot, which matches expected, with
// modifiedAt as its modification time, and its cleanup. Every failure is
// errSourceUnproven: too many abandoned reads, no slot within ctx, no
// staging directory, no room for size bytes, a source that outgrows the
// room, a read or write error, a digest mismatch. The copy runs apart from
// the caller, so a read stalled on a hung mount never holds the caller past
// ctx: the source is closed and the copy gets stagingAbandonGrace to stop.
// A copy that stops is removed and not counted. A read still blocked after
// the grace is abandoned: its partial snapshot is truncated and unlinked at
// once (so a multi-gigabyte partial never stays allocated), it is counted,
// and the slot is freed. A read that never returns (an uninterruptible Ceph
// or NFS read) counts against stagingAbandonedLimit until it does; at the
// limit staging is refused, so the failure stays retryable and the older
// pHash is kept.
func (service *Service) stageVerifiedSnapshot(ctx context.Context, input, expected, extension string, size int64,
	modifiedAt time.Time) (string, func(), error) {
	area, err := service.stagingArea()
	if err != nil {
		return "", nil, fmt.Errorf("%w: no staging directory: %w", errSourceUnproven, err)
	}
	blocked := func() error {
		if stuck := area.abandoned.Load(); stuck >= stagingAbandonedLimit {
			return fmt.Errorf("%w: %d earlier proof reads are still blocked on their sources", errSourceUnproven, stuck)
		}
		return nil
	}
	if err := blocked(); err != nil {
		return "", nil, err
	}
	slot := area.slot
	select {
	case slot <- struct{}{}:
	default:
		if stagingWaitHook != nil {
			stagingWaitHook()
		}
		select {
		case slot <- struct{}{}:
		case <-ctx.Done():
			return "", nil, fmt.Errorf("%w: waiting to stage a snapshot: %w", errSourceUnproven, ctx.Err())
		}
	}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { <-slot }) }
	// Reads may have been abandoned while this proof waited for the slot.
	if err := blocked(); err != nil {
		release()
		return "", nil, err
	}
	dir, err := area.processDir()
	if err != nil {
		release()
		return "", nil, fmt.Errorf("%w: no staging directory: %w", errSourceUnproven, err)
	}
	available, total, err := stagingFreeSpace(dir)
	if err != nil {
		release()
		return "", nil, fmt.Errorf("%w: staging free space: %w", errSourceUnproven, err)
	}
	room := int64(0)
	if margin := stagingMargin(total); available > margin {
		room = int64(min(available-margin, uint64(1<<62)))
	}
	if size > room {
		release()
		return "", nil, fmt.Errorf("%w: no room to stage %d bytes (%d free beyond the margin)", errSourceUnproven, size, room)
	}
	source, err := openSourceForProof(input)
	if err != nil {
		release()
		return "", nil, fmt.Errorf("%w: %w", errSourceUnproven, err)
	}
	snapshot, err := createSnapshotFile(dir, extension)
	if err != nil {
		_ = source.Close()
		release()
		return "", nil, fmt.Errorf("%w: create snapshot: %w", errSourceUnproven, err)
	}
	var closeOnce sync.Once
	closeSource := func() { closeOnce.Do(func() { _ = source.Close() }) }
	discard := func() {
		_ = os.Remove(snapshot.Name())
		release()
	}
	done := make(chan error, 1)
	go func() {
		err := copyVerified(ctx, snapshot, source, expected, room)
		if closeErr := snapshot.Close(); err == nil && closeErr != nil {
			err = fmt.Errorf("%w: write snapshot: %w", errSourceUnproven, closeErr)
		}
		done <- err
	}()
	select {
	case err := <-done:
		closeSource()
		if err != nil {
			discard()
			return "", nil, err
		}
		_ = os.Chtimes(snapshot.Name(), modifiedAt, modifiedAt)
		return snapshot.Name(), discard, nil
	case <-ctx.Done():
		closeSource()
		select {
		case <-done:
			// The copy stopped: a timed-out or canceled proof leaves nothing.
			discard()
		case <-time.After(stagingAbandonGrace):
			// The read is blocked. Free the partial copy at once (emptied and
			// unlinked; the blocked copy writes at most one more buffer, into
			// the unlinked file, before it stops) and the slot, and count the
			// read until it returns.
			_ = snapshot.Truncate(0)
			_ = os.Remove(snapshot.Name())
			stuck := area.abandoned.Add(1)
			release()
			slog.Warn("pHash source proof abandoned with its read still blocked", "path", input,
				"abandoned_reads", stuck, "limit", stagingAbandonedLimit)
			go func() {
				<-done
				area.abandoned.Add(-1)
				slog.Info("abandoned pHash source proof read returned", "path", input)
			}()
		}
		return "", nil, fmt.Errorf("%w: proof read interrupted: %w", errSourceUnproven, ctx.Err())
	}
}

// createSnapshotFile creates a new snapshot file in dir whose name ends in
// the source's extension, exactly, so FFmpeg's demuxer selection, which
// scores the extension, sees the snapshot as it sees the source.
func createSnapshotFile(dir, extension string) (*os.File, error) {
	random := make([]byte, 8)
	for range 10 {
		if _, err := rand.Read(random); err != nil {
			return nil, err
		}
		name := filepath.Join(dir, sourceStagingPrefix+hex.EncodeToString(random)+extension)
		file, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
		if !errors.Is(err, os.ErrExist) {
			return file, err
		}
	}
	return nil, errors.New("could not name a snapshot")
}

// copyVerified copies source into snapshot, at most room bytes, and
// requires the copied bytes to hash to expected.
func copyVerified(ctx context.Context, snapshot io.Writer, source io.Reader, expected string, room int64) error {
	digest := sha256.New()
	reader := &contextReader{ctx: ctx, reader: io.LimitReader(source, room+1)}
	copied, err := io.CopyBuffer(io.MultiWriter(snapshot, digest), reader, make([]byte, 1<<20))
	if err != nil {
		var pathErr *os.PathError
		if errors.As(err, &pathErr) && pathErr.Op == "write" {
			return fmt.Errorf("%w: write snapshot: %w", errSourceUnproven, err)
		}
		return fmt.Errorf("%w: read: %w", errSourceUnproven, err)
	}
	if copied > room {
		return fmt.Errorf("%w: source grew past the %d bytes of staging room", errSourceUnproven, room)
	}
	if actual := hex.EncodeToString(digest.Sum(nil)); !strings.EqualFold(actual, expected) {
		return fmt.Errorf("%w: SHA-256 %s differs from the cataloged %s", errSourceUnproven, actual, expected)
	}
	return nil
}
