package hardwarestall

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"sync"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/remotedevice"
)

// DeviceOutageStore persists the first trip of every device still awaiting
// a passing recovery probe.
type DeviceOutageStore interface {
	LoadGPUDeviceOutages(context.Context) (map[string]time.Time, error)
	SaveGPUDeviceOutages(context.Context, map[string]time.Time) error
}

// RestoreDeviceOutages loads the outage clocks before the breaker is shared
// with playback, generated assets or the startup probes.
func (breaker *Breaker) RestoreDeviceOutages(ctx context.Context, store DeviceOutageStore) error {
	stored, err := store.LoadGPUDeviceOutages(ctx)
	if err != nil {
		return fmt.Errorf("load GPU outage clocks: %w", err)
	}
	outages, rekeyed := canonicalOutages(stored)
	breaker.mu.Lock()
	breaker.unavailable = outages
	breaker.outagePersistence = &deviceOutagePersistence{store: store}
	retryAt := breaker.clock().Add(breaker.cooldownDuration())
	for device := range outages {
		if _, _, remote := remotedevice.Split(device); !remote {
			breaker.retryRecoveryLocked(device, retryAt)
		}
	}
	breaker.mu.Unlock()
	if rekeyed {
		breaker.persistDeviceOutages()
	}
	return nil
}

// canonicalOutages moves outages stored before stable keys onto them; two
// old keys of one GPU keep the earlier clock.
func canonicalOutages(stored map[string]time.Time) (map[string]time.Time, bool) {
	if stored == nil {
		return nil, false
	}
	outages := make(map[string]time.Time, len(stored))
	rekeyed := false
	for device, at := range stored {
		key := CanonicalDeviceKey(device)
		rekeyed = rekeyed || key != device
		if earlier, seen := outages[key]; !seen || at.Before(earlier) {
			outages[key] = at
		}
	}
	return outages, rekeyed
}

// RemoteOutageGenerations snapshots the outages a worker's next capabilities poll may clear.
func (breaker *Breaker) RemoteOutageGenerations(worker string) map[string]uint64 {
	if breaker == nil {
		return nil
	}
	breaker.mu.Lock()
	defer breaker.mu.Unlock()
	generations := make(map[string]uint64)
	for device := range breaker.unavailable {
		if owner, _, remote := remotedevice.Split(device); remote && owner == worker {
			generations[device] = breaker.generations[device]
		}
	}
	return generations
}

// HasDeviceOutages reports whether any device is still awaiting recovery.
func (breaker *Breaker) HasDeviceOutages() bool {
	breaker.mu.Lock()
	defer breaker.mu.Unlock()
	return len(breaker.unavailable) != 0
}

const (
	deviceOutageWriteTimeout = 2 * time.Second
	deviceOutageWriteRetry   = 30 * time.Second
)

type deviceOutagePersistence struct {
	store DeviceOutageStore

	// Serialize snapshots and writes so a recovery and another trip cannot
	// overwrite each other out of order. No I/O holds the breaker lock.
	mu      sync.Mutex
	retry   *time.Timer
	stopped bool
}

func (breaker *Breaker) persistDeviceOutages() {
	persistence := breaker.outagePersistence
	if persistence == nil {
		return
	}
	persistence.mu.Lock()
	defer persistence.mu.Unlock()
	if persistence.stopped {
		return
	}
	if persistence.retry != nil {
		persistence.retry.Stop()
		persistence.retry = nil
	}
	if err := persistence.write(breaker); err != nil {
		slog.Warn("could not save GPU outage clocks", "error", err)
		persistence.retry = time.AfterFunc(deviceOutageWriteRetry, breaker.persistDeviceOutages)
	}
}

func (persistence *deviceOutagePersistence) write(breaker *Breaker) error {
	breaker.mu.Lock()
	outages := maps.Clone(breaker.unavailable)
	breaker.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), deviceOutageWriteTimeout)
	defer cancel()
	return persistence.store.SaveGPUDeviceOutages(ctx, outages)
}

func (breaker *Breaker) stopDeviceOutageWrites() {
	persistence := breaker.outagePersistence
	if persistence == nil {
		return
	}
	persistence.mu.Lock()
	defer persistence.mu.Unlock()
	persistence.stopped = true
	if persistence.retry != nil {
		persistence.retry.Stop()
		persistence.retry = nil
		if err := persistence.write(breaker); err != nil {
			slog.Warn("could not save GPU outage clocks at shutdown", "error", err)
		}
	}
}
