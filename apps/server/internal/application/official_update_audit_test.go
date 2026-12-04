package application

import (
	"context"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/pluginsources"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

type recordingAuditStore struct {
	events []storage.RecordAuthorizationAuditEventParams
}

func (store *recordingAuditStore) RecordAuthorizationAuditEvent(_ context.Context,
	params storage.RecordAuthorizationAuditEventParams) (storage.AuthorizationAuditEvent, error) {
	store.events = append(store.events, params)
	return storage.AuthorizationAuditEvent{}, nil
}

func TestOfficialUpdateAuditRecordsTheScheduledSystemAction(t *testing.T) {
	store := &recordingAuditStore{}
	audit := officialUpdateAudit(store)
	audit(context.Background(), pluginsources.OfficialUpdateResult{ExtensionID: "app.example.plugin",
		FromVersion: "1.0.0", ToVersion: "1.1.0", Outcome: pluginsources.BundledUpgraded})
	long := strings.Repeat("a", 300)
	audit(context.Background(), pluginsources.OfficialUpdateResult{ExtensionID: long, ToVersion: "1.0.0",
		Outcome: pluginsources.OfficialDisabledRevoked})
	if len(store.events) != 2 {
		t.Fatalf("events = %d, want 2", len(store.events))
	}
	first := store.events[0]
	if first.Action != "plugin.official_update" || first.ActorKind != "system" || first.ActorRole != "system" ||
		first.RequestID != "scheduled" || first.Target != "app.example.plugin@1.1.0" ||
		first.Outcome != string(pluginsources.BundledUpgraded) {
		t.Fatalf("unexpected audit event: %#v", first)
	}
	if got := store.events[1]; len(got.Target) != 255 || got.Outcome != "disabled_revoked" {
		t.Fatalf("target length %d outcome %q, want 255 and disabled_revoked", len(got.Target), got.Outcome)
	}
}
