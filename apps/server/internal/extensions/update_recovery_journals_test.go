package extensions

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// A stop after the replacement was committed and
// before the old runtime was revoked recovers to disabled at the new version;
// the old credential never verifies again, before or after Retry update.
func TestAStopAfterTheReplacementCommitsBeforeRevocationIsRetryable(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	registry := installedForUpdate(t, root)
	oldCredential, err := registry.runtimeCredential(ctx, UserDataPluginID)
	if err != nil {
		t.Fatal(err)
	}
	upgradeRevokeHook = func(string) error { runtime.Goexit(); return nil }
	t.Cleanup(func() { upgradeRevokeHook = nil })
	done := make(chan struct{})
	go func() { defer close(done); _, _ = applyUpdate(ctx, t, registry); t.Error("ran past crash") }()
	<-done
	upgradeRevokeHook = nil
	registry = restart(t, root)
	assertFailedAtNew(t, registry, UpdateInterrupted)
	if registry.VerifyCredential(ctx, UserDataPluginID, oldCredential, PermissionTasksRun) {
		t.Fatal("old credential remains valid")
	}
	assertRetried(t, registry, StateEnabled, []string{migrationA.ID, migrationB.ID})
	if registry.VerifyCredential(ctx, UserDataPluginID, oldCredential, PermissionTasksRun) {
		t.Fatal("old credential became valid after retry")
	}
}

// When the registry write that commits the
// replacement fails, the old version keeps running with its credential.
func TestAFailedReplacementWriteKeepsTheOldCredential(t *testing.T) {
	ctx := context.Background()
	registry := installedForUpdate(t, t.TempDir())
	oldCredential, err := registry.runtimeCredential(ctx, UserDataPluginID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(registry.root, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(registry.root, 0700) })
	_, err = registry.Upgrade(ctx, testOrigin, updateManifest("0.2.0"), buildExampleWASM(t, "home-rails-fake"), updateDigest("0.2.0"))
	if err == nil {
		t.Fatal("save was not prevented")
	}
	t.Logf("upgrade failure: %v", err)
	if err := os.Chmod(registry.root, 0700); err != nil {
		t.Fatal(err)
	}
	assertUntouched(t, registry)
	if !registry.VerifyCredential(ctx, UserDataPluginID, oldCredential, PermissionTasksRun) {
		t.Fatal("old credential invalidated before replacement committed")
	}
	if credential, err := registry.runtimeCredential(ctx, UserDataPluginID); err != nil || credential != oldCredential {
		t.Fatalf("old runtime credential was removed: %v", err)
	}
}

// A protected restore's journal owns
// previous-data across startup recovery and an upgrade; its own recovery
// decides which store survives, in every phase.
func TestAProtectedRestoreKeepsItsBackupAcrossAnUpgrade(t *testing.T) {
	for _, phase := range []string{"prepared", "workspace-published", "committed"} {
		t.Run(phase, func(t *testing.T) {
			ctx := context.Background()
			registry, manifest := activatedUserDataExtension(t)
			item := onlyInstallation(t, registry)
			root := registry.extensionRoot(manifest.ID)
			old := filepath.Join(root, "data", "review-sentinel")
			if err := os.WriteFile(old, []byte("original"), 0600); err != nil {
				t.Fatal(err)
			}
			broker := &transferableCapabilityBroker{snapshot: []byte(`{"state":"original"}`)}
			registry.SetCapabilityMux(dataOwnerMux(t, broker))
			if err := registry.beginProtectedRestore(ctx, item, broker); err != nil {
				t.Fatal(err)
			}
			runtimeRoot := filepath.Join(root, "runtime")
			workspace, err := os.MkdirTemp(runtimeRoot, "review-new-")
			if err != nil {
				t.Fatal(err)
			}
			if phase != "prepared" {
				if err := registry.stageProtectedWorkspace(ctx, item, workspace); err != nil {
					t.Fatal(err)
				}
				broker.snapshot = []byte(`{"state":"new"}`)
			}
			if phase == "committed" {
				journal, _ := registry.protectedRestorePaths(manifest.ID)
				if err := registry.writeProtectedRestoreJournal(journal, "committed"); err != nil {
					t.Fatal(err)
				}
			}
			registry.RecoverInterruptedUpdates(ctx)
			manifest.Version = "2.0.0"
			if _, err := registry.Upgrade(ctx, testOrigin, manifest, []byte("package"), updateDigest("protected-new")); err != nil {
				t.Fatal(err)
			}
			// The protected journal is still responsible for deciding which store survives.
			if pending, err := registry.protectedRestorePending(manifest.ID); err != nil || !pending {
				t.Fatalf("journal lost: %v", err)
			}
			if err := registry.recoverProtectedRestore(ctx, onlyInstallation(t, registry)); err != nil {
				t.Fatal(err)
			}
			value, err := os.ReadFile(old)
			if phase == "committed" {
				if !errors.Is(err, os.ErrNotExist) || string(broker.snapshot) != `{"state":"new"}` {
					t.Fatalf("committed empty restore changed: %s %s %v", value, broker.snapshot, err)
				}
			} else if err != nil || string(value) != "original" || string(broker.snapshot) != `{"state":"original"}` {
				t.Fatalf("rollback mixed state: %s %s %v", value, broker.snapshot, err)
			}
		})
	}
}

