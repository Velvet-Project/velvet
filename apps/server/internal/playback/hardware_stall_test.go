package playback

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/hardwarestall"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// stallRepository is a progressive playback store that remembers what a
// polling client would see: MasterPreparing is the 425 "preparing" answer.
type stallRepository struct {
	deliveryRepositoryStub
	mu          sync.Mutex
	status      string
	master      bool
	failures    int
	failureCode string
	// failed is closed by the first failure.
	failed    chan struct{}
	executors []string
	resources map[string]storage.CreatePlaybackResourceParams
	published chan []storage.CreatePlaybackResourceParams
	done      chan []storage.CreatePlaybackResourceParams
}

func newStallRepository(work storage.PlaybackSessionWork) *stallRepository {
	return &stallRepository{deliveryRepositoryStub: deliveryRepositoryStub{work: work},
		resources: map[string]storage.CreatePlaybackResourceParams{},
		failed:    make(chan struct{}),
		published: make(chan []storage.CreatePlaybackResourceParams, 100),
		done:      make(chan []storage.CreatePlaybackResourceParams, 4)}
}

// awaitFailure waits for the session to fail and returns its code.
func awaitFailure(t *testing.T, repository *stallRepository, within time.Duration) string {
	t.Helper()
	repository.mu.Lock()
	failed := repository.failed
	repository.mu.Unlock()
	if failed != nil {
		select {
		case <-failed:
		case <-repository.done:
			t.Fatal("the session completed instead of failing")
		case <-time.After(within):
			t.Fatal("the session never failed")
		}
	}
	code, _ := repository.failure()
	return code
}

func (r *stallRepository) ClaimPlaybackSession(_ context.Context, id string) (storage.PlaybackSessionWork, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.status = "running"
	work := r.work
	work.Session.ID = id
	return work, nil
}

func (r *stallRepository) record(resources []storage.CreatePlaybackResourceParams) {
	for _, resource := range resources {
		r.resources[resource.ID] = resource
		if resource.Kind == "master" {
			r.master = true
		}
	}
}

func (r *stallRepository) PublishPlaybackResources(_ context.Context, _ string,
	resources []storage.CreatePlaybackResourceParams) ([]storage.PlaybackResource, error) {
	r.mu.Lock()
	r.record(resources)
	r.mu.Unlock()
	select {
	case r.published <- resources:
	default:
	}
	return nil, nil
}

func (r *stallRepository) CompletePlaybackSession(_ context.Context, _ string,
	resources []storage.CreatePlaybackResourceParams) ([]storage.PlaybackResource, error) {
	r.mu.Lock()
	r.record(resources)
	r.status = "ready"
	r.mu.Unlock()
	r.done <- resources
	return nil, nil
}

func (r *stallRepository) FailPlaybackSession(context.Context, string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.status = "failed"
	r.failures++
	if r.failed != nil {
		close(r.failed)
		r.failed = nil
	}
	return nil
}

func (r *stallRepository) FailPlaybackSessionWithCode(_ context.Context, _ string, code string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.status, r.failureCode = "failed", code
	r.failures++
	if r.failed != nil {
		close(r.failed)
		r.failed = nil
	}
	return nil
}

func (r *stallRepository) failure() (code string, failures int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.failureCode, r.failures
}

func (r *stallRepository) SetPlaybackSessionExecutor(_ context.Context, _ string, executor string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.executors = append(r.executors, executor)
	return nil
}

// preparing is whether the master manifest answers 425 "preparing" now.
func (r *stallRepository) preparing() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return MasterPreparing(r.status, r.master)
}

func (r *stallRepository) snapshot() (status string, failures int, executors []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.status, r.failures, append([]string(nil), r.executors...)
}

// stallFixture is an 8 s, 2 s-GOP source and a fake FFmpeg: hardwareRule
// runs for every hardware (h264_vaapi) invocation, anything else runs the
// real FFmpeg. Every invocation is logged to the returned file.
type stallFixture struct {
	ffmpeg, ffprobe, wrapper, invocations, source string
	work                                          storage.PlaybackSessionWork
}

