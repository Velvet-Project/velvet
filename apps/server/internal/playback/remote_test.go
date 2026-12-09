package playback

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/generatedassets"
	"github.com/Velvet-Project/velvet-server/internal/hardwarestall"
	"github.com/Velvet-Project/velvet-server/internal/hwgraph"
	"github.com/Velvet-Project/velvet-server/internal/mediaexec"
	"github.com/Velvet-Project/velvet-server/internal/mediaruntime"
	"github.com/Velvet-Project/velvet-server/internal/remotetranscode"
	"github.com/Velvet-Project/velvet-server/internal/remotetranscodeconfig"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

type fakeRemoteRunner struct {
	mu                sync.Mutex
	jobs              []remotetranscode.Job
	start             func(context.Context, remotetranscode.Job) (*hardwarestall.Command, error)
	softwareWorker    func() (string, int, bool)
	alternateSoftware func() (string, int, bool)
	encoders          []generatedassets.Capability
	// featureless names workers that report no features (older workers).
	featureless map[string]bool
}

func (runner *fakeRemoteRunner) Start(ctx context.Context, job remotetranscode.Job) (*hardwarestall.Command, error) {
	runner.mu.Lock()
	copied := job
	copied.Arguments = slices.Clone(job.Arguments)
	runner.jobs = append(runner.jobs, copied)
	fn := runner.start
	runner.mu.Unlock()
	if fn == nil {
		return nil, errors.New("fake remote runner start not set")
	}
	return fn(ctx, job)
}

func (runner *fakeRemoteRunner) Encoders() []generatedassets.Capability {
	return runner.encoders
}

func (runner *fakeRemoteRunner) SoftwareWorker(need []string, exclude ...string) (string, int, bool) {
	pick := runner.softwareWorker
	if len(exclude) > 0 {
		pick = runner.alternateSoftware
	}
	if pick == nil {
		return "", 0, false
	}
	name, threads, ok := pick()
	if ok && !runner.Supports(name, need...) {
		return "", 0, false
	}
	return name, threads, ok
}

func (runner *fakeRemoteRunner) Supports(worker string, features ...string) bool {
	return len(features) == 0 || !runner.featureless[worker]
}

func (runner *fakeRemoteRunner) recorded() []remotetranscode.Job {
	runner.mu.Lock()
	defer runner.mu.Unlock()
	return slices.Clone(runner.jobs)
}

// runFakeRemoteEncode executes a real local software libx264 HLS encode from
// job.Source into job.Dir and returns a *hardwarestall.Command matching the
// remote runner contract.
func runFakeRemoteEncode(ctx context.Context, ffmpeg string, job remotetranscode.Job, realtime bool) (*hardwarestall.Command, error) {
	args := []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-y"}
	if realtime {
		args = append(args, "-re")
	}
	args = append(args,
		"-i", job.Source,
		"-map", "0:v:0",
		"-c:v", "libx264", "-preset", "ultrafast", "-tune", "zerolatency",
		"-force_key_frames", "expr:gte(t,n_forced*2)",
		"-an",
		"-f", "hls", "-hls_time", "2", "-hls_playlist_type", "event",
		"-hls_segment_type", "fmp4", "-hls_flags", "independent_segments+temp_file",
		"-hls_fmp4_init_filename", "init.mp4", "-hls_segment_filename", "segment-%06d.m4s",
		"media.m3u8",
	)
	cmd := exec.CommandContext(ctx, ffmpeg, args...)
	cmd.Dir = job.Dir
	cmd.Stdout = job.Stdout
	cmd.Stderr = job.Stderr
	return hardwarestall.Start(cmd, nil)
}

