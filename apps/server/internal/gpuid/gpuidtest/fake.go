// Package gpuidtest builds fake sysfs and procfs trees for gpuid tests.
package gpuidtest

import (
	"os"
	"path/filepath"
	"testing"
)

// DRM adds render node node backed by the PCI device at address.
func DRM(t testing.TB, root, node, address, vendor, device string) {
	t.Helper()
	dir := filepath.Join(root, "sys/devices/pci0000:00", address)
	write(t, filepath.Join(dir, "vendor"), vendor+"\n")
	write(t, filepath.Join(dir, "device"), device+"\n")
	class := filepath.Join(root, "sys/class/drm", node)
	if err := os.MkdirAll(class, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dir, filepath.Join(class, "device")); err != nil {
		t.Fatal(err)
	}
}

// NVIDIA adds the driver's information file for one GPU.
func NVIDIA(t testing.TB, root, address, minor, uuid string) {
	t.Helper()
	write(t, filepath.Join(root, "proc/driver/nvidia/gpus", address, "information"),
		"Model: \t\t Test GPU\nDevice Minor: \t "+minor+"\nGPU UUID: \t "+uuid+"\n")
}

func write(t testing.TB, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}