func newStallFixture(t *testing.T, hardwareRule string) stallFixture {
	t.Helper()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg unavailable")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe unavailable")
	}
	fixture := stallFixture{ffmpeg: ffmpeg, ffprobe: ffprobe, source: t.TempDir()}
	input := filepath.Join(fixture.source, "fixture.mp4")
	if output, err := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=12",
		"-t", "8", "-c:v", "libx264", "-g", "24", "-pix_fmt", "yuv420p", input).CombinedOutput(); err != nil {
		t.Fatalf("create fixture: %v %s", err, output)
	}
	bytes, err := os.ReadFile(input)
	if err != nil {
		t.Fatal(err)
	}
	scripts := t.TempDir()
	fixture.wrapper = filepath.Join(scripts, "ffmpeg")
	fixture.invocations = filepath.Join(scripts, "invocations")
	script := "#!/bin/sh\n" +
		"case \"$*\" in *h264_vaapi*|*h264_nvenc*|*h264_qsv*|*h264_videotoolbox*) printf 'hardware\\n' >> " + shellQuote(fixture.invocations) + "\n" + hardwareRule + ";; esac\n" +
		"printf 'software %s\\n' \"$*\" >> " + shellQuote(fixture.invocations) + "\n" +
		"exec " + shellQuote(ffmpeg) + " \"$@\"\n"
	if err := os.WriteFile(fixture.wrapper, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	plan, _ := json.Marshal(transcode.Plan{Intent: transcode.IntentTranscode,
		Video: transcode.Stream{Action: transcode.ActionTranscode, SourceCodec: "h264", OutputCodec: "h264"},
		Audio: transcode.Stream{Action: transcode.ActionOmit}, Subtitle: transcode.Stream{Action: transcode.ActionOmit},
		ExpectedDurationMS: 8000})
	fixture.work = storage.PlaybackSessionWork{
		Session: storage.PlaybackSession{Intent: "transcode", SceneID: "scene-vr", StreamPlanJSON: string(plan),
			Executor: "vaapi", ExecutorDevice: "/dev/dri/renderD128", CapabilityKey: "vaapi-tuple"},
		SourceSHA256: fmt.Sprintf("%x", sha256.Sum256(bytes)),
		Locations:    []storage.PlaybackLocation{{SourceRoot: fixture.source, RelativePath: "fixture.mp4"}},
	}
	return fixture
}

func (fixture stallFixture) runs(t *testing.T) (hardware, software int) {
	t.Helper()
	body, err := os.ReadFile(fixture.invocations)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(body), "\n") {
		if line == "hardware" {
			hardware++
		} else if strings.HasPrefix(line, "software ") {
			software++
		}
	}
	return hardware, software
}

func (fixture stallFixture) service(t *testing.T, repository DeliveryRepository, config DeliveryConfig) *DeliveryService {
	t.Helper()
	config.FFmpegPath, config.FFprobePath = fixture.wrapper, fixture.ffprobe
	config.RuntimeRoot, config.PersistentRoot = t.TempDir(), t.TempDir()
	config.Timeout, config.Concurrency = time.Minute, 1
	service, err := NewDeliveryService(repository, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.Close() })
	return service
}

// awaitPackage waits for the session's final publication while sampling
// what a polling client sees: 425 until the master exists, never a failure.
func awaitPackage(t *testing.T, repository *stallRepository, within time.Duration) []storage.CreatePlaybackResourceParams {
	t.Helper()
	deadline := time.After(within)
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case final := <-repository.done:
			return final
		case <-ticker.C:
			if status, failures, _ := repository.snapshot(); failures > 0 || status == "failed" {
				t.Fatalf("the session failed while it should continue in software")
			}
		case <-deadline:
			t.Fatal("the session never completed")
		}
	}
}

