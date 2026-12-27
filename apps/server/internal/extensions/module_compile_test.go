package extensions

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const compiledPlugin = "org.example.compiled"

// compilePlugin is a version of the example plugin: a custom section gives each its own digest.
func compilePlugin(t *testing.T, version string) (Manifest, []byte, string) {
	t.Helper()
	wasm := append(bytes.Clone(testWASM(t)), 0, byte(len(version)+2), byte(len(version)))
	wasm = append(append(wasm, version...), 0)
	sum := sha256.Sum256(wasm)
	manifest := testManifest()
	manifest.ID, manifest.Version = compiledPlugin, version
	return manifest, wasm, hex.EncodeToString(sum[:])
}

// startedServer has the plugin enabled and has compiled nothing yet, as after a server start.
func startedServer(t *testing.T, compile func(ctx context.Context, module, cache string, limits Limits) error) *Registry {
	t.Helper()
	root := t.TempDir()
	before, err := NewRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	manifest, wasm, digest := compilePlugin(t, "1.0.0")
	if _, err := before.Install(t.Context(), uploadOrigin, manifest, wasm, digest); err != nil {
		t.Fatal(err)
	}
	if _, err := before.Approve(t.Context(), manifest.ID, digest, manifest.Permissions); err != nil {
		t.Fatal(err)
	}
	_ = before.Close()
	registry, err := NewRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	registry.compiler.compile = compile
	t.Cleanup(func() { _ = registry.Close() })
	return registry
}

func callCompiled(ctx context.Context, registry *Registry) error {
	credential, err := registry.runtimeCredential(ctx, compiledPlugin)
	if err != nil {
		return err
	}
	response, err := NewRunner(registry).Invoke(ctx, compiledPlugin, credential, PermissionUserData, Request{Version: ContractVersion,
		RequestID: "compiled-1", Kind: "task", Name: "rebuild", Payload: json.RawMessage(`{}`)})
	if err == nil && !response.OK {
		err = errors.New(response.Error)
	}
	return err
}

