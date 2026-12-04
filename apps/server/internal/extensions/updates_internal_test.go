package extensions

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"testing"
)

var (
	updateGrants = []Permission{PermissionUserData, PermissionTasksRun}
	migrationA   = Migration{ID: "20261119000000_first", Task: "migrate"}
	migrationB   = Migration{ID: "20261119000100_second", Task: "migrate"}
)

// updateManifest is the fake user-data plugin at version, with a migrate task
// and the migrations given.
func updateManifest(version string, migrations ...Migration) Manifest {
	manifest := userDataProviderManifest(UserDataPluginID)
	manifest.Version = version
	manifest.Permissions = slices.Clone(updateGrants)
	manifest.Tasks = []string{"migrate"}
	manifest.Migrations = migrations
	return manifest
}

func updateDigest(version string) string {
	sum := sha256.Sum256([]byte("package " + version))
	return hex.EncodeToString(sum[:])
}

// installedForUpdate is a registry rooted at root where version 0.1.0 of the
// fake user-data plugin is installed and enabled, and records each migration
// it runs in its data, as an update finds it.
func installedForUpdate(t *testing.T, root string) *Registry {
	t.Helper()
	ctx := context.Background()
	registry, err := NewRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Install(ctx, testOrigin, updateManifest("0.1.0"), buildExampleWASM(t, "home-rails-fake"),
		updateDigest("0.1.0")); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Approve(ctx, UserDataPluginID, updateDigest("0.1.0"), updateGrants); err != nil {
		t.Fatal(err)
	}
	writeOwned(t, registry, "record-migrations", "")
	return registry
}

// applyUpdate applies version 0.2.0, with migrations A and B.
func applyUpdate(ctx context.Context, t *testing.T, registry *Registry) (Installation, error) {
	t.Helper()
	return registry.ApplyUpdate(ctx, testOrigin, updateManifest("0.2.0", migrationA, migrationB),
		buildExampleWASM(t, "home-rails-fake"), updateDigest("0.2.0"), updateGrants)
}

func retryUpdate(ctx context.Context, registry *Registry) (Installation, error) {
	return registry.Approve(ctx, UserDataPluginID, updateDigest("0.2.0"), updateGrants)
}

// updatePoint is where a test stops or fails an update: a durable step, or
// "published <migration>" (its data published, its ledger entry not written)
// or "recorded <migration>" (its ledger entry written).
type updatePoint string

func publishedPoint(migration Migration) updatePoint {
	return updatePoint("published " + migration.ID)
}

func recordedPoint(migration Migration) updatePoint {
	return updatePoint("recorded " + migration.ID)
}

// atUpdatePoint runs at whenever an update reaches point; an error from at
// fails the update there. Published points cannot fail, only stop.
func atUpdatePoint(t *testing.T, point updatePoint, at func() error) {
	t.Helper()
	updateStepHook = func(id string, step updateStep) error {
		if updatePoint(step) == point {
			return at()
		}
		return nil
	}
	migrationPublishedHook = func(id, migrationID string) {
		if updatePoint("published "+migrationID) == point {
			_ = at()
		}
	}
	migrationRecordedHook = func(id, migrationID string) error {
		if updatePoint("recorded "+migrationID) == point {
			return at()
		}
		return nil
	}
	t.Cleanup(func() {
		updateStepHook = nil
		migrationPublishedHook = func(string, string) {}
		migrationRecordedHook = func(string, string) error { return nil }
	})
}

// publishes counts every migration whose data publishes from now on.
func publishes(t *testing.T) func() []string {
	t.Helper()
	var mu sync.Mutex
	published := []string{}
	migrationPublishedHook = func(id, migrationID string) {
		mu.Lock()
		defer mu.Unlock()
		published = append(published, migrationID)
	}
	t.Cleanup(func() { migrationPublishedHook = func(string, string) {} })
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(published)
	}
}

// crashDuring runs update and stops it, as the server stopping does, when it
// reaches point: nothing after that point runs, not even the update's own
// recovery.
func crashDuring(t *testing.T, point updatePoint, update func()) {
	t.Helper()
	atUpdatePoint(t, point, func() error {
		runtime.Goexit()
		return nil
	})
	done := make(chan struct{})
	go func() {
		defer close(done)
		update()
		t.Errorf("the update ran past %s", point)
	}()
	<-done
	updateStepHook = nil
	migrationPublishedHook = func(string, string) {}
	migrationRecordedHook = func(string, string) error { return nil }
}

