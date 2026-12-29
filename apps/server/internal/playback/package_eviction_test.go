package playback

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func newEvictionService(t *testing.T) (*DeliveryService, string) {
	t.Helper()
	service, err := NewDeliveryService(&blockingDeliveryRepository{}, DeliveryConfig{FFmpegPath: "/unused/ffmpeg",
		FFprobePath: "/unused/ffprobe", PersistentRoot: t.TempDir(), RuntimeRoot: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.Close() })
	return service, filepath.Join(service.config.PersistentRoot, "playback-packages")
}

// makePackage puts a complete package with this many segments in the cache, as a session does that found none.
func makePackage(t *testing.T, service *DeliveryService, key string, segments int) {
	t.Helper()
	stage := t.TempDir()
	playlist := "#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-MAP:URI=\"init.mp4\"\n"
	files := map[string]string{"init.mp4": "init"}
	for index := range segments {
		name := "segment-" + strconv.Itoa(index) + ".m4s"
		playlist += "#EXTINF:2.0,\n" + name + "\n"
		files[name] = strings.Repeat(key[:1], index+1)
	}
	files["media.m3u8"] = playlist + "#EXT-X-ENDLIST\n"
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(stage, name), []byte(body), 0o600); err != nil {
			t.Error(err)
			return
		}
	}
	if err := service.cacheCompletedPackage(context.Background(), key, stage, nil); err != nil {
		t.Errorf("cache package %s: %v", key[:4], err)
	}
}

// expirePackage makes a package too old to be used.
func expirePackage(t *testing.T, root, key string) {
	t.Helper()
	old := time.Now().Add(-2 * packageCacheTTL)
	if err := os.Chtimes(filepath.Join(root, key), old, old); err != nil {
		t.Fatal(err)
	}
}

// expiredPackages makes a package for each letter, and then all of them too old: making one removes old ones.
func expiredPackages(t *testing.T, service *DeliveryService, root, letters string) {
	t.Helper()
	for _, letter := range letters {
		makePackage(t, service, strings.Repeat(string(letter), 64), 2)
	}
	for _, letter := range letters {
		expirePackage(t, root, strings.Repeat(string(letter), 64))
	}
}

// packageFiles lists what the cache's directory holds.
func packageFiles(t *testing.T, root string) []string {
	t.Helper()
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

func within(t *testing.T, what string, work func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); work() }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s waited for the removal", what)
	}
}

// Removing an old package's files can take long. Whoever presses play meanwhile waits for none of it, and a
// session with the very same content finds no half package: it makes the package again, and that one stays.
func TestSlowRemovalHoldsUpNoSession(t *testing.T) {
	service, root := newEvictionService(t)
	key, other := strings.Repeat("a", 64), strings.Repeat("b", 64)
	makePackage(t, service, key, 5)
	makePackage(t, service, other, 5)
	expirePackage(t, root, key)
	removing, release := make(chan string, 8), make(chan struct{})
	service.removeFiles = func(path string) error {
		removing <- path
		<-release
		return os.RemoveAll(path)
	}
	pruned := make(chan struct{})
	go func() { defer close(pruned); service.prunePackageCache() }()
	evicted := <-removing

	within(t, "another package", func() {
		unlock, err := lockPackage(t.Context(), service.packagePath(other), "viewer")
		if err != nil {
			t.Error(err)
			return
		}
		defer unlock()
		if service.cachedPackageRoot(other) == "" {
			t.Error("a package in use was lost")
		}
	})
	within(t, "the same package", func() {
		unlock, err := lockPackage(t.Context(), service.packagePath(key), "viewer")
		if err != nil {
			t.Error(err)
			return
		}
		defer unlock()
		if service.cachedPackageRoot(key) != "" {
			t.Error("a package being removed was offered")
		}
		makePackage(t, service, key, 7)
		if service.cachedPackageRoot(key) == "" {
			t.Error("the package made again is not offered")
		}
	})
	close(release)
	<-pruned
	if _, err := os.Stat(evicted); !os.IsNotExist(err) {
		t.Fatalf("the evicted package is still there: %v", err)
	}
	if service.cachedPackageRoot(key) == "" || service.cachedPackageRoot(other) == "" {
		t.Fatalf("cache after the removal: %v", packageFiles(t, root))
	}
}

