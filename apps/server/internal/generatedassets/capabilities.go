package generatedassets

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/hardwarestall"
	"github.com/Velvet-Project/velvet-server/internal/hwgraph"
	"github.com/Velvet-Project/velvet-server/internal/mediaexec"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

const (
	capabilityProbeTimeout  = 20 * time.Second
	capabilityFailureWindow = 5 * time.Minute
	capabilityQuarantine    = 15 * time.Minute
	capabilityCacheTTL      = 5 * time.Minute
	quarantineThreshold     = 3
)

type Capability struct {
	Key, DeviceID, TupleDigest string
	RuntimeSelector            string
	Backend                    string
	Operation                  string
	Packaged, Visible, Usable  bool
	Healthy, Eligible          bool
	ReasonCodes                []string
}

type staticPlanner struct {
	executors []PlannedExecutor
}

func (planner staticPlanner) Plan(context.Context, string, GenerateThumbnailParams) (ExecutionPlan, error) {
	capabilities := make([]Capability, 0, len(planner.executors))
	for _, executor := range planner.executors {
		capabilities = append(capabilities, readyCapability(executor.Name))
	}
	return ExecutionPlan{Executors: planner.executors, Capabilities: capabilities}, nil
}

func (planner staticPlanner) Capabilities(ctx context.Context) ([]Capability, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	capabilities := make([]Capability, 0, len(planner.executors))
	for _, executor := range planner.executors {
		capabilities = append(capabilities, readyCapability(executor.Name))
	}
	return capabilities, nil
}

func (staticPlanner) RecordResult(string, bool) {}

type hardwareCandidate struct {
	backend, hwaccel, decoderToken string
}

var hardwareCandidates = []hardwareCandidate{
	{backend: "nvidia", hwaccel: "cuda", decoderToken: "_cuvid"},
	{backend: "qsv", hwaccel: "qsv", decoderToken: "_qsv"},
	{backend: "vaapi", hwaccel: "vaapi"},
	{backend: "amf", hwaccel: "d3d11va"},
	{backend: "v4l2m2m", decoderToken: "_v4l2m2m"},
	// VideoToolbox is only an hwaccel: FFmpeg has no *_videotoolbox decoders
	// (only encoders), so requiring one hid it on every Mac.
	{backend: "videotoolbox", hwaccel: "videotoolbox"},
}

type capabilityHealth struct {
	failures         []time.Time
	quarantinedUntil time.Time
}

type ffmpegPlanner struct {
	path, probePath string
	// decode is the service's hardware decode breaker: no hardware thumbnail
	// probe runs while it is open, and one its deadline kills trips it.
	decode *hardwareDecodeBreaker

	detectMu    sync.Mutex
	mu          sync.RWMutex
	detected    bool
	detectedAt  time.Time
	base        []Capability
	buildDigest string
	// build is what the FFmpeg offers (-filters, -encoders, -decoders), so a
	// graph whose GPU filter or encoder is missing uses the CPU for that step.
	build    hwgraph.Build
	known    map[string]Capability
	knownAt  map[string]time.Time
	health   map[string]capabilityHealth
	healthAt map[string]time.Time
	// encodeMode, when set, is the encoder mode a hardware rendition encode
	// on a backend's device (selector) uses (Service.PlaybackEncodeMode).
	encodeMode func(backend, selector string) string
	// timeProbe, when set, stands for probeOperation (tests).
	timeProbe func(context.Context, Generator, string, GenerateThumbnailParams) (time.Duration, error)
}

func newFFmpegPlanner(path, probePath string) *ffmpegPlanner {
	if strings.TrimSpace(probePath) == "" {
		probePath = strings.TrimSuffix(path, "ffmpeg") + "ffprobe"
	}
	return &ffmpegPlanner{path: path, probePath: probePath, health: make(map[string]capabilityHealth),
		healthAt: make(map[string]time.Time), known: make(map[string]Capability), knownAt: make(map[string]time.Time)}
}

func (planner *ffmpegPlanner) Capabilities(ctx context.Context) ([]Capability, error) {
	base, err := planner.baseCapabilities(ctx)
	if err != nil {
		return nil, err
	}
	planner.mu.RLock()
	defer planner.mu.RUnlock()
	if len(planner.known) != 0 {
		software := base[0]
		knownBackends := make(map[string]bool)
		keys := make([]string, 0, len(planner.known))
		for key := range planner.known {
			if planner.known[key].Backend == "software" {
				software = planner.known[key]
				continue
			}
			keys = append(keys, key)
		}
		result := []Capability{software}
		sort.Strings(keys)
		for _, key := range keys {
			capability := planner.known[key]
			knownBackends[capability.Backend] = true
			result = append(result, capability)
		}
		for _, capability := range base[1:] {
			if !knownBackends[capability.Backend] {
				result = append(result, capability)
			}
		}
		return cloneCapabilities(result), nil
	}
	return cloneCapabilities(base), nil
}

