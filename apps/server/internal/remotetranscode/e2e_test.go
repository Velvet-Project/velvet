package remotetranscode

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/buildinfo"
	"github.com/Velvet-Project/velvet-server/internal/mediaexec"
	"github.com/Velvet-Project/velvet-server/internal/mediaruntime"
	"github.com/Velvet-Project/velvet-server/internal/remotetranscodeconfig"
)

func testMediaTool(t *testing.T, env, fallback string) string {
	t.Helper()
	if pinned := strings.TrimSpace(os.Getenv(env)); pinned != "" {
		path, err := exec.LookPath(pinned)
		if err != nil {
			t.Fatalf("pinned %s is missing: %v", fallback, err)
		}
		return path
	}
	path, err := exec.LookPath(fallback)
	if err != nil {
		t.Skipf("%s is not on PATH and %s is unset", fallback, env)
	}
	return path
}

func generateTestClip(t *testing.T, ffmpeg string, seconds int) string {
	t.Helper()
	clip := filepath.Join(t.TempDir(), "source.mp4")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	args := []string{
		"-nostdin", "-v", "error",
		"-f", "lavfi", "-i", "testsrc2=size=320x180:rate=15",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000",
		"-t", strconv.Itoa(seconds),
		"-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", "-g", "30",
		"-c:a", "aac", "-b:a", "96k",
		"-movflags", "+faststart",
		"-y", clip,
	}
	output, err := mediaexec.FFmpeg(ctx, ffmpeg, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("generate test clip: %v (%s)", err, strings.TrimSpace(string(output)))
	}
	return clip
}

func waitForTestWorker(t *testing.T, worker *Worker) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := worker.WaitReady(ctx); err != nil {
		t.Fatalf("worker WaitReady: %v", err)
	}
}

