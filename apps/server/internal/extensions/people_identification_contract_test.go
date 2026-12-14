package extensions

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/extensionbroker"
)

type capturingCapabilityBroker struct {
	extensionID string
	operation   string
	payload     json.RawMessage
}

type capabilityAuditRecorder struct{ events []extensionbroker.AuditEvent }

func (recorder *capabilityAuditRecorder) RecordExtensionBrokerAudit(_ context.Context,
	event extensionbroker.AuditEvent) error {
	recorder.events = append(recorder.events, event)
	return nil
}

func (broker *capturingCapabilityBroker) searchBatch(_ context.Context, call BrokerCall,
	_ struct{ Queries []json.RawMessage }) (any, error) {
	broker.extensionID, broker.operation = call.ExtensionID, "search-batch"
	if len(broker.payload) != 0 {
		return broker.payload, nil
	}
	return json.RawMessage(`{"accepted":true}`), nil
}

// advertisingMux registers a no-op operation for each capability so the host
// advertises exactly those capabilities.
func advertisingMux(t *testing.T, capabilities ...BrokerCapability) *CapabilityMux {
	t.Helper()
	mux := NewCapabilityMux()
	for _, capability := range capabilities {
		if err := mux.Register(capability, Operation("noop",
			func(context.Context, BrokerCall, struct{}) (any, error) { return struct{}{}, nil })); err != nil {
			t.Fatalf("register %s: %v", capability, err)
		}
	}
	return mux
}

