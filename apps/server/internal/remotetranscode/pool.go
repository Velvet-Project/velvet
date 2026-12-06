package remotetranscode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/generatedassets"
	"github.com/Velvet-Project/velvet-server/internal/hardwarestall"
	"github.com/Velvet-Project/velvet-server/internal/hwgraph"
	"github.com/Velvet-Project/velvet-server/internal/mediaruntime"
	"github.com/Velvet-Project/velvet-server/internal/remotedevice"
	"github.com/Velvet-Project/velvet-server/internal/remotetranscodeconfig"
)

const (
	pollInterval = 30 * time.Second
	pollTimeout  = 5 * time.Second
	maxCapsBytes = 1 << 20 // 1 MiB
)

type workerState int

const (
	workerUnknown workerState = iota
	workerAccepted
	workerRejected
	workerDown
)

type workerEntry struct {
	name            string
	url             string
	key             []byte
	state           workerState
	rejectReason    string
	downReason      string
	caps            CapabilitiesResponse
	activeJobs      int
	unconfirmedJobs int
	pollMu          sync.Mutex
}

func (worker *workerEntry) hasCapacity() bool {
	return worker.state == workerAccepted && worker.activeJobs < worker.caps.MaxJobs
}

// supports reports whether the accepted worker reported every feature.
func (worker *workerEntry) supports(features []string) bool {
	if worker.state != workerAccepted {
		return false
	}
	for _, feature := range features {
		if !slices.Contains(worker.caps.Features, feature) {
			return false
		}
	}
	return true
}

// Pool tracks configured remote transcode workers, polls their capabilities,
// exposes their eligible playback encoders, and starts remote jobs.
type Pool struct {
	cfg        remotetranscodeconfig.ServerConfig
	sources    *SourceRegistry
	identity   func() mediaruntime.Identity
	graphBuild func() hwgraph.Build
	pollClient *http.Client
	jobClient  *http.Client

	mu          sync.Mutex
	order       []*workerEntry
	byName      map[string]*workerEntry
	idleTimeout time.Duration
	now         func() time.Time
	breaker     *hardwarestall.Breaker

	pollCancel context.CancelFunc
	pollDone   chan struct{}
}

// NewPool creates a Pool from a validated remotetranscodeconfig.ServerConfig.
func NewPool(cfg remotetranscodeconfig.ServerConfig, sources *SourceRegistry, identity func() mediaruntime.Identity,
	graphBuild func() hwgraph.Build) (*Pool, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if sources == nil {
		sources = NewSourceRegistry()
	}
	tlsCfg, err := remotetranscodeconfig.ClientTLSConfig("VELVET_REMOTE_TRANSCODE_CA_FILE", cfg.CAFile)
	if err != nil {
		return nil, err
	}
	noRedirect := func(*http.Request, []*http.Request) error {
		return errors.New("redirects are not allowed")
	}
	pollTransport := &http.Transport{
		DialContext:           (&net.Dialer{Timeout: 3 * time.Second}).DialContext,
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: pollTimeout,
		TLSClientConfig:       tlsCfg.Clone(),
	}
	jobTransport := &http.Transport{
		DialContext:           (&net.Dialer{Timeout: 3 * time.Second}).DialContext,
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: 15 * time.Second,
		TLSClientConfig:       tlsCfg.Clone(),
	}
	pool := &Pool{
		cfg:        cfg,
		sources:    sources,
		identity:   identity,
		graphBuild: graphBuild,
		pollClient: &http.Client{Transport: pollTransport, CheckRedirect: noRedirect},
		jobClient:  &http.Client{Transport: jobTransport, CheckRedirect: noRedirect},
		order:      make([]*workerEntry, 0, len(cfg.Workers)),
		byName:     make(map[string]*workerEntry, len(cfg.Workers)),
		now:        time.Now,
	}
	for _, endpoint := range cfg.Workers {
		normalized, _ := remotetranscodeconfig.NormalizeBaseURL("VELVET_REMOTE_TRANSCODE_WORKERS", endpoint.URL)
		entry := &workerEntry{
			name: endpoint.Name,
			url:  normalized,
			key:  append([]byte(nil), endpoint.Key...),
		}
		pool.order = append(pool.order, entry)
		pool.byName[entry.name] = entry
	}
	return pool, nil
}

