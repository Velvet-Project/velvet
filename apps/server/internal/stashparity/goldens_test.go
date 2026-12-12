package stashparity_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/fingerprint"
	"github.com/Velvet-Project/velvet-server/internal/generatedassets"
	"github.com/Velvet-Project/velvet-server/internal/hwgraph"
	"github.com/Velvet-Project/velvet-server/internal/stashparity"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"
)

const (
	fixtureDir   = "testdata/fixtures"
	manifestPath = "testdata/manifest.json"
	// requireHardwareEnv makes the hardware check fail, not skip, when the
	// host has no hardware pHash decoder. Hardware lab runners set it.
	requireHardwareEnv = "VELVET_STASH_PARITY_REQUIRE_HARDWARE"
)

// mediaRuntime resolves the FFmpeg and FFprobe the goldens run with: the
// pinned VELVET_FFMPEG_PATH/VELVET_FFPROBE_PATH when set (CI sets them to the
// packaged release build), otherwise the ones on PATH. The goldens fail, never
// skip, without them.
func mediaRuntime(t *testing.T) (string, string) {
	t.Helper()
	resolve := func(env, name string) string {
		candidate := strings.TrimSpace(os.Getenv(env))
		if candidate == "" {
			candidate = name
			if runtime.GOOS == "darwin" && os.Getenv("VELVET_FFMPEG_PATH") == "" && os.Getenv("VELVET_FFPROBE_PATH") == "" {
				for _, root := range []string{"/opt/homebrew/opt/ffmpeg@8/bin", "/usr/local/opt/ffmpeg@8/bin"} {
					if _, err := exec.LookPath(filepath.Join(root, "ffmpeg")); err != nil {
						continue
					}
					if _, err := exec.LookPath(filepath.Join(root, "ffprobe")); err == nil {
						candidate = filepath.Join(root, name)
						break
					}
				}
			}
		}
		path, err := exec.LookPath(candidate)
		if err != nil {
			t.Fatalf("Stash parity goldens require %s (set %s or put it on PATH): %v", name, env, err)
		}
		return path
	}
	ffmpeg, ffprobe := resolve("VELVET_FFMPEG_PATH", "ffmpeg"), resolve("VELVET_FFPROBE_PATH", "ffprobe")
	version, err := exec.Command(ffmpeg, "-hide_banner", "-version").Output()
	if err != nil {
		t.Fatalf("run %s: %v", ffmpeg, err)
	}
	line := strings.SplitN(string(version), "\n", 2)[0]
	t.Logf("goldens run with %s (%s)", ffmpeg, line)
	// Stash's FFmpeg is the golden one: another release line decodes and scales
	// differently, and its pHashes would only look like a Velvet bug.
	stash, err := loadManifest(t).StashFFmpegRelease()
	if err != nil {
		t.Fatal(err)
	}
	if release, _ := stashparity.FFmpegRelease(line); release != stash {
		t.Fatalf("Stash parity goldens need FFmpeg %s, the release Stash's goldens were made with; %s is %q. "+
			"Set VELVET_FFMPEG_PATH and VELVET_FFPROBE_PATH (on macOS: brew install ffmpeg@%s)", stash, ffmpeg, line,
			strings.Split(stash, ".")[0])
	}
	return ffmpeg, ffprobe
}

func loadManifest(t *testing.T) stashparity.Manifest {
	t.Helper()
	manifest, err := stashparity.LoadManifest(manifestPath)
	if err != nil {
		t.Fatalf("load golden manifest: %v", err)
	}
	if manifest.StashRelease != stashparity.StashRelease {
		t.Fatalf("goldens are from Stash %s, but the pinned release is %s", manifest.StashRelease, stashparity.StashRelease)
	}
	if len(manifest.Fixtures) == 0 {
		t.Fatal("golden manifest has no fixtures")
	}
	return manifest
}

