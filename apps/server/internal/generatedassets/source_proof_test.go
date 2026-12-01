package generatedassets

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/gpuid"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// flakyOpener stands in for a mount whose interior reads fail: the failing
// opens' readers return an I/O error after failAfter bytes. Opens counts
// every open; failOpens says which opens (1-based) fail, all when empty.
type flakyOpener struct {
	failAfter int64
	failOpens map[int64]bool
	opens     atomic.Int64
}

func (opener *flakyOpener) open(path string) (io.ReadCloser, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	number := opener.opens.Add(1)
	if len(opener.failOpens) > 0 && !opener.failOpens[number] {
		return file, nil
	}
	return &failingReader{file: file, remaining: opener.failAfter}, nil
}

type failingReader struct {
	file      *os.File
	remaining int64
}

func (reader *failingReader) Read(buffer []byte) (int, error) {
	if reader.remaining <= 0 {
		return 0, errors.New("read /mnt/media/scene.mp4: input/output error")
	}
	if int64(len(buffer)) > reader.remaining {
		buffer = buffer[:reader.remaining]
	}
	read, err := reader.file.Read(buffer)
	reader.remaining -= int64(read)
	return read, err
}

func (reader *failingReader) Close() error { return reader.file.Close() }

// useSourceOpener replaces how a source is read for its proof until the
// test ends.
func useSourceOpener(t *testing.T, open func(string) (io.ReadCloser, error)) {
	t.Helper()
	previous := openSourceForProof
	openSourceForProof = open
	t.Cleanup(func() { openSourceForProof = previous })
}

// useStagingSpace makes the staging filesystem report available of total
// bytes free until the test ends.
func useStagingSpace(t *testing.T, available, total uint64) {
	t.Helper()
	previous := stagingFreeSpace
	stagingFreeSpace = func(string) (uint64, uint64, error) { return available, total, nil }
	t.Cleanup(func() { stagingFreeSpace = previous })
}

// TestMain gives every test in the package a staging filesystem with room
// to spare, so no test depends on the host's free disk space; tests of the
// room checks set their own with useStagingSpace.
func TestMain(m *testing.M) {
	// Run as a priority test's FFmpeg stand-in, this binary only reports.
	if report := os.Getenv(priorityReportEnv); report != "" && priorityReportChild != nil {
		priorityReportChild(report)
	}
	// Device keys stay independent of the host's GPUs.
	gpuid.Use(gpuid.Empty())
	statfsFreeSpace = stagingFreeSpace
	stagingFreeSpace = func(string) (uint64, uint64, error) { return 1 << 40, 1 << 41, nil }
	// Tests stall reads on purpose; they need not wait long to call one stuck.
	stagingAbandonGrace = 100 * time.Millisecond
	os.Exit(m.Run())
}

// priorityReportEnv names the report file when this test binary runs as the
// FFmpeg stand-in of a priority test; priorityReportChild, set on Linux,
// writes it and exits.
const priorityReportEnv = "VELVET_TEST_PRIORITY_REPORT"

var priorityReportChild func(report string)

// statfsFreeSpace is the real stagingFreeSpace, kept before TestMain fakes it.
var statfsFreeSpace func(string) (uint64, uint64, error)

func TestStagingFreeSpaceReadsTheFilesystem(t *testing.T) {
	available, total, err := statfsFreeSpace(t.TempDir())
	if err != nil || total == 0 || available > total {
		t.Fatalf("free space = %d of %d, %v", available, total, err)
	}
}

// proofFixture is a 1 MiB source cataloged with its true SHA-256, size and
// modification time, so the job's own source check passes without reading
// it and only the proof reads the whole file.
type proofFixture struct {
	root, path, digest, persistent string
	location                       storage.InspectionLocation
}