func TestWorkerAndServerEndToEnd(t *testing.T) {
	ffmpeg := testMediaTool(t, "VELVET_FFMPEG_PATH", "ffmpeg")
	ffprobe := testMediaTool(t, "VELVET_FFPROBE_PATH", "ffprobe")

	clip := generateTestClip(t, ffmpeg, 12)
	pinned := buildinfo.PinnedMediaBinaries(runtime.GOARCH)
	serverIdentity := mediaruntime.Identify(context.Background(), ffmpeg, ffprobe, mediaruntime.Pinned{
		FFmpegSHA256:   pinned.FFmpegSHA256,
		FFprobeSHA256:  pinned.FFprobeSHA256,
		ParityVerified: pinned.ParityVerified,
	})
	if serverIdentity.Error != "" {
		t.Fatalf("identify server FFmpeg: %s", serverIdentity.Error)
	}

	key := []byte(testWorkerKeyA)
	registry := NewSourceRegistry()
	auth := NewAuthenticator(map[string][]byte{"gpu1": key})

	// Real loopback SourceServer.
	sourceServer, err := StartSourceServer("127.0.0.1:0", "", "", registry, auth)
	if err != nil {
		t.Fatal(err)
	}
	defer sourceServer.Close()

	scratchDir := t.TempDir()
	worker, err := NewWorker(context.Background(), remotetranscodeconfig.WorkerConfig{
		Name:            "gpu1",
		Key:             key,
		Addr:            "127.0.0.1:0",
		ServerURL:       "http://" + sourceServer.Addr(),
		ScratchDir:      scratchDir,
		MaxJobs:         4,
		FFmpegPath:      ffmpeg,
		FFprobePath:     ffprobe,
		SoftwareThreads: 2,
		LogLevel:        "info",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer worker.Close()

	waitForTestWorker(t, worker)

	workerHandler := worker.Handler()
	workerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/jobs" {
			w = &exitObservingWriter{ResponseWriter: w, onExit: func() {
				worker.mu.Lock()
				active := len(worker.active)
				worker.mu.Unlock()
				if active != 0 {
					t.Errorf("worker still counts %d active jobs while writing the terminal frame", active)
				}
			}}
		}
		workerHandler.ServeHTTP(w, r)
	}))
	defer workerSrv.Close()

	pool, err := NewPool(remotetranscodeconfig.ServerConfig{
		Workers: []remotetranscodeconfig.WorkerEndpoint{{Name: "gpu1", URL: workerSrv.URL, Key: key}},
	}, registry, func() mediaruntime.Identity { return serverIdentity }, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	pool.PollOnce(context.Background())

	playbackOutputs := regexp.MustCompile(`^(media\.m3u8|init\.mp4|segment-[0-9]{6,}\.m4s)$`)
	hlsArgs := []string{
		"-hide_banner", "-loglevel", "info", "-nostdin", "-y",
		"-i", mediaexec.RemoteSourceInput,
		"-map", "0:v:0", "-map", "0:a:0",
		"-c:v", "libx264", "-preset", "ultrafast", "-tune", "zerolatency", "-threads", "2",
		"-force_key_frames", "expr:gte(t,n_forced*2)",
		"-c:a", "aac", "-b:a", "96k",
		"-f", "hls", "-hls_time", "2", "-hls_playlist_type", "event",
		"-hls_segment_type", "fmp4", "-hls_flags", "independent_segments+temp_file",
		"-hls_fmp4_init_filename", "init.mp4", "-hls_segment_filename", "segment-%06d.m4s",
		"media.m3u8",
	}

	t.Run("successful HLS encode with ordering invariant", func(t *testing.T) {
		outDir := t.TempDir()
		var stderrBuf bytes.Buffer
		var orderViolation string
		var orderMu sync.Mutex
		stopPoll := make(chan struct{})
		pollDone := make(chan struct{})
		go func() {
			defer close(pollDone)
			ticker := time.NewTicker(5 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-stopPoll:
					return
				case <-ticker.C:
					body, err := os.ReadFile(filepath.Join(outDir, "media.m3u8"))
					if err != nil {
						continue
					}
					for _, ref := range parsePlaylistRefs(body) {
						if _, statErr := os.Stat(filepath.Join(outDir, ref.name)); statErr != nil {
							orderMu.Lock()
							if orderViolation == "" {
								orderViolation = "media.m3u8 listed missing file " + ref.name
							}
							orderMu.Unlock()
						}
					}
				}
			}
		}()

		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		cmd, err := pool.Start(ctx, Job{
			Worker:    "gpu1",
			Arguments: hlsArgs,
			Source:    clip,
			Dir:       outDir,
			Outputs:   playbackOutputs,
			Stderr:    &stderrBuf,
		})
		if err != nil {
			close(stopPoll)
			<-pollDone
			t.Fatalf("pool.Start: %v", err)
		}
		select {
		case <-cmd.Exited():
		case <-ctx.Done():
			t.Fatal("timed out waiting for remote encode")
		}
		close(stopPoll)
		<-pollDone

		if waitErr, _ := cmd.Wait(ctx); waitErr != nil {
			t.Fatalf("cmd.Wait returned error: %v (stderr: %s)", waitErr, stderrBuf.String())
		}
		orderMu.Lock()
		violation := orderViolation
		orderMu.Unlock()
		if violation != "" {
			t.Fatalf("ordering invariant violated: %s", violation)
		}

		// Verify init.mp4, media.m3u8 with ENDLIST, every segment exists, no *.tmp left.
		manifestBytes, err := os.ReadFile(filepath.Join(outDir, "media.m3u8"))
		if err != nil {
			t.Fatalf("read media.m3u8: %v", err)
		}
		manifest := string(manifestBytes)
		if !strings.Contains(manifest, "#EXT-X-ENDLIST") {
			t.Fatalf("media.m3u8 missing #EXT-X-ENDLIST:\n%s", manifest)
		}
		if _, err := os.Stat(filepath.Join(outDir, "init.mp4")); err != nil {
			t.Fatalf("init.mp4 missing: %v", err)
		}
		refs := parsePlaylistRefs(manifestBytes)
		if len(refs) < 2 {
			t.Fatalf("expected init + segments in media.m3u8, got %+v", refs)
		}
		for _, ref := range refs {
			if _, err := os.Stat(filepath.Join(outDir, ref.name)); err != nil {
				t.Fatalf("listed file %q missing: %v", ref.name, err)
			}
		}
		entries, err := os.ReadDir(outDir)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if strings.HasSuffix(entry.Name(), ".tmp") {
				t.Fatalf("leftover .tmp file in output dir: %s", entry.Name())
			}
		}

		// ffprobe reads the completed package.
		probeOut, err := mediaexec.FFprobe(ctx, ffprobe, "-v", "error", "-show_format", "-show_streams",
			filepath.Join(outDir, "media.m3u8")).CombinedOutput()
		if err != nil {
			t.Fatalf("ffprobe failed on remote HLS package: %v (%s)", err, strings.TrimSpace(string(probeOut)))
		}

		// stderr passed through.
		if stderrBuf.Len() == 0 {
			t.Fatal("expected FFmpeg stderr output to pass through")
		}

		// The terminal frame follows scratch cleanup and releases the slot.
		assertWorkerScratchEmpty(t, scratchDir)

	})

	t.Run("failing FFmpeg names exit code", func(t *testing.T) {
		outDir := t.TempDir()
		badSource := filepath.Join(t.TempDir(), "invalid.mp4")
		if err := os.WriteFile(badSource, []byte("invalid media"), 0o600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		cmd, err := pool.Start(ctx, Job{
			Worker:    "gpu1",
			Arguments: hlsArgs,
			Source:    badSource,
			Dir:       outDir,
			Outputs:   playbackOutputs,
		})
		if err != nil {
			t.Fatalf("pool.Start: %v", err)
		}
		waitErr, _ := cmd.Wait(ctx)
		if waitErr == nil || !strings.Contains(waitErr.Error(), "exited with code") {
			t.Fatalf("expected non-zero exit code error, got %v", waitErr)
		}
	})

	t.Run("cancellation mid-encode cleans up worker and revokes source", func(t *testing.T) {
		sourceRequested := make(chan string, 1)
		var firstFetch sync.Once
		capRegistry := NewSourceRegistry()
		capAuth := NewAuthenticator(map[string][]byte{"gpu1": key})
		baseHandler := SourceHandler(capRegistry, capAuth)
		capServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id := strings.TrimPrefix(r.URL.Path, "/v1/source/")
			first := false
			firstFetch.Do(func() {
				first = true
				sourceRequested <- id
			})
			if first {
				<-r.Context().Done()
				return
			}
			baseHandler.ServeHTTP(w, r)
		}))
		defer capServer.Close()

		cancelScratch := t.TempDir()
		cancelWorker, err := NewWorker(context.Background(), remotetranscodeconfig.WorkerConfig{
			Name: "gpu1", Key: key, Addr: "127.0.0.1:0", ServerURL: capServer.URL,
			ScratchDir: cancelScratch, MaxJobs: 2, FFmpegPath: ffmpeg, FFprobePath: ffprobe,
			SoftwareThreads: 2, LogLevel: "info",
		})
		if err != nil {
			t.Fatal(err)
		}
		defer cancelWorker.Close()
		waitForTestWorker(t, cancelWorker)
		jobDone := make(chan struct{})
		workerHandler := cancelWorker.Handler()
		cancelWorkerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			workerHandler.ServeHTTP(w, r)
			if r.URL.Path == "/v1/jobs" {
				close(jobDone)
			}
		}))
		defer cancelWorkerSrv.Close()

		cancelPool, err := NewPool(remotetranscodeconfig.ServerConfig{
			Workers: []remotetranscodeconfig.WorkerEndpoint{{Name: "gpu1", URL: cancelWorkerSrv.URL, Key: key}},
		}, capRegistry, func() mediaruntime.Identity { return serverIdentity }, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer cancelPool.Close()
		cancelPool.PollOnce(context.Background())

		jobCtx, cancelJob := context.WithCancel(t.Context())
		defer cancelJob()
		cmd, err := cancelPool.Start(jobCtx, Job{
			Worker: "gpu1", Arguments: hlsArgs, Source: clip, Dir: t.TempDir(), Outputs: playbackOutputs,
		})
		if err != nil {
			t.Fatalf("pool.Start: %v", err)
		}

		var sourceID string
		select {
		case sourceID = <-sourceRequested:
		case <-time.After(5 * time.Second):
			t.Fatal("worker never requested source from server")
		}

		cancelJob()
		awaitWorkerEvent(t, cmd.Exited(), 2*time.Second, "canceled command exit")
		awaitWorkerEvent(t, jobDone, 3*time.Second, "worker job cleanup")
		assertWorkerScratchEmpty(t, cancelScratch)

		// Source registration must be revoked (signed request returns 404).
		req, _ := http.NewRequest(http.MethodGet, capServer.URL+"/v1/source/"+sourceID, nil)
		if _, err := SignRequest(req, "gpu1", key, DirWorkerToServer, nil, time.Now()); err != nil {
			t.Fatal(err)
		}
		resp, err := capServer.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("revoked source returned status %d, want 404", resp.StatusCode)
		}
	})

	t.Run("dropped worker connection ends run and marks worker down", func(t *testing.T) {
		dropScratch := t.TempDir()
		sourceRequested := make(chan struct{})
		var firstFetch sync.Once
		pendingSource := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			firstFetch.Do(func() { close(sourceRequested) })
			<-r.Context().Done()
		}))
		defer pendingSource.Close()
		dropWorker, err := NewWorker(context.Background(), remotetranscodeconfig.WorkerConfig{
			Name: "gpu1", Key: key, Addr: "127.0.0.1:0", ServerURL: pendingSource.URL,
			ScratchDir: dropScratch, MaxJobs: 2, FFmpegPath: ffmpeg, FFprobePath: ffprobe,
			SoftwareThreads: 2, LogLevel: "info",
		})
		if err != nil {
			t.Fatal(err)
		}
		defer dropWorker.Close()
		dropWorker.heartbeatInterval = 100 * time.Millisecond
		waitForTestWorker(t, dropWorker)
		dropSrv := httptest.NewServer(dropWorker.Handler())
		defer dropSrv.Close()

		dropPool, err := NewPool(remotetranscodeconfig.ServerConfig{
			Workers: []remotetranscodeconfig.WorkerEndpoint{{Name: "gpu1", URL: dropSrv.URL, Key: key}},
		}, registry, func() mediaruntime.Identity { return serverIdentity }, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer dropPool.Close()
		dropPool.PollOnce(context.Background())

		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		cmd, err := dropPool.Start(ctx, Job{
			Worker: "gpu1", Arguments: hlsArgs, Source: clip, Dir: t.TempDir(), Outputs: playbackOutputs,
		})
		if err != nil {
			t.Fatalf("pool.Start: %v", err)
		}
		awaitWorkerEvent(t, sourceRequested, 5*time.Second, "source request before dropping the connection")
		dropSrv.CloseClientConnections()
		dropSrv.Close()

		select {
		case <-cmd.Exited():
		case <-time.After(5 * time.Second):
			t.Fatal("job did not end after worker connections closed")
		}
		if err, _ := cmd.Wait(context.Background()); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("dropped connection returned %v, want ErrUnavailable", err)
		}
		if !dropPool.WorkerDown("gpu1") {
			t.Fatal("worker was not marked down after dropped connection")
		}
	})

	fakeCapabilities := (&fakeCapsWorker{key: key, caps: CapabilitiesResponse{
		Protocol: ProtocolVersion, Ready: true, MaxJobs: 1,
		Runtime: RuntimeInfo{Version: serverIdentity.Version, BuildConfiguration: serverIdentity.BuildConfiguration},
	}}).handler("gpu1")

	t.Run("silent worker triggers idle deadline", func(t *testing.T) {
		silentAuth := NewAuthenticator(map[string][]byte{"gpu1": key})
		unblock := make(chan struct{})
		silentSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/capabilities" {
				fakeCapabilities.ServeHTTP(w, r)
				return
			}
			var buf bytes.Buffer
			_, _ = buf.ReadFrom(r.Body)
			_, nonce, ok := silentAuth.VerifyRequest(r, DirServerToWorker, buf.Bytes())
			if !ok {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set(ProofHeader, ComputeProof(key, ProofWorkerResponse, nonce))
			w.WriteHeader(http.StatusOK)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			select {
			case <-unblock:
			case <-r.Context().Done():
			}
		}))
		defer func() {
			close(unblock)
			silentSrv.Close()
		}()

		silentPool, err := NewPool(remotetranscodeconfig.ServerConfig{
			Workers: []remotetranscodeconfig.WorkerEndpoint{{Name: "gpu1", URL: silentSrv.URL, Key: key}},
		}, NewSourceRegistry(), func() mediaruntime.Identity { return serverIdentity }, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer silentPool.Close()
		silentPool.SetIdleTimeout(200 * time.Millisecond)
		silentPool.PollOnce(context.Background())

		cmd, err := silentPool.Start(context.Background(), Job{
			Worker: "gpu1", Arguments: hlsArgs, Source: clip, Dir: t.TempDir(), Outputs: playbackOutputs,
		})
		if err != nil {
			t.Fatalf("pool.Start: %v", err)
		}
		select {
		case <-cmd.Exited():
		case <-time.After(3 * time.Second):
			t.Fatal("silent worker did not trigger idle deadline")
		}
		waitErr, _ := cmd.Wait(context.Background())
		if !errors.Is(waitErr, ErrUnavailable) || !strings.Contains(waitErr.Error(), "silent") {
			t.Fatalf("expected silent worker error, got %v", waitErr)
		}
		if !silentPool.WorkerDown("gpu1") {
			t.Fatal("silent worker was not marked down")
		}
	})

	t.Run("unreachable worker fails fast and is marked down", func(t *testing.T) {
		disconnected := httptest.NewServer(fakeCapabilities)
		defer disconnected.Close()
		downPool, err := NewPool(remotetranscodeconfig.ServerConfig{
			Workers: []remotetranscodeconfig.WorkerEndpoint{{Name: "gpu1", URL: disconnected.URL, Key: key}},
		}, NewSourceRegistry(), func() mediaruntime.Identity { return serverIdentity }, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer downPool.Close()
		downPool.PollOnce(context.Background())
		disconnected.Close()

		started := time.Now()
		if _, err := downPool.Start(context.Background(), Job{
			Worker: "gpu1", Arguments: hlsArgs, Source: clip, Dir: t.TempDir(), Outputs: playbackOutputs,
		}); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("unreachable worker returned %v, want ErrUnavailable", err)
		}
		if elapsed := time.Since(started); elapsed > 3*time.Second {
			t.Fatalf("unreachable worker took %s to fail", elapsed)
		}
		if !downPool.WorkerDown("gpu1") {
			t.Fatal("unreachable worker was not marked down")
		}
	})

	t.Run("worker without right key is refused on proof failure", func(t *testing.T) {
		impostor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/capabilities" {
				fakeCapabilities.ServeHTTP(w, r)
				return
			}
			w.Header().Set(ProofHeader, ComputeProof([]byte(testWorkerKeyB), ProofWorkerResponse, "wrong"))
			w.WriteHeader(http.StatusOK)
		}))
		defer impostor.Close()

		impostorPool, err := NewPool(remotetranscodeconfig.ServerConfig{
			Workers: []remotetranscodeconfig.WorkerEndpoint{{Name: "gpu1", URL: impostor.URL, Key: key}},
		}, NewSourceRegistry(), func() mediaruntime.Identity { return serverIdentity }, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer impostorPool.Close()
		impostorPool.PollOnce(context.Background())

		if _, err := impostorPool.Start(context.Background(), Job{
			Worker: "gpu1", Arguments: hlsArgs, Source: clip, Dir: t.TempDir(), Outputs: playbackOutputs,
		}); err == nil {
			t.Fatal("worker with wrong proof was accepted")
		}
		if !impostorPool.WorkerDown("gpu1") {
			t.Fatal("impostor worker was not marked down")
		}
	})
}

func awaitWorkerEvent(t *testing.T, event <-chan struct{}, timeout time.Duration, description string) {
	t.Helper()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-event:
	case <-timer.C:
		t.Fatalf("timed out waiting for %s", description)
	}
}

func assertWorkerScratchEmpty(t *testing.T, scratch string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(scratch, "jobs"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("worker scratch jobs = %v, err = %v, want empty directory", entries, err)
	}
}

type exitObservingWriter struct {
	http.ResponseWriter
	onExit func()
}

func (writer *exitObservingWriter) Unwrap() http.ResponseWriter {
	return writer.ResponseWriter
}

func (writer *exitObservingWriter) Flush() {
	_ = http.NewResponseController(writer.ResponseWriter).Flush()
}

func (writer *exitObservingWriter) Write(data []byte) (int, error) {
	if len(data) == 5 && data[0] == FrameExit {
		writer.onExit()
	}
	return writer.ResponseWriter.Write(data)
}
