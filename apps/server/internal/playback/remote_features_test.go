package playback

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/generatedassets"
	"github.com/Velvet-Project/velvet-server/internal/hardwarestall"
	"github.com/Velvet-Project/velvet-server/internal/remotetranscode"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// sensedRemoteWorkers senses one VAAPI encoder on each named remote worker, in order.
type sensedRemoteWorkers []string

func (sensedRemoteWorkers) GeneratedAssetCapabilities(context.Context) ([]generatedassets.Capability, error) {
	return nil, nil
}

func (workers sensedRemoteWorkers) SensedPlaybackEncoders(context.Context) ([]generatedassets.Capability, error) {
	encoders := make([]generatedassets.Capability, 0, len(workers))
	for _, worker := range workers {
		encoders = append(encoders, generatedassets.Capability{Backend: "vaapi",
			Key: "playback-sensed:remote:" + worker + ":vaapi:vaapi-1", RuntimeSelector: "remote:" + worker + ":" + intelNode})
	}
	return encoders, nil
}

// TestPlannerPassesOverWorkersWithoutAudioStreams: an older worker (no
// features) is still chosen for a default-track conversion; a conversion of
// another audio stream goes to a worker with the feature, else runs locally.
func TestPlannerPassesOverWorkersWithoutAudioStreams(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		workers sensedRemoteWorkers
		index   int64
		want    string
	}{
		{"default track on the old worker", sensedRemoteWorkers{"old1", "new1"}, 0, "remote:old1:" + intelNode},
		{"second track skips the old worker", sensedRemoteWorkers{"old1", "new1"}, 1, "remote:new1:" + intelNode},
		{"second track runs locally without a capable worker", sensedRemoteWorkers{"old1"}, 1, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			graph := audioStreamGraph("ac3")
			rendition := &graph.Editions[0].Presentations[0].Renditions[0].Rendition
			rendition.VideoCodec = "hevc"
			catalog := audioCatalog{countingCatalog: &countingCatalog{graph: graph}, audio: rendition.AudioStreams, known: true}
			service := New(catalog, tc.workers)
			service.SetDelivery(&deliveryStarterStub{})
			service.SetRemoteSupports(func(selector string, features []string) bool {
				return !strings.HasPrefix(selector, "remote:old1:")
			})
			plan, err := service.Resolve(context.Background(), "scene-1", Request{AudioStreamIndex: tc.index,
				Capabilities: ClientCapabilities{Containers: []string{"mp4"}, VideoCodecs: []string{"h264"},
					AudioCodecs: []string{"aac", "ac3"}, Projections: []string{"rectilinear"}, StereoLayouts: []string{"mono"},
					MaxWidth: 1920, MaxHeight: 1080, MaxBitrate: 20_000_000, AllowRemux: true, AllowTranscode: true}})
			if err != nil {
				t.Fatal(err)
			}
			if plan.Streams.Video.Action != transcode.ActionTranscode || plan.Streams.AudioStreamIndex != tc.index {
				t.Fatalf("plan streams = %+v", plan.Streams)
			}
			if got := catalog.created.ExecutorDevice; got != tc.want {
				t.Fatalf("executor device = %q (%s), want %q", got, plan.Executor.Preferred, tc.want)
			}
			if tc.want == "" && plan.Executor.Preferred != "software" {
				t.Fatalf("executor = %s, want local software", plan.Executor.Preferred)
			}
		})
	}
}

// TestDeliveryKeepsOldWorkersForTheDefaultTrack: a remote software run of the
// default track goes to a worker without features; a run of another audio
// stream stays local when no worker has the feature.
func TestDeliveryKeepsOldWorkersForTheDefaultTrack(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		index  int64
		remote bool
	}{{0, true}, {1, false}} {
		planJSON, err := json.Marshal(transcode.Plan{
			Video:    transcode.Stream{Action: transcode.ActionTranscode, SourceCodec: "hevc", OutputCodec: "h264"},
			Audio:    transcode.Stream{Action: transcode.ActionCopy, SourceCodec: "ac3", OutputCodec: "ac3"},
			Subtitle: transcode.Stream{Action: transcode.ActionOmit}, AudioStreamIndex: tc.index,
			SourceWidth: 1920, SourceHeight: 1080, ExpectedWidth: 1280, ExpectedHeight: 720, ExpectedBitrate: 4_000_000,
			ExpectedDurationMS: 6000,
		})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		runner := &fakeRemoteRunner{
			featureless:    map[string]bool{"old1": true},
			softwareWorker: func() (string, int, bool) { return "old1", 4, true },
			start: func(context.Context, remotetranscode.Job) (*hardwarestall.Command, error) {
				cancel()
				return nil, context.Canceled
			},
		}
		local := 0
		service := DeliveryService{config: DeliveryConfig{Remote: runner},
			startCommand: func(*exec.Cmd) (*hardwarestall.Command, error) {
				local++
				cancel()
				return nil, context.Canceled
			}}
		root := t.TempDir()
		session := storage.PlaybackSession{Executor: "software", StreamPlanJSON: string(planJSON)}
		err = service.invokeFFmpegExecutor(ctx, "source.mp4", root, session, "software", decodeOnDevice, nil)
		forgetStage(root)
		cancel()
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("index %d: %v", tc.index, err)
		}
		if jobs := runner.recorded(); (len(jobs) == 1) != tc.remote || (tc.remote && jobs[0].Worker != "old1") ||
			(local == 1) == tc.remote {
			t.Fatalf("index %d: remote jobs %d, local runs %d; want remote %v", tc.index, len(jobs), local, tc.remote)
		}
	}
}

