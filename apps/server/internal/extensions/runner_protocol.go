package extensions

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/tetratelabs/wazero"
	wazerosys "github.com/tetratelabs/wazero/experimental/sys"
	"github.com/tetratelabs/wazero/experimental/sysfs"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
)

// Protocol requests run in process (Jellyfin plan, Performance gate). The
// subprocess runner costs a process start and a module load for every round:
// measured at about 95 ms p50 idle and 160/265 ms p50/p95 under a hashing load
// on every core for a JSON route with one broker round, against the plan's
// 60/150 ms target (protocol_perf_gate_test.go). A protocol plugin's module is
// compiled once per package digest into a long-lived wazero runtime and
// instantiated afresh for each round, so no state survives between requests,
// and every round still runs the plugin's unchanged stdin/stdout contract.
// A guest sees WASI only, with its data directory mounted read-only at /data;
// it has no host functions, no network and no Core memory. Concurrent rounds
// are bounded per plugin by its manifest's maxConcurrentTasks and across all
// protocol plugins by maximumProtocolInstances.

const (
	// ProtocolRequestName is the invocation name of every protocol request.
	ProtocolRequestName = "serve"
	// MaximumProtocolBrokerCalls bounds one round's batched broker calls.
	MaximumProtocolBrokerCalls = 16
	// maximumProtocolInstances bounds live protocol module instances.
	maximumProtocolInstances = 32
	// protocolMemoryPages bounds one instance's linear memory (128 MiB).
	protocolMemoryPages = 2048
)

// protocolModule is one compiled protocol package.
type protocolModule struct {
	runtime  wazero.Runtime
	compiled wazero.CompiledModule
}

// protocolPool holds compiled protocol modules by package path, which
// includes the package digest, so an upgrade compiles a new entry.
type protocolPool struct {
	mu        sync.Mutex
	modules   map[string]*protocolModule
	building  map[string]chan struct{}
	instances chan struct{}
}

func newProtocolPool() *protocolPool {
	return &protocolPool{modules: map[string]*protocolModule{}, building: map[string]chan struct{}{},
		instances: make(chan struct{}, maximumProtocolInstances)}
}

// module returns the compiled module at path, compiling it once. Entries of
// the same extension at another digest are closed.
func (pool *protocolPool) module(ctx context.Context, path, compilationCache string) (*protocolModule, error) {
	for {
		pool.mu.Lock()
		if module, ok := pool.modules[path]; ok {
			pool.mu.Unlock()
			return module, nil
		}
		if wait, ok := pool.building[path]; ok {
			pool.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		done := make(chan struct{})
		pool.building[path] = done
		pool.mu.Unlock()
		module, err := compileProtocolModule(path, compilationCache)
		pool.mu.Lock()
		delete(pool.building, path)
		close(done)
		if err == nil {
			prefix := filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(path))), "package") + string(filepath.Separator)
			for other, stale := range pool.modules {
				if strings.HasPrefix(other, prefix) && other != path {
					_ = stale.runtime.Close(context.Background())
					delete(pool.modules, other)
				}
			}
			pool.modules[path] = module
		}
		pool.mu.Unlock()
		return module, err
	}
}

// close releases every compiled module.
func (pool *protocolPool) close() {
	pool.mu.Lock()
	defer pool.mu.Unlock()
	for path, module := range pool.modules {
		_ = module.runtime.Close(context.Background())
		delete(pool.modules, path)
	}
}

func compileProtocolModule(path, compilationCache string) (*protocolModule, error) {
	payload, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read protocol module: %w", err)
	}
	ctx := context.Background()
	config := wazero.NewRuntimeConfig().WithMemoryLimitPages(protocolMemoryPages).WithCloseOnContextDone(true)
	if compilationCache != "" {
		if cache, err := wazero.NewCompilationCacheWithDir(compilationCache); err == nil {
			config = config.WithCompilationCache(cache)
		}
	}
	runtime := wazero.NewRuntimeWithConfig(ctx, config)
	if _, err := wasi_snapshot_preview1.Instantiate(ctx, runtime); err != nil {
		_ = runtime.Close(ctx)
		return nil, fmt.Errorf("initialize protocol WASI: %w", err)
	}
	compiled, err := runtime.CompileModule(ctx, payload)
	if err != nil {
		_ = runtime.Close(ctx)
		return nil, fmt.Errorf("compile protocol module: %w", err)
	}
	return &protocolModule{runtime: runtime, compiled: compiled}, nil
}

