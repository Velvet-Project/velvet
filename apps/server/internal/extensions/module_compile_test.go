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
	"runtime"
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
			return registry.compiler.wait(t.Context(), manifest, module, registry.compilationCacheDir(), func() bool { return true })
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

// A call that read the old version before the update must neither compile it nor end the new version's compile.
func TestALateCallToAnOldVersionLeavesTheNewCompileAlone(t *testing.T) {
	var count atomic.Int32
	begun, letGo, compile := heldCompile(&count)
	registry := startedServer(t, compile)
	old, err := registry.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	manifest, wasm, digest := compilePlugin(t, "1.1.0")
	if _, err := registry.ApplyUpdate(t.Context(), uploadOrigin, manifest, wasm, digest, manifest.Permissions); err != nil {
		t.Fatal(err)
	}
	call := inBackground(func() error { return callCompiled(t.Context(), registry) })
	ctx := <-begun
	module := filepath.Join(registry.extensionRoot(compiledPlugin), "package", old[0].Digest, manifest.Executable)
	if err := registry.compiler.wait(t.Context(), old[0].Manifest, module, registry.compilationCacheDir(), func() bool {
		return registry.sharedRunner().invocationCurrent(t.Context(), old[0], StateEnabled)
	}); !errors.Is(err, ErrInvalid) {
		t.Fatal("the late call:", err)
	}
	if ctx.Err() != nil {
		t.Fatal("it ended the new version's compile")
	}
	close(letGo)
	if err := <-call; err != nil || count.Load() != 1 {
		t.Fatal(err, count.Load(), "compiles")
	}
}

// The compile gets its own CPU time: with a call's, a slow server ended it long before its two minutes.
func TestOnlyTheTwoMinutesEndACompile(t *testing.T) {
	limits := Limits{TimeoutSeconds: 5, MaxStorageBytes: 7 << 20}
	call, _, _ := parseLimits(t, workerLimitsFor(limits))
	compile, cpu, others := parseLimits(t, compileLimitsFor(limits))
	if most := uint64(compileLimit.Seconds()) * uint64(runtime.NumCPU()); cpu <= most {
		t.Fatalf("%d CPU seconds, but %d CPUs can use %d in %s", cpu, runtime.NumCPU(), most, compileLimit)
	}
	if call.CPUSeconds = cpu; compile != call || !others {
		t.Fatalf("the other limits differ: %+v, a call has %+v", compile, call)
	}
}

// parseLimits reads limits back from the arguments a worker gets.
func parseLimits(t *testing.T, limits WorkerLimits) (parsed WorkerLimits, cpu uint64, others bool) {
	t.Helper()
	_, parsed, err := parseWorkerArguments(limits.arguments())
	if err != nil {
		t.Fatal(err)
	}
	return parsed, parsed.CPUSeconds, parsed.StorageBytes > 0 && parsed.AddressSpaceBytes > 0
}

// Whether it runs or waits for its turn, a compile ends with the plugin and with the server.
func TestACompileEndsWithItsPlugin(t *testing.T) {
	for what, end := range map[string]func(*Registry) error{
		"disabled": func(registry *Registry) error { _, err := registry.Disable(t.Context(), compiledPlugin); return err },
		"removed":  func(registry *Registry) error { return registry.Uninstall(t.Context(), compiledPlugin, true) },
		"stopped":  (*Registry).Close,
	} {
		for _, waiting := range []bool{false, true} {
			var count atomic.Int32
			begun, letGo, compile := heldCompile(&count)
			registry := startedServer(t, compile)
			before := int32(1)
			if waiting {
				inBackground(func() error { return compileOther(t.Context(), registry, "org.example.first") })
				<-begun
			}
			call := inBackground(func() error { return callCompiled(t.Context(), registry) })
			var running context.Context
			if waiting {
				waitRecoveryCondition(t, func() bool {
					registry.compiler.mu.Lock()
					defer registry.compiler.mu.Unlock()
					return len(registry.compiler.waiting) == 1
				})
			} else {
				running = <-begun
			}
			if err := end(registry); err != nil { // It does not wait for the compile.
				t.Fatal(what, err)
			}
			if err := <-call; err == nil {
				t.Fatal(what, "plugin answered")
			}
			if running != nil && !errors.Is(running.Err(), context.Canceled) {
				t.Fatal(what, "and the compile goes on")
			}
			close(letGo)
			_ = registry.Close()
			if count.Load() != before {
				t.Fatal(what, count.Load(), "compiles")
			}
			items, err := registry.List(t.Context())
			if left, _ := filepath.Glob(filepath.Join(registry.extensionRoot(compiledPlugin), "package", "*")); err != nil || what == "removed" && len(items)+len(left) != 0 {
				t.Fatal("it is back:", items, left, err)
			}
		}
	}
}