// TestFirstOutputDeadlineKillsAWedgedHardwareTranscodeAndFinishesInSoftware
// is the first-output acceptance: a hardware transcode that never writes a
// segment is killed at the deadline, the same session finishes in software,
// and the polling client sees 425 and then 200, never an error.
func TestFirstOutputDeadlineKillsAWedgedHardwareTranscodeAndFinishesInSoftware(t *testing.T) {
	fixture := newStallFixture(t, "exec sleep 60")
	fixture.work.Session.StartPositionMS = 2000
	repository := newStallRepository(fixture.work)
	breaker := hardwarestall.New(0)
	recorder := &capabilityResultRecorderStub{}
	streaming := NewStreamingMonitor(time.Second)
	service := fixture.service(t, repository, DeliveryConfig{CapabilityResults: recorder, HardwareStall: breaker,
		FirstOutputDeadline: time.Second, Streaming: streaming})
	started := time.Now()
	if err := service.Start(context.Background(), "wedged-session"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)
	if !repository.preparing() {
		t.Fatal("the client was not told playback is preparing while the GPU run was pending")
	}
	// A preparing session counts as streaming, so background work (the pHash
	// backfill) keeps backing off while software catches up.
	if streaming.InFlight() != 1 {
		t.Fatalf("an encode in progress counts %d in-flight streams; want 1", streaming.InFlight())
	}
	final := awaitPackage(t, repository, 30*time.Second)
	time.Sleep(100 * time.Millisecond)
	if streaming.InFlight() != 0 {
		t.Fatalf("a finished encode still counts as streaming")
	}
	if elapsed := time.Since(started); elapsed < time.Second {
		t.Fatalf("software took over after %s, before the first-output deadline", elapsed)
	}
	if repository.preparing() {
		t.Fatal("the master was not published after the software fallback (still 425)")
	}
	hasMaster := slices.ContainsFunc(final, func(resource storage.CreatePlaybackResourceParams) bool { return resource.Kind == "master" })
	if !hasMaster {
		t.Fatal("the completed package has no master manifest")
	}
	if hardware, software := fixture.runs(t); hardware != 1 || software != 1 {
		t.Fatalf("runs = %d hardware, %d software; want one each", hardware, software)
	}
	media := slices.IndexFunc(final, func(resource storage.CreatePlaybackResourceParams) bool {
		return resource.Kind == "media"
	})
	if media < 0 {
		t.Fatal("the completed package has no media playlist")
	}
	body, err := os.ReadFile(filepath.Join(service.config.PersistentRoot, final[media].StorageKey))
	if err != nil || !strings.Contains(string(body), "#EXT-X-START:TIME-OFFSET=2.000,PRECISE=YES") {
		t.Fatalf("software did not publish the requested offset: %v", err)
	}

	state := breaker.State()
	if !breaker.Open("/dev/dri/renderD128") || state.LastPlaybackStall == nil ||
		state.LastPlaybackStall.Stage != hardwarestall.StageFirstOutput ||
		state.LastPlaybackStall.Device != "/dev/dri/renderD128" ||
		state.LastPlaybackStall.SessionID != "wedged-session" || state.LastPlaybackStall.SceneID != "scene-vr" {
		t.Fatalf("breaker after the stall = %+v", state)
	}
	if !slices.Equal(recorder.keys, []string{"vaapi-tuple"}) || recorder.succeeded[0] {
		t.Fatalf("capability results = %v %v; want one failure", recorder.keys, recorder.succeeded)
	}
	if _, _, executors := repository.snapshot(); !slices.Equal(executors, []string{"software"}) {
		t.Fatalf("session executors = %v; want software", executors)
	}
}

