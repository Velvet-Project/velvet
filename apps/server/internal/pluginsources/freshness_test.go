package pluginsources_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/pluginsign"
	"github.com/Velvet-Project/velvet-server/internal/pluginsources"
)

// publishOfficial serves a signed official index with the given freshness
// fields, offering versions 0.1.0 and 0.2.0.
func (f fixture) publishOfficial(t *testing.T, serial *uint64, expires *time.Time, revoked ...pluginsources.RevokedVersion) {
	t.Helper()
	plugin := pluginsources.Plugin{ID: pluginID, Name: "User data", Description: "Test"}
	for _, version := range []string{"0.1.0", "0.2.0"} {
		body := extensionPackage(t, pluginID, version)
		f.authority.ServeSigned(t, f.fetcher, "https://plugins.example.test/official/"+version+".vpkg", body)
		plugin.Versions = append(plugin.Versions, pluginsources.Version{Version: version, MinServerVersion: "0.9.0",
			URL: version + ".vpkg", SHA256: checksum(body), ReleasedAt: time.Date(2026, 10, 6, 0, 0, 0, 0, time.UTC),
			SigstoreBundle: version + ".vpkg.sigstore.json"})
	}
	f.serveSignedIndex(t, officialURL, pluginsources.Index{SchemaVersion: "1", Name: "Official", Serial: serial,
		Expires: expires, Revoked: revoked, Plugins: []pluginsources.Plugin{plugin}})
}

func serial(value uint64) *uint64 { return &value }

func availableErr(t *testing.T, catalog *pluginsources.Catalog) error {
	t.Helper()
	_, err := catalog.Available(context.Background())
	return err
}

func TestOfficialIndexSerialRejectsRollbackOnceSeen(t *testing.T) {
	f := newFixture(t, "1.0.0")
	f.publishOfficial(t, nil, nil)
	if err := availableErr(t, f.catalog); err != nil {
		t.Fatalf("an index without a serial is accepted at first: %v", err)
	}
	f.publishOfficial(t, serial(5), nil)
	if err := availableErr(t, f.catalog); err != nil {
		t.Fatalf("serial 5: %v", err)
	}
	for name, older := range map[string]*uint64{"lower serial": serial(4), "no serial": nil} {
		f.publishOfficial(t, older, nil)
		if err := availableErr(t, f.catalog); !errors.Is(err, pluginsources.ErrIndexRollback) {
			t.Fatalf("%s after serial 5: %v", name, err)
		}
		_, err := f.catalog.Install(context.Background(), pluginsources.InstallRequest{SourceID: pluginsources.OfficialID,
			ExtensionID: pluginID, Version: "0.1.0"})
		if !errors.Is(err, pluginsources.ErrIndexRollback) {
			t.Fatalf("install from a %s: %v", name, err)
		}
	}
	for _, accepted := range []uint64{5, 6} {
		f.publishOfficial(t, serial(accepted), nil)
		if err := availableErr(t, f.catalog); err != nil {
			t.Fatalf("serial %d: %v", accepted, err)
		}
	}
}

func TestOfficialIndexSerialPersistsAcrossRestarts(t *testing.T) {
	dir := t.TempDir()
	f := newFixture(t, "1.0.0")
	restarted := func() *pluginsources.Catalog {
		return pluginsources.NewCatalog(pluginsources.CatalogConfig{
			Policy: pluginsources.Config{OfficialURL: officialURL}, ServerVersion: "1.0.0",
			Sources: f.store, Fetcher: f.fetcher, Installer: f.installer, StateDir: dir,
			Signatures: f.authority.Verifier(t, pluginsign.OfficialIdentities...),
		})
	}
	f.publishOfficial(t, serial(9), nil)
	if err := availableErr(t, restarted()); err != nil {
		t.Fatal(err)
	}
	f.publishOfficial(t, serial(8), nil)
	if err := availableErr(t, restarted()); !errors.Is(err, pluginsources.ErrIndexRollback) {
		t.Fatalf("rollback after a restart: %v", err)
	}
}

