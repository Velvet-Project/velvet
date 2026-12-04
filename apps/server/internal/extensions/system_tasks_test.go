package extensions

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/releases"
	"github.com/Velvet-Project/velvet-server/internal/userdata"
)

// The generic task path (InvokeCapability: the administrator task route and
// the extension task job runner) must not deliver a system-only task to the
// plugin for anyone but Core's own system actor. Core refuses before the
// runner and records the refusal like the catalog's other pre-runner
// failures.

func releaseScheduleWirePath(registry *Registry) string {
	return filepath.Join(registry.extensionRoot(UserDataPluginID), "data", "release-wire.json")
}

// taskRunningReleaseHost is the user-data provider as the reference package
// installs it: granted tasks:run (for its migration task) beside
// user-data:store, so the generic task path's permission check passes and
// only the actor rule stands between an account and release-schedule.
func taskRunningReleaseHost(t *testing.T) (*userDataTestHost, *recordingUserDataAudit) {
	t.Helper()
	base, err := NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	host := userDataCatalogFor(base)
	host.SetUserDataTimeout(successDeadline(userdata.DefaultTimeout))
	audit := &recordingUserDataAudit{}
	base.SetCapabilityAuditRecorder(audit)
	host.catalog.SetAuditRecorder(audit)
	manifest := releaseUserDataManifest([]string{userdata.ContractV1}, []string{releases.Contract}, []string{userdata.ReleaseScheduleTask})
	manifest.Permissions = []Permission{PermissionTasksRun, PermissionUserData}
	installReleaseFixture(t, base, manifest, manifest.Permissions)
	return host, audit
}

func TestNonSystemActorsCannotInvokeReleaseScheduleThroughTheGenericTaskPath(t *testing.T) {
	t.Parallel()
	host, audit := taskRunningReleaseHost(t)
	at := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC).Format(time.RFC3339)
	for _, test := range []struct {
		name, subject, account, role, operation string
		payload                                 map[string]any
	}{
		{"administrator due", releaseAuditSubject, releaseAuditSubject, "admin", "due",
			map[string]any{"operation": "due", "at": at}},
		{"user due", releaseAuditSubject, releaseAuditSubject, "user", "due",
			map[string]any{"operation": "due", "at": at}},
		{"administrator forged completion", releaseAuditSubject, releaseAuditSubject, "admin", "complete",
			map[string]any{"operation": "complete", "at": at, "job": map[string]any{"actorId": "victim", "followId": "follow-1",
				"sourceActorId": "ActorA", "lease": "lease-1"}, "result": map[string]any{"outcome": "ok", "items": []any{}}}},
		{"unknown operation", releaseAuditSubject, "", "admin", "invalid",
			map[string]any{"operation": "drop table alice"}},
		{"no actor", "", "", "", "due",
			map[string]any{"operation": "due", "at": at}},
		{"another extension's system actor", "system:extension:app.velvetproject.other", "", "system", "due",
			map[string]any{"operation": "due", "at": at}},
	} {
		t.Run(test.name, func(t *testing.T) {
			scriptRelease(t, host.Registry, UserDataPluginID, map[string]any{"ok": true,
				"answer": map[string]any{"contract": releases.Contract, "job": nil}})
			payload, err := json.Marshal(test.payload)
			if err != nil {
				t.Fatal(err)
			}
			_, err = host.Registry.InvokeCapability(context.Background(), UserDataPluginID, "task", userdata.ReleaseScheduleTask,
				Invocation{Method: "POST", Subject: test.subject, AccountSubject: test.account, Role: test.role, Payload: payload})
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("want Core to refuse the call as invalid, got %v", err)
			}
			if _, err := os.Stat(releaseScheduleWirePath(host.Registry)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("a non-system release-schedule call reached the plugin: %v", err)
			}
			assertOneReleaseAudit(t, audit, UserDataPluginID, userdata.ReleaseScheduleTask, test.operation, "rejected")
		})
	}
}

func TestTheSystemActorStillReachesReleaseSchedule(t *testing.T) {
	host, audit := taskRunningReleaseHost(t)
	answer := map[string]any{"ok": true, "answer": map[string]any{"contract": releases.Contract, "job": nil}}

	t.Run("host scheduler through the catalog", func(t *testing.T) {
		scriptRelease(t, host.Registry, UserDataPluginID, answer)
		job, err := releaseFollowingFor(host).TakeDueReleaseCheck(context.Background(), time.Now())
		if err != nil || job != nil {
			t.Fatalf("want no due job, got %#v %v", job, err)
		}
		if _, err := os.Stat(releaseScheduleWirePath(host.Registry)); err != nil {
			t.Fatalf("the scheduler did not reach the plugin: %v", err)
		}
		assertOneReleaseAudit(t, audit, UserDataPluginID, userdata.ReleaseScheduleTask, "due", "completed")
	})
	t.Run("extension's own system actor through the generic path", func(t *testing.T) {
		scriptRelease(t, host.Registry, UserDataPluginID, answer)
		response, err := host.Registry.InvokeCapability(context.Background(), UserDataPluginID, "task", userdata.ReleaseScheduleTask,
			Invocation{Method: "PUT", Subject: "system:extension:" + UserDataPluginID, Role: "system",
				Payload: json.RawMessage(`{"operation":"due","at":"2026-11-06T12:00:00Z","contract":"release-following.v1"}`)})
		if err != nil || !response.OK {
			t.Fatalf("want the system actor's call delivered, got %#v %v", response, err)
		}
		if _, err := os.Stat(releaseScheduleWirePath(host.Registry)); err != nil {
			t.Fatalf("the system actor did not reach the plugin: %v", err)
		}
		if events := audit.take(); len(events) != 0 {
			t.Fatalf("a delivered generic task call recorded a refusal: %#v", events)
		}
	})
}