// StartPolling begins polling all configured workers immediately and then every
// 30 seconds until Close is called.
func (pool *Pool) StartPolling(ctx context.Context) {
	pool.mu.Lock()
	if pool.pollCancel != nil {
		pool.mu.Unlock()
		return
	}
	pollCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	pool.pollCancel = cancel
	pool.pollDone = done
	pool.mu.Unlock()

	go func() {
		defer close(done)
		pool.PollOnce(pollCtx)
		ticker := time.NewTicker(pollInterval)
		defer ticker.Stop()
		for {
			select {
			case <-pollCtx.Done():
				return
			case <-ticker.C:
				pool.PollOnce(pollCtx)
			}
		}
	}()
}

// Close stops polling and releases idle HTTP connections.
func (pool *Pool) Close() error {
	pool.mu.Lock()
	cancel := pool.pollCancel
	done := pool.pollDone
	pool.pollCancel = nil
	pool.pollDone = nil
	pool.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
	pool.pollClient.CloseIdleConnections()
	pool.jobClient.CloseIdleConnections()
	return nil
}

// PollOnce queries /v1/capabilities on every configured worker once.
func (pool *Pool) PollOnce(ctx context.Context) {
	var wg sync.WaitGroup
	for _, entry := range pool.order {
		wg.Add(1)
		go func(worker *workerEntry) {
			defer wg.Done()
			pool.pollWorker(ctx, worker)
		}(entry)
	}
	wg.Wait()
}

func (pool *Pool) clock() time.Time {
	if pool.now != nil {
		return pool.now()
	}
	return time.Now()
}

func (pool *Pool) effectiveIdleTimeout() time.Duration {
	pool.mu.Lock()
	defer pool.mu.Unlock()
	if pool.idleTimeout > 0 {
		return pool.idleTimeout
	}
	return DefaultIdleTimeout
}

// SetIdleTimeout overrides the job stream idle deadline (for tests).
func (pool *Pool) SetIdleTimeout(timeout time.Duration) {
	pool.mu.Lock()
	pool.idleTimeout = timeout
	pool.mu.Unlock()
}

// SetHardwareStallBreaker shares the device breaker used by server playback.
func (pool *Pool) SetHardwareStallBreaker(breaker *hardwarestall.Breaker) {
	pool.mu.Lock()
	defer pool.mu.Unlock()
	pool.breaker = breaker
}

