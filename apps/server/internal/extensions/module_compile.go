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
	"strings"
	"sync"
	"time"
)

// A worker keeps a module's compiled code only once all of it is compiled. Within a caller's time limit a slow server never got
// that far: each call ended its worker, and the next one started over. So the first call to a module has it
// compiled on its own time. Callers wait for that no longer than before, and none compiles it again.

// compileOnly takes the place of a workspace: the worker compiles the module into the shared cache and ends, without
// running it.
const compileOnly = "--compile-only"

const (
	compileLimit      = 2 * time.Minute
	compileFirstPause = 30 * time.Second
	compileLongPause  = 15 * time.Minute
)

var errCompilerClosed = errors.New("the server is stopping")

type moduleCompile struct {
	done     chan struct{}
	cancel   context.CancelFunc
	err      error
	failures int
	again    time.Time
}

type moduleCompiler struct {
	mu      sync.Mutex
	modules map[string]*moduleCompile // By path, which holds the package's digest.
	closed  bool
	running sync.WaitGroup
	// Tests replace these.
	now     func() time.Time
	compile func(ctx context.Context, module, cache string, limits Limits) error
}

// wait returns once module is compiled, or with the reason why it is not. ctx ends the wait, never the compile.
func (compiler *moduleCompiler) wait(ctx context.Context, manifest Manifest, module, cache string) error {
	if cache == "" {
		return nil // Nothing can be kept, so every worker compiles for itself.
	}
	current, err := compiler.start(manifest, module, cache)
	if err != nil {
		return err
	}
	select {
	case <-current.done:
		return current.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// start returns the module's compile: the one there is, or a new one if there is none or the last one failed and its
// pause is over.
func (compiler *moduleCompiler) start(manifest Manifest, module, cache string) (*moduleCompile, error) {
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
		return last, nil
	}
	// Another version of the plugin is not needed any more.
	versions := filepath.Dir(filepath.Dir(module)) + string(filepath.Separator)
	for path, other := range compiler.modules {
		if path != module && strings.HasPrefix(path, versions) {
			other.cancel()
			delete(compiler.modules, path)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), compileLimit)
	next := &moduleCompile{done: make(chan struct{}), cancel: cancel}
	if last != nil {
		next.failures = last.failures
	}
	if compiler.modules == nil {
		compiler.modules = map[string]*moduleCompile{}
	}
	compiler.modules[module] = next
	compiler.running.Add(1)
	go func() {
		defer compiler.running.Done()
		defer cancel()
		started := compiler.now()
		err := compiler.compile(ctx, module, cache, manifest.Limits)
		compiler.mu.Lock()
		defer compiler.mu.Unlock()
		defer close(next.done)
		took := compiler.now().Sub(started).Milliseconds()
		if err == nil {
			slog.Info("plugin compiled", "extension_id", manifest.ID, "version", manifest.Version, "duration_ms", took)
			return
		}
		next.err = fmt.Errorf("compile extension module: %w", err)
		pause := min(compileFirstPause<<min(next.failures, 10), compileLongPause)
		next.failures++
		next.again = compiler.now().Add(pause)
		if !errors.Is(err, context.Canceled) {
			slog.Error("plugin could not be compiled and cannot be used until it is", "extension_id", manifest.ID,
				"version", manifest.Version, "duration_ms", took, "error", err, "next_try_in_seconds", int(pause.Seconds()))
		}
	}()
	return next, nil
}

// close ends a compile that runs and waits for its process to be gone.
func (compiler *moduleCompiler) close() {
	compiler.mu.Lock()
	compiler.closed = true
	for _, module := range compiler.modules {
		module.cancel()
	}
	compiler.mu.Unlock()
	compiler.running.Wait()
}

// compileModule has a worker with the plugin's own limits compile module into cache.
func compileModule(ctx context.Context, module, cache string, limits Limits) error {
	worker, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve extension worker: %w", err)
	}
	release, err := acquireWorker(ctx)
	if err != nil {
		return err
	}
	defer release()
	command := exec.CommandContext(ctx, worker, append(append([]string{"extension-worker"}, workerLimitsFor(limits).arguments()...), module, compileOnly, cache)...)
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
