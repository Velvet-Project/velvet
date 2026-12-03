package extensions

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/userdata"
)

// gatedUpload is a restore upload that blocks on its first read until
// released, then delivers the archive. started closes once the restore is
// reading it, which is after the restore took its snapshot.
type gatedUpload struct {
	archive *bytes.Reader
	started chan struct{}
	release chan struct{}
	once    atomic.Bool
}

func newGatedUpload(archive *bytes.Reader) *gatedUpload {
	return &gatedUpload{archive: archive, started: make(chan struct{}), release: make(chan struct{})}
}

func (upload *gatedUpload) Read(buffer []byte) (int, error) {
	if upload.once.CompareAndSwap(false, true) {
		close(upload.started)
		<-upload.release
	}
	return upload.archive.Read(buffer)
}

// restoreDuringUpload starts a restore of the user-data plugin's owned data
// from upload and returns its result channel once the restore is reading it.
func restoreDuringUpload(ctx context.Context, registry *Registry, upload *gatedUpload) <-chan error {
	restored := make(chan error, 1)
	go func() { restored <- registry.ImportOwnedData(ctx, UserDataPluginID, upload) }()
	<-upload.started
	return restored
}

// assertNoRestoreLeftovers checks that a refused restore left neither its
// spooled upload nor its workspace behind.
func assertNoRestoreLeftovers(t *testing.T, registry *Registry) {
	t.Helper()
	runtime := filepath.Join(registry.extensionRoot(UserDataPluginID), "runtime")
	for _, pattern := range []string{".restore-*.zip", filepath.Join("workspaces", "restore-*")} {
		matches, err := filepath.Glob(filepath.Join(runtime, pattern))
		if err != nil || len(matches) != 0 {
			t.Fatalf("a refused restore left %v behind: %v", matches, err)
		}
	}
}