func (pool *Pool) pollWorker(ctx context.Context, worker *workerEntry) {
	worker.pollMu.Lock()
	defer worker.pollMu.Unlock()
	if ctx.Err() != nil {
		return
	}
	pool.mu.Lock()
	unconfirmed := worker.unconfirmedJobs
	tracked := worker.activeJobs - worker.unconfirmedJobs
	breaker := pool.breaker
	pool.mu.Unlock()
	generations := breaker.RemoteOutageGenerations(worker.name)

	reqCtx, cancel := context.WithTimeout(ctx, pollTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(reqCtx, http.MethodGet, worker.url+"/v1/capabilities", nil)
	if err != nil {
		pool.markDown(worker.name, "build capabilities request failed")
		return
	}
	nonce, err := SignRequest(request, worker.name, worker.key, DirServerToWorker, nil, pool.clock())
	if err != nil {
		pool.markDown(worker.name, "sign capabilities request failed")
		return
	}
	response, err := pool.pollClient.Do(request)
	if err != nil {
		if ctx.Err() == nil {
			pool.markDown(worker.name, "capabilities request failed")
		}
		return
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusUnauthorized {
		pool.markDown(worker.name, "authentication failed")
		return
	}
	if !VerifyProof(response.Header.Get(ProofHeader), worker.key, ProofWorkerResponse, nonce) {
		pool.markDown(worker.name, "invalid response proof")
		return
	}
	if response.StatusCode != http.StatusOK {
		pool.markDown(worker.name, fmt.Sprintf("unexpected status %d", response.StatusCode))
		return
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxCapsBytes+1))
	if ctx.Err() != nil {
		return
	}
	if err != nil || len(body) > maxCapsBytes {
		pool.markDown(worker.name, "malformed capabilities response")
		return
	}
	var caps CapabilitiesResponse
	if err := json.Unmarshal(body, &caps); err != nil {
		pool.markDown(worker.name, "malformed capabilities JSON")
		return
	}
	if !pool.applyCapabilities(worker, caps, unconfirmed, tracked) {
		return
	}
	for _, device := range caps.Devices {
		if device.H264.State != hwgraph.ProbeProven {
			continue
		}
		key := remotedevice.Selector(worker.name, device.Selector)
		if generation, pending := generations[key]; pending {
			breaker.DeviceProbesPassed(key, generation)
			delete(generations, key)
		}
	}
}

func (pool *Pool) applyCapabilities(worker *workerEntry, caps CapabilitiesResponse, unconfirmed, tracked int) bool {
	if caps.Protocol == audioStreamProtocol {
		caps.Protocol = ProtocolVersion
		caps.Features = append(slices.Clip(caps.Features), FeatureAudioStream)
	}
	reason := pool.rejectionReason(caps)
	pool.mu.Lock()
	defer pool.mu.Unlock()
	previous := worker.state
	if reason != "" {
		changed := previous != workerRejected || worker.rejectReason != reason
		worker.state = workerRejected
		worker.rejectReason = reason
		worker.downReason = ""
		worker.caps = CapabilitiesResponse{}
		if changed && reason == "unsupported_protocol" {
			slog.Warn("remote transcode protocol mismatch; upgrade the worker or the server",
				"worker", worker.name, "worker_protocol", caps.Protocol, "server_protocol", ProtocolVersion)
		} else if changed {
			slog.Warn("remote transcode worker rejected", "worker", worker.name, "reason", reason)
		}
		return false
	}
	// The worker's count includes live jobs; the lower tracked count errs toward holding a slot.
	tracked = max(0, min(tracked, worker.activeJobs-worker.unconfirmedJobs))
	confirmed := min(worker.unconfirmedJobs, max(0, unconfirmed-max(0, caps.ActiveJobs-tracked)))
	worker.unconfirmedJobs -= confirmed
	worker.activeJobs -= confirmed
	worker.state = workerAccepted
	worker.rejectReason = ""
	worker.downReason = ""
	worker.caps = caps
	if previous == workerDown {
		slog.Info("remote transcode worker is back up", "worker", worker.name,
			"devices", len(caps.Devices), "max_jobs", caps.MaxJobs)
	} else if previous != workerAccepted {
		slog.Info("remote transcode worker accepted", "worker", worker.name,
			"devices", len(caps.Devices), "max_jobs", caps.MaxJobs)
	}
	return true
}

func (pool *Pool) rejectionReason(caps CapabilitiesResponse) string {
	if caps.Protocol != ProtocolVersion {
		return "unsupported_protocol"
	}
	if pool.identity == nil {
		return "server_runtime_unknown"
	}
	serverIdentity := pool.identity()
	if serverIdentity.State != mediaruntime.StateIdentified || serverIdentity.Error != "" ||
		serverIdentity.Version == "" || serverIdentity.BuildConfiguration == "" {
		return "server_runtime_unknown"
	}
	if !caps.Ready {
		return "worker_not_ready"
	}
	if caps.Runtime.Version != serverIdentity.Version ||
		caps.Runtime.BuildConfiguration != serverIdentity.BuildConfiguration {
		return "runtime_mismatch"
	}
	if caps.MaxJobs < 1 || caps.MaxJobs > remotetranscodeconfig.MaxWorkerJobs {
		return "invalid_max_jobs"
	}
	if caps.ActiveJobs < 0 || caps.ActiveJobs > caps.MaxJobs {
		return "invalid_active_jobs"
	}
	if caps.SoftwareThreads < 0 || caps.SoftwareThreads > remotetranscodeconfig.MaxSoftwareThreads {
		return "invalid_software_threads"
	}
	seen := make(map[[2]string]struct{}, len(caps.Devices))
	for _, device := range caps.Devices {
		backend := hwgraph.Backend(device.Backend)
		if !slices.Contains(hwgraph.PlaybackOrder, backend) {
			return "invalid_backend"
		}
		if !validWorkerSelector(backend, device.Selector) {
			return "invalid_selector"
		}
		if !workerDeviceID.MatchString(device.DeviceID) {
			return "invalid_device_id"
		}
		if _, ok := hwgraph.EncodeModeArgs(backend, device.EncodeMode); !ok {
			return "invalid_encode_mode"
		}
		if !validPlaybackProbe(device.H264, false) || !validPlaybackProbe(device.H264CPUDecode, false) ||
			!validPlaybackProbe(device.HEVC, true) || !validPlaybackProbe(device.HEVCCPUDecode, true) {
			return "invalid_device_probe"
		}
		key := [2]string{device.Backend, device.Selector}
		if _, duplicate := seen[key]; duplicate {
			return "duplicate_device"
		}
		seen[key] = struct{}{}
	}
	return ""
}

func validPlaybackProbe(probe hwgraph.PlaybackProbe, hevc bool) bool {
	switch probe.State {
	case hwgraph.ProbeProven:
		if hevc {
			return slices.Contains(hwgraph.HEVCClasses, probe.HEVCClass)
		}
		return probe.HEVCClass == hwgraph.HEVCNone
	case hwgraph.ProbeProbing, hwgraph.ProbeFailed:
		return probe.HEVCClass == hwgraph.HEVCNone
	default:
		return false
	}
}

var (
	workerDeviceID     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)
	renderNodeSelector = regexp.MustCompile(`^/dev/dri/renderD[0-9]{1,10}$`)
	adapterIndex       = regexp.MustCompile(`^[0-9]{1,10}$`)
)

