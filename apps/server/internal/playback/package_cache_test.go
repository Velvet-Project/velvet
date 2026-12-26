package playback

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestCompletedPackageCacheRejectsIncompleteOrTruncatedPackages(t *testing.T) {
	service := &DeliveryService{config: DeliveryConfig{PersistentRoot: t.TempDir()}}
	raw := t.TempDir()
	if err := os.WriteFile(filepath.Join(raw, "media.m3u8"), []byte("#EXTM3U\n#EXT-X-ENDLIST\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(raw, "segment-000000.m4s"), []byte("complete segment"), 0o600); err != nil {
		t.Fatal(err)
	}
	key := strings.Repeat("a", 64)
	if err := service.cacheCompletedPackage(context.Background(), key, raw, nil); err != nil {
		t.Fatal(err)
	}
	root := service.cachedPackageRoot(key)
	if root == "" {
		t.Fatal("completed cache unavailable")
	}
	if err := os.WriteFile(filepath.Join(root, "segment-000000.m4s"), []byte("truncated"), 0o600); err != nil {
		t.Fatal(err)
	}
	if service.cachedPackageRoot(key) != "" {
		t.Fatal("truncated cached package was reused")
	}
}

func TestPackageIdentitySeparatesContentAndOutputPlansButNotOwners(t *testing.T) {
	work := storage.PlaybackSessionWork{SourceSHA256: strings.Repeat("a", 64), Session: storage.PlaybackSession{Intent: "direct"}}
	key := playbackPackageKey(work)
	other := work
	other.Session.ID = "new"
	other.Session.OwnerSubjectDigest = strings.Repeat("b", 64)
	if playbackPackageKey(other) != key {
		t.Fatal("authorization identity changed the immutable byte cache key")
	}
	other = work
	other.SourceSHA256 = strings.Repeat("c", 64)
	if playbackPackageKey(other) == key {
		t.Fatal("different source bytes shared a cache key")
	}
	other = work
	other.Session.StereoLayout = "top_bottom"
	if playbackPackageKey(other) == key {
		t.Fatal("different layout shared a cache key")
	}
	other = work
	other.Session.HorizontalFOV = 120
	if playbackPackageKey(other) == key {
		t.Fatal("different horizontal projection shared a cache key")
	}
	other = work
	other.Session.VerticalFOV = 100
	if playbackPackageKey(other) == key {
		t.Fatal("different vertical projection shared a cache key")
	}
	other = work
	other.Session.Intent = "transcode"
	if playbackPackageKey(other) == key {
		t.Fatal("different stream plan shared a cache key")
	}
}

// A 6 h title has more than 10,000 segments, and its cached index is still read.
func TestPackageIndexHoldsLongTitles(t *testing.T) {
	root := t.TempDir()
	for count, served := range map[int]bool{10_803: true, storage.MaxPlaybackResources: true,
		storage.MaxPlaybackResources + 1: false} {
		index := make(map[string]cachedPackageFile, count)
		for number := range count {
			index[fmt.Sprintf("segment-%06d.m4s", number)] = cachedPackageFile{SHA256: strings.Repeat("b", 64),
				Size: 1 << 24, Keyframe: &[2]int64{1 << 14, 1 << 20}}
		}
		body, err := json.Marshal(index)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, ".checksums.json"), body, 0o600); err != nil {
			t.Fatal(err)
		}
		if got := len(readPackageIndex(root)); (got == count) != served {
			t.Errorf("index of %d files: read %d", count, got)
		}
	}
}