// run instantiates the module for one round and returns its decoded answer.
func (module *protocolModule) run(ctx context.Context, pool *protocolPool, dataRoot string, maximumResponseBytes int64,
	request Request) (Response, error) {
	select {
	case pool.instances <- struct{}{}:
	case <-ctx.Done():
		return Response{}, ctx.Err()
	}
	defer func() { <-pool.instances }()
	filesystem, err := openRootedFS(dataRoot)
	if err != nil {
		return Response{}, fmt.Errorf("open protocol data: %w", err)
	}
	defer filesystem.Close()
	payload, err := json.Marshal(request)
	if err != nil {
		return Response{}, err
	}
	var stdout, stderr bytes.Buffer
	config := wazero.NewModuleConfig().WithName("").
		WithStdin(bytes.NewReader(append(payload, '\n'))).
		WithStdout(&limitWriter{writer: &stdout, remaining: maximumResponseBytes}).
		WithStderr(&limitWriter{writer: &stderr, remaining: 64 << 10}).
		WithFSConfig(wazero.NewFSConfig().(sysfs.FSConfig).WithSysFSMount(readOnlyFS{filesystem}, "/data")).
		WithEnv("VELVET_EXTENSION_DATA", "/data").WithEnv("VELVET_EXTENSION_CONTRACT", ContractVersion).
		WithSysWalltime().WithSysNanotime().WithRandSource(rand.Reader)
	instance, err := module.runtime.InstantiateModule(ctx, module.compiled, config)
	if instance != nil {
		_ = instance.Close(context.Background())
	}
	if err != nil {
		if ctx.Err() != nil {
			return Response{}, ctx.Err()
		}
		return Response{}, fmt.Errorf("protocol module failed: %w", err)
	}
	var response Response
	if err := json.Unmarshal(stdout.Bytes(), &response); err != nil || response.Version != ContractVersion ||
		response.RequestID != request.RequestID ||
		(len(response.BrokerRequests) == 0 && !response.OK && strings.TrimSpace(response.Error) == "") ||
		(response.Payload != nil && !json.Valid(response.Payload)) || response.BrokerRequest != nil {
		return Response{}, errors.New("protocol module returned an invalid response")
	}
	return response, nil
}

// InvokeProtocol runs one protocol request for an enabled protocol plugin.
// The payload is the host's protocol request; ctx carries the request's
// principal for the protocol brokers (WithBrokerPrincipal). Each round may
// ask up to MaximumProtocolBrokerCalls broker calls, run concurrently; their
// results reach the next round in order.
func (registry *Registry) InvokeProtocol(ctx context.Context, id string, payload json.RawMessage) (Response, error) {
	if !json.Valid(payload) || len(payload) > 1<<20 {
		return Response{}, ErrInvalid
	}
	items, err := registry.List(ctx)
	if err != nil {
		return Response{}, err
	}
	index := findInstallation(items, id)
	if index < 0 || items[index].State != StateEnabled {
		return Response{}, ErrNotFound
	}
	item := items[index]
	if item.Manifest.Protocol == nil || clientOriginAllowed(item.Manifest, item.Origin) != nil || !permissionsSubset([]Permission{PermissionProtocolServe}, item.GrantedPermissions) {
		return Response{}, ErrInvalid
	}
	credential, err := registry.runtimeCredential(ctx, id)
	if err != nil {
		return Response{}, err
	}
	digest := sha256.Sum256([]byte(credential))
	if item.CredentialDigest != hex.EncodeToString(digest[:]) {
		return Response{}, ErrInvalid
	}
	runner := registry.sharedRunner()
	if !runner.admit(id, item.Manifest.Limits.MaxConcurrentTasks) {
		return Response{}, ErrConflict
	}
	defer runner.release(id)
	timeout, cancel := context.WithTimeout(ctx, time.Duration(item.Manifest.Limits.TimeoutSeconds)*time.Second)
	defer cancel()
	dataRoot := filepath.Join(registry.extensionRoot(id), "data")
	if err := os.MkdirAll(dataRoot, 0o700); err != nil {
		return Response{}, fmt.Errorf("create protocol data root: %w", err)
	}
	path := filepath.Join(registry.extensionRoot(id), "package", item.Digest, item.Manifest.Executable)
	module, err := registry.protocolModules().module(timeout, path, registry.compilationCacheDir())
	if err != nil {
		return Response{}, err
	}
	request := Request{Version: ContractVersion, RequestID: fmt.Sprintf("protocol-%d", time.Now().UnixNano()),
		Kind: "protocol", Name: ProtocolRequestName, Payload: payload, Host: registry.hostCapabilitiesSnapshot()}
	seen := map[string]struct{}{}
	for round := 0; ; round++ {
		response, err := module.run(timeout, registry.protocolModules(), dataRoot, item.Manifest.Limits.MaxResponseBytes, request)
		if err != nil {
			return Response{}, err
		}
		if len(response.BrokerRequests) == 0 {
			return response, nil
		}
		if round >= maximumBrokerContinuations || response.OK || response.Payload != nil || response.Error != "" ||
			len(response.BrokerRequests) > MaximumProtocolBrokerCalls {
			return Response{}, errors.New("protocol module returned an invalid broker round")
		}
		for _, call := range response.BrokerRequests {
			if _, duplicate := seen[call.RequestID]; duplicate || call.RequestID == "" || call.Capability == "" {
				return Response{}, errors.New("protocol module repeated or omitted a broker request identifier")
			}
			seen[call.RequestID] = struct{}{}
		}
		results := make([]BrokerResult, len(response.BrokerRequests))
		var group sync.WaitGroup
		var fatal error
		var fatalOnce sync.Once
		for position := range response.BrokerRequests {
			group.Add(1)
			go func() {
				defer group.Done()
				call := response.BrokerRequests[position]
				result, brokerErr := registry.runCapabilityBroker(timeout, item, &call)
				if errors.Is(brokerErr, context.Canceled) || errors.Is(brokerErr, context.DeadlineExceeded) {
					fatalOnce.Do(func() { fatal = brokerErr })
				}
				results[position] = BrokerResult{RequestID: call.RequestID, Payload: result}
				if brokerErr != nil {
					results[position].Error = brokerErrorCode(brokerErr)
				}
			}()
		}
		group.Wait()
		if fatal != nil {
			return Response{}, fatal
		}
		request.BrokerResult, request.BrokerResults = nil, results
	}
}