func validWorkerSelector(backend hwgraph.Backend, selector string) bool {
	switch backend {
	case hwgraph.VAAPI, hwgraph.QSV:
		return renderNodeSelector.MatchString(selector)
	case hwgraph.NVIDIA, hwgraph.AMF:
		return adapterIndex.MatchString(selector)
	case hwgraph.VideoToolbox, hwgraph.V4L2M2M:
		return selector == ""
	default:
		return false
	}
}

func (pool *Pool) markDown(name, reason string) {
	pool.mu.Lock()
	defer pool.mu.Unlock()
	worker, ok := pool.byName[name]
	if !ok {
		return
	}
	changed := worker.state != workerDown || worker.downReason != reason
	worker.state = workerDown
	worker.downReason = reason
	worker.rejectReason = ""
	if changed {
		slog.Warn("remote transcode worker marked down", "worker", worker.name, "reason", reason)
	}
}

// Encoders returns every eligible playback hardware encoder of every accepted,
// up worker with capacity. Start reserves the slot for the selected encoder.
func (pool *Pool) Encoders() []generatedassets.Capability {
	build := hwgraph.AnyBuild
	if pool.graphBuild != nil {
		build = pool.graphBuild()
	}
	pool.mu.Lock()
	defer pool.mu.Unlock()
	var encoders []generatedassets.Capability
	for _, worker := range pool.order {
		if !worker.hasCapacity() {
			continue
		}
		for _, device := range worker.caps.Devices {
			backend := hwgraph.Backend(device.Backend)
			if device.H264.State != hwgraph.ProbeProven || !build.HasEncoder(hwgraph.HardwareEncoder(backend)) {
				continue
			}
			encoders = append(encoders, generatedassets.Capability{
				Key:             "playback-sensed:remote:" + worker.name + ":" + device.Backend + ":" + device.DeviceID,
				DeviceID:        "remote:" + worker.name + ":" + device.DeviceID,
				RuntimeSelector: remotedevice.Selector(worker.name, device.Selector),
				Backend:         device.Backend,
				Operation:       "transcode",
				Packaged:        true,
				Visible:         true,
				Usable:          true,
				Healthy:         true,
				Eligible:        true,
			})
		}
	}
	return encoders
}

