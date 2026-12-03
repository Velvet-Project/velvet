//go:build linux || darwin

package extensions

import (
	"fmt"
	"os"
	"os/signal"
	"runtime"
	"syscall"

	"golang.org/x/sys/unix"
)

// workerCPUGraceSeconds is how far the CPU hard limit, where Linux kills the
// process, sits above the soft limit that sends SIGXCPU.
const workerCPUGraceSeconds = 5

// applyWorkerRlimits lowers this worker process's file size, CPU time and,
// on Linux, address space limits. Go ignores SIGXFSZ, so an oversized write
// fails with EFBIG. Go also ignores SIGXCPU, and macOS never kills at the
// hard limit, so the worker exits on SIGXCPU itself. Linux must enforce every
// limit; elsewhere a refused limit is skipped so development hosts still run.
func applyWorkerRlimits(limits WorkerLimits) error {
	type limit struct {
		resource  int
		soft, max uint64
		name      string
	}
	wanted := []limit{}
	if limits.StorageBytes > 0 {
		size := uint64(max(limits.StorageBytes, workerFileSizeFloor))
		wanted = append(wanted, limit{unix.RLIMIT_FSIZE, size, size, "file size"})
	}
	if limits.CPUSeconds > 0 {
		exitOnCPULimit()
		wanted = append(wanted, limit{unix.RLIMIT_CPU, limits.CPUSeconds, limits.CPUSeconds + workerCPUGraceSeconds,
			"CPU time"})
	}
	// macOS does not enforce RLIMIT_AS.
	if limits.AddressSpaceBytes > 0 && runtime.GOOS == "linux" {
		wanted = append(wanted, limit{unix.RLIMIT_AS, limits.AddressSpaceBytes, limits.AddressSpaceBytes, "address space"})
	}
	for _, item := range wanted {
		var current unix.Rlimit
		err := unix.Getrlimit(item.resource, &current)
		if err == nil {
			hard := min(item.max, current.Max)
			err = unix.Setrlimit(item.resource, &unix.Rlimit{Cur: min(item.soft, hard), Max: hard})
		}
		if err != nil && runtime.GOOS == "linux" {
			return fmt.Errorf("limit extension worker %s: %w", item.name, err)
		}
	}
	return nil
}

// exitOnCPULimit ends the worker when the kernel reports its CPU soft limit.
func exitOnCPULimit() {
	exceeded := make(chan os.Signal, 1)
	signal.Notify(exceeded, syscall.SIGXCPU)
	go func() {
		<-exceeded
		_, _ = os.Stderr.WriteString("extension worker exceeded its CPU time limit\n")
		os.Exit(3)
	}()
}