// compileOther has a module of another plugin compiled.
func compileOther(ctx context.Context, registry *Registry, id string) error {
	return registry.compiler.wait(ctx, Manifest{ID: id}, filepath.Join("other", id), registry.compilationCacheDir(), func() bool { return true })
}

// limitedFrom says whether a compile has its whole two minutes left, counted from a moment before it began.
func limitedFrom(t *testing.T, compile context.Context, moment time.Time) {
	t.Helper()
	if deadline, ok := compile.Deadline(); !ok || deadline.Before(moment.Add(compileLimit)) {
		t.Fatal("waiting was taken from its two minutes:", moment.Add(compileLimit).Sub(deadline))
	}
}

func TestAFullPoolIsNoFailedCompile(t *testing.T) {
	SetMaxWorkers(1)
	t.Cleanup(func() { SetMaxWorkers(0) })
	release, err := acquireWorker(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var count atomic.Int32
	begun, letGo, compile := heldCompile(&count)
	registry := startedServer(t, compile)
	for range 3 {
		ctx, runsOut := context.WithCancel(t.Context())
		call := inBackground(func() error { return callCompiled(ctx, registry) })
		runsOut()
		if err := <-call; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	}
	call := inBackground(func() error { return callCompiled(t.Context(), registry) })
	waitRecoveryCondition(t, func() bool {
		registry.compiler.mu.Lock()
		defer registry.compiler.mu.Unlock()
		return registry.compiler.current != nil
	})
	if count.Load() != 0 {
		t.Fatal("it compiles without a place")
	}
	free := time.Now()
	release()
	limitedFrom(t, <-begun, free)
	close(letGo)
	if err := <-call; err != nil || count.Load() != 1 {
		t.Fatal(err, count.Load(), "compiles")
	}
}

func TestReadyPluginsAnswerWhileOthersCompile(t *testing.T) {
	SetMaxWorkers(2)
	t.Cleanup(func() { SetMaxWorkers(0) })
	var count atomic.Int32
	begun, letGo, held := heldCompile(&count)
	registry := startedServer(t, func(ctx context.Context, module, cache string, limits Limits) error {
		if strings.Contains(module, compiledPlugin) {
			return compileModule(ctx, module, cache, limits)
		}
		return held(ctx, module, cache, limits)
	})
	if err := callCompiled(t.Context(), registry); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"org.example.a", "org.example.b", "org.example.c"} {
		inBackground(func() error { return compileOther(t.Context(), registry, id) })
	}
	<-begun
	waitRecoveryCondition(t, func() bool {
		registry.compiler.mu.Lock()
		defer registry.compiler.mu.Unlock()
		return len(registry.compiler.waiting) == 2
	})
	if err := callCompiled(t.Context(), registry); err != nil || count.Load() != 1 {
		t.Fatal("a ready plugin:", err, count.Load(), "compiles at once")
	}
	close(letGo)
}

// One turn after the other, User Data first. A plugin that never gets done gives its turn up.
func TestCompilesTakeTurns(t *testing.T) {
	type turn struct {
		module string
		ctx    context.Context
	}
	begun, result := make(chan turn), make(chan error)
	now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	compiler := &moduleCompiler{now: func() time.Time { return now }, compile: func(ctx context.Context, module, _ string, _ Limits) error {
		begun <- turn{module, ctx}
		return <-result
	}}
	ask := func(id string) *moduleCompile {
		asked, err := compiler.request(Manifest{ID: id}, id, "cache", false, func() bool { return true })
		if err != nil {
			t.Fatal(err)
		}
		return asked
	}
	endless := ask("endless")
	first := <-begun
	for _, id := range []string{"b", "c", UserDataPluginID} {
		ask(id)
	}
	moment := time.Now()
	result <- context.DeadlineExceeded // Its two minutes are over.
	<-endless.done
	for index, want := range []string{UserDataPluginID, "b", "c"} {
		next := <-begun // One at a time: the compile before it had to end.
		if first.module != "endless" || next.module != want {
			t.Fatalf("turn %d after %s went to %s, want %s", index, first.module, next.module, want)
		}
		limitedFrom(t, next.ctx, moment)
		if again := ask("endless"); again != endless {
			t.Fatal("tried again during its pause")
		}
		if index == 1 {
			now = now.Add(compileFirstPause)
			if again := ask("endless"); again == endless {
				t.Fatal("not tried again after its pause")
			} else {
				endless = again
			}
		}
		moment = time.Now()
		result <- nil
	}
	if last := <-begun; last.module != "endless" {
		t.Fatal(last.module)
	}
	result <- nil
	compiler.close()
}