// EncodeMode returns the proven encoder mode and whether selector is remote.
func (pool *Pool) EncodeMode(executor, selector string) (mode string, remote bool) {
	device, _, remote := pool.lookupDevice(executor, selector)
	return device.EncodeMode, remote
}

// CPUDecodeReady reports whether the worker's device passed its CPU-decode GPU-encode probe and whether selector is remote.
func (pool *Pool) CPUDecodeReady(executor, selector string) (ready, remote bool) {
	device, _, remote := pool.lookupDevice(executor, selector)
	return device.H264CPUDecode.State == hwgraph.ProbeProven, remote
}

// HEVCClass returns the class proved for the playback graph and whether selector is remote.
func (pool *Pool) HEVCClass(executor, selector string, operation hwgraph.Operation) (class hwgraph.HEVCClass, remote bool) {
	device, found, remote := pool.lookupDevice(executor, selector)
	if !found {
		return hwgraph.HEVCNone, remote
	}
	var proof hwgraph.PlaybackProbe
	switch operation {
	case hwgraph.PlaybackTranscode:
		proof = device.HEVC
	case hwgraph.PlaybackEncode:
		proof = device.HEVCCPUDecode
	}
	if proof.State == hwgraph.ProbeProven {
		return proof.HEVCClass, remote
	}
	return hwgraph.HEVCNone, remote
}

// TranscodeProven reports whether an accepted worker proved the device and whether selector is remote.
func (pool *Pool) TranscodeProven(executor, selector string) (proven, remote bool) {
	_, proven, remote = pool.lookupDevice(executor, selector)
	return proven, remote
}

func (pool *Pool) lookupDevice(executor, selector string) (device DeviceCapability, found, remote bool) {
	workerName, local, ok := remotedevice.Split(selector)
	if !ok {
		return DeviceCapability{}, false, false
	}
	wantBackend := hwgraph.ForHWAccel(executor)
	pool.mu.Lock()
	defer pool.mu.Unlock()
	worker, exists := pool.byName[workerName]
	if !exists || worker.state != workerAccepted {
		return DeviceCapability{}, false, true
	}
	for _, device := range worker.caps.Devices {
		if hwgraph.ForHWAccel(device.Backend) == wantBackend && device.Selector == local && device.H264.State == hwgraph.ProbeProven {
			return device, true, true
		}
	}
	return DeviceCapability{}, false, true
}

// SoftwareWorker chooses the accepted, up worker with capacity, every feature
// in need, and the fewest active jobs when remote software encoding is
// enabled. Start reserves its slot.
func (pool *Pool) SoftwareWorker(need []string, exclude ...string) (worker string, threads int, ok bool) {
	if !pool.cfg.Software {
		return "", 0, false
	}
	pool.mu.Lock()
	defer pool.mu.Unlock()
	var best *workerEntry
	for _, entry := range pool.order {
		if !entry.hasCapacity() || !entry.supports(need) || slices.Contains(exclude, entry.name) {
			continue
		}
		if best == nil || entry.activeJobs < best.activeJobs {
			best = entry
		}
	}
	if best == nil {
		return "", 0, false
	}
	return best.name, max(1, best.caps.SoftwareThreads), true
}

// Supports reports whether the named worker is accepted and reported every feature.
func (pool *Pool) Supports(worker string, features ...string) bool {
	pool.mu.Lock()
	defer pool.mu.Unlock()
	entry, ok := pool.byName[worker]
	return ok && entry.supports(features)
}

// SelectorSupports reports whether selector's worker supports every feature and whether selector is remote.
func (pool *Pool) SelectorSupports(selector string, features ...string) (supported, remote bool) {
	workerName, _, ok := remotedevice.Split(selector)
	if !ok {
		return false, false
	}
	return pool.Supports(workerName, features...), true
}

// WorkerDown reports whether the named worker is currently marked down.
func (pool *Pool) WorkerDown(name string) bool {
	pool.mu.Lock()
	defer pool.mu.Unlock()
	worker, ok := pool.byName[name]
	return ok && worker.state == workerDown
}