// TestStashParityManifestRecordsProvenance keeps the Stash release and
// Velvet's stored algorithm versions as separate, current strings.
func TestStashParityManifestRecordsProvenance(t *testing.T) {
	manifest := loadManifest(t)
	for algorithm, version := range stashparity.CurrentVelvetStoredVersions() {
		if manifest.VelvetStoredVersions[algorithm] != version {
			t.Fatalf("goldens recorded %s version %q, Velvet stores %q; regenerate the goldens",
				algorithm, manifest.VelvetStoredVersions[algorithm], version)
		}
	}
	if manifest.VelvetStoredVersions["phash"] == manifest.StashRelease {
		t.Fatal("the Stash release and Velvet's stored pHash version must be recorded separately")
	}
	platforms := map[string]bool{}
	for _, run := range manifest.StashRuns {
		if run.Release != manifest.StashRelease || run.ImageIndex != stashparity.StashImageIndex ||
			run.PlatformDigest != stashparity.StashPlatformDigests[run.Platform] || run.FFmpegVersion == "" ||
			run.Decoder == "" || run.DockerHost == "" {
			t.Fatalf("incomplete Stash provenance: %+v", run)
		}
		platforms[run.Platform] = true
	}
	for platform := range stashparity.StashPlatformDigests {
		if !platforms[platform] {
			t.Fatalf("goldens have no Stash run on %s", platform)
		}
	}
}

// TestStashParityFixturesAreTheBytesStashHashed proves the committed fixtures
// are unchanged since Stash hashed them.
func TestStashParityFixturesAreTheBytesStashHashed(t *testing.T) {
	manifest := loadManifest(t)
	entries, err := os.ReadDir(fixtureDir)
	if err != nil {
		t.Fatalf("list fixtures: %v", err)
	}
	if len(entries) != len(manifest.Fixtures) {
		t.Fatalf("%d fixture files but %d goldens", len(entries), len(manifest.Fixtures))
	}
	for _, fixture := range manifest.Fixtures {
		payload, err := os.ReadFile(filepath.Join(fixtureDir, fixture.File))
		if err != nil {
			t.Fatalf("read fixture: %v", err)
		}
		result, err := fingerprint.ComputeCheap(context.Background(), bytes.NewReader(payload), int64(len(payload)), true)
		if fixture.StashError == "" && err != nil {
			t.Fatalf("%s: compute cheap fingerprints: %v", fixture.File, err)
		}
		if int64(len(payload)) != fixture.Size || (err == nil && result.SHA256 != fixture.SHA256) {
			t.Fatalf("%s changed since Stash hashed it (size %d, sha256 %s); regenerate the goldens",
				fixture.File, len(payload), result.SHA256)
		}
	}
}

// TestComputeCheapMatchesStashOnEveryFixture holds the scanner's single byte
// pass to Stash: SHA-256, MD5, and the OpenSubtitles hash, and the
// standalone OpenSubtitlesHash, on every fixture. Files Stash refuses to
// OSHash must fail here as well.
func TestComputeCheapMatchesStashOnEveryFixture(t *testing.T) {
	for _, fixture := range loadManifest(t).Fixtures {
		t.Run(fixture.File, func(t *testing.T) {
			payload, err := os.ReadFile(filepath.Join(fixtureDir, fixture.File))
			if err != nil {
				t.Fatalf("read fixture: %v", err)
			}
			size := int64(len(payload))
			result, cheapErr := fingerprint.ComputeCheap(context.Background(), bytes.NewReader(payload), size, true)
			oshash, oshashErr := fingerprint.OpenSubtitlesHash(bytes.NewReader(payload), size)
			if fixture.StashError != "" {
				if !strings.Contains(fixture.StashError, "oshash") {
					t.Fatalf("Stash refused %s for a reason other than OSHash: %s", fixture.File, fixture.StashError)
				}
				if !errors.Is(cheapErr, fingerprint.ErrInvalidSize) || !errors.Is(oshashErr, fingerprint.ErrInvalidSize) {
					t.Fatalf("Stash refused OSHash (%s) but Velvet returned %v / %v", fixture.StashError, cheapErr, oshashErr)
				}
				return
			}
			if cheapErr != nil || oshashErr != nil {
				t.Fatalf("compute fingerprints: %v / %v", cheapErr, oshashErr)
			}
			if result.SHA256 != fixture.SHA256 {
				t.Errorf("SHA-256 = %s, golden %s", result.SHA256, fixture.SHA256)
			}
			if result.MD5 != fixture.MD5 {
				t.Errorf("MD5 = %s, Stash %s", result.MD5, fixture.MD5)
			}
			if result.OSHash != fixture.OSHash || oshash != fixture.OSHash {
				t.Errorf("OSHash = %s (ComputeCheap) / %s (OpenSubtitlesHash), Stash %s", result.OSHash, oshash, fixture.OSHash)
			}
		})
	}
}