// pickedAudioSession is a hardware conversion session on device whose plan maps audio stream index.
func pickedAudioSession(t *testing.T, device string, index int64) storage.PlaybackSession {
	t.Helper()
	planJSON, err := json.Marshal(transcode.Plan{
		Video:    transcode.Stream{Action: transcode.ActionTranscode, SourceCodec: "h264", OutputCodec: "h264"},
		Audio:    transcode.Stream{Action: transcode.ActionCopy, SourceCodec: "ac3", OutputCodec: "ac3"},
		Subtitle: transcode.Stream{Action: transcode.ActionOmit}, AudioStreamIndex: index,
		SourceWidth: 1920, SourceHeight: 1080, ExpectedWidth: 1280, ExpectedHeight: 720, ExpectedBitrate: 4_000_000,
		ExpectedDurationMS: 6000,
	})
	if err != nil {
		t.Fatal(err)
	}
	return storage.PlaybackSession{ID: "session-1", Executor: "vaapi", ExecutorDevice: device, StreamPlanJSON: string(planJSON)}
}

// TestHardwareDeliveryKeepsOtherAudioStreamsOffOldWorkers: a stored session
// on an older worker's GPU still runs the default track there; another audio
// stream is unavailable there, so delivery falls back locally.
func TestHardwareDeliveryKeepsOtherAudioStreamsOffOldWorkers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		index int64
		jobs  int
	}{{0, 1}, {1, 0}} {
		runner := &fakeRemoteRunner{featureless: map[string]bool{"old1": true},
			start: func(context.Context, remotetranscode.Job) (*hardwarestall.Command, error) {
				return nil, remotetranscode.ErrUnavailable
			}}
		delivery := &DeliveryService{config: DeliveryConfig{Remote: runner}}
		session := pickedAudioSession(t, "remote:old1:"+intelNode, tc.index)
		root := t.TempDir()
		err := delivery.invokeFFmpegExecutor(t.Context(), "input.mp4", root, session, "vaapi", decodeOnDevice)
		forgetStage(root)
		if !errors.Is(err, remotetranscode.ErrUnavailable) {
			t.Fatalf("index %d: %v, want remote unavailable", tc.index, err)
		}
		if jobs := runner.recorded(); len(jobs) != tc.jobs {
			t.Fatalf("index %d: %d jobs on the old worker, want %d", tc.index, len(jobs), tc.jobs)
		}
	}
}

// TestBusyRetrySkipsWorkersWithoutTheFeature: a busy worker's run of another
// audio stream retries on a worker with the feature, never an older one.
func TestBusyRetrySkipsWorkersWithoutTheFeature(t *testing.T) {
	t.Parallel()
	for _, executor := range []string{"software", "vaapi"} {
		session := pickedAudioSession(t, "remote:new1:"+intelNode, 1)
		session.Executor = executor
		if executor == "software" {
			session.ExecutorDevice = ""
		}
		runner := &fakeRemoteRunner{featureless: map[string]bool{"old1": true},
			softwareWorker:    func() (string, int, bool) { return "new1", 4, true },
			alternateSoftware: func() (string, int, bool) { return "old1", 4, true },
			encoders: []generatedassets.Capability{
				{Backend: "vaapi", RuntimeSelector: "remote:old1:/dev/dri/renderD129"},
				{Backend: "vaapi", RuntimeSelector: "remote:new2:/dev/dri/renderD130"},
			},
			start: func(_ context.Context, job remotetranscode.Job) (*hardwarestall.Command, error) {
				if job.Worker == "new1" {
					return nil, remotetranscode.ErrBusy
				}
				return nil, remotetranscode.ErrUnavailable
			}}
		delivery := &DeliveryService{config: DeliveryConfig{Remote: runner, HardwareStall: hardwarestall.New(0)}}
		root := t.TempDir()
		_ = delivery.invokeFFmpegExecutor(t.Context(), "input.mp4", root, session, executor, decodeOnDevice)
		forgetStage(root)
		var workers []string
		for _, job := range runner.recorded() {
			workers = append(workers, job.Worker)
		}
		if executor == "vaapi" && strings.Join(workers, ",") != "new1,new2" {
			t.Fatalf("%s: jobs on %v, want new1 then new2", executor, workers)
		}
		if executor == "software" && strings.Join(workers, ",") != "new1" {
			// The only alternate is old1: no retry, as with no free worker.
			t.Fatalf("%s: jobs on %v, want new1 only", executor, workers)
		}
	}
}
