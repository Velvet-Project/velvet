package remotetranscode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/hardwarestall"
	"github.com/Velvet-Project/velvet-server/internal/hwgraph"
	"github.com/Velvet-Project/velvet-server/internal/mediaruntime"
	"github.com/Velvet-Project/velvet-server/internal/remotetranscodeconfig"
)

type fakeCapsWorker struct {
	mu       sync.Mutex
	key      []byte
	caps     CapabilitiesResponse
	status   int
	badProof bool
	raw      string
}

func (f *fakeCapsWorker) handler(name string) http.Handler {
	auth := NewAuthenticator(map[string][]byte{name: f.key})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, nonce, ok := auth.VerifyRequest(r, DirServerToWorker, nil)
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		caps := f.caps
		status := f.status
		badProof := f.badProof
		raw := f.raw
		f.mu.Unlock()
		if badProof {
			w.Header().Set(ProofHeader, "invalid")
		} else {
			w.Header().Set(ProofHeader, ComputeProof(f.key, ProofWorkerResponse, nonce))
		}
		if status != 0 {
			w.WriteHeader(status)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if raw != "" {
			_, _ = w.Write([]byte(raw))
			return
		}
		_ = json.NewEncoder(w).Encode(caps)
	})
}

func provenTestDevice(backend, selector, id, mode string, cpuDecode bool) DeviceCapability {
	proven := hwgraph.PlaybackProbe{State: hwgraph.ProbeProven}
	failed := hwgraph.PlaybackProbe{State: hwgraph.ProbeFailed}
	device := DeviceCapability{Backend: backend, Selector: selector, DeviceID: id, EncodeMode: mode,
		H264: proven, H264CPUDecode: failed, HEVC: failed, HEVCCPUDecode: failed}
	if cpuDecode {
		device.H264CPUDecode = proven
	}
	return device
}

