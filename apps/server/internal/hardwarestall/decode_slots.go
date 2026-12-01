package hardwarestall

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// Some GPUs hang when several decodes of one heavy kind run on them at once:
// an Intel GPU (i915) can hang and reset
// its engines under concurrent hardware decodes of beyond-UHD HEVC VR sources
// (7260x3630, 7680x3840). DecodeSlots bounds how many decodes of such a class
// run at once on one physical device, keyed like the breaker (DeviceKey, so
// VAAPI and QSV on one render node share the slots).
//
// The mechanism is vendor-neutral: a limit is per device vendor and decode
// class (DefaultDecodeLimits), and a class without a limit for the device's
// vendor is never bounded. Today only Intel has one: one beyond-UHD HEVC
// decode at a time. NVIDIA, AMD, Apple and ARM devices are unbounded until
// one of them shows the same fault.
//
// Interactive playback never waits behind generated work: AcquireInteractive
// asks generated decodes holding the slot to yield (they stop, and their work
// goes on in software), waits only for them to let go, and takes it. A second
// playback of the class on the same device gets ErrDecodeSlotBusy at once and
// plays in software, as on a paused device. Generated work (Acquire) waits
// for a free slot up to a bound, and then takes the software path the
// existing admission rules give a refused hardware launch.

// Decode classes.
const (
	// DecodeClassHEVCBeyondUHD is an HEVC source larger than UHD (BeyondUHD).
	DecodeClassHEVCBeyondUHD = "hevc_beyond_uhd"
)

// BeyondUHD reports whether a frame is larger than UHD: more pixels than
// 4096x2304. It is the boundary SourceClass and the background speed rule
// use. A pixel count is the same rotated, so a portrait 2304x4096 source is
// UHD and a rotated 3840x7680 VR source is beyond it; an odd size such as
// 5120x1440 counts by its pixels (UHD). An unknown size (zero) is not beyond.
func BeyondUHD(width, height int64) bool {
	return width > 0 && height > 0 && width*height > 4096*2304
}

// DecodeClass is media's decode class, or "" for a decode no class covers
// (an unknown codec or size included).
func DecodeClass(media Media) string {
	switch strings.ToLower(strings.TrimSpace(media.Codec)) {
	case "hevc", "h265":
		if BeyondUHD(media.Width, media.Height) {
			return DecodeClassHEVCBeyondUHD
		}
	}
	return ""
}

// Vendor is a GPU's maker, as DeviceVendor reads it.
type Vendor string

// GPU vendors; VendorUnknown is a device whose vendor cannot be read.
const (
	VendorUnknown Vendor = ""
	VendorIntel   Vendor = "intel"
	VendorAMD     Vendor = "amd"
	VendorNVIDIA  Vendor = "nvidia"
	VendorApple   Vendor = "apple"
	VendorARM     Vendor = "arm"
)

// DefaultDecodeLimits are, per vendor and decode class, how many decodes of
// the class one device runs at once. A missing entry is no limit.
var DefaultDecodeLimits = map[Vendor]map[string]int{
	VendorIntel: {DecodeClassHEVCBeyondUHD: 1},
}

// pciVendors are the PCI vendor ids of a DRM render node's GPU.
var pciVendors = map[string]Vendor{"0x8086": VendorIntel, "0x1002": VendorAMD, "0x10de": VendorNVIDIA}

// readPCIVendor reads a render node's PCI vendor id from sysfs; a variable
// so tests can stand in for sysfs.
var readPCIVendor = func(renderNode string) string {
	value, err := os.ReadFile(filepath.Join("/sys/class/drm", filepath.Base(renderNode), "device", "vendor"))
	if err != nil || len(value) > 64 {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(string(value)))
}

// DeviceVendor is the vendor of the device a DeviceKey names: a stable PCI
// key's or a render node's PCI vendor (VAAPI runs on Intel and AMD GPUs; QSV
// only on Intel), and the one vendor of each other family (CUDA and NVIDIA
// UUIDs NVIDIA, AMF's D3D11 adapters AMD, VideoToolbox Apple, v4l2m2m ARM).
func DeviceVendor(device string) Vendor {
	switch {
	case strings.HasPrefix(device, "pci:"):
		return pciVendors[stableKeyVendor(device)]
	case strings.HasPrefix(device, "nvidia:"):
		return VendorNVIDIA
	case strings.HasPrefix(device, "/"):
		return pciVendors[readPCIVendor(device)]
	case device == "cuda" || strings.HasPrefix(device, "cuda:"):
		return VendorNVIDIA
	case device == "d3d11va" || strings.HasPrefix(device, "d3d11va:"):
		return VendorAMD
	case device == "videotoolbox":
		return VendorApple
	case device == "v4l2m2m":
		return VendorARM
	}
	return VendorUnknown
}

