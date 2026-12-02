package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

const gpuDeviceInventorySetting = "gpu-device-inventory.v1"

// GPUDeviceSighting is a GPU the server has sensed: its backend and when last.
type GPUDeviceSighting struct {
	Backend  string    `json:"backend"`
	LastSeen time.Time `json:"lastSeen"`
}

// LoadGPUDeviceInventory returns every GPU the server has sensed, by device key.
func (database *Database) LoadGPUDeviceInventory(ctx context.Context) (map[string]GPUDeviceSighting, error) {
	raw, found, err := database.ServerSetting(ctx, gpuDeviceInventorySetting)
	if err != nil || !found {
		return nil, err
	}
	var devices map[string]GPUDeviceSighting
	if err := json.Unmarshal([]byte(raw), &devices); err != nil {
		return nil, fmt.Errorf("decode GPU device inventory: %w", err)
	}
	return devices, nil
}

// SaveGPUDeviceInventory replaces the GPU device inventory.
func (database *Database) SaveGPUDeviceInventory(ctx context.Context, devices map[string]GPUDeviceSighting) error {
	raw, err := json.Marshal(devices)
	if err != nil {
		return err
	}
	_, err = database.sql.ExecContext(ctx, database.bind(`INSERT INTO server_settings (key,value,updated_at)
		VALUES (?,?,?) ON CONFLICT (key) DO UPDATE SET value=excluded.value,updated_at=excluded.updated_at`),
		gpuDeviceInventorySetting, string(raw), formatTime(time.Now()))
	return err
}