// restart opens root again, as the next start does, and recovers interrupted
// updates.
func restart(t *testing.T, root string) *Registry {
	t.Helper()
	registry, err := NewRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	if recovered := registry.RecoverInterruptedUpdates(context.Background()); len(recovered) != 1 {
		t.Fatalf("recovered = %v", recovered)
	}
	return registry
}

func onlyInstallation(t *testing.T, registry *Registry) Installation {
	t.Helper()
	items, err := registry.List(context.Background())
	if err != nil || len(items) != 1 {
		t.Fatalf("installations = %#v, %v", items, err)
	}
	return items[0]
}

// assertUntouched: the update never replaced 0.1.0, which runs on as before.
func assertUntouched(t *testing.T, registry *Registry) {
	t.Helper()
	item := onlyInstallation(t, registry)
	if item.Digest != updateDigest("0.1.0") || item.State != StateEnabled || item.UpdateInProgress != nil ||
		item.UpdateFailure != nil || item.CredentialDigest == "" {
		t.Fatalf("0.1.0 was touched: %#v (failure %#v)", item, item.UpdateFailure)
	}
	// Its runtime credential is still there for it to run with.
	if _, err := registry.runtimeCredential(context.Background(), UserDataPluginID); err != nil {
		t.Fatalf("0.1.0 lost its runtime credential: %v", err)
	}
}

// assertFailedAtNew: the plugin is disabled at 0.2.0 with reason recorded at
// that digest, ready for Retry update, and nothing of the update is pending.
func assertFailedAtNew(t *testing.T, registry *Registry, reason UpdateFailureCode) Installation {
	t.Helper()
	item := onlyInstallation(t, registry)
	if item.Digest != updateDigest("0.2.0") || item.State != StateDisabled || item.UpdateInProgress != nil ||
		item.UpdateFailure == nil || item.UpdateFailure.Reason != reason ||
		item.UpdateFailure.Digest != updateDigest("0.2.0") || item.UpdateFailure.Version != "0.2.0" ||
		!slices.Equal(item.GrantedPermissions, normalizedPermissions(updateGrants)) {
		t.Fatalf("plugin is not disabled at 0.2.0 for a retry: %#v (failure %#v)", item, item.UpdateFailure)
	}
	return item
}

// assertRetried: Retry update finished 0.2.0, ran only the migrations still
// pending, and left the plugin in state.
func assertRetried(t *testing.T, registry *Registry, state State, rerun []string) {
	t.Helper()
	published := publishes(t)
	item, err := retryUpdate(context.Background(), registry)
	if err != nil || item.Digest != updateDigest("0.2.0") || item.State != state || item.UpdateFailure != nil ||
		item.UpdateInProgress != nil || !slices.Equal(item.AppliedMigrations, []string{migrationA.ID, migrationB.ID}) {
		t.Fatalf("retried update = %#v (failure %#v), %v", item, item.UpdateFailure, err)
	}
	if got := published(); !slices.Equal(got, rerun) {
		t.Fatalf("the retry ran migrations %v, want %v", got, rerun)
	}
	for _, migration := range []Migration{migrationA, migrationB} {
		if got := readOwned(registry, "migrations-done/"+migration.ID); got != "migrated" {
			t.Fatalf("migration %s data = %q", migration.ID, got)
		}
	}
}

