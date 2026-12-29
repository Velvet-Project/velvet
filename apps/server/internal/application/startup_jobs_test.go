package application_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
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

const startupLibraryID = "00000000-0000-4000-8000-000000000001"

// queueStartupJob leaves a queued job in the database, as a server that stopped does.
func queueStartupJob(t *testing.T, dsn string, params storage.CreateJobParams) (*storage.Database, string) {
	t.Helper()
	database, err := storage.Open(context.Background(), storage.Config{DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	params.LibraryID, params.MaxAttempts, params.ProgressTotal, params.ProgressUnit = startupLibraryID, 3, 1, "task"
	job, _, err := database.CreateJob(context.Background(), params)
	if err != nil {
		t.Fatal(err)
	}
	return database, job.ID
}

func awaitStartupJob(t *testing.T, database *storage.Database, id string) storage.Job {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		job, err := database.GetJob(context.Background(), startupLibraryID, id)
		if err != nil {
			t.Fatal(err)
		}
		if job.Status == storage.JobSucceeded || job.Status == storage.JobFailed || job.Status == storage.JobCancelled {
			return job
		}
		if time.Now().After(deadline) {
			t.Fatalf("the queued job never ran: %+v", job)
		}
	}
}

func startupConfig(dsn, root, bundle string) config.Config {
	return config.Config{HTTPAddress: ":8080", ShutdownTimeout: time.Second, DatabaseDriver: "postgres", DatabaseDSN: dsn,
		ExtensionRoot: root, LogLevel: "info",
		PluginSources: pluginsources.Config{BundledDir: bundle, AutoUpgradeBundled: bundle != ""}}
}

// Queued jobs are let go as the start's last step. Every start that ends in a server to serve with must take it:
// without it no queued job would ever run, and nothing else would say so.
func TestEveryStartRunsTheQueuedJobs(t *testing.T) {
	for name, start := range map[string]func(*testing.T) (root, bundle string){
		"without plugins":             func(*testing.T) (string, string) { return "", "" },
		"with an upgraded plugin":     func(t *testing.T) (string, string) { return installedRoot(t), bundleDir(t, false) },
		"with an upgrade that failed": func(t *testing.T) (string, string) { return installedRoot(t), bundleDir(t, true) },
	} {
		t.Run(name, func(t *testing.T) {
			dsn := storagetest.DSN(t)
			database, id := queueStartupJob(t, dsn, storage.CreateJobParams{Type: storage.JobTypeSyntheticMedia})
			root, bundle := start(t)
			app, err := application.New(context.Background(), startupConfig(dsn, root, bundle), buildinfo.Info{Version: "1.0.0"})
			if err != nil {
				t.Fatal(err)
			}
			defer app.Close()
			if job := awaitStartupJob(t, database, id); job.Status != storage.JobSucceeded || job.Attempt != 1 {
				t.Fatalf("queued job after the start: %+v", job)
			}
		})
	}
}

const versionPluginID = "app.velvetproject.version"

func versionPackage(t *testing.T, version string, migrations ...extensions.Migration) []byte {
	t.Helper()
	output := filepath.Join(t.TempDir(), "version-guest.wasm")
	command := exec.Command("go", "build", "-ldflags", "-X main.version="+version, "-o", output, "./testdata/version-guest")
	command.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if result, err := command.CombinedOutput(); err != nil {
		t.Fatalf("build version guest: %v: %s", err, result)
	}
	executable, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := json.Marshal(extensions.Manifest{ID: versionPluginID, Name: "Version", Version: version,
		ContractRange: extensions.ContractVersion, Executable: "version-guest.wasm",
		Permissions: []extensions.Permission{extensions.PermissionTasksRun}, Tasks: []string{"build", "migrate"},
		Migrations: migrations, Limits: extensions.Limits{TimeoutSeconds: 30, MaxConcurrentTasks: 1, MaxEventRetries: 3,
			MaxStorageBytes: 1 << 20, MaxResponseBytes: 1 << 20}})
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(append(append(append([]byte{}, manifest...), 0), executable...))
	envelope, err := json.Marshal(extensions.PackageEnvelope{Manifest: manifest,
		Executable: base64.StdEncoding.EncodeToString(executable), Digest: hex.EncodeToString(digest[:])})
	if err != nil {
		t.Fatal(err)
	}
	return envelope
}

// A plugin's upgrade can take longer than the recovery loop's interval. A queued task of that plugin waits for it
// and runs once, with the new version, instead of being refused until its attempts are gone.
func TestQueuedPluginTaskRunsOnceAfterALongUpgrade(t *testing.T) {
	ctx := context.Background()
	root, bundle := t.TempDir(), t.TempDir()
	registry, err := extensions.NewRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	manifest, executable, digest, err := extensions.VerifyPackage(versionPackage(t, "0.1.0"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Install(ctx, extensions.BundledOrigin(), manifest, executable, digest); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Approve(ctx, manifest.ID, digest, manifest.Permissions); err != nil {
		t.Fatal(err)
	}
	upgrade := versionPackage(t, "0.2.0", extensions.Migration{ID: "20260101000000_slow", Task: "migrate"})
	sum := sha256.Sum256(upgrade)
	index, err := json.Marshal(map[string]any{"schemaVersion": "1", "name": "Bundled", "plugins": []any{map[string]any{
		"id": versionPluginID, "name": "Version", "description": "Test", "classification": "recommended",
		"versions": []any{map[string]any{"version": "0.2.0", "minServerVersion": "0.0.1", "url": "version-0.2.0.vpkg",
			"sha256": hex.EncodeToString(sum[:]), "releasedAt": "2026-11-19T00:00:00Z", "changelog": "Bundled"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.WriteFile(filepath.Join(bundle, "version-0.2.0.vpkg"), upgrade, 0o644),
		os.WriteFile(filepath.Join(bundle, "index.json"), index, 0o644)); err != nil {
		t.Fatal(err)
	}
	dsn := storagetest.DSN(t)
	database, id := queueStartupJob(t, dsn, storage.CreateJobParams{Type: storage.JobTypeExtensionTask,
		OwnerExtensionID: versionPluginID, RequestJSON: json.RawMessage(`{"extensionId":"` + versionPluginID +
			`","taskName":"build","payload":{},"actorSubject":"system:test","actorRole":"admin"}`)})
	started := time.Now()
	app, err := application.New(ctx, startupConfig(dsn, root, bundle), buildinfo.Info{Version: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	if took := time.Since(started); took < 6*time.Second {
		t.Fatalf("the upgrade took only %v: it does not outlast the loop's interval", took)
	}
	if item := installedPlugin(t, root); item.Manifest.Version != "0.2.0" || item.State != extensions.StateEnabled {
		t.Fatalf("plugin after the start: %#v", item)
	}
	job := awaitStartupJob(t, database, id)
	var result struct {
		Build string `json:"build"`
	}
	if err := json.Unmarshal(job.ResultJSON, &result); err != nil {
		t.Fatal(err)
	}
	if job.Status != storage.JobSucceeded || job.Attempt != 1 || result.Build != "0.2.0" {
		t.Fatalf("status %s, attempt %d, build %q, error %+v", job.Status, job.Attempt, result.Build, job.Error)
	}
}
