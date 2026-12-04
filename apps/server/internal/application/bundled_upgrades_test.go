package application_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/application"
	"github.com/Velvet-Project/velvet-server/internal/buildinfo"
	"github.com/Velvet-Project/velvet-server/internal/config"
	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/pluginsources"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"
)

const startupUpgradePluginID = "app.velvetproject.user-data"

func startupUpgradePackage(t *testing.T, version string) []byte {
	t.Helper()
	manifest := extensions.Manifest{
		ID: startupUpgradePluginID, Name: "User data", Version: version, ContractRange: extensions.ContractVersion,
		Executable: "user-data.wasm", Permissions: []extensions.Permission{extensions.PermissionTasksRun},
		Tasks: []string{"migrate"}, Limits: extensions.Limits{TimeoutSeconds: 5, MaxConcurrentTasks: 1,
			MaxEventRetries: 3, MaxStorageBytes: 1 << 20, MaxResponseBytes: 1 << 20},
	}
	manifestBytes, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	executable := []byte("\x00asm fixture " + version)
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

// installedRoot is an extension root where version 0.1.0 is installed and
// enabled, as an earlier server left it.
func installedRoot(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	root := t.TempDir()
	registry, err := extensions.NewRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	manifest, executable, digest, err := extensions.VerifyPackage(startupUpgradePackage(t, "0.1.0"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Install(ctx, extensions.BundledOrigin(), manifest, executable, digest); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Approve(ctx, manifest.ID, digest, manifest.Permissions); err != nil {
		t.Fatal(err)
	}
	return root
}

// bundleDir ships version 0.2.0. A wrong index checksum makes it fail to verify.
func bundleDir(t *testing.T, wrongChecksum bool) string {
	t.Helper()
	dir := t.TempDir()
	body := startupUpgradePackage(t, "0.2.0")
	if err := os.WriteFile(filepath.Join(dir, "user-data-0.2.0.vpkg"), body, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	if wrongChecksum {
		sum = sha256.Sum256([]byte("another package"))
	}
	index, err := json.Marshal(map[string]any{"schemaVersion": "1", "name": "Bundled", "plugins": []any{map[string]any{
		"id": startupUpgradePluginID, "name": "User data", "description": "Test", "classification": "recommended",
		"versions": []any{map[string]any{"version": "0.2.0", "minServerVersion": "0.0.1",
			"url": "user-data-0.2.0.vpkg", "sha256": hex.EncodeToString(sum[:]),
			"releasedAt": "2026-11-19T00:00:00Z", "changelog": "Bundled"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.json"), index, 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func startWithBundle(t *testing.T, dsn, root, bundle string, autoUpgrade bool) {
	t.Helper()
	app, err := application.New(context.Background(), config.Config{
		HTTPAddress: ":8080", ShutdownTimeout: time.Second, DatabaseDriver: "postgres", DatabaseDSN: dsn,
		ExtensionRoot: root, LogLevel: "info",
		PluginSources: pluginsources.Config{BundledDir: bundle, AutoUpgradeBundled: autoUpgrade},
		// A released server version: bundled versions must satisfy its minimum.
	}, buildinfo.Info{Version: "1.0.0"})
	if err != nil {
		t.Fatalf("start application: %v", err)
	}
	if err := app.Close(); err != nil {
		t.Fatalf("close application: %v", err)
	}
}

func installedPlugin(t *testing.T, root string) extensions.Installation {
	t.Helper()
	registry, err := extensions.NewRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	items, err := registry.List(context.Background())
	if err != nil || len(items) != 1 {
		t.Fatalf("installed plugins: %#v %v", items, err)
	}
	return items[0]
}

// On start, an installed first-party plugin follows the newer
// version the server ships, unless the setting is off; a bundle that does not
// verify keeps the installed version and never stops the server.
func TestStartupUpgradesInstalledBundledPlugins(t *testing.T) {
	t.Run("upgraded and audited", func(t *testing.T) {
		dsn := storagetest.DSN(t)
		root := installedRoot(t)
		startWithBundle(t, dsn, root, bundleDir(t, false), true)
		item := installedPlugin(t, root)
		if item.Manifest.Version != "0.2.0" || item.State != extensions.StateEnabled ||
			len(item.GrantedPermissions) != 1 || item.GrantedPermissions[0] != extensions.PermissionTasksRun {
			t.Fatalf("plugin after start = %#v", item)
		}
		database, err := storage.Open(context.Background(), storage.Config{DSN: dsn})
		if err != nil {
			t.Fatal(err)
		}
		defer database.Close()
		events, err := database.ListAuthorizationAuditEvents(context.Background(), 100)
		if err != nil {
			t.Fatal(err)
		}
		audited := false
		for _, event := range events {
			if event.Action == "plugin.bundled_upgrade" && event.Outcome == "upgraded" &&
				event.Target == startupUpgradePluginID+"@0.2.0" && event.ActorKind == "system" {
				audited = true
			}
		}
		if !audited {
			t.Fatalf("no audit event for the upgrade: %#v", events)
		}
	})
	t.Run("setting off", func(t *testing.T) {
		root := installedRoot(t)
		startWithBundle(t, storagetest.DSN(t), root, bundleDir(t, false), false)
		if item := installedPlugin(t, root); item.Manifest.Version != "0.1.0" || item.State != extensions.StateEnabled ||
			item.PendingUpdate != nil {
			t.Fatalf("plugin changed with the setting off: %#v", item)
		}
	})
	t.Run("a bundle that does not verify", func(t *testing.T) {
		root := installedRoot(t)
		startWithBundle(t, storagetest.DSN(t), root, bundleDir(t, true), true)
		item := installedPlugin(t, root)
		if item.Manifest.Version != "0.1.0" || item.State != extensions.StateEnabled || item.UpdateFailure == nil ||
			item.UpdateFailure.Reason != extensions.UpdateVerificationFailed {
			t.Fatalf("plugin after a bad bundle = %#v (failure %#v)", item, item.UpdateFailure)
		}
	})
}