// stableKeyVendor is the vendor ID of "pci:<address>/<vendor>:<device>" in
// readPCIVendor's form ("0x8086"), or "" when the key is malformed.
func stableKeyVendor(key string) string {
	_, ids, found := strings.Cut(strings.TrimPrefix(key, "pci:"), "/")
	vendor, _, hasDevice := strings.Cut(ids, ":")
	if !found || !hasDevice || vendor == "" {
		return ""
	}
	return "0x" + strings.ToLower(vendor)
}

// ErrDecodeSlotBusy is a decode that could not have its device's slot for its
// class: a refusal like a paused device's, which says nothing about the
// source or the device.
var ErrDecodeSlotBusy = errors.New("the device is already decoding as many sources of this class as it safely can")

// DecodeLimit is one bounded class on one device, as the operator sees it.
type DecodeLimit struct {
	Device string
	Vendor Vendor
	Class  string
	// Limit is how many decodes of the class may run at once; InUse how many
	// do now, Interactive how many of those are playback.
	Limit, InUse, Interactive int
}

type slotKey struct{ device, class string }

type slotHolder struct {
	interactive bool
	// yield asks a generated holder to stop; it is called at most once.
	yield    func()
	yielding bool
}

// DecodeSlots is the process's per-device decode class limits. Its zero
// value uses DefaultDecodeLimits and DeviceVendor; a nil DecodeSlots bounds
// nothing.
type DecodeSlots struct {
	mu sync.Mutex
	// limits and vendorOf replace the defaults, for tests.
	limits   map[Vendor]map[string]int
	vendorOf func(device string) Vendor
	vendors  map[string]Vendor
	held     map[slotKey][]*slotHolder
	// pending counts the interactive decodes waiting for generated holders
	// to yield: a generated decode never takes the slot they wait for.
	pending map[slotKey]int
	wake    chan struct{}
}

// SetVendorResolver replaces how a device's vendor is read, for tests.
func (slots *DecodeSlots) SetVendorResolver(vendorOf func(device string) Vendor) {
	slots.mu.Lock()
	defer slots.mu.Unlock()
	slots.vendorOf, slots.vendors = vendorOf, nil
}

// SetLimits replaces DefaultDecodeLimits, for tests.
func (slots *DecodeSlots) SetLimits(limits map[Vendor]map[string]int) {
	slots.mu.Lock()
	defer slots.mu.Unlock()
	slots.limits = limits
}

func (slots *DecodeSlots) vendorLocked(device string) Vendor {
	if vendor, ok := slots.vendors[device]; ok {
		return vendor
	}
	resolve := slots.vendorOf
	if resolve == nil {
		resolve = DeviceVendor
	}
	vendor := resolve(device)
	if slots.vendors == nil {
		slots.vendors = make(map[string]Vendor)
	}
	slots.vendors[device] = vendor
	return vendor
}

func (slots *DecodeSlots) limitLocked(device, class string) int {
	if class == "" || device == "" {
		return 0
	}
	limits := slots.limits
	if limits == nil {
		limits = DefaultDecodeLimits
	}
	return limits[slots.vendorLocked(device)][class]
}

// Limit is how many decodes of class device runs at once, 0 for no limit.
func (slots *DecodeSlots) Limit(device, class string) int {
	if slots == nil {
		return 0
	}
	slots.mu.Lock()
	defer slots.mu.Unlock()
	return slots.limitLocked(device, class)
}

// Bounded reports whether device has a limit for any class, so a caller
// that does not know its source yet knows whether to look it up.
func (slots *DecodeSlots) Bounded(device string) bool {
	if slots == nil || device == "" {
		return false
	}
	slots.mu.Lock()
	defer slots.mu.Unlock()
	limits := slots.limits
	if limits == nil {
		limits = DefaultDecodeLimits
	}
	return len(limits[slots.vendorLocked(device)]) > 0
}

func (slots *DecodeSlots) notifyLocked() {
	if slots.wake != nil {
		close(slots.wake)
	}
	slots.wake = make(chan struct{})
}

func (slots *DecodeSlots) wakeLocked() chan struct{} {
	if slots.wake == nil {
		slots.wake = make(chan struct{})
	}
	return slots.wake
}

func (slots *DecodeSlots) takeLocked(key slotKey, holder *slotHolder) func() {
	if slots.held == nil {
		slots.held = make(map[slotKey][]*slotHolder)
	}
	slots.held[key] = append(slots.held[key], holder)
	return sync.OnceFunc(func() {
		slots.mu.Lock()
		defer slots.mu.Unlock()
		holders := slots.held[key]
		if index := slices.Index(holders, holder); index >= 0 {
			holders = slices.Delete(holders, index, index+1)
		}
		if len(holders) == 0 {
			delete(slots.held, key)
		} else {
			slots.held[key] = holders
		}
		slots.notifyLocked()
	})
}

// waitLocked waits, with the lock released, until a slot changes, ctx ends
// or deadline passes; it reports whether it may go on waiting.
func (slots *DecodeSlots) waitLocked(ctx context.Context, deadline <-chan time.Time) bool {
	wake := slots.wakeLocked()
	slots.mu.Unlock()
	defer slots.mu.Lock()
	select {
	case <-wake:
		return true
	case <-ctx.Done():
	case <-deadline:
	}
	return false
}