// A stop at any step of an update ends either untouched
// and enabled (before 0.2.0 replaced 0.1.0) or disabled at 0.2.0 for Retry
// update (after); never 0.1.0 on 0.2.0's data, never stuck. Retrying never
// runs again a migration the ledger records.
func TestAnUpdateStoppedAtAnyStepEndsUntouchedOrDisabledAtTheNewVersion(t *testing.T) {
	for _, test := range []struct {
		point updatePoint
		// rerun is what the retry runs; nil when the update was untouched or
		// had finished.
		rerun    []string
		finished bool
	}{
		{point: updatePoint(updateStepMarked)},
		{point: updatePoint(updateStepReplaced), rerun: []string{migrationA.ID, migrationB.ID}},
		{point: updatePoint(updateStepActivated), rerun: []string{migrationA.ID, migrationB.ID}},
		// A's data published but its ledger entry was not written: nothing
		// says it ran, so it runs again; migrations are at-least-once.
		{point: publishedPoint(migrationA), rerun: []string{migrationA.ID, migrationB.ID}},
		{point: recordedPoint(migrationA), rerun: []string{migrationB.ID}},
		{point: publishedPoint(migrationB), rerun: []string{migrationB.ID}},
		{point: recordedPoint(migrationB), rerun: []string{}},
		{point: updatePoint(updateStepMigrated), rerun: []string{}},
		{point: updatePoint(updateStepFinished), finished: true},
	} {
		t.Run(string(test.point), func(t *testing.T) {
			root := t.TempDir()
			registry := installedForUpdate(t, root)
			crashDuring(t, test.point, func() { _, _ = applyUpdate(context.Background(), t, registry) })
			if item := onlyInstallation(t, registry); item.UpdateInProgress == nil {
				t.Fatalf("no update marker survived the stop: %#v", item)
			}
			registry = restart(t, root)
			switch {
			case test.point == updatePoint(updateStepMarked):
				assertUntouched(t, registry)
			case test.finished:
				item := onlyInstallation(t, registry)
				if item.Digest != updateDigest("0.2.0") || item.State != StateEnabled || item.UpdateFailure != nil ||
					item.UpdateInProgress != nil {
					t.Fatalf("finished update after recovery = %#v", item)
				}
			default:
				assertFailedAtNew(t, registry, UpdateInterrupted)
				// Recovering again changes nothing.
				if recovered := registry.RecoverInterruptedUpdates(context.Background()); len(recovered) != 0 {
					t.Fatalf("recovered again: %v", recovered)
				}
				assertFailedAtNew(t, registry, UpdateInterrupted)
				assertRetried(t, registry, StateEnabled, test.rerun)
			}
		})
	}
}

// The reproduced case. A stop right after a migration
// published, before its ledger entry, used to leave 0.1.0 enabled on 0.2.0's
// migrated data.
func TestAStopAfterAMigrationPublishedNeverPutsTheOldVersionBack(t *testing.T) {
	root := t.TempDir()
	registry := installedForUpdate(t, root)
	crashDuring(t, publishedPoint(migrationA), func() { _, _ = applyUpdate(context.Background(), t, registry) })
	registry = restart(t, root)
	assertFailedAtNew(t, registry, UpdateInterrupted)
	if got := readOwned(registry, "migrations-done/"+migrationA.ID); got != "migrated" {
		t.Fatalf("migrated data = %q", got)
	}
}

// The reproduced case. A stop after the marker, before
// 0.2.0 replaced anything, leaves 0.1.0 exactly as it was: enabled, with no
// failure, and nothing staged.
func TestAStopBeforeTheReplacementLeavesTheOldVersionUntouched(t *testing.T) {
	root := t.TempDir()
	registry := installedForUpdate(t, root)
	before := onlyInstallation(t, registry)
	crashDuring(t, updatePoint(updateStepMarked), func() { _, _ = applyUpdate(context.Background(), t, registry) })
	registry = restart(t, root)
	assertUntouched(t, registry)
	after := onlyInstallation(t, registry)
	if after.CredentialDigest != before.CredentialDigest || after.PendingUpdate != nil ||
		!slices.Equal(after.GrantedPermissions, before.GrantedPermissions) {
		t.Fatalf("0.1.0 changed: before %#v, after %#v", before, after)
	}
}