// TestUnkillableHardwareTranscodeDoesNotBlockTheSoftwareFallback is the
// stubborn-process acceptance: a hardware FFmpeg that never exits, even
// after SIGKILL (blocked in the kernel), is abandoned after the kill grace
// and the session still finishes in software.
func TestUnkillableHardwareTranscodeDoesNotBlockTheSoftwareFallback(t *testing.T) {
	previous := hardwarestall.KillGrace
	hardwarestall.KillGrace = 100 * time.Millisecond
	t.Cleanup(func() { hardwarestall.KillGrace = previous })
	fixture := newStallFixture(t, "exit 99")
	repository := newStallRepository(fixture.work)
	service := fixture.service(t, repository, DeliveryConfig{HardwareStall: hardwarestall.New(0),
		FirstOutputDeadline: time.Second})
	stuck := hardwarestall.NewCommand(424242, "ffmpeg")
	t.Cleanup(func() {
		select {
		case <-stuck.Exited():
		default:
			stuck.Finish(nil)
		}
	})
	service.startCommand = func(command *exec.Cmd) (*hardwarestall.Command, error) {
		if slices.Contains(command.Args, "h264_vaapi") {
			// The process never starts and never exits: Wait cannot return.
			return stuck, nil
		}
		return hardwarestall.Start(command, nil)
	}
	started := time.Now()
	if err := service.Start(context.Background(), "stubborn-session"); err != nil {
		t.Fatal(err)
	}
	awaitPackage(t, repository, 30*time.Second)
	if elapsed := time.Since(started); elapsed > 15*time.Second {
		t.Fatalf("the fallback waited %s for an unkillable process", elapsed)
	}
	if status := hardwarestall.AbandonedStatus(); !strings.Contains(status, "pid 424242") {
		t.Fatalf("the abandoned hardware FFmpeg is not in the operator status: %q", status)
	}
	stuck.Finish(nil)
	if status := hardwarestall.AbandonedStatus(); strings.Contains(status, "pid 424242") {
		t.Fatalf("an exited FFmpeg is still listed: %q", status)
	}
}

func TestEncoderMilestonesAcrossWrites(t *testing.T) {
	m := &encoderMilestones{started: time.Now(), progress: &firstFrame{}}
	m.Write([]byte("D"))
	if m.progress.seen.Load() {
		t.Fatal("input is not an encoded frame")
	}
	first := m.input
	m.Write([]byte("\nD\nE\n"))
	if first.IsZero() || m.input != first || !m.done || !m.progress.seen.Load() {
		t.Fatal("expected first input and packet markers across writes")
	}
}

// The metadata lookup is usually fast even when the first media read
// stalls. Cover both launch and failure without starting an actual FFmpeg.
func TestColdSourceAdmissionDuringFFmpegOpen(t *testing.T) {
	for _, tc := range []struct {
		name  string
		watch ffmpegWatch
		limit int
	}{
		{"viewer", ffmpegWatch{publisher: &packagePublisher{}}, 0},
		{"refill", ffmpegWatch{publisher: &packagePublisher{started: true}}, -1},
		{"download", ffmpegWatch{publisher: &packagePublisher{}, session: storage.PlaybackSession{Purpose: storage.PlaybackPurposeDownload}}, -1},
		{"offline", ffmpegWatch{}, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := NewStreamingMonitor(time.Minute)
			s := &DeliveryService{config: DeliveryConfig{Streaming: m, FFmpegPath: "ffmpeg"}}
			called := false
			s.startCommand = func(*exec.Cmd) (*hardwarestall.Command, error) {
				called = true
				if got := m.BackgroundMediaLimit(); got != tc.limit {
					t.Errorf("background limit during launch = %d, want %d", got, tc.limit)
				}
				return nil, fmt.Errorf("simulated launch failure")
			}
			err := s.superviseFFmpeg(t.Context(), nil, tc.watch)
			if !called || err == nil || m.BackgroundMediaLimit() != -1 || m.resolving.Load() != 0 {
				t.Fatalf("launch failure left a reservation: %v", err)
			}
		})
	}
}