func TestRemoteHardwareSessionPassesWorkerLocalSelectorAndPublishes(t *testing.T) {
	fixture := newStallFixture(t, "exit 99")
	fixture.work.Session.Executor = "vaapi"
	fixture.work.Session.ExecutorDevice = "remote:w1:/dev/dri/renderD128"
	fixture.work.Session.CapabilityKey = "playback-sensed:remote:w1:vaapi:vaapi-1:live-hls:abc"

	repository := newStallRepository(fixture.work)
	var encodeModeDevice string
	runner := &fakeRemoteRunner{
		start: func(ctx context.Context, job remotetranscode.Job) (*hardwarestall.Command, error) {
			return runFakeRemoteEncode(ctx, fixture.ffmpeg, job, false)
		},
	}
	service := fixture.service(t, repository, DeliveryConfig{
		HardwareStall: hardwarestall.New(0),
		GraphBuild:    cpuScaleBuild,
		EncodeMode: func(executor, device string) string {
			encodeModeDevice = device
			if executor == "vaapi" && device == "remote:w1:/dev/dri/renderD128" {
				return "low_power_on"
			}
			return ""
		},
		Remote: runner,
	})

	if err := service.Start(context.Background(), "remote-hw-session"); err != nil {
		t.Fatal(err)
	}
	final := awaitPackage(t, repository, 30*time.Second)
	hasMaster := false
	for _, resource := range final {
		if resource.Kind == "master" {
			hasMaster = true
		}
	}
	if !hasMaster {
		t.Fatal("completed remote hardware package has no master manifest")
	}

	if encodeModeDevice != "remote:w1:/dev/dri/renderD128" {
		t.Fatalf("EncodeMode received %q, want full remote selector", encodeModeDevice)
	}
	jobs := runner.recorded()
	if len(jobs) != 1 {
		t.Fatalf("remote jobs = %d, want 1", len(jobs))
	}
	job := jobs[0]
	if job.Worker != "w1" {
		t.Fatalf("worker = %q, want w1", job.Worker)
	}
	joined := strings.Join(job.Arguments, " ")
	if !strings.Contains(joined, "/dev/dri/renderD128") {
		t.Fatalf("arguments missing worker-local device selector: %q", joined)
	}
	if strings.Contains(joined, "remote:w1:") {
		t.Fatalf("arguments leaked remote: prefix into worker FFmpeg args: %q", joined)
	}
	if !strings.Contains(joined, "-i "+mediaexec.RemoteSourceInput) {
		t.Fatalf("arguments missing RemoteSourceInput placeholder: %q", joined)
	}
	if !strings.Contains(joined, "-low_power 1") {
		t.Fatalf("arguments missing encodeMode option -low_power 1: %q", joined)
	}
	if hardware, software := fixture.runs(t); hardware != 0 || software != 0 {
		t.Fatalf("local runs = %d hardware, %d software; want 0", hardware, software)
	}
}

func TestRemoteFailureFallbackOnlyRemembersBadPackages(t *testing.T) {
	for _, tc := range []struct {
		name         string
		firstError   error
		startFails   bool
		wantAttempts int
	}{
		{name: "start failure", firstError: errors.New("connection refused"), startFails: true, wantAttempts: 2},
		{name: "lost connection", firstError: remotetranscode.ErrUnavailable, wantAttempts: 2},
		{name: "completed invalid package", wantAttempts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newStallFixture(t, "exit 99")
			session := fixture.work.Session
			session.BlobID = "remote-playback-blob"
			session.ExecutorDevice = "remote:w1:/dev/dri/renderD128"
			repository := newStallRepository(fixture.work)
			runner := &fakeRemoteRunner{}
			runner.start = func(ctx context.Context, job remotetranscode.Job) (*hardwarestall.Command, error) {
				if len(runner.recorded()) > 1 {
					return runFakeRemoteEncode(ctx, fixture.ffmpeg, job, false)
				}
				if tc.startFails {
					return nil, tc.firstError
				}
				command := hardwarestall.NewCommand(0, "remote:"+job.Worker)
				command.Finish(tc.firstError)
				return command, nil
			}
			service := fixture.service(t, repository, DeliveryConfig{
				HardwareStall: hardwarestall.New(0),
				GraphBuild:    cpuScaleBuild,
				Remote:        runner,
			})
			input := filepath.Join(fixture.source, "fixture.mp4")
			firstOutput, secondOutput := t.TempDir(), t.TempDir()
			defer forgetStage(firstOutput)
			defer forgetStage(secondOutput)
			if fallback, err := service.invokeFFmpeg(context.Background(), input, firstOutput, session); !fallback || err != nil {
				t.Fatalf("first session fallback = %t, err = %v", fallback, err)
			}

			session.ID = "next-session"
			if _, err := service.invokeFFmpeg(context.Background(), input, secondOutput, session); err != nil {
				t.Fatalf("next session: %v", err)
			}
			if attempts := len(runner.recorded()); attempts != tc.wantAttempts {
				t.Fatalf("remote attempts in two sessions = %d, want %d", attempts, tc.wantAttempts)
			}
		})
	}
}

