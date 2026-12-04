package extensions

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// A subscriber that stops accepting events cannot consume the host's disk
// without bound, and its failure cannot stop an independent subscription.
func TestFullEventSubscriberKeepsHealthyFanoutMoving(t *testing.T) {
	t.Parallel()
	registry, err := NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	module := testWASM(t)
	digest := hex.EncodeToString(make([]byte, sha256.Size))
	const stalled = "app.velvetproject.stalled-events"
	const healthy = "app.velvetproject.healthy-events"
	install := func(id string) {
		t.Helper()
		manifest := testManifest()
		manifest.ID = id
		manifest.Name = id
		if id == stalled {
			manifest.Limits.MaxStorageBytes = 0
			manifest.Limits.MaxEventRetries = 0
		} else {
			manifest.Limits.MaxStorageBytes = 64 << 20
		}
		if _, err := registry.Install(context.Background(), testOrigin, manifest, module, digest); err != nil {
			t.Fatal(err)
		}
		if _, _, err := registry.Activate(context.Background(), id, digest, []Permission{PermissionEventsRead, PermissionUserData}); err != nil {
			t.Fatal(err)
		}
		if _, err := registry.CompleteActivation(context.Background(), id); err != nil {
			t.Fatal(err)
		}
	}
	install(stalled)
	largePayload, _ := json.Marshal(map[string]string{"blob": strings.Repeat("x", 900<<10)})
	now := time.Now().UTC()
	for sequence := int64(1); sequence <= 40; sequence++ {
		if sequence == 37 {
			install(healthy)
		}
		event := Event{ID: "large-event-" + strconv.FormatInt(sequence, 10), Type: "catalog.changed", Origin: "core",
			Transaction: "tx-" + strconv.FormatInt(sequence, 10), OrderingKey: "scene-1", Sequence: sequence,
			OccurredAt: now, Payload: largePayload}
		if err := registry.PublishCommitted(context.Background(), event); err != nil {
			t.Fatalf("publish %d: %v", sequence, err)
		}
		if sequence == 1 {
			if delivered, err := registry.DeliverEvents(context.Background(), stalled); err != nil || delivered != 0 {
				t.Fatalf("failing subscriber did not dead-letter first event: %d %v", delivered, err)
			}
		}
	}
	var retained int64
	for _, bucket := range []string{"pending", "dead"} {
		entries, err := os.ReadDir(filepath.Join(registry.extensionRoot(stalled), "runtime", "events", bucket))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			info, err := entry.Info()
			if err != nil {
				t.Fatal(err)
			}
			retained += info.Size()
		}
	}
	if retained > 32<<20 {
		t.Fatalf("stalled subscriber retained %d event bytes, above the 32 MiB ceiling", retained)
	}
	if delivered, err := registry.DeliverEvents(context.Background(), healthy); err != nil || delivered != 4 {
		t.Fatalf("healthy subscriber did not receive event: %d %v", delivered, err)
	}
	items, err := registry.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	gap := items[findInstallation(items, stalled)].EventQueueGap
	if gap == nil || !gap.active() || gap.FirstSequence != 37 || gap.LastSkippedSequence != 40 ||
		gap.Reason != "retained_bytes" || gap.DeadCount != 1 {
		t.Fatalf("missing durable event gap: %+v", gap)
	}
	restarted, err := NewRegistry(registry.root)
	if err != nil {
		t.Fatal(err)
	}
	items, err = restarted.List(context.Background())
	if err != nil || items[findInstallation(items, stalled)].EventQueueGap.FirstEventDigest != gap.FirstEventDigest {
		t.Fatalf("event gap did not survive restart: %+v %v", items, err)
	}
	if delivered, err := restarted.DeliverEvents(context.Background(), stalled); err != nil || delivered != 0 {
		t.Fatalf("quarantined subscriber was invoked: %d %v", delivered, err)
	}
	if _, err := restarted.ResolveEventQueueGap(context.Background(), stalled, gap.FirstEventDigest, false); err == nil {
		t.Fatal("event gap cleared without explicit acknowledgment")
	}
	resolved, err := restarted.ResolveEventQueueGap(context.Background(), stalled, gap.FirstEventDigest, true)
	if err != nil || resolved.EventQueueGap == nil || resolved.EventQueueGap.ResolvedAt == nil {
		t.Fatalf("event gap resolution failed: %+v %v", resolved.EventQueueGap, err)
	}
	if resolved.EventQueueGap.DiscardedPending == 0 || resolved.EventQueueGap.DiscardedDead != 1 {
		t.Fatalf("discard receipt did not preserve pending and dead counts: %+v", resolved.EventQueueGap)
	}
	if usage, err := restarted.eventQueueUsage(stalled); err != nil || usage.pending+usage.dead != 0 {
		t.Fatalf("event gap resolution left queue files: %+v %v", usage, err)
	}
	if _, err := restarted.ResolveEventQueueGap(context.Background(), stalled, gap.FirstEventDigest, true); err != nil {
		t.Fatalf("exact recovery retry was not idempotent: %v", err)
	}
	// The SQL outbox can retry a skipped event after the gap is resolved if
	// marking that row dispatched failed. Resolution must not resurrect it.
	replayed := Event{ID: "large-event-40", Type: "catalog.changed", Origin: "core", Transaction: "tx-40",
		OrderingKey: "scene-1", Sequence: 40, OccurredAt: now, Payload: largePayload}
	if err := restarted.PublishCommitted(context.Background(), replayed); err != nil {
		t.Fatalf("retry skipped outbox row: %v", err)
	}
	if usage, err := restarted.eventQueueUsage(stalled); err != nil || usage.pending+usage.dead != 0 {
		t.Fatalf("retry resurrected acknowledged lost event: %+v %v", usage, err)
	}
	fresh := replayed
	fresh.ID, fresh.Transaction, fresh.Sequence, fresh.Payload = "new-after-resolution", "tx-41", 41,
		json.RawMessage(`{"value":41}`)
	if err := restarted.PublishCommitted(context.Background(), fresh); err != nil {
		t.Fatalf("future event after resolution: %v", err)
	}
	if usage, err := restarted.eventQueueUsage(stalled); err != nil || usage.pending != 1 {
		t.Fatalf("future event was not queued: %+v %v", usage, err)
	}
}

