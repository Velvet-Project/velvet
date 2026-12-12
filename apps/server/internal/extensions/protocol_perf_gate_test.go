package extensions

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/json"
	"os"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/extensionbroker"
)

// TestProtocolPerformanceGate measures a trivial protocol request (a JSON
// route with one broker round: two module runs) through the subprocess
// runner and through the in-process protocol runner, alone and under a
// CPU-bound hashing load on every core that stands in for fingerprinting
// (Jellyfin plan, Protocol host, Performance gate). It runs only with
// VELVET_PROTOCOL_PERF_GATE=<iterations>, and logs p50/p95.
func TestProtocolPerformanceGate(t *testing.T) {
	iterations, _ := strconv.Atoi(os.Getenv("VELVET_PROTOCOL_PERF_GATE"))
	if iterations < 1 {
		t.Skip("set VELVET_PROTOCOL_PERF_GATE=<iterations> to measure the protocol performance gate")
	}
	ctx := context.Background()
	registry, err := NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mux := NewCapabilityMux()
	if err := mux.Register(BrokerMetadataEvidenceRead, Operation("probe", func(context.Context, BrokerCall, struct {
		ID string `json:"id"`
	}) (any, error) {
		return map[string]string{"name": "Scene"}, nil
	})); err != nil {
		t.Fatal(err)
	}
	if err := mux.Register(BrokerCatalogQuery, Operation("probe", func(context.Context, BrokerCall, struct {
		ID string `json:"id"`
	}) (any, error) {
		return map[string]string{"name": "Scene"}, nil
	})); err != nil {
		t.Fatal(err)
	}
	registry.SetCapabilityMux(mux)
	registry.SetCapabilityAuditRecorder(&noopBrokerAudit{})
	manifest := Manifest{ID: "app.velvet.protocol.perf", Name: "Perf", Version: "1.0.0", ContractRange: ContractVersion,
		Executable: "perf.wasm", Permissions: []Permission{PermissionTasksRun}, Tasks: []string{"serve"},
		RequiredBrokers: []BrokerCapability{BrokerMetadataEvidenceRead},
		Limits:          Limits{TimeoutSeconds: 30, MaxConcurrentTasks: 8, MaxResponseBytes: 1 << 20}}
	protocol := Manifest{ID: "app.velvet.protocol.perf-in-process", Name: "Perf", Version: "1.0.0", ContractRange: ContractVersion,
		Executable: "perf.wasm", Permissions: []Permission{PermissionProtocolServe},
		Protocol:        &ProtocolDeclaration{Prefixes: []string{"/perf"}},
		RequiredBrokers: []BrokerCapability{BrokerCatalogQuery},
		Limits:          Limits{TimeoutSeconds: 30, MaxConcurrentTasks: 8, MaxResponseBytes: 1 << 20}}
	module := buildTestGuest(t, "protocol-perf-guest")
	for _, item := range []Manifest{manifest, protocol} {
		digest := strings.Repeat("a", 64)
		if _, err := registry.Install(ctx, cacheOfficial, item, module, digest); err != nil {
			t.Fatal(err)
		}
		if _, _, err := registry.Activate(ctx, item.ID, digest, item.Permissions); err != nil {
			t.Fatal(err)
		}
		if _, err := registry.CompleteActivation(ctx, item.ID); err != nil {
			t.Fatal(err)
		}
	}
	subprocess := func() time.Duration {
		started := time.Now()
		result, err := registry.InvokeCapability(ctx, manifest.ID, "task", "serve", Invocation{Payload: json.RawMessage(`{}`)})
		if err != nil || !result.OK {
			t.Fatalf("invoke: %+v %v", result, err)
		}
		return time.Since(started)
	}
	inProcess := func() time.Duration {
		started := time.Now()
		result, err := registry.InvokeProtocol(ctx, protocol.ID, json.RawMessage(`{}`))
		if err != nil || !result.OK {
			t.Fatalf("invoke protocol: %+v %v", result, err)
		}
		return time.Since(started)
	}
	subprocess() // warm the compilation caches
	inProcess()
	measure := func(label string) {
		for _, runner := range []struct {
			name   string
			invoke func() time.Duration
		}{{"subprocess runner", subprocess}, {"in-process protocol runner", inProcess}} {
			samples := make([]time.Duration, iterations)
			for i := range samples {
				samples[i] = runner.invoke()
			}
			sort.Slice(samples, func(i, j int) bool { return samples[i] < samples[j] })
			t.Logf("%s, %s: n=%d p50=%s p95=%s max=%s", runner.name, label, iterations, samples[iterations/2],
				samples[iterations*95/100], samples[iterations-1])
		}
	}
	measure("idle")
	var stop atomic.Bool
	var group sync.WaitGroup
	for range runtime.NumCPU() {
		group.Add(1)
		go func() {
			defer group.Done()
			block := make([]byte, 1<<20)
			for !stop.Load() {
				_ = sha256.Sum256(block)
				_ = md5.Sum(block)
			}
		}()
	}
	measure("hashing load on every core")
	stop.Store(true)
	group.Wait()
}

type noopBrokerAudit struct{}

func (*noopBrokerAudit) RecordExtensionBrokerAudit(context.Context, extensionbroker.AuditEvent) error {
	return nil
}
