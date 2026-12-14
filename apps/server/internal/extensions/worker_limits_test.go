package extensions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	wazerosys "github.com/tetratelabs/wazero/experimental/sys"
)

func TestQuotaFSRefusesGrowthPastTheRemainingStorage(t *testing.T) {
	t.Parallel()
	if !rootedPlatformSupported {
		return
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "kept"), make([]byte, 40), 0o600); err != nil {
		t.Fatal(err)
	}
	filesystem, err := openQuotaFS(root, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer filesystem.Close()
	file, errno := filesystem.OpenFile("new", wazerosys.O_RDWR|wazerosys.O_CREAT, 0o600)
	if errno != 0 {
		t.Fatal(errno)
	}
	defer file.Close()
	if n, errno := file.Write(make([]byte, 50)); n != 50 || errno != 0 {
		t.Fatalf("write within the quota: %d %v", n, errno)
	}
	if _, errno := file.Write(make([]byte, 20)); errno != wazerosys.EIO {
		t.Fatalf("write past the quota: %v", errno)
	}
	if _, errno := file.Pwrite([]byte("x"), 1<<40); errno != wazerosys.EIO {
		t.Fatalf("sparse write past the quota: %v", errno)
	}
	if errno := file.Truncate(1 << 20); errno != wazerosys.EIO {
		t.Fatalf("truncate past the quota: %v", errno)
	}
	if errno := filesystem.Link("kept", "linked"); errno != wazerosys.EIO {
		t.Fatalf("link past the quota: %v", errno)
	}
	// Overwriting within the file's size costs nothing.
	if n, errno := file.Pwrite(make([]byte, 50), 0); n != 50 || errno != 0 {
		t.Fatalf("overwrite: %d %v", n, errno)
	}
	// Removing, truncating and replacing files gives their bytes back.
	if errno := filesystem.Unlink("kept"); errno != 0 {
		t.Fatal(errno)
	}
	if n, errno := file.Write(make([]byte, 40)); n != 40 || errno != 0 {
		t.Fatalf("write after unlink: %d %v", n, errno)
	}
	if errno := file.Truncate(10); errno != 0 {
		t.Fatal(errno)
	}
	replacement, errno := filesystem.OpenFile("replacement", wazerosys.O_RDWR|wazerosys.O_CREAT, 0o600)
	if errno != 0 {
		t.Fatal(errno)
	}
	defer replacement.Close()
	if n, errno := replacement.Write(make([]byte, 80)); n != 80 || errno != 0 {
		t.Fatalf("write after truncate: %d %v", n, errno)
	}
	if errno := filesystem.Rename("replacement", "new"); errno != 0 {
		t.Fatal(errno)
	}
	again, errno := filesystem.OpenFile("new", wazerosys.O_RDWR|wazerosys.O_TRUNC, 0o600)
	if errno != 0 {
		t.Fatal(errno)
	}
	defer again.Close()
	if n, errno := again.Write(make([]byte, 100)); n != 100 || errno != 0 {
		t.Fatalf("write after replace and truncate: %d %v", n, errno)
	}
}