// heldCompile compiles for real once it is let go. begun receives the context of each compile.
func heldCompile(count *atomic.Int32) (begun chan context.Context, letGo chan struct{}, compile func(context.Context, string, string, Limits) error) {
	begun, letGo = make(chan context.Context, 8), make(chan struct{})
	return begun, letGo, func(ctx context.Context, module, cache string, limits Limits) error {
		count.Add(1)
		begun <- ctx
		select {
		case <-letGo:
			return compileModule(ctx, module, cache, limits)
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func inBackground(call func() error) chan error {
	done := make(chan error, 1)
	go func() { done <- call() }()
	return done
}

func TestCompileOnlyNeverRunsThePlugin(t *testing.T) {
	directory := t.TempDir()
	module, cache := filepath.Join(directory, "plugin.wasm"), filepath.Join(directory, "cache")
	if err := os.WriteFile(module, testWASM(t), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	request := strings.NewReader(`{"version":"v1","requestId":"compile-1","kind":"task","name":"rebuild"}` + "\n")
	if err := RunWorkerCommand(t.Context(), []string{module, compileOnly, cache}, request, &stdout, &stderr); err != nil {
		t.Fatal(err, stderr.String())
	}
	kept, _ := filepath.Glob(filepath.Join(cache, "*", "*"))
	if stdout.Len() != 0 || request.Len() == 0 || len(kept) != 1 {
		t.Fatalf("answered %q, read the request: %t, kept %v", stdout.String(), request.Len() == 0, kept)
	}
}

// The fault: a compile longer than the time any caller has never ended.
func TestACompileOutlivesTheCallersThatWaitForIt(t *testing.T) {
	var count atomic.Int32
	begun, letGo, compile := heldCompile(&count)
	registry := startedServer(t, compile)
	for range 3 {
		ctx, runsOut := context.WithCancel(t.Context())
		call := inBackground(func() error { return callCompiled(ctx, registry) })
		if count.Load() == 0 {
			<-begun
		}
		runsOut()
		if err := <-call; !errors.Is(err, context.Canceled) {
			t.Fatal("a caller whose time is over:", err)
		}
	}
	close(letGo)
	if err := callCompiled(t.Context(), registry); err != nil {
		t.Fatal("once it is compiled:", err)
	}
	if count.Load() != 1 {
		t.Fatal(count.Load(), "compiles")
	}
}

func TestCallersShareOneCompile(t *testing.T) {
	var count atomic.Int32
	begun, letGo, compile := heldCompile(&count)
	registry := startedServer(t, compile)
	calls := []chan error{}
	manifest, _, digest := compilePlugin(t, "1.0.0")
	module := filepath.Join(registry.extensionRoot(compiledPlugin), "package", digest, manifest.Executable)
	for range 5 {
		calls = append(calls, inBackground(func() error {
			return registry.compiler.wait(t.Context(), manifest, module, registry.compilationCacheDir())
		}))
	}
	<-begun
	close(letGo)
	for _, call := range calls {
		if err := <-call; err != nil {
			t.Fatal(err)
		}
	}
	if err := callCompiled(t.Context(), registry); err != nil || count.Load() != 1 {
		t.Fatal(err, count.Load(), "compiles")
	}
}

func TestAStoppingServerEndsACompile(t *testing.T) {
	var count atomic.Int32
	begun, _, compile := heldCompile(&count)
	registry := startedServer(t, compile)
	call := inBackground(func() error { return callCompiled(t.Context(), registry) })
	ctx := <-begun
	if err := registry.Close(); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatal("the compile goes on:", ctx.Err())
	}
	if err := <-call; err == nil {
		t.Fatal("the caller got an answer")
	}
	if err := callCompiled(t.Context(), registry); !errors.Is(err, errCompilerClosed) || count.Load() != 1 {
		t.Fatal("after it:", err, count.Load(), "compiles")
	}
}

func TestAnUpdateDuringACompileKeepsTheNewVersion(t *testing.T) {
	var count atomic.Int32
	begun, letGo, held := heldCompile(&count)
	registry := startedServer(t, nil)
	_, _, old := compilePlugin(t, "1.0.0")
	registry.compiler.compile = func(ctx context.Context, module, cache string, limits Limits) error {
		if strings.Contains(module, old) {
			return held(ctx, module, cache, limits)
		}
		return compileModule(ctx, module, cache, limits)
	}
	call := inBackground(func() error { return callCompiled(t.Context(), registry) })
	ctx := <-begun
	manifest, wasm, digest := compilePlugin(t, "1.1.0")
	if _, err := registry.ApplyUpdate(t.Context(), uploadOrigin, manifest, wasm, digest, manifest.Permissions); err != nil {
		t.Fatal("the update waits for the old version:", err)
	}
	if err := callCompiled(t.Context(), registry); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatal("the old version is still being compiled")
	}
	if err := <-call; err == nil {
		t.Fatal("the old version answered")
	}
	close(letGo)
	items, err := registry.List(t.Context())
	if err != nil || len(items) != 1 || items[0].Digest != digest || items[0].State != StateEnabled || len(registry.compiler.modules) != 1 {
		t.Fatalf("%+v %v, %d modules known", items, err, len(registry.compiler.modules))
	}
}

func TestDisablingAndRemovingDuringACompile(t *testing.T) {
	var count atomic.Int32
	begun, letGo, compile := heldCompile(&count)
	registry := startedServer(t, compile)
	call := inBackground(func() error { return callCompiled(t.Context(), registry) })
	<-begun
	// Neither waits for the compile.
	if _, err := registry.Disable(t.Context(), compiledPlugin); err != nil {
		t.Fatal(err)
	}
	if err := registry.Uninstall(t.Context(), compiledPlugin, true); err != nil {
		t.Fatal(err)
	}
	close(letGo)
	if err := <-call; err == nil {
		t.Fatal("a removed plugin answered")
	}
	if items, err := registry.List(t.Context()); err != nil || len(items) != 0 {
		t.Fatal("it is back:", items, err)
	}
	if left, _ := filepath.Glob(filepath.Join(registry.extensionRoot(compiledPlugin), "package", "*")); len(left) != 0 {
		t.Fatal("its package is back:", left)
	}
}

func TestAFailedCompileIsTriedAgainAfterAPause(t *testing.T) {
	var log bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	now, count, broken := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC), 0, true
	registry := startedServer(t, func(ctx context.Context, module, cache string, limits Limits) error {
		count++
		if broken {
			return errors.New("no space left on device")
		}
		return compileModule(ctx, module, cache, limits)
	})
	registry.compiler.now = func() time.Time { return now }
	expect := func(want int, works bool) {
		t.Helper()
		err := callCompiled(t.Context(), registry)
		if count != want || (err == nil) != works || !works && !strings.Contains(err.Error(), "no space left") {
			t.Fatalf("%d compiles, want %d; %v", count, want, err)
		}
	}
	tries := 0
	for _, pause := range []time.Duration{30, 60, 120, 240, 480, 900, 900} {
		tries++
		expect(tries, false)
		now = now.Add(pause*time.Second - time.Nanosecond)
		expect(tries, false) // Not in every request.
		now = now.Add(time.Nanosecond)
	}
	if lines := strings.Count(log.String(), "plugin could not be compiled"); lines != tries || !strings.Contains(log.String(), compiledPlugin) {
		t.Fatalf("%d lines for %d failures: %s", lines, tries, log.String())
	}
	broken = false
	expect(tries+1, true)
	now = now.Add(24 * time.Hour)
	expect(tries+1, true)
}