// A failure at any step after the replacement began leaves
// the plugin disabled at 0.2.0 for Retry update; one before it leaves 0.1.0
// running and returns the error as it is.
func TestAFailedUpdateIsLeftDisabledAtTheNewVersion(t *testing.T) {
	for _, test := range []struct {
		point updatePoint
		rerun []string
	}{
		{point: updatePoint(updateStepMarked)},
		{point: updatePoint(updateStepReplaced), rerun: []string{migrationA.ID, migrationB.ID}},
		{point: updatePoint(updateStepActivated), rerun: []string{migrationA.ID, migrationB.ID}},
		{point: recordedPoint(migrationA), rerun: []string{migrationB.ID}},
		{point: updatePoint(updateStepMigrated), rerun: []string{}},
		{point: updatePoint(updateStepFinished), rerun: []string{}},
	} {
		t.Run(string(test.point), func(t *testing.T) {
			registry := installedForUpdate(t, t.TempDir())
			failure := errors.New("the step failed")
			atUpdatePoint(t, test.point, func() error { return failure })
			_, err := applyUpdate(context.Background(), t, registry)
			if !errors.Is(err, failure) {
				t.Fatalf("apply update: %v", err)
			}
			if test.point == updatePoint(updateStepMarked) {
				if errors.Is(err, ErrUpdateFailed) {
					t.Fatalf("an update that replaced nothing reported ErrUpdateFailed: %v", err)
				}
				assertUntouched(t, registry)
				return
			}
			if !errors.Is(err, ErrUpdateFailed) {
				t.Fatalf("apply update: %v", err)
			}
			assertFailedAtNew(t, registry, UpdateActivationFailed)
			updateStepHook, migrationRecordedHook = nil, func(string, string) error { return nil }
			assertRetried(t, registry, StateEnabled, test.rerun)
		})
	}
}

// deadlineContext is a request whose deadline passes exactly when expire is called, so a test
// reaches the step under test however slowly the machine runs, then sees the deadline pass there.
type deadlineContext struct {
	context.Context
	done chan struct{}
	once sync.Once
}

func (ctx *deadlineContext) Done() <-chan struct{} { return ctx.done }

func (ctx *deadlineContext) Err() error {
	select {
	case <-ctx.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

func deadlineAtHook() (context.Context, func()) {
	ctx := &deadlineContext{Context: context.Background(), done: make(chan struct{})}
	return ctx, func() { ctx.once.Do(func() { close(ctx.done) }) }
}

// The caller's expired deadline does not also stop
// recording the failure; the update is left disabled at the new version,
// never migrating.
func TestExpiredDeadlineStillRecordsAFailedUpdate(t *testing.T) {
	registry := installedForUpdate(t, t.TempDir())
	ctx, expire := deadlineAtHook()
	atUpdatePoint(t, recordedPoint(migrationA), func() error {
		expire()
		return ctx.Err()
	})
	if _, err := applyUpdate(ctx, t, registry); !errors.Is(err, ErrUpdateFailed) ||
		!errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("apply update past its deadline: %v", err)
	}
	assertFailedAtNew(t, registry, UpdateActivationFailed)
}

// The reproduced case. A Retry update whose request expired
// used to leave the plugin migrating with no marker, and the Retry button
// gone. It now ends disabled at the new version, failed, and retryable; the
// next retry runs only what remains.
func TestAnExpiredRetryStaysRetryable(t *testing.T) {
	registry := installedForUpdate(t, t.TempDir())
	failure := errors.New("migration B failed")
	atUpdatePoint(t, recordedPoint(migrationA), func() error { return failure })
	if _, err := applyUpdate(context.Background(), t, registry); !errors.Is(err, ErrUpdateFailed) {
		t.Fatalf("apply update: %v", err)
	}
	assertFailedAtNew(t, registry, UpdateActivationFailed)

	ctx, expire := deadlineAtHook()
	atUpdatePoint(t, updatePoint(updateStepActivated), func() error {
		expire()
		return ctx.Err()
	})
	if _, err := retryUpdate(ctx, registry); !errors.Is(err, ErrUpdateFailed) ||
		!errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("retry past its deadline: %v", err)
	}
	item := assertFailedAtNew(t, registry, UpdateActivationFailed)
	if !slices.Equal(item.AppliedMigrations, []string{migrationA.ID}) {
		t.Fatalf("the expired retry lost the ledger: %v", item.AppliedMigrations)
	}
	updateStepHook, migrationRecordedHook = nil, func(string, string) error { return nil }
	assertRetried(t, registry, StateEnabled, []string{migrationB.ID})
}

