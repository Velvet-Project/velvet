package generatedassets

import (
	"context"
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

type memoryInventoryStore struct {
	devices map[string]storage.GPUDeviceSighting
	// loadFailures is how many reads fail before one works.
	loadFailures int
}

func (store *memoryInventoryStore) LoadGPUDeviceInventory(context.Context) (map[string]storage.GPUDeviceSighting, error) {
	if store.loadFailures > 0 {
		store.loadFailures--
		return nil, errors.New("database unavailable")
	}
	return maps.Clone(store.devices), nil
}

func (store *memoryInventoryStore) SaveGPUDeviceInventory(_ context.Context, devices map[string]storage.GPUDeviceSighting) error {
	store.devices = maps.Clone(devices)
	return nil
}

func TestTheInventoryReportsLostGPUsUntilTheyReturnOrAreReset(t *testing.T) {
	ctx := context.Background()
	store := &memoryInventoryStore{}
	first := time.Unix(1_000, 0).UTC()
	inventory := &deviceInventory{store: store}
	if lost := inventory.observe(ctx, map[string]string{"gpu-a": "vaapi", "gpu-b": "nvidia"}, first); len(lost) != 0 {
		t.Fatalf("lost on the first pass: %v", lost)
	}
	// A restart: a new inventory reads the store; gpu-b is missing.
	inventory = &deviceInventory{store: store}
	lost := inventory.observe(ctx, map[string]string{"gpu-a": "vaapi"}, first.Add(time.Hour))
	if len(lost) != 1 || lost[0].Key != "gpu-b" || lost[0].Backend != "nvidia" || !lost[0].LastSeen.Equal(first) {
		t.Fatalf("lost = %+v; want gpu-b last seen at the first pass", lost)
	}
	// It returns.
	if lost := inventory.observe(ctx, map[string]string{"gpu-a": "vaapi", "gpu-b": "nvidia"}, first.Add(2*time.Hour)); len(lost) != 0 {
		t.Fatalf("a returned GPU is still lost: %v", lost)
	}
	// An administrator's re-probe takes the current devices as the baseline.
	inventory.reset(ctx, map[string]string{"gpu-a": "vaapi"}, first.Add(3*time.Hour))
	if lost := inventory.lost(ctx, map[string]string{"gpu-a": "vaapi"}); len(lost) != 0 {
		t.Fatalf("lost after a reset: %v", lost)
	}
	if _, kept := store.devices["gpu-b"]; kept {
		t.Fatal("the reset did not reach the store")
	}
}

func TestAnInventoryWithoutAStoreStillReportsWithinTheRun(t *testing.T) {
	ctx := context.Background()
	inventory := &deviceInventory{}
	inventory.observe(ctx, map[string]string{"gpu-a": "vaapi"}, time.Unix(1, 0))
	if lost := inventory.lost(ctx, map[string]string{}); len(lost) != 1 {
		t.Fatalf("lost = %v; want gpu-a", lost)
	}
}

// A failed read never overwrites the stored GPUs: the next pass reads again.
func TestAFailedInventoryReadKeepsTheStoredGPUs(t *testing.T) {
	ctx := context.Background()
	first := time.Unix(1_000, 0).UTC()
	store := &memoryInventoryStore{devices: map[string]storage.GPUDeviceSighting{
		"gpu-b": {Backend: "nvidia", LastSeen: first}}, loadFailures: 1}
	inventory := &deviceInventory{store: store}
	inventory.observe(ctx, map[string]string{"gpu-a": "vaapi"}, first.Add(time.Hour))
	if _, kept := store.devices["gpu-b"]; !kept || len(store.devices) != 1 {
		t.Fatalf("a failed read overwrote the stored GPUs: %v", store.devices)
	}
	lost := inventory.observe(ctx, map[string]string{"gpu-a": "vaapi"}, first.Add(2*time.Hour))
	if len(lost) != 1 || lost[0].Key != "gpu-b" {
		t.Fatalf("lost after the read worked = %+v; want gpu-b", lost)
	}
	if _, saved := store.devices["gpu-a"]; !saved || len(store.devices) != 2 {
		t.Fatalf("stored = %v; want both GPUs", store.devices)
	}
}
