package playback

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestSourceLookupPressure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := NewStreamingMonitor(time.Minute)
		fast := m.beginSourceLookup(t.Context())
		if m.BackgroundMediaLimit() != 0 || m.StartupRemaining() != backgroundReadPause {
			t.Fatal("lookup started without priority")
		}
		fast()
		if m.BackgroundMediaLimit() != -1 {
			t.Fatal("fast lookup left pressure behind")
		}
		slow := m.beginSourceLookup(t.Context())
		ctx, cancel := context.WithCancel(t.Context())
		blocked := m.beginSourceLookup(ctx)
		cancel()
		synctest.Wait()
		if m.resolving.Load() != 1 {
			t.Fatal("cancellation did not release exactly one lookup")
		}
		time.Sleep(4 * time.Second)
		if m.BackgroundMediaLimit() != 1 || m.StartupRemaining() != 8*time.Second {
			t.Fatal("overlapping lookups blocked background progress")
		}
		slow()
		if m.BackgroundMediaLimit() != 1 {
			t.Fatal("slow lookup did not bridge the FFmpeg launch")
		}
		time.Sleep(10 * time.Second)
		if m.BackgroundMediaLimit() != 2 {
			t.Fatal("missing recovery interval")
		}
		time.Sleep(10 * time.Second)
		blocked()
		if m.BackgroundMediaLimit() != -1 || m.resolving.Load() != 0 {
			t.Fatal("late return renewed pressure")
		}
	})
}

func TestDirectCopyStartup(t *testing.T) {
	s := &DeliveryService{}
	for _, tc := range []struct {
		session        storage.PlaybackSession
		protect, probe bool
	}{
		{storage.PlaybackSession{Intent: "direct", Executor: "none"}, true, true},
		{storage.PlaybackSession{Intent: "remux"}, true, true},
		{storage.PlaybackSession{Purpose: storage.PlaybackPurposeDownload}, false, false},
		{storage.PlaybackSession{Intent: string(IntentTranscode), Executor: "vaapi"}, true, false},
		{storage.PlaybackSession{Intent: string(IntentTranscode), Executor: "vaapi", ExecutorDevice: "remote:worker:/dev/dri/renderD128"}, false, false},
	} {
		watch := ffmpegWatch{session: tc.session, publisher: &packagePublisher{}}
		if s.localViewerStart(tc.session, playbackStreamPlan(tc.session)) != tc.protect || watch.probeOpening() != tc.probe {
			t.Fatalf("incorrect startup handling for %q %q %q", tc.session.Intent, tc.session.Purpose, tc.session.ExecutorDevice)
		}
		watch.remote = &remoteRun{}
		if watch.probeOpening() {
			t.Fatal("polled a worker output")
		}
	}
}

func TestCopyPrefixBounded(t *testing.T) {
	for _, tc := range []struct{ size, rate, want int64 }{
		{0, 100, 0}, {800, 0, 800}, {1 << 30, -1, 2 << 20},
		{1 << 30, 60_000_000, 15_000_000}, {1 << 30, math.MaxInt64, 32 << 20},
	} {
		if got := copyPrefixBytes(tc.size, tc.rate); got != tc.want {
			t.Fatalf("size %d rate %d got %d want %d", tc.size, tc.rate, got, tc.want)
		}
	}
}

func TestEventValidatesSourceOnPublication(t *testing.T) {
	dir := t.TempDir()
	input := filepath.Join(dir, "source.mp4")
	if err := os.WriteFile(input, []byte("input"), 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(input)
	if err != nil {
		t.Fatal(err)
	}
	p := &packagePublisher{raw: dir, input: input, sourceInfo: info}
	if err := os.Remove(input); err != nil {
		t.Fatal(err)
	}
	if err := p.publish(t.Context(), false); err != nil {
		t.Fatalf("polled the missing source before any playlist existed: %v", err)
	}
	path := filepath.Join(dir, "media.m3u8")
	p.last = "#EXTM3U\n#EXTINF:2,\nsegment-000000.m4s\n"
	if err := os.WriteFile(path, []byte(p.last), 0600); err != nil {
		t.Fatal(err)
	}
	if err := p.publish(t.Context(), false); err != nil {
		t.Fatalf("polled the source for unchanged output: %v", err)
	}
	if err := os.WriteFile(path, []byte(p.last+"#EXTINF:2,\nsegment-000001.m4s\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := p.publish(t.Context(), false); err == nil || err.Error() != "playback source changed while streaming" {
		t.Fatalf("new snapshot did not reject the missing source: %v", err)
	}
}

func TestPlaybackSourceConfinedLookup(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, "library")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{base, root} {
		if err := os.WriteFile(filepath.Join(dir, "video.mp4"), []byte("test"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{"alias": "video.mp4", "escape": "../video.mp4"} {
		if err := os.Symlink(target, filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"video.mp4", "alias", "escape", "../video.mp4", "."} {
		path, info, err := playbackInputInfo(storage.PlaybackLocation{SourceRoot: root, RelativePath: name})
		if name == "alias" || name == "video.mp4" {
			if err != nil || path != filepath.Join(root, "video.mp4") || info.Size() != 4 {
				t.Fatalf("lookup %s: %s %v", name, path, err)
			}
		} else if err == nil {
			t.Fatalf("allowed %s", name)
		}
	}
}