func TestRestartedSubscriberQuarantinesAtEventFileCount(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	registry, err := NewRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	manifest := testManifest()
	item := Installation{Manifest: manifest, State: StateEnabled, GrantedPermissions: []Permission{PermissionEventsRead}}
	if err := registry.save([]Installation{item}); err != nil {
		t.Fatal(err)
	}
	directory := filepath.Join(registry.extensionRoot(manifest.ID), "runtime", "events", "pending")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for sequence := int64(1); sequence <= maximumEventQueueFiles; sequence++ {
		delivery := EventDelivery{Event: Event{ID: "existing-" + strconv.FormatInt(sequence, 10),
			Type: "catalog.changed", Origin: "core", Transaction: "existing", OrderingKey: "scene-1",
			Sequence: sequence, OccurredAt: now, Payload: json.RawMessage(`{}`)}, NextAttempt: now}
		payload, _ := json.Marshal(delivery)
		if err := os.WriteFile(filepath.Join(directory, strconv.FormatInt(sequence, 10)+".json"), payload, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	restarted, err := NewRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	event := Event{ID: "next", Type: "catalog.changed", Origin: "core", Transaction: "next",
		OrderingKey: "scene-1", Sequence: maximumEventQueueFiles + 1,
		OccurredAt: now, Payload: json.RawMessage(`{}`)}
	if err := restarted.PublishCommitted(context.Background(), event); err != nil {
		t.Fatal(err)
	}
	items, err := restarted.List(context.Background())
	if err != nil || len(items) != 1 || items[0].EventQueueGap == nil ||
		items[0].EventQueueGap.Reason != "retained_count" || items[0].EventQueueGap.LastSkippedSequence != event.Sequence {
		t.Fatalf("restart did not enforce event file ceiling: %+v %v", items, err)
	}
	if entries, err := os.ReadDir(directory); err != nil || len(entries) != maximumEventQueueFiles {
		t.Fatalf("restart admitted another event file: %d %v", len(entries), err)
	}
}
