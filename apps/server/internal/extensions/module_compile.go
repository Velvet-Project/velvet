package extensions

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

// A worker keeps a module's compiled code only once all of it is compiled. Within a caller's time limit a slow server never got
// that far: each call ended its worker, and the next one started over. So the first call to a module has it
// compiled on its own time. Callers wait for that no longer than before, and none compiles it again.
//
// One module is compiled at a time, so a compile never holds more than one of the places for workers. It waits for its turn,
// then for a place, and only then do its two minutes start: waiting is never a failure.

// compileOnly takes the place of a workspace: the worker compiles the module into the shared cache and ends, without
// running it.
const compileOnly = "--compile-only"

const (
	compileLimit      = 2 * time.Minute
	compileFirstPause = 30 * time.Second
	compileLongPause  = 5 * time.Minute
)

var errCompilerClosed = errors.New("the server is stopping")

type moduleCompile struct {
	manifest      Manifest
	module, cache string
	done          chan struct{}
	cancel        context.CancelFunc // Once it has its turn.
	err           error
	failures      int
	again         time.Time // After a failure.
	speculative   bool      // Until a real request joins this compile, under moduleCompiler.mu.
}

type moduleCompiler struct {
	mu      sync.Mutex
	modules map[string]*moduleCompile // By path, which holds the package's digest.
	waiting []*moduleCompile
	current *moduleCompile
	closed  bool
	running sync.WaitGroup
	// Tests replace these.
	now     func() time.Time
	compile func(ctx context.Context, module, cache string, limits Limits) error
}