// An update of a plugin the administrator disabled leaves it disabled, also
// when it was interrupted and retried.
func TestAnUpdateOfADisabledPluginLeavesItDisabled(t *testing.T) {
	ctx := context.Background()
	t.Run("applied", func(t *testing.T) {
		registry := installedForUpdate(t, t.TempDir())
		if _, err := registry.Disable(ctx, UserDataPluginID); err != nil {
			t.Fatal(err)
		}
		item, err := applyUpdate(ctx, t, registry)
		if err != nil || item.Digest != updateDigest("0.2.0") || item.State != StateDisabled || item.UpdateInProgress != nil {
			t.Fatalf("updated disabled plugin = %#v, %v", item, err)
		}
	})
	t.Run("interrupted and retried", func(t *testing.T) {
		root := t.TempDir()
		registry := installedForUpdate(t, root)
		if _, err := registry.Disable(ctx, UserDataPluginID); err != nil {
			t.Fatal(err)
		}
		crashDuring(t, updatePoint(updateStepActivated), func() { _, _ = applyUpdate(ctx, t, registry) })
		registry = restart(t, root)
		assertFailedAtNew(t, registry, UpdateInterrupted)
		assertRetried(t, registry, StateDisabled, []string{migrationA.ID, migrationB.ID})
	})
}

// An update owns the plugin's lifecycle until
// it ends. Approving, disabling, enabling, uninstalling, upgrading, staging,
// restoring data or resolving an event gap from outside the update is refused
// with ErrUpdateInProgress, also at the update's own digest, and the update
// then finishes with exactly its own grants and state.
func TestAnUpdateOwnsThePluginUntilItEnds(t *testing.T) {
	ctx := context.Background()
	registry := installedForUpdate(t, t.TempDir())
	attempted := false
	atUpdatePoint(t, updatePoint(updateStepActivated), func() error {
		attempted = true
		other := updateManifest("0.3.0")
		for name, action := range map[string]func() error{
			"approve at the update's digest with other grants": func() error {
				_, err := registry.Approve(ctx, UserDataPluginID, updateDigest("0.2.0"),
					[]Permission{PermissionTasksRun})
				return err
			},
			"activate at the update's digest": func() error {
				_, _, err := registry.Activate(ctx, UserDataPluginID, updateDigest("0.2.0"), updateGrants)
				return err
			},
			"complete activation": func() error {
				_, err := registry.CompleteActivation(ctx, UserDataPluginID)
				return err
			},
			"disable": func() error {
				_, err := registry.Disable(ctx, UserDataPluginID)
				return err
			},
			"enable": func() error {
				_, err := registry.Enable(ctx, UserDataPluginID)
				return err
			},
			"uninstall": func() error { return registry.Uninstall(ctx, UserDataPluginID, true) },
			"upgrade": func() error {
				_, err := registry.Upgrade(ctx, testOrigin, other, buildExampleWASM(t, "home-rails-fake"), updateDigest("0.3.0"))
				return err
			},
			"apply another update": func() error {
				_, err := registry.ApplyUpdate(ctx, testOrigin, other, buildExampleWASM(t, "home-rails-fake"),
					updateDigest("0.3.0"), updateGrants)
				return err
			},
			"retry": func() error {
				_, err := registry.RetryUpdate(ctx, UserDataPluginID, updateDigest("0.2.0"), updateGrants)
				return err
			},
			"stage an update": func() error {
				_, err := registry.StageUpdate(ctx, testOrigin, other, buildExampleWASM(t, "home-rails-fake"), updateDigest("0.3.0"))
				return err
			},
			"restore owned data": func() error {
				return registry.ImportOwnedData(ctx, UserDataPluginID,
					ownedArchive(t, map[string]string{"data/home-rails/actor.json": "restored"}))
			},
			"resolve an event gap": func() error {
				_, err := registry.ResolveEventQueueGap(ctx, UserDataPluginID, updateDigest("event"), true)
				return err
			},
		} {
			if err := action(); !errors.Is(err, ErrUpdateInProgress) {
				t.Errorf("%s during the update: %v", name, err)
			}
		}
		return nil
	})
	item, err := applyUpdate(ctx, t, registry)
	if !attempted {
		t.Fatal("the update never reached activation")
	}
	if err != nil || item.Digest != updateDigest("0.2.0") || item.State != StateEnabled ||
		!slices.Equal(item.GrantedPermissions, normalizedPermissions(updateGrants)) || item.UpdateInProgress != nil {
		t.Fatalf("update after competing actions = %#v, %v", item, err)
	}
	if _, err := registry.Disable(ctx, UserDataPluginID); err != nil {
		t.Fatalf("disable once the update ended: %v", err)
	}
}