func TestWorkerStopsARunawayWriteAtTheStorageLimit(t *testing.T) {
	if !rootedPlatformSupported {
		return
	}
	scratch := t.TempDir()
	workspace := filepath.Join(scratch, "workspace")
	if err := os.Mkdir(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	module := filepath.Join(scratch, "guest.wasm")
	if err := os.WriteFile(module, buildTestGuest(t, "fill-guest"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	request := bytes.NewBufferString(`{"version":"v1","requestId":"fill"}` + "\n")
	var stdout, stderr bytes.Buffer
	if err := RunWorker(ctx, module, workspace, sharedTestCompilationCache, 1<<20, request, &stdout, &stderr); err != nil {
		t.Fatalf("worker: %v: %s", err, &stderr)
	}
	var response struct {
		Payload struct {
			Written int
			Failed  bool
		}
	}
	if err := json.Unmarshal(stdout.Bytes(), &response); err != nil {
		t.Fatalf("response %s: %v", &stdout, err)
	}
	info, err := os.Stat(filepath.Join(workspace, "fill"))
	if err != nil || !response.Payload.Failed || response.Payload.Written > 1<<20 || info.Size() > 1<<20 {
		t.Fatalf("runaway write: %+v size=%v err=%v", response.Payload, info, err)
	}
}

func TestWorkerCPULimitKillsASpinningGuest(t *testing.T) {
	if !rootedPlatformSupported {
		return
	}
	scratch := t.TempDir()
	module := filepath.Join(scratch, "guest.wasm")
	if err := os.WriteFile(module, buildTestGuest(t, "spin-guest"), 0o600); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	limits := WorkerLimits{StorageBytes: 1 << 20, CPUSeconds: 1, AddressSpaceBytes: workerAddressSpaceBytes}
	arguments := append([]string{"extension-worker"}, limits.arguments()...)
	command := exec.CommandContext(ctx, executable, append(arguments, module, t.TempDir(), sharedTestCompilationCache)...)
	command.Stdin = bytes.NewBufferString(`{"version":"v1","requestId":"spin"}` + "\n")
	var stderr bytes.Buffer
	command.Stderr = &stderr
	started := time.Now()
	err = command.Run()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || ctx.Err() != nil || time.Since(started) > 30*time.Second ||
		!bytes.Contains(stderr.Bytes(), []byte("CPU time limit")) {
		t.Fatalf("spinning worker was not stopped by its CPU limit: %v after %s: %s", err, time.Since(started), &stderr)
	}
}

func TestWorkerSlotsBoundEveryPluginTogether(t *testing.T) {
	SetMaxWorkers(1)
	t.Cleanup(func() { SetMaxWorkers(0) })
	release, err := acquireWorker(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := acquireWorker(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("second worker started past the bound: %v", err)
	}
	release()
	again, err := acquireWorker(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	again()
}

func TestWorkerArgumentsRoundTrip(t *testing.T) {
	limits := WorkerLimits{StorageBytes: 5, CPUSeconds: 7, AddressSpaceBytes: 9}
	positional, parsed, err := parseWorkerArguments(append(limits.arguments(), "module", "workspace"))
	if err != nil || parsed != limits || len(positional) != 2 {
		t.Fatalf("parsed %v %+v %v", positional, parsed, err)
	}
	for _, bad := range []string{"--storage-bytes=0", "--cpu-seconds=x", "--unknown=1"} {
		if _, _, err := parseWorkerArguments([]string{bad, "module", "workspace"}); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
}

// Each worker process draws guest randomness from the host, so two workers
// never repeat the same bytes.
func TestWorkerProcessesGetDifferentRandomBytes(t *testing.T) {
	if !rootedPlatformSupported {
		return
	}
	module := filepath.Join(t.TempDir(), "guest.wasm")
	if err := os.WriteFile(module, buildTestGuest(t, "random-guest"), 0o600); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	draws := map[string]bool{}
	for range 2 {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		command := exec.CommandContext(ctx, executable, "extension-worker", module, t.TempDir(), sharedTestCompilationCache)
		command.Stdin = bytes.NewBufferString(`{"version":"v1","requestId":"random"}` + "\n")
		output, err := command.Output()
		cancel()
		var response struct{ Payload struct{ Random string } }
		if err != nil || json.Unmarshal(output, &response) != nil || len(response.Payload.Random) != 64 {
			t.Fatalf("random guest: %s %v", output, err)
		}
		draws[response.Payload.Random] = true
	}
	if len(draws) != 2 {
		t.Fatalf("two workers drew the same random bytes: %v", draws)
	}
}

func TestReadOnlyWorkerCannotTruncateLiveData(t *testing.T) {
	if !rootedPlatformSupported {
		t.Skip("requires a confined filesystem")
	}
	workspace := t.TempDir()
	path := filepath.Join(workspace, "fill")
	if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	module := filepath.Join(t.TempDir(), "guest.wasm")
	if err := os.WriteFile(module, buildTestGuest(t, "fill-guest"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	response, err := runExtensionModule(ctx, module, workspace, sharedTestCompilationCache,
		Limits{MaxStorageBytes: 1 << 20, MaxResponseBytes: 1 << 20, TimeoutSeconds: 30},
		Request{Version: ContractVersion, RequestID: "fill"}, true)
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Written int
		Failed  bool
	}
	if !response.OK || json.Unmarshal(response.Payload, &result) != nil || !result.Failed || result.Written != 0 {
		t.Fatalf("expected a refused write, got %+v", response)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "original" {
		t.Fatalf("live file changed: %q %v", data, err)
	}
}
