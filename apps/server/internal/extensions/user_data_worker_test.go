package extensions

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestBurstWorkerReopensMountAndIsolatesActors(t *testing.T) {
	var w burstWorker
	t.Cleanup(w.close)
	module := filepath.Join(t.TempDir(), "guest.wasm")
	if err := os.WriteFile(module, buildTestGuest(t, "counter-guest"), 0600); err != nil {
		t.Fatal(err)
	}
	limits := Limits{MaxStorageBytes: 1 << 20, MaxResponseBytes: 1 << 20, TimeoutSeconds: 30}
	call := func(actor, dir, op string, ro bool) *os.Process {
		t.Helper()
		req := Request{Kind: "resource", Version: ContractVersion, RequestID: "test-" + op, Actor: &Actor{ID: actor}, Payload: json.RawMessage(`{"operation":"` + op + `"}`)}
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		result, err := w.run(ctx, module, dir, sharedTestCompilationCache, limits, req, ro)
		if err != nil || !result.OK {
			t.Fatalf("invoke %s: %+v %v", op, result, err)
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.cmd.Process
	}
	first, second := t.TempDir(), t.TempDir()
	initial := call("a", first, "bump", false)
	if call("a", second, "bump", true) != initial {
		t.Fatal("restarted within a burst")
	}
	if _, err := os.Stat(filepath.Join(second, "counter")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read-only call wrote: %v", err)
	}
	if call("a", second, "bump", false) != initial {
		t.Fatal("worker not reused")
	}
	for _, dir := range []string{first, second} {
		if data, err := os.ReadFile(filepath.Join(dir, "counter")); err != nil || string(data) != "1" {
			t.Fatalf("unexpected counter %q %v", data, err)
		}
	}
	if call("b", second, "read", true) == initial {
		t.Fatal("worker reused across actors")
	}
	w.close()
	if w.cmd != nil {
		t.Fatal("worker survived shutdown")
	}
}

func TestBurstDeadlineStopsWorker(t *testing.T) {
	var w burstWorker
	t.Cleanup(w.close)
	module := filepath.Join(t.TempDir(), "guest.wasm")
	if err := os.WriteFile(module, buildTestGuest(t, "spin-guest"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
	defer cancel()
	_, err := w.run(ctx, module, t.TempDir(), sharedTestCompilationCache, Limits{MaxStorageBytes: 1 << 20, MaxResponseBytes: 1 << 20, TimeoutSeconds: 30}, Request{Version: ContractVersion, RequestID: "spin", Actor: &Actor{ID: "a"}}, true)
	if !errors.Is(err, context.DeadlineExceeded) || w.cmd != nil {
		t.Fatalf("expected cancellation and disposal: %v", err)
	}
}

func TestBurstSystemTasksAndMigrationsDisposeWorker(t *testing.T) {
	var w burstWorker
	t.Cleanup(w.close)
	dir := t.TempDir()
	module := filepath.Join(t.TempDir(), "guest.wasm")
	if err := os.WriteFile(module, buildTestGuest(t, "counter-guest"), 0600); err != nil {
		t.Fatal(err)
	}
	limits := Limits{MaxStorageBytes: 1 << 20, MaxResponseBytes: 1 << 20, TimeoutSeconds: 30}
	actor := &Actor{ID: "a", Role: "system"}
	for _, kind := range []string{"task", "task", "migration"} {
		if kind == "migration" {
			actor = nil
		}
		req := Request{Kind: kind, Version: ContractVersion, RequestID: "one-shot", Actor: actor, Payload: json.RawMessage(`{"operation":"bump"}`)}
		result, err := w.run(t.Context(), module, dir, sharedTestCompilationCache, limits, req, false)
		if err != nil || !result.OK {
			t.Fatal("invoke", kind, err)
		}
		if w.cmd != nil || w.idle != nil || w.count != 0 {
			t.Fatal("retained worker after", kind)
		}
	}
}
