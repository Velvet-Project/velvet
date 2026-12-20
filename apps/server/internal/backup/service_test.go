package backup_test

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/backup"
	"github.com/Velvet-Project/velvet-server/internal/clientbundle/clientbundletest"
	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

const libraryID = "00000000-0000-4000-8000-000000000001"

func TestInstallationBackupOmitsSensitiveExtensionPackageAndOwnedData(t *testing.T) {
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	registry, err := extensions.NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	install := func(id string, sensitive bool) {
		t.Helper()
		manifest := extensions.Manifest{ID: id, Name: id, Version: "1.0.0", ContractRange: extensions.ContractVersion,
			Executable: "extension.wasm", SensitiveData: sensitive,
			Permissions: []extensions.Permission{extensions.PermissionUserData},
			Limits: extensions.Limits{TimeoutSeconds: 5, MaxConcurrentTasks: 1, MaxEventRetries: 3,
				MaxStorageBytes: 1 << 20, MaxResponseBytes: 1 << 20}}
		digest := sha256.Sum256([]byte(id))
		if _, err := registry.Install(ctx, extensions.BundledOrigin(), manifest, []byte("wasm"), hex.EncodeToString(digest[:])); err != nil {
			t.Fatalf("install %s: %v", id, err)
		}
	}
	install("app.velvetproject.safe", false)
	install("app.velvetproject.people-identification", true)
	root := t.TempDir()
	service, err := backup.New(database, backup.Config{Root: root, Extensions: registry})
	if err != nil {
		t.Fatal(err)
	}
	created, err := service.Create(ctx, libraryID, backup.CreateRequest{})
	if err != nil {
		t.Fatalf("create backup: %v", err)
	}
	archive, err := zip.OpenReader(filepath.Join(root, created.ArtifactName))
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	var safeFound bool
	for _, entry := range archive.File {
		if strings.Contains(entry.Name, "people-identification") {
			t.Fatalf("general backup included sensitive extension entry %q", entry.Name)
		}
		if strings.Contains(entry.Name, "app.velvetproject.safe") {
			safeFound = true
		}
	}
	if !safeFound {
		t.Fatal("general backup unexpectedly omitted non-sensitive extension")
	}
}

func TestInstallationBackupSkipsClientPlugins(t *testing.T) {
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	registry, err := extensions.NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const hubID = "app.velvetproject.webxr-hub"
	manifest, bundle, digest, err := extensions.VerifyPackage(clientbundletest.Package(t, hubID, "0.1.0",
		clientbundletest.Bundle(t, clientbundletest.Options{})))
	if err != nil {
		t.Fatal(err)
	}
	origin := extensions.OfficialOrigin("official",
		"https://github.com/Velvet-Project/velvet-plugins/.github/workflows/release.yml@refs/tags/v0.1.0")
	if _, err := registry.Install(ctx, origin, manifest, bundle, digest); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Approve(ctx, hubID, digest, nil); err != nil {
		t.Fatal(err)
	}
	server := extensions.Manifest{ID: "app.velvetproject.safe", Name: "Safe", Version: "1.0.0",
		ContractRange: extensions.ContractVersion, Executable: "extension.wasm",
		Limits: extensions.Limits{TimeoutSeconds: 5, MaxConcurrentTasks: 1, MaxResponseBytes: 1 << 20}}
	serverDigest := sha256.Sum256([]byte(server.ID))
	if _, err := registry.Install(ctx, extensions.BundledOrigin(), server, []byte("wasm"), hex.EncodeToString(serverDigest[:])); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	service, err := backup.New(database, backup.Config{Root: root, Extensions: registry})
	if err != nil {
		t.Fatal(err)
	}
	created, err := service.Create(ctx, libraryID, backup.CreateRequest{})
	if err != nil {
		t.Fatalf("create backup: %v", err)
	}
	archive, err := zip.OpenReader(filepath.Join(root, created.ArtifactName))
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	names := map[string]bool{}
	for _, entry := range archive.File {
		names[entry.Name] = true
	}
	for _, name := range []string{"extension-packages/" + hubID + ".zip", "extensions/" + hubID + ".zip"} {
		if names[name] {
			t.Errorf("backup includes the client plugin entry %q", name)
		}
	}
	if !names["extension-packages/app.velvetproject.safe.zip"] {
		t.Error("backup omitted the server plugin package")
	}
}

