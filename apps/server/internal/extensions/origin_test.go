package extensions

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

var (
	officialTestOrigin = OfficialOrigin("official", "https://example.test/release.yml@refs/tags/v1.0.0")
	thirdPartyOrigin   = ThirdPartyOrigin("community")
	uploadOrigin       = ThirdPartyOrigin(UploadSourceID)
)

func originManifest(id, version string) Manifest {
	return Manifest{ID: id, Name: "Origin fixture", Version: version, ContractRange: ContractVersion,
		Executable: "fixture.wasm", Permissions: []Permission{PermissionUserData}, Resources: []string{"profiles"},
		Limits: Limits{TimeoutSeconds: 5, MaxConcurrentTasks: 1, MaxEventRetries: 3, MaxStorageBytes: 1 << 20,
			MaxResponseBytes: 1 << 20}}
}

func originDigest(id, version string) string {
	sum := sha256.Sum256([]byte(id + "@" + version))
	return hex.EncodeToString(sum[:])
}

func installFrom(t *testing.T, registry *Registry, origin Origin, id, version string) (Installation, error) {
	t.Helper()
	return registry.Install(context.Background(), origin, originManifest(id, version), []byte("package"),
		originDigest(id, version))
}

func newOriginRegistry(t *testing.T) *Registry {
	t.Helper()
	registry, err := NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return registry
}

type recordingEraser struct{ erased []string }

func (eraser *recordingEraser) DeleteExtensionData(_ context.Context, id string) error {
	eraser.erased = append(eraser.erased, id)
	return nil
}

func TestThirdPartyPackagesCannotClaimReservedIDs(t *testing.T) {
	registry := newOriginRegistry(t)
	for _, prefix := range ReservedIDPrefixes {
		for _, origin := range []Origin{thirdPartyOrigin, uploadOrigin} {
			if _, err := installFrom(t, registry, origin, prefix+"user-data", "1.0.0"); !errors.Is(err, ErrReservedID) {
				t.Fatalf("%s from %s: %v", prefix, origin.SourceID, err)
			}
		}
	}
	for _, origin := range []Origin{officialTestOrigin, BundledOrigin()} {
		if _, err := installFrom(t, registry, origin, "app.velvetproject."+string(origin.Kind), "1.0.0"); err != nil {
			t.Fatalf("first-party install from %s: %v", origin.Kind, err)
		}
	}
	if _, err := installFrom(t, registry, uploadOrigin, "org.example.player", "1.0.0"); err != nil {
		t.Fatalf("third-party install outside the reserved namespaces: %v", err)
	}
	// An official origin without a verified signer is not official.
	if _, err := installFrom(t, registry, Origin{SourceID: "official", Kind: OriginOfficial}, "app.velvetproject.other",
		"1.0.0"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unsigned official origin: %v", err)
	}
}

func TestIDsTheOfficialIndexListsAreReserved(t *testing.T) {
	registry := newOriginRegistry(t)
	if err := registry.RecordOfficialIDs(context.Background(), []string{"org.example.official-elsewhere"}); err != nil {
		t.Fatal(err)
	}
	if _, err := installFrom(t, registry, thirdPartyOrigin, "org.example.official-elsewhere", "1.0.0"); !errors.Is(err, ErrReservedID) {
		t.Fatalf("third-party install of an official index ID: %v", err)
	}
	if _, err := installFrom(t, registry, officialTestOrigin, "org.example.official-elsewhere", "1.0.0"); err != nil {
		t.Fatalf("official install: %v", err)
	}
}

func TestThirdPartyUpdatesCannotReplaceAnOfficialInstallation(t *testing.T) {
	ctx := context.Background()
	registry := newOriginRegistry(t)
	id := "app.velvetproject.user-data"
	if _, err := installFrom(t, registry, officialTestOrigin, id, "1.0.0"); err != nil {
		t.Fatal(err)
	}
	next, digest := originManifest(id, "9.0.0"), originDigest(id, "9.0.0")
	for _, origin := range []Origin{thirdPartyOrigin, uploadOrigin} {
		if _, err := registry.Upgrade(ctx, origin, next, []byte("package"), digest); !errors.Is(err, ErrReservedID) {
			t.Fatalf("upgrade from %s: %v", origin.SourceID, err)
		}
		if _, err := registry.StageUpdate(ctx, origin, next, []byte("package"), digest); !errors.Is(err, ErrReservedID) {
			t.Fatalf("staged update from %s: %v", origin.SourceID, err)
		}
		if _, err := registry.ApplyUpdate(ctx, origin, next, []byte("package"), digest, next.Permissions); !errors.Is(err, ErrReservedID) {
			t.Fatalf("applied update from %s: %v", origin.SourceID, err)
		}
	}
	items, err := registry.List(ctx)
	if err != nil || len(items) != 1 || items[0].Manifest.Version != "1.0.0" || items[0].Origin != officialTestOrigin ||
		items[0].PendingUpdate != nil || items[0].UpdateInProgress != nil {
		t.Fatalf("official installation changed: %+v %v", items, err)
	}
	// The bundle is first party too, so it keeps updating official installations.
	upgraded, err := registry.Upgrade(ctx, BundledOrigin(), next, []byte("package"), digest)
	if err != nil || upgraded.Origin.Kind != OriginBundled {
		t.Fatalf("bundled upgrade of an official installation: %+v %v", upgraded, err)
	}
}

