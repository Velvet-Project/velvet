package extensions

import (
	"context"
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"sync"
)

// WorkerLimits are the ceilings Runner gives one worker process. The worker
// applies them to itself before it reads the module.
type WorkerLimits struct {
	// ReadOnly prohibits changes to the mounted data directory.
	ReadOnly bool
	// StorageBytes caps the bytes the workspace may hold; zero is unlimited.
	StorageBytes int64
	// CPUSeconds caps the process's CPU time; zero is unlimited.
	CPUSeconds uint64
	// AddressSpaceBytes caps virtual memory where the OS enforces it; zero is
	// unlimited.
	AddressSpaceBytes uint64
}

const (
	// workerAddressSpaceBytes bounds a worker's virtual memory where the OS
	// enforces it: 256 MiB of guest memory, a 64 MiB module, its compiled code
	// and the Go runtime fit with room to spare.
	workerAddressSpaceBytes = 4 << 30
	// workerFileSizeFloor keeps RLIMIT_FSIZE above compiled-code cache files;
	// the workspace quota stays exact.
	workerFileSizeFloor = 1 << 30
)

// workerLimitsFor derives a worker's limits from a manifest's. CPU time gets
// headroom over the wall-clock timeout, which ends the invocation first.
func workerLimitsFor(limits Limits) WorkerLimits {
	return WorkerLimits{StorageBytes: limits.MaxStorageBytes, CPUSeconds: uint64(max(limits.TimeoutSeconds, 1))*2 + 30,
		AddressSpaceBytes: workerAddressSpaceBytes}
}

func (limits WorkerLimits) arguments() []string {
	arguments := []string{}
	if limits.ReadOnly {
		arguments = append(arguments, "--read-only=true")
	}
	if limits.StorageBytes > 0 {
		arguments = append(arguments, "--storage-bytes="+strconv.FormatInt(limits.StorageBytes, 10))
	}
	if limits.CPUSeconds > 0 {
		arguments = append(arguments, "--cpu-seconds="+strconv.FormatUint(limits.CPUSeconds, 10))
	}
	if limits.AddressSpaceBytes > 0 {
		arguments = append(arguments, "--address-space-bytes="+strconv.FormatUint(limits.AddressSpaceBytes, 10))
	}
	return arguments
}

// parseWorkerArguments splits leading --name=value limits from the
// positional arguments.
func parseWorkerArguments(arguments []string) ([]string, WorkerLimits, error) {
	var limits WorkerLimits
	for len(arguments) > 0 && strings.HasPrefix(arguments[0], "--") {
		name, value, _ := strings.Cut(strings.TrimPrefix(arguments[0], "--"), "=")
		var err error
		switch name {
		case "read-only":
			limits.ReadOnly, err = strconv.ParseBool(value)
		case "storage-bytes":
			limits.StorageBytes, err = strconv.ParseInt(value, 10, 64)
			if err == nil && limits.StorageBytes < 1 {
				err = fmt.Errorf("must be positive")
			}
		case "cpu-seconds":
			limits.CPUSeconds, err = strconv.ParseUint(value, 10, 64)
		case "address-space-bytes":
			limits.AddressSpaceBytes, err = strconv.ParseUint(value, 10, 64)
		default:
			err = fmt.Errorf("unknown option")
		}
		if err != nil {
			return nil, WorkerLimits{}, fmt.Errorf("extension worker option %s: %w", arguments[0], err)
		}
		arguments = arguments[1:]
	}
	return arguments, limits, nil
}

// DefaultMaxWorkers is how many worker processes run at once unless
// VELVET_PLUGIN_MAX_WORKERS says otherwise.
func DefaultMaxWorkers() int { return min(max(runtime.NumCPU(), 2), 8) }

var (
	workerSlotsMu sync.Mutex
	workerSlots   = make(chan struct{}, DefaultMaxWorkers())
)

// SetMaxWorkers bounds the worker processes of every plugin together. Workers
// already running keep the slot they hold.
func SetMaxWorkers(maximum int) {
	if maximum < 1 {
		maximum = DefaultMaxWorkers()
	}
	workerSlotsMu.Lock()
	workerSlots = make(chan struct{}, maximum)
	workerSlotsMu.Unlock()
}

// acquireWorker waits for a worker slot until ctx ends.
func acquireWorker(ctx context.Context) (func(), error) {
	workerSlotsMu.Lock()
	slots := workerSlots
	workerSlotsMu.Unlock()
	select {
	case slots <- struct{}{}:
		return func() { <-slots }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
