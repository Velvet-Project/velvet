package generatedassets

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// proofFixtureAt catalogs an existing file as a proof fixture.
func proofFixtureAt(t *testing.T, path string) proofFixture {
	t.Helper()
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	persistent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(contents)
	return proofFixture{root: filepath.Dir(path), path: path, digest: hex.EncodeToString(digest[:]), persistent: persistent,
		location: storage.InspectionLocation{SourceRoot: filepath.Dir(path), RelativePath: filepath.Base(path),
			Size: info.Size(), ModifiedAt: info.ModTime()}}
}

// crashStaging drops this process's hold on a staging directory the way a
// crash would: its lock is released and the process forgets the area.
func crashStaging(t *testing.T, persistent string) {
	t.Helper()
	base := filepath.Join(persistent, sourceStagingDir)
	if value, ok := stagingSlots.LoadAndDelete(base); ok {
		area := value.(*stagingArea)
		area.mu.Lock()
		if area.lock != nil {
			_ = area.lock.Close()
		}
		area.mu.Unlock()
	}
}

// prependUnknownAtom puts an atom of an unknown type and size bytes in
// front of an MP4 and moves its chunk offsets (stco, co64) by size, so the
// result is a valid MP4 whose first known atom is past FFmpeg's 1 MiB
// format-probe window.
func prependUnknownAtom(t *testing.T, mp4 []byte, size int) []byte {
	t.Helper()
	var shift func(start, end int)
	shift = func(start, end int) {
		for position := start; position+8 <= end; {
			length, header := int(binary.BigEndian.Uint32(mp4[position:])), 8
			kind := string(mp4[position+4 : position+8])
			if length == 1 {
				length, header = int(binary.BigEndian.Uint64(mp4[position+8:])), 16
			} else if length == 0 {
				length = end - position
			}
			if length < header || position+length > end {
				t.Fatalf("malformed atom %q at %d", kind, position)
			}
			body := position + header
			switch kind {
			case "moov", "trak", "mdia", "minf", "stbl", "edts", "dinf":
				shift(body, position+length)
			case "stco":
				for index := range int(binary.BigEndian.Uint32(mp4[body+4:])) {
					offset := body + 8 + 4*index
					binary.BigEndian.PutUint32(mp4[offset:], binary.BigEndian.Uint32(mp4[offset:])+uint32(size))
				}
			case "co64":
				for index := range int(binary.BigEndian.Uint32(mp4[body+4:])) {
					offset := body + 8 + 8*index
					binary.BigEndian.PutUint64(mp4[offset:], binary.BigEndian.Uint64(mp4[offset:])+uint64(size))
				}
			}
			position += length
		}
	}
	shift(0, len(mp4))
	leading := make([]byte, size)
	binary.BigEndian.PutUint32(leading, uint32(size))
	copy(leading[4:], "zqxv")
	return append(leading, mp4...)
}