// wait returns once module is compiled, or with the reason why it is not. ctx ends the wait, never the compile. installed
// says whether the plugin still has this version; no other is compiled.
func (compiler *moduleCompiler) wait(ctx context.Context, manifest Manifest, module, cache string, installed func() bool) error {
	if cache == "" {
		return nil // Nothing can be kept, so every worker compiles for itself.
	}
	wanted, err := compiler.request(manifest, module, cache, false, installed)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err() // installed says no as well once ctx has ended.
		}
		return err
	}
	select {
	case <-wanted.done:
		return wanted.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// request returns the module's compile: the one there is, or a new one if there is none or the last one failed and its
// pause is over.
func (compiler *moduleCompiler) request(manifest Manifest, module, cache string, speculative bool, installed func() bool) (*moduleCompile, error) {
	compiler.mu.Lock()
	defer compiler.mu.Unlock()
	if compiler.closed {
		return nil, errCompilerClosed
	}
	if compiler.now == nil {
		compiler.now = time.Now
	}
	if compiler.compile == nil {
		compiler.compile = compileModule
	}
	last := compiler.modules[module]
	if last != nil && (last.again.IsZero() || compiler.now().Before(last.again)) {
		// A repeated warm-up must never reset a real caller's retry delay.
		if !speculative {
			last.speculative = false
		}
		return last, nil
	}
	// Asked under the lock: a late call to an old version must not end the compile of the one that replaced it.
	if !installed() {
		return nil, ErrInvalid
	}
	next := &moduleCompile{manifest: manifest, module: module, cache: cache, speculative: speculative, done: make(chan struct{})}
	if last != nil {
		next.failures = last.failures
	}
	compiler.drop(manifest.ID) // Another version of the plugin is not needed any more.
	if compiler.modules == nil {
		compiler.modules = map[string]*moduleCompile{}
	}
	compiler.modules[module] = next
	if manifest.ID == UserDataPluginID { // Everybody waits for this one.
		compiler.waiting = slices.Insert(compiler.waiting, 0, next)
	} else {
		compiler.waiting = append(compiler.waiting, next)
	}
	compiler.runNext()
	return next, nil
}

// runNext gives the next compile its turn if none has it.
func (compiler *moduleCompiler) runNext() {
	if compiler.current != nil || len(compiler.waiting) == 0 {
		return
	}
	next := compiler.waiting[0]
	compiler.waiting = compiler.waiting[1:]
	compiler.current = next
	ctx, cancel := context.WithCancel(context.Background())
	next.cancel = cancel
	compiler.running.Add(1)
	go func() {
		defer compiler.running.Done()
		defer cancel()
		var took time.Duration
		release, err := acquireWorker(ctx)
		if err == nil {
			limited, stop := context.WithTimeout(ctx, compileLimit)
			started := compiler.now()
			err = compiler.compile(limited, next.module, next.cache, next.manifest.Limits)
			took = compiler.now().Sub(started)
			stop()
			release()
		}
		compiler.mu.Lock()
		defer compiler.mu.Unlock()
		compiler.finish(next, err, took)
		compiler.current = nil
		compiler.runNext()
	}()
}

func (compiler *moduleCompiler) finish(compile *moduleCompile, err error, took time.Duration) {
	defer close(compile.done)
	log := slog.With("extension_id", compile.manifest.ID, "version", compile.manifest.Version, "duration_ms", took.Milliseconds())
	if err == nil {
		log.Info("plugin compiled")
		return
	}
	compile.err = fmt.Errorf("compile extension module: %w", err)
	pause := min(compileFirstPause<<min(compile.failures, 10), compileLongPause)
	if compile.speculative {
		pause = 0 // Nobody has met this failure: who asks first has it compiled, as if it had not been tried.
	} else {
		compile.failures++
	}
	compile.again = compiler.now().Add(pause)
	if !errors.Is(err, context.Canceled) {
		log.Error("plugin could not be compiled and cannot be used until it is", "error", err, "next_try_in_seconds", int(pause.Seconds()))
	}
}

// drop ends and forgets every compile of a plugin.
func (compiler *moduleCompiler) drop(id string) {
	for path, compile := range compiler.modules {
		if compile.manifest.ID != id {
			continue
		}
		delete(compiler.modules, path)
		if index := slices.Index(compiler.waiting, compile); index >= 0 {
			compiler.waiting = slices.Delete(compiler.waiting, index, index+1)
			compiler.finish(compile, context.Canceled, 0)
		} else if compile == compiler.current {
			compile.cancel()
		}
	}
}

// end is for a plugin that was disabled or removed.
func (compiler *moduleCompiler) end(id string) {
	compiler.mu.Lock()
	defer compiler.mu.Unlock()
	compiler.drop(id)
}

// retry has the next call try again without a pause, because an administrator approved or enabled the plugin.
func (compiler *moduleCompiler) retry(id string) {
	compiler.mu.Lock()
	defer compiler.mu.Unlock()
	for path, compile := range compiler.modules {
		if compile.manifest.ID == id && !compile.again.IsZero() {
			delete(compiler.modules, path)
		}
	}
}

// close ends every compile and waits for the running one's process to be gone.
func (compiler *moduleCompiler) close() {
	compiler.mu.Lock()
	compiler.closed = true
	for _, compile := range compiler.modules {
		compiler.drop(compile.manifest.ID)
	}
	compiler.mu.Unlock()
	compiler.running.Wait()
}

// compileUserData queues the enabled plugin on the normal compiler. No caller
// waits for compilation until it actually needs the plugin.
func (registry *Registry) compileUserData() {
	registry.mu.Lock()
	running := registry.backgroundCancel != nil
	registry.mu.Unlock()
	if !running {
		return
	}
	cache := registry.compilationCacheDir()
	if cache == "" {
		return
	}
	ctx := context.Background()
	items, err := registry.List(ctx)
	index := findInstallation(items, UserDataPluginID)
	if err != nil || index < 0 || items[index].State != StateEnabled {
		return
	}
	item := items[index]
	module := filepath.Join(registry.extensionRoot(UserDataPluginID), "package", item.Digest, item.Manifest.Executable)
	_, _ = registry.compiler.request(item.Manifest, module, cache, true,
		func() bool { return NewRunner(registry).invocationCurrent(ctx, item, StateEnabled) })
}

// compileLimitsFor are the plugin's own limits, but for the CPU time: that must not end a compile before compileLimit
// does, however many CPUs it keeps busy.
func compileLimitsFor(limits Limits) WorkerLimits {
	worker := workerLimitsFor(limits)
	worker.CPUSeconds = uint64(compileLimit/time.Second)*uint64(runtime.NumCPU()) + 30
	return worker
}

// compileModule has a worker of its own compile module into cache.
func compileModule(ctx context.Context, module, cache string, limits Limits) error {
	worker, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve extension worker: %w", err)
	}
	command := exec.CommandContext(ctx, worker, append(append([]string{"extension-worker"}, compileLimitsFor(limits).arguments()...), module, compileOnly, cache)...)
	command.Env = []string{}
	var stderr bytes.Buffer
	command.Stderr = &limitWriter{writer: &stderr, remaining: 4 << 10}
	if err := command.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}