func (planner *ffmpegPlanner) Plan(ctx context.Context, input string, params GenerateThumbnailParams) (ExecutionPlan, error) {
	capabilities, err := planner.baseCapabilities(ctx)
	if err != nil {
		return ExecutionPlan{}, err
	}
	result := ExecutionPlan{Capabilities: cloneCapabilities(capabilities)}
	operation := "thumbnail"
	if params.AssetType == "transcoded_rendition" {
		operation = "transcode"
	}
	for index := range result.Capabilities {
		result.Capabilities[index].Operation = operation
	}
	if len(result.Capabilities) == 0 || !result.Capabilities[0].Eligible {
		return result, errors.New("software FFmpeg executor is unavailable")
	}
	now := time.Now().UTC()
	softwareFingerprint := deviceFingerprint("software", runtime.GOOS+"-"+runtime.GOARCH)
	softwareDevice := hardwareDevice{id: "cpu-" + softwareFingerprint[:12], fingerprint: softwareFingerprint}
	softwareTuple, softwareTupleErr := planner.mediaTuple(ctx, input, params, "software", softwareDevice, operation)
	softwareKey := capabilityKeyForExecutor("software")
	if softwareTupleErr == nil {
		softwareKey = capabilityKeyForOperation("software", softwareDevice.id, operation, softwareTuple)
		result.Capabilities[0].Key, result.Capabilities[0].DeviceID, result.Capabilities[0].TupleDigest =
			softwareKey, softwareDevice.id, softwareTuple
	}
	var softwareDuration time.Duration
	var softwareProbeErr error
	for index, candidate := range hardwareCandidates {
		capability := &result.Capabilities[index+1]
		if !capability.Packaged || candidate.hwaccel == "" {
			continue
		}
		if operation == "transcode" && candidate.backend != "nvidia" && candidate.backend != "qsv" &&
			candidate.backend != "vaapi" && candidate.backend != "videotoolbox" && candidate.backend != "amf" {
			capability.ReasonCodes = []string{"hardware_encoder_not_supported"}
			continue
		}
		device, visible, refused := planner.plannedDevice(candidate, operation, params.devices)
		if !visible {
			capability.ReasonCodes = []string{"device_not_visible"}
			continue
		}
		if refused != "" {
			// The service's device rule refused every visible device of this
			// backend: none is probed.
			capability.ReasonCodes = []string{refused}
			continue
		}
		if operation == "transcode" && !hwgraph.EncodeVerified(hwgraph.Backend(candidate.backend), device.argument) {
			capability.ReasonCodes = []string{"amf_adapter_unverified"}
			continue
		}
		applyVisibleDevice(capability, device)
		mode := planner.renditionEncodeMode(candidate, device, operation)
		tupleDigest, tupleErr := planner.mediaTupleInMode(ctx, input, params, candidate.backend, device, operation, mode)
		if tupleErr != nil {
			capability.ReasonCodes = []string{"operation_tuple_unavailable"}
			continue
		}
		key := capabilityKeyForOperation(candidate.backend, device.id, operation, tupleDigest)
		capability.Key, capability.TupleDigest = key, tupleDigest
		health := planner.currentHealth(key, now)
		if health.quarantinedUntil.After(now) {
			capability.Healthy = false
			capability.ReasonCodes = []string{"quarantined"}
			continue
		}
		if len(health.failures) >= 2 {
			capability.Healthy = false
			capability.ReasonCodes = []string{"degraded"}
			continue
		}
		hardwareGenerator, paused := planner.hardwareGenerator(candidate, device, operation)
		hardwareGenerator = hardwareGenerator.withEncodeMode(mode)
		if paused {
			capability.ReasonCodes = []string{"hardware_decode_paused"}
			continue
		}
		probeCtx, cancel := context.WithTimeout(ctx, capabilityProbeTimeout)
		_, warmErr := planner.probeOperation(probeCtx, hardwareGenerator, input, params)
		hardwareDuration, probeErr := planner.probeOperation(probeCtx, hardwareGenerator, input, params)
		cancel()
		if warmErr != nil || probeErr != nil {
			capability.ReasonCodes = []string{"operation_probe_failed"}
			continue
		}
		capability.Usable, capability.Healthy = true, true
		if softwareDuration == 0 && softwareProbeErr == nil {
			softwareCtx, softwareCancel := context.WithTimeout(ctx, capabilityProbeTimeout)
			softwareDuration, softwareProbeErr = planner.probeOperation(softwareCtx, ffmpegGenerator{path: planner.path}, input, params)
			softwareCancel()
		}
		// The speed rule: the GPU only when its probe takes
		// under 90% of software's time, for a thumbnail and a packaged
		// rendition alike, a pinned device included; a tie, a slower GPU and
		// no software comparison are software.
		if softwareProbeErr != nil || hardwareDuration*10 >= softwareDuration*9 {
			capability.ReasonCodes = []string{map[string]string{"thumbnail": "single_thumbnail_prefers_software",
				"transcode": "rendition_prefers_software"}[operation]}
			continue
		}
		capability.Eligible = true
		capability.ReasonCodes = nil
		result.Executors = append(result.Executors, PlannedExecutor{Name: candidate.backend,
			CapabilityKey: key, Generator: hardwareGenerator})
	}
	result.Executors = append(result.Executors, PlannedExecutor{Name: "software",
		CapabilityKey: softwareKey, Generator: ffmpegGenerator{path: planner.path}})
	planner.rememberCapabilities(result.Capabilities, now)
	return result, nil
}