func TestAnUnsignedOfficialIndexCannotRaiseTheSerial(t *testing.T) {
	f := newFixture(t, "1.0.0")
	f.publishOfficial(t, serial(100), nil)
	// The bundle beside the index no longer signs it.
	f.fetcher.Serve(officialURL+pluginsign.BundleSuffix, f.authority.Sign(t, releaseSigner, []byte("other")))
	if err := availableErr(t, f.catalog); err != nil {
		t.Fatalf("an unverified index stays listed: %v", err)
	}
	f.publishOfficial(t, serial(5), nil)
	if err := availableErr(t, f.catalog); err != nil {
		t.Fatalf("the unverified serial was recorded: %v", err)
	}
}

func TestAnExpiredOfficialIndexIsRejected(t *testing.T) {
	f := newFixture(t, "1.0.0")
	past := time.Now().Add(-time.Minute)
	f.publishOfficial(t, serial(1), &past)
	if err := availableErr(t, f.catalog); !errors.Is(err, pluginsources.ErrIndexExpired) {
		t.Fatalf("expired index: %v", err)
	}
	future := time.Now().Add(time.Hour)
	f.publishOfficial(t, serial(1), &future)
	if err := availableErr(t, f.catalog); err != nil {
		t.Fatalf("current index: %v", err)
	}
}

func TestRevokedVersionsAreNeitherOfferedNorInstalled(t *testing.T) {
	f := newFixture(t, "1.0.0")
	f.installer.installed = append(f.installer.installed, installedFixture("0.1.0"))
	f.publishOfficial(t, serial(1), nil, pluginsources.RevokedVersion{ID: pluginID, Version: "0.2.0"})
	available, err := f.catalog.Available(context.Background())
	if err != nil || len(available.Items) != 1 {
		t.Fatalf("available: %+v %v", available, err)
	}
	item := available.Items[0]
	if item.UpdateAvailable {
		t.Fatalf("a revoked version is offered as an update: %+v", item)
	}
	for _, version := range item.Versions {
		if version.Revoked != (version.Version == "0.2.0") {
			t.Fatalf("revocation of %s: %v", version.Version, version.Revoked)
		}
	}
	f.installer.installed = nil
	_, err = f.catalog.Install(context.Background(), pluginsources.InstallRequest{SourceID: pluginsources.OfficialID,
		ExtensionID: pluginID, Version: "0.2.0"})
	if !errors.Is(err, pluginsources.ErrVersionRevoked) || len(f.installer.actions) != 0 {
		t.Fatalf("revoked install: %v %v", err, f.installer.actions)
	}
	// A later signed index that no longer lists it lifts the revocation.
	f.publishOfficial(t, serial(2), nil)
	if _, err := f.catalog.Install(context.Background(), pluginsources.InstallRequest{SourceID: pluginsources.OfficialID,
		ExtensionID: pluginID, Version: "0.2.0"}); err != nil {
		t.Fatalf("install after the revocation was lifted: %v", err)
	}
	if got := f.installer.installed; len(got) != 1 || got[0].Origin.Kind != extensions.OriginOfficial {
		t.Fatalf("installed: %+v", got)
	}
}

// A bundled release the official index revokes is not applied at start.
func TestBundledUpgradeSkipsARevokedVersion(t *testing.T) {
	ctx := context.Background()
	current := upgradePackage(t, "0.1.0", runTasks, nil)
	f := newUpgradeFixture(t, true, bundledVersion{version: "0.2.0", body: upgradePackage(t, "0.2.0", runTasks, nil)})
	f.install(t, current, runTasks)
	official := newFixture(t, "1.0.0")
	f.catalog = pluginsources.NewCatalog(pluginsources.CatalogConfig{
		Policy:        pluginsources.Config{OfficialURL: officialURL, BundledDir: f.dir, AutoUpgradeBundled: true},
		ServerVersion: "1.0.0", Sources: official.store, Fetcher: official.fetcher, Installer: f.registry,
		Signatures: official.authority.Verifier(t, pluginsign.OfficialIdentities...),
	})
	official.publishOfficial(t, serial(1), nil, pluginsources.RevokedVersion{ID: upgradePluginID, Version: "0.2.0"})
	if _, err := f.catalog.Available(ctx); err != nil {
		t.Fatal(err)
	}
	if results := f.run(t); len(results) != 0 {
		t.Fatalf("a revoked bundled version was applied: %#v", results)
	}
	if item := f.installed(t); item.Manifest.Version != "0.1.0" {
		t.Fatalf("installed = %s", item.Manifest.Version)
	}
}