func TestRemoteFailureAfterPublicationReturnsRestartRequired(t *testing.T) {
	for _, tc := range []struct {
		name     string
		executor string
		device   string
		soft     bool
	}{
		{"remote hardware", "vaapi", "remote:w1:/dev/dri/renderD128", false},
		{"remote software", "software", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newStallFixture(t, "exit 99")
			fixture.work.Session.Executor = tc.executor
			fixture.work.Session.ExecutorDevice = tc.device

			repository := newStallRepository(fixture.work)
			runner := &fakeRemoteRunner{
				softwareWorker: func() (string, int, bool) {
					if tc.soft {
						return "w1", 4, true
					}
					return "", 0, false
				},
				start: func(ctx context.Context, job remotetranscode.Job) (*hardwarestall.Command, error) {
					encodeCtx, cancelEncode := context.WithCancel(ctx)
					inner, err := runFakeRemoteEncode(encodeCtx, fixture.ffmpeg, job, true)
					if err != nil {
						cancelEncode()
						return nil, err
					}
					outer := hardwarestall.NewCommand(0, "remote:"+job.Worker)
					go func() {
						defer cancelEncode()
						// Wait for the first publication, then simulate a mid-stream worker drop.
						select {
						case <-repository.published:
							cancelEncode()
							_, _ = inner.Wait(encodeCtx)
							outer.Finish(errors.New("connection to the worker w1 lost"))
						case <-ctx.Done():
							cancelEncode()
							_, _ = inner.Wait(encodeCtx)
							outer.Finish(ctx.Err())
						case <-inner.Exited():
							outer.Finish(errors.New("connection to the worker w1 lost"))
						}
					}()
					return outer, nil
				},
			}
			service := fixture.service(t, repository, DeliveryConfig{
				HardwareStall: hardwarestall.New(0),
				GraphBuild:    cpuScaleBuild,
				Remote:        runner,
			})

			if err := service.Start(context.Background(), "remote-midstream-fail"); err != nil {
				t.Fatal(err)
			}
			code := awaitFailure(t, repository, 30*time.Second)
			if code != RestartRequiredCode {
				t.Fatalf("failure code = %q, want %q", code, RestartRequiredCode)
			}
		})
	}
}