// hardwareGenerator is the generator a hardware candidate is probed and
// planned with. A thumbnail's reports stalls to the breaker, so a probe its
// deadline kills on a wedged GPU opens it; paused reports that the breaker
// is open and the candidate must not be probed at all.
func (planner *ffmpegPlanner) hardwareGenerator(candidate hardwareCandidate, device hardwareDevice,
	operation string) (generator ffmpegGenerator, paused bool) {
	// The planner's FFprobe lets the generator learn its source's layout
	// (checkHardwareSource), so a 10-bit surface is copied off as p010le.
	generator = ffmpegGenerator{path: planner.path, probePath: planner.probePath, hwaccel: candidate.hwaccel,
		device: device.argument}
	if build, _ := planner.GraphBuild(); build.Known() {
		generator.build = &build
	}
	// Every planned hardware generator obeys the GPU quarantine list at
	// launch, a packaged rendition's included (launchRefused).
	generator.gate = planner.decode
	if operation != "thumbnail" || planner.decode == nil {
		return generator, false
	}
	if planner.decode.open(hardwarestall.DeviceKey(candidate.hwaccel, device.argument)) {
		return ffmpegGenerator{}, true
	}
	generator.decode = planner.decode
	return generator, false
}

func (planner *ffmpegPlanner) SensedPlaybackEncoder(ctx context.Context) (Capability, bool, error) {
	encoders, err := planner.SensedPlaybackEncoders(ctx)
	if err != nil || len(encoders) == 0 {
		return Capability{}, false, err
	}
	return encoders[0], true, nil
}

// SensedPlaybackEncoders is every hardware encoder this host's FFmpeg can
// use for playback, one per visible device, backends in strength order
// (hwgraph.PlaybackOrder: NVIDIA, AMD AMF, Intel QSV, VAAPI, VideoToolbox,
// ARM v4l2m2m) and devices in selector order. A backend whose H.264
// encoder this build lacks is not one. Playback takes the first whose device
// is not paused after a stall, so a second GPU is found when the first is
// paused.
func (planner *ffmpegPlanner) SensedPlaybackEncoders(ctx context.Context) ([]Capability, error) {
	devices, err := planner.SensedDevices(ctx)
	if err != nil {
		return nil, err
	}
	build, _ := planner.GraphBuild()
	var encoders []Capability
	for _, backend := range hwgraph.PlaybackOrder {
		if !build.HasEncoder(hwgraph.HardwareEncoder(backend)) {
			continue
		}
		for _, device := range devices {
			if device.Backend == string(backend) {
				encoders = append(encoders, device)
			}
		}
	}
	return encoders, nil
}

// SensedDevices is every visible device of every packaged hardware backend
// (NVIDIA, VAAPI, QSV, VideoToolbox, AMD AMF, ARM v4l2m2m), one capability
// per device, in hardwareCandidates order and devices in selector order:
// background decodes and the administrator's device page start from it.
// The configured allowlist does not filter it, so the page can show a
// device the server is told not to use.
func (planner *ffmpegPlanner) SensedDevices(ctx context.Context) ([]Capability, error) {
	capabilities, err := planner.baseCapabilities(ctx)
	if err != nil {
		return nil, err
	}
	byBackend := make(map[string]Capability, len(capabilities))
	for _, capability := range capabilities {
		byBackend[capability.Backend] = capability
	}
	var devices []Capability
	for _, candidate := range hardwareCandidates {
		packagedCapability, packaged := byBackend[candidate.backend]
		if !packaged || !packagedCapability.Packaged {
			continue
		}
		devices = append(devices, sensedEncoders(packagedCapability, visibleHardwareDevices(candidate))...)
	}
	return devices, nil
}

// GraphBuild is what this host's FFmpeg offers and its build digest, from the
// last detection; an unknown build before the first.
func (planner *ffmpegPlanner) GraphBuild() (hwgraph.Build, string) {
	planner.mu.RLock()
	defer planner.mu.RUnlock()
	return planner.build, planner.buildDigest
}

// sensedEncoders is packaged's playback encoder on each of devices.
func sensedEncoders(packaged Capability, devices []hardwareDevice) []Capability {
	encoders := make([]Capability, 0, len(devices))
	for _, device := range devices {
		capability := packaged
		applyVisibleDevice(&capability, device)
		capability.Operation = "transcode"
		capability.Usable, capability.Healthy, capability.Eligible = true, true, true
		capability.Key = "playback-sensed:" + packaged.Backend + ":" + device.id
		capability.ReasonCodes = nil
		encoders = append(encoders, capability)
	}
	return encoders
}

