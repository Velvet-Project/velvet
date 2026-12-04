package remotetranscode

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/hwgraph"
)

func TestWorkerProberWithoutGPUDevicesBecomesReady(t *testing.T) {
	// A software-only allowlist hides every sensed GPU, so no host runs a hardware probe.
	prober := newTestWorkerProber(t, []hwgraph.DeviceSelector{{Backend: hwgraph.Software}})

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	prober.Warm(ctx)

	if !prober.Ready() {
		t.Fatal("worker prober did not become ready")
	}
	if devices := prober.Devices(); len(devices) != 0 {
		t.Fatalf("expected no devices, got %+v", devices)
	}
}

func TestWorkerProberHardwareLabReportsItsBackend(t *testing.T) {
	backend := strings.TrimSpace(os.Getenv("VELVET_HARDWARE_BACKEND"))
	if backend == "" {
		t.Skip("VELVET_HARDWARE_BACKEND is not set")
	}
	prober := newTestWorkerProber(t, nil)

	// Real probes encode HEVC clips in software and check real time; only the test deadline bounds them.
	ctx := t.Context()
	prober.Warm(ctx)

	if !prober.Ready() {
		t.Fatal("worker prober did not become ready")
	}
	devices := prober.Devices()
	if !slices.ContainsFunc(devices, func(device DeviceCapability) bool {
		return device.Backend == backend && device.H264.State == hwgraph.ProbeProven
	}) {
		t.Fatalf("expected a proven %s device, got %+v", backend, devices)
	}
}

// newTestWorkerProber builds a WorkerProber on the host's FFmpeg and closes it with the test.
func newTestWorkerProber(t *testing.T, hardwareDevices []hwgraph.DeviceSelector) *WorkerProber {
	t.Helper()
	ffmpeg := os.Getenv("VELVET_FFMPEG_PATH")
	if ffmpeg == "" {
		ffmpeg = "ffmpeg"
	}
	ffprobe := os.Getenv("VELVET_FFPROBE_PATH")
	if ffprobe == "" {
		ffprobe = "ffprobe"
	}
	prober, err := NewWorkerProber(ffmpeg, ffprobe, t.TempDir(), hardwareDevices)
	if err != nil {
		t.Fatalf("NewWorkerProber: %v", err)
	}
	t.Cleanup(func() {
		if err := prober.Close(); err != nil {
			t.Errorf("prober.Close: %v", err)
		}
	})
	return prober
}

func TestPrepareScratchDirSweepsStaleJobsAndRefusesRoot(t *testing.T) {
	if _, _, err := prepareScratchDir(""); err == nil {
		t.Fatal("empty scratch dir was accepted")
	}
	if _, _, err := prepareScratchDir("/"); err == nil {
		t.Fatal("root scratch dir was accepted")
	}

	scratch := t.TempDir()
	staleJob := filepath.Join(scratch, "jobs", "stale-job-1")
	if err := os.MkdirAll(staleJob, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staleJob, "segment-000000.m4s"), []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}

	jobsDir, swept, err := prepareScratchDir(scratch)
	if err != nil {
		t.Fatalf("prepareScratchDir: %v", err)
	}
	if swept != 1 {
		t.Fatalf("swept = %d, want 1", swept)
	}
	entries, err := os.ReadDir(jobsDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("stale entries remain in jobsDir: %v", entries)
	}
}