// Sessions with the same few contents start while packages are taken out of the cache without a pause. Each finds
// its package whole for as long as it uses it, or none and makes it.
func TestSessionsAndEvictionShareNoHalfPackage(t *testing.T) {
	service, root := newEvictionService(t)
	// More packages than sessions, so that some are always free to be taken out.
	keys := []string{}
	for _, digit := range "0123456789abcdef" {
		keys = append(keys, strings.Repeat(string(digit), 64))
	}
	var made, found, evicted atomic.Int64
	stop := make(chan struct{})
	var evictors, sessions sync.WaitGroup
	for range 2 {
		evictors.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				for _, key := range keys {
					info, err := os.Stat(filepath.Join(root, key))
					if err != nil {
						continue
					}
					path, ok, err := evictPackage(root, key, info.ModTime())
					if ok {
						evicted.Add(1)
						err = service.removePackage(path)
					}
					if err != nil {
						t.Error(err)
					}
				}
				service.prunePackageCache()
			}
		})
	}
	for session := range 6 {
		sessions.Go(func() {
			for round := range 40 {
				key := keys[(5*session+round)%len(keys)]
				unlock, err := lockPackage(context.Background(), service.packagePath(key), "session")
				if err != nil {
					t.Error(err)
					return
				}
				if service.cachedPackageRoot(key) == "" {
					makePackage(t, service, key, 5)
					made.Add(1)
				} else {
					found.Add(1)
				}
				time.Sleep(time.Millisecond) // In use: an evictor gets its chance.
				for index := range 5 {
					name := filepath.Join(service.packagePath(key), "segment-"+strconv.Itoa(index)+".m4s")
					if body, err := os.ReadFile(name); err != nil || string(body) != strings.Repeat(key[:1], index+1) {
						t.Errorf("a package in use lost or changed a piece: %q, %v", body, err)
					}
				}
				unlock()
			}
		})
	}
	sessions.Wait()
	close(stop)
	evictors.Wait()
	t.Logf("made %d, found %d, evicted %d", made.Load(), found.Load(), evicted.Load())
	if evicted.Load() < 10 || made.Load() < 10 {
		t.Fatal("eviction and sessions hardly met")
	}
	service.prunePackageCache()
	for _, name := range packageFiles(t, root) {
		if strings.HasPrefix(name, ".") {
			t.Fatalf("left behind: %s", name)
		}
	}
}

// A package made again after it was listed for removal is a new one and stays.
func TestAPackageMadeAgainIsNotEvicted(t *testing.T) {
	service, root := newEvictionService(t)
	key := strings.Repeat("a", 64)
	makePackage(t, service, key, 2)
	if _, ok, err := evictPackage(root, key, time.Now().Add(-2*packageCacheTTL)); ok || err != nil || service.cachedPackageRoot(key) == "" {
		t.Fatalf("evicted a newer package: %v", packageFiles(t, root))
	}
}

// A stop in the middle of a removal leaves part of a package that nobody is offered. The next start removes it,
// however new it is.
func TestTheNextStartFinishesAStoppedRemoval(t *testing.T) {
	service, root := newEvictionService(t)
	key := strings.Repeat("a", 64)
	makePackage(t, service, key, 5)
	expirePackage(t, root, key)
	service.removeFiles = func(path string) error { return os.Remove(filepath.Join(path, "segment-0.m4s")) }
	service.prunePackageCache()
	left := packageFiles(t, root)
	if len(left) != 1 || !strings.HasPrefix(left[0], evictedPackagePrefix) || service.cachedPackageRoot(key) != "" {
		t.Fatalf("after the stop: %v", left)
	}
	now := time.Now()
	if err := os.Chtimes(filepath.Join(root, left[0]), now, now); err != nil {
		t.Fatal(err)
	}
	next, err := NewDeliveryService(&blockingDeliveryRepository{}, service.config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = next.Close() })
	if err := next.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the rest to be removed", func() bool { return len(packageFiles(t, root)) == 0 })
}

// The cache can shrink where a package cannot be renamed. A name that leaves no room for the longer one stands for
// a full disk here.
func TestAPackageThatCannotBeRenamedIsDeleted(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, strings.Repeat("a", 250))
	if err := os.MkdirAll(filepath.Join(path, "files"), 0o700); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	evicted, ok, err := evictPackage(root, filepath.Base(path), info.ModTime())
	if evicted != "" || !ok || err == nil {
		t.Fatalf("evicted to %q, %v, %v", evicted, ok, err)
	}
	if left := packageFiles(t, root); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

// A stop waits for the package being removed, not for all that are too old.
func TestAStopEndsTheRemovalBetweenTwoPackages(t *testing.T) {
	service, root := newEvictionService(t)
	expiredPackages(t, service, root, "abcd")
	removals := 0
	service.removeFiles = func(path string) error {
		removals++
		_ = service.Close()
		return os.RemoveAll(path)
	}
	service.prunePackageCache()
	if left := packageFiles(t, root); removals != 1 || len(left) != 3 {
		t.Fatalf("%d removals, left %v", removals, left)
	}
}

// Files that can never be deleted are one log line a cleanup, and they take their room from the cache.
func TestPackagesThatCannotBeDeletedAreLoggedOnce(t *testing.T) {
	service, root := newEvictionService(t)
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(previous)
	expiredPackages(t, service, root, "abc")
	service.removeFiles = func(string) error { return errors.New("not permitted") }
	for round := 1; round <= 3; round++ {
		service.prunePackageCache()
		if count := strings.Count(logs.String(), "remove cached playback packages"); count != round ||
			strings.Count(logs.String(), "failures=3") != round {
			t.Fatalf("round %d:\n%s", round, logs.String())
		}
	}
	// They fill the cache: a sparse file has the size without the room.
	left := packageFiles(t, root)
	if err := os.Truncate(filepath.Join(root, left[0], "init.mp4"), packageCacheMaxBytes); err != nil {
		t.Fatal(err)
	}
	key := strings.Repeat("d", 64)
	makePackage(t, service, key, 2)
	service.prunePackageCache()
	if service.cachedPackageRoot(key) != "" {
		t.Fatal("the cache grows beyond its limit beside files that cannot be deleted")
	}
}