func (planner *ffmpegPlanner) ExecutionQuarantined(key string) bool {
	planner.mu.Lock()
	defer planner.mu.Unlock()
	return planner.health[key].quarantinedUntil.After(time.Now().UTC())
}

func (planner *ffmpegPlanner) RecordResult(key string, succeeded bool) {
	if key == "" || strings.HasPrefix(key, "software:") {
		return
	}
	// A live playback graph is one file and one client. It must not degrade the
	// Generated Asset capability that shares the hardware device.
	if strings.Contains(key, ":live-hls:") {
		return
	}
	now := time.Now().UTC()
	planner.mu.Lock()
	defer planner.mu.Unlock()
	if planner.health == nil {
		planner.health = make(map[string]capabilityHealth)
	}
	if planner.healthAt == nil {
		planner.healthAt = make(map[string]time.Time)
	}
	planner.health[key] = updatedCapabilityHealth(planner.health[key], succeeded, now)
	planner.healthAt[key] = now
	health := planner.health[key]
	planner.evictLiveHealth()
	capability, exists := planner.known[key]
	if exists {
		if succeeded {
			if len(health.failures) >= 2 {
				capability.Healthy, capability.Eligible = false, false
				capability.ReasonCodes = []string{"degraded"}
			} else {
				capability.Healthy, capability.Eligible = true, true
				capability.ReasonCodes = nil
			}
		} else {
			capability.Healthy, capability.Eligible = false, false
			if health.quarantinedUntil.After(now) {
				capability.ReasonCodes = []string{"quarantined"}
			} else if len(health.failures) >= 2 {
				capability.ReasonCodes = []string{"degraded"}
			} else {
				capability.ReasonCodes = []string{"execution_failed"}
			}
		}
		planner.known[key] = capability
		planner.knownAt[key] = now
	}
}

func updatedCapabilityHealth(health capabilityHealth, succeeded bool, now time.Time) capabilityHealth {
	cutoff := now.Add(-capabilityFailureWindow)
	retained := health.failures[:0]
	for _, failedAt := range health.failures {
		if failedAt.After(cutoff) {
			retained = append(retained, failedAt)
		}
	}
	health.failures = retained
	if !succeeded {
		health.failures = append(health.failures, now)
		if len(health.failures) >= quarantineThreshold {
			health.quarantinedUntil = now.Add(capabilityQuarantine)
		}
	}
	return health
}

func (planner *ffmpegPlanner) evictLiveHealth() {
	for len(planner.healthAt) > 200 {
		oldestKey := ""
		var oldestAt time.Time
		for key, observedAt := range planner.healthAt {
			if !strings.Contains(key, ":live-hls:") {
				continue
			}
			if oldestKey == "" || observedAt.Before(oldestAt) {
				oldestKey, oldestAt = key, observedAt
			}
		}
		if oldestKey == "" {
			return
		}
		delete(planner.health, oldestKey)
		delete(planner.healthAt, oldestKey)
	}
}

func (planner *ffmpegPlanner) rememberCapabilities(capabilities []Capability, observedAt time.Time) {
	planner.mu.Lock()
	defer planner.mu.Unlock()
	for _, capability := range capabilities {
		if capability.TupleDigest == "" {
			continue
		}
		if _, exists := planner.known[capability.Key]; !exists && len(planner.known) >= 100 {
			var oldestKey string
			var oldestAt time.Time
			for key, seenAt := range planner.knownAt {
				if oldestKey == "" || seenAt.Before(oldestAt) {
					oldestKey, oldestAt = key, seenAt
				}
			}
			delete(planner.known, oldestKey)
			delete(planner.knownAt, oldestKey)
			delete(planner.health, oldestKey)
			delete(planner.healthAt, oldestKey)
		}
		planner.known[capability.Key] = capability
		planner.knownAt[capability.Key] = observedAt
	}
}

func (planner *ffmpegPlanner) clearPublishedCapabilities() {
	planner.known = make(map[string]Capability)
	planner.knownAt = make(map[string]time.Time)
	planner.health = make(map[string]capabilityHealth)
	planner.healthAt = make(map[string]time.Time)
}

type hardwareDevice struct {
	id, argument, fingerprint, selector string
}

// plannedDevice is the device candidate's backend plans operation on: the
// first visible one the service's device rule allows, except that a
// thumbnail (the operation the stall breaker watches while planning) passes
// over a device paused after a stall to the next one of the same backend.
// With every allowed device paused it is the first, which hardwareGenerator
// then reports paused. refused is the rule's reason when it allows none.
func (planner *ffmpegPlanner) plannedDevice(candidate hardwareCandidate, operation string,
	rule deviceRule) (device hardwareDevice, visible bool, refused string) {
	devices := visibleHardwareDevices(candidate)
	if len(devices) == 0 {
		return hardwareDevice{}, false, ""
	}
	if rule != nil {
		allowed := devices[:0:0]
		for _, device := range devices {
			capability := Capability{Backend: candidate.backend, DeviceID: device.id, RuntimeSelector: device.argument}
			if ok, reason := rule(capability); ok {
				allowed = append(allowed, device)
			} else if refused == "" {
				refused = reason
			}
		}
		if len(allowed) == 0 {
			return hardwareDevice{}, true, refused
		}
		devices = allowed
	}
	if operation == "thumbnail" && planner.decode != nil {
		for _, device := range devices {
			if !planner.decode.open(hardwarestall.DeviceKey(candidate.hwaccel, device.argument)) {
				return device, true, ""
			}
		}
	}
	return devices[0], true, ""
}