func TestEncryptedBackupDryRunAndRestoreManagedMedia(t *testing.T) {
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	backupRoot, mediaRoot := t.TempDir(), t.TempDir()
	original := filepath.Join(mediaRoot, "images", "performers", "gallery", "source", "actor", "portrait.jpg")
	if err := os.MkdirAll(filepath.Dir(original), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(original, []byte("owned-image"), 0o640); err != nil {
		t.Fatal(err)
	}
	service, err := backup.New(database, backup.Config{Root: backupRoot, ManagedMediaRoot: mediaRoot, DatabaseDriver: "postgres", BuildVersion: "test", EncryptionKey: []byte("0123456789abcdef0123456789abcdef")})
	if err != nil {
		t.Fatal(err)
	}
	created, err := service.Create(ctx, libraryID, backup.CreateRequest{Encrypted: true, IncludeManagedMedia: true})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if !created.Encrypted || created.Status != "completed" || created.ArtifactSHA256 == "" {
		t.Fatalf("unexpected backup: %#v", created)
	}
	if err := os.Remove(original); err != nil {
		t.Fatal(err)
	}
	plan, err := service.PlanRestore(ctx, libraryID, created.ID, backup.RestoreRequest{})
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if len(plan.Conflicts) != 0 || len(plan.MissingManagedMedia) != 1 || plan.Confirmation == "" {
		t.Fatalf("unexpected plan: %#v", plan)
	}
	if _, err = service.ApplyRestore(ctx, libraryID, plan.RestoreID, "APPLY_RESTORE:wrong"); !errors.Is(err, backup.ErrInvalid) {
		t.Fatalf("expected confirmation rejection, got %v", err)
	}
	if _, err = service.ApplyRestore(ctx, libraryID, plan.RestoreID, plan.Confirmation); err != nil {
		t.Fatalf("apply: %v", err)
	}
	contents, err := os.ReadFile(original)
	if err != nil || string(contents) != "owned-image" {
		t.Fatalf("restored bytes: %q %v", contents, err)
	}
	items, err := service.List(ctx, libraryID)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) < 2 {
		t.Fatalf("expected source and pre-restore recovery backups, got %d", len(items))
	}
}

