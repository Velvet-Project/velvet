package extensions

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

const (
	legacyRenameID = "app.velvet.rename-fixture"
	movedRenameID  = "app.velvetproject.rename-fixture"
)

func renameFixture(t *testing.T, origin Origin) (*Registry, Manifest, string) {
	t.Helper()
	registry, err := NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	manifest := testManifest()
	manifest.ID, manifest.Routes = legacyRenameID, nil
	digest := hex.EncodeToString(make([]byte, 32))
	if _, err := registry.Install(context.Background(), origin, manifest, testWASM(t), digest); err != nil {
		t.Fatal(err)
	}
	if err := registry.ensureIdentityKey(); err != nil {
		t.Fatal(err)
	}
	data := filepath.Join(registry.extensionRoot(legacyRenameID), "data")
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "state.json"), []byte(`{"kept":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return registry, manifest, digest
}

func actorIDs(t *testing.T, registry *Registry, id string) [3]string {
	t.Helper()
	var ids [3]string
	for index, call := range []struct{ subject, role string }{
		{"user-one", "user"}, {"user-two", "user"}, {"system:extension:" + id, "system"},
	} {
		actor, err := registry.extensionActor(id, call.subject, call.role)
		if err != nil {
			t.Fatalf("derive actor %q for %s: %v", call.subject, id, err)
		}
		ids[index] = actor.ID
	}
	return ids
}

func TestLegacyIDMigrationKeepsPseudonymsFilesAndRegistryEntry(t *testing.T) {
	t.Parallel()
	registry, _, digest := renameFixture(t, OfficialOrigin("official", "signer"))
	before := actorIDs(t, registry, legacyRenameID)
	results, err := registry.MigrateLegacyIDs(context.Background())
	if err != nil || len(results) != 1 || results[0].From != legacyRenameID || results[0].To != movedRenameID ||
		results[0].Outcome != RenameDataPending {
		t.Fatalf("migrate: %#v %v", results, err)
	}
	items, err := registry.List(context.Background())
	if err != nil || len(items) != 1 || items[0].Manifest.ID != movedRenameID || items[0].Digest != digest ||
		items[0].Origin.Kind != OriginOfficial {
		t.Fatalf("registry after migration: %#v %v", items, err)
	}
	state, err := os.ReadFile(filepath.Join(registry.extensionRoot(movedRenameID), "data", "state.json"))
	if err != nil || string(state) != `{"kept":true}` {
		t.Fatalf("owned data did not move: %q %v", state, err)
	}
	if _, err := os.Stat(registry.extensionRoot(legacyRenameID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("legacy directory stayed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(registry.extensionRoot(movedRenameID), "package", digest, "example.wasm")); err != nil {
		t.Fatalf("package did not move: %v", err)
	}
	if after := actorIDs(t, registry, movedRenameID); after != before {
		t.Fatalf("pseudonyms changed across the rename:\nbefore %v\nafter  %v", before, after)
	}
	// A fresh registry on the same root reads the same identity.
	reopened, err := NewRegistry(registry.root)
	if err != nil {
		t.Fatal(err)
	}
	if after := actorIDs(t, reopened, movedRenameID); after != before {
		t.Fatalf("pseudonyms changed after a restart: %v %v", before, after)
	}
	if _, err := reopened.extensionActor(movedRenameID, "system:extension:"+legacyRenameID, "system"); err == nil {
		t.Fatal("the legacy system subject was accepted for the moved plugin")
	}
	again, err := reopened.MigrateLegacyIDs(context.Background())
	if err != nil || len(again) != 0 {
		t.Fatalf("a second migration acted: %#v %v", again, err)
	}
}

func TestLegacyIDMigrationResumesAfterAStopBeforeTheRegistryWrite(t *testing.T) {
	t.Parallel()
	registry, _, _ := renameFixture(t, BundledOrigin())
	before := actorIDs(t, registry, legacyRenameID)
	// The server stopped after the journal, identity and directory moves.
	if err := registry.writeRenameJournal([]renameRecord{{From: legacyRenameID, To: movedRenameID, Step: renameStepFiles}}); err != nil {
		t.Fatal(err)
	}
	if err := registry.moveIdentity(legacyRenameID, movedRenameID); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(registry.extensionRoot(legacyRenameID), registry.extensionRoot(movedRenameID)); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewRegistry(registry.root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.MigrateLegacyIDs(context.Background()); err != nil {
		t.Fatal(err)
	}
	items, err := reopened.List(context.Background())
	if err != nil || len(items) != 1 || items[0].Manifest.ID != movedRenameID {
		t.Fatalf("resumed migration: %#v %v", items, err)
	}
	if after := actorIDs(t, reopened, movedRenameID); after != before {
		t.Fatalf("pseudonyms changed: %v %v", before, after)
	}
	journal, err := reopened.readRenameJournal()
	if err != nil || len(journal) != 1 || journal[0].Step != renameStepData {
		t.Fatalf("journal: %#v %v", journal, err)
	}
}

func TestLegacyIDMigrationLeavesBlockedPluginsAlone(t *testing.T) {
	t.Parallel()
	registry, manifest, digest := renameFixture(t, BundledOrigin())
	moved := manifest
	moved.ID = movedRenameID
	if _, err := registry.Install(context.Background(), BundledOrigin(), moved, testWASM(t), digest); err != nil {
		t.Fatal(err)
	}
	results, err := registry.MigrateLegacyIDs(context.Background())
	if err != nil || len(results) != 1 || results[0].Outcome != RenameSkipped || results[0].Reason != "target_installed" {
		t.Fatalf("migrate beside an installed target: %#v %v", results, err)
	}
	items, _ := registry.List(context.Background())
	if len(items) != 2 || items[0].Manifest.ID != legacyRenameID || items[1].Manifest.ID != movedRenameID {
		t.Fatalf("installations changed: %#v", items)
	}

	recovering, _, _ := renameFixture(t, BundledOrigin())
	journal := recovering.durableInvocationPath(legacyRenameID)
	if err := os.MkdirAll(filepath.Dir(journal), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(journal, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	results, err = recovering.MigrateLegacyIDs(context.Background())
	if err != nil || len(results) != 1 || results[0].Reason != "recovery_pending" {
		t.Fatalf("migrate during recovery: %#v %v", results, err)
	}
}

func TestLegacyIDMigrationMovesDataAnUninstallKept(t *testing.T) {
	t.Parallel()
	registry, _, _ := renameFixture(t, OfficialOrigin("official", "signer"))
	before := actorIDs(t, registry, legacyRenameID)
	if err := registry.Uninstall(context.Background(), legacyRenameID, false); err != nil {
		t.Fatal(err)
	}
	results, err := registry.MigrateLegacyIDs(context.Background())
	if err != nil || len(results) != 1 || results[0].To != movedRenameID {
		t.Fatalf("migrate kept data: %#v %v", results, err)
	}
	if _, err := os.Stat(filepath.Join(registry.extensionRoot(movedRenameID), "data", "state.json")); err != nil {
		t.Fatalf("kept data did not move: %v", err)
	}
	if after := actorIDs(t, registry, movedRenameID); after != before {
		t.Fatalf("pseudonyms of kept data changed: %v %v", before, after)
	}
}

type renameRecorder struct {
	mu    sync.Mutex
	moves []string
}

func (recorder *renameRecorder) RenameExtensionData(_ context.Context, from, to string) error {
	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	recorder.moves = append(recorder.moves, from+">"+to)
	return nil
}

func (recorder *renameRecorder) DeleteExtensionData(context.Context, string) error { return nil }

func TestLegacyIDMigrationMovesBrokerDataOnceBrokersAreSet(t *testing.T) {
	t.Parallel()
	registry, _, _ := renameFixture(t, BundledOrigin())
	if _, err := registry.MigrateLegacyIDs(context.Background()); err != nil {
		t.Fatal(err)
	}
	broker, store := &renameRecorder{}, &renameRecorder{}
	mux := NewCapabilityMux()
	if err := mux.RegisterDataOwner(broker); err != nil {
		t.Fatal(err)
	}
	registry.SetCapabilityMux(mux)
	registry.SetProviderCredentialEraser(store)
	results, err := registry.MigrateLegacyIDs(context.Background())
	if err != nil || len(results) != 0 {
		t.Fatalf("finish broker data: %#v %v", results, err)
	}
	want := legacyRenameID + ">" + movedRenameID
	if len(broker.moves) != 1 || broker.moves[0] != want || len(store.moves) != 1 || store.moves[0] != want {
		t.Fatalf("broker data moves: %v %v", broker.moves, store.moves)
	}
	journal, _ := registry.readRenameJournal()
	if len(journal) != 1 || journal[0].Step != renameStepDone || journal[0].FinishedAt == nil {
		t.Fatalf("journal: %#v", journal)
	}
	if _, err := registry.MigrateLegacyIDs(context.Background()); err != nil || len(broker.moves) != 1 {
		t.Fatalf("a finished move ran again: %v %v", broker.moves, err)
	}
}

func TestBackupOfAMovedPluginRestoresItsPseudonyms(t *testing.T) {
	t.Parallel()
	source, _, _ := renameFixture(t, BundledOrigin())
	before := actorIDs(t, source, legacyRenameID)
	if _, err := source.MigrateLegacyIDs(context.Background()); err != nil {
		t.Fatal(err)
	}
	var identity, packageArchive, owned bytes.Buffer
	if err := source.ExportIdentity(context.Background(), &identity); err != nil {
		t.Fatal(err)
	}
	if err := source.ExportBackupPackage(context.Background(), movedRenameID, &packageArchive); err != nil {
		t.Fatal(err)
	}
	if err := source.Export(context.Background(), movedRenameID, &owned); err != nil {
		t.Fatal(err)
	}
	target, err := NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := target.RestoreIdentity(context.Background(), &identity); err != nil {
		t.Fatal(err)
	}
	if err := target.RestoreBackupBundle(context.Background(), &packageArchive, bytes.NewReader(owned.Bytes()),
		sha256Hex(owned.Bytes())); err != nil {
		t.Fatal(err)
	}
	if after := actorIDs(t, target, movedRenameID); after != before {
		t.Fatalf("restored pseudonyms changed: %v %v", before, after)
	}
}

func sha256Hex(payload []byte) string {
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}