func TestRemoteSoftwareRunsOnWorkerAndRetriesLocallyOnPrePublicationFailure(t *testing.T) {
	t.Run("runs remotely with worker threads", func(t *testing.T) {
		fixture := newStallFixture(t, "exit 99")
		fixture.work.Session.Executor = "software"
		fixture.work.Session.ExecutorDevice = ""

		repository := newStallRepository(fixture.work)
		runner := &fakeRemoteRunner{
			softwareWorker: func() (string, int, bool) { return "w1", 10, true },
			start: func(ctx context.Context, job remotetranscode.Job) (*hardwarestall.Command, error) {
				return runFakeRemoteEncode(ctx, fixture.ffmpeg, job, false)
			},
		}
		service := fixture.service(t, repository, DeliveryConfig{
			HardwareStall:   hardwarestall.New(0),
			SoftwareThreads: 2,
			Remote:          runner,
		})

		if err := service.Start(context.Background(), "remote-sw-session"); err != nil {
			t.Fatal(err)
		}
		awaitPackage(t, repository, 30*time.Second)

		jobs := runner.recorded()
		if len(jobs) != 1 || jobs[0].Worker != "w1" {
			t.Fatalf("remote jobs = %+v, want 1 job on w1", jobs)
		}
		joined := strings.Join(jobs[0].Arguments, " ")
		// splitSoftwareThreads(10) -> decode 6, encode 4.
		if !strings.Contains(joined, "-threads 6") || !strings.Contains(joined, "-threads 4") {
			t.Fatalf("remote software threads did not come from worker (10 -> 6/4): %q", joined)
		}
		if hardware, software := fixture.runs(t); hardware != 0 || software != 0 {
			t.Fatalf("local runs = %d hardware, %d software; want 0", hardware, software)
		}
	})

	t.Run("retries locally once when remote software fails before publication", func(t *testing.T) {
		fixture := newStallFixture(t, "exit 99")
		fixture.work.Session.Executor = "software"
		fixture.work.Session.ExecutorDevice = ""

		repository := newStallRepository(fixture.work)
		runner := &fakeRemoteRunner{
			softwareWorker: func() (string, int, bool) { return "w1", 8, true },
			start: func(context.Context, remotetranscode.Job) (*hardwarestall.Command, error) {
				return nil, errors.New("worker w1 unreachable")
			},
		}
		service := fixture.service(t, repository, DeliveryConfig{
			HardwareStall: hardwarestall.New(0),
			Remote:        runner,
		})

		if err := service.Start(context.Background(), "remote-sw-retry"); err != nil {
			t.Fatal(err)
		}
		awaitPackage(t, repository, 30*time.Second)

		if len(runner.recorded()) != 1 {
			t.Fatalf("remote software attempts = %d, want 1", len(runner.recorded()))
		}
		if hardware, software := fixture.runs(t); hardware != 0 || software != 1 {
			t.Fatalf("local runs = %d hardware, %d software; want 0 hardware, 1 software", hardware, software)
		}
	})

	t.Run("copy-only plan stays local", func(t *testing.T) {
		fixture := newStallFixture(t, "exit 99")
		plan, _ := json.Marshal(transcode.Plan{
			Intent:             transcode.IntentRemux,
			Video:              transcode.Stream{Action: transcode.ActionCopy, SourceCodec: "h264", OutputCodec: "h264"},
			Audio:              transcode.Stream{Action: transcode.ActionOmit},
			Subtitle:           transcode.Stream{Action: transcode.ActionOmit},
			ExpectedDurationMS: 8000,
		})
		fixture.work.Session.Intent = string(IntentRemux)
		fixture.work.Session.Executor = "none"
		fixture.work.Session.ExecutorDevice = ""
		fixture.work.Session.StreamPlanJSON = string(plan)

		repository := newStallRepository(fixture.work)
		runner := &fakeRemoteRunner{
			softwareWorker: func() (string, int, bool) { return "w1", 8, true },
			start: func(context.Context, remotetranscode.Job) (*hardwarestall.Command, error) {
				t.Error("copy-only session was sent to remote runner")
				return nil, errors.New("unexpected remote call")
			},
		}
		service := fixture.service(t, repository, DeliveryConfig{
			HardwareStall: hardwarestall.New(0),
			Remote:        runner,
		})

		if err := service.Start(context.Background(), "copy-local-session"); err != nil {
			t.Fatal(err)
		}
		awaitPackage(t, repository, 30*time.Second)
		if len(runner.recorded()) != 0 {
			t.Fatalf("copy-only session invoked remote runner %d times", len(runner.recorded()))
		}
	})
}

