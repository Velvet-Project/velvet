package extensions

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/tetratelabs/wazero"
	wazerosys "github.com/tetratelabs/wazero/experimental/sys"
	"github.com/tetratelabs/wazero/experimental/sysfs"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
)

// RunWorkerCommand runs the worker for the arguments
// `[--read-only=true] [--storage-bytes=N] [--cpu-seconds=N] [--address-space-bytes=N] <module>
// <workspace> [<compilation-cache>]` that Runner passes. The limits apply to
// this whole process, before the module is read.
func RunWorkerCommand(ctx context.Context, arguments []string, stdin io.Reader, stdout, stderr io.Writer) error {
	arguments, limits, err := parseWorkerArguments(arguments)
	if err != nil {
		return err
	}
	if len(arguments) != 2 && len(arguments) != 3 {
		return errors.New("usage: velvet-server extension-worker [--read-only=true] [--storage-bytes=N] [--cpu-seconds=N] [--address-space-bytes=N] <module> <workspace> [<compilation-cache>]")
	}
	compilationCache := ""
	if len(arguments) == 3 {
		compilationCache = arguments[2]
	}
	if err := applyWorkerRlimits(limits); err != nil {
		return err
	}
	return runWorker(ctx, arguments[0], arguments[1], compilationCache, limits, stdin, stdout, stderr)
}

// RunWorker executes one WASI module with no host network and only the supplied
// extension-owned workspace mounted at /data. It is launched in a separate OS
// process by Runner so a module cannot access Core memory or process state.
//
// A compilation cache directory, when given, keeps the module's compiled code
// between worker processes, keyed by the module's hash and the wazero version,
// so each broker round no longer recompiles the module. The directory lies
// outside every workspace, so no module can reach it. A cache that cannot be
// opened only costs the compile.
//
// storageBytes, when positive, caps what the workspace may hold: a write
// that would take it past the limit fails.
func RunWorker(ctx context.Context, modulePath, workspace, compilationCache string, storageBytes int64, stdin io.Reader,
	stdout, stderr io.Writer) error {
	return runWorker(ctx, modulePath, workspace, compilationCache, WorkerLimits{StorageBytes: storageBytes}, stdin, stdout, stderr)
}

func runWorker(ctx context.Context, modulePath, workspace, compilationCache string, limits WorkerLimits, stdin io.Reader, stdout, stderr io.Writer) error {
	module, err := os.ReadFile(modulePath)
	if err != nil {
		return fmt.Errorf("read extension module: %w", err)
	}
	runtimeConfig := wazero.NewRuntimeConfig().WithMemoryLimitPages(4096).WithCloseOnContextDone(true)
	if compilationCache != "" {
		if cache, err := wazero.NewCompilationCacheWithDir(compilationCache); err == nil {
			defer cache.Close(ctx)
			runtimeConfig = runtimeConfig.WithCompilationCache(cache)
		}
	}
	runtime := wazero.NewRuntimeWithConfig(ctx, runtimeConfig)
	defer runtime.Close(ctx)
	if _, err := wasi_snapshot_preview1.Instantiate(ctx, runtime); err != nil {
		return fmt.Errorf("initialize extension WASI: %w", err)
	}
	compiled, err := runtime.CompileModule(ctx, module)
	if err != nil {
		return fmt.Errorf("compile extension module: %w", err)
	}
	defer compiled.Close(ctx)
	if workspace == compileOnly {
		return nil
	}
	invoke := func(workspace string, readOnly bool, documents *documentScope, stdin io.Reader, stdout, stderr io.Writer) error {
		storageBytes := limits.StorageBytes
		if readOnly {
			// The host already validated the tree under lock. No writes can grow it.
			storageBytes = 0
		}
		filesystem, err := openQuotaFS(workspace, storageBytes)
		if err != nil {
			return fmt.Errorf("open confined extension workspace: %w", err)
		}
		defer filesystem.Close()
		filesystem.documents = documents
		var mount wazerosys.FS = filesystem
		if readOnly {
			mount = readOnlyFS{filesystem}
		}
		// random_get reads the host's CSPRNG; wazero would otherwise use a fixed
		// seed. The guest clocks stay wazero's fake ones on purpose: plugins get no
		// host timing signal, and Core passes real times in requests.
		moduleConfig := wazero.NewModuleConfig().WithName("").WithRandSource(rand.Reader).
			WithStdin(stdin).WithStdout(stdout).WithStderr(stderr).
			WithFSConfig(wazero.NewFSConfig().(sysfs.FSConfig).WithSysFSMount(mount, "/data")).
			WithEnv("VELVET_EXTENSION_DATA", "/data").WithEnv("VELVET_EXTENSION_CONTRACT", ContractVersion)
		instance, err := runtime.InstantiateModule(ctx, compiled, moduleConfig)
		if instance != nil {
			_ = instance.Close(ctx)
		}
		if err != nil {
			return fmt.Errorf("execute extension module: %w", err)
		}
		if documents != nil && documents.failed {
			return errors.New("private storage write failed")
		}
		return nil
	}
	if workspace == batchWorkspace {
		return serveUserDataBurst(stdin, stdout, invoke)
	}
	return invoke(workspace, limits.ReadOnly, nil, stdin, stdout, stderr)
}