// The server stops while a migration
// publishes its data, after data was moved to runtime/previous-data and
// before the migrated workspace was moved in. The customer's data survives a
// plain restart, and a Retry update that activates (creating directories)
// runs the migration against it instead of an empty store.
func TestAStopMidPublicationKeepsTheData(t *testing.T) {
	stopMidPublication := func(t *testing.T) (*Registry, string) {
		t.Helper()
		root := t.TempDir()
		registry := installedForUpdate(t, root)
		writeOwned(t, registry, "home-rails/customer.json", "customer sentinel")
		publishBetweenRenamesHook = func(id string) {
			if _, err := os.Stat(filepath.Join(registry.extensionRoot(id), "runtime", "previous-data")); err == nil {
				runtime.Goexit()
			}
		}
		t.Cleanup(func() { publishBetweenRenamesHook = func(string) {} })
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _ = applyUpdate(context.Background(), t, registry)
			t.Error("the update ran past the publication")
		}()
		<-done
		publishBetweenRenamesHook = func(string) {}
		if got := readOwned(registry, "home-rails/customer.json"); got != "<absent>" {
			t.Fatalf("the stop did not land between the renames: data holds %q", got)
		}
		return restart(t, root), root
	}
	assertData := func(t *testing.T, registry *Registry) {
		t.Helper()
		if got := readOwned(registry, "home-rails/customer.json"); got != "customer sentinel" {
			t.Fatalf("customer data = %q", got)
		}
		if _, err := os.Stat(filepath.Join(registry.extensionRoot(UserDataPluginID), "runtime",
			"previous-data")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("previous-data was left behind: %v", err)
		}
	}
	t.Run("plain restart", func(t *testing.T) {
		registry, _ := stopMidPublication(t)
		assertFailedAtNew(t, registry, UpdateInterrupted)
		assertData(t, registry)
	})
	t.Run("retry", func(t *testing.T) {
		registry, _ := stopMidPublication(t)
		assertFailedAtNew(t, registry, UpdateInterrupted)
		assertRetried(t, registry, StateEnabled, []string{migrationA.ID, migrationB.ID})
		assertData(t, registry)
	})
	// The reproduced order: activation created an empty data directory
	// before anything recovered the publication.
	t.Run("retry after an empty data directory was created", func(t *testing.T) {
		registry, root := stopMidPublication(t)
		data := filepath.Join(registry.extensionRoot(UserDataPluginID), "data")
		previous := filepath.Join(registry.extensionRoot(UserDataPluginID), "runtime", "previous-data")
		// Undo the startup recovery to the state the review reproduced.
		if err := os.Rename(data, previous); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(data, 0o750); err != nil {
			t.Fatal(err)
		}
		_ = root
		assertRetried(t, registry, StateEnabled, []string{migrationA.ID, migrationB.ID})
		assertData(t, registry)
	})
}

// The replacement is committed before the
// old runtime is revoked. A failure revoking it leaves the plugin disabled at
// the new version for Retry update, never the old version enabled without its
// credential.
func TestAFailureRevokingTheOldRuntimeIsRetryable(t *testing.T) {
	registry := installedForUpdate(t, t.TempDir())
	upgradeRevokeHook = func(id string) error { return errors.New("the runtime could not be removed") }
	t.Cleanup(func() { upgradeRevokeHook = nil })
	if _, err := applyUpdate(context.Background(), t, registry); !errors.Is(err, ErrUpdateFailed) {
		t.Fatalf("apply update: %v", err)
	}
	assertFailedAtNew(t, registry, UpdateActivationFailed)
	upgradeRevokeHook = nil
	assertRetried(t, registry, StateEnabled, []string{migrationA.ID, migrationB.ID})
}