// TestStoredFingerprintsMatchStash runs every video fixture through Velvet's
// production scanner, inspector, fingerprint request, pHash generator, and
// storage, and requires the stored algorithm, version, and value of each
// fingerprint to equal what Stash produced on this CPU architecture.
func TestStoredFingerprintsMatchStash(t *testing.T) {
	manifest := loadManifest(t)
	ffmpeg, ffprobe := mediaRuntime(t)
	run := runVelvetOnVideoFixtures(t, manifest, ffmpeg, ffprobe)
	if run.ScanStatus != string(storage.ScanJobCompleted) || run.ScanFailedFiles != 0 {
		t.Fatalf("scan ended %s with %d failed files: %s", run.ScanStatus, run.ScanFailedFiles, run.ScanError)
	}
	assertStoredGoldens(t, manifest, run)
}

// TestScannerRefusesFilesStashCannotOSHash keeps files of eight bytes or fewer
// out of the catalog, as Stash refuses them.
func TestScannerRefusesFilesStashCannotOSHash(t *testing.T) {
	manifest := loadManifest(t)
	ffmpeg, ffprobe := mediaRuntime(t)
	refused := 0
	for _, fixture := range manifest.Fixtures {
		if fixture.StashError == "" {
			continue
		}
		refused++
		// One subtest per fixture, so CI can require each fixture's pass.
		t.Run(fixture.File, func(t *testing.T) {
			root := t.TempDir()
			copyFixture(t, fixture.File, root)
			run, err := stashparity.RunVelvet(context.Background(), root, stashparity.VelvetConfig{
				FFmpegPath: ffmpeg, FFprobePath: ffprobe, DatabaseDSN: storagetest.DSN(t), WorkRoot: t.TempDir(),
				Timeout: 2 * time.Minute})
			if err != nil {
				t.Fatalf("run Velvet on %s: %v", fixture.File, err)
			}
			// TestComputeCheapMatchesStashOnEveryFixture asserts the cause,
			// fingerprint.ErrInvalidSize; the scan reports only a failed file.
			if run.ScanStatus != string(storage.ScanJobFailed) || run.ScanFailedFiles != 1 || len(run.Files) != 0 {
				t.Fatalf("Stash refused %s (%s) but Velvet scanned it: %+v", fixture.File, fixture.StashError, run)
			}
		})
	}
	if refused == 0 {
		t.Fatal("goldens have no fixture Stash refuses")
	}
}

// TestHardwarePHashDecodeMatchesStash is the end-to-end GPU-vs-CPU pHash
// guard (a pHash is always computed on the CPU).
// On a host with a sensed GPU, even a run pinned to that GPU in
// hardware verification, past the speed rule, decodes every pHash in
// software, and every stored value equals Stash's.
func TestHardwarePHashDecodeMatchesStash(t *testing.T) {
	manifest := loadManifest(t)
	ffmpeg, ffprobe := mediaRuntime(t)
	probe := generatedassets.New(nil, generatedassets.Config{FFmpegPath: ffmpeg, FFprobePath: ffprobe})
	devices, err := probe.MediaDevices(context.Background())
	if err != nil || len(devices) == 0 || devices[0].Backend == string(hwgraph.Software) {
		if os.Getenv(requireHardwareEnv) != "" {
			t.Fatalf("%s is set but this host has no sensed GPU: %+v, %v", requireHardwareEnv, devices, err)
		}
		t.Skipf("this host has no sensed GPU; set %s on hardware runners to require one", requireHardwareEnv)
	}
	if probe.FingerprintHardwareReady(context.Background()) {
		t.Fatal("fingerprint generation offers the GPU")
	}
	run := runVelvetPinned(t, manifest, ffmpeg, ffprobe, hwgraph.DeviceSelector{Backend: hwgraph.Backend(devices[0].Backend),
		Selector: devices[0].RuntimeSelector})
	if run.HardwareReady {
		t.Fatal("a pinned, hardware-verification run reports hardware pHash decoding ready")
	}
	assertStoredGoldens(t, manifest, run)
	for _, file := range run.Files {
		for _, attempt := range file.PHashAttempts {
			if attempt.Executor != "software" {
				t.Errorf("%s: a pHash attempt ran on %s", file.RelativePath, attempt.Executor)
			}
			if attempt.Status == string(storage.GeneratedAssetFailed) {
				t.Errorf("%s: %s pHash attempt failed (%s)", file.RelativePath, attempt.Executor, attempt.ErrorCode)
			}
		}
	}
}

