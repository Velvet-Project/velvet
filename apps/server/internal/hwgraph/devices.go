package hwgraph

import (
	"errors"
	"fmt"
	"strings"

	"github.com/Velvet-Project/velvet-server/internal/gpuid"
)

// DeviceSelector names one device (or every device of a backend) in the
// configuration, as "backend" or "backend:runtime-selector":
// "nvidia:0", "vaapi:/dev/dri/renderD129", "qsv:/dev/dri/renderD128",
// "videotoolbox", "amf:1", "v4l2m2m". "software" names the CPU. Two stable
// forms survive renumbering: "vaapi:pci:0000:00:02.0[/8086:a780]" and
// "nvidia:GPU-<uuid>".
type DeviceSelector struct {
	Backend Backend
	// Selector is the runtime selector (a CUDA index, a render node, a
	// D3D11 adapter); empty matches every device of the backend.
	Selector string
}

// ErrInvalidDeviceSelector marks a selector that names no backend.
var ErrInvalidDeviceSelector = errors.New("invalid hardware device selector")

// ParseDeviceSelector reads one selector.
func ParseDeviceSelector(value string) (DeviceSelector, error) {
	value = strings.TrimSpace(value)
	name, selector, _ := strings.Cut(value, ":")
	backend := Backend(strings.ToLower(strings.TrimSpace(name)))
	selector = strings.TrimSpace(selector)
	if backend == Software {
		if selector != "" {
			return DeviceSelector{}, fmt.Errorf("%w %q: software has no device", ErrInvalidDeviceSelector, value)
		}
		return DeviceSelector{Backend: Software}, nil
	}
	if _, ok := table[backend]; !ok {
		return DeviceSelector{}, fmt.Errorf("%w %q: the backend must be one of nvidia, vaapi, qsv, videotoolbox, amf, v4l2m2m or software",
			ErrInvalidDeviceSelector, value)
	}
	if strings.HasPrefix(strings.ToLower(selector), "pci:") {
		// sysfs IDs are lowercase hex; a GPU- UUID keeps its case.
		selector = strings.ToLower(selector)
	}
	if (backend == VideoToolbox || backend == V4L2M2M) && selector != "" {
		return DeviceSelector{}, fmt.Errorf("%w %q: %s has one implicit device", ErrInvalidDeviceSelector, value, backend)
	}
	return DeviceSelector{Backend: backend, Selector: selector}, nil
}

// ParseDeviceSelectors reads a list of selectors.
func ParseDeviceSelectors(values []string) ([]DeviceSelector, error) {
	selectors := make([]DeviceSelector, 0, len(values))
	for _, value := range values {
		selector, err := ParseDeviceSelector(value)
		if err != nil {
			return nil, err
		}
		selectors = append(selectors, selector)
	}
	return selectors, nil
}

// Matches reports whether the selector names backend's device selector: by
// runtime selector, or by stable identity ("pci:<address>[/<vendor>:<device>]",
// "GPU-<uuid>"; see gpuid).
func (selector DeviceSelector) Matches(backend Backend, runtimeSelector string) bool {
	if selector.Backend != backend {
		return false
	}
	if selector.Selector == "" || selector.Selector == runtimeSelector {
		return true
	}
	if !strings.HasPrefix(selector.Selector, "pci:") && !strings.HasPrefix(selector.Selector, "GPU-") {
		return false
	}
	key, ok := gpuid.Default().Key(string(backend), runtimeSelector)
	if !ok {
		return false
	}
	return key == selector.Selector || key == "nvidia:"+selector.Selector ||
		strings.HasPrefix(key, selector.Selector+"/")
}

// String is the selector as configured.
func (selector DeviceSelector) String() string {
	if selector.Selector == "" {
		return string(selector.Backend)
	}
	return string(selector.Backend) + ":" + selector.Selector
}

// Allowed reports whether a device passes an allowlist; an empty list allows
// every device.
func Allowed(allowlist []DeviceSelector, backend Backend, runtimeSelector string) bool {
	if len(allowlist) == 0 {
		return true
	}
	for _, selector := range allowlist {
		if selector.Matches(backend, runtimeSelector) {
			return true
		}
	}
	return false
}