func selectHardwareDevice(candidate hardwareCandidate) (hardwareDevice, bool) {
	devices := visibleHardwareDevices(candidate)
	if len(devices) == 0 {
		return hardwareDevice{}, false
	}
	return devices[0], true
}

// visibleHardwareDevices is every accessible device with a stable identity
// that candidate's backend can use, in selector order: two NVIDIA GPUs, or
// an Intel iGPU and an AMD card, are two devices.
func visibleHardwareDevices(candidate hardwareCandidate) []hardwareDevice {
	selectors := deviceSelectors(candidate.backend)
	sort.Strings(selectors)
	return hardwareDevicesFromSelectors(candidate, selectors)
}

// hostDeviceSelectors lists the device nodes a backend could use.
func hostDeviceSelectors(backend string) []string {
	var selectors []string
	switch backend {
	case "nvidia":
		selectors, _ = filepath.Glob("/dev/nvidia[0-9]*")
	case "qsv", "vaapi":
		selectors, _ = filepath.Glob("/dev/dri/renderD*")
	case "videotoolbox":
		if runtime.GOOS == "darwin" {
			selectors = []string{"system-videotoolbox"}
		}
	case "amf":
		// D3D11 adapters are numbered by Windows; the first is the default.
		// Others are named with VELVET_HARDWARE_DEVICES (amf:1).
		if runtime.GOOS == "windows" {
			selectors = append([]string{"0"}, configuredAMFAdapters...)
		}
	case "v4l2m2m":
		// FFmpeg's v4l2m2m codecs find their own /dev/video node, so the
		// host has one v4l2m2m device when it has any.
		if nodes, _ := filepath.Glob("/dev/video[0-9]*"); v4l2m2mHost(runtime.GOOS, runtime.GOARCH) && len(nodes) > 0 {
			selectors = []string{"system-v4l2m2m"}
		}
	}
	return selectors
}

// v4l2m2mHost reports whether a host's /dev/video nodes can be memory-to-memory codecs: Linux on
// ARM, where SoC codecs live. The packaged FFmpeg has v4l2m2m codecs on amd64 too, but
// an x86 host's /dev/video node is a webcam or capture card, so it is never sensed there.
func v4l2m2mHost(goos, goarch string) bool {
	return goos == "linux" && (goarch == "arm64" || goarch == "arm")
}

func selectHardwareDeviceFromSelectors(candidate hardwareCandidate, selectors []string) (hardwareDevice, bool) {
	devices := hardwareDevicesFromSelectors(candidate, selectors)
	if len(devices) == 0 {
		return hardwareDevice{}, false
	}
	return devices[0], true
}

// configuredAMFAdapters are the D3D11 adapter indexes beyond the first that
// VELVET_HARDWARE_DEVICES names (amf:1), so a second Windows GPU is sensed.
var configuredAMFAdapters []string

// Device probes, variables so tests can stand in for device nodes and sysfs.
var (
	deviceAccessible = deviceSelectorAccessible
	deviceIdentity   = stableDeviceIdentity
	deviceVendor     = renderNodeVendor
	deviceSelectors  = hostDeviceSelectors
)

// intelPCIVendor is Intel's PCI vendor id. QSV runs only on Intel GPUs; an
// AMD or NVIDIA render node is a VAAPI (or CUDA) device, never a QSV one.
const intelPCIVendor = "0x8086"

// renderNodeVendor is the PCI vendor id of a DRM render node, from sysfs,
// or "" when it cannot be read.
func renderNodeVendor(selector string) string {
	value, err := os.ReadFile(filepath.Join("/sys/class/drm", filepath.Base(selector), "device", "vendor"))
	if err != nil || len(value) > 64 {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(string(value)))
}

func hardwareDevicesFromSelectors(candidate hardwareCandidate, selectors []string) []hardwareDevice {
	var devices []hardwareDevice
	for _, selector := range selectors {
		if !deviceAccessible(candidate.backend, selector) {
			continue
		}
		if candidate.backend == "qsv" && deviceVendor(selector) != intelPCIVendor {
			continue
		}
		stableIdentity, stable := deviceIdentity(candidate.backend, selector)
		if !stable {
			continue
		}
		argument := selector
		if candidate.backend == "nvidia" {
			argument = strings.TrimPrefix(filepath.Base(selector), "nvidia")
		} else if candidate.backend == "videotoolbox" || candidate.backend == "v4l2m2m" {
			argument = ""
		}
		fingerprint := deviceFingerprint(candidate.backend, stableIdentity)
		devices = append(devices, hardwareDevice{id: candidate.backend + "-" + fingerprint[:12], argument: argument,
			fingerprint: fingerprint, selector: selector})
	}
	return devices
}