// Startup recovery does not touch a freshly
// installed plugin's empty store.
func TestStartupLeavesAFreshEmptyStoreEmpty(t *testing.T) {
	ctx := context.Background()
	registry, err := NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	manifest := testManifest()
	manifest.Events, manifest.Tasks, manifest.Routes, manifest.Resources = nil, nil, nil, nil
	manifest.Permissions = []Permission{PermissionCatalogRead}
	digest := updateDigest("fresh")
	if _, err := registry.Install(ctx, testOrigin, manifest, []byte("package"), digest); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Approve(ctx, manifest.ID, digest, manifest.Permissions); err != nil {
		t.Fatal(err)
	}
	registry.RecoverInterruptedUpdates(ctx)
	entries, err := os.ReadDir(filepath.Join(registry.extensionRoot(manifest.ID), "data"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("fresh data changed: %v %v", entries, err)
	}
}

// A durable continuation intentionally published
// an empty store, kept the old one in previous-data and persisted a committed
// broker result (phase resume). After a crash, startup recovery must leave
// previous-data to the invocation journal: the continuation completes on the
// empty store and the deleted records stay deleted, with or without startup
// recovery running first.
func TestStartupKeepsAStoreADurableContinuationEmptied(t *testing.T) {
	for _, startup := range []bool{false, true} {
		name := "without-startup-recovery"
		if startup {
			name = "with-startup-recovery"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			registry, err := NewRegistry(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			manifest := testManifest()
			manifest.ID = peopleIdentificationExtensionID
			manifest.Events, manifest.Routes, manifest.Resources = nil, nil, nil
			manifest.Tasks = []string{"healthy"}
			manifest.Permissions = []Permission{PermissionTasksRun}
			digest := updateDigest("durable")
			if _, err := registry.Install(ctx, testOrigin, manifest, buildTestGuest(t, "abort-guest"), digest); err != nil {
				t.Fatal(err)
			}
			item, credential, err := registry.Activate(ctx, manifest.ID, digest, manifest.Permissions)
			if err != nil {
				t.Fatal(err)
			}
			item, err = registry.CompleteActivation(ctx, manifest.ID)
			if err != nil {
				t.Fatal(err)
			}
			root := registry.extensionRoot(manifest.ID)
			sentinel := filepath.Join(root, "data", "intentionally-deleted")
			if err := os.WriteFile(sentinel, []byte("old store"), 0600); err != nil {
				t.Fatal(err)
			}
			// Legacy copy-on-write continuation: the guest intentionally cleared its
			// store, Core published it and persisted a successful broker result.
			workspace, err := os.MkdirTemp(filepath.Join(root, "runtime"), "legacy-")
			if err != nil {
				t.Fatal(err)
			}
			if err := registry.stageDurableInvocation(ctx, item, workspace); err != nil {
				t.Fatal(err)
			}
			request := Request{Version: ContractVersion, RequestID: "legacy-resume", Kind: "task", Name: "healthy", Payload: json.RawMessage(`{}`), BrokerResult: &BrokerResult{RequestID: "committed", Payload: json.RawMessage(`{}`)}}
			if err := registry.writeDurableInvocation(item, StateEnabled, workspace, "resume", request, nil); err != nil {
				t.Fatal(err)
			}
			registry, err = NewRegistry(registry.root)
			if err != nil {
				t.Fatal(err)
			}
			if startup {
				registry.RecoverInterruptedUpdates(ctx)
			}
			response, err := NewRunner(registry).Invoke(ctx, manifest.ID, credential, PermissionTasksRun, Request{Version: ContractVersion, RequestID: "next-call", Kind: "task", Name: "healthy", Payload: json.RawMessage(`{}`)})
			if err != nil || !response.OK {
				t.Fatalf("resume failed: %+v %v", response, err)
			}
			if _, err := os.Stat(registry.durableInvocationPath(manifest.ID)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("resume did not finish: %v", err)
			}
			if value, err := os.ReadFile(sentinel); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("startup resurrected intentionally deleted data after committed broker result: %q (%v)", value, err)
			}
		})
	}
}
