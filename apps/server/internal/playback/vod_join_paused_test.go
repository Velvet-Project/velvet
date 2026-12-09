package playback

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// perSessionVODRepository claims every session as the same package work
// under its own ID, as two viewers of one title are.
type perSessionVODRepository struct {
	*vodRepository
	codes *sync.Map
}

func (repository perSessionVODRepository) ClaimPlaybackSession(_ context.Context, id string) (storage.PlaybackSessionWork, error) {
	work := repository.work
	work.Session.ID = id
	return work, nil
}

func (repository perSessionVODRepository) FailPlaybackSessionWithCode(_ context.Context, id, code string) error {
	repository.codes.Store(id, code)
	repository.failures <- id
	return nil
}

type lockedBuffer struct {
	mu sync.Mutex
	bytes.Buffer
}

func (buffer *lockedBuffer) Write(p []byte) (int, error) {
	buffer.mu.Lock()
	defer buffer.mu.Unlock()
	return buffer.Buffer.Write(p)
}

func (buffer *lockedBuffer) contains(text string) bool {
	buffer.mu.Lock()
	defer buffer.mu.Unlock()
	return strings.Contains(buffer.String(), text)
}

// TestViewerJoiningAPausedRunGetsItsPlaylist: a first viewer's on-demand run
// pauses far ahead of it; a second viewer of the same title joins that run and
// gets its playlist at once, instead of waiting for segments it cannot ask for.
func TestViewerJoiningAPausedRunGetsItsPlaylist(t *testing.T) {
	logs := &lockedBuffer{}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	service, repository, demand := pausedVODDelivery(t, 0)
	if err := service.Start(context.Background(), "first"); err != nil {
		t.Fatal(err)
	}
	waitForVODMedia(t, repository.vodRepository, "first")
	demand.SegmentRequested("first", 1)
	for deadline := time.Now().Add(90 * time.Second); !logs.contains("pauses ahead of its viewers"); {
		if time.Now().After(deadline) {
			t.Fatal("the first viewer's run never paused ahead of it")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := service.Start(context.Background(), "second"); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(20 * time.Second)
	for len(repository.byKind("second", "media")) == 0 {
		select {
		case <-repository.published:
		case <-deadline:
			t.Fatal("a viewer joining the paused run got no playlist")
		}
	}
	if !logs.contains("a viewer joined a paused on-demand run") {
		t.Fatal("the catch-up was not logged")
	}
}

// TestIdlePausedRunEndsAsARestart: a viewer that left without ending its
// session stops asking; its paused run ends after the idle time, and the
// session ends as a restart, so a viewer coming back resumes at its position.
func TestIdlePausedRunEndsAsARestart(t *testing.T) {
	service, repository, _ := pausedVODDelivery(t, 2*time.Second)
	if err := service.Start(context.Background(), "first"); err != nil {
		t.Fatal(err)
	}
	select {
	case id := <-repository.failures:
		if code, _ := repository.codes.Load(id); id != "first" || code != RestartRequiredCode {
			t.Fatalf("session %s ended with %v; want first as %s", id, code, RestartRequiredCode)
		}
	case <-repository.done:
		t.Fatal("the package completed instead of pausing")
	case <-time.After(60 * time.Second):
		t.Fatal("an idle paused run never ended")
	}
	if err := service.Start(context.Background(), "returning"); err != nil {
		t.Fatal(err)
	}
	waitForVODMedia(t, repository.vodRepository, "returning")
}

func pausedVODDelivery(t *testing.T, idle time.Duration) (*DeliveryService, perSessionVODRepository, *DemandTracker) {
	t.Helper()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg unavailable")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe unavailable")
	}
	// A short throttle, so a real-time run pauses ahead of its viewer in seconds.
	previousAhead, previousWithin := vodThrottleAhead, vodResumeWithin
	vodThrottleAhead, vodResumeWithin = 5, 2
	t.Cleanup(func() { vodThrottleAhead, vodResumeWithin = previousAhead, previousWithin })

	source := t.TempDir()
	input := filepath.Join(source, "fixture.mp4")
	if output, err := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=160x90:rate=25",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000", "-t", "60", "-c:v", "libx264", "-g", "50",
		"-keyint_min", "50", "-sc_threshold", "0", "-preset", "ultrafast", "-pix_fmt", "yuv420p", "-c:a", "aac",
		"-shortest", input).CombinedOutput(); err != nil {
		t.Fatalf("create fixture: %v %s", err, output)
	}
	content, err := os.ReadFile(input)
	if err != nil {
		t.Fatal(err)
	}
	plan, _ := json.Marshal(transcode.Plan{Intent: transcode.IntentDirect,
		Video:              transcode.Stream{Action: transcode.ActionCopy, SourceCodec: "h264", OutputCodec: "h264"},
		Audio:              transcode.Stream{Action: transcode.ActionTranscode, SourceCodec: "aac", OutputCodec: "aac"},
		Subtitle:           transcode.Stream{Action: transcode.ActionOmit},
		ExpectedDurationMS: 60_000})
	repository := perSessionVODRepository{codes: &sync.Map{}, vodRepository: &vodRepository{
		deliveryRepositoryStub: deliveryRepositoryStub{work: storage.PlaybackSessionWork{
			Session: storage.PlaybackSession{Intent: "direct", Executor: "none", SceneID: "scene",
				EditionID: "edition", StreamPlanJSON: string(plan)},
			SourceSHA256: fmt.Sprintf("%x", sha256.Sum256(content)),
			Locations:    []storage.PlaybackLocation{{SourceRoot: source, RelativePath: "fixture.mp4"}},
		}},
		resources: map[string]map[string]storage.CreatePlaybackResourceParams{},
		published: make(chan string, 1024), done: make(chan string, 4), failures: make(chan string, 4),
	}}
	root := t.TempDir()
	demand := NewDemandTracker()
	// The first viewer is at its first segment, so its run gets far ahead and pauses.
	demand.SegmentRequested("first", 1)
	// Packaging runs in real time, so the throttle is reached between checks.
	wrapper := filepath.Join(t.TempDir(), "ffmpeg-realtime")
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\ncase \"$*\" in *framecrc*|*-h\\ bsf=noise*) exec "+shellQuote(ffmpeg)+
		" \"$@\";; esac\nexec "+shellQuote(ffmpeg)+" -re \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	service, err := NewDeliveryService(repository, DeliveryConfig{FFmpegPath: wrapper, FFprobePath: ffprobe,
		RuntimeRoot: t.TempDir(), PersistentRoot: root, Timeout: 5 * time.Minute, Concurrency: 1, VOD: true,
		Demand: demand, PausedIdle: idle})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.Close() })
	return service, repository, demand
}