func TestRestoreRefusesManagedMediaOverwrite(t *testing.T) {
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	backupRoot, mediaRoot := t.TempDir(), t.TempDir()
	path := filepath.Join(mediaRoot, "clip.mp4")
	_ = os.WriteFile(path, []byte("old"), 0o640)
	service, _ := backup.New(database, backup.Config{Root: backupRoot, ManagedMediaRoot: mediaRoot})
	created, err := service.Create(ctx, libraryID, backup.CreateRequest{IncludeManagedMedia: true})
	if err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(path, []byte("new"), 0o640)
	plan, err := service.PlanRestore(ctx, libraryID, created.ID, backup.RestoreRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Conflicts) != 1 {
		t.Fatalf("expected one conflict: %#v", plan)
	}
	if _, err = service.ApplyRestore(ctx, libraryID, plan.RestoreID, plan.Confirmation); !errors.Is(err, backup.ErrConflict) {
		t.Fatalf("expected conflict, got %v", err)
	}
	run, err := database.GetRestoreRun(ctx, plan.RestoreID, libraryID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != "failed" || run.ErrorCode != "conflict" {
		t.Fatalf("restore failure was not durable: %#v", run)
	}
	contents, _ := os.ReadFile(path)
	if string(contents) != "new" {
		t.Fatalf("restore overwrote current media: %q", contents)
	}
}

func TestFreshDatabaseDiscoversCopiedBackupByStableID(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	first, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte("backup-audit-actor"))
	createdAudit, err := first.RecordAuthorizationAuditEvent(ctx, storage.RecordAuthorizationAuditEventParams{ActorKind: "system", ActorSubjectDigest: hex.EncodeToString(digest[:]), ActorRole: "system", Action: "backup.fixture", Outcome: "completed", RequestID: "backup-test"})
	if err != nil {
		t.Fatal(err)
	}
	creator, _ := backup.New(first, backup.Config{Root: root})
	created, err := creator.Create(ctx, libraryID, backup.CreateRequest{})
	if err != nil {
		t.Fatal(err)
	}
	_ = first.Close()
	second, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	restorer, _ := backup.New(second, backup.Config{Root: root})
	plan, err := restorer.PlanRestore(ctx, libraryID, created.ID, backup.RestoreRequest{})
	if err != nil {
		t.Fatalf("discover copied backup: %v", err)
	}
	if plan.BackupID != created.ID || plan.PlanDigest == "" {
		t.Fatalf("unexpected plan: %#v", plan)
	}
	if _, err = restorer.ApplyRestore(ctx, libraryID, plan.RestoreID, plan.Confirmation); err != nil {
		t.Fatalf("apply fresh restore: %v", err)
	}
	events, err := second.ListAuthorizationAuditEvents(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, event := range events {
		if event.ID == createdAudit.ID {
			found = true
		}
	}
	if !found {
		t.Fatalf("non-catalog Core state was not restored: %#v", events)
	}
}

func TestPersonalPluginRequiresEncryptedBackup(t *testing.T) {
	ctx := t.Context()
	db, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	root := t.TempDir()
	r, err := extensions.NewRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	key := bytes.Repeat([]byte{0x41}, 32)
	// Start with the pre-upgrade registry and an empty plugin.
	m := extensions.Manifest{ID: extensions.UserDataPluginID, Name: "test-user-data", Version: "1.0.0", ContractRange: extensions.ContractVersion, Executable: "user-data.wasm", SensitiveData: true, Resources: []string{extensions.UserDataResource}, Permissions: []extensions.Permission{extensions.PermissionUserData}, Limits: extensions.Limits{TimeoutSeconds: 10, MaxConcurrentTasks: 1, MaxStorageBytes: 1 << 20, MaxResponseBytes: 1 << 20}}
	digest := strings.Repeat("a", 64)
	if _, err = r.Install(ctx, extensions.BundledOrigin(), m, []byte("wasm"), digest); err != nil {
		t.Fatal(err)
	}
	if _, err = r.Approve(extensions.WithStorageReview(ctx), m.ID, digest, m.Permissions); err != nil {
		t.Fatal(err)
	}
	cfg := backup.Config{Root: t.TempDir(), Extensions: r, EncryptionKey: bytes.Repeat([]byte{0x42}, 32)}
	creator, err := backup.New(db, cfg)
	if err != nil {
		t.Fatal(err)
	}
	empty, err := creator.Create(ctx, libraryID, backup.CreateRequest{})
	if err != nil {
		t.Fatalf("empty plugin unexpectedly requires a key: %v", err)
	}
	file := filepath.Join(root, "installed", m.ID, "data", "synthetic.json")
	if err = os.WriteFile(file, []byte(`{"history":[]}`), 0600); err != nil {
		t.Fatal(err)
	}
	legacy, err := creator.Create(ctx, libraryID, backup.CreateRequest{Encrypted: true})
	if err != nil {
		t.Fatal(err)
	}
	if err = r.ConfigureUserDataPrivacy(ctx, key, nil); err != nil {
		t.Fatal(err)
	}
	if err = r.ExportForBackup(ctx, m.ID, &bytes.Buffer{}, false); err == nil {
		t.Fatal("racing private write was exported")
	}
	if _, err = creator.Create(ctx, libraryID, backup.CreateRequest{}); !errors.Is(err, backup.ErrInvalid) {
		t.Fatal("accepted unencrypted backup", err)
	}
	created, err := creator.Create(ctx, libraryID, backup.CreateRequest{Encrypted: true})
	if err != nil {
		t.Fatal(err)
	}
	second, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	restored, err := extensions.NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	cfg.Extensions = restored
	service, err := backup.New(second, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err = restored.ConfigureBackupPrivacy(nil); err != nil {
		t.Fatal(err)
	}
	if _, err = service.PlanRestore(ctx, libraryID, empty.ID, backup.RestoreRequest{}); err != nil {
		t.Fatal("empty backup needs no sync key", err)
	}
	if _, err = service.PlanRestore(ctx, libraryID, legacy.ID, backup.RestoreRequest{}); !errors.Is(err, backup.ErrInvalid) {
		t.Fatal("legacy records need a destination key", err)
	}
	if err = restored.ConfigureBackupPrivacy(cfg.EncryptionKey); err != nil {
		t.Fatal(err)
	}
	if _, err = service.PlanRestore(ctx, libraryID, created.ID, backup.RestoreRequest{}); err == nil {
		t.Fatal("wrong user data key accepted")
	}
	if err = restored.ConfigureBackupPrivacy(key); err != nil {
		t.Fatal(err)
	}
	plan, err := service.PlanRestore(ctx, libraryID, created.ID, backup.RestoreRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = service.ApplyRestore(ctx, libraryID, plan.RestoreID, plan.Confirmation); err != nil {
		t.Fatal(err)
	}
	items, err := restored.List(ctx)
	if err != nil || len(items) != 1 || items[0].Manifest.ID != m.ID || items[0].State != extensions.StateAwaitingReview || items[0].StorageReviewed {
		t.Fatal("plugin missing or unexpectedly enabled", err)
	}
	// The legacy archive has the same contents as the published bundle,
	// although the bytes differ. The plan must agree with the apply path.
	retry, err := service.PlanRestore(ctx, libraryID, legacy.ID, backup.RestoreRequest{})
	if err != nil {
		t.Fatal(err)
	}
	for _, conflict := range retry.Conflicts {
		if strings.HasPrefix(conflict, "extension-") {
			t.Fatal("false legacy restore conflict", conflict)
		}
	}
}