func TestPoolAcceptanceRejectionEncodersCapacityAndRecovery(t *testing.T) {
	serverIdentity := mediaruntime.Identity{
		State:              mediaruntime.StateIdentified,
		Version:            "n8.1.3",
		BuildConfiguration: "--enable-gpl --enable-libx264",
		Packaged:           true,
	}
	var idMu sync.Mutex
	currentID := func() mediaruntime.Identity {
		idMu.Lock()
		defer idMu.Unlock()
		return serverIdentity
	}
	serverBuild := func() hwgraph.Build {
		return hwgraph.NewBuild(nil, []string{"h264_qsv", "h264_vaapi", "libx264"}, nil)
	}

	w1 := &fakeCapsWorker{
		key: []byte(testWorkerKeyA),
		caps: CapabilitiesResponse{
			Protocol:        ProtocolVersion,
			Worker:          "gpu1",
			Version:         "dev",
			Runtime:         RuntimeInfo{Version: "n8.1.3", BuildConfiguration: "--enable-gpl --enable-libx264", Packaged: true},
			Ready:           true,
			MaxJobs:         2,
			SoftwareThreads: 16,
			Devices: []DeviceCapability{
				provenTestDevice("qsv", "/dev/dri/renderD128", "qsv-111", "low_power_on", true),
				provenTestDevice("vaapi", "/dev/dri/renderD128", "vaapi-111", "default", false),
				// Not in serverBuild encoders -> must be filtered out.
				provenTestDevice("nvidia", "0", "nvidia-000", "default", true),
			},
		},
	}
	w2 := &fakeCapsWorker{
		key: []byte(testWorkerKeyB),
		caps: CapabilitiesResponse{
			Protocol:        ProtocolVersion,
			Worker:          "gpu2",
			Version:         "dev",
			Runtime:         RuntimeInfo{Version: "n8.1.3", BuildConfiguration: "--enable-gpl --enable-libx264", Packaged: true},
			Ready:           true,
			MaxJobs:         2,
			SoftwareThreads: 8,
			Devices:         []DeviceCapability{},
		},
	}

	srv1 := httptest.NewServer(w1.handler("gpu1"))
	defer srv1.Close()
	srv2 := httptest.NewServer(w2.handler("gpu2"))
	defer srv2.Close()

	pool, err := NewPool(remotetranscodeconfig.ServerConfig{
		Workers: []remotetranscodeconfig.WorkerEndpoint{
			{Name: "gpu1", URL: srv1.URL, Key: []byte(testWorkerKeyA)},
			{Name: "gpu2", URL: srv2.URL, Key: []byte(testWorkerKeyB)},
		},
		Software: true,
	}, NewSourceRegistry(), currentID, serverBuild)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	// 1. Server identity not known yet -> no worker accepted.
	idMu.Lock()
	serverIdentity.State = mediaruntime.StateIdentifying
	idMu.Unlock()
	pool.PollOnce(context.Background())
	if got := pool.Encoders(); len(got) != 0 {
		t.Fatalf("accepted workers before server identity known: %+v", got)
	}

	// 2. Server identity known -> accepted, encoders match order and build filter.
	idMu.Lock()
	serverIdentity.State = mediaruntime.StateIdentified
	idMu.Unlock()
	pool.PollOnce(context.Background())
	encoders := pool.Encoders()
	if len(encoders) != 2 {
		t.Fatalf("Encoders len = %d, want 2: %+v", len(encoders), encoders)
	}
	if encoders[0].Backend != "qsv" || encoders[0].RuntimeSelector != "remote:gpu1:/dev/dri/renderD128" ||
		encoders[0].DeviceID != "remote:gpu1:qsv-111" || encoders[0].Key != "playback-sensed:remote:gpu1:qsv:qsv-111" {
		t.Fatalf("encoder[0] = %+v", encoders[0])
	}
	if encoders[1].Backend != "vaapi" || encoders[1].RuntimeSelector != "remote:gpu1:/dev/dri/renderD128" ||
		encoders[1].Key != "playback-sensed:remote:gpu1:vaapi:vaapi-111" {
		t.Fatalf("encoder[1] = %+v", encoders[1])
	}

	// 3. Encoder mode and playback probe lookups.
	if mode, remote := pool.EncodeMode("qsv", "remote:gpu1:/dev/dri/renderD128"); !remote || mode != "low_power_on" {
		t.Fatalf("EncodeMode(qsv remote) = (%q, %v), want (low_power_on, true)", mode, remote)
	}
	if ready, remote := pool.CPUDecodeReady("qsv", "remote:gpu1:/dev/dri/renderD128"); !remote || !ready {
		t.Fatalf("CPUDecodeReady(qsv remote) = (%v, %v), want (true, true)", ready, remote)
	}
	if ready, remote := pool.CPUDecodeReady("vaapi", "remote:gpu1:/dev/dri/renderD128"); !remote || ready {
		t.Fatalf("CPUDecodeReady(vaapi remote) = (%v, %v), want (false, true)", ready, remote)
	}
	if proven, remote := pool.TranscodeProven("qsv", "remote:gpu1:/dev/dri/renderD128"); !remote || !proven {
		t.Fatalf("TranscodeProven(qsv remote) = (%v, %v), want (true, true)", proven, remote)
	}
	if proven, remote := pool.TranscodeProven("qsv", "remote:gpu1:/dev/dri/renderD129"); !remote || proven {
		t.Fatalf("TranscodeProven(unknown remote) = (%v, %v), want (false, true)", proven, remote)
	}
	if proven, remote := pool.TranscodeProven("vaapi", "/dev/dri/renderD128"); remote || proven {
		t.Fatalf("TranscodeProven(local) = (%v, %v), want (false, false)", proven, remote)
	}
	if mode, remote := pool.EncodeMode("vaapi", "/dev/dri/renderD128"); remote || mode != "" {
		t.Fatalf("EncodeMode(local) = (%q, %v), want (\"\", false)", mode, remote)
	}

	// 4. SoftwareWorker picks fewest active jobs, respects capacity.
	name, threads, ok := pool.SoftwareWorker(nil)
	if !ok || name != "gpu1" || threads != 16 {
		t.Fatalf("SoftwareWorker = (%q, %d, %v), want (gpu1, 16, true)", name, threads, ok)
	}
	pool.mu.Lock()
	pool.byName["gpu1"].activeJobs = 1
	pool.mu.Unlock()
	name, threads, ok = pool.SoftwareWorker(nil)
	if !ok || name != "gpu2" || threads != 8 {
		t.Fatalf("SoftwareWorker with gpu1 busy = (%q, %d, %v), want (gpu2, 8, true)", name, threads, ok)
	}
	// At maxJobs capacity: gpu1 excluded from Encoders().
	pool.mu.Lock()
	pool.byName["gpu1"].activeJobs = 2
	pool.mu.Unlock()
	if got := pool.Encoders(); len(got) != 0 {
		t.Fatalf("at-capacity worker still advertised encoders: %+v", got)
	}
	pool.mu.Lock()
	pool.byName["gpu1"].activeJobs = 0
	pool.mu.Unlock()

	// 5. Rejections: protocol, not ready, runtime mismatch.
	for desc, mutate := range map[string]func(*CapabilitiesResponse){
		"future protocol":            func(c *CapabilitiesResponse) { c.Protocol = ProtocolVersion + 1 },
		"not ready":                  func(c *CapabilitiesResponse) { c.Ready = false },
		"runtime mismatch":           func(c *CapabilitiesResponse) { c.Runtime.Version = "n7.0.0" },
		"max jobs above cap":         func(c *CapabilitiesResponse) { c.MaxJobs = 65 },
		"active jobs above cap":      func(c *CapabilitiesResponse) { c.ActiveJobs = c.MaxJobs + 1 },
		"software threads above cap": func(c *CapabilitiesResponse) { c.SoftwareThreads = 257 },
		"invalid backend":            func(c *CapabilitiesResponse) { c.Devices[0].Backend = "software" },
		"invalid selector":           func(c *CapabilitiesResponse) { c.Devices[0].Selector = "/dev/dri/renderD128:bad\n" },
		"invalid device ID":          func(c *CapabilitiesResponse) { c.Devices[0].DeviceID = "device:fake" },
		"invalid encode mode":        func(c *CapabilitiesResponse) { c.Devices[0].EncodeMode = "external_mode" },
	} {
		orig := w1.caps
		w1.mu.Lock()
		w1.caps.Devices = append([]DeviceCapability(nil), orig.Devices...)
		mutate(&w1.caps)
		w1.mu.Unlock()
		pool.PollOnce(context.Background())
		if got := pool.Encoders(); len(got) != 0 {
			t.Errorf("%s: expected worker rejected, got encoders %+v", desc, got)
		}
		w1.mu.Lock()
		w1.caps = orig
		w1.mu.Unlock()
	}

	// 6. Down on bad proof and recovery on next poll.
	w1.mu.Lock()
	w1.badProof = true
	w1.mu.Unlock()
	pool.PollOnce(context.Background())
	if !pool.WorkerDown("gpu1") {
		t.Fatal("worker with bad proof was not marked down")
	}
	if mode, remote := pool.EncodeMode("qsv", "remote:gpu1:/dev/dri/renderD128"); !remote || mode != "" {
		t.Fatalf("down worker EncodeMode = (%q, %v), want (\"\", true)", mode, remote)
	}
	if ready, remote := pool.CPUDecodeReady("qsv", "remote:gpu1:/dev/dri/renderD128"); !remote || ready {
		t.Fatalf("down worker CPUDecodeReady = (%v, %v), want (false, true)", ready, remote)
	}

	// Recover on next poll.
	w1.mu.Lock()
	w1.badProof = false
	w1.mu.Unlock()
	pool.PollOnce(context.Background())
	if pool.WorkerDown("gpu1") || len(pool.Encoders()) != 2 {
		t.Fatalf("worker did not recover after poll: down=%v encoders=%d", pool.WorkerDown("gpu1"), len(pool.Encoders()))
	}
}