func runVelvetOnVideoFixtures(t *testing.T, manifest stashparity.Manifest, ffmpeg, ffprobe string) stashparity.VelvetRun {
	t.Helper()
	return runVelvetPinned(t, manifest, ffmpeg, ffprobe, hwgraph.DeviceSelector{})
}

// runVelvetPinned runs the fixtures with background pHash decoding pinned to
// pin (none when zero), in hardware verification when pin names a device.
func runVelvetPinned(t *testing.T, manifest stashparity.Manifest, ffmpeg, ffprobe string,
	pin hwgraph.DeviceSelector) stashparity.VelvetRun {
	t.Helper()
	root := t.TempDir()
	for _, fixture := range manifest.Fixtures {
		if fixture.Video {
			copyFixture(t, fixture.File, root)
		}
	}
	run, err := stashparity.RunVelvet(context.Background(), root, stashparity.VelvetConfig{
		FFmpegPath: ffmpeg, FFprobePath: ffprobe, DatabaseDSN: storagetest.DSN(t), WorkRoot: t.TempDir(),
		Timeout: 5 * time.Minute, BackgroundDevice: pin, HardwareVerification: pin.Backend != ""})
	if err != nil {
		t.Fatalf("run Velvet pipeline: %v", err)
	}
	return run
}

func assertStoredGoldens(t *testing.T, manifest stashparity.Manifest, run stashparity.VelvetRun) {
	t.Helper()
	platform := stashparity.GoldenPlatform()
	files := map[string]stashparity.VelvetFile{}
	for _, file := range run.Files {
		files[file.RelativePath] = file
	}
	checked := 0
	for _, fixture := range manifest.Fixtures {
		if !fixture.Video {
			continue
		}
		checked++
		// One subtest per fixture, so CI can require each fixture's pass.
		t.Run(fixture.File, func(t *testing.T) {
			file, ok := files[fixture.File]
			if !ok {
				t.Errorf("%s: Velvet did not catalog a file Stash fingerprinted", fixture.File)
				return
			}
			if file.SHA256 != fixture.SHA256 || file.Size != fixture.Size {
				t.Errorf("%s: stored blob %s (%d bytes), golden %s (%d bytes)", fixture.File, file.SHA256, file.Size,
					fixture.SHA256, fixture.Size)
			}
			phash, ok := fixture.PHash[platform]
			if !ok {
				t.Errorf("%s: no Stash pHash golden for %s", fixture.File, platform)
				return
			}
			for _, want := range []stashparity.StoredFingerprint{
				{Algorithm: string(storage.FingerprintOSHash), Version: storage.FingerprintOSHashVersion, Value: fixture.OSHash},
				{Algorithm: string(storage.FingerprintMD5), Version: storage.FingerprintMD5Version, Value: fixture.MD5},
				{Algorithm: string(storage.FingerprintStashVideoPHash), Version: storage.FingerprintPHashVersion, Value: phash},
			} {
				got, found := file.Fingerprint(storage.FingerprintAlgorithm(want.Algorithm))
				if !found {
					t.Errorf("PARITY %s: Velvet stored no %s %s (pHash error: %s); Stash %s %s",
						fixture.File, want.Algorithm, want.Version, file.PHashError, platform, want.Value)
					continue
				}
				if got.Value != want.Value {
					t.Errorf("PARITY %s: Velvet stored %s %s = %s; Stash %s %s produced %s",
						fixture.File, got.Algorithm, got.Version, got.Value, manifest.StashRelease, platform, want.Value)
				}
			}
		})
	}
	if checked == 0 {
		t.Fatal("goldens have no video fixtures")
	}
	if len(run.Files) != checked {
		t.Errorf("Velvet cataloged %d files, Stash fingerprinted %d", len(run.Files), checked)
	}
}

func copyFixture(t *testing.T, name, root string) {
	t.Helper()
	payload, err := os.ReadFile(filepath.Join(fixtureDir, name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	if err := os.WriteFile(filepath.Join(root, name), payload, 0o600); err != nil {
		t.Fatalf("stage fixture %s: %v", name, err)
	}
}
