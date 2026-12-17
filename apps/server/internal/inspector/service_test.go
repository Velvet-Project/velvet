package inspector

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestRepeatedInspectionFailuresKeepBoundedShutdownDiagnostics(t *testing.T) {
	service := New(&benchmarkInspectionRepository{}, Config{})
	for index := range 1000 {
		service.recordFailure(fmt.Errorf("database unavailable %d", index))
	}
	err := service.Close()
	if err == nil || !strings.Contains(err.Error(), "database unavailable 999") {
		t.Fatalf("latest failure missing: %v", err)
	}
	if got := len(strings.Split(err.Error(), "\n")); got > 32 {
		t.Fatalf("shutdown retained %d diagnostics, want at most 32", got)
	}
}

func TestParseProbeOutputKeepsVideoProfileAndLevelForDirectPlayProbes(t *testing.T) {
	result, err := parseProbeOutput("blob-1", []byte(`{"format":{"duration":"10"},"streams":[
		{"codec_type":"video","codec_name":"hevc","profile":"Main 10","level":183,"width":8192,"height":4096},
		{"codec_type":"video","codec_name":"mjpeg","profile":"Baseline","level":-99,"width":320,"height":160}]}`))
	if err != nil || result.VideoProfile != "Main 10" || result.VideoLevel != "183" {
		t.Fatalf("profile/level = %q/%q err=%v", result.VideoProfile, result.VideoLevel, err)
	}
	result, err = parseProbeOutput("blob-1", []byte(`{"format":{"duration":"10"},"streams":[
		{"codec_type":"video","codec_name":"mpeg4","level":-99,"width":640,"height":480}]}`))
	if err != nil || result.VideoProfile != "" || result.VideoLevel != "" {
		t.Fatalf("unknown level was kept: %q/%q err=%v", result.VideoProfile, result.VideoLevel, err)
	}
}

func TestParseProbeOutputKeepsTheDolbyVisionConfiguration(t *testing.T) {
	result, err := parseProbeOutput("blob-1", []byte(`{"format":{"duration":"10"},"streams":[
		{"codec_type":"video","codec_name":"hevc","profile":"Main 10","level":153,"width":3840,"height":2160,
		 "side_data_list":[{"side_data_type":"DOVI configuration record","dv_profile":8,"dv_level":6,
		 "dv_bl_signal_compatibility_id":1}]}]}`))
	if err != nil || result.HDRFormat != "dolby_vision" || result.DolbyVisionProfile != 8 ||
		result.DolbyVisionLevel != 6 || result.DolbyVisionCompatibility != 1 {
		t.Fatalf("dolby vision = %#v err=%v", result, err)
	}
	result, err = parseProbeOutput("blob-1", []byte(`{"format":{"duration":"10"},"streams":[
		{"codec_type":"video","codec_name":"hevc","width":3840,"height":2160,"color_transfer":"smpte2084"}]}`))
	if err != nil || result.HDRFormat != "hdr10" || result.DolbyVisionProfile != -1 {
		t.Fatalf("hdr10 = %#v err=%v", result, err)
	}
}

func TestParseProbeOutputKeepsTheColourProperties(t *testing.T) {
	result, err := parseProbeOutput("blob-1", []byte(`{"format":{"duration":"10"},"streams":[
		{"codec_type":"video","codec_name":"vp9","pix_fmt":"yuv420p10le","width":3840,"height":2160,
		 "color_primaries":"bt2020","color_transfer":"smpte2084","color_space":"bt2020nc","color_range":"tv"}]}`))
	if err != nil || result.Colour != (storage.VideoColour{Primaries: "bt2020", Transfer: "smpte2084",
		Matrix: "bt2020nc", Range: "tv"}) {
		t.Fatalf("color = %#v err=%v", result.Colour, err)
	}
	result, err = parseProbeOutput("blob-1", []byte(`{"format":{"duration":"10"},"streams":[
		{"codec_type":"video","codec_name":"vp9","width":640,"height":360,"color_primaries":"unknown","color_range":"x;y"}]}`))
	if err != nil || result.Colour != (storage.VideoColour{}) {
		t.Fatalf("unknown color kept: %#v err=%v", result.Colour, err)
	}
}