func (registry *Registry) protocolModules() *protocolPool {
	registry.protocolOnce.Do(func() { registry.protocolPool = newProtocolPool() })
	return registry.protocolPool
}

// brokerPrincipalKey carries a protocol request's principal to the brokers.
type brokerPrincipalKey struct{}

// WithBrokerPrincipal attaches the principal protocol brokers act as. It is
// host-owned: no guest value ever reaches it.
func WithBrokerPrincipal(ctx context.Context, principal any) context.Context {
	return context.WithValue(ctx, brokerPrincipalKey{}, principal)
}

// BrokerPrincipal returns the principal WithBrokerPrincipal attached.
func BrokerPrincipal(ctx context.Context) (any, bool) {
	value := ctx.Value(brokerPrincipalKey{})
	return value, value != nil
}

// readOnlyFS mounts a confined directory without any write operation.
type readOnlyFS struct{ *rootedFS }

func (f readOnlyFS) OpenFile(name string, flag wazerosys.Oflag, perm fs.FileMode) (wazerosys.File, wazerosys.Errno) {
	if flag&(wazerosys.O_WRONLY|wazerosys.O_RDWR|wazerosys.O_CREAT|wazerosys.O_TRUNC|wazerosys.O_APPEND) != 0 {
		return nil, wazerosys.EROFS
	}
	file, errno := f.rootedFS.OpenFile(name, flag, perm)
	if errno != 0 {
		return nil, errno
	}
	return readOnlyFile{file}, 0
}
func (readOnlyFS) Mkdir(string, fs.FileMode) wazerosys.Errno { return wazerosys.EROFS }
func (readOnlyFS) Chmod(string, fs.FileMode) wazerosys.Errno { return wazerosys.EROFS }
func (readOnlyFS) Rename(string, string) wazerosys.Errno     { return wazerosys.EROFS }
func (readOnlyFS) Rmdir(string) wazerosys.Errno              { return wazerosys.EROFS }
func (readOnlyFS) Unlink(string) wazerosys.Errno             { return wazerosys.EROFS }
func (readOnlyFS) Link(string, string) wazerosys.Errno       { return wazerosys.EROFS }
func (readOnlyFS) Symlink(string, string) wazerosys.Errno    { return wazerosys.EROFS }

type readOnlyFile struct{ wazerosys.File }

func (readOnlyFile) Write([]byte) (int, wazerosys.Errno)         { return 0, wazerosys.EBADF }
func (readOnlyFile) Pwrite([]byte, int64) (int, wazerosys.Errno) { return 0, wazerosys.EBADF }
func (readOnlyFile) Truncate(int64) wazerosys.Errno              { return wazerosys.EBADF }
func (readOnlyFile) SetAppend(bool) wazerosys.Errno              { return wazerosys.EBADF }