func TestUpgradesKeepTheOriginClass(t *testing.T) {
	ctx := context.Background()
	registry := newOriginRegistry(t)
	id := "org.example.player"
	if _, err := installFrom(t, registry, thirdPartyOrigin, id, "1.0.0"); err != nil {
		t.Fatal(err)
	}
	next, digest := originManifest(id, "2.0.0"), originDigest(id, "2.0.0")
	if _, err := registry.Upgrade(ctx, BundledOrigin(), next, []byte("package"), digest); !errors.Is(err, ErrOriginMismatch) {
		t.Fatalf("first-party upgrade of a third-party installation: %v", err)
	}
	upgraded, err := registry.Upgrade(ctx, uploadOrigin, next, []byte("package"), digest)
	if err != nil || upgraded.Origin != uploadOrigin {
		t.Fatalf("third-party upgrade: %+v %v", upgraded, err)
	}
}

func TestAReinstallFromAnotherOriginClassStartsWithEmptyData(t *testing.T) {
	ctx := context.Background()
	registry := newOriginRegistry(t)
	credentials, broker := &recordingEraser{}, &recordingEraser{}
	registry.SetProviderCredentialEraser(credentials)
	mux := NewCapabilityMux()
	if err := mux.RegisterDataOwner(broker); err != nil {
		t.Fatal(err)
	}
	registry.SetCapabilityMux(mux)
	id := "org.example.metadata"
	if _, err := installFrom(t, registry, thirdPartyOrigin, id, "1.0.0"); err != nil {
		t.Fatal(err)
	}
	data := filepath.Join(registry.extensionRoot(id), "data")
	writeData := func() {
		t.Helper()
		if err := os.MkdirAll(data, 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(data, "kept"), []byte("third-party data"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeData()
	if err := registry.Uninstall(ctx, id, false); err != nil {
		t.Fatal(err)
	}
	// The same class reuses the kept data.
	if _, err := installFrom(t, registry, uploadOrigin, id, "1.1.0"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(data, "kept")); err != nil || len(credentials.erased) != 0 || len(broker.erased) != 0 {
		t.Fatalf("same-class reinstall lost its data: %v %v %v", err, credentials.erased, broker.erased)
	}
	if err := registry.Uninstall(ctx, id, false); err != nil {
		t.Fatal(err)
	}
	// The ID is now official; its first-party install must not inherit anything.
	if err := registry.RecordOfficialIDs(ctx, []string{id}); err != nil {
		t.Fatal(err)
	}
	if _, err := installFrom(t, registry, officialTestOrigin, id, "2.0.0"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(data, "kept")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("data kept across origin classes: %v", err)
	}
	if len(credentials.erased) != 1 || credentials.erased[0] != id || len(broker.erased) != 1 || broker.erased[0] != id {
		t.Fatalf("credentials %v, broker data %v", credentials.erased, broker.erased)
	}
}

func TestReinstallingAReservedIDFromAnUploadAfterUninstallIsRefused(t *testing.T) {
	ctx := context.Background()
	registry := newOriginRegistry(t)
	id := "app.velvetproject.people-identification"
	if _, err := installFrom(t, registry, officialTestOrigin, id, "1.0.0"); err != nil {
		t.Fatal(err)
	}
	data := filepath.Join(registry.extensionRoot(id), "data")
	if err := os.MkdirAll(data, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "faces"), []byte("vectors"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := registry.Uninstall(ctx, id, false); err != nil {
		t.Fatal(err)
	}
	if _, err := installFrom(t, registry, uploadOrigin, id, "9.0.0"); !errors.Is(err, ErrReservedID) {
		t.Fatalf("upload after uninstall: %v", err)
	}
	if _, err := installFrom(t, registry, BundledOrigin(), id, "1.0.0"); err != nil {
		t.Fatal(err)
	}
	if payload, err := os.ReadFile(filepath.Join(data, "faces")); err != nil || string(payload) != "vectors" {
		t.Fatalf("first-party reinstall lost its data: %q %v", payload, err)
	}
}

func TestInstallationsWithoutARecordedOriginAreInferredByNamespace(t *testing.T) {
	ctx := context.Background()
	registry := newOriginRegistry(t)
	legacy := []Installation{}
	for _, id := range []string{"app.velvetproject.user-data", "org.example.player"} {
		legacy = append(legacy, Installation{Manifest: originManifest(id, "1.0.0"), Digest: originDigest(id, "1.0.0"),
			State: StateAwaitingReview, GrantedPermissions: []Permission{}, AppliedMigrations: []string{}})
	}
	payload, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(registry.registryPath, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	items, err := registry.List(ctx)
	if err != nil || len(items) != 2 || items[0].Origin.Kind != OriginOfficial || !items[0].Origin.Inferred ||
		items[1].Origin.Kind != OriginThirdParty || !items[1].Origin.Inferred {
		t.Fatalf("inferred origins: %+v %v", items, err)
	}
	// The existing official install keeps receiving official updates.
	next := originManifest("app.velvetproject.user-data", "2.0.0")
	if _, err := registry.Upgrade(ctx, uploadOrigin, next, []byte("package"), originDigest(next.ID, "2.0.0")); !errors.Is(err, ErrReservedID) {
		t.Fatalf("third-party takeover of a legacy install: %v", err)
	}
	if _, err := registry.Upgrade(ctx, officialTestOrigin, next, []byte("package"), originDigest(next.ID, "2.0.0")); err != nil {
		t.Fatalf("official update of a legacy install: %v", err)
	}
}