func deviceSelectorAccessible(backend, selector string) bool {
	if backend == "videotoolbox" || backend == "amf" || backend == "v4l2m2m" {
		return true
	}
	device, err := os.OpenFile(selector, os.O_RDWR, 0)
	if err != nil {
		return false
	}
	return device.Close() == nil
}

func applyVisibleDevice(capability *Capability, device hardwareDevice) {
	capability.DeviceID = device.id
	capability.RuntimeSelector = device.argument
	capability.Visible = true
}

func (planner *ffmpegPlanner) pruneUnavailableKnownCapabilitiesLocked() {
	visibleDevices := make(map[string]string)
	for _, candidate := range hardwareCandidates {
		if device, visible := selectHardwareDevice(candidate); visible {
			visibleDevices[candidate.backend] = device.id
		}
	}
	for key, capability := range planner.known {
		if capability.Backend == "software" {
			continue
		}
		if visibleDevices[capability.Backend] != capability.DeviceID {
			delete(planner.known, key)
			delete(planner.knownAt, key)
		}
	}
}

func deviceFingerprint(backend, identity string) string {
	identity = backend + "\x00" + identity
	digest := sha256.Sum256([]byte(identity))
	return hex.EncodeToString(digest[:])
}

func stableDeviceIdentity(backend, selector string) (string, bool) {
	if backend == "nvidia" {
		minor := strings.TrimPrefix(filepath.Base(selector), "nvidia")
		informationFiles, _ := filepath.Glob("/proc/driver/nvidia/gpus/*/information")
		sort.Strings(informationFiles)
		for _, informationFile := range informationFiles {
			value, err := os.ReadFile(informationFile)
			if err != nil || len(value) > 64*1024 {
				continue
			}
			text := string(value)
			if !strings.Contains(text, "Device Minor: "+minor) {
				continue
			}
			for _, line := range strings.Split(text, "\n") {
				if uuid, found := strings.CutPrefix(strings.TrimSpace(line), "GPU UUID:"); found {
					return strings.TrimSpace(uuid), true
				}
			}
			return filepath.Base(filepath.Dir(informationFile)), true
		}
	}
	if backend == "qsv" || backend == "vaapi" {
		sysDevice := filepath.Join("/sys/class/drm", filepath.Base(selector), "device")
		if canonical, err := filepath.EvalSymlinks(sysDevice); err == nil {
			return canonical, true
		}
	}
	if backend == "videotoolbox" && selector == "system-videotoolbox" {
		return selector, true
	}
	if backend == "v4l2m2m" && selector == "system-v4l2m2m" {
		return selector, true
	}
	if backend == "amf" && selector != "" && strings.Trim(selector, "0123456789") == "" {
		return "d3d11va-adapter:" + selector, true
	}
	return "", false
}

func (planner *ffmpegPlanner) currentHealth(key string, now time.Time) capabilityHealth {
	planner.mu.Lock()
	defer planner.mu.Unlock()
	health := planner.health[key]
	cutoff := now.Add(-capabilityFailureWindow)
	retained := health.failures[:0]
	for _, failedAt := range health.failures {
		if failedAt.After(cutoff) {
			retained = append(retained, failedAt)
		}
	}
	health.failures = retained
	if !health.quarantinedUntil.After(now) {
		health.quarantinedUntil = time.Time{}
	}
	planner.health[key] = health
	return health
}

// renditionEncodeMode is the encoder mode a packaged rendition on
// candidate's device encodes in: its playback probe's proven mode; "" (the
// defaults) for any other operation or when none is known.
func (planner *ffmpegPlanner) renditionEncodeMode(candidate hardwareCandidate, device hardwareDevice,
	operation string) string {
	if operation != "transcode" || planner.encodeMode == nil {
		return ""
	}
	return planner.encodeMode(candidate.backend, device.argument)
}

func (planner *ffmpegPlanner) mediaTuple(ctx context.Context, input string, params GenerateThumbnailParams,
	backend string, device hardwareDevice, operation string) (string, error) {
	return planner.mediaTupleInMode(ctx, input, params, backend, device, operation, "")
}