func newProofFixture(t *testing.T) proofFixture {
	t.Helper()
	// The service resolves symlinks (macOS's /var is /private/var), so the
	// fixture's path is canonical for tests that match on it.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "scene.mp4")
	contents := []byte(strings.Repeat("velvet media bytes ", 1<<16)[:1<<20])
	if err := os.WriteFile(path, contents, 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(contents)
	persistent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return proofFixture{root: root, path: path, digest: hex.EncodeToString(digest[:]), persistent: persistent,
		location: storage.InspectionLocation{SourceRoot: root, RelativePath: "scene.mp4", Size: info.Size(),
			ModifiedAt: info.ModTime()}}
}

func (fixture proofFixture) run(t *testing.T, probe string, generator Generator, digest string) *generatedAssetRepositoryStub {
	t.Helper()
	return fixture.runWith(context.Background(), t, probe, generator, digest)
}

func (fixture proofFixture) runWith(ctx context.Context, t *testing.T, probe string, generator Generator,
	digest string) *generatedAssetRepositoryStub {
	t.Helper()
	repository := &generatedAssetRepositoryStub{work: storage.GeneratedAssetWork{
		Asset: storage.GeneratedAsset{ID: "fingerprint-asset", BlobID: "blob-1", Type: "perceptual_fingerprint",
			GeneratorVersion: perceptualFingerprintVersion, Parameters: []byte(`{"durationMS":60000,"intervalMs":10000}`)},
		Locations:    []storage.InspectionLocation{fixture.location},
		StorageKey:   "fingerprint-asset.json",
		SourceSHA256: digest,
	}}
	service := NewWithGenerator(repository, Config{PersistentRoot: fixture.persistent, RuntimeRoot: t.TempDir(),
		FFprobePath: probe}, generator)
	_, _ = service.Run(ctx, "fingerprint-asset", "job-1")
	return repository
}

// service is a fingerprint service on the fixture's persistent root, for
// calling the proof directly.
func (fixture proofFixture) service(t *testing.T) *Service {
	t.Helper()
	return NewWithGenerator(&generatedAssetRepositoryStub{}, Config{PersistentRoot: fixture.persistent,
		RuntimeRoot: t.TempDir()}, generatedAssetGeneratorStub{err: errors.New("the generator must not run")})
}

// staged lists the snapshots in the fixture's staging directory, across
// every process subdirectory; lock files are not snapshots.
func (fixture proofFixture) staged(t *testing.T) []string {
	t.Helper()
	names := []string{}
	matches, err := filepath.Glob(filepath.Join(fixture.persistent, sourceStagingDir, stagingProcessPrefix+"*",
		sourceStagingPrefix+"*"))
	if err != nil {
		t.Fatal(err)
	}
	for _, match := range matches {
		names = append(names, filepath.Base(match))
	}
	return names
}

// eventuallyEmpty waits for the staging directory to empty.
func (fixture proofFixture) eventuallyEmpty(t *testing.T, phase string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for len(fixture.staged(t)) > 0 {
		if time.Now().After(deadline) {
			t.Fatalf("%s: staging still holds %v", phase, fixture.staged(t))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// pathRejectingProbe rejects the cataloged path as invalid data and probes
// any other path (a verified snapshot) as a 10 s video.
func pathRejectingProbe(t *testing.T, rejected string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ffprobe")
	script := "#!/bin/sh\nfor argument do last=$argument; if [ \"$argument\" = -version ]; then echo 'ffprobe version 8.1.2'; exit 0; fi; done\n" +
		"if [ \"$last\" = '" + rejected + "' ]; then printf '%s' '{\"error\":{\"code\":-1094995529,\"string\":\"Invalid data found when processing input\"}}'; exit 1; fi\n" +
		"printf '%s' '{\"streams\":[{\"codec_type\":\"video\",\"codec_name\":\"h264\",\"width\":320,\"height\":180,\"disposition\":{\"default\":1}}],\"format\":{\"duration\":\"10.000000\"}}'\n"
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func fingerprintPayload(t *testing.T) []byte {
	t.Helper()
	payload, err := json.Marshal(perceptualFingerprintDocument{Version: perceptualFingerprintVersion,
		StashVideo: stashVideoFingerprintDocument{Algorithm: storage.FingerprintStashVideoPHash,
			AlgorithmVersion: storage.FingerprintPHashVersion, Value: "0123456789abcdef", DurationMS: 60_000}})
	if err != nil {
		t.Fatal(err)
	}
	return payload
}

func assertOperational(t *testing.T, repository *generatedAssetRepositoryStub, phase string) {
	t.Helper()
	if repository.failedAssetCode == "media_undecodable" || repository.failedAssetCode == "media_damaged" ||
		!repository.failed {
		t.Fatalf("%s: asset failed %t with %q, want a repairable operational failure", phase, repository.failed,
			repository.failedAssetCode)
	}
	if !storage.FingerprintFailureRepairable(repository.failedAssetCode) {
		t.Fatalf("%s: %q is not repairable, so the old pHash would be lost", phase, repository.failedAssetCode)
	}
}

// TestUndecodableNeedsTheWholeSourceProvenIntact rejects a probe as invalid
// data on a mount whose interior reads fail. Head and tail reads succeed;
// only reading every byte shows the source cannot be trusted, so the
// failure stays operational and the old pHash stays in use.
func TestUndecodableNeedsTheWholeSourceProvenIntact(t *testing.T) {
	invalid := fakeProbe(t, `{"error":{"code":-1094995529,"string":"Invalid data found when processing input"}}`)
	stub := generatedAssetGeneratorStub{err: errors.New("the generator must not run")}

	fixture := newProofFixture(t)
	useSourceOpener(t, (&flakyOpener{failAfter: 512 << 10}).open)
	assertOperational(t, fixture.run(t, invalid, stub, fixture.digest), "interior read failure")

	// Every byte reads, but they are not the cataloged blob's.
	useSourceOpener(t, func(path string) (io.ReadCloser, error) { return os.Open(path) })
	assertOperational(t, fixture.run(t, invalid, stub, strings.Repeat("0", 64)), "hash mismatch")

	// Every byte reads and matches, and a verified snapshot is rejected too:
	// the content is invalid.
	if repository := fixture.run(t, invalid, stub, fixture.digest); repository.failedAssetCode != "media_undecodable" {
		t.Fatalf("an intact source rejected again = %q, want media_undecodable", repository.failedAssetCode)
	}
}

// TestUndecodableNeedsTheFailureToReproduceOnIntactContent rejects only the
// mount path: the verified local snapshot probes fine, so the rejection was
// a read problem and the pHash is computed.
func TestUndecodableNeedsTheFailureToReproduceOnIntactContent(t *testing.T) {
	fixture := newProofFixture(t)
	probe := pathRejectingProbe(t, fixture.path)
	repository := fixture.run(t, probe, generatedAssetGeneratorStub{payload: fingerprintPayload(t), raw: true},
		fixture.digest)
	if repository.failed || !repository.completed {
		t.Fatalf("a rejection that does not reproduce on the snapshot: failed %t (%q), completed %t",
			repository.failed, repository.failedAssetCode, repository.completed)
	}
}

// TestUndecodableNeedsAVerifiedSnapshot: a failure counts against the
// content only when it reproduces on a verified snapshot. When no snapshot
// can be staged (the staging directory cannot be made, or there is no room
// for the source) the failure stays operational even though every byte of
// the source reads and matches, because what FFprobe and FFmpeg read from
// the mount was never proven to be those bytes.
func TestUndecodableNeedsAVerifiedSnapshot(t *testing.T) {
	invalid := fakeProbe(t, `{"error":{"code":-1094995529,"string":"Invalid data found when processing input"}}`)
	stub := generatedAssetGeneratorStub{err: errors.New("the generator must not run")}

	fixture := newProofFixture(t)
	if err := os.WriteFile(filepath.Join(fixture.persistent, sourceStagingDir), []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	assertOperational(t, fixture.run(t, invalid, stub, fixture.digest), "probe rejected, no staging directory")
	calls := 0
	repository := fixture.run(t, "", flakyDecodeGenerator{calls: &calls, payload: fingerprintPayload(t), failures: 2},
		fixture.digest)
	assertOperational(t, repository, "decode failed, no staging directory")
	if calls != 1 {
		t.Fatalf("decoded %d times, want no reproduction on the mount", calls)
	}

	// No room: the source is not even read.
	fixture = newProofFixture(t)
	opener := &flakyOpener{failOpens: map[int64]bool{-1: true}}
	useSourceOpener(t, opener.open)
	useStagingSpace(t, stagingMargin(64<<30)+512<<10, 64<<30)
	assertOperational(t, fixture.run(t, invalid, stub, fixture.digest), "probe rejected, no room to stage")
	if opener.opens.Load() != 0 || len(fixture.staged(t)) != 0 {
		t.Fatalf("with no room the source was opened %d times and staging holds %v", opener.opens.Load(), fixture.staged(t))
	}
}

// growingReader serves a file followed by extra bytes, as a source that
// grows after it was measured.
type growingReader struct {
	io.Reader
	file *os.File
}

func (reader growingReader) Close() error { return reader.file.Close() }

// TestSnapshotStaysWithinItsRoom: the room is the staging filesystem's free
// space less a margin, the bytes actually copied may not exceed it, and only
// one snapshot is held at a time.
func TestSnapshotStaysWithinItsRoom(t *testing.T) {
	for _, test := range []struct{ total, margin uint64 }{
		{10 << 30, 2 << 30}, {100 << 30, 5 << 30}, {1 << 40, 16 << 30},
	} {
		if got := stagingMargin(test.total); got != test.margin {
			t.Fatalf("margin on %d bytes = %d, want %d", test.total, got, test.margin)
		}
	}

	// A source measured at 1 MiB that grows to 3 MiB while it is copied into
	// 2 MiB of room is abandoned, and its partial snapshot removed.
	fixture := newProofFixture(t)
	useStagingSpace(t, stagingMargin(64<<30)+2<<20, 64<<30)
	useSourceOpener(t, func(path string) (io.ReadCloser, error) {
		file, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		return growingReader{Reader: io.MultiReader(file, strings.NewReader(strings.Repeat("x", 2<<20))), file: file}, nil
	})
	_, err := fixture.service(t).prepareReproduction(context.Background(), fixture.location, fixture.path, fixture.digest)
	if !errors.Is(err, errSourceUnproven) {
		t.Fatalf("a source that outgrows its room = %v, want unproven", err)
	}
	fixture.eventuallyEmpty(t, "outgrown snapshot")

	// One snapshot at a time: a second proof waits, and gives up with its
	// context without opening the source.
	fixture = newProofFixture(t)
	useStagingSpace(t, 1<<40, 1<<41)
	release, opened := make(chan struct{}), make(chan struct{}, 4)
	var opens atomic.Int64
	useSourceOpener(t, func(path string) (io.ReadCloser, error) {
		file, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		opens.Add(1)
		opened <- struct{}{}
		return &gatedReader{file: file, gate: release}, nil
	})
	service := fixture.service(t)
	first := make(chan error, 1)
	go func() {
		reproduction, err := service.prepareReproduction(context.Background(), fixture.location, fixture.path, fixture.digest)
		if err == nil {
			reproduction.cleanup()
		}
		first <- err
	}()
	<-opened
	waiting, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := service.prepareReproduction(waiting, fixture.location, fixture.path, fixture.digest); !errors.Is(err, errSourceUnproven) {
		t.Fatalf("a second concurrent proof = %v, want it to give up unproven", err)
	}
	if opens.Load() != 1 {
		t.Fatalf("the source was opened %d times while one snapshot was held", opens.Load())
	}
	close(release)
	if err := <-first; err != nil {
		t.Fatalf("the first proof = %v", err)
	}
	fixture.eventuallyEmpty(t, "after the first proof")
}

// gatedReader holds every read until gate closes.
type gatedReader struct {
	file *os.File
	gate chan struct{}
}

func (reader *gatedReader) Read(buffer []byte) (int, error) {
	<-reader.gate
	return reader.file.Read(buffer)
}

func (reader *gatedReader) Close() error { return reader.file.Close() }

// stalledReader is a read stuck on a hung NFS or FUSE mount. Its Read
// returns only when the test releases it, or, when closeUnblocks, when the
// reader is closed. It records the Close.
type stalledReader struct {
	closeUnblocks bool
	closed        chan struct{}
	release       chan struct{}
	once          sync.Once
	// entered, when set, closes as the first Read blocks.
	entered     chan struct{}
	enteredOnce sync.Once
}

func (reader *stalledReader) Read([]byte) (int, error) {
	if reader.entered != nil {
		reader.enteredOnce.Do(func() { close(reader.entered) })
	}
	if reader.closeUnblocks {
		select {
		case <-reader.closed:
		case <-reader.release:
		}
	} else {
		<-reader.release
	}
	return 0, errors.New("read /mnt/media/scene.mp4: stale file handle")
}

func (reader *stalledReader) Close() error {
	reader.once.Do(func() { close(reader.closed) })
	return nil
}

// TestSourceProofIsInterruptible stalls the proof read and cancels the job.
// The proof returns at once; the source is closed, and the partial snapshot
// is removed and the staging slot freed once the stalled read returns.
func TestSourceProofIsInterruptible(t *testing.T) {
	for _, closeUnblocks := range []bool{true, false} {
		fixture := newProofFixture(t)
		started := make(chan struct{})
		reader := &stalledReader{closeUnblocks: closeUnblocks, closed: make(chan struct{}), release: make(chan struct{}),
			entered: started}
		useSourceOpener(t, func(string) (io.ReadCloser, error) { return reader, nil })
		service := fixture.service(t)
		ctx, cancel := context.WithCancel(context.Background())
		result := make(chan error, 1)
		go func() {
			_, err := service.prepareReproduction(ctx, fixture.location, fixture.path, fixture.digest)
			result <- err
		}()
		<-started
		cancel()
		select {
		case err := <-result:
			if !errors.Is(err, errSourceUnproven) || !errors.Is(err, context.Canceled) {
				t.Fatalf("closeUnblocks=%t: interrupted proof = %v, want unproven and canceled", closeUnblocks, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("closeUnblocks=%t: the proof did not return after cancellation", closeUnblocks)
		}
		select {
		case <-reader.closed:
		case <-time.After(5 * time.Second):
			t.Fatalf("closeUnblocks=%t: the stalled source was never closed", closeUnblocks)
		}
		close(reader.release)
		fixture.eventuallyEmpty(t, "after the stalled read returned")
		useSourceOpener(t, func(path string) (io.ReadCloser, error) { return os.Open(path) })
		reproduction, err := service.prepareReproduction(context.Background(), fixture.location, fixture.path, fixture.digest)
		if err != nil {
			t.Fatalf("closeUnblocks=%t: a proof after the stalled one = %v, want the slot free", closeUnblocks, err)
		}
		reproduction.cleanup()
	}
}

// TestDecodeFailureOnAFlakyMountKeepsTheOldPHash fails a decode the way a
// short read does ("moov atom not found") while the mount also fails an
// interior read of the proof.
func TestDecodeFailureOnAFlakyMountKeepsTheOldPHash(t *testing.T) {
	fixture := newProofFixture(t)
	useSourceOpener(t, (&flakyOpener{failAfter: 300 << 10}).open)
	calls := 0
	repository := fixture.run(t, "", flakyDecodeGenerator{calls: &calls, payload: fingerprintPayload(t), failures: 2},
		fixture.digest)
	assertOperational(t, repository, "decode failure on a flaky mount")
	if calls != 1 {
		t.Fatalf("decoded %d times, want no reproduction before the source is proven", calls)
	}
	// Proven intact and reproduced: undecodable.
	useSourceOpener(t, func(path string) (io.ReadCloser, error) { return os.Open(path) })
	calls = 0
	repository = fixture.run(t, "", flakyDecodeGenerator{calls: &calls, payload: fingerprintPayload(t), failures: 2},
		fixture.digest)
	if repository.failedAssetCode != "media_undecodable" || calls != 2 {
		t.Fatalf("an intact source whose decode fails twice = %q after %d decodes, want media_undecodable",
			repository.failedAssetCode, calls)
	}
}

// recordingGenerator records every input it decodes and fails those fail
// rejects; the rest get the payload.
type recordingGenerator struct {
	inputs  *[]string
	fail    func(input string) error
	payload []byte
}

func (generator recordingGenerator) Generate(_ context.Context, input, output string, _ GenerateThumbnailParams) error {
	*generator.inputs = append(*generator.inputs, input)
	if err := generator.fail(input); err != nil {
		return err
	}
	return os.WriteFile(output, generator.payload, 0o600)
}

func (fixture proofFixture) isSnapshot(path string) bool {
	return filepath.Dir(filepath.Dir(path)) == filepath.Join(fixture.persistent, sourceStagingDir) &&
		strings.HasPrefix(filepath.Base(filepath.Dir(path)), stagingProcessPrefix) &&
		strings.HasPrefix(filepath.Base(path), sourceStagingPrefix)
}

// TestDamageNeedsToReproduceOnTheSnapshot holds media_damaged, from a
// frame grab or the thread-variance check, to the rule media_undecodable
// follows: it is final only when it reproduces on the verified snapshot. A
// short read that truncates an HEVC packet logs bitstream damage, so damage
// seen on the mount alone proves nothing about the content.
func TestDamageNeedsToReproduceOnTheSnapshot(t *testing.T) {
	grab := fmt.Errorf("decode Stash pHash frame 3: %w: decoder error within the GOP decoded for the sample at 371.363s: [hevc] Invalid NAL unit size", errMediaDamaged)
	threads := fmt.Errorf("%w: the frame decoded for the sample at 972.143s differs between one and the default number of decoder threads", errMediaDamaged)
	for _, damage := range []error{grab, threads} {
		// Damage on the mount only: the snapshot decodes, and its value is stored.
		fixture := newProofFixture(t)
		var inputs []string
		mountOnly := recordingGenerator{inputs: &inputs, payload: fingerprintPayload(t), fail: func(input string) error {
			if input == fixture.path {
				return damage
			}
			return nil
		}}
		repository := fixture.run(t, "", mountOnly, fixture.digest)
		if !repository.completed || repository.failed || len(inputs) != 2 || !fixture.isSnapshot(inputs[1]) {
			t.Fatalf("%v on the mount only: completed %t, failed %q, decoded %v", damage, repository.completed,
				repository.failedAssetCode, inputs)
		}
		fixture.eventuallyEmpty(t, "after a recovered damage report")

		everywhere := func(string) error { return damage }
		// The proof read fails: operational, and no reproduction.
		inputs = nil
		useSourceOpener(t, (&flakyOpener{failAfter: 300 << 10}).open)
		repository = fixture.run(t, "", recordingGenerator{inputs: &inputs, fail: everywhere}, fixture.digest)
		assertOperational(t, repository, "damage on a mount whose proof read fails")
		if len(inputs) != 1 {
			t.Fatalf("decoded %v, want no reproduction before the source is proven", inputs)
		}
		// Proven intact and reproduced on the snapshot: final.
		inputs = nil
		useSourceOpener(t, func(path string) (io.ReadCloser, error) { return os.Open(path) })
		repository = fixture.run(t, "", recordingGenerator{inputs: &inputs, fail: everywhere}, fixture.digest)
		if repository.failedAssetCode != "media_damaged" || len(inputs) != 2 || !fixture.isSnapshot(inputs[1]) {
			t.Fatalf("%v reproduced on the snapshot = %q after %v, want media_damaged", damage,
				repository.failedAssetCode, inputs)
		}
	}

	// A decode failure whose reproduction on the snapshot reports damage is
	// final damage: the reproduction ran on proven bytes.
	fixture := newProofFixture(t)
	var inputs []string
	repository := fixture.run(t, "", recordingGenerator{inputs: &inputs, fail: func(input string) error {
		if input == fixture.path {
			return errors.New("moov atom not found")
		}
		return grab
	}}, fixture.digest)
	if repository.failedAssetCode != "media_damaged" || len(inputs) != 2 {
		t.Fatalf("a decode failure reproduced as damage = %q after %v, want media_damaged", repository.failedAssetCode, inputs)
	}
}

// TestARecoveredProbeHashesTheVerifiedSnapshot: FFprobe rejects the mount
// path and accepts the verified snapshot, so the pHash is computed from the
// snapshot (the cataloged bytes) rather than from the mount that just
// failed, and the snapshot is removed afterwards.
func TestARecoveredProbeHashesTheVerifiedSnapshot(t *testing.T) {
	fixture := newProofFixture(t)
	var inputs []string
	repository := fixture.run(t, pathRejectingProbe(t, fixture.path), recordingGenerator{inputs: &inputs,
		payload: fingerprintPayload(t), fail: func(string) error { return nil }}, fixture.digest)
	if !repository.completed || len(inputs) != 1 || !fixture.isSnapshot(inputs[0]) {
		t.Fatalf("after a probe that recovered on the snapshot: completed %t (%q), decoded %v, want the snapshot",
			repository.completed, repository.failedAssetCode, inputs)
	}
	fixture.eventuallyEmpty(t, "after hashing the snapshot")
}

// TestAStuckProofReadFreesItsSlot: a read that Close cannot wake (an
// uninterruptible Ceph or NFS read) gives up the staging slot when the proof
// is abandoned, so later proofs still run; abandoned reads count against a
// small cap, past which staging is refused until one returns.
func TestAStuckProofReadFreesItsSlot(t *testing.T) {
	fixture := newProofFixture(t)
	service := fixture.service(t)
	var stuck []*stalledReader
	abandon := func() {
		t.Helper()
		started := make(chan struct{})
		reader := &stalledReader{closed: make(chan struct{}), release: make(chan struct{}), entered: started}
		useSourceOpener(t, func(string) (io.ReadCloser, error) { return reader, nil })
		ctx, cancel := context.WithCancel(context.Background())
		result := make(chan error, 1)
		go func() {
			_, err := service.prepareReproduction(ctx, fixture.location, fixture.path, fixture.digest)
			result <- err
		}()
		<-started
		cancel()
		if err := <-result; !errors.Is(err, context.Canceled) {
			t.Fatalf("abandoned proof = %v", err)
		}
		stuck = append(stuck, reader)
	}
	opens := 0
	intact := func(path string) (io.ReadCloser, error) {
		opens++
		return os.Open(path)
	}
	prove := func() error {
		useSourceOpener(t, intact)
		reproduction, err := service.prepareReproduction(context.Background(), fixture.location, fixture.path, fixture.digest)
		if err == nil {
			reproduction.cleanup()
		}
		return err
	}
	// Below the cap each abandoned read leaves staging open.
	for range stagingAbandonedLimit - 1 {
		abandon()
		if err := prove(); err != nil {
			t.Fatalf("a proof beside %d stuck reads = %v, want the slot free", len(stuck), err)
		}
	}
	// At the cap staging is refused, without reading the source.
	abandon()
	opens = 0
	if err := prove(); !errors.Is(err, errSourceUnproven) || opens != 0 {
		t.Fatalf("a proof beside %d stuck reads = %v after %d opens, want it refused unread", len(stuck), err, opens)
	}
	close(stuck[0].release)
	deadline := time.Now().Add(5 * time.Second)
	for prove() != nil {
		if time.Now().After(deadline) {
			t.Fatal("staging stayed refused after a stuck read returned")
		}
		time.Sleep(10 * time.Millisecond)
	}
	for _, reader := range stuck[1:] {
		close(reader.release)
	}
	fixture.eventuallyEmpty(t, "after every stuck read returned")
}

// TestCancelDuringTheProofIsACancellation cancels the job while a decode
// failure's proof is reading the source: the asset is canceled, not
// failed as source_unavailable.
func TestCancelDuringTheProofIsACancellation(t *testing.T) {
	fixture := newProofFixture(t)
	started := make(chan struct{})
	reader := &stalledReader{closeUnblocks: true, closed: make(chan struct{}), release: make(chan struct{}), entered: started}
	defer close(reader.release)
	useSourceOpener(t, func(string) (io.ReadCloser, error) { return reader, nil })
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-started
		cancel()
	}()
	calls := 0
	repository := fixture.runWith(ctx, t, "", flakyDecodeGenerator{calls: &calls, payload: fingerprintPayload(t), failures: 2},
		fixture.digest)
	if !repository.cancelled || repository.failedAssetCode != "" {
		t.Fatalf("a cancel during the proof: canceled %t, failed %q", repository.cancelled, repository.failedAssetCode)
	}
}

// durationProbe reports a 10 s source for the mount path, as a probe that
// read the source incompletely would, and the true 60 s for any other path.
func durationProbe(t *testing.T, mount string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ffprobe")
	stream := `{"streams":[{"codec_type":"video","codec_name":"h264","width":320,"height":180,"disposition":{"default":1}}],"format":{"duration":"%s"}}`
	script := "#!/bin/sh\nfor argument do last=$argument; if [ \"$argument\" = -version ]; then echo 'ffprobe version 8.1.2'; exit 0; fi; done\n" +
		"if [ \"$last\" = '" + mount + "' ]; then printf '%s' '" + fmt.Sprintf(stream, "10.000000") + "'; exit 0; fi\n" +
		"printf '%s' '" + fmt.Sprintf(stream, "60.000000") + "'\n"
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

// sourceRecordingGenerator records, per decode, the input and the Stash
// duration it was handed (-1 when it was left to probe for itself), and
// reports damage on the mount path.
type sourceRecordingGenerator struct {
	mount   string
	seen    *[]string
	payload []byte
}

func (generator sourceRecordingGenerator) Generate(_ context.Context, input, output string, params GenerateThumbnailParams) error {
	duration := -1.0
	if params.stashSource != nil {
		duration = params.stashSource.duration
	}
	*generator.seen = append(*generator.seen, fmt.Sprintf("%s=%g", filepath.Base(filepath.Dir(input)), duration))
	if input == generator.mount {
		return fmt.Errorf("%w: decoder error within the GOP decoded for the sample at 3.000s: Invalid NAL unit size", errMediaDamaged)
	}
	return os.WriteFile(output, generator.payload, 0o600)
}

// TestSnapshotGenerationUsesTheSnapshotProbe: the mount's probe succeeded
// but read the source incompletely (10 s of 60 s), and the decode on the
// mount reported damage. The reproduction on the verified snapshot is
// sampled from the snapshot's own probe (60 s), never the mount's, so the
// stored value is Stash's for the cataloged bytes. With no FFprobe
// configured the generator probes the snapshot itself.
func TestSnapshotGenerationUsesTheSnapshotProbe(t *testing.T) {
	for _, probed := range []bool{true, false} {
		fixture := newProofFixture(t)
		probe := ""
		if probed {
			probe = durationProbe(t, fixture.path)
		}
		var seen []string
		repository := fixture.run(t, probe, sourceRecordingGenerator{mount: fixture.path, seen: &seen,
			payload: fingerprintPayload(t)}, fixture.digest)
		mountDir := filepath.Base(filepath.Dir(fixture.path))
		want := []string{mountDir + "=10", "snapshot=60"}
		if !probed {
			want = []string{mountDir + "=-1", "snapshot=-1"}
		}
		if len(seen) == 2 && strings.HasPrefix(seen[1], stagingProcessPrefix) {
			seen[1] = "snapshot" + seen[1][strings.Index(seen[1], "="):]
		}
		if !repository.completed || strings.Join(seen, " ") != strings.Join(want, " ") {
			t.Fatalf("probed=%t: completed %t (%q), decodes %v, want %v", probed, repository.completed,
				repository.failedAssetCode, seen, want)
		}
	}
}
