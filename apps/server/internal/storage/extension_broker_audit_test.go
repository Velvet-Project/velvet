package storage_test

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/extensionbroker"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestExtensionBrokerAuditUsesDurableRedactedAuthorizationLog(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatalf("open storage: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	event := extensionbroker.AuditEvent{ContractVersion: extensionbroker.ContractVersion,
		ExtensionID: "app.velvetproject.metadata.tmdb", RequestID: "request-1", Method: "GET",
		Host: "api.themoviedb.org", Outcome: "completed", StatusCode: 200, OccurredAt: time.Now().UTC()}
	if err := database.RecordExtensionBrokerAudit(ctx, event); err != nil {
		t.Fatalf("record broker audit: %v", err)
	}
	events, err := database.ListAuthorizationAuditEvents(ctx, 10)
	if err != nil {
		t.Fatalf("list authorization audit: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("unexpected audit count: %d", len(events))
	}
	got := events[0]
	if got.ActorKind != "extension" || got.ActorRole != "extension" || got.RequestID != "request-1" ||
		got.Action != "extension.http.get.api.themoviedb.org.status-200" || got.Outcome != "completed" {
		t.Fatalf("unexpected redacted broker audit: %#v", got)
	}
	serialized := got.ActorSubjectDigest + got.Action + got.Outcome + got.RequestID
	if strings.Contains(serialized, "app.velvetproject.metadata.tmdb") || strings.Contains(serialized, "provider-secret") ||
		strings.Contains(serialized, "/3/movie") {
		t.Fatalf("broker audit exposed extension identity, credential, or URL path: %#v", got)
	}
}

func TestExtensionBrokerAuditRejectsUntrustedFields(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatalf("open storage: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	err = database.RecordExtensionBrokerAudit(ctx, extensionbroker.AuditEvent{ContractVersion: extensionbroker.ContractVersion,
		ExtensionID: "app.velvetproject.metadata.tmdb", RequestID: "request-1", Method: "GET",
		Host: "api.themoviedb.org\nprovider-secret", Outcome: "completed", StatusCode: 200})
	if err == nil {
		t.Fatal("malformed broker audit was accepted")
	}
}

func TestExtensionBrokerAuditAcceptsPathFreeCapabilityOperations(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatalf("open storage: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	for _, outcome := range []string{"attempted", "completed", "deadline_exceeded", "response_too_large"} {
		event := extensionbroker.AuditEvent{ContractVersion: extensionbroker.ContractVersion,
			ExtensionID: "app.velvetproject.people-identification", RequestID: "request-" + outcome,
			Method: "search-batch", Host: "vector-store:own", Outcome: outcome, OccurredAt: time.Now().UTC()}
		if err := database.RecordExtensionBrokerAudit(ctx, event); err != nil {
			t.Fatalf("record %s capability audit: %v", outcome, err)
		}
	}
	events, err := database.ListAuthorizationAuditEvents(ctx, 10)
	if err != nil || len(events) != 4 {
		t.Fatalf("list capability audits: count=%d err=%v", len(events), err)
	}
	for _, event := range events {
		if event.Action != "extension.capability.vector-store:own.search-batch" {
			t.Fatalf("unexpected capability action: %#v", event)
		}
	}
}

// Release follow-state, schedule and source invocations audit as path-free
// capability operations. Every surface, operation and outcome the extensions
// registry emits must be durable and keep its identity hashed.
func TestExtensionBrokerAuditAcceptsReleaseInvocations(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := storage.Open(ctx, storagetest.Config(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	type invocation struct{ extension, surface, operation string }
	invocations := []invocation{
		{"app.velvetproject.user-data", "release-following", "get"},
		{"app.velvetproject.user-data", "release-following", "follow"},
		{"app.velvetproject.user-data", "release-following", "unfollow"},
		{"app.velvetproject.user-data", "release-following", "state"},
		{"app.velvetproject.user-data", "release-following", "erase"},
		{"app.velvetproject.user-data", "release-following", "invalid"},
		{"app.velvetproject.user-data", "release-schedule", "due"},
		{"app.velvetproject.user-data", "release-schedule", "complete"},
		{"app.velvetproject.user-data", "release-schedule", "invalid"},
		{"app.velvetproject.metadata.javdb", "performer-releases", "fetch"},
	}
	outcomes := []string{"completed", "denied", "rejected", "failed", "deadline_exceeded"}
	want := map[string]bool{}
	for i, call := range invocations {
		for j, outcome := range outcomes {
			event := extensionbroker.AuditEvent{ContractVersion: extensionbroker.ContractVersion,
				ExtensionID: call.extension, RequestID: "user-data-" + strconv.Itoa(i*len(outcomes)+j),
				Method: call.operation, Host: call.surface, Outcome: outcome, OccurredAt: time.Now().UTC()}
			if err := database.RecordExtensionBrokerAudit(ctx, event); err != nil {
				t.Fatalf("record %s %s %s: %v", call.surface, call.operation, outcome, err)
			}
			want["extension.capability."+call.surface+"."+call.operation+"/"+outcome] = true
		}
	}
	events, err := database.ListAuthorizationAuditEvents(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != len(want) {
		t.Fatalf("want %d release audits, got %d", len(want), len(events))
	}
	for _, event := range events {
		if !want[event.Action+"/"+event.Outcome] || event.ActorKind != "extension" ||
			strings.Contains(event.ActorSubjectDigest, "app.velvet") {
			t.Fatalf("unexpected release audit: %#v", event)
		}
	}
}