func TestApprovingOrEnablingForgetsAFailure(t *testing.T) {
	count, broken := 0, true
	registry := startedServer(t, func(ctx context.Context, module, cache string, limits Limits) error {
		count++
		if broken {
			return errors.New("no space left on device")
		}
		return compileModule(ctx, module, cache, limits)
	})
	registry.compiler.now = func() time.Time { return time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC) } // No pause ends.
	manifest, _, digest := compilePlugin(t, "1.0.0")
	fails := func(want int) {
		t.Helper()
		if err := callCompiled(t.Context(), registry); err == nil || count != want {
			t.Fatalf("%d compiles, want %d; %v", count, want, err)
		}
	}
	fails(1)
	fails(1)
	if _, err := registry.Enable(t.Context(), compiledPlugin); err != nil {
		t.Fatal(err)
	}
	fails(2)
	broken = false
	fails(2)
	if _, err := registry.Approve(t.Context(), compiledPlugin, digest, manifest.Permissions); err != nil {
		t.Fatal(err)
	}
	if err := callCompiled(t.Context(), registry); err != nil || count != 3 {
		t.Fatal(err, count, "compiles")
	}
}

// A first approval that runs out of time disables the plugin, but not the compile that the next one needs.
func TestAnApprovalThatRanOutOfTimeWorksOnceItIsCompiled(t *testing.T) {
	var count atomic.Int32
	begun, letGo, compile := heldCompile(&count)
	registry, err := NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = registry.Close() })
	registry.compiler.compile = compile
	manifest, wasm, digest := compilePlugin(t, "1.0.0")
	manifest.Migrations = []Migration{{ID: "20261227000000_setup", Task: "rebuild"}}
	if _, err := registry.Install(t.Context(), uploadOrigin, manifest, wasm, digest); err != nil {
		t.Fatal(err)
	}
	approve := func(ctx context.Context) error {
		_, err := registry.Approve(ctx, manifest.ID, digest, manifest.Permissions)
		return err
	}
	ctx, runsOut := context.WithCancel(t.Context())
	first := inBackground(func() error { return approve(ctx) })
	running := <-begun
	runsOut()
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if items, err := registry.List(t.Context()); err != nil || items[0].State != StateDisabled || running.Err() != nil {
		t.Fatal(items, err, "compile:", running.Err())
	}
	close(letGo)
	if err := approve(t.Context()); err != nil || count.Load() != 1 {
		t.Fatal(err, count.Load(), "compiles")
	}
}

// The same for an update whose new version brings a setup step.
func TestAnUpdateThatRanOutOfTimeCanBeRetriedOnceItIsCompiled(t *testing.T) {
	var count atomic.Int32
	begun, letGo, compile := heldCompile(&count)
	registry := startedServer(t, compile)
	manifest, wasm, digest := compilePlugin(t, "1.1.0")
	manifest.Migrations = []Migration{{ID: "20261227000000_setup", Task: "rebuild"}}
	ctx, runsOut := context.WithCancel(t.Context())
	update := inBackground(func() error {
		_, err := registry.ApplyUpdate(ctx, uploadOrigin, manifest, wasm, digest, manifest.Permissions)
		return err
	})
	running := <-begun
	runsOut()
	if err := <-update; !errors.Is(err, ErrUpdateFailed) {
		t.Fatal(err)
	}
	if items, err := registry.List(t.Context()); err != nil || !failedAtInstalledVersion(items[0]) || running.Err() != nil {
		t.Fatal(items, err, "compile:", running.Err())
	}
	close(letGo)
	item, err := registry.RetryUpdate(t.Context(), compiledPlugin, digest, manifest.Permissions)
	if err != nil || item.State != StateEnabled || item.Digest != digest || count.Load() != 1 {
		t.Fatalf("%v %v, %d compiles", item.State, err, count.Load())
	}
	if err := callCompiled(t.Context(), registry); err != nil {
		t.Fatal(err)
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
	for _, pause := range []time.Duration{30, 60, 120, 240, 300, 300} {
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

// The order TestAFullPoolIsNoFailedCompile met by chance: ctx ends before the plugin is looked up, and not while its
// compile is waited for.
func TestACanceledCallIsNotInvalid(t *testing.T) {
	registry := startedServer(t, compileModule)
	invoke := func(ctx context.Context) error {
		credential, err := registry.runtimeCredential(t.Context(), compiledPlugin)
		if err != nil {
			t.Fatal(err)
		}
		_, err = NewRunner(registry).Invoke(ctx, compiledPlugin, credential, PermissionUserData, Request{Version: ContractVersion,
			RequestID: "canceled-1", Kind: "task", Name: "rebuild", Payload: json.RawMessage(`{}`)})
		return err
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := invoke(ctx); !errors.Is(err, context.Canceled) {
		t.Error("before its credential is checked:", err)
	}

	ctx, cancel = context.WithCancel(t.Context())
	err := registry.compiler.wait(ctx, Manifest{ID: compiledPlugin}, "module", "cache", func() bool {
		cancel()
		return false // What a look at the plugins says once ctx has ended.
	})
	if !errors.Is(err, context.Canceled) {
		t.Error("before its compile is asked for:", err)
	}
}