func TestParseProbeOutputKeepsChromaAndAudioBitrate(t *testing.T) {
	result, err := parseProbeOutput("blob-1", []byte(`{"format":{"duration":"10"},"streams":[
		{"codec_type":"video","codec_name":"vp9","profile":"Profile 3","pix_fmt":"yuv444p12le","width":3840,"height":2160},
		{"codec_type":"audio","codec_name":"dts","profile":"DTS-HD MA","channels":8,"bit_rate":"4500000"}]}`))
	if err != nil || result.ChromaSubsampling != "444" || len(result.Audio) != 1 || result.Audio[0].Bitrate != 4_500_000 {
		t.Fatalf("chroma %q audio %#v err=%v", result.ChromaSubsampling, result.Audio, err)
	}
	for format, want := range map[string]string{"yuv420p10le": "420", "yuv422p": "422", "nv12": "420", "gray": "400",
		"nv21": "420", "p010le": "420", "p016le": "420", "nv16": "422", "nv61": "422", "p210le": "422", "y210le": "422",
		"nv24": "444", "p410le": "444", "y410le": "444", "yuv411p": "", "uyyvyy411": "", "yuv410p": "",
		"": "", "vaapi": ""} {
		if got := probeChromaSubsampling(format); got != want {
			t.Fatalf("chroma of %q = %q, want %q", format, got, want)
		}
	}
}

func TestParseProbeOutputRejectsNonFiniteDuration(t *testing.T) {
	t.Parallel()

	for _, duration := range []string{"NaN", "+Inf", "-Inf"} {
		duration := duration
		t.Run(duration, func(t *testing.T) {
			t.Parallel()

			_, err := parseProbeOutput("blob-1", []byte(`{"format":{"duration":"`+duration+`"}}`))
			if err == nil {
				t.Fatalf("parseProbeOutput() accepted non-finite duration %q", duration)
			}
		})
	}
}

func TestParseProbeOutputRejectsNumbersOutsidePublicContract(t *testing.T) {
	t.Parallel()

	tests := map[string]string{
		"overflowing duration": `{"format":{"duration":"1e300"}}`,
		"negative width":       `{"streams":[{"codec_type":"video","width":-1}]}`,
		"negative height":      `{"streams":[{"codec_type":"video","height":-1}]}`,
		"negative channels":    `{"streams":[{"codec_type":"audio","channels":-1}]}`,
	}
	for name, output := range tests {
		name, output := name, output
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := parseProbeOutput("blob-1", []byte(output)); err == nil {
				t.Fatalf("parseProbeOutput() accepted %s", name)
			}
		})
	}
}

func TestParseProbeOutputCapturesSubtitleHDRAndBitDepth(t *testing.T) {
	result, err := parseProbeOutput("blob-hdr", []byte(`{"format":{"format_name":"matroska"},"streams":[
		{"codec_type":"video","codec_name":"hevc","width":3840,"height":2160,"pix_fmt":"yuv420p10le","color_transfer":"smpte2084"},
		{"codec_type":"audio","codec_name":"eac3","channels":6},
		{"codec_type":"subtitle","codec_name":"subrip"}]}`))
	if err != nil {
		t.Fatalf("parse technical stream requirements: %v", err)
	}
	if result.HDRFormat != "hdr10" || result.BitDepth != 10 || result.SubtitleCodec != "subrip" {
		t.Fatalf("technical requirements were not captured: %#v", result)
	}
}