func TestRemoteWorkerAcceptsPlaybackArguments(t *testing.T) {
	for _, tc := range []struct {
		name, executor, selector, mode string
		decode                         decodeSite
		vod, hdr, derived, hevc, drop  bool
		projection, stereo             string
		eye                            *transcode.EyeRegion
		unknownSize                    bool
	}{
		{name: "NVENC", executor: "nvidia", selector: "0"},
		{name: "VA-API", executor: "vaapi", selector: "/dev/dri/renderD128", mode: "low_power_on"},
		{name: "QSV", executor: "qsv", selector: "/dev/dri/renderD129", mode: "low_power_on"},
		{name: "VideoToolbox", executor: "videotoolbox"},
		{name: "AMF", executor: "amf", selector: "0"},
		{name: "V4L2 M2M", executor: "v4l2m2m"},
		{name: "software", executor: "software"},
		{name: "VA-API CPU decode", executor: "vaapi", selector: "/dev/dri/renderD128", decode: decodeOnCPU},
		{name: "QSV CPU decode", executor: "qsv", selector: "/dev/dri/renderD129", decode: decodeOnCPU},
		{name: "on-demand seek", executor: "nvidia", selector: "0", vod: true},
		{name: "on-demand with the audio drop", executor: "nvidia", selector: "0", vod: true, drop: true},
		{name: "HDR tone map", executor: "vaapi", selector: "/dev/dri/renderD128", hdr: true},
		{name: "derived 2D", executor: "nvidia", selector: "0", derived: true},
		{name: "flat side-by-side on AMF", executor: "amf", selector: "0", derived: true, projection: "rectilinear", stereo: "side_by_side"},
		{name: "flat top-bottom in software", executor: "software", derived: true, projection: "rectilinear", stereo: "top_bottom"},
		{name: "HDR flat side-by-side", executor: "nvidia", selector: "0", hdr: true, derived: true, projection: "rectilinear", stereo: "side_by_side"},
		{name: "right eye first", executor: "amf", selector: "0", derived: true, projection: "rectilinear", stereo: "side_by_side",
			eye: &transcode.EyeRegion{U: 0.5, V: 0, Width: 0.5, Height: 1}},
		{name: "unknown source size", executor: "nvidia", selector: "0", derived: true, unknownSize: true},
		{name: "flat mono in software", executor: "software", derived: true, projection: "rectilinear", stereo: "mono"},
		{name: "flat mono on AMF", executor: "amf", selector: "0", derived: true, projection: "rectilinear", stereo: "mono"},
		{name: "HEVC output", executor: "qsv", selector: "/dev/dri/renderD129", hevc: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan := transcode.Plan{
				Video:       transcode.Stream{Action: transcode.ActionTranscode, SourceCodec: "h264", OutputCodec: "h264"},
				Audio:       transcode.Stream{Action: transcode.ActionTranscode},
				Subtitle:    transcode.Stream{Action: transcode.ActionOmit},
				SourceWidth: 3840, SourceHeight: 1920, ExpectedWidth: 1280, ExpectedHeight: 720,
				ExpectedFrameRate: 30, ExpectedBitrate: 5_000_000, ExpectedAudioBitrate: 192_000,
				AudioSourceLayout: "7.1.4", OutputLevel: "4.1", ToneMapHDR: tc.hdr, ExpectedDurationMS: 6000,
			}
			if tc.hevc {
				plan.Video.OutputCodec, plan.OutputLevel = "hevc", "5.1"
			}
			plan.EyeRegion = tc.eye
			if tc.unknownSize {
				plan.SourceWidth, plan.SourceHeight = 0, 0
			}
			session := storage.PlaybackSession{Executor: tc.executor, ExecutorDevice: "remote:w1:" + tc.selector}
			if tc.derived {
				session.ViewMode, session.Projection, session.StereoLayout = string(ViewModeDerived2D), "equirectangular", "side_by_side"
				if tc.projection != "" {
					session.Projection, session.StereoLayout = tc.projection, tc.stereo
				}
			}
			planJSON, err := json.Marshal(plan)
			if err != nil {
				t.Fatal(err)
			}
			session.StreamPlanJSON = string(planJSON)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			runner := &fakeRemoteRunner{
				softwareWorker: func() (string, int, bool) { return "w1", 4, true },
				start: func(context.Context, remotetranscode.Job) (*hardwarestall.Command, error) {
					cancel()
					return nil, context.Canceled
				},
			}
			service := DeliveryService{config: DeliveryConfig{
				Remote: runner, EncodeMode: func(string, string) string { return tc.mode },
				HEVCClass: func(string, string, hwgraph.Operation) hwgraph.HEVCClass { return hwgraph.HEVC4K },
			}}
			if tc.drop {
				// An FFmpeg whose noise filter has the drop expression.
				service.config.FFmpegPath = filepath.Join(t.TempDir(), "ffmpeg")
				if err := os.WriteFile(service.config.FFmpegPath,
					[]byte("#!/bin/sh\necho 'noise AVOptions:'\necho '  -drop              <string>'\n"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			root := t.TempDir()
			defer forgetStage(root)
			var publisher *packagePublisher
			if tc.vod {
				session.StartPositionMS = 2000
				publisher = &packagePublisher{vod: newVODRunner(root, session,
					vodGridPlan(playbackStreamPlan(session).ExpectedDurationMS), nil)}
			}
			err = service.invokeFFmpegExecutor(ctx, "source.mp4", root, session, tc.executor, tc.decode, publisher)
			jobs := runner.recorded()
			if !errors.Is(err, context.Canceled) || len(jobs) != 1 {
				t.Fatalf("expected one remote attempt stopped by the runner, got %d attempts and %v", len(jobs), err)
			}
			args := jobs[0].Arguments
			if tc.vod && !slices.Contains(args, "-ss") {
				t.Fatalf("on-demand run missing seek: %q", args)
			}
			if mediaexec.HasNegativeAudioDrop(args) != tc.drop {
				t.Fatalf("audio drop %t, want %t: %q", !tc.drop, tc.drop, args)
			}
			if _, err := mediaexec.RemoteFFmpegArgs(args, "http://127.0.0.1:41234/source"); err != nil {
				t.Fatalf("worker rejected playback arguments: %v\n%q", err, args)
			}
		})
	}
}

func TestRemoteBusyRetriesNextWorkerWithItsOwnArguments(t *testing.T) {
	for _, executor := range []string{"software", "vaapi"} {
		t.Run(executor, func(t *testing.T) {
			fixture := newStallFixture(t, "exit 99")
			session := fixture.work.Session
			session.Executor = executor
			session.ExecutorDevice = ""
			expected := []string{"-threads 3", "-threads 2"}
			if executor == "vaapi" {
				session.ExecutorDevice = "remote:w1:/dev/dri/renderD128"
				expected = []string{"/dev/dri/renderD130", "-low_power 1"}
			}
			runner := &fakeRemoteRunner{
				softwareWorker:    func() (string, int, bool) { return "w1", 10, true },
				alternateSoftware: func() (string, int, bool) { return "w2", 5, true },
				encoders: []generatedassets.Capability{
					{Backend: "nvidia", RuntimeSelector: "remote:other:0"},
					{Backend: "vaapi", RuntimeSelector: "remote:w1:/dev/dri/renderD129"},
					{Backend: "vaapi", RuntimeSelector: "remote:w2:/dev/dri/renderD130"},
				},
				start: func(ctx context.Context, job remotetranscode.Job) (*hardwarestall.Command, error) {
					if job.Worker == "w1" {
						return nil, remotetranscode.ErrBusy
					}
					return runFakeRemoteEncode(ctx, fixture.ffmpeg, job, false)
				},
			}
			service := fixture.service(t, newStallRepository(fixture.work), DeliveryConfig{
				HardwareStall: hardwarestall.New(0),
				GraphBuild:    cpuScaleBuild,
				EncodeMode: func(_, selector string) string {
					if selector == "remote:w2:/dev/dri/renderD130" {
						return "low_power_on"
					}
					return ""
				},
				Remote: runner,
			})
			if err := service.invokeFFmpegExecutor(t.Context(), filepath.Join(fixture.source, "fixture.mp4"), t.TempDir(), session, executor, decodeOnDevice); err != nil {
				t.Errorf("transcode after a busy worker: %v", err)
			}
			jobs := runner.recorded()
			if len(jobs) != 2 || jobs[0].Worker != "w1" || jobs[1].Worker != "w2" {
				t.Fatalf("expected workers w1 then w2, got %+v", jobs)
			}
			args := strings.Join(jobs[1].Arguments, " ")
			for _, value := range expected {
				if !strings.Contains(args, value) {
					t.Errorf("retry args missing %q: %s", value, args)
				}
			}
		})
	}
}

func TestRemoteHEVCDeliveryRequiresProofForEveryWorker(t *testing.T) {
	const original = "remote:w1:/dev/dri/renderD128"
	const alternate = "remote:w2:/dev/dri/renderD130"
	const provenWorker = "remote:w3:/dev/dri/renderD131"
	for _, tc := range []struct {
		name  string
		class func(string, hwgraph.Operation) hwgraph.HEVCClass
		want  []string
	}{
		{name: "proof lost before delivery", class: func(string, hwgraph.Operation) hwgraph.HEVCClass {
			return hwgraph.HEVCNone
		}},
		{name: "a CPU-decode proof cannot authorize GPU decode", class: func(_ string, op hwgraph.Operation) hwgraph.HEVCClass {
			if op == hwgraph.PlaybackEncode {
				return hwgraph.HEVC8K
			}
			return hwgraph.HEVCNone
		}},
		{name: "busy worker retries only where rate and size fit", class: func(device string, _ hwgraph.Operation) hwgraph.HEVCClass {
			if device == alternate {
				return hwgraph.HEVC4K
			}
			return hwgraph.HEVC8K
		}, want: []string{"w1", "w3"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan, err := json.Marshal(transcode.Plan{
				Video: transcode.Stream{Action: transcode.ActionTranscode, SourceCodec: "h264", OutputCodec: "hevc"},
				Audio: transcode.Stream{Action: transcode.ActionOmit}, Subtitle: transcode.Stream{Action: transcode.ActionOmit},
				SourceWidth: 4096, SourceHeight: 2160, ExpectedWidth: 4096, ExpectedHeight: 2160,
				ExpectedFrameRate: 60, OutputLevel: "5.1",
			})
			if err != nil {
				t.Fatal(err)
			}
			session := storage.PlaybackSession{Executor: "vaapi", ExecutorDevice: original, StreamPlanJSON: string(plan)}
			runner := &fakeRemoteRunner{
				encoders: []generatedassets.Capability{
					{Backend: "vaapi", RuntimeSelector: alternate}, {Backend: "vaapi", RuntimeSelector: provenWorker},
				},
				start: func(_ context.Context, job remotetranscode.Job) (*hardwarestall.Command, error) {
					if job.Worker == "w1" {
						return nil, remotetranscode.ErrBusy
					}
					return nil, remotetranscode.ErrUnavailable
				},
			}
			service := &DeliveryService{config: DeliveryConfig{
				Remote: runner, HardwareStall: hardwarestall.New(0),
				HEVCClass: func(_, selector string, op hwgraph.Operation) hwgraph.HEVCClass { return tc.class(selector, op) },
			}}
			err = service.invokeFFmpegExecutor(t.Context(), "input.mp4", t.TempDir(), session, session.Executor, decodeOnDevice)
			if !errors.Is(err, remotetranscode.ErrUnavailable) {
				t.Errorf("delivery error = %v, want remote unavailable", err)
			}
			var workers []string
			for _, job := range runner.recorded() {
				workers = append(workers, job.Worker)
			}
			if !slices.Equal(workers, tc.want) {
				t.Errorf("started jobs on %v, want %v", workers, tc.want)
			}
		})
	}
}

type remoteOnlyCapabilities struct {
	pool *remotetranscode.Pool
}

func (source remoteOnlyCapabilities) GeneratedAssetCapabilities(context.Context) ([]generatedassets.Capability, error) {
	return nil, nil
}

func (source remoteOnlyCapabilities) SensedPlaybackEncoders(context.Context) ([]generatedassets.Capability, error) {
	return source.pool.Encoders(), nil
}

func TestRemotePlaybackPlanAndDeliveryAgreeOnHEVCProof(t *testing.T) {
	const worker = "w1"
	const runtimeVersion = "n8.1.4"
	key := []byte("test-worker-key-0123456789abcdefghijklmn")
	for _, tc := range []struct {
		name, codec string
		proof       hwgraph.PlaybackProbe
		h264Only    bool
	}{
		{name: "proven 4K is rate limited at 60 fps", codec: "hevc", proof: hwgraph.PlaybackProbe{State: hwgraph.ProbeProven, HEVCClass: hwgraph.HEVC4K}},
		{name: "HEVC is probing", codec: "h264", proof: hwgraph.PlaybackProbe{State: hwgraph.ProbeProbing}},
		{name: "HEVC failed with a proven CPU-decode graph", codec: "h264", proof: hwgraph.PlaybackProbe{State: hwgraph.ProbeFailed}},
		{name: "client excludes HEVC", codec: "h264", proof: hwgraph.PlaybackProbe{State: hwgraph.ProbeProven, HEVCClass: hwgraph.HEVC4K}, h264Only: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			auth := remotetranscode.NewAuthenticator(map[string][]byte{worker: key})
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
				_, nonce, ok := auth.VerifyRequest(request, remotetranscode.DirServerToWorker, nil)
				if !ok {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				w.Header().Set(remotetranscode.ProofHeader, remotetranscode.ComputeProof(key, remotetranscode.ProofWorkerResponse, nonce))
				_ = json.NewEncoder(w).Encode(remotetranscode.CapabilitiesResponse{
					Protocol: remotetranscode.ProtocolVersion, Worker: worker, Ready: true, MaxJobs: 1,
					Runtime: remotetranscode.RuntimeInfo{Version: runtimeVersion, BuildConfiguration: "--enable-gpl"},
					Devices: []remotetranscode.DeviceCapability{{
						Backend: "vaapi", Selector: intelNode, DeviceID: "vaapi-1", EncodeMode: "default",
						H264: hwgraph.PlaybackProbe{State: hwgraph.ProbeProven}, H264CPUDecode: hwgraph.PlaybackProbe{State: hwgraph.ProbeProven},
						HEVC: tc.proof, HEVCCPUDecode: hwgraph.PlaybackProbe{State: hwgraph.ProbeProven, HEVCClass: hwgraph.HEVC8K},
					}},
				})
			}))
			defer endpoint.Close()
			pool, err := remotetranscode.NewPool(remotetranscodeconfig.ServerConfig{
				Workers: []remotetranscodeconfig.WorkerEndpoint{{Name: worker, URL: endpoint.URL, Key: key}},
			}, nil, func() mediaruntime.Identity {
				return mediaruntime.Identity{State: mediaruntime.StateIdentified, Version: runtimeVersion, BuildConfiguration: "--enable-gpl"}
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = pool.Close() })
			pool.PollOnce(t.Context())
			class := func(executor, selector string, operation hwgraph.Operation) hwgraph.HEVCClass {
				class, _ := pool.HEVCClass(executor, selector, operation)
				return class
			}

			request := hevcHeadset
			if tc.h264Only {
				request.Capabilities.VideoCodecs = []string{"h264"}
			}
			plan, created, err := resolveHEVC(t, "remote-hevc", request, class, func(service *Service) {
				service.capabilities = remoteOnlyCapabilities{pool: pool}
			})
			if err != nil {
				t.Fatal(err)
			}
			if created.ExecutorDevice != "remote:"+worker+":"+intelNode || plan.Streams.Video.OutputCodec != tc.codec {
				t.Fatalf("planned codec %q on %q, want %q on the worker", plan.Streams.Video.OutputCodec, created.ExecutorDevice, tc.codec)
			}
			if tc.codec == "hevc" && (plan.Streams.ExpectedWidth != 2974 || plan.Streams.ExpectedHeight != 1486) {
				t.Errorf("60 fps HEVC plan = %dx%d, want 2974x1486", plan.Streams.ExpectedWidth, plan.Streams.ExpectedHeight)
			}

			runner := &fakeRemoteRunner{start: func(context.Context, remotetranscode.Job) (*hardwarestall.Command, error) {
				return nil, remotetranscode.ErrUnavailable
			}}
			delivery := &DeliveryService{config: DeliveryConfig{Remote: runner, HEVCClass: class}}
			session := created.PendingSession()
			_ = delivery.invokeFFmpegExecutor(t.Context(), "input.mp4", t.TempDir(), session, session.Executor, decodeOnDevice)
			jobs := runner.recorded()
			if len(jobs) != 1 || jobs[0].Worker != worker || !strings.Contains(strings.Join(jobs[0].Arguments, " "), "-c:v "+tc.codec+"_vaapi") {
				t.Fatalf("delivery did not submit the planned %s encode to %s: %+v", tc.codec, worker, jobs)
			}
		})
	}
}