func noRelease() {}

// Acquire takes a slot of class on device for a generated (background or
// on-demand) decode. It returns at once when the class is not bounded there.
// Otherwise it waits for a free slot while ctx lives, at most wait, and then
// fails with ErrDecodeSlotBusy. yield, when set, is called once if playback
// needs the slot: the decode must then stop soon, and its release still be
// called. The release is idempotent.
func (slots *DecodeSlots) Acquire(ctx context.Context, device, class string, wait time.Duration,
	yield func()) (func(), error) {
	if slots == nil {
		return noRelease, nil
	}
	slots.mu.Lock()
	defer slots.mu.Unlock()
	limit := slots.limitLocked(device, class)
	if limit <= 0 {
		return noRelease, nil
	}
	key := slotKey{device, class}
	timer := time.NewTimer(max(wait, 0))
	defer timer.Stop()
	for {
		if len(slots.held[key])+slots.pending[key] < limit {
			return slots.takeLocked(key, &slotHolder{yield: yield}), nil
		}
		if !slots.waitLocked(ctx, timer.C) {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			return nil, ErrDecodeSlotBusy
		}
	}
}

// AcquireInteractive takes a slot of class on device for playback, without
// waiting behind generated work: generated holders are asked to yield, as
// many as it takes, and it waits only for them to let go, at most yieldWait
// (a killed FFmpeg's exit). It fails with ErrDecodeSlotBusy at once when
// playback already holds every slot, and when the yielded decodes do not let
// go in time. It returns at once when the class is not bounded there.
func (slots *DecodeSlots) AcquireInteractive(ctx context.Context, device, class string,
	yieldWait time.Duration) (func(), error) {
	if slots == nil {
		return noRelease, nil
	}
	slots.mu.Lock()
	defer slots.mu.Unlock()
	limit := slots.limitLocked(device, class)
	if limit <= 0 {
		return noRelease, nil
	}
	key := slotKey{device, class}
	interactive := 0
	for _, holder := range slots.held[key] {
		if holder.interactive {
			interactive++
		}
	}
	// Playback already waiting here counts as holding: it takes its slot
	// first. Generated holders never count: they yield.
	if interactive+slots.pending[key] >= limit {
		return nil, ErrDecodeSlotBusy
	}
	if slots.pending == nil {
		slots.pending = make(map[slotKey]int)
	}
	slots.pending[key]++
	defer func() {
		if slots.pending[key]--; slots.pending[key] <= 0 {
			delete(slots.pending, key)
		}
		slots.notifyLocked()
	}()
	timer := time.NewTimer(max(yieldWait, 0))
	defer timer.Stop()
	for {
		holders := slots.held[key]
		// Every pending playback, this one included, needs a slot.
		if len(holders)+slots.pending[key] <= limit {
			return slots.takeLocked(key, &slotHolder{interactive: true}), nil
		}
		// Ask generated holders that have not been asked yet to stop, the
		// latest first, until enough are leaving.
		excess := len(holders) + slots.pending[key] - limit
		for index := len(holders) - 1; index >= 0 && excess > 0; index-- {
			holder := holders[index]
			if holder.interactive {
				continue
			}
			if !holder.yielding {
				holder.yielding = true
				if holder.yield != nil {
					go holder.yield()
				}
			}
			excess--
		}
		if !slots.waitLocked(ctx, timer.C) {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			return nil, ErrDecodeSlotBusy
		}
	}
}

// Limits are the bounded classes of each of devices (DeviceKeys), with what
// holds them now, sorted by device and class.
func (slots *DecodeSlots) Limits(devices []string) []DecodeLimit {
	if slots == nil {
		return nil
	}
	slots.mu.Lock()
	defer slots.mu.Unlock()
	limits := slots.limits
	if limits == nil {
		limits = DefaultDecodeLimits
	}
	var result []DecodeLimit
	for _, device := range slices.Compact(slices.Sorted(slices.Values(devices))) {
		vendor := slots.vendorLocked(device)
		classes := make([]string, 0, len(limits[vendor]))
		for class := range limits[vendor] {
			classes = append(classes, class)
		}
		slices.Sort(classes)
		for _, class := range classes {
			limit := limits[vendor][class]
			if limit <= 0 {
				continue
			}
			entry := DecodeLimit{Device: device, Vendor: vendor, Class: class, Limit: limit}
			for _, holder := range slots.held[slotKey{device, class}] {
				entry.InUse++
				if holder.interactive {
					entry.Interactive++
				}
			}
			result = append(result, entry)
		}
	}
	return result
}

// DecodeSlots is the process's decode class limits, shared by every user of
// the breaker (generated assets and playback); nil for a nil breaker.
func (breaker *Breaker) DecodeSlots() *DecodeSlots {
	if breaker == nil {
		return nil
	}
	breaker.mu.Lock()
	defer breaker.mu.Unlock()
	if breaker.slots == nil {
		breaker.slots = &DecodeSlots{}
	}
	return breaker.slots
}
