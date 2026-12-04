package storage_test

import (
	"context"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"
)

func TestGPUDeviceInventoryRoundTrips(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := storage.Open(ctx, storagetest.Config(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if devices, err := database.LoadGPUDeviceInventory(ctx); err != nil || len(devices) != 0 {
		t.Fatalf("empty inventory = %v, %v", devices, err)
	}
	seen := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	want := map[string]storage.GPUDeviceSighting{"pci:0000:00:02.0/8086:a780": {Backend: "vaapi", LastSeen: seen}}
	if err := database.SaveGPUDeviceInventory(ctx, want); err != nil {
		t.Fatal(err)
	}
	got, err := database.LoadGPUDeviceInventory(ctx)
	if err != nil || len(got) != 1 || got["pci:0000:00:02.0/8086:a780"].Backend != "vaapi" ||
		!got["pci:0000:00:02.0/8086:a780"].LastSeen.Equal(seen) {
		t.Fatalf("inventory = %v, %v", got, err)
	}
}
