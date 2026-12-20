package playback

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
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

func TestCopyOpeningAdvice(t *testing.T) {
	const mb = 1 << 20
	for _, tc := range []struct {
		path         string
		size, prefix int64
		want         []sourceRange
	}{
		{"a.MP4", 10 * mb, 5 * mb, []sourceRange{{0, 2 * mb}, {9 * mb, mb}, {2 * mb, 2 * mb}, {4 * mb, mb}}},
		{"a.mov", 2*mb + 1, 2 * mb, []sourceRange{{0, 2 * mb}, {2 * mb, 1}}},
		{"a.m4v", 10, 2 * mb, []sourceRange{{0, 10}}},
		{"a.webm", 10 * mb, mb, []sourceRange{{0, mb}}},
	} {
		var got []sourceRange
		_, ok := adviseOpening(t.Context(), tc.path, tc.size, tc.prefix, func(off, n int64) error {
			got = append(got, sourceRange{off, n})
			return nil
		})
		if !ok || !slices.Equal(got, tc.want) {
			t.Errorf("%s advice %v, want %v", tc.path, got, tc.want)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	_, ok := adviseOpening(ctx, "a.mp4", 100*mb, 32*mb, func(int64, int64) error { calls++; cancel(); return nil })
	if ok || calls != 1 {
		t.Fatalf("cancelled advice continued: %d", calls)
	}
}

func TestShortEventCopy(t *testing.T) {
	s := storage.PlaybackSession{Intent: "direct", RenditionWidth: 1080, RenditionHeight: 1920}
	p := playbackStreamPlan(s)
	if !shortEventCopy(s, p) {
		t.Fatal("portrait copy should use the earlier keyframe")
	}
	s.RenditionHeight = 720
	p.ExpectedDurationMS = 600001
	if shortEventCopy(s, p) {
		t.Fatal("long flat copy should stay on the normal grid")
	}
	p.ExpectedDurationMS = 600000
	if !shortEventCopy(s, p) {
		t.Fatal("short copy missed")
	}
	s.Purpose = storage.PlaybackPurposeDownload
	if shortEventCopy(s, p) {
		t.Fatal("download grid changed")
	}
	s.Purpose = ""
	s.Intent = string(IntentTranscode)
	s.RenditionHeight = 1920
	if shortEventCopy(s, playbackStreamPlan(s)) {
		t.Fatal("transcode grid changed")
	}
}

// Exercise the production muxer arguments. A sparse source must still
// wait for a random access point, never split the bitstream mid-GOP.
func TestShortEventCopyKeyframes(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg unavailable")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe unavailable")
	}
	svc, err := NewDeliveryService(&progressiveRepository{}, DeliveryConfig{
		FFmpegPath: ffmpeg, FFprobePath: ffprobe, RuntimeRoot: t.TempDir(), PersistentRoot: t.TempDir(), Timeout: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	encoded, err := json.Marshal(transcode.Plan{
		Video: transcode.Stream{Action: transcode.ActionCopy, SourceCodec: "h264", OutputCodec: "h264"},
		Audio: transcode.Stream{Action: transcode.ActionOmit}, Subtitle: transcode.Stream{Action: transcode.ActionOmit},
		ExpectedDurationMS: 6000, ExpectedWidth: 90, ExpectedHeight: 160,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ gop, first string }{{"24", "1.000000"}, {"72", "3.000000"}} {
		input := filepath.Join(t.TempDir(), "short.mp4")
		if output, err := exec.CommandContext(t.Context(), ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=90x160:rate=24:duration=6", "-c:v", "libx264", "-g", tc.gop, "-sc_threshold", "0", input).CombinedOutput(); err != nil {
			t.Fatalf("fixture: %v %s", err, output)
		}
		work := storage.PlaybackSessionWork{Session: storage.PlaybackSession{ID: "short-" + tc.gop, Intent: "direct", StreamPlanJSON: string(encoded)}}
		dir := t.TempDir()
		publisher := newPackagePublisher(svc, work, dir)
		publisher.input = input
		publisher.sourceInfo, err = os.Stat(input)
		if err != nil {
			t.Fatal(err)
		}
		if err := svc.invokeFFmpegExecutor(t.Context(), input, dir, work.Session, "software", decodeOnCPU, publisher); err != nil {
			t.Fatal(err)
		}
		body, err := os.ReadFile(filepath.Join(dir, "media.m3u8"))
		if err != nil {
			t.Fatal(err)
		}
		_, segments, found := strings.Cut(string(body), "#EXTINF:")
		if !found || !strings.HasPrefix(segments, tc.first+",") || !strings.Contains(string(body), "#EXT-X-INDEPENDENT-SEGMENTS") {
			t.Fatalf("keyframe interval %s: %s", tc.gop, body)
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

func TestColdPrefixAndIndexedAdvice(t *testing.T) {
	const mb = 1 << 20
	for _, tc := range []struct{ size, rate, pos, want int64 }{
		{40 * mb, 32 * mb, 0, 8 * mb},
		{-1, 32 * mb, 5000, 0},
		{40 * mb, math.MaxInt64, 0, 12 * mb},
		{40 * mb, 32 * mb, 50000, mb},
		{1024, 32 * mb, 0, 1024},
		{1024, 32 * mb, 50000, 1024},
	} {
		if got := coldPrefix(tc.size, tc.rate, tc.pos); got != tc.want {
			t.Fatalf("%v: got %d", tc, got)
		}
	}
	var chunks []sourceRange
	record := func(start, n int64) error { chunks = append(chunks, sourceRange{start, n}); return nil }
	if !adviseChunks(t.Context(), 7*mb, 4*mb+1, record) || !slices.Equal(chunks, []sourceRange{{7 * mb, 2 * mb}, {9 * mb, 2 * mb}, {11 * mb, 1}}) {
		t.Fatalf("indexed chunks: %v", chunks)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if adviseChunks(ctx, 0, 12*mb, func(start, n int64) error { cancel(); return record(start, n) }) || len(chunks) != 4 {
		t.Fatal("advice continued after cancellation")
	}
	if adviseChunks(t.Context(), 0, 0, record) || len(chunks) != 4 {
		t.Fatal("zero length advice")
	}
}
