package extensions

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func runCachedWorker(t *testing.T, module, cache string) string {
	t.Helper()
	var stdout, stderr bytes.Buffer
	request := strings.NewReader(`{"version":"v1","requestId":"cache-1","kind":"resource","name":"unknown"}` + "\n")
	if err := RunWorker(context.Background(), module, t.TempDir(), cache, 0, request, &stdout, &stderr); err != nil {
		t.Fatalf("run worker: %v: %s", err, stderr.String())
	}
	return stdout.String()
}

func TestWorkersShareCompiledModulesThroughTheCompilationCache(t *testing.T) {
	t.Parallel()
	module := filepath.Join(t.TempDir(), "user-data.wasm")
	if err := os.WriteFile(module, buildExampleWASM(t, "user-data"), 0o600); err != nil {
		t.Fatal(err)
	}
	cache := filepath.Join(t.TempDir(), "compilation-cache")
	first := runCachedWorker(t, module, cache)
	entries := 0
	if err := filepath.WalkDir(cache, func(_ string, entry os.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			entries++
		}
		return err
	}); err != nil || entries == 0 {
		t.Fatalf("the first worker left no compiled module in the cache: %d entries, %v", entries, err)
	}
	if second := runCachedWorker(t, module, cache); second != first || first == "" {
		t.Fatalf("a cached module answered differently: %q then %q", first, second)
	}

	// A cache that cannot be opened only costs the compile.
	blocked := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if unusable := runCachedWorker(t, module, filepath.Join(blocked, "cache")); unusable != first {
		t.Fatalf("an unusable cache changed the answer: %q", unusable)
	}
}

func TestWorkerCommandAcceptsAnOptionalCompilationCache(t *testing.T) {
	t.Parallel()
	for _, arguments := range [][]string{nil, {"module"}, {"module", "workspace", "cache", "extra"}} {
		if err := RunWorkerCommand(context.Background(), arguments, nil, nil, nil); err == nil ||
			!strings.Contains(err.Error(), "usage") {
			t.Fatalf("worker accepted %d arguments: %v", len(arguments), err)
		}
	}
}