// TestSnapshotKeepsTheSourceExtension: FFmpeg picks a demuxer partly by
// the file name's extension, so the snapshot carries the cataloged path's
// extension exactly. An MP4 whose first known atom lies past the 1 MiB
// probe window is an MP4 to FFmpeg only as x.mp4 and invalid data without
// the extension; its snapshot probes and hashes exactly as the source does.
// The extension is the only part of a local absolute path FFmpeg's input
// selection reads: both paths are absolute (file protocol, no scheme), and
// size and modification time are the source's.
func TestSnapshotKeepsTheSourceExtension(t *testing.T) {
	for _, name := range []string{"scene.mp4", "Scene.MKV", "clip.Mp4", "noextension"} {
		path := filepath.Join(canonicalTempDir(t), name)
		if err := os.WriteFile(path, []byte(strings.Repeat("velvet ", 1<<12)), 0o600); err != nil {
			t.Fatal(err)
		}
		fixture := proofFixtureAt(t, path)
		reproduction, err := fixture.service(t).prepareReproduction(context.Background(), fixture.location, fixture.path,
			fixture.digest)
		if err != nil {
			t.Fatal(err)
		}
		if filepath.Ext(reproduction.input) != filepath.Ext(name) || !filepath.IsAbs(reproduction.input) {
			t.Fatalf("snapshot of %s is %s, want an absolute path ending in %q", name, reproduction.input, filepath.Ext(name))
		}
		info, err := os.Stat(reproduction.input)
		if err != nil || info.Size() != fixture.location.Size || !info.ModTime().Equal(fixture.location.ModifiedAt) {
			t.Fatalf("snapshot %v: %v, want the source's size and modification time", info, err)
		}
		reproduction.cleanup()
	}

	// A cataloged scene.mkv that is a symlink to lead.mp4: FFmpeg reads the
	// resolved path, so the snapshot takes that path's extension.
	linked := filepath.Join(canonicalTempDir(t), "lead.mp4")
	if err := os.WriteFile(linked, []byte(strings.Repeat("velvet ", 1<<12)), 0o600); err != nil {
		t.Fatal(err)
	}
	linkedFixture := proofFixtureAt(t, linked)
	linkedFixture.location.RelativePath = "scene.mkv"
	linkedReproduction, err := linkedFixture.service(t).prepareReproduction(context.Background(), linkedFixture.location,
		linkedFixture.path, linkedFixture.digest)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Ext(linkedReproduction.input) != ".mp4" {
		t.Fatalf("snapshot of a scene.mkv resolving to lead.mp4 is %s, want .mp4", linkedReproduction.input)
	}
	linkedReproduction.cleanup()

	ffmpeg := pinnedToolOrSkip(t, "VELVET_FFMPEG_PATH", "ffmpeg")
	ffprobe := pinnedToolOrSkip(t, "VELVET_FFPROBE_PATH", "ffprobe")
	dir := canonicalTempDir(t)
	plain := filepath.Join(dir, "plain.mp4")
	if output, err := exec.Command(ffmpeg, "-nostdin", "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=30",
		"-t", "10", "-c:v", "mpeg4", "-y", plain).CombinedOutput(); err != nil {
		t.Fatalf("encode the fixture: %v (%s)", err, output)
	}
	contents, err := os.ReadFile(plain)
	if err != nil {
		t.Fatal(err)
	}
	led := prependUnknownAtom(t, contents, 2<<20)
	source, bare := filepath.Join(dir, "lead.mp4"), filepath.Join(dir, "lead")
	for _, path := range []string{source, bare} {
		if err := os.WriteFile(path, led, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	mountSource, err := probeStashPHashSource(ctx, ffprobe, source)
	if err != nil {
		t.Fatalf("the fixture does not probe as lead.mp4: %v", err)
	}
	if _, err := probeStashPHashSource(ctx, ffprobe, bare); !errors.Is(err, errStashProbeRejected) {
		t.Fatalf("without its extension the fixture = %v; it no longer depends on its extension", err)
	}

	fixture := proofFixtureAt(t, source)
	reproduction, err := fixture.service(t).prepareReproduction(ctx, fixture.location, fixture.path, fixture.digest)
	if err != nil {
		t.Fatal(err)
	}
	defer reproduction.cleanup()
	snapshotSource, err := probeStashPHashSource(ctx, ffprobe, reproduction.input)
	if err != nil || fmt.Sprintf("%#v", snapshotSource) != fmt.Sprintf("%#v", mountSource) {
		t.Fatalf("snapshot %s probes as %#v, %v; the source as %#v", reproduction.input, snapshotSource, err, mountSource)
	}
	generator := ffmpegGenerator{path: ffmpeg, probePath: ffprobe}
	mountHash, err := generator.sampleStashVideoPHash(ctx, source, mountSource)
	if err != nil {
		t.Fatalf("hash the source: %v", err)
	}
	snapshotHash, err := generator.sampleStashVideoPHash(ctx, reproduction.input, snapshotSource)
	if err != nil || snapshotHash != mountHash {
		t.Fatalf("snapshot pHash %016x, %v; source %016x", snapshotHash, err, mountHash)
	}
}

func canonicalTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// holdLock creates a process subdirectory with a lock file locked on its
// own descriptor, standing in for another live process (flock locks belong
// to the open file, so this conflicts exactly as another process would).
func holdLock(t *testing.T, dir string) *os.File {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	lock, err := os.OpenFile(filepath.Join(dir, stagingLockName), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	return lock
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// TestStagingIsOwnedPerProcess: each process stages in its own subdirectory
// holding a locked lock file, and a starting service removes only the
// subdirectories whose lock it can take, whatever path reaches the root.
func TestStagingIsOwnedPerProcess(t *testing.T) {
	fixture := newProofFixture(t)
	base := filepath.Join(fixture.persistent, sourceStagingDir)
	service := fixture.service(t)
	reproduction, err := service.prepareReproduction(context.Background(), fixture.location, fixture.path, fixture.digest)
	if err != nil {
		t.Fatal(err)
	}
	if !fixture.isSnapshot(reproduction.input) || !exists(filepath.Join(filepath.Dir(reproduction.input), stagingLockName)) {
		t.Fatalf("snapshot at %s, want it in a locked %s* subdirectory of %s", reproduction.input, stagingProcessPrefix, base)
	}

	// Another live process's snapshot survives this process starting again.
	other := filepath.Join(base, stagingProcessPrefix+"other")
	otherLock := holdLock(t, other)
	live := filepath.Join(other, sourceStagingPrefix+"live.mp4")
	if err := os.WriteFile(live, []byte("live"), 0o600); err != nil {
		t.Fatal(err)
	}
	fixture.service(t)
	if !exists(live) || !exists(reproduction.input) {
		t.Fatalf("a starting service removed a live snapshot: other %t, own %t", exists(live), exists(reproduction.input))
	}

	// The same process through a symlink alias of the root shares its
	// staging state and keeps its snapshot.
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(fixture.persistent, alias); err != nil {
		t.Fatal(err)
	}
	aliased := NewWithGenerator(&generatedAssetRepositoryStub{}, Config{PersistentRoot: alias, RuntimeRoot: t.TempDir()},
		generatedAssetGeneratorStub{})
	ownArea, ownErr := service.stagingArea()
	aliasArea, aliasErr := aliased.stagingArea()
	if ownErr != nil || aliasErr != nil || ownArea != aliasArea || !exists(reproduction.input) {
		t.Fatalf("through an alias: areas %p/%p (%v, %v), own snapshot kept %t", ownArea, aliasArea, ownErr, aliasErr,
			exists(reproduction.input))
	}

	// The other process is gone: its subdirectory goes at the next start.
	_ = otherLock.Close()
	fixture.service(t)
	if exists(other) || !exists(reproduction.input) {
		t.Fatalf("after the other process ended: its directory kept %t, own snapshot kept %t", exists(other),
			exists(reproduction.input))
	}

	// This process crashes holding a snapshot: the next process removes it.
	crashStaging(t, fixture.persistent)
	fixture.service(t)
	if exists(filepath.Dir(reproduction.input)) {
		t.Fatalf("after a crash %s was left behind", filepath.Dir(reproduction.input))
	}

	// A subdirectory without a lock file is removed only once it is older
	// than a process takes to lock it.
	stale, fresh := filepath.Join(base, stagingProcessPrefix+"stale"), filepath.Join(base, stagingProcessPrefix+"fresh")
	for _, dir := range []string{stale, fresh} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-2 * stagingOrphanGrace)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}
	fixture.service(t)
	if exists(stale) || !exists(fresh) {
		t.Fatalf("lock-less directories: stale kept %t, fresh kept %t", exists(stale), exists(fresh))
	}
}

// TestStagingNeverFollowsSymlinks: a staging directory that is a symlink is
// refused, and startup cleanup deletes nothing a symlink points at.
func TestStagingNeverFollowsSymlinks(t *testing.T) {
	// The staging directory itself is a symlink to a directory holding what
	// looks like a dead process's subdirectory.
	fixture := newProofFixture(t)
	outside := canonicalTempDir(t)
	victim := filepath.Join(outside, stagingProcessPrefix+"dead")
	if err := os.MkdirAll(victim, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{stagingLockName, "keep"} {
		if err := os.WriteFile(filepath.Join(victim, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(fixture.persistent, sourceStagingDir)); err != nil {
		t.Fatal(err)
	}
	service := fixture.service(t)
	if !exists(filepath.Join(victim, "keep")) {
		t.Fatal("startup cleanup deleted through a symlinked staging directory")
	}
	if _, err := service.prepareReproduction(context.Background(), fixture.location, fixture.path, fixture.digest); !errors.Is(err, errSourceUnproven) {
		t.Fatalf("staging through a symlinked staging directory = %v, want it refused", err)
	}

	// Inside a real staging directory: a process-named symlink to an outside
	// directory, and a dead process's subdirectory holding a symlink out.
	fixture = newProofFixture(t)
	base := filepath.Join(fixture.persistent, sourceStagingDir)
	outside = canonicalTempDir(t)
	target := filepath.Join(outside, stagingProcessPrefix+"dead")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(target, stagingLockName), filepath.Join(target, "keep"), filepath.Join(outside, "escaped")} {
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	dead := filepath.Join(base, stagingProcessPrefix+"dead")
	if err := os.MkdirAll(dead, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dead, stagingLockName), []byte(""), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "escaped"), filepath.Join(dead, "escape")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(base, stagingProcessPrefix+"link")); err != nil {
		t.Fatal(err)
	}
	fixture.service(t)
	if exists(dead) || !exists(filepath.Join(target, "keep")) || !exists(filepath.Join(outside, "escaped")) {
		t.Fatalf("cleanup: dead directory kept %t, linked target kept %t, escaped file kept %t", exists(dead),
			exists(filepath.Join(target, "keep")), exists(filepath.Join(outside, "escaped")))
	}
}

// TestAbandonedCapHoldsForQueuedProofs: a proof that passed the cap check
// while queued for the slot checks again once it holds the slot, so queued
// proofs never take the count of blocked reads past the cap.
func TestAbandonedCapHoldsForQueuedProofs(t *testing.T) {
	fixture := newProofFixture(t)
	service := fixture.service(t)
	queued := make(chan struct{}, 8)
	previousHook := stagingWaitHook
	stagingWaitHook = func() { queued <- struct{}{} }
	t.Cleanup(func() { stagingWaitHook = previousHook })

	newStalled := func() *stalledReader {
		return &stalledReader{closed: make(chan struct{}), release: make(chan struct{}), entered: make(chan struct{})}
	}
	readers := []*stalledReader{newStalled(), newStalled()}
	var lateOpens atomic.Int64
	var opened atomic.Int64
	useSourceOpener(t, func(path string) (io.ReadCloser, error) {
		if number := opened.Add(1); number <= int64(len(readers)) {
			return readers[number-1], nil
		}
		lateOpens.Add(1)
		return os.Open(path)
	})
	defer func() {
		for _, reader := range readers {
			close(reader.release)
		}
		fixture.eventuallyEmpty(t, "after the stuck reads returned")
	}()
	start := func(ctx context.Context) chan error {
		result := make(chan error, 1)
		go func() {
			reproduction, err := service.prepareReproduction(ctx, fixture.location, fixture.path, fixture.digest)
			if err == nil {
				reproduction.cleanup()
			}
			result <- err
		}()
		return result
	}

	ctxA, cancelA := context.WithCancel(context.Background())
	resultA := start(ctxA)
	<-readers[0].entered
	ctxB, cancelB := context.WithCancel(context.Background())
	resultB := start(ctxB)
	<-queued
	cancelA() // A is abandoned (1 blocked read); B takes the slot and blocks.
	<-resultA
	<-readers[1].entered
	resultC := start(context.Background()) // passes the cap check at 1, then queues
	<-queued
	cancelB() // B is abandoned (2 blocked reads); C takes the slot.
	<-resultB
	select {
	case err := <-resultC:
		if !errors.Is(err, errSourceUnproven) || !strings.Contains(err.Error(), "blocked") {
			t.Fatalf("a queued proof at the cap = %v, want it refused", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the queued proof did not return")
	}
	area, err := service.stagingArea()
	if err != nil {
		t.Fatal(err)
	}
	if lateOpens.Load() != 0 || area.abandoned.Load() != stagingAbandonedLimit {
		t.Fatalf("the queued proof opened the source %d times; %d reads abandoned, cap %d", lateOpens.Load(),
			area.abandoned.Load(), stagingAbandonedLimit)
	}
}

// TestStatfsCountsInFragmentUnits: Linux reports free and total blocks in
// fragment-size units (f_frsize), which can differ from the preferred I/O
// size (f_bsize); without a fragment size the block size is the unit.
func TestStatfsCountsInFragmentUnits(t *testing.T) {
	if available, total := statfsBytes(10, 100, 4096, 1024); available != 10*1024 || total != 100*1024 {
		t.Fatalf("with a 1 KiB fragment and a 4 KiB block: %d of %d bytes, want the fragment unit", available, total)
	}
	if available, total := statfsBytes(10, 100, 4096, 0); available != 10*4096 || total != 100*4096 {
		t.Fatalf("without a fragment size: %d of %d bytes, want the block unit", available, total)
	}
}

// throttledReader serves a file in small, slow reads, as a copy that is
// progressing rather than stuck.
type throttledReader struct{ file *os.File }

func (reader throttledReader) Read(buffer []byte) (int, error) {
	time.Sleep(5 * time.Millisecond)
	return reader.file.Read(buffer[:min(len(buffer), 16<<10)])
}

func (reader throttledReader) Close() error { return reader.file.Close() }

// stuckAfterReader serves a file, then blocks like stalledReader.
type stuckAfterReader struct {
	file    *os.File
	stalled *stalledReader
}

func (reader stuckAfterReader) Read(buffer []byte) (int, error) {
	if read, err := reader.file.Read(buffer); read > 0 || !errors.Is(err, io.EOF) {
		return read, err
	}
	return reader.stalled.Read(buffer)
}

func (reader stuckAfterReader) Close() error {
	_ = reader.file.Close()
	return reader.stalled.Close()
}

// TestAbandonedProofsLeaveNoPartialSnapshots: a proof cut off by its
// deadline while its copy is still progressing is not an abandoned read and
// leaves no partial snapshot, so a VR confirmation that times out and is
// retried never piles up copies; a proof whose read is stuck frees its
// partial copy at once (emptied and unlinked), so stuck reads hold no more
// than one buffer each.
func TestAbandonedProofsLeaveNoPartialSnapshots(t *testing.T) {
	fixture := newProofFixture(t)
	service := fixture.service(t)
	area, err := service.stagingArea()
	if err != nil {
		t.Fatal(err)
	}

	useSourceOpener(t, func(path string) (io.ReadCloser, error) {
		file, err := os.Open(path)
		return throttledReader{file: file}, err
	})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err := service.prepareReproduction(ctx, fixture.location, fixture.path, fixture.digest); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a proof past its deadline = %v", err)
	}
	if area.abandoned.Load() != 0 || len(fixture.staged(t)) != 0 {
		t.Fatalf("after a timed-out copy: %d abandoned reads, staging holds %v; want neither", area.abandoned.Load(),
			fixture.staged(t))
	}

	stalled := &stalledReader{closed: make(chan struct{}), release: make(chan struct{}), entered: make(chan struct{})}
	useSourceOpener(t, func(path string) (io.ReadCloser, error) {
		file, err := os.Open(path)
		return stuckAfterReader{file: file, stalled: stalled}, err
	})
	ctx, cancel = context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		_, err := service.prepareReproduction(ctx, fixture.location, fixture.path, fixture.digest)
		result <- err
	}()
	<-stalled.entered // the whole 1 MiB is in the partial snapshot
	cancel()
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatalf("a stuck proof = %v", err)
	}
	if area.abandoned.Load() != 1 || len(fixture.staged(t)) != 0 {
		t.Fatalf("after a stuck read was abandoned: %d abandoned reads, staging holds %v; want 1 and nothing",
			area.abandoned.Load(), fixture.staged(t))
	}
	close(stalled.release)
	deadline := time.Now().Add(5 * time.Second)
	for area.abandoned.Load() != 0 {
		if time.Now().After(deadline) {
			t.Fatal("the stuck read returned but stayed counted")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestMediaSpaceReserve(t *testing.T) {
	for _, tc := range []struct{ total, reserve uint64 }{{894 << 30, 16 << 30}, {20 << 30, 1 << 30}} {
		if !mediaSpaceLow(tc.reserve-1, tc.total) || mediaSpaceLow(tc.reserve, tc.total) {
			t.Fatalf("unexpected reserve for %d bytes", tc.total)
		}
	}
}