// Every authority-bearing declaration counts, and every
// enforced limit and budget is a ceiling; widening any sends the update to
// review.
func TestUpdateAuthorityWideningNamesEachDeclaration(t *testing.T) {
	base := Manifest{Permissions: []Permission{PermissionEventsRead, PermissionTasksRun, PermissionCatalogRead,
		PermissionResourcesWrite, PermissionHTTPFetch},
		Events: []string{"scene.created"}, Tasks: []string{"migrate"}, Routes: []string{"GET /status"},
		Resources: []string{"profiles"}, ResourceContracts: map[string][]string{"profiles": {"profiles.v1"}},
		IdentityURLs: []string{"https://api.example.test/p/{id}"},
		Limits: Limits{TimeoutSeconds: 10, MaxConcurrentTasks: 1, MaxEventRetries: 2, MaxStorageBytes: 1 << 20,
			MaxResponseBytes: 1 << 20},
		HTTPBroker: &HTTPBrokerDeclaration{AllowedHosts: []string{"api.example.test"}, AllowedMethods: []string{"GET"},
			CredentialHandles: []string{"token"}, MaxRequests: 10, MaxRequestBytes: 1024, MaxResponseBytes: 1 << 20,
			TimeoutSeconds: 10, MaxRedirects: 1}}
	current := Installation{Manifest: base, GrantedPermissions: base.Permissions}
	if widened := UpdateAuthorityWidening(base, current); len(widened) != 0 {
		t.Fatalf("the same declarations widened %v", widened)
	}
	clone := func(change func(*Manifest)) Manifest {
		next := base
		broker := *base.HTTPBroker
		next.HTTPBroker = &broker
		next.ResourceContracts = map[string][]string{"profiles": {"profiles.v1"}}
		change(&next)
		return next
	}
	for want, next := range map[string]Manifest{
		"events":       clone(func(m *Manifest) { m.Events = []string{"scene.created", "catalog.changed"} }),
		"tasks":        clone(func(m *Manifest) { m.Tasks = []string{"migrate", "export"} }),
		"routes":       clone(func(m *Manifest) { m.Routes = []string{"GET /status", "POST /admin"} }),
		"resources":    clone(func(m *Manifest) { m.Resources = []string{"profiles", "history"} }),
		"identityUrls": clone(func(m *Manifest) { m.IdentityURLs = append(m.IdentityURLs, "https://x.test/{id}") }),
		"resourceContracts": clone(func(m *Manifest) {
			m.ResourceContracts["profiles"] = []string{"profiles.v1", "profiles.v2"}
		}),
		"httpBroker.allowedHosts": clone(func(m *Manifest) { m.HTTPBroker.AllowedHosts = []string{"api.example.test", "new.test"} }),
		"sensitiveData":           clone(func(m *Manifest) { m.SensitiveData = true }),
		// The reproduced case: 1 MiB of storage to 1 TiB.
		"limits.maxStorageBytes":           clone(func(m *Manifest) { m.Limits.MaxStorageBytes = 1 << 40 }),
		"limits.timeoutSeconds":            clone(func(m *Manifest) { m.Limits.TimeoutSeconds = 300 }),
		"limits.maxConcurrentTasks":        clone(func(m *Manifest) { m.Limits.MaxConcurrentTasks = 8 }),
		"limits.maxEventRetries":           clone(func(m *Manifest) { m.Limits.MaxEventRetries = 10 }),
		"limits.maxResponseBytes":          clone(func(m *Manifest) { m.Limits.MaxResponseBytes = 16 << 20 }),
		"httpBroker.maxRequests":           clone(func(m *Manifest) { m.HTTPBroker.MaxRequests = 100 }),
		"httpBroker.maxRequestBytes":       clone(func(m *Manifest) { m.HTTPBroker.MaxRequestBytes = 1 << 20 }),
		"httpBroker.maxResponseBytes":      clone(func(m *Manifest) { m.HTTPBroker.MaxResponseBytes = 16 << 20 }),
		"httpBroker.timeoutSeconds":        clone(func(m *Manifest) { m.HTTPBroker.TimeoutSeconds = 60 }),
		"httpBroker.maxRedirects":          clone(func(m *Manifest) { m.HTTPBroker.MaxRedirects = 5 }),
		"httpBroker.providerEndpointHosts": clone(func(m *Manifest) { m.HTTPBroker.ProviderEndpointHosts = true }),
	} {
		if widened := UpdateAuthorityWidening(next, current); !slices.Equal(widened, []string{want}) {
			t.Errorf("%s: widened %v", want, widened)
		}
	}
	// Lower limits and budgets narrow; they apply without review.
	narrower := clone(func(m *Manifest) {
		m.Limits.MaxStorageBytes, m.Limits.TimeoutSeconds = 1024, 5
		m.HTTPBroker.MaxRequests, m.HTTPBroker.MaxRedirects = 5, 0
	})
	if widened := UpdateAuthorityWidening(narrower, current); len(widened) != 0 {
		t.Fatalf("lower limits widened %v", widened)
	}
	// The reproduced case: events:read held with no subscriptions, then one added.
	quiet := Manifest{Permissions: []Permission{PermissionEventsRead}}
	subscribed := Manifest{Permissions: []Permission{PermissionEventsRead}, Events: []string{"catalog.changed"}}
	if UpdateWithinGrants(subscribed, Installation{Manifest: quiet, GrantedPermissions: quiet.Permissions}) {
		t.Fatal("a new event subscription was applied without review")
	}
}

