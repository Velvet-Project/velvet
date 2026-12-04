package pluginsetup_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/pluginsetup"
	"github.com/Velvet-Project/velvet-server/internal/pluginsign"
	"github.com/Velvet-Project/velvet-server/internal/pluginsign/signtest"
	"github.com/Velvet-Project/velvet-server/internal/pluginsources"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/userdata"
)

const (
	indexURL   = "https://plugins.example.test/index.json"
	userDataID = "app.velvetproject.user-data"
	optionalID = "app.velvetproject.optional"
)

type fixture struct {
	setup    *pluginsetup.Setup
	registry *extensions.Registry
	database *storage.Database
	dsn      string
	catalog  *pluginsources.Catalog
}

// newFixture wires the step to real storage, a real extension registry, and
// a plugin catalog whose official source serves user-data and an optional
// plugin from memory.
func newFixture(t *testing.T) fixture {
	t.Helper()
	dsn := storagetest.DSN(t)
	database, err := storage.Open(context.Background(), storage.Config{DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	registry, err := extensions.NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fetcher := pluginsources.NewMemoryFetcher()
	authority := signtest.New(t)
	plugins := []pluginsources.Plugin{}
	for _, manifest := range []extensions.Manifest{
		testManifest(userDataID, true, extensions.PermissionUserData),
		testManifest(optionalID, false, extensions.PermissionCatalogRead),
	} {
		body := packageFor(t, manifest)
		url := "https://plugins.example.test/" + manifest.ID + ".vpkg"
		authority.ServeSigned(t, fetcher, url, body)
		sum := sha256.Sum256(body)
		plugins = append(plugins, pluginsources.Plugin{ID: manifest.ID, Name: manifest.Name, Description: "Test",
			Versions: []pluginsources.Version{{Version: manifest.Version, MinServerVersion: "0.1.0", URL: url,
				SHA256: hex.EncodeToString(sum[:]), ReleasedAt: time.Date(2026, 10, 6, 0, 0, 0, 0, time.UTC), Changelog: "Test",
				SigstoreBundle: url + pluginsign.BundleSuffix}}})
	}
	index, err := json.Marshal(pluginsources.Index{SchemaVersion: "1", Name: "Test", Plugins: plugins})
	if err != nil {
		t.Fatal(err)
	}
	authority.ServeSigned(t, fetcher, indexURL, index)
	catalog := pluginsources.NewCatalog(pluginsources.CatalogConfig{Policy: pluginsources.Config{OfficialURL: indexURL},
		ServerVersion: "1.0.0", Sources: database, Fetcher: fetcher, Installer: registry,
		Signatures: authority.Verifier(t, pluginsign.OfficialIdentities...)})
	return fixture{setup: pluginsetup.New(pluginsetup.Config{Settings: database, Catalog: catalog, Plugins: registry}),
		registry: registry, database: database, dsn: dsn, catalog: catalog}
}

func testManifest(id string, sensitive bool, permissions ...extensions.Permission) extensions.Manifest {
	return extensions.Manifest{ID: id, Name: id, Version: "0.1.0", ContractRange: extensions.ContractVersion,
		Executable: "plugin.wasm", Permissions: permissions, SensitiveData: sensitive,
		Limits: extensions.Limits{TimeoutSeconds: 5, MaxConcurrentTasks: 1, MaxEventRetries: 3,
			MaxStorageBytes: 1 << 20, MaxResponseBytes: 1 << 20}}
}

func packageFor(t *testing.T, manifest extensions.Manifest) []byte {
	t.Helper()
	manifestBytes, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	executable := []byte("\x00asm fixture")
	hash := sha256.New()
	hash.Write(manifestBytes)
	hash.Write([]byte{0})
	hash.Write(executable)
	envelope, err := json.Marshal(extensions.PackageEnvelope{Manifest: manifestBytes,
		Executable: base64.StdEncoding.EncodeToString(executable), Digest: hex.EncodeToString(hash.Sum(nil))})
	if err != nil {
		t.Fatal(err)
	}
	return envelope
}

func userDataSelection() pluginsetup.Selection {
	return pluginsetup.Selection{SourceID: pluginsources.OfficialID, ExtensionID: userDataID, Version: "0.1.0",
		Permissions: []extensions.Permission{extensions.PermissionUserData}, SensitiveData: true}
}

func (f fixture) status(t *testing.T) pluginsetup.Status {
	t.Helper()
	status, err := f.setup.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return status
}

func (f fixture) installed(t *testing.T) map[string]extensions.Installation {
	t.Helper()
	items, err := f.registry.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]extensions.Installation{}
	for _, item := range items {
		byID[item.Manifest.ID] = item
	}
	return byID
}

func TestAFreshInstallationOffersTheStep(t *testing.T) {
	f := newFixture(t)
	if status := f.status(t); status.State != pluginsetup.StatePending || !status.Offer {
		t.Fatalf("fresh installation: %#v", status)
	}
}

func TestConfirmInstallsAndEnablesExactlyTheSelectedPlugins(t *testing.T) {
	f := newFixture(t)
	results, err := f.setup.Confirm(context.Background(), []pluginsetup.Selection{userDataSelection()})
	if err != nil || len(results) != 1 || results[0].Outcome != pluginsetup.OutcomeEnabled || results[0].Err != nil ||
		results[0].Installation == nil || results[0].Installation.State != extensions.StateEnabled {
		t.Fatalf("confirm: %#v %v", results, err)
	}
	installed := f.installed(t)
	if len(installed) != 1 || installed[userDataID].State != extensions.StateEnabled ||
		len(installed[userDataID].GrantedPermissions) != 1 ||
		installed[userDataID].GrantedPermissions[0] != extensions.PermissionUserData {
		t.Fatalf("installed set is not exactly the selection: %#v", installed)
	}
	if status := f.status(t); status.State != pluginsetup.StateCompleted || status.Offer {
		t.Fatalf("after confirm: %#v", status)
	}
	if _, err := f.setup.Confirm(context.Background(), []pluginsetup.Selection{{SourceID: pluginsources.OfficialID,
		ExtensionID: optionalID, Version: "0.1.0"}}); !errors.Is(err, pluginsetup.ErrFinished) {
		t.Fatalf("a second confirmation ran: %v", err)
	}
	if status, err := f.setup.Skip(context.Background()); err != nil || status.State != pluginsetup.StateCompleted {
		t.Fatalf("skip after confirm changed the record: %#v %v", status, err)
	}
	if len(f.installed(t)) != 1 {
		t.Fatalf("a finished step installed more plugins: %#v", f.installed(t))
	}
}

func TestTheRecordedStateOutlivesTheProcess(t *testing.T) {
	f := newFixture(t)
	if _, err := f.setup.Skip(context.Background()); err != nil {
		t.Fatal(err)
	}
	reopened, err := storage.Open(context.Background(), storage.Config{DSN: f.dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	restarted := pluginsetup.New(pluginsetup.Config{Settings: reopened, Catalog: f.catalog, Plugins: f.registry})
	status, err := restarted.Status(context.Background())
	if err != nil || status.State != pluginsetup.StateSkipped || status.Offer {
		t.Fatalf("restarted status: %#v %v", status, err)
	}
}

func TestSkipRecordsTheStepWithoutInstalling(t *testing.T) {
	f := newFixture(t)
	status, err := f.setup.Skip(context.Background())
	if err != nil || status.State != pluginsetup.StateSkipped || status.Offer {
		t.Fatalf("skip: %#v %v", status, err)
	}
	if _, err := f.setup.Confirm(context.Background(), []pluginsetup.Selection{userDataSelection()}); !errors.Is(err, pluginsetup.ErrFinished) {
		t.Fatalf("confirm after skip: %v", err)
	}
	if len(f.installed(t)) != 0 {
		t.Fatalf("skip installed plugins: %#v", f.installed(t))
	}
}

func TestPluginsAskingBeyondConsentWaitForReview(t *testing.T) {
	f := newFixture(t)
	noSensitiveConsent := userDataSelection()
	noSensitiveConsent.SensitiveData = false
	noPermissionConsent := pluginsetup.Selection{SourceID: pluginsources.OfficialID, ExtensionID: optionalID, Version: "0.1.0"}
	results, err := f.setup.Confirm(context.Background(), []pluginsetup.Selection{noSensitiveConsent, noPermissionConsent})
	if err != nil || len(results) != 2 {
		t.Fatalf("confirm: %#v %v", results, err)
	}
	for _, result := range results {
		if result.Outcome != pluginsetup.OutcomeReviewRequired {
			t.Fatalf("%s was enabled without consent: %#v", result.ExtensionID, result)
		}
	}
	for id, item := range f.installed(t) {
		if item.State != extensions.StateAwaitingReview || len(item.GrantedPermissions) != 0 {
			t.Fatalf("%s left review: %#v", id, item)
		}
	}
}

func TestOneFailedPluginDoesNotStopTheOthers(t *testing.T) {
	f := newFixture(t)
	missing := pluginsetup.Selection{SourceID: pluginsources.OfficialID, ExtensionID: optionalID, Version: "9.9.9"}
	results, err := f.setup.Confirm(context.Background(), []pluginsetup.Selection{missing, userDataSelection()})
	if err != nil || len(results) != 2 {
		t.Fatalf("confirm: %#v %v", results, err)
	}
	if results[0].Outcome != pluginsetup.OutcomeFailed || !errors.Is(results[0].Err, pluginsources.ErrVersionNotFound) {
		t.Fatalf("missing version: %#v", results[0])
	}
	if results[1].Outcome != pluginsetup.OutcomeEnabled {
		t.Fatalf("later plugin: %#v", results[1])
	}
}

func TestInvalidSelectionsLeaveTheStepPending(t *testing.T) {
	f := newFixture(t)
	duplicate := []pluginsetup.Selection{userDataSelection(), userDataSelection()}
	blank := []pluginsetup.Selection{{ExtensionID: userDataID, Version: "0.1.0"}}
	overConsented := userDataSelection()
	overConsented.Permissions = make([]extensions.Permission, 9)
	tooMany := make([]pluginsetup.Selection, pluginsetup.MaxSelections+1)
	for name, selections := range map[string][]pluginsetup.Selection{"duplicate": duplicate, "blank source": blank, "too many": tooMany,
		"oversized consent": {overConsented}} {
		if _, err := f.setup.Confirm(context.Background(), selections); !errors.Is(err, pluginsetup.ErrInvalidSelection) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if status := f.status(t); status.State != pluginsetup.StatePending || !status.Offer {
		t.Fatalf("invalid selections changed the step: %#v", status)
	}
}

func TestAnInstallationWithPluginsIsNotOfferedTheStep(t *testing.T) {
	f := newFixture(t)
	if _, err := f.catalog.Install(context.Background(), pluginsources.InstallRequest{SourceID: pluginsources.OfficialID,
		ExtensionID: optionalID, Version: "0.1.0"}); err != nil {
		t.Fatal(err)
	}
	if status := f.status(t); status.State != pluginsetup.StatePending || status.Offer {
		t.Fatalf("installation with a plugin: %#v", status)
	}
	results, err := f.setup.Confirm(context.Background(), []pluginsetup.Selection{{SourceID: pluginsources.OfficialID,
		ExtensionID: optionalID, Version: "0.1.0", Permissions: []extensions.Permission{extensions.PermissionCatalogRead}}})
	if err != nil || results[0].Outcome != pluginsetup.OutcomeAlreadyInstalled {
		t.Fatalf("already installed plugin: %#v %v", results, err)
	}
	if f.installed(t)[optionalID].State != extensions.StateAwaitingReview {
		t.Fatalf("setup changed an existing plugin: %#v", f.installed(t)[optionalID])
	}
}

// TestConfirmInstallsFromTheBundleWhileOffline confirms a recommended plugin
// shipped with the server while the official source is unreachable.
func TestConfirmInstallsFromTheBundleWhileOffline(t *testing.T) {
	f := newFixture(t)
	dir := t.TempDir()
	body := packageFor(t, testManifest(optionalID, false, extensions.PermissionCatalogRead))
	sum := sha256.Sum256(body)
	index, err := json.Marshal(pluginsources.Index{SchemaVersion: "1", Name: "Bundled", Plugins: []pluginsources.Plugin{{
		ID: optionalID, Name: optionalID, Description: "Test", Classification: pluginsources.ClassificationRecommended,
		Permissions: []extensions.Permission{extensions.PermissionCatalogRead},
		Versions: []pluginsources.Version{{Version: "0.1.0", MinServerVersion: "0.1.0", URL: "optional-0.1.0.vpkg",
			SHA256: hex.EncodeToString(sum[:]), ReleasedAt: time.Date(2026, 10, 10, 0, 0, 0, 0, time.UTC), Changelog: "Test"}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	for name, bytes := range map[string][]byte{"index.json": index, "optional-0.1.0.vpkg": body} {
		if err := os.WriteFile(filepath.Join(dir, name), bytes, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	offline := pluginsources.NewCatalog(pluginsources.CatalogConfig{
		Policy:        pluginsources.Config{OfficialURL: indexURL, BundledDir: dir},
		ServerVersion: "1.0.0", Sources: f.database, Fetcher: pluginsources.NewMemoryFetcher(), Installer: f.registry})
	setup := pluginsetup.New(pluginsetup.Config{Settings: f.database, Catalog: offline, Plugins: f.registry})
	results, err := setup.Confirm(context.Background(), []pluginsetup.Selection{{SourceID: pluginsources.BundledID,
		ExtensionID: optionalID, Version: "0.1.0", Permissions: []extensions.Permission{extensions.PermissionCatalogRead}}})
	if err != nil || len(results) != 1 || results[0].Outcome != pluginsetup.OutcomeEnabled || results[0].Err != nil {
		t.Fatalf("bundled confirm: %#v %v", results, err)
	}
	if installed := f.installed(t); len(installed) != 1 || installed[optionalID].State != extensions.StateEnabled {
		t.Fatalf("bundled plugin was not enabled: %#v", installed)
	}
}

func TestUserDataCanBeEnabledBrowserOnlyWithoutGrantingServerStorage(t *testing.T) {
	f := newFixture(t)
	selection := userDataSelection()
	selection.Permissions = nil
	results, err := f.setup.Confirm(context.Background(), []pluginsetup.Selection{selection})
	if err != nil || len(results) != 1 || results[0].Outcome != pluginsetup.OutcomeEnabled {
		t.Fatalf("browser-only enable: %#v %v", results, err)
	}
	item := f.installed(t)[userDataID]
	if item.State != extensions.StateEnabled || len(item.GrantedPermissions) != 0 {
		t.Fatalf("browser-only consent granted server storage: %#v", item)
	}
	if _, err := f.registry.UserDataProvider(context.Background()); !errors.Is(err, userdata.ErrUnavailable) {
		t.Fatalf("browser-only plugin exposed server storage: %v", err)
	}
}
