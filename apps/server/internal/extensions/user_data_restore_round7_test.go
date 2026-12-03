package extensions

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// errRestoreStillWaiting marks a restore that had not answered within the
// window it was given.
var errRestoreStillWaiting = errors.New("the restore is still waiting")

// A migration publishes its data and records itself in the ledger in one
// hold of the workspace lock, and a restore is refused while the
// installation is migrating. The barrier is migrationPublishedHook, which
// runs after the migration's data is published and before its ledger entry
// is written: a restore attempted exactly there is refused at once, before it
// reads its upload, and the migrated data and the ledger entry both survive.
func TestARestoreCannotLandBetweenAMigrationAndItsLedgerEntry(t *testing.T) {
	registry := restorableUserDataProvider(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	writeOwned(t, registry.Registry, "record-migrations", "")
	items, err := registry.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	manifest := items[findInstallation(items, UserDataPluginID)].Manifest
	manifest.Version = "2.0.0"
	manifest.Tasks = append(slices.Clone(manifest.Tasks), "migrate")
	manifest.Permissions = append(slices.Clone(manifest.Permissions), PermissionTasksRun)
	migration := "20261112100000_reshape_user_data"
	manifest.Migrations = []Migration{{ID: migration, Task: "migrate"}}
	digest := strings.Repeat("b", 64)
	if _, err := registry.Upgrade(ctx, testOrigin, manifest, buildExampleWASM(t, "home-rails-fake"), digest); err != nil {
		t.Fatal(err)
	}

	restored := make(chan error, 1)
	outcome := errRestoreStillWaiting
	attempted := false
	// The upload is not held back: a restore that is let through would run to
	// publication inside the window.
	upload := newGatedUpload(ownedArchive(t, map[string]string{"data/home-rails/actor.json": "pre-migration backup"}))
	close(upload.release)
	migrationPublishedHook = func(id, migrationID string) {
		if id != UserDataPluginID || attempted {
			return
		}
		attempted = true
		if got := readOwned(registry.Registry, "migrations-done/"+migrationID); got != "migrated" {
			t.Errorf("the hook ran before the migration published: %q", got)
		}
		go func() { restored <- registry.ImportOwnedData(ctx, UserDataPluginID, upload) }()
		select {
		case outcome = <-restored:
		case <-time.After(heldAccountWindow):
		}
	}
	defer func() { migrationPublishedHook = func(string, string) {} }()
	approved, err := registry.Approve(ctx, UserDataPluginID, digest, []Permission{PermissionUserData, PermissionTasksRun})
	if errors.Is(outcome, errRestoreStillWaiting) && attempted {
		outcome = <-restored
		t.Errorf("the restore was not refused at once; it waited and then answered %v", outcome)
	}
	if err != nil || !slices.Contains(approved.AppliedMigrations, migration) {
		t.Fatalf("the migration: %#v %v", approved.AppliedMigrations, err)
	}
	if !attempted || !errors.Is(outcome, ErrExtensionMigrating) {
		t.Fatalf("a restore between a migration's publish and its ledger entry: attempted %v, %v", attempted, outcome)
	}
	if upload.once.Load() {
		t.Error("the refused restore read its upload")
	}
	if got := readOwned(registry.Registry, "migrations-done/"+migration); got != "migrated" {
		t.Fatalf("the migrated data was replaced: %q", got)
	}
	if got := readOwned(registry.Registry, "home-rails/actor.json"); got == "pre-migration backup" {
		t.Fatal("the pre-migration backup was published")
	}
	assertNoRestoreLeftovers(t, registry.Registry)
}
