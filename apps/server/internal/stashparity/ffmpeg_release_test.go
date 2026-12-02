package stashparity_test

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/stashparity"
)

func TestFFmpegReleaseReadsTheReleaseLine(t *testing.T) {
	for line, want := range map[string]string{
		"ffmpeg version 8.1.3 Copyright (c) 2000-2026 the FFmpeg developers":                 "8.1",
		"ffmpeg version n8.1.3-27-g8dca1586f4 Copyright (c) 2000-2026 the FFmpeg developers": "8.1",
		"n8.1.3-27-g8dca1586f4": "8.1",
		"ffmpeg version 9.1 Copyright (c) 2000-2026 the FFmpeg developers": "9.1",
		"ffmpeg version N-118000-gabcdef":                                  "",
	} {
		if got, _ := stashparity.FFmpegRelease(line); got != want {
			t.Fatalf("FFmpegRelease(%q) = %q; want %q", line, got, want)
		}
	}
}

// Stash's FFmpeg is the golden one: the FFmpeg Velvet bundles is on the
// release line Stash shipped when the goldens were recorded, so FFmpeg moves
// only with Stash (and new goldens).
func TestTheBundledFFmpegIsOnStashsReleaseLine(t *testing.T) {
	stash, err := loadManifestRelease(t)
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile("../buildinfo/ffmpeg.lock.json")
	if err != nil {
		t.Fatal(err)
	}
	var lock struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(body, &lock); err != nil {
		t.Fatal(err)
	}
	bundled, ok := stashparity.FFmpegRelease(lock.Version)
	if !ok || bundled != stash {
		t.Fatalf("bundled FFmpeg %s is on release line %q; Stash's goldens were made with %s", lock.Version, bundled,
			stash)
	}
}

func loadManifestRelease(t *testing.T) (string, error) {
	t.Helper()
	manifest, err := stashparity.LoadManifest(manifestPath)
	if err != nil {
		return "", err
	}
	return manifest.StashFFmpegRelease()
}