// A later update that fails before replacing anything, such as a newer
// bundled version that does not verify, never hides the failure that keeps
// the plugin disabled at the new version: Retry update stays available.
func TestALaterFailureKeepsTheRetryableOne(t *testing.T) {
	registry := installedForUpdate(t, t.TempDir())
	atUpdatePoint(t, updatePoint(updateStepActivated), func() error { return errors.New("activation failed") })
	if _, err := applyUpdate(context.Background(), t, registry); !errors.Is(err, ErrUpdateFailed) {
		t.Fatalf("apply update: %v", err)
	}
	if _, err := registry.RecordUpdateFailure(context.Background(), UserDataPluginID,
		UpdateFailure{Version: "0.3.0", Reason: UpdateVerificationFailed}); err != nil {
		t.Fatal(err)
	}
	assertFailedAtNew(t, registry, UpdateActivationFailed)
}

func TestAnUpdateDecidedOnAnOlderInstallationReplacesNothing(t *testing.T) {
	ctx := context.Background()
	for name, change := range map[string]func(*testing.T, *Registry){
		"newer version applied": func(t *testing.T, registry *Registry) {
			if _, err := applyUpdate(ctx, t, registry); err != nil {
				t.Fatal(err)
			}
		},
		"grants narrowed": func(t *testing.T, registry *Registry) {
			if _, err := registry.Approve(ctx, UserDataPluginID, updateDigest("0.1.0"),
				[]Permission{PermissionTasksRun}); err != nil {
				t.Fatal(err)
			}
		},
		"disabled": func(t *testing.T, registry *Registry) {
			if _, err := registry.Disable(ctx, UserDataPluginID); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			registry := installedForUpdate(t, t.TempDir())
			decided := ExpectInstalled(ctx, onlyInstallation(t, registry))
			change(t, registry)
			before := onlyInstallation(t, registry)
			manifest, executable := updateManifest("0.3.0"), buildExampleWASM(t, "home-rails-fake")
			for step, update := range map[string]func() (Installation, error){
				"apply": func() (Installation, error) {
					return registry.ApplyUpdate(decided, testOrigin, manifest, executable, updateDigest("0.3.0"),
						updateGrants)
				},
				"stage": func() (Installation, error) {
					return registry.StageUpdate(decided, testOrigin, manifest, executable, updateDigest("0.3.0"))
				},
				"upgrade": func() (Installation, error) {
					return registry.Upgrade(decided, testOrigin, manifest, executable, updateDigest("0.3.0"))
				},
			} {
				if _, err := update(); !errors.Is(err, ErrConflict) {
					t.Errorf("%s: err = %v, want ErrConflict", step, err)
				}
			}
			after := onlyInstallation(t, registry)
			if after.Digest != before.Digest || after.State != before.State || after.UpdateInProgress != nil ||
				after.PendingUpdate != nil || after.UpdateFailure != nil ||
				!slices.Equal(after.GrantedPermissions, before.GrantedPermissions) {
				t.Fatalf("installation changed: %#v", after)
			}
		})
	}
}

func TestAnUpdateDecidedOnTheInstalledVersionApplies(t *testing.T) {
	ctx := context.Background()
	registry := installedForUpdate(t, t.TempDir())
	decided := ExpectInstalled(ctx, onlyInstallation(t, registry))
	if _, err := applyUpdate(decided, t, registry); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if item := onlyInstallation(t, registry); item.Digest != updateDigest("0.2.0") || item.State != StateEnabled {
		t.Fatalf("installation = %#v", item)
	}
}