func TestParseProbeOutputKeepsAudioTitlesAndDefault(t *testing.T) {
	t.Parallel()
	result, err := parseProbeOutput("blob-audio-tracks", []byte(`{"format":{"format_name":"matroska"},"streams":[
		{"codec_type":"video","codec_name":"h264","width":1920,"height":1080},
		{"codec_type":"audio","codec_name":"eac3","channels":6,"tags":{"language":"eng"},"disposition":{"default":1}},
		{"codec_type":"audio","codec_name":"aac","channels":2,"tags":{"language":"eng","title":"Commentary"},
			"disposition":{"default":0}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Audio) != 2 || !result.Audio[0].Default || result.Audio[0].Title != "" ||
		result.Audio[1].Default || result.Audio[1].Title != "Commentary" {
		t.Fatalf("audio = %#v", result.Audio)
	}
}

func TestParseProbeOutputPrefersVideoDurationOverInflatedContainerDuration(t *testing.T) {
	t.Parallel()

	result, err := parseProbeOutput("blob-audio", []byte(`{"format":{"format_name":"mp4","duration":"469501.866667"},"streams":[
		{"codec_type":"video","codec_name":"h264","width":1280,"height":720,"duration":"929.703630"},
		{"codec_type":"audio","codec_name":"aac","duration":"469501.866667"}]}`))
	if err != nil {
		t.Fatalf("parse probe: %v", err)
	}
	if result.DurationMS != 929704 {
		t.Fatalf("duration = %d, want the video stream 929704ms", result.DurationMS)
	}
}

func TestSafeMediaPathRejectsSymlinkOutsideSource(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	outside := t.TempDir()
	mediaPath := filepath.Join(outside, "outside.mp4")
	if err := os.WriteFile(mediaPath, []byte("outside"), 0o600); err != nil {
		t.Fatalf("write outside media: %v", err)
	}
	if err := os.Symlink(mediaPath, filepath.Join(root, "linked.mp4")); err != nil {
		t.Skipf("create symlink fixture: %v", err)
	}
	if _, err := safeMediaPath(root, "linked.mp4"); err == nil {
		t.Fatal("safeMediaPath() accepted a symlink outside the source root")
	}
}

func TestInspectTriesAnotherAvailableLocation(t *testing.T) {
	t.Parallel()

	probePath := filepath.Join(t.TempDir(), "ffprobe")
	probe := "#!/bin/sh\nfor last; do :; done\n[ -f \"$last\" ] || exit 2\nprintf '%s' '{\"format\":{\"format_name\":\"matroska\",\"duration\":\"1.5\"}}'\n"
	if err := os.WriteFile(probePath, []byte(probe), 0o700); err != nil {
		t.Fatalf("write fake FFprobe: %v", err)
	}
	validRoot := t.TempDir()
	if err := os.WriteFile(filepath.Join(validRoot, "media.mkv"), []byte("media"), 0o600); err != nil {
		t.Fatalf("write media fixture: %v", err)
	}
	service := &Service{config: Config{Path: probePath, Timeout: time.Second}, ctx: context.Background()}
	result, failure := service.inspect(storage.InspectionWork{BlobID: "blob-1", Locations: []storage.InspectionLocation{
		{SourceRoot: t.TempDir(), RelativePath: "missing.mkv"},
		{SourceRoot: validRoot, RelativePath: "media.mkv"},
	}})
	if failure != nil {
		t.Fatalf("inspect usable replica: %#v", failure)
	}
	if result.BlobID != "blob-1" || result.Container != "matroska" || result.DurationMS != 1500 {
		t.Fatalf("unexpected inspection result: %#v", result)
	}
}

type benchmarkInspectionRepository struct {
	mutex     sync.Mutex
	queue     []storage.InspectionWork
	active    int
	maxActive int
	completed int
	done      chan struct{}
}

func (repository *benchmarkInspectionRepository) ClaimPendingInspection(ctx context.Context) (storage.InspectionWork, error) {
	repository.mutex.Lock()
	defer repository.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return storage.InspectionWork{}, err
	}
	if len(repository.queue) == 0 {
		return storage.InspectionWork{}, storage.ErrInspectionNotFound
	}
	work := repository.queue[0]
	repository.queue = repository.queue[1:]
	repository.active++
	if repository.active > repository.maxActive {
		repository.maxActive = repository.active
	}
	return work, nil
}

func (repository *benchmarkInspectionRepository) CompleteInspection(context.Context, storage.InspectionResult) error {
	repository.finish()
	return nil
}

func (repository *benchmarkInspectionRepository) DeferInspection(context.Context, string, storage.InspectionDeferral) error {
	return nil
}

func (repository *benchmarkInspectionRepository) FailInspection(context.Context, string, string, string) error {
	repository.finish()
	return nil
}

func (repository *benchmarkInspectionRepository) finish() {
	repository.mutex.Lock()
	defer repository.mutex.Unlock()
	repository.active--
	repository.completed++
	if repository.completed == 6 {
		close(repository.done)
	}
}

func BenchmarkInspectionConcurrencyBound(b *testing.B) {
	probePath := filepath.Join(b.TempDir(), "ffprobe-benchmark")
	probe := "#!/bin/sh\nsleep 0.02\nprintf '%s' '{\"format\":{\"format_name\":\"matroska\",\"duration\":\"1\"}}'\n"
	if err := os.WriteFile(probePath, []byte(probe), 0o700); err != nil {
		b.Fatalf("write benchmark FFprobe: %v", err)
	}
	root := b.TempDir()
	if err := os.WriteFile(filepath.Join(root, "media.mkv"), []byte("media"), 0o600); err != nil {
		b.Fatalf("write benchmark media: %v", err)
	}
	const concurrency = 3
	b.ResetTimer()
	for range b.N {
		works := make([]storage.InspectionWork, 6)
		for index := range works {
			works[index] = storage.InspectionWork{BlobID: "blob", Locations: []storage.InspectionLocation{{
				SourceRoot: root, RelativePath: "media.mkv",
			}}}
		}
		repository := &benchmarkInspectionRepository{queue: works, done: make(chan struct{})}
		service := New(repository, Config{Path: probePath, Concurrency: concurrency, Timeout: time.Second})
		service.Notify()
		select {
		case <-repository.done:
		case <-time.After(5 * time.Second):
			b.Fatal("inspection concurrency benchmark timed out")
		}
		if err := service.Close(); err != nil {
			b.Fatalf("close benchmark inspector: %v", err)
		}
		if repository.maxActive != concurrency {
			b.Fatalf("inspection workers reached %d concurrent probes; target is exactly %d", repository.maxActive, concurrency)
		}
	}
	b.ReportMetric(concurrency, "max_inspection_workers")
}

// A variable frame rate file reaches its nominal
// rate (r_frame_rate) though its average is lower; inspection keeps both.
func TestInspectionKeepsTheNominalFrameRateBesideTheAverage(t *testing.T) {
	output := `{"format":{"duration":"10.0"},"streams":[{"codec_type":"video","codec_name":"h264",` +
		`"width":3072,"height":3072,"avg_frame_rate":"181/4","r_frame_rate":"90/1"}]}`
	result, err := parseProbeOutput("blob-1", []byte(output))
	if err != nil {
		t.Fatal(err)
	}
	if result.FrameRate != "181/4" || result.NominalFrameRate != "90/1" {
		t.Fatalf("frame rates = average %q, nominal %q", result.FrameRate, result.NominalFrameRate)
	}
}

// Resolving a media path on a stalled mount (it
// never returns here) cannot hold a probe past its timeout.
func TestProbeGivesUpOnAStalledMountAtItsTimeout(t *testing.T) {
	blocked := make(chan struct{})
	t.Cleanup(func() { close(blocked) })
	resolveMediaPath = func(string, string) (string, error) {
		<-blocked
		return "", errors.New("unreachable")
	}
	t.Cleanup(func() { resolveMediaPath = safeMediaPath })
	service := New(nil, Config{Path: "ffprobe", Timeout: 150 * time.Millisecond})
	t.Cleanup(func() { _ = service.Close() })
	started := time.Now()
	_, err := service.ProbeNominalFrameRate(context.Background(), storage.InspectionWork{BlobID: "blob-1",
		Locations: []storage.InspectionLocation{{SourceRoot: "/stalled-mount", RelativePath: "video.mp4"}}})
	// The mount is not answering: a deferral, which records nothing (round 12).
	var deferred ProbeDeferredError
	if !errors.As(err, &deferred) || !deferred.Temporary() {
		t.Fatalf("probe on a stalled mount = %v, want a deferral", err)
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("probe on a stalled mount held on for %s", elapsed)
	}
}

// resetMediaPathResolverForTest waits for lookups other tests left blocked to
// return (their cleanups release them), then forgets every mount's state and
// restores the clock and the mount lookup.
func resetMediaPathResolverForTest(t *testing.T) {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		mediaPathResolver.mutex.Lock()
		total := mediaPathResolver.total
		mediaPathResolver.mutex.Unlock()
		if total == 0 {
			break
		}
	}
	mediaPathResolver.mutex.Lock()
	mediaPathResolver.mounts = map[string]*mountLookups{}
	mediaPathResolver.now = time.Now
	mediaPathResolver.mutex.Unlock()
	mountOfRoot = systemMountOf
	forgetLearnedLinks()
}

// A healthy mount busier than its share waits for
// a slot instead of being called stalled.
func TestABusyHealthyMountWaitsForASlot(t *testing.T) {
	resetMediaPathResolverForTest(t)
	gate := make(chan struct{})
	resolveMediaPath = func(root, relative string) (string, error) {
		<-gate
		return filepath.Join(root, relative), nil
	}
	t.Cleanup(func() { resolveMediaPath = safeMediaPath; resetMediaPathResolverForTest(t) })
	mountOfRoot = func(string) (string, error) { return "/busy", nil }
	results := make(chan error, 8)
	for index := range 8 {
		go func() {
			_, err := lookupWithin(fmt.Sprintf("/busy/%d", index), 2*time.Second)
			results <- err
		}()
	}
	time.Sleep(50 * time.Millisecond)
	close(gate)
	for range 8 {
		if err := <-results; err != nil {
			t.Fatalf("a lookup on a busy healthy mount = %v", err)
		}
	}
}

// deadMountResolver blocks lookups under /dead until release is closed (then
// they fail, as a mount that came back broken would, unless succeed is set),
// and answers others at once. It counts the lookups that reached /dead.
type deadMountResolver struct {
	release chan struct{}
	once    sync.Once
	started atomic.Int32
	blocked atomic.Int32
	succeed atomic.Bool
}

// answer lets the blocked lookups return.
func (dead *deadMountResolver) answer() { dead.once.Do(func() { close(dead.release) }) }

func installDeadMount(t *testing.T) *deadMountResolver {
	t.Helper()
	resetMediaPathResolverForTest(t)
	dead := &deadMountResolver{release: make(chan struct{})}
	// Every locator under /dead is one mount, /dead.
	mountOfRoot = func(root string) (string, error) {
		if strings.HasPrefix(root, "/dead") {
			return "/dead", nil
		}
		return root, nil
	}
	resolveMediaPath = func(root, relative string) (string, error) {
		if strings.HasPrefix(root, "/dead") {
			dead.started.Add(1)
			dead.blocked.Add(1)
			defer dead.blocked.Add(-1)
			<-dead.release
			if !dead.succeed.Load() {
				return "", errors.New("input/output error")
			}
		}
		return filepath.Join(root, relative), nil
	}
	t.Cleanup(func() {
		dead.answer()
		resolveMediaPath = safeMediaPath
		resetMediaPathResolverForTest(t)
	})
	return dead
}

func lookupWithin(root string, timeout time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return resolveMediaPathWithin(ctx, root, "video.mp4")
}

// Several locators on one dead mount are one mount:
// at most two of its lookups ever run, so slots stay free for healthy mounts.
func TestOneDeadMountNeverHoldsTheWholePool(t *testing.T) {
	dead := installDeadMount(t)
	for _, root := range []string{"/dead/a", "/dead/b", "/dead/c", "/dead/d"} {
		if _, err := lookupWithin(root, 20*time.Millisecond); err == nil {
			t.Fatalf("%s answered", root)
		}
	}
	if started := dead.started.Load(); started > mediaPathResolverSlotsPerMount {
		t.Fatalf("%d lookups started on one dead mount", started)
	}
	// Healthy mounts still get slots, several at once.
	var group sync.WaitGroup
	for index := range mediaPathResolverSlots - mediaPathResolverSlotsPerMount {
		group.Add(1)
		go func() {
			defer group.Done()
			root := fmt.Sprintf("/live-%d", index)
			if path, err := lookupWithin(root, time.Second); err != nil || path != filepath.Join(root, "video.mp4") {
				t.Errorf("healthy mount %s = %q, %v", root, path, err)
			}
		}()
	}
	group.Wait()
}

// A dead mount stays skipped
// while its stuck lookup is still blocked, however many cool-downs pass; the
// pool is not drained by later retries; and a healthy root keeps working.
func TestADeadMountStaysSkippedWhileItsLookupIsStuck(t *testing.T) {
	dead := installDeadMount(t)
	now := time.Now()
	mediaPathResolver.mutex.Lock()
	mediaPathResolver.now = func() time.Time { return now }
	mediaPathResolver.mutex.Unlock()
	if _, err := lookupWithin("/dead/a", 20*time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("first lookup = %v", err)
	}
	for round := range 4 {
		now = now.Add(2 * stalledMountCooldown)
		if _, err := lookupWithin(fmt.Sprintf("/dead/retry-%d", round), 20*time.Millisecond); !errors.Is(err, errMountStalled) {
			t.Fatalf("retry %d after the cool-down = %v; want it skipped while the first lookup is stuck", round, err)
		}
	}
	if dead.started.Load() != 1 || dead.blocked.Load() != 1 {
		t.Fatalf("%d lookups started, %d blocked; want 1 and 1", dead.started.Load(), dead.blocked.Load())
	}
	if path, err := lookupWithin("/live", time.Second); err != nil || path != filepath.Join("/live", "video.mp4") {
		t.Fatalf("healthy root = %q, %v", path, err)
	}
}

// Lookups entering together, before the first one
// times out, are held to the mount's share; the rest fail at once.
func TestConcurrentLookupsOnADeadMountKeepToItsShare(t *testing.T) {
	dead := installDeadMount(t)
	var group sync.WaitGroup
	var failed atomic.Int32
	for index := range 6 {
		group.Add(1)
		go func() {
			defer group.Done()
			if _, err := lookupWithin(fmt.Sprintf("/dead/%d", index), 100*time.Millisecond); err != nil {
				failed.Add(1)
			}
		}()
	}
	group.Wait()
	// No more than the mount's share ever started a (blocked) lookup; the rest
	// waited for a slot, then failed, starting nothing.
	if started := dead.started.Load(); started > mediaPathResolverSlotsPerMount || failed.Load() != 6 {
		t.Fatalf("%d lookups started, %d failed; want at most %d started and all 6 failed", started, failed.Load(),
			mediaPathResolverSlotsPerMount)
	}
	if _, err := lookupWithin("/dead/after", time.Second); !errors.Is(err, errMountStalled) {
		t.Fatalf("a lookup after the dead mount's lookups timed out = %v", err)
	}
	if _, err := lookupWithin("/live", time.Second); err != nil {
		t.Fatalf("healthy root during the dead mount's lookups = %v", err)
	}
}

// When the stuck lookups return, their slots free;
// a mount whose stuck lookup failed waits out the cool-down, and one whose
// lookup succeeded is looked up again at once.
func TestADeadMountComesBackWhenItsLookupsReturn(t *testing.T) {
	dead := installDeadMount(t)
	now := time.Now()
	mediaPathResolver.mutex.Lock()
	mediaPathResolver.now = func() time.Time { return now }
	mediaPathResolver.mutex.Unlock()
	if _, err := lookupWithin("/dead/a", 20*time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("first lookup = %v", err)
	}
	dead.answer() // the mount answers, with an error
	for deadline := time.Now().Add(2 * time.Second); dead.blocked.Load() != 0 && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(10 * time.Millisecond)
	mediaPathResolver.mutex.Lock()
	total := mediaPathResolver.total
	mediaPathResolver.mutex.Unlock()
	if total != 0 {
		t.Fatalf("%d slots still held after the stuck lookup returned", total)
	}
	if _, err := lookupWithin("/dead/b", time.Second); !errors.Is(err, errMountStalled) {
		t.Fatalf("lookup during the cool-down after a failed stuck lookup = %v", err)
	}
	now = now.Add(stalledMountCooldown + time.Second)
	dead.succeed.Store(true)
	if _, err := lookupWithin("/dead/c", time.Second); err != nil {
		t.Fatalf("lookup after the cool-down = %v", err)
	}
}

// A lookup that finished as its caller gave up is
// a finished lookup: the mount is never called stalled for it.
func TestALookupFinishingOnTheDeadlineDoesNotStallItsMount(t *testing.T) {
	resetMediaPathResolverForTest(t)
	resolveMediaPath = func(root, relative string) (string, error) { return filepath.Join(root, relative), nil }
	// The caller gives up only once its lookup has finished: the race, every time.
	lookupGivenUpForTest = func() {
		for deadline := time.Now().Add(time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
			mediaPathResolver.mutex.Lock()
			total := mediaPathResolver.total
			mediaPathResolver.mutex.Unlock()
			if total == 0 {
				return
			}
		}
	}
	t.Cleanup(func() {
		lookupGivenUpForTest = nil
		resolveMediaPath = safeMediaPath
		resetMediaPathResolverForTest(t)
	})
	for index := range 50 {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		path, err := resolveMediaPathWithin(ctx, "/racing-mount", "video.mp4")
		if err != nil || path != filepath.Join("/racing-mount", "video.mp4") {
			t.Fatalf("lookup %d that finished as its caller gave up = %q, %v; want its answer", index, path, err)
		}
	}
	lookupGivenUpForTest = nil
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		mediaPathResolver.mutex.Lock()
		total := mediaPathResolver.total
		mediaPathResolver.mutex.Unlock()
		if total == 0 {
			break
		}
	}
	if path, err := resolveMediaPathWithin(context.Background(), "/racing-mount", "video.mp4"); err != nil ||
		path != filepath.Join("/racing-mount", "video.mp4") {
		t.Fatalf("lookup after lookups that finished on their deadline = %q, %v", path, err)
	}
	// And a completed result is used even when the context has ended.
	answered := 0
	for range 200 {
		ctx, cancel := context.WithCancel(context.Background())
		result := make(chan error, 1)
		go func() {
			_, err := resolveMediaPathWithin(ctx, "/racing-mount", "video.mp4")
			result <- err
		}()
		time.Sleep(time.Millisecond)
		cancel()
		if <-result == nil {
			answered++
		}
	}
	if answered == 0 {
		t.Fatal("no lookup that had finished was used")
	}
}

// The mount table lookup takes the longest mount point that contains a path.
func TestLongestMountPrefix(t *testing.T) {
	points := []string{"/", "/mnt", "/mnt/nas", "/mnt/nas-two", "/media"}
	for path, want := range map[string]string{
		"/mnt/nas/videos/a": "/mnt/nas", "/mnt/nas": "/mnt/nas", "/mnt/nas-two/x": "/mnt/nas-two",
		"/mnt/other": "/mnt", "/srv/x": "fallback",
	} {
		if got := longestMountPrefix(path, points, "fallback"); got != want {
			t.Fatalf("%s is on %s, want %s", path, got, want)
		}
	}
	if got := longestMountPrefix("/x", nil, "fallback"); got != "fallback" {
		t.Fatalf("no mount table = %s", got)
	}
	if points, err := listMountPoints(); err != nil || len(points) == 0 {
		t.Fatalf("this system's mount table = %v, %v", points, err)
	}
}

// stallRepository serves one inspection on a dead mount, then one on a
// healthy mount, and records what became of each.
type stallRepository struct {
	mutex     sync.Mutex
	works     []storage.InspectionWork
	deferred  []string
	deferrals []storage.InspectionDeferral
	failed    []string
	completed []string
}

func (repository *stallRepository) ClaimPendingInspection(context.Context) (storage.InspectionWork, error) {
	repository.mutex.Lock()
	defer repository.mutex.Unlock()
	if len(repository.works) == 0 {
		return storage.InspectionWork{}, storage.ErrInspectionNotFound
	}
	work := repository.works[0]
	repository.works = repository.works[1:]
	return work, nil
}

func (repository *stallRepository) CompleteInspection(_ context.Context, result storage.InspectionResult) error {
	repository.mutex.Lock()
	defer repository.mutex.Unlock()
	repository.completed = append(repository.completed, result.BlobID)
	return nil
}

func (repository *stallRepository) FailInspection(_ context.Context, blobID, _, _ string) error {
	repository.mutex.Lock()
	defer repository.mutex.Unlock()
	repository.failed = append(repository.failed, blobID)
	return nil
}

func (repository *stallRepository) DeferInspection(_ context.Context, blobID string,
	deferral storage.InspectionDeferral) error {
	repository.mutex.Lock()
	defer repository.mutex.Unlock()
	repository.deferred = append(repository.deferred, blobID)
	repository.deferrals = append(repository.deferrals, deferral)
	return nil
}

// A file on a dead mount is deferred, never failed
// (no attempt is used), and the worker goes on to inspect a file on a
// healthy mount.
func TestADeadMountDefersItsInspectionsAndHealthyOnesAreInspected(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg is not installed")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe is not installed")
	}
	healthy := t.TempDir()
	if output, err := exec.Command(ffmpeg, "-hide_banner", "-v", "error", "-f", "lavfi", "-i",
		"color=c=gray:s=64x64:r=30:d=1", "-c:v", "libx264", "-pix_fmt", "yuv420p",
		filepath.Join(healthy, "video.mp4")).CombinedOutput(); err != nil {
		t.Fatalf("make a test video: %v %s", err, output)
	}
	installDeadMount(t)
	repository := &stallRepository{works: []storage.InspectionWork{
		{BlobID: "dead-1", Locations: []storage.InspectionLocation{{SourceRoot: "/dead/library", RelativePath: "a.mp4"}}},
		{BlobID: "dead-2", Locations: []storage.InspectionLocation{{SourceRoot: "/dead/other", RelativePath: "b.mp4"}}},
		{BlobID: "healthy", Locations: []storage.InspectionLocation{{SourceRoot: healthy, RelativePath: "video.mp4"}}},
	}}
	service := New(repository, Config{Path: "ffprobe", Concurrency: 1, Timeout: 300 * time.Millisecond,
		PollInterval: 10 * time.Millisecond})
	t.Cleanup(func() { _ = service.Close() })
	service.Notify()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		repository.mutex.Lock()
		done := len(repository.completed) + len(repository.failed) + len(repository.deferred)
		repository.mutex.Unlock()
		if done == 3 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	repository.mutex.Lock()
	defer repository.mutex.Unlock()
	if len(repository.failed) != 0 {
		t.Fatalf("failed %v; a dead mount must not fail an inspection", repository.failed)
	}
	if len(repository.deferred) != 2 || len(repository.completed) != 1 || repository.completed[0] != "healthy" {
		t.Fatalf("deferred %v, completed %v; want both dead-mount files deferred and the healthy one inspected",
			repository.deferred, repository.completed)
	}
}

func TestProbeDisplayDimensions(t *testing.T) {
	for _, tc := range []struct {
		extra    string
		portrait bool
	}{
		{`"side_data_list":[{"side_data_type":"Display Matrix","rotation":-90}]`, true},
		{`"tags":{"rotate":"270"}`, true},
		{`"tags":{"rotate":"90"},"side_data_list":[{"side_data_type":"Display Matrix","rotation":180}]`, false},
		{`"tags":{"rotate":"invalid"}`, false},
	} {
		result, err := parseProbeOutput("blob-1", []byte(`{"format":{"duration":"10"},"streams":[{"codec_type":"video","codec_name":"h264","width":1920,"height":1080,`+tc.extra+`}]}`))
		if err != nil || (result.Height > result.Width) != tc.portrait {
			t.Errorf("%s: %dx%d, %v", tc.extra, result.Width, result.Height, err)
		}
	}
}

func TestProbeSkipsLeadingCoverArt(t *testing.T) {
	result, err := parseProbeOutput("blob", []byte(`{"format":{"duration":"10"},"streams":[
 {"codec_type":"video","codec_name":"png","width":1000,"height":1500,"r_frame_rate":"90000/1","disposition":{"attached_pic":1}},
 {"codec_type":"video","codec_name":"h264","width":1920,"height":1080,"avg_frame_rate":"24000/1001"}]}`))
	if err != nil || result.Width != 1920 || result.Height != 1080 || result.VideoCodec != "h264" || result.FrameRate != "24000/1001" {
		t.Fatalf("video = %+v, error = %v", result, err)
	}
}
