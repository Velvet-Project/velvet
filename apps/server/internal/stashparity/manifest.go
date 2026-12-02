package stashparity

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"sort"
	"strings"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// Manifest records the Stash goldens for the committed parity fixtures.
type Manifest struct {
	Description string `json:"description"`
	// StashRelease is the Stash release the goldens came from. It is distinct
	// from the version string Velvet stores with each value.
	StashRelease string `json:"stashRelease"`
	// VelvetStoredVersions are the algorithm versions Velvet stores, such as
	// stash-v0.32.0-exact-v1 for the pHash recipe.
	VelvetStoredVersions map[string]string `json:"velvetStoredVersions"`
	// StashRuns holds one provenance record per platform the goldens were
	// produced on.
	StashRuns []StashProvenance `json:"stashRuns"`
	// PlatformNote explains why pHash goldens are kept per platform.
	PlatformNote     string          `json:"platformNote"`
	FixtureGenerator string          `json:"fixtureGenerator"`
	GoldenCommand    string          `json:"goldenCommand"`
	Fixtures         []GoldenFixture `json:"fixtures"`
}

// GoldenFixture is one fixture with the values Stash produced for it.
type GoldenFixture struct {
	File   string `json:"file"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	// Video is true when Stash accepted the file as a video scene.
	Video                bool    `json:"video"`
	StashDurationSeconds float64 `json:"stashDurationSeconds,omitempty"`
	OSHash               string  `json:"oshash,omitempty"`
	MD5                  string  `json:"md5,omitempty"`
	// PHash maps each Stash platform to its pHash written as Velvet stores it
	// (%016x); StashPHash holds Stash's own string for the same values.
	PHash      map[string]string `json:"phash,omitempty"`
	StashPHash map[string]string `json:"stashPhash,omitempty"`
	// StashError is Stash's refusal, for files it would not fingerprint.
	StashError string `json:"stashError,omitempty"`
}

// GoldenPlatform is the Stash platform whose pHash goldens apply to a Velvet
// build: the Linux image of the same CPU architecture.
func GoldenPlatform() string { return "linux/" + runtime.GOARCH }

// CurrentVelvetStoredVersions are the algorithm versions Velvet stores today.
func CurrentVelvetStoredVersions() map[string]string {
	return map[string]string{
		string(storage.FingerprintOSHash):          storage.FingerprintOSHashVersion,
		string(storage.FingerprintMD5):             storage.FingerprintMD5Version,
		string(storage.FingerprintStashVideoPHash): storage.FingerprintPHashVersion,
	}
}

// LoadManifest reads a golden manifest.
func LoadManifest(path string) (Manifest, error) {
	payload, err := os.ReadFile(path)
	if err != nil {
		return Manifest{}, err
	}
	var manifest Manifest
	if err := json.Unmarshal(payload, &manifest); err != nil {
		return Manifest{}, fmt.Errorf("decode golden manifest: %w", err)
	}
	return manifest, nil
}

const platformNote = "Stash's own pHash differs between its linux/amd64 and linux/arm64 images for some " +
	"fixtures: FFmpeg's frame scaling and pixel conversion are not bit-exact across CPU architectures, so the " +
	"decoded 160 px frames differ before hashing. Byte hashes must agree on every platform; pHash goldens are " +
	"recorded per platform and Velvet is held to Stash on its own architecture."

// BuildManifest turns Stash runs over the fixture directory into goldens.
// Every run must agree on everything but the pHash, which is recorded per
// platform. SHA-256 is computed here with the standard library, independent
// of Velvet's scanner.
func BuildManifest(fixtureDir string, runs []StashRun) (Manifest, error) {
	if len(runs) == 0 {
		return Manifest{}, errors.New("at least one Stash run is required")
	}
	for _, run := range runs[1:] {
		if disagreement := platformDisagreements(runs[0], run); disagreement != "" {
			return Manifest{}, fmt.Errorf("Stash on %s disagrees with Stash on %s beyond pHash; refusing to record goldens:%s",
				run.Provenance.Platform, runs[0].Provenance.Platform, disagreement)
		}
	}
	manifest := Manifest{
		Description: "Stash fingerprint goldens for the synthetic, rights-cleared parity fixtures. " +
			"Every value was produced by the pinned Stash container, never by Velvet.",
		StashRelease: runs[0].Provenance.Release, VelvetStoredVersions: CurrentVelvetStoredVersions(),
		PlatformNote:     platformNote,
		FixtureGenerator: "scripts/stash-parity/generate-fixtures.sh internal/stashparity/testdata/fixtures",
		GoldenCommand: "go run ./cmd/velvet-stash-parity goldens -fixtures internal/stashparity/testdata/fixtures " +
			"-manifest internal/stashparity/testdata/manifest.json",
	}
	for _, run := range runs {
		manifest.StashRuns = append(manifest.StashRuns, run.Provenance)
	}
	rejected := map[string]string{}
	for _, rejection := range runs[0].Rejected {
		rejected[rejection.RelativePath] = rejection.Error
	}
	entries, err := os.ReadDir(fixtureDir)
	if err != nil {
		return Manifest{}, err
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			continue
		}
		digest, size, err := sha256File(filepath.Join(fixtureDir, entry.Name()))
		if err != nil {
			return Manifest{}, err
		}
		fixture := GoldenFixture{File: entry.Name(), Size: size, SHA256: digest}
		for _, run := range runs {
			file, ok := run.file(entry.Name())
			if !ok {
				continue
			}
			if file.Size != size {
				return Manifest{}, fmt.Errorf("Stash saw %s as %d bytes, not %d", entry.Name(), file.Size, size)
			}
			fixture.Video, fixture.StashDurationSeconds = true, file.DurationSeconds
			fixture.OSHash, fixture.MD5 = file.OSHash, file.MD5
			if file.PHash != "" {
				if fixture.PHash == nil {
					fixture.PHash, fixture.StashPHash = map[string]string{}, map[string]string{}
				}
				fixture.PHash[run.Provenance.Platform] = file.PHashHex16
				fixture.StashPHash[run.Provenance.Platform] = file.PHash
			}
		}
		if !fixture.Video {
			message, ok := rejected[entry.Name()]
			if !ok {
				return Manifest{}, fmt.Errorf("Stash neither fingerprinted nor rejected %s", entry.Name())
			}
			fixture.StashError = message
		}
		manifest.Fixtures = append(manifest.Fixtures, fixture)
	}
	sort.Slice(manifest.Fixtures, func(i, j int) bool { return manifest.Fixtures[i].File < manifest.Fixtures[j].File })
	return manifest, nil
}

func (run StashRun) file(relativePath string) (StashFile, bool) {
	for _, file := range run.Files {
		if file.RelativePath == relativePath {
			return file, true
		}
	}
	return StashFile{}, false
}

// platformDisagreements lists every value other than the pHash that two Stash
// runs disagree on, or "" when they agree.
func platformDisagreements(first, second StashRun) string {
	withoutPHash := func(files []StashFile) []StashFile {
		result := make([]StashFile, len(files))
		for index, file := range files {
			file.PHash, file.PHashHex16 = "", ""
			result[index] = file
		}
		return result
	}
	var lines []string
	if left, right := withoutPHash(first.Files), withoutPHash(second.Files); !reflect.DeepEqual(left, right) {
		lines = append(lines, fmt.Sprintf("files: %s %+v, %s %+v", first.Provenance.Platform, left,
			second.Provenance.Platform, right))
	}
	if !reflect.DeepEqual(first.Rejected, second.Rejected) {
		lines = append(lines, fmt.Sprintf("rejections: %s %+v, %s %+v", first.Provenance.Platform, first.Rejected,
			second.Provenance.Platform, second.Rejected))
	}
	if len(lines) == 0 {
		return ""
	}
	return "\n  " + strings.Join(lines, "\n  ")
}

func sha256File(path string) (string, int64, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer file.Close()
	digest := sha256.New()
	size, err := io.Copy(digest, file)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(digest.Sum(nil)), size, nil
}

// ffmpegReleasePattern reads the release line (major.minor) from an FFmpeg
// version line or tag, such as "ffmpeg version 8.1.3 ..." or "n8.1.3-27-g...".
var ffmpegReleasePattern = regexp.MustCompile(`(?:^|version |\s)n?(\d+)\.(\d+)(?:\.\d+)?(?:\s|-|$)`)

// FFmpegRelease is the release line of an FFmpeg version, such as "8.1"; a
// build without one (a git snapshot) has none.
func FFmpegRelease(version string) (string, bool) {
	match := ffmpegReleasePattern.FindStringSubmatch(strings.TrimSpace(version))
	if match == nil {
		return "", false
	}
	return match[1] + "." + match[2], true
}

// StashFFmpegRelease is the FFmpeg release line Stash used for every golden
// run: Stash's FFmpeg is the reference the goldens hold Velvet to.
func (manifest Manifest) StashFFmpegRelease() (string, error) {
	release := ""
	for _, run := range manifest.StashRuns {
		line, ok := FFmpegRelease(run.FFmpegVersion)
		if !ok {
			return "", fmt.Errorf("stash run %s has no FFmpeg release in %q", run.Platform, run.FFmpegVersion)
		}
		if release != "" && line != release {
			return "", fmt.Errorf("stash runs used FFmpeg %s and %s", release, line)
		}
		release = line
	}
	if release == "" {
		return "", errors.New("the manifest records no Stash FFmpeg")
	}
	return release, nil
}
