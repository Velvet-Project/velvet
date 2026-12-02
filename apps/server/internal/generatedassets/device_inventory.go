package generatedassets

import (
	"context"
	"log/slog"
	"maps"
	"sort"
	"sync"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// DeviceInventoryStore persists every GPU the server has sensed.
type DeviceInventoryStore interface {
	LoadGPUDeviceInventory(context.Context) (map[string]storage.GPUDeviceSighting, error)
	SaveGPUDeviceInventory(context.Context, map[string]storage.GPUDeviceSighting) error
}

// LostDevice is a GPU the server sensed before and does not sense now.
type LostDevice struct {
	Key, Backend string
	LastSeen     time.Time
}

// deviceInventory remembers every allowed device key sensed, so a missing GPU
// is reported as lost. Without a store it remembers only this run.
type deviceInventory struct {
	store  DeviceInventoryStore
	mu     sync.Mutex
	loaded bool
	seen   map[string]storage.GPUDeviceSighting
}

func (inventory *deviceInventory) loadLocked(ctx context.Context) {
	if inventory.loaded {
		return
	}
	if inventory.seen == nil {
		inventory.seen = map[string]storage.GPUDeviceSighting{}
	}
	if inventory.store == nil {
		inventory.loaded = true
		return
	}
	stored, err := inventory.store.LoadGPUDeviceInventory(ctx)
	if err != nil {
		// Not loaded: nothing is saved over the stored sightings until a read works.
		slog.Warn("the GPU device inventory could not be read; it is read again on the next pass", "error", err)
		return
	}
	for key, sighting := range stored {
		if _, newer := inventory.seen[key]; !newer {
			inventory.seen[key] = sighting
		}
	}
	inventory.loaded = true
}

func (inventory *deviceInventory) saveLocked(ctx context.Context) {
	if inventory.store == nil || !inventory.loaded {
		return
	}
	if err := inventory.store.SaveGPUDeviceInventory(ctx, maps.Clone(inventory.seen)); err != nil {
		slog.Warn("the GPU device inventory could not be saved", "error", err)
	}
}

// observe records sensed (device key to backend) as seen at now and returns
// the lost devices.
func (inventory *deviceInventory) observe(ctx context.Context, sensed map[string]string, now time.Time) []LostDevice {
	inventory.mu.Lock()
	defer inventory.mu.Unlock()
	inventory.loadLocked(ctx)
	for key, backend := range sensed {
		inventory.seen[key] = storage.GPUDeviceSighting{Backend: backend, LastSeen: now}
	}
	inventory.saveLocked(ctx)
	return inventory.lostLocked(sensed)
}

// reset makes sensed the whole inventory: an administrator's re-probe.
func (inventory *deviceInventory) reset(ctx context.Context, sensed map[string]string, now time.Time) {
	inventory.mu.Lock()
	defer inventory.mu.Unlock()
	inventory.loaded = true
	inventory.seen = map[string]storage.GPUDeviceSighting{}
	for key, backend := range sensed {
		inventory.seen[key] = storage.GPUDeviceSighting{Backend: backend, LastSeen: now}
	}
	inventory.saveLocked(ctx)
}

// lost is every remembered device not in sensed, by key.
func (inventory *deviceInventory) lost(ctx context.Context, sensed map[string]string) []LostDevice {
	inventory.mu.Lock()
	defer inventory.mu.Unlock()
	inventory.loadLocked(ctx)
	return inventory.lostLocked(sensed)
}

func (inventory *deviceInventory) lostLocked(sensed map[string]string) []LostDevice {
	var lost []LostDevice
	for key, sighting := range inventory.seen {
		if _, present := sensed[key]; !present {
			lost = append(lost, LostDevice{Key: key, Backend: sighting.Backend, LastSeen: sighting.LastSeen})
		}
	}
	sort.Slice(lost, func(left, right int) bool { return lost[left].Key < lost[right].Key })
	return lost
}