func TestAcceptedCapabilitiesClearOnlyCurrentRemoteOutages(t *testing.T) {
	const device = "remote:gpu1:/dev/dri/renderD128"
	const unreported = "remote:gpu1:/dev/dri/renderD129"
	const local = "/dev/dri/renderD128"
	key := []byte(testWorkerKeyA)
	runtime := RuntimeInfo{Version: "n8.1.3", BuildConfiguration: "--enable-gpl"}
	worker := &fakeCapsWorker{key: key, caps: CapabilitiesResponse{
		Protocol: ProtocolVersion, Ready: true, MaxJobs: 1, Runtime: runtime,
		Devices: []DeviceCapability{provenTestDevice("vaapi", "/dev/dri/renderD128", "vaapi-111", "default", false)},
	}}
	breaker := hardwarestall.New(time.Minute)
	now := time.Now()
	var clockOffset atomic.Int64
	breaker.SetClock(func() time.Time { return now.Add(time.Duration(clockOffset.Load())) })
	trip := func(key string) bool {
		return breaker.Trip(hardwarestall.Stall{Source: hardwarestall.SourcePlayback, Device: key,
			Trigger: hardwarestall.TriggerPlaybackFirstOutput})
	}
	var tripDuringPoll atomic.Bool
	capabilities := worker.handler("gpu1")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if tripDuringPoll.Swap(false) {
			clockOffset.Store(int64(2 * time.Minute))
			if !trip(device) {
				t.Error("new stall during poll did not pause the device")
			}
		}
		capabilities.ServeHTTP(w, r)
	}))
	defer server.Close()
	pool, err := NewPool(remotetranscodeconfig.ServerConfig{
		Workers: []remotetranscodeconfig.WorkerEndpoint{{Name: "gpu1", URL: server.URL, Key: key}},
	}, nil, func() mediaruntime.Identity {
		return mediaruntime.Identity{State: mediaruntime.StateIdentified, Version: runtime.Version,
			BuildConfiguration: runtime.BuildConfiguration}
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	pool.SetHardwareStallBreaker(breaker)
	for _, key := range []string{device, unreported, local} {
		if !trip(key) {
			t.Fatalf("test did not pause %s", key)
		}
	}

	worker.mu.Lock()
	worker.caps.Ready = false
	worker.mu.Unlock()
	pool.PollOnce(context.Background())
	if !breaker.Open(device) {
		t.Error("rejected worker cleared a device pause")
	}

	worker.mu.Lock()
	worker.caps.Ready = true
	worker.mu.Unlock()
	tripDuringPoll.Store(true)
	pool.PollOnce(context.Background())
	if !breaker.Open(device) {
		t.Error("a poll cleared a pause that began during that poll")
	}

	pool.PollOnce(context.Background())
	if _, inOutage := breaker.DeviceOutage(device); inOutage || breaker.Open(device) || !breaker.DeviceRecovered(device) {
		t.Error("accepted capabilities did not clear the reported device outage")
	}
	for _, key := range []string{unreported, local} {
		if _, inOutage := breaker.DeviceOutage(key); !inOutage {
			t.Errorf("a poll cleared an unrelated outage for %s", key)
		}
	}
}

func TestPoolStartsJobsOnlyOnAcceptedWorkersWithFreeSlots(t *testing.T) {
	key := []byte(testWorkerKeyA)
	runtime := RuntimeInfo{Version: "n8.1.3", BuildConfiguration: "--enable-gpl"}
	worker := &fakeCapsWorker{key: key, caps: CapabilitiesResponse{
		Protocol: ProtocolVersion, MaxJobs: 1, Runtime: runtime,
	}}
	capabilities := worker.handler("gpu1")
	auth := NewAuthenticator(map[string][]byte{"gpu1": key})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var jobs atomic.Int32
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/capabilities" {
			capabilities.ServeHTTP(w, r)
			return
		}
		jobs.Add(1)
		body, err := io.ReadAll(r.Body)
		_, nonce, ok := auth.VerifyRequest(r, DirServerToWorker, body)
		if err != nil || !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set(ProofHeader, ComputeProof(key, ProofWorkerResponse, nonce))
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		select {
		case <-release:
			_ = WriteFrame(w, FrameExit, []byte(`{"exitCode":0}`))
		case <-r.Context().Done():
		}
	}))
	defer func() {
		cancel()
		server.Close()
	}()
	pool, err := NewPool(remotetranscodeconfig.ServerConfig{
		Workers: []remotetranscodeconfig.WorkerEndpoint{{Name: "gpu1", URL: server.URL, Key: key}},
	}, nil, func() mediaruntime.Identity {
		return mediaruntime.Identity{State: mediaruntime.StateIdentified, Version: runtime.Version,
			BuildConfiguration: runtime.BuildConfiguration}
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	source := filepath.Join(t.TempDir(), "source.mp4")
	if err := os.WriteFile(source, []byte("media"), 0o600); err != nil {
		t.Fatal(err)
	}
	job := Job{Worker: "gpu1", Source: source, Dir: t.TempDir()}
	refuse := func(phase string) {
		t.Helper()
		before := jobs.Load()
		attempt, err := pool.Start(ctx, job)
		if attempt != nil || !errors.Is(err, ErrUnavailable) || jobs.Load() != before {
			t.Errorf("%s: Start returned %v and contacted worker %t, want ErrUnavailable without submission",
				phase, err, jobs.Load() != before)
		}
	}

	job.Worker = "unconfigured"
	refuse("unconfigured worker")
	job.Worker = "gpu1"
	refuse("before first poll")
	pool.PollOnce(ctx)
	refuse("after rejected poll")

	worker.mu.Lock()
	worker.caps.Ready = true
	worker.mu.Unlock()
	pool.PollOnce(ctx)
	command, err := pool.Start(ctx, job)
	if err != nil {
		t.Fatalf("accepted worker with capacity: %v", err)
	}
	refuse("while first job is streaming")
	close(release)
	if err, _ := command.Wait(ctx); err != nil {
		t.Fatalf("first job: %v", err)
	}
	command, err = pool.Start(ctx, job)
	if err != nil {
		t.Fatalf("capacity was not released after first job: %v", err)
	}
	if err, _ := command.Wait(ctx); err != nil {
		t.Fatalf("second job: %v", err)
	}
	worker.mu.Lock()
	worker.status = http.StatusInternalServerError
	worker.mu.Unlock()
	pool.PollOnce(ctx)
	refuse("after a failed poll")
}

func TestLocalPlacementErrorLeavesWorkerHealthy(t *testing.T) {
	const name = "gpu1"
	_, endpoint := newPoolTestWorker(t, name, testWorkerKeyA, func(w http.ResponseWriter, _ *http.Request) {
		_ = WriteFileFrame(w, "init.mp4", 3, strings.NewReader("abc"))
		_ = WriteExitFrame(w, ExitPayload{})
	})
	pool := newTestJobPool(t, endpoint)
	job := newTestPoolJob(t, name)
	if err := os.Mkdir(filepath.Join(job.Dir, "init.mp4"), 0o700); err != nil {
		t.Fatal(err)
	}
	command, err := pool.Start(t.Context(), job)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	err, _ = command.Wait(ctx)
	var pathErr *os.LinkError
	if !errors.As(err, &pathErr) || errors.Is(err, ErrUnavailable) {
		t.Errorf("local rename failure = %v, want local filesystem error", err)
	}
	if pool.WorkerDown(name) {
		t.Error("local rename failure marked worker down")
	}
}

func newPoolTestWorker(t *testing.T, name, secret string, handleJob http.HandlerFunc) (*fakeCapsWorker, remotetranscodeconfig.WorkerEndpoint) {
	t.Helper()
	key := []byte(secret)
	worker := &fakeCapsWorker{key: key, caps: CapabilitiesResponse{
		Worker: name, Protocol: ProtocolVersion, Ready: true, MaxJobs: 1, SoftwareThreads: 4,
		Runtime: RuntimeInfo{Version: "n8.1.3", BuildConfiguration: "--enable-gpl"},
	}}
	caps := worker.handler(name)
	auth := NewAuthenticator(map[string][]byte{name: key})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/capabilities" {
			caps.ServeHTTP(w, r)
			return
		}
		body, err := io.ReadAll(r.Body)
		_, nonce, ok := auth.VerifyRequest(r, DirServerToWorker, body)
		if err != nil || !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set(ProofHeader, ComputeProof(key, ProofWorkerResponse, nonce))
		r.Body = io.NopCloser(bytes.NewReader(body))
		handleJob(w, r)
	}))
	t.Cleanup(server.Close)
	return worker, remotetranscodeconfig.WorkerEndpoint{Name: name, URL: server.URL, Key: key}
}

