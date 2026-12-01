// Package gpuid names a GPU by what survives a reboot or re-enumeration: its
// PCI address with vendor and device IDs, or its NVIDIA UUID. A render node
// number or CUDA index can change when cards or drivers change.
package gpuid

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
)

// Resolver reads identities under root ("/" in production) and caches them.
type Resolver struct {
	root  string
	empty bool
	cache sync.Map // backend family + selector -> answer
}

// Empty is a resolver that knows no GPU, so tests do not depend on the host.
func Empty() *Resolver { return &Resolver{empty: true} }

type answer struct {
	key string
	ok  bool
}

// NewResolver reads sysfs and procfs under root.
func NewResolver(root string) *Resolver { return &Resolver{root: root} }

var current atomic.Pointer[Resolver]

func init() { current.Store(NewResolver("/")) }

// Default is the process's resolver.
func Default() *Resolver { return current.Load() }

// Use makes resolver the Default until restore is called (tests).
func Use(resolver *Resolver) (restore func()) {
	previous := current.Swap(resolver)
	return func() { current.Store(previous) }
}

// Key is the stable key of backend's device on selector (a render node path
// or a CUDA index); ok is false when no stable identity can be read.
func (resolver *Resolver) Key(backend, selector string) (string, bool) {
	family, selector := family(backend), strings.TrimSpace(selector)
	cacheKey := family + "\x00" + selector
	if cached, found := resolver.cache.Load(cacheKey); found {
		value := cached.(answer)
		return value.key, value.ok
	}
	key, ok := resolver.resolve(family, selector)
	resolver.cache.Store(cacheKey, answer{key: key, ok: ok})
	return key, ok
}

// Forget drops every cached answer, for a hardware re-detection.
func (resolver *Resolver) Forget() { resolver.cache.Clear() }

func family(backend string) string {
	switch backend = strings.ToLower(strings.TrimSpace(backend)); backend {
	case "nvidia", "cuda", "nvenc":
		return "nvidia"
	case "vaapi", "qsv":
		return "drm"
	}
	return backend
}

var renderNode = regexp.MustCompile(`^/dev/dri/(renderD[0-9]+|card[0-9]+)$`)
var pciAddress = regexp.MustCompile(`^[0-9a-f]{4}:[0-9a-f]{2}:[0-9a-f]{2}\.[0-7]$`)

func (resolver *Resolver) resolve(family, selector string) (string, bool) {
	switch {
	case resolver.empty:
		return "", false
	case family == "drm" && renderNode.MatchString(selector):
		return resolver.drmKey(filepath.Base(selector))
	case family == "nvidia" && selector != "" && strings.Trim(selector, "0123456789") == "":
		return resolver.nvidiaKey(selector)
	}
	return "", false
}

func (resolver *Resolver) drmKey(node string) (string, bool) {
	device, err := filepath.EvalSymlinks(filepath.Join(resolver.root, "sys/class/drm", node, "device"))
	if err != nil {
		return "", false
	}
	address := filepath.Base(device)
	if !pciAddress.MatchString(address) {
		return "", false
	}
	vendor, vendorOK := hexID(filepath.Join(device, "vendor"))
	product, productOK := hexID(filepath.Join(device, "device"))
	if !vendorOK || !productOK {
		return "", false
	}
	return "pci:" + address + "/" + vendor + ":" + product, true
}

func hexID(path string) (string, bool) {
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) > 16 {
		return "", false
	}
	value := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(string(raw))), "0x")
	if len(value) != 4 || strings.Trim(value, "0123456789abcdef") != "" {
		return "", false
	}
	return value, true
}

// nvidiaKey matches the CUDA index to the driver's device minor, the same
// assumption the capability planner makes today.
func (resolver *Resolver) nvidiaKey(index string) (string, bool) {
	files, _ := filepath.Glob(filepath.Join(resolver.root, "proc/driver/nvidia/gpus/*/information"))
	sort.Strings(files)
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil || len(raw) > 64*1024 {
			continue
		}
		minor, uuid := false, ""
		for _, line := range strings.Split(string(raw), "\n") {
			name, value, found := strings.Cut(line, ":")
			if !found {
				continue
			}
			switch strings.TrimSpace(name) {
			case "Device Minor":
				minor = strings.TrimSpace(value) == index
			case "GPU UUID":
				uuid = strings.TrimSpace(value)
			}
		}
		if minor && strings.HasPrefix(uuid, "GPU-") {
			return "nvidia:" + uuid, true
		}
	}
	return "", false
}