// mediaTupleInMode is the operation tuple's digest, which names a
// capability's per-file probe and health: an encoder mode other than the
// defaults is part of it, so a rendition encode's health in one mode never
// carries over to another.
func (planner *ffmpegPlanner) mediaTupleInMode(ctx context.Context, input string, params GenerateThumbnailParams,
	backend string, device hardwareDevice, operation, mode string) (string, error) {
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	output, err := mediaexec.FFprobe(probeCtx, planner.probePath, "-v", "error", "-select_streams", "v:0",
		"-show_entries", "stream=codec_name,profile,level,pix_fmt,width,height", "-of", "json", input).Output()
	if err != nil {
		return "", err
	}
	var payload struct {
		Streams []struct {
			CodecName string `json:"codec_name"`
			Profile   string `json:"profile"`
			Level     int    `json:"level"`
			Pixel     string `json:"pix_fmt"`
			Width     int    `json:"width"`
			Height    int    `json:"height"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(output, &payload); err != nil || len(payload.Streams) != 1 {
		return "", errors.New("video tuple could not be inspected")
	}
	stream := payload.Streams[0]
	if stream.CodecName == "" || stream.Pixel == "" || stream.Width < 1 || stream.Height < 1 {
		return "", errors.New("video tuple is incomplete")
	}
	planJSON, err := json.Marshal(struct {
		StreamPlan   transcode.Plan         `json:"streamPlan"`
		Presentation transcode.Presentation `json:"presentation"`
		Derived2D    bool                   `json:"derived2D"`
		Bitrate      int64                  `json:"bitrate"`
	}{transcode.IdentityPlan(params.StreamPlan), params.Presentation, params.Derived2D, params.Bitrate})
	if err != nil {
		return "", fmt.Errorf("encode operation tuple: %w", err)
	}
	value := fmt.Sprintf("%s-v2\x00%s\x00%s\x00%d\x00%s\x00%dx%d\x00%d:%d\x00scale:decrease\x00%s\x00%s\x00%s\x00%s\x00%s",
		operation,
		stream.CodecName, stream.Profile, stream.Level, stream.Pixel, stream.Width, stream.Height, params.Width, params.Height,
		planner.currentBuildDigest(), device.fingerprint, runtimeFingerprint(ctx, backend), params.StreamPlan.Intent, planJSON)
	if mode != "" && mode != hwgraph.DefaultEncodeMode {
		value += "\x00encode_mode:" + mode
	}
	digest := sha256.Sum256([]byte(value))
	return hex.EncodeToString(digest[:]), nil
}

func (planner *ffmpegPlanner) currentBuildDigest() string {
	planner.mu.RLock()
	defer planner.mu.RUnlock()
	return planner.buildDigest
}

func runtimeFingerprint(ctx context.Context, backend string) string {
	parts := []string{runtime.GOOS, runtime.GOARCH, runtime.Version(), backend}
	if kernel, ok := kernelIdentity(ctx); ok {
		parts = append(parts, kernel)
	}
	for _, path := range []string{"/proc/driver/nvidia/version", "/sys/module/i915/version", "/sys/module/amdgpu/version"} {
		if value, err := os.ReadFile(path); err == nil && len(value) <= 64*1024 {
			parts = append(parts, strings.TrimSpace(string(value)))
		}
	}
	digest := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(digest[:])
}

func capabilityKey(backend, deviceID, tupleDigest string) string {
	return capabilityKeyForOperation(backend, deviceID, "thumbnail", tupleDigest)
}

func capabilityKeyForOperation(backend, deviceID, operation, tupleDigest string) string {
	return backend + ":" + deviceID + ":" + operation + ":" + tupleDigest
}

func (planner *ffmpegPlanner) probeOperation(ctx context.Context, generator Generator, input string,
	params GenerateThumbnailParams) (time.Duration, error) {
	if planner.timeProbe != nil {
		return planner.timeProbe(ctx, generator, input, params)
	}
	ctx, release, err := backgroundExecutor(ctx, PlannedExecutor{Generator: generator}, false)
	if err != nil {
		return 0, err
	}
	defer release()
	if params.AssetType != "transcoded_rendition" {
		return probeThumbnail(ctx, generator, input, params)
	}
	probeFile, err := os.CreateTemp("", "velvet-transcode-capability-*.mp4")
	if err != nil {
		return 0, err
	}
	probePath := probeFile.Name()
	_ = probeFile.Close()
	defer os.Remove(probePath)
	params.ProbeDurationMS = 2_000
	startedAt := time.Now()
	if err := generator.Generate(ctx, input, probePath, params); err != nil {
		return 0, err
	}
	duration := time.Since(startedAt)
	validation := params
	validation.DurationMS = params.ProbeDurationMS
	if err := validateTranscodedRendition(ctx, probePath, validation, planner.probePath); err != nil {
		return 0, err
	}
	return duration, nil
}

func probeThumbnail(ctx context.Context, generator Generator, input string, params GenerateThumbnailParams) (time.Duration, error) {
	probeFile, err := os.CreateTemp("", "velvet-capability-*.jpg")
	if err != nil {
		return 0, err
	}
	probePath := probeFile.Name()
	_ = probeFile.Close()
	defer os.Remove(probePath)
	startedAt := time.Now()
	params.capabilityProbe = true
	if err := generator.Generate(ctx, input, probePath, params); err != nil {
		return 0, err
	}
	duration := time.Since(startedAt)
	if err := validateThumbnail(probePath, params); err != nil {
		return 0, err
	}
	return duration, nil
}

func (planner *ffmpegPlanner) baseCapabilities(ctx context.Context) ([]Capability, error) {
	planner.mu.RLock()
	if planner.detected && time.Since(planner.detectedAt) < capabilityCacheTTL {
		result := cloneCapabilities(planner.base)
		planner.mu.RUnlock()
		return result, nil
	}
	planner.mu.RUnlock()
	planner.detectMu.Lock()
	defer planner.detectMu.Unlock()
	planner.mu.RLock()
	if planner.detected && time.Since(planner.detectedAt) < capabilityCacheTTL {
		result := cloneCapabilities(planner.base)
		planner.mu.RUnlock()
		return result, nil
	}
	planner.mu.RUnlock()
	planner.mu.RLock()
	wasDetected := planner.detected
	previousBuildDigest := planner.buildDigest
	planner.mu.RUnlock()
	result, err := planner.detect(ctx)
	if err != nil {
		return nil, err
	}
	planner.mu.Lock()
	if !wasDetected || previousBuildDigest != planner.buildDigest {
		planner.clearPublishedCapabilities()
	} else {
		planner.pruneUnavailableKnownCapabilitiesLocked()
	}
	planner.base = cloneCapabilities(result)
	planner.detected = true
	planner.detectedAt = time.Now()
	planner.mu.Unlock()
	return result, nil
}

// expireDetection makes the next capability read sense devices again.
func (planner *ffmpegPlanner) expireDetection() {
	planner.mu.Lock()
	defer planner.mu.Unlock()
	planner.detectedAt = time.Time{}
}

func (planner *ffmpegPlanner) detect(ctx context.Context) ([]Capability, error) {
	probeCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	versionOutput, versionErr := commandOutput(probeCtx, planner.path, "-version")
	if err := probeCtx.Err(); err != nil {
		return nil, err
	}
	software := readyCapability("software")
	buildIdentity := versionOutput
	if versionErr == nil {
		if buildConfiguration, err := commandOutput(probeCtx, planner.path, "-buildconf"); err == nil {
			buildIdentity += "\x00" + buildConfiguration
		}
	}
	buildHash := sha256.Sum256([]byte(buildIdentity + "\x00" + planner.path + "\x00" + runtimeFingerprint(probeCtx, "ffmpeg")))
	planner.mu.Lock()
	planner.buildDigest = hex.EncodeToString(buildHash[:])
	planner.mu.Unlock()
	if versionErr != nil {
		software = Capability{Backend: "software", Operation: "thumbnail", ReasonCodes: []string{"not_packaged"}}
	}
	result := []Capability{software}
	if versionErr != nil {
		for _, candidate := range hardwareCandidates {
			result = append(result, Capability{Key: capabilityKey(candidate.backend, "unselected", "unprobed"), DeviceID: "unselected",
				Backend: candidate.backend, Operation: "thumbnail", ReasonCodes: []string{"not_packaged"}})
		}
		return result, nil
	}
	hwaccels, err := commandOutput(probeCtx, planner.path, "-hwaccels")
	if err != nil {
		return nil, err
	}
	decoders, err := commandOutput(probeCtx, planner.path, "-decoders")
	if err != nil {
		return nil, err
	}
	filters, err := commandOutput(probeCtx, planner.path, "-filters")
	if err != nil {
		return nil, err
	}
	encoders, err := commandOutput(probeCtx, planner.path, "-encoders")
	if err != nil {
		return nil, err
	}
	build := hwgraph.ParseBuild(filters, encoders, decoders)
	planner.mu.Lock()
	planner.build = build
	planner.mu.Unlock()
	commonGraph := strings.Contains(filters, " scale ") && strings.Contains(encoders, " mjpeg ")
	for _, candidate := range hardwareCandidates {
		packaged := commonGraph
		if candidate.hwaccel != "" {
			packaged = packaged && strings.Contains(hwaccels, candidate.hwaccel)
		}
		if candidate.decoderToken != "" {
			packaged = packaged && strings.Contains(decoders, candidate.decoderToken)
		}
		reason := "operation_probe_required"
		if !packaged {
			reason = "not_packaged"
		} else if candidate.hwaccel == "" {
			reason = "unsupported_operation_tuple"
		}
		result = append(result, Capability{Key: capabilityKey(candidate.backend, "unselected", "unprobed"), DeviceID: "unselected",
			Backend: candidate.backend, Operation: "thumbnail", Packaged: packaged,
			ReasonCodes: []string{reason}})
	}
	return result, nil
}

func commandOutput(ctx context.Context, path, argument string) (string, error) {
	output, err := mediaexec.FFmpeg(ctx, path, "-hide_banner", argument).CombinedOutput()
	if err != nil {
		return "", err
	}
	return strings.ToLower(string(output)), nil
}

func readyCapability(backend string) Capability {
	return Capability{Key: capabilityKey(backend, "default", "unprobed"), DeviceID: "default", Backend: backend, Operation: "thumbnail", Packaged: true, Visible: true,
		Usable: true, Healthy: true, Eligible: true}
}

func cloneCapabilities(source []Capability) []Capability {
	result := make([]Capability, len(source))
	copy(result, source)
	for index := range result {
		result[index].ReasonCodes = append([]string(nil), source[index].ReasonCodes...)
	}
	return result
}