func newTestJobPool(t *testing.T, workers ...remotetranscodeconfig.WorkerEndpoint) *Pool {
	t.Helper()
	pool, err := NewPool(remotetranscodeconfig.ServerConfig{Workers: workers, Software: true}, nil, func() mediaruntime.Identity {
		return mediaruntime.Identity{State: mediaruntime.StateIdentified, Version: "n8.1.3", BuildConfiguration: "--enable-gpl"}
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	pool.PollOnce(t.Context())
	return pool
}

func newTestPoolJob(t *testing.T, worker string) Job {
	t.Helper()
	dir := t.TempDir()
	source := filepath.Join(t.TempDir(), "source.mp4")
	if err := os.WriteFile(source, []byte("media"), 0o600); err != nil {
		t.Fatal(err)
	}
	return Job{Worker: worker, Source: source, Dir: dir}
}

func TestCanceledJobHoldsCapacityUntilWorkerReportsCompletion(t *testing.T) {
	const name = "gpu1"
	var submissions atomic.Int32
	worker, endpoint := newPoolTestWorker(t, name, testWorkerKeyA, func(w http.ResponseWriter, r *http.Request) {
		if submissions.Add(1) > 1 {
			_ = WriteExitFrame(w, ExitPayload{})
			return
		}
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	worker.mu.Lock()
	worker.caps.Devices = []DeviceCapability{provenTestDevice("vaapi", "/dev/dri/renderD128", "vaapi-111", "default", false)}
	worker.mu.Unlock()
	pool := newTestJobPool(t, endpoint)
	job := newTestPoolJob(t, name)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	jobCtx, stop := context.WithCancel(ctx)
	defer stop()
	command, err := pool.Start(jobCtx, job)
	if err != nil {
		t.Fatal(err)
	}
	assertFull := func(phase string) {
		t.Helper()
		if _, _, ok := pool.SoftwareWorker(nil); ok {
			t.Errorf("%s: software selection reported capacity", phase)
		}
		if len(pool.Encoders()) != 0 {
			t.Errorf("%s: hardware selection reported capacity", phase)
		}
	}
	assertFull("streaming")
	worker.mu.Lock()
	worker.caps.ActiveJobs = 1
	worker.mu.Unlock()
	stop()
	select {
	case <-command.Exited():
	case <-ctx.Done():
		t.Fatal("canceled command did not finish")
	}
	assertFull("canceled before a poll")
	pool.PollOnce(ctx)
	assertFull("worker still reports the job")

	worker.mu.Lock()
	worker.caps.ActiveJobs = 0
	worker.mu.Unlock()
	pool.PollOnce(ctx)
	if _, _, ok := pool.SoftwareWorker(nil); !ok || len(pool.Encoders()) != 1 {
		t.Fatal("worker reported completion but its capacity did not return")
	}
	command, err = pool.Start(ctx, job)
	if err != nil {
		t.Fatalf("start after worker reported completion: %v", err)
	}
	if err, _ = command.Wait(ctx); err != nil {
		t.Fatalf("replacement job: %v", err)
	}
}

func TestCanceledJobCapacityReturnsWhileAnotherJobRuns(t *testing.T) {
	const name = "gpu1"
	worker, endpoint := newPoolTestWorker(t, name, testWorkerKeyA, func(w http.ResponseWriter, r *http.Request) {})
	worker.mu.Lock()
	worker.caps.MaxJobs = 4
	worker.mu.Unlock()
	pool := newTestJobPool(t, endpoint)
	entry := pool.byName[name]
	setLoad := func(reported int) {
		worker.mu.Lock()
		worker.caps.ActiveJobs = reported
		worker.mu.Unlock()
	}
	slots := func() (int, int) {
		pool.mu.Lock()
		defer pool.mu.Unlock()
		return entry.activeJobs, entry.unconfirmedJobs
	}

	// One live job the server tracks plus one canceled job awaiting worker confirmation.
	pool.mu.Lock()
	entry.activeJobs, entry.unconfirmedJobs = 2, 1
	pool.mu.Unlock()

	setLoad(2)
	pool.PollOnce(t.Context())
	if active, unconfirmed := slots(); active != 2 || unconfirmed != 1 {
		t.Fatalf("worker still runs both jobs: active=%d unconfirmed=%d, want 2 and 1", active, unconfirmed)
	}

	setLoad(1)
	pool.PollOnce(t.Context())
	if active, unconfirmed := slots(); active != 1 || unconfirmed != 0 {
		t.Fatalf("canceled job finished while another runs: active=%d unconfirmed=%d, want 1 and 0", active, unconfirmed)
	}
}

func TestPoolBusyResponsesReleaseReservation(t *testing.T) {
	for _, test := range []struct {
		name      string
		omitProof bool
	}{
		{name: "authenticated capacity response"},
		{name: "pending request limit", omitProof: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, endpoint := newPoolTestWorker(t, "gpu1", testWorkerKeyA, func(w http.ResponseWriter, _ *http.Request) {
				if test.omitProof {
					w.Header().Del(ProofHeader)
				}
				w.WriteHeader(http.StatusServiceUnavailable)
			})
			pool := newTestJobPool(t, endpoint)
			job := newTestPoolJob(t, "gpu1")
			if _, err := pool.Start(t.Context(), job); !errors.Is(err, ErrBusy) {
				t.Fatalf("worker 503 returned %v, want ErrBusy", err)
			}
			if _, _, ok := pool.SoftwareWorker(nil); !ok {
				t.Fatal("a rejected submission left its slot reserved")
			}
		})
	}
}

func TestPoolRejectsOldWorkerWithUpgradeInstructions(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	worker, endpoint := newPoolTestWorker(t, "gpu1", testWorkerKeyA, nil)
	pool := newTestJobPool(t, endpoint)
	worker.caps.Protocol = 1
	pool.PollOnce(t.Context())

	if _, _, ok := pool.SoftwareWorker(nil); ok {
		t.Fatal("protocol 1 worker was offered for software transcodes")
	}
	for _, want := range []string{"upgrade the worker or the server", "worker_protocol=1", fmt.Sprintf("server_protocol=%d", ProtocolVersion)} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("worker rejection log lacks %q: %s", want, &logs)
		}
	}
}

func TestPoolWaitsForExplicitDeviceProof(t *testing.T) {
	worker, endpoint := newPoolTestWorker(t, "gpu1", testWorkerKeyA, nil)
	pool := newTestJobPool(t, endpoint)
	const selector = "remote:gpu1:/dev/dri/renderD128"
	for _, tc := range []struct {
		state  string
		proven bool
	}{
		{state: "probing"},
		{state: "failed"},
		{state: "proven", proven: true},
	} {
		t.Run(tc.state, func(t *testing.T) {
			worker.mu.Lock()
			worker.raw = fmt.Sprintf(`{"protocol":%d,"ready":true,"maxJobs":1,
				"runtime":{"version":"n8.1.3","buildConfiguration":"--enable-gpl"},
				"devices":[{"backend":"vaapi",
				"selector":"/dev/dri/renderD128","deviceId":"vaapi-111","encodeMode":"default",
				"h264":{"state":"%s"},"h264CPUDecode":{"state":"failed"},
				"hevc":{"state":"failed"},"hevcCPUDecode":{"state":"failed"}}]}`, ProtocolVersion, tc.state)
			worker.mu.Unlock()
			pool.PollOnce(t.Context())
			if got := len(pool.Encoders()); (got == 1) != tc.proven {
				t.Errorf("%s GPU yielded %d encoders, want eligible = %t", tc.state, got, tc.proven)
			}
			if proven, remote := pool.TranscodeProven("vaapi", selector); !remote || proven != tc.proven {
				t.Errorf("remote transcode proven = %t, remote = %t, want (%t, true)", proven, remote, tc.proven)
			}
			if _, _, ok := pool.SoftwareWorker(nil); !ok {
				t.Error("device proof state affected the worker's software capacity")
			}
		})
	}
}