func TestPeopleIdentificationActivationFailsBeforeOwnedDataOnUnsupportedDatabase(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	registry, err := NewRegistry(root)
	if err != nil {
		t.Fatalf("create registry: %v", err)
	}
	registry.SetHostDatabase(DatabaseCapabilities{Driver: "oracle"})
	registry.SetCapabilityMux(advertisingMux(t, BrokerJobSubmit, BrokerMediaSampleRead, BrokerRelationshipProposalWrite,
		BrokerVectorStoreOwn, BrokerFaceInferenceRun))
	manifest := peopleIdentificationManifest()
	digestBytes := sha256.Sum256([]byte("people-package"))
	digest := hex.EncodeToString(digestBytes[:])
	if _, err := registry.Install(context.Background(), testOrigin, manifest, []byte("wasm"), digest); err != nil {
		t.Fatalf("install package for review: %v", err)
	}
	_, _, err = registry.Activate(context.Background(), manifest.ID, digest, manifest.Permissions)
	if !errors.Is(err, ErrIncompatible) {
		t.Fatalf("unsupported database activated: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "installed", manifest.ID, "data")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("incompatible activation created owned data: %v", err)
	}
}

func TestPeopleIdentificationRequiresEveryDeclaredBroker(t *testing.T) {
	t.Parallel()
	registry, err := NewRegistry(t.TempDir())
	if err != nil {
		t.Fatalf("create registry: %v", err)
	}
	registry.SetHostDatabase(DatabaseCapabilities{Driver: "sqlite", Features: []string{"sqlite-vec"}})
	registry.SetCapabilityMux(advertisingMux(t, BrokerJobSubmit, BrokerMediaSampleRead, BrokerRelationshipProposalWrite))
	manifest := peopleIdentificationManifest()
	digestBytes := sha256.Sum256([]byte("people-package"))
	digest := hex.EncodeToString(digestBytes[:])
	if _, err := registry.Install(context.Background(), testOrigin, manifest, []byte("wasm"), digest); err != nil {
		t.Fatalf("install package for review: %v", err)
	}
	_, _, err = registry.Activate(context.Background(), manifest.ID, digest, manifest.Permissions)
	if !errors.Is(err, ErrIncompatible) {
		t.Fatalf("missing vector broker activated: %v", err)
	}
}

func TestHostCapabilitySnapshotIsBoundedAndPathFree(t *testing.T) {
	t.Parallel()
	registry, err := NewRegistry(t.TempDir())
	if err != nil {
		t.Fatalf("create registry: %v", err)
	}
	registry.SetHostDatabase(DatabaseCapabilities{Driver: "postgres", Features: []string{"pgvector"}})
	registry.SetCapabilityMux(advertisingMux(t, BrokerVectorStoreOwn, BrokerJobSubmit, BrokerMediaSampleRead,
		BrokerRelationshipProposalWrite, BrokerFaceInferenceRun))
	snapshot := registry.hostCapabilitiesSnapshot()
	if snapshot.Database.Driver != "postgres" || len(snapshot.Database.Features) != 1 || snapshot.Database.Features[0] != "pgvector" ||
		len(snapshot.Brokers) != 5 {
		t.Fatalf("unexpected host capabilities: %#v", snapshot)
	}
	snapshot.Database.Features[0] = "/customer/database"
	snapshot.Brokers[0] = "mutated"
	again := registry.hostCapabilitiesSnapshot()
	if again.Database.Features[0] != "pgvector" || again.Brokers[0] == "mutated" {
		t.Fatalf("capability snapshot mutated registry state: %#v", again)
	}
}

func TestCapabilityBrokerIsPackageScopedAndManifestDeclared(t *testing.T) {
	t.Parallel()
	registry, err := NewRegistry(t.TempDir())
	if err != nil {
		t.Fatalf("create registry: %v", err)
	}
	broker := &capturingCapabilityBroker{}
	audit := &capabilityAuditRecorder{}
	mux := advertisingMux(t, BrokerJobSubmit, BrokerMediaSampleRead, BrokerRelationshipProposalWrite,
		BrokerFaceInferenceRun, BrokerMetadataEvidenceRead)
	if err := mux.Register(BrokerVectorStoreOwn, Operation("search-batch", broker.searchBatch)); err != nil {
		t.Fatal(err)
	}
	registry.SetCapabilityMux(mux)
	registry.SetCapabilityAuditRecorder(audit)
	registry.SetHostDatabase(DatabaseCapabilities{Driver: "sqlite", Features: []string{"sqlite-vec"}})
	manifest := peopleIdentificationManifest()
	manifest.Migrations = nil
	digestBytes := sha256.Sum256([]byte("broker-package"))
	digest := hex.EncodeToString(digestBytes[:])
	if _, err := registry.Install(context.Background(), testOrigin, manifest, []byte("wasm"), digest); err != nil {
		t.Fatalf("install: %v", err)
	}
	_, _, err = registry.Activate(context.Background(), manifest.ID, digest, manifest.Permissions)
	if err != nil {
		t.Fatalf("activate: %v", err)
	}
	item, err := registry.CompleteActivation(context.Background(), manifest.ID)
	if err != nil {
		t.Fatalf("complete activation: %v", err)
	}
	payload, err := registry.runCapabilityBroker(context.Background(), item, &BrokerRequest{
		RequestID: "vector-1", Capability: BrokerVectorStoreOwn, Operation: "search-batch", Payload: json.RawMessage(`{"queries":[]}`),
	})
	if err != nil || string(payload) != `{"accepted":true}` || broker.extensionID != item.Manifest.ID ||
		broker.operation != "search-batch" {
		t.Fatalf("unexpected broker invocation: payload=%s broker=%#v err=%v", payload, broker, err)
	}
	if len(audit.events) != 2 || audit.events[0].Outcome != "attempted" || audit.events[1].Outcome != "completed" ||
		audit.events[0].Host != string(BrokerVectorStoreOwn) || audit.events[0].Method != "search-batch" {
		t.Fatalf("privileged broker audit was incomplete or unredacted: %#v", audit.events)
	}
	if _, err := registry.runCapabilityBroker(context.Background(), item, &BrokerRequest{
		RequestID: "http-1", Capability: BrokerCapability("http-fetch:allowlist"), Operation: "fetch", Payload: json.RawMessage(`{}`),
	}); !errors.Is(err, ErrBrokerDenied) {
		t.Fatalf("undeclared broker accepted: %v", err)
	}
	audit.events = nil
	broker.payload = json.RawMessage(`{"truncated"`)
	if _, err := registry.runCapabilityBroker(context.Background(), item, &BrokerRequest{
		RequestID: "invalid-response", Capability: BrokerVectorStoreOwn, Operation: "search-batch", Payload: json.RawMessage(`{"queries":[]}`),
	}); !errors.Is(err, ErrBrokerDenied) {
		t.Fatalf("invalid broker response accepted: %v", err)
	}
	if len(audit.events) != 2 || audit.events[0].Outcome != "attempted" || audit.events[1].Outcome != "failed" {
		t.Fatalf("invalid broker response lacked a terminal audit outcome: %#v", audit.events)
	}
}

func TestPeopleIdentificationUsesItsJournaledStoreWithoutWalkingACopiedWorkspace(t *testing.T) {
	t.Parallel()
	registry, err := NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	item := Installation{Manifest: peopleIdentificationManifest()}
	dataPath := filepath.Join(registry.extensionRoot(item.Manifest.ID), "data", "records", "profile.json")
	if err := os.MkdirAll(filepath.Dir(dataPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dataPath, []byte(`{"version":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	workspace, err := registry.prepareWorkspace(context.Background(), item, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if workspace != filepath.Dir(filepath.Dir(dataPath)) {
		t.Fatalf("People invocation copied a partitioned store instead of using its journaled root: %s", workspace)
	}
	entries, err := os.ReadDir(filepath.Join(registry.extensionRoot(item.Manifest.ID), "runtime", "workspaces"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("People invocation created O(records) workspace entries: %#v", entries)
	}
}

func TestPeopleIdentificationDurableInvocationPublishesPendingGenerationBeforeBrokerEffects(t *testing.T) {
	t.Parallel()
	registry, err := NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	item := Installation{Manifest: peopleIdentificationManifest(), Digest: strings.Repeat("a", 64),
		State: StateEnabled, UpdatedAt: time.Date(2026, 8, 17, 12, 0, 0, 0, time.UTC)}
	root := registry.extensionRoot(item.Manifest.ID)
	dataPath := filepath.Join(root, "data", "state.json")
	workspace := filepath.Join(root, "data")
	if err := os.MkdirAll(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dataPath, []byte(`{"generation":"pending"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	request := Request{Version: ContractVersion, RequestID: "durable-task", Kind: "task", Name: "analyze-image",
		Payload: json.RawMessage(`{}`)}
	pending := &BrokerRequest{RequestID: "vector-write", Capability: BrokerVectorStoreOwn,
		Operation: "upsert-reference", Payload: json.RawMessage(`{}`)}
	if err := registry.writeDurableInvocation(item, StateEnabled, workspace, "broker-pending", request, pending); err != nil {
		t.Fatal(err)
	}
	visible, err := os.ReadFile(dataPath)
	if err != nil || string(visible) != `{"generation":"pending"}` {
		t.Fatalf("broker could run while the old generation remained visible: %s err=%v", visible, err)
	}
	journal, exists, err := registry.readDurableInvocation(item, StateEnabled)
	if err != nil || !exists || journal.PendingBroker == nil || journal.PendingBroker.RequestID != pending.RequestID {
		t.Fatalf("pending broker continuation was not durable: %#v exists=%v err=%v", journal, exists, err)
	}
	if err := registry.finishDurableInvocation(item); err != nil {
		t.Fatal(err)
	}
	if _, _, err := registry.readDurableInvocation(item, StateEnabled); err != nil {
		t.Fatalf("completed durable invocation left an unreadable journal: %v", err)
	}
}

func TestPeopleIdentificationLifecycleRefusesAnUnresolvedInvocation(t *testing.T) {
	t.Parallel()
	registry, err := NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	item := Installation{Manifest: peopleIdentificationManifest(), Digest: strings.Repeat("b", 64),
		State: StateEnabled, CredentialDigest: strings.Repeat("c", 64),
		GrantedPermissions: []Permission{PermissionTasksRun, PermissionUserData}, UpdatedAt: time.Now().UTC()}
	if err := registry.save([]Installation{item}); err != nil {
		t.Fatal(err)
	}
	data := filepath.Join(registry.extensionRoot(item.Manifest.ID), "data")
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	request := Request{Version: ContractVersion, RequestID: "interrupted-task", Kind: "task",
		Name: "analyze-image", Payload: json.RawMessage(`{}`)}
	pending := &BrokerRequest{RequestID: "pending-vector-write", Capability: BrokerVectorStoreOwn,
		Operation: "upsert-reference", Payload: json.RawMessage(`{}`)}
	if err := registry.writeDurableInvocation(item, StateEnabled, data, "broker-pending", request, pending); err != nil {
		t.Fatal(err)
	}
	if err := registry.Export(context.Background(), item.Manifest.ID, &bytes.Buffer{}); !errors.Is(err, ErrConflict) {
		t.Fatalf("export crossed an unresolved invocation: %v", err)
	}
	if err := registry.ImportOwnedData(context.Background(), item.Manifest.ID, bytes.NewReader(nil)); !errors.Is(err, ErrConflict) {
		t.Fatalf("restore crossed an unresolved invocation: %v", err)
	}
	if err := registry.Uninstall(context.Background(), item.Manifest.ID, false); !errors.Is(err, ErrConflict) {
		t.Fatalf("uninstall discarded an unresolved invocation: %v", err)
	}
}

func peopleIdentificationManifest() Manifest {
	return Manifest{ID: "app.velvetproject.people-identification", Name: "People Identification", Version: "0.1.0-experimental.1",
		ContractRange: ContractVersion, Executable: "people-identification.wasm",
		SensitiveData: true,
		Permissions:   []Permission{PermissionCatalogRead, PermissionEventsRead, PermissionTasksRun, PermissionResourcesWrite, PermissionUserData},
		Events:        []string{"catalog.changed"}, Tasks: []string{"migrate", "analyze-image", "compact", "forget-image",
			"rebuild-model", "record-review", "refresh-image", "resolve-cluster", "seed-identity"},
		Resources:  []string{"admin", "clusters", "evidence", "reviews"},
		Migrations: []Migration{{ID: "20260817090000_initialize_identity_state", Task: "migrate"}},
		RequiredBrokers: []BrokerCapability{BrokerJobSubmit, BrokerMediaSampleRead, BrokerRelationshipProposalWrite,
			BrokerVectorStoreOwn, BrokerFaceInferenceRun, BrokerMetadataEvidenceRead},
		DatabaseRequirements: []DatabaseRequirement{{Driver: "postgres", Feature: "pgvector", Recommended: true},
			{Driver: "sqlite", Feature: "sqlite-vec"}},
		Limits: Limits{TimeoutSeconds: 120, MaxConcurrentTasks: 2, MaxEventRetries: 5,
			MaxStorageBytes: 500 << 30, MaxResponseBytes: 8 << 20}}
}

// face-inference:run and media-sample:read answer only the first-party
// people-identification plugin, whatever another manifest declares.
func TestFaceBrokersAnswerOnlyTheFirstPartyPeopleIdentificationPlugin(t *testing.T) {
	t.Parallel()
	registry, err := NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	broker := &capturingCapabilityBroker{}
	mux := advertisingMux(t, BrokerJobSubmit, BrokerVectorStoreOwn, BrokerRelationshipProposalWrite,
		BrokerMetadataEvidenceRead)
	for _, capability := range []BrokerCapability{BrokerFaceInferenceRun, BrokerMediaSampleRead} {
		if err := mux.Register(capability, Operation("analyze-image", broker.searchBatch)); err != nil {
			t.Fatal(err)
		}
	}
	registry.SetCapabilityMux(mux)
	registry.SetCapabilityAuditRecorder(&capabilityAuditRecorder{})
	registry.SetHostDatabase(DatabaseCapabilities{Driver: "sqlite", Features: []string{"sqlite-vec"}})
	enable := func(origin Origin, manifest Manifest) Installation {
		t.Helper()
		manifest.Migrations = nil
		sum := sha256.Sum256([]byte(manifest.ID))
		digest := hex.EncodeToString(sum[:])
		if _, err := registry.Install(context.Background(), origin, manifest, []byte("wasm"), digest); err != nil {
			t.Fatalf("install %s: %v", manifest.ID, err)
		}
		if _, _, err := registry.Activate(context.Background(), manifest.ID, digest, manifest.Permissions); err != nil {
			t.Fatalf("activate %s: %v", manifest.ID, err)
		}
		item, err := registry.CompleteActivation(context.Background(), manifest.ID)
		if err != nil {
			t.Fatalf("complete %s: %v", manifest.ID, err)
		}
		return item
	}
	call := func(item Installation, capability BrokerCapability) error {
		_, err := registry.runCapabilityBroker(context.Background(), item, &BrokerRequest{RequestID: "face-1",
			Capability: capability, Operation: "analyze-image", Payload: json.RawMessage(`{"queries":[]}`)})
		return err
	}
	firstParty := enable(testOrigin, peopleIdentificationManifest())
	imposter := peopleIdentificationManifest()
	imposter.ID = "org.example.face-scanner"
	thirdParty := enable(ThirdPartyOrigin("community"), imposter)
	for _, capability := range []BrokerCapability{BrokerFaceInferenceRun, BrokerMediaSampleRead} {
		if !containsBroker(thirdParty.Manifest.RequiredBrokers, capability) {
			t.Fatalf("fixture does not declare %s", capability)
		}
		if err := call(thirdParty, capability); !errors.Is(err, ErrBrokerDenied) {
			t.Fatalf("third-party %s: %v", capability, err)
		}
		if err := call(firstParty, capability); err != nil {
			t.Fatalf("first-party %s: %v", capability, err)
		}
	}
}