// An upgrade approved and migrated while a restore's upload is being read
// refuses the restore: publishing it would replace the new version's migrated
// data with the old version's backup, and the migration, already in the
// ledger, would not run again. Nothing is published and the spooled upload
// is removed.
func TestAnUpgradeDuringTheUploadRefusesTheRestore(t *testing.T) {
	registry := restorableUserDataProvider(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	upload := newGatedUpload(ownedArchive(t, map[string]string{"data/home-rails/actor.json": "version 1 backup"}))
	restored := restoreDuringUpload(ctx, registry.Registry, upload)

	items, err := registry.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	manifest := items[findInstallation(items, UserDataPluginID)].Manifest
	manifest.Version = "2.0.0"
	manifest.Tasks = append(slices.Clone(manifest.Tasks), "migrate")
	manifest.Permissions = append(slices.Clone(manifest.Permissions), PermissionTasksRun)
	manifest.Migrations = []Migration{{ID: "20261112090000_reshape_user_data", Task: "migrate"}}
	digest := strings.Repeat("a", 64)
	if _, err := registry.Upgrade(ctx, testOrigin, manifest, buildExampleWASM(t, "home-rails-fake"), digest); err != nil {
		t.Fatal(err)
	}
	upgraded, err := registry.Approve(ctx, UserDataPluginID, digest, []Permission{PermissionUserData, PermissionTasksRun})
	if err != nil || !slices.Contains(upgraded.AppliedMigrations, manifest.Migrations[0].ID) ||
		upgraded.Manifest.Limits.MaxStorageBytes != items[0].Manifest.Limits.MaxStorageBytes {
		t.Fatalf("the upgrade: %#v %v", upgraded, err)
	}
	// What the version 2 migration wrote.
	writeOwned(t, registry.Registry, "home-rails/actor.json", "version 2 migrated")

	close(upload.release)
	if err := <-restored; !errors.Is(err, ErrChangedDuringRestore) {
		t.Fatalf("a restore across an upgrade: %v", err)
	}
	if got := readOwned(registry.Registry, "home-rails/actor.json"); got != "version 2 migrated" {
		t.Fatalf("the refused restore published: %q", got)
	}
	if registry.restorePending(UserDataPluginID) {
		t.Fatal("the refused restore left a pending advance")
	}
	assertNoRestoreLeftovers(t, registry.Registry)
}

// A user-data restore is refused while Core's legacy handoff is pending: at
// once, before the upload is read, when it is pending at the start (with a
// distinct error when the handoff has stopped for good), and before
// publication when it became pending or imported an account while the upload
// was read. The handoff imports Core's rows account by account and then
// drops them, so a restore published meanwhile would replace the imported
// rows with a backup that lacks them while Core no longer has them either.
// Once the handoff is done a restore publishes.
func TestARestoreIsRefusedAcrossTheLegacyHandoff(t *testing.T) {
	registry := restorableUserDataProvider(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var pending, stopped atomic.Bool
	registry.SetUserDataSettlementHold(func(context.Context) bool { return pending.Load() })
	registry.SetUserDataHandoffStopped(stopped.Load)
	subject := ActorSubject(true, "https://issuer.example", "alice")
	handoff := userdata.New(registry.UserDataHandoffHost())
	handoff.SetTimeout(successDeadline(userdata.DefaultTimeout))
	backup := func() *bytes.Reader {
		return ownedArchive(t, map[string]string{"data/home-rails/actor.json": "backup without the legacy rows"})
	}
	importAccount := func() {
		t.Helper()
		if err := registry.HoldUserDataRestores(ctx, func() error {
			status, err := handoff.Invoke(ctx, subject, "user", userdata.Request{Operation: userdata.OpGetClearGenerations})
			if err != nil {
				return err
			}
			if _, err := handoff.Invoke(ctx, subject, "user", userdata.Request{Operation: userdata.OpImport,
				Resume:           []userdata.Resume{{LibraryID: "library-a", SceneID: "scene-a", PositionMS: 1, DurationMS: 2, UpdatedAt: time.Now()}},
				ClearGenerations: status.ClearGenerations}); err != nil {
				return err
			}
			// What the plugin stored for the imported rows.
			writeOwned(t, registry.Registry, "home-rails/actor.json", "imported legacy rows")
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Pending at the start: refused before the upload is read.
	pending.Store(true)
	for _, stop := range []bool{false, true} {
		stopped.Store(stop)
		want := ErrUserDataHandoffPending
		if stop {
			want = ErrUserDataHandoffStopped
		}
		upload := newGatedUpload(backup())
		refused := make(chan error, 1)
		go func() { refused <- registry.ImportOwnedData(ctx, UserDataPluginID, upload) }()
		select {
		case err := <-refused:
			if !errors.Is(err, want) {
				t.Fatalf("stopped=%v: a restore while the handoff is pending: %v", stop, err)
			}
		case <-upload.started:
			close(upload.release)
			t.Fatalf("stopped=%v: the restore read its upload; then it answered %v", stop, <-refused)
		}
		assertNoRestoreLeftovers(t, registry.Registry)
	}
	stopped.Store(false)

	// Not pending at the start; Core's legacy rows come back (a database
	// restore), the handoff imports an account and finishes, all while the
	// upload is read.
	pending.Store(false)
	upload := newGatedUpload(backup())
	restored := restoreDuringUpload(ctx, registry.Registry, upload)
	pending.Store(true)
	importAccount()
	pending.Store(false) // Core dropped its legacy tables.
	close(upload.release)
	if err := <-restored; !errors.Is(err, ErrChangedDuringRestore) {
		t.Fatalf("a restore across a whole handoff: %v", err)
	}
	if got := readOwned(registry.Registry, "home-rails/actor.json"); got != "imported legacy rows" {
		t.Fatalf("the refused restore replaced the imported rows: %q", got)
	}
	assertNoRestoreLeftovers(t, registry.Registry)

	// Not pending at the start, pending by publication.
	upload = newGatedUpload(backup())
	restored = restoreDuringUpload(ctx, registry.Registry, upload)
	pending.Store(true)
	close(upload.release)
	if err := <-restored; !errors.Is(err, ErrUserDataHandoffPending) {
		t.Fatalf("a restore once the handoff became pending: %v", err)
	}
	if got := readOwned(registry.Registry, "home-rails/actor.json"); got != "imported legacy rows" {
		t.Fatalf("a refused restore published: %q", got)
	}

	// After the handoff a restore publishes.
	pending.Store(false)
	if err := registry.ImportOwnedData(ctx, UserDataPluginID, backup()); err != nil {
		t.Fatalf("a restore after the handoff: %v", err)
	}
	if got := readOwned(registry.Registry, "home-rails/actor.json"); got != "backup without the legacy rows" {
		t.Fatalf("the restore after the handoff did not publish: %q", got)
	}
}

// A restore rolls user data back to the backup, including data cleared after
// the backup was taken; a clear made while the upload is read is no
// different from one made just before the restore. What a restore never does
// is hand a client the generation it already holds alongside different data:
// the counters are merged upward and the settle advances every category of
// every account past anything issued, so a client holding the post-clear
// generation sees a newer one and refetches.
func TestAClearDuringTheUploadIsSupersededByANewerGeneration(t *testing.T) {
	registry := restorableUserDataProvider(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	subject := ActorSubject(true, "https://issuer.example", "alice")
	actor, err := registry.extensionActor(UserDataPluginID, subject, "user")
	if err != nil {
		t.Fatal(err)
	}
	writeOwned(t, registry.Registry, "stored-generations", "")
	writeOwned(t, registry.Registry, "clear-generations/"+actor.ID+".json", countersFile(nil))
	writeOwned(t, registry.Registry, "clear-generations-established/"+actor.ID+".json", `{"highWater":0}`)
	writeOwned(t, registry.Registry, "home-rails/history.json", "scene-a watched")
	var backup bytes.Buffer
	if err := registry.Export(ctx, UserDataPluginID, &backup); err != nil {
		t.Fatal(err)
	}

	upload := newGatedUpload(bytes.NewReader(backup.Bytes()))
	restored := restoreDuringUpload(ctx, registry.Registry, upload)
	cleared, err := registry.InvokeUserData(ctx, subject, "user", userdata.Request{Operation: userdata.OpClearCategories,
		Categories: []string{userdata.CategoryHistory}})
	if err != nil {
		t.Fatal(err)
	}
	held := cleared.ClearGenerations[userdata.CategoryHistory]
	if held != 1 {
		t.Fatalf("the clear: %#v", cleared.ClearGenerations)
	}
	// What the plugin erased.
	if err := os.Remove(filepath.Join(registry.extensionRoot(UserDataPluginID), "data", "home-rails", "history.json")); err != nil {
		t.Fatal(err)
	}

	close(upload.release)
	if err := <-restored; err != nil {
		t.Fatalf("the restore: %v", err)
	}
	if got := readOwned(registry.Registry, "home-rails/history.json"); got != "scene-a watched" {
		t.Fatalf("the restore rolls back to the backup, cleared history included: %q", got)
	}
	status, err := registry.InvokeUserData(ctx, subject, "user", userdata.Request{Operation: userdata.OpGetClearGenerations})
	if err != nil {
		t.Fatal(err)
	}
	// The fake serves home-rails.v6: its map holds the 10 v6 categories.
	if len(status.ClearGenerations) != len(userdata.CategoriesFor(userdata.ContractV6)) {
		t.Fatalf("a v6 status map: %#v", status.ClearGenerations)
	}
	for _, category := range userdata.CategoriesFor(userdata.ContractV6) {
		if status.ClearGenerations[category] <= held {
			t.Fatalf("%s at generation %d after the restore; the client holds %d: %#v", category,
				status.ClearGenerations[category], held, status.ClearGenerations)
		}
	}
}
