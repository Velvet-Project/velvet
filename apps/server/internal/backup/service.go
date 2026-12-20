package backup

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"syscall"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/pluginid"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

const Format = "velvet-installation-backup"
const Version = 1
const maxFiles = 100000

var (
	ErrInvalid     = errors.New("backup request invalid")
	ErrConflict    = errors.New("restore conflict")
	ErrIntegrity   = errors.New("backup integrity check failed")
	ErrMaintenance = errors.New("restore already in progress")
)

type CatalogStore interface {
	ExportPortableCatalog(context.Context, string) (storage.PortableCatalogSnapshot, error)
	ImportPortableCatalog(context.Context, string, storage.PortableCatalogSnapshot, storage.PortableCatalogImportOptions) (storage.PortableCatalogImportResult, error)
	ExportInstallationDatabase(context.Context) (storage.InstallationDatabaseSnapshot, error)
	PlanInstallationDatabase(context.Context, storage.InstallationDatabaseSnapshot) (storage.InstallationDatabasePlan, error)
	ApplyInstallationDatabase(context.Context, storage.InstallationDatabaseSnapshot) (storage.InstallationDatabasePlan, error)
	StartInstallationBackup(context.Context, string, bool, bool) (storage.InstallationBackup, error)
	RegisterInstallationBackup(context.Context, storage.InstallationBackup) error
	CompleteInstallationBackup(context.Context, string, string, int64) error
	FailInstallationBackup(context.Context, string, string) error
	GetInstallationBackup(context.Context, string, string) (storage.InstallationBackup, error)
	ListInstallationBackups(context.Context, string) ([]storage.InstallationBackup, error)
	CreateRestorePlan(context.Context, string, string, string, string) (storage.InstallationRestoreRun, error)
	GetRestoreRun(context.Context, string, string) (storage.InstallationRestoreRun, error)
	BeginRestoreApply(context.Context, string, string, string) error
	CompleteRestoreApply(context.Context, string) error
	FailRestoreApply(context.Context, string, string) error
	MigrateLegacyPluginIDs(context.Context) error
}

type ExtensionStore interface {
	BackupNeedsEncryption(context.Context) (bool, error)
	ExportForBackup(context.Context, string, io.Writer, bool) error
	List(context.Context) ([]extensions.Installation, error)
	Export(context.Context, string, io.Writer) error
	ExportBackupPackage(context.Context, string, io.Writer) error
	RestoreBackupBundle(context.Context, io.Reader, io.Reader, string) error
	CanResumeBackupBundle(context.Context, string, string) (bool, error)
	ExportBackupIdentity(context.Context, io.Writer, bool) error
	CheckBackupIdentity([]byte) error
	PrivateStorageReady() bool
	SameUserDataBackup(context.Context, string, string, int64) (bool, error)
	RestoreIdentity(context.Context, io.Reader) error
}

type Config struct {
	Root, ManagedMediaRoot, DatabaseDriver, BuildVersion string
	EncryptionKey                                        []byte
	Extensions                                           ExtensionStore
}
type Service struct {
	store       CatalogStore
	config      Config
	maintenance atomic.Bool
}

type Manifest struct {
	Format                    string  `json:"format"`
	Version                   int     `json:"version"`
	BuildVersion              string  `json:"buildVersion"`
	DatabaseDriver            string  `json:"databaseDriver"`
	CatalogChecksum           string  `json:"catalogChecksum"`
	DatabaseChecksum          string  `json:"databaseChecksum"`
	SchemaVersion             int64   `json:"schemaVersion"`
	Encrypted                 bool    `json:"encrypted"`
	IncludesManagedMedia      bool    `json:"includesManagedMedia"`
	Entries                   []Entry `json:"entries"`
	RegenerateGeneratedAssets bool    `json:"regenerateGeneratedAssets"`
}
type Entry struct {
	Name      string `json:"name"`
	SHA256    string `json:"sha256"`
	Kind      string `json:"kind"`
	SizeBytes int64  `json:"sizeBytes"`
}
type CreateRequest struct{ Encrypted, IncludeManagedMedia bool }
type RestoreRequest struct{ SourceRemap, PathRemap map[string]string }
type RestorePlan struct {
	RestoreID           string                              `json:"restoreId"`
	BackupID            string                              `json:"backupId"`
	PlanDigest          string                              `json:"planDigest"`
	Confirmation        string                              `json:"confirmation"`
	Catalog             storage.PortableCatalogImportResult `json:"catalog"`
	Database            storage.InstallationDatabasePlan    `json:"database"`
	Conflicts           []string                            `json:"conflicts"`
	MissingManagedMedia []string                            `json:"missingManagedMedia"`
	SourceRemap         map[string]string                   `json:"sourceRemap,omitempty"`
	PathRemap           map[string]string                   `json:"pathRemap,omitempty"`
}

func New(store CatalogStore, config Config) (*Service, error) {
	config.Root = filepath.Clean(strings.TrimSpace(config.Root))
	if config.Root == "." || !filepath.IsAbs(config.Root) {
		return nil, fmt.Errorf("%w: backup root must be absolute", ErrInvalid)
	}
	if len(config.EncryptionKey) != 0 && len(config.EncryptionKey) != 32 {
		return nil, fmt.Errorf("%w: encryption key must contain 32 bytes", ErrInvalid)
	}
	if config.ManagedMediaRoot != "" {
		config.ManagedMediaRoot = filepath.Clean(config.ManagedMediaRoot)
		if !filepath.IsAbs(config.ManagedMediaRoot) {
			return nil, fmt.Errorf("%w: managed media root must be absolute", ErrInvalid)
		}
	}
	if err := os.MkdirAll(config.Root, 0750); err != nil {
		return nil, fmt.Errorf("create backup root: %w", err)
	}
	return &Service{store: store, config: config}, nil
}
func (s *Service) Maintenance() bool { return s.maintenance.Load() }
func (s *Service) List(ctx context.Context, libraryID string) ([]storage.InstallationBackup, error) {
	return s.store.ListInstallationBackups(ctx, libraryID)
}
func (s *Service) Get(ctx context.Context, libraryID, id string) (storage.InstallationBackup, error) {
	return s.store.GetInstallationBackup(ctx, libraryID, id)
}

func (s *Service) Create(ctx context.Context, libraryID string, request CreateRequest) (result storage.InstallationBackup, returned error) {
	privateSnapshot := false
	if s.config.Extensions != nil {
		present, err := s.config.Extensions.BackupNeedsEncryption(ctx)
		if err != nil {
			return result, err
		}
		if present && !request.Encrypted {
			return result, fmt.Errorf("%w: use --encrypt for installations with user data", ErrInvalid)
		}
		privateSnapshot = present && request.Encrypted
	}
	if request.Encrypted && len(s.config.EncryptionKey) != 32 {
		return result, fmt.Errorf("%w: encryption is not configured", ErrInvalid)
	}
	if request.IncludeManagedMedia && s.config.ManagedMediaRoot == "" {
		return result, fmt.Errorf("%w: managed media is not configured", ErrInvalid)
	}
	estimated := int64(128 * 1024 * 1024)
	if request.IncludeManagedMedia {
		managedBytes, count, sizeErr := ownedTreeEstimate(ctx, s.config.ManagedMediaRoot)
		if sizeErr != nil {
			return result, sizeErr
		}
		if count > maxFiles {
			return result, fmt.Errorf("%w: managed media file count exceeds %d", ErrInvalid, maxFiles)
		}
		estimated += managedBytes
	}
	if request.Encrypted {
		estimated *= 2
	}
	if err := ensureFreeSpace(s.config.Root, estimated); err != nil {
		return result, err
	}
	result, err := s.store.StartInstallationBackup(ctx, libraryID, request.Encrypted, request.IncludeManagedMedia)
	if err != nil {
		return result, err
	}
	completed := false
	defer func() {
		if !completed {
			_ = s.store.FailInstallationBackup(context.WithoutCancel(ctx), result.ID, errorCode(returned))
		}
	}()
	plain, err := os.CreateTemp(s.config.Root, ".backup-*.zip")
	if err != nil {
		return result, err
	}
	plainName := plain.Name()
	_ = plain.Close()
	defer os.Remove(plainName)
	manifest, err := s.writeArchive(ctx, plainName, libraryID, request, privateSnapshot)
	if err != nil {
		return result, err
	}
	_ = manifest
	partial, err := os.CreateTemp(s.config.Root, "."+result.ID+"-*.partial")
	if err != nil {
		return result, err
	}
	partialName := partial.Name()
	defer os.Remove(partialName)
	if request.Encrypted {
		err = encryptFile(ctx, plainName, partial, s.config.EncryptionKey)
	} else {
		err = copyFileContext(ctx, plainName, partial)
	}
	if err == nil {
		err = partial.Sync()
	}
	closeErr := partial.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		return result, err
	}
	info, err := os.Stat(partialName)
	if err != nil {
		return result, err
	}
	if err = ensureFreeSpace(s.config.Root, info.Size()); err != nil {
		return result, err
	}
	digest, err := fileDigest(ctx, partialName)
	if err != nil {
		return result, err
	}
	destination := filepath.Join(s.config.Root, result.ArtifactName)
	if _, err = os.Lstat(destination); err == nil {
		return result, ErrConflict
	} else if !errors.Is(err, os.ErrNotExist) {
		return result, err
	}
	if err = os.Rename(partialName, destination); err != nil {
		return result, err
	}
	if err = syncDirectory(s.config.Root); err != nil {
		return result, err
	}
	if err = s.store.CompleteInstallationBackup(ctx, result.ID, digest, info.Size()); err != nil {
		return result, err
	}
	completed = true
	return s.store.GetInstallationBackup(ctx, libraryID, result.ID)
}

func (s *Service) writeArchive(ctx context.Context, target, libraryID string, request CreateRequest, privateSnapshot bool) (Manifest, error) {
	databaseSnapshot, err := s.store.ExportInstallationDatabase(ctx)
	if err != nil {
		return Manifest{}, err
	}
	catalog, err := s.store.ExportPortableCatalog(ctx, libraryID)
	if err != nil {
		return Manifest{}, err
	}
	stableSnapshot, err := s.store.ExportInstallationDatabase(ctx)
	if err != nil {
		return Manifest{}, err
	}
	if databaseSnapshot.Checksum != stableSnapshot.Checksum {
		return Manifest{}, fmt.Errorf("%w: database changed while the backup snapshot was created", ErrConflict)
	}
	file, err := os.OpenFile(target, os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return Manifest{}, err
	}
	archive := zip.NewWriter(file)
	manifest := Manifest{Format: Format, Version: Version, BuildVersion: s.config.BuildVersion, DatabaseDriver: s.config.DatabaseDriver, Encrypted: request.Encrypted, IncludesManagedMedia: request.IncludeManagedMedia, Entries: []Entry{}, RegenerateGeneratedAssets: true}
	if err == nil {
		var payload []byte
		payload, err = json.Marshal(catalog)
		if err == nil {
			manifest.CatalogChecksum = catalog.Manifest.Checksum
			err = writeZipBytes(archive, "catalog.json", "catalog", payload, &manifest)
		}
	}
	if err == nil {
		{
			payload, marshalErr := json.Marshal(databaseSnapshot)
			if marshalErr != nil {
				err = marshalErr
			} else {
				manifest.DatabaseChecksum = databaseSnapshot.Checksum
				manifest.SchemaVersion = databaseSnapshot.SchemaVersion
				err = writeZipBytes(archive, "database.json", "database", payload, &manifest)
			}
		}
	}
	if err == nil && s.config.Extensions != nil {
		var identity bytes.Buffer
		identityErr := s.config.Extensions.ExportBackupIdentity(ctx, &identity, privateSnapshot)
		if identityErr == nil {
			err = writeZipBytes(archive, "extension-identity.bin", "extension-identity", identity.Bytes(), &manifest)
		} else if privateSnapshot || !errors.Is(identityErr, extensions.ErrNotFound) {
			err = identityErr
		}
		var installations []extensions.Installation
		if err == nil {
			installations, err = s.config.Extensions.List(ctx)
		}
		if err == nil {
			sort.Slice(installations, func(i, j int) bool { return installations[i].Manifest.ID < installations[j].Manifest.ID })
			for _, item := range installations {
				// Client plugins hold no data and reinstall from the official source.
				id, _ := pluginid.Canonical(item.Manifest.ID)
				if (item.Manifest.SensitiveData && id != extensions.UserDataPluginID) || item.Manifest.Distribution == extensions.DistributionClientPlugin {
					continue
				}
				if ctx.Err() != nil {
					err = ctx.Err()
					break
				}
				var spool *os.File
				spool, err = os.CreateTemp(s.config.Root, ".extension-*.zip")
				if err != nil {
					break
				}
				name := spool.Name()
				exportErr := s.config.Extensions.ExportForBackup(ctx, item.Manifest.ID, spool, privateSnapshot)
				closeErr := spool.Close()
				if exportErr != nil {
					err = exportErr
				} else if closeErr != nil {
					err = closeErr
				} else {
					err = writeZipFile(ctx, archive, "extensions/"+item.Manifest.ID+".zip", "extension", name, &manifest)
				}
				_ = os.Remove(name)
				if err != nil {
					break
				}
				packageSpool, packageErr := os.CreateTemp(s.config.Root, ".extension-package-*.zip")
				if packageErr != nil {
					err = packageErr
					break
				}
				packageName := packageSpool.Name()
				exportPackageErr := s.config.Extensions.ExportBackupPackage(ctx, item.Manifest.ID, packageSpool)
				packageCloseErr := packageSpool.Close()
				if exportPackageErr != nil {
					err = exportPackageErr
				} else if packageCloseErr != nil {
					err = packageCloseErr
				} else {
					err = writeZipFile(ctx, archive, "extension-packages/"+item.Manifest.ID+".zip", "extension-package", packageName, &manifest)
				}
				_ = os.Remove(packageName)
				if err != nil {
					break
				}
			}
		}
	}
	if err == nil && request.IncludeManagedMedia {
		err = walkManagedMedia(ctx, archive, s.config.ManagedMediaRoot, &manifest)
	}
	if err == nil {
		payload, _ := json.Marshal(manifest)
		_, err = writeRawZip(archive, "manifest.json", payload)
	}
	closeArchive := archive.Close()
	closeFile := file.Close()
	if err == nil {
		err = closeArchive
	}
	if err == nil {
		err = closeFile
	}
	return manifest, err
}

func (s *Service) PlanRestore(ctx context.Context, libraryID, backupID string, request RestoreRequest) (RestorePlan, error) {
	backup, manifest, catalog, root, cleanup, err := s.openBackup(ctx, libraryID, backupID)
	if err != nil {
		return RestorePlan{}, err
	}
	defer cleanup()
	_ = backup
	result, err := s.store.ImportPortableCatalog(ctx, libraryID, catalog, storage.PortableCatalogImportOptions{DryRun: true, SourceRemap: request.SourceRemap, PathRemap: request.PathRemap})
	if err != nil {
		return RestorePlan{}, err
	}
	databaseSnapshot, err := readDatabaseSnapshot(ctx, root)
	if err != nil {
		return RestorePlan{}, err
	}
	if !strings.EqualFold(manifest.DatabaseChecksum, databaseSnapshot.Checksum) || manifest.SchemaVersion != databaseSnapshot.SchemaVersion {
		return RestorePlan{}, ErrIntegrity
	}
	databaseSnapshot, err = prepareDatabaseRestore(databaseSnapshot, request)
	if err != nil {
		return RestorePlan{}, err
	}
	databasePlan, err := s.store.PlanInstallationDatabase(ctx, databaseSnapshot)
	if err != nil {
		return RestorePlan{}, err
	}
	plan := RestorePlan{BackupID: backupID, Catalog: result, Database: databasePlan, Conflicts: append([]string(nil), databasePlan.Conflicts...), MissingManagedMedia: []string{}, SourceRemap: request.SourceRemap, PathRemap: request.PathRemap}
	if manifest.IncludesManagedMedia {
		managedConflicts, missing, inspectErr := inspectManagedTargets(ctx, root, s.config.ManagedMediaRoot, manifest)
		plan.Conflicts = append(plan.Conflicts, managedConflicts...)
		plan.MissingManagedMedia, err = missing, inspectErr
		if err != nil {
			return RestorePlan{}, err
		}
	}
	if s.config.Extensions != nil {
		extensionConflicts, inspectErr := inspectExtensionTargets(ctx, root, s.config.Extensions, manifest)
		if inspectErr != nil {
			return RestorePlan{}, inspectErr
		}
		plan.Conflicts = append(plan.Conflicts, extensionConflicts...)
	} else {
		for _, entry := range manifest.Entries {
			if entry.Kind == "extension" || entry.Kind == "extension-package" || entry.Kind == "extension-identity" {
				plan.Conflicts = append(plan.Conflicts, "extension:"+entry.Name)
			}
		}
	}
	sort.Strings(plan.Conflicts)
	payload, _ := json.Marshal(plan)
	sum := sha256.Sum256(payload)
	plan.PlanDigest = hex.EncodeToString(sum[:])
	plan.Confirmation = "APPLY_RESTORE:" + plan.PlanDigest
	payload, _ = json.Marshal(plan)
	run, err := s.store.CreateRestorePlan(ctx, backupID, libraryID, plan.PlanDigest, string(payload))
	if err != nil {
		return RestorePlan{}, err
	}
	plan.RestoreID = run.ID
	return plan, nil
}

func (s *Service) ApplyRestore(ctx context.Context, libraryID, restoreID, confirmation string) (plan RestorePlan, returned error) {
	if !s.maintenance.CompareAndSwap(false, true) {
		return plan, ErrMaintenance
	}
	defer s.maintenance.Store(false)
	run, err := s.store.GetRestoreRun(ctx, restoreID, libraryID)
	if err != nil {
		return plan, err
	}
	if err = json.Unmarshal([]byte(run.PlanJSON), &plan); err != nil {
		return plan, ErrIntegrity
	}
	plan.RestoreID = run.ID
	if confirmation != "APPLY_RESTORE:"+run.PlanDigest {
		return plan, ErrInvalid
	}
	if err = s.store.BeginRestoreApply(ctx, restoreID, libraryID, run.PlanDigest); err != nil {
		return plan, err
	}
	completed := false
	defer func() {
		if !completed {
			_ = s.store.FailRestoreApply(context.WithoutCancel(ctx), restoreID, errorCode(returned))
		}
	}()
	if len(plan.Conflicts) > 0 {
		return plan, ErrConflict
	}
	// Preserve the current installation as a separate recovery point before
	// mutating catalog or owned state. This backup is never overwritten by the
	// restore being applied.
	if _, err = s.Create(ctx, libraryID, CreateRequest{Encrypted: len(s.config.EncryptionKey) == 32}); err != nil {
		return plan, fmt.Errorf("create pre-restore recovery point: %w", err)
	}
	_, manifest, _, root, cleanup, err := s.openBackup(ctx, libraryID, run.BackupID)
	if err != nil {
		return plan, err
	}
	defer cleanup()
	databaseSnapshot, err := readDatabaseSnapshot(ctx, root)
	if err != nil {
		return plan, err
	}
	if !strings.EqualFold(manifest.DatabaseChecksum, databaseSnapshot.Checksum) || manifest.SchemaVersion != databaseSnapshot.SchemaVersion {
		return plan, ErrIntegrity
	}
	databaseSnapshot, err = prepareDatabaseRestore(databaseSnapshot, RestoreRequest{SourceRemap: plan.SourceRemap, PathRemap: plan.PathRemap})
	if err != nil {
		return plan, err
	}
	currentDatabasePlan, err := s.store.PlanInstallationDatabase(ctx, databaseSnapshot)
	if err != nil {
		return plan, err
	}
	if len(currentDatabasePlan.Conflicts) > 0 {
		return plan, ErrConflict
	}
	if s.config.Extensions != nil {
		extensionConflicts, inspectErr := inspectExtensionTargets(ctx, root, s.config.Extensions, manifest)
		if inspectErr != nil {
			return plan, inspectErr
		}
		if len(extensionConflicts) > 0 {
			return plan, ErrConflict
		}
	}
	conflicts, _, err := inspectManagedTargets(ctx, root, s.config.ManagedMediaRoot, manifest)
	if err != nil {
		return plan, err
	}
	if len(conflicts) > 0 {
		return plan, ErrConflict
	}
	if manifest.IncludesManagedMedia {
		if err = restoreManagedMedia(ctx, root, s.config.ManagedMediaRoot, manifest); err != nil {
			return plan, err
		}
	}
	if s.config.Extensions != nil {
		if err = restoreExtensionIdentity(ctx, root, s.config.Extensions, manifest); err != nil {
			return plan, err
		}
		if err = restoreExtensionBundles(ctx, root, s.config.Extensions, manifest); err != nil {
			return plan, err
		}
	}
	if len(plan.Conflicts) > 0 {
		return plan, ErrConflict
	}
	databaseResult, err := s.store.ApplyInstallationDatabase(ctx, databaseSnapshot)
	if err != nil {
		return plan, err
	}
	plan.Database = databaseResult
	verified, err := s.store.ExportPortableCatalog(ctx, libraryID)
	if err != nil {
		return plan, err
	}
	if err = storage.VerifyPortableCatalog(verified); err != nil {
		return plan, err
	}
	verifiedDatabase, err := s.store.ExportInstallationDatabase(ctx)
	if err != nil {
		return plan, err
	}
	// The problem-report settings rows keep the target's own values (see
	// storage.WithoutProblemReportState), so both sides are compared without
	// them.
	verifiedFiltered, err := storage.WithoutProblemReportState(verifiedDatabase)
	if err != nil {
		return plan, err
	}
	expectedFiltered, err := storage.WithoutProblemReportState(databaseSnapshot)
	if err != nil {
		return plan, err
	}
	if verifiedFiltered.Checksum != expectedFiltered.Checksum {
		return plan, ErrIntegrity
	}
	if err = s.store.CompleteRestoreApply(ctx, restoreID); err != nil {
		return plan, err
	}
	completed = true
	// Rows from a backup made before the plugin ID move name legacy IDs; a
	// failure here is retried on the next start.
	if err := s.store.MigrateLegacyPluginIDs(ctx); err != nil {
		slog.Error("move restored plugin records to the plugins' current IDs", "error", err)
	}
	return plan, nil
}

func (s *Service) openBackup(ctx context.Context, libraryID, id string) (storage.InstallationBackup, Manifest, storage.PortableCatalogSnapshot, string, func(), error) {
	item, err := s.store.GetInstallationBackup(ctx, libraryID, id)
	if errors.Is(err, storage.ErrBackupNotFound) {
		item, err = s.discoverBackup(ctx, libraryID, id)
	}
	if err != nil || item.Status != "completed" {
		return item, Manifest{}, storage.PortableCatalogSnapshot{}, "", func() {}, ErrInvalid
	}
	path := filepath.Join(s.config.Root, item.ArtifactName)
	if filepath.Base(item.ArtifactName) != item.ArtifactName || !pathWithin(s.config.Root, path) {
		return item, Manifest{}, storage.PortableCatalogSnapshot{}, "", func() {}, ErrIntegrity
	}
	artifactInfo, statErr := os.Lstat(path)
	if statErr != nil || !artifactInfo.Mode().IsRegular() {
		return item, Manifest{}, storage.PortableCatalogSnapshot{}, "", func() {}, ErrIntegrity
	}
	digest, err := fileDigest(ctx, path)
	if err != nil || !hmac.Equal([]byte(digest), []byte(item.ArtifactSHA256)) {
		return item, Manifest{}, storage.PortableCatalogSnapshot{}, "", func() {}, ErrIntegrity
	}
	archivePath := path
	cleanup := func() {}
	if item.Encrypted {
		if len(s.config.EncryptionKey) != 32 {
			return item, Manifest{}, storage.PortableCatalogSnapshot{}, "", cleanup, ErrInvalid
		}
		temp, createErr := os.CreateTemp(s.config.Root, ".restore-*.zip")
		if createErr != nil {
			return item, Manifest{}, storage.PortableCatalogSnapshot{}, "", cleanup, createErr
		}
		archivePath = temp.Name()
		cleanup = func() { os.Remove(archivePath) }
		if err = decryptFile(ctx, path, temp, s.config.EncryptionKey); err == nil {
			err = temp.Close()
		} else {
			_ = temp.Close()
		}
		if err != nil {
			return item, Manifest{}, storage.PortableCatalogSnapshot{}, "", cleanup, err
		}
	}
	root, err := extractVerified(ctx, archivePath, s.config.Root)
	if err != nil {
		cleanup()
		return item, Manifest{}, storage.PortableCatalogSnapshot{}, "", func() {}, err
	}
	prior := cleanup
	cleanup = func() { prior(); os.RemoveAll(root) }
	manifestBytes, err := readFileContext(ctx, filepath.Join(root, "manifest.json"))
	if err != nil {
		return item, Manifest{}, storage.PortableCatalogSnapshot{}, root, cleanup, ErrIntegrity
	}
	var manifest Manifest
	if json.Unmarshal(manifestBytes, &manifest) != nil || manifest.Format != Format || manifest.Version != Version {
		return item, manifest, storage.PortableCatalogSnapshot{}, root, cleanup, ErrIntegrity
	}
	if err = verifyEntries(ctx, root, manifest); err != nil {
		return item, manifest, storage.PortableCatalogSnapshot{}, root, cleanup, err
	}
	catalogBytes, err := readFileContext(ctx, filepath.Join(root, "catalog.json"))
	if err != nil {
		return item, manifest, storage.PortableCatalogSnapshot{}, root, cleanup, ErrIntegrity
	}
	var catalog storage.PortableCatalogSnapshot
	if json.Unmarshal(catalogBytes, &catalog) != nil || storage.VerifyPortableCatalog(catalog) != nil {
		return item, manifest, catalog, root, cleanup, ErrIntegrity
	}
	if !strings.EqualFold(manifest.CatalogChecksum, catalog.Manifest.Checksum) {
		return item, manifest, catalog, root, cleanup, ErrIntegrity
	}
	return item, manifest, catalog, root, cleanup, nil
}

func (s *Service) discoverBackup(ctx context.Context, libraryID, id string) (storage.InstallationBackup, error) {
	if len(id) != 36 {
		return storage.InstallationBackup{}, ErrInvalid
	}
	for _, r := range id {
		if !(r == '-' || r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return storage.InstallationBackup{}, ErrInvalid
		}
	}
	name := id + ".velvet-backup"
	path := filepath.Join(s.config.Root, name)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return storage.InstallationBackup{}, storage.ErrBackupNotFound
	}
	digest, err := fileDigest(ctx, path)
	if err != nil {
		return storage.InstallationBackup{}, err
	}
	header := make([]byte, 4)
	file, err := os.Open(path)
	if err != nil {
		return storage.InstallationBackup{}, err
	}
	_, readErr := io.ReadFull(file, header)
	_ = file.Close()
	if readErr != nil {
		return storage.InstallationBackup{}, ErrIntegrity
	}
	item := storage.InstallationBackup{ID: id, LibraryID: libraryID, Status: "completed", FormatVersion: 1, ArtifactName: name, ArtifactSHA256: digest, SizeBytes: info.Size(), Encrypted: string(header) == "VBE1", CreatedAt: info.ModTime().UTC()}
	if err = s.store.RegisterInstallationBackup(ctx, item); err != nil {
		return item, err
	}
	return item, nil
}

func writeZipBytes(z *zip.Writer, name, kind string, payload []byte, m *Manifest) error {
	w, err := z.Create(name)
	if err == nil {
		_, err = w.Write(payload)
	}
	if err == nil {
		sum := sha256.Sum256(payload)
		m.Entries = append(m.Entries, Entry{Name: name, Kind: kind, SHA256: hex.EncodeToString(sum[:]), SizeBytes: int64(len(payload))})
	}
	return err
}

func readDatabaseSnapshot(ctx context.Context, root string) (storage.InstallationDatabaseSnapshot, error) {
	payload, err := readFileContext(ctx, filepath.Join(root, "database.json"))
	if err != nil {
		return storage.InstallationDatabaseSnapshot{}, ErrIntegrity
	}
	var snapshot storage.InstallationDatabaseSnapshot
	if json.Unmarshal(payload, &snapshot) != nil || storage.VerifyInstallationDatabase(snapshot) != nil {
		return snapshot, ErrIntegrity
	}
	return snapshot, nil
}
func readFileContext(ctx context.Context, path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var result bytes.Buffer
	if _, err = copyContext(ctx, &result, file); err != nil {
		return nil, err
	}
	return result.Bytes(), nil
}

func prepareDatabaseRestore(snapshot storage.InstallationDatabaseSnapshot, request RestoreRequest) (storage.InstallationDatabaseSnapshot, error) {
	remappedSources := len(request.SourceRemap) > 0
	result := snapshot
	result.Tables = make([]storage.InstallationDatabaseTable, 0, len(snapshot.Tables))
	rescanTables := map[string]bool{"library_sources": true, "library_source_memberships": true, "file_locations": true, "archive_image_locations": true, "timed_action_locations": true}
	for _, table := range snapshot.Tables {
		if remappedSources && rescanTables[table.Name] {
			continue
		}
		// An archive made before problem reports were left out of backups
		// still carries them: a restore never brings a report back, deleted or
		// not.
		if storage.InstallationSnapshotExcludesTable(table.Name) {
			continue
		}
		copyTable := table
		if table.Name == "playback_sessions" || table.Name == "playback_resources" {
			// Opaque playback packages live in the excluded generated cache and
			// are owner-scoped, expiring operational state. Restoring their rows
			// would advertise missing HLS resources and revive dead sessions.
			copyTable.Rows = [][]storage.InstallationDatabaseValue{}
			result.Tables = append(result.Tables, copyTable)
			continue
		}
		copyTable.Rows = make([][]storage.InstallationDatabaseValue, len(table.Rows))
		columnIndex := map[string]int{}
		for index, column := range table.Columns {
			columnIndex[column] = index
		}
		for rowIndex, row := range table.Rows {
			copyRow := append([]storage.InstallationDatabaseValue(nil), row...)
			copyTable.Rows[rowIndex] = copyRow
			if index, ok := columnIndex["source_id"]; ok && copyRow[index].Kind == "string" {
				if target := request.SourceRemap[copyRow[index].Value]; target != "" {
					copyRow[index].Value = target
				}
			}
			if index, ok := columnIndex["relative_path"]; ok && copyRow[index].Kind == "string" {
				copyRow[index].Value = remapRestorePath(copyRow[index].Value, request.PathRemap)
			}
			if table.Name == "generated_assets" {
				markGeneratedAssetForRegeneration(copyRow, columnIndex)
			}
		}
		result.Tables = append(result.Tables, copyTable)
	}
	return storage.FinalizeInstallationDatabase(result)
}
func remapRestorePath(value string, mappings map[string]string) string {
	normalized := strings.Trim(strings.ReplaceAll(value, "\\", "/"), "/")
	bestSource, bestTarget := "", ""
	for source, target := range mappings {
		source = strings.Trim(strings.ReplaceAll(source, "\\", "/"), "/")
		if source != "" && (normalized == source || strings.HasPrefix(normalized, source+"/")) && len(source) > len(bestSource) {
			bestSource = source
			bestTarget = strings.Trim(strings.ReplaceAll(target, "\\", "/"), "/")
		}
	}
	if bestSource == "" {
		return value
	}
	suffix := strings.TrimPrefix(normalized, bestSource)
	return strings.Trim(strings.TrimSuffix(bestTarget, "/")+"/"+strings.TrimPrefix(suffix, "/"), "/")
}
func markGeneratedAssetForRegeneration(row []storage.InstallationDatabaseValue, columns map[string]int) {
	statusIndex, ok := columns["status"]
	if !ok || row[statusIndex].Value != "ready" {
		return
	}
	row[statusIndex] = storage.InstallationDatabaseValue{Kind: "string", Value: "stale"}
	for _, column := range []string{"storage_key", "checksum", "size_bytes", "completed_at", "job_id"} {
		if index, exists := columns[column]; exists {
			row[index] = storage.InstallationDatabaseValue{Kind: "null"}
		}
	}
	if staleIndex, exists := columns["stale_at"]; exists {
		if updatedIndex, hasUpdated := columns["updated_at"]; hasUpdated {
			row[staleIndex] = row[updatedIndex]
		}
	}
}
func writeRawZip(z *zip.Writer, name string, payload []byte) (int, error) {
	w, err := z.Create(name)
	if err != nil {
		return 0, err
	}
	return w.Write(payload)
}
func writeZipFile(ctx context.Context, z *zip.Writer, name, kind, path string, m *Manifest) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w, err := z.Create(name)
	if err != nil {
		return err
	}
	h := sha256.New()
	n, err := copyContext(ctx, io.MultiWriter(w, h), f)
	if err == nil {
		m.Entries = append(m.Entries, Entry{Name: name, Kind: kind, SHA256: hex.EncodeToString(h.Sum(nil)), SizeBytes: n})
	}
	return err
}
func walkManagedMedia(ctx context.Context, z *zip.Writer, root string, m *Manifest) error {
	count := 0
	return filepath.WalkDir(root, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if e.IsDir() {
			return nil
		}
		if e.Type()&os.ModeSymlink != 0 || !e.Type().IsRegular() {
			return ErrInvalid
		}
		count++
		if count > maxFiles {
			return ErrInvalid
		}
		rel, _ := filepath.Rel(root, path)
		return writeZipFile(ctx, z, "managed-media/"+filepath.ToSlash(rel), "managed-media", path, m)
	})
}
func extractVerified(ctx context.Context, archivePath, root string) (target string, returned error) {
	target, err := os.MkdirTemp(root, ".restore-")
	if err != nil {
		return "", err
	}
	defer func() {
		if returned != nil {
			_ = os.RemoveAll(target)
		}
	}()
	r, err := zip.OpenReader(archivePath)
	if err != nil {
		os.RemoveAll(target)
		return "", ErrIntegrity
	}
	defer r.Close()
	if len(r.File) > maxFiles+1000 {
		os.RemoveAll(target)
		return "", ErrInvalid
	}
	var expanded uint64
	for _, entry := range r.File {
		if entry.FileInfo().IsDir() {
			continue
		}
		if ^uint64(0)-expanded < entry.UncompressedSize64 {
			return "", ErrInvalid
		}
		expanded += entry.UncompressedSize64
	}
	if expanded > uint64(^uint64(0)>>1) || ensureFreeSpace(root, int64(expanded)) != nil {
		return "", fmt.Errorf("%w: insufficient space for restored archive", ErrInvalid)
	}
	for _, f := range r.File {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		name := filepath.Clean(filepath.FromSlash(f.Name))
		if name == "." || filepath.IsAbs(name) || strings.HasPrefix(name, ".."+string(os.PathSeparator)) {
			return "", ErrIntegrity
		}
		destination := filepath.Join(target, name)
		if !pathWithin(target, destination) {
			return "", ErrIntegrity
		}
		if f.FileInfo().IsDir() {
			continue
		}
		if err = os.MkdirAll(filepath.Dir(destination), 0750); err != nil {
			return "", err
		}
		in, openErr := f.Open()
		if openErr != nil {
			return "", openErr
		}
		out, createErr := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if createErr == nil {
			var copied int64
			copied, createErr = copyContext(ctx, out, io.LimitReader(in, int64(f.UncompressedSize64)+1))
			if createErr == nil && copied != int64(f.UncompressedSize64) {
				createErr = ErrIntegrity
			}
			if closeErr := out.Close(); createErr == nil {
				createErr = closeErr
			}
		}
		_ = in.Close()
		if createErr != nil {
			return "", createErr
		}
	}
	return target, nil
}
func verifyEntries(ctx context.Context, root string, m Manifest) error {
	for _, e := range m.Entries {
		path := filepath.Join(root, filepath.FromSlash(e.Name))
		if !pathWithin(root, path) {
			return ErrIntegrity
		}
		info, err := os.Stat(path)
		if err != nil || info.Size() != e.SizeBytes {
			return ErrIntegrity
		}
		digest, err := fileDigest(ctx, path)
		if err != nil || !hmac.Equal([]byte(digest), []byte(e.SHA256)) {
			return ErrIntegrity
		}
	}
	return nil
}
func inspectManagedTargets(ctx context.Context, root, target string, m Manifest) ([]string, []string, error) {
	conflicts := []string{}
	missing := []string{}
	if !m.IncludesManagedMedia {
		return conflicts, missing, nil
	}
	if target == "" {
		return nil, nil, ErrInvalid
	}
	for _, e := range m.Entries {
		if e.Kind != "managed-media" {
			continue
		}
		rel := strings.TrimPrefix(e.Name, "managed-media/")
		dest := filepath.Join(target, filepath.FromSlash(rel))
		if !pathWithin(target, dest) {
			return nil, nil, ErrIntegrity
		}
		if err := rejectSymlinkComponents(target, dest); err != nil {
			return nil, nil, err
		}
		info, err := os.Stat(dest)
		if errors.Is(err, os.ErrNotExist) {
			missing = append(missing, rel)
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		if info.Size() != e.SizeBytes {
			conflicts = append(conflicts, rel)
			continue
		}
		digest, err := fileDigest(ctx, dest)
		if err != nil {
			return nil, nil, err
		}
		if digest != e.SHA256 {
			conflicts = append(conflicts, rel)
		}
	}
	sort.Strings(conflicts)
	sort.Strings(missing)
	return conflicts, missing, nil
}
func restoreManagedMedia(ctx context.Context, root, target string, m Manifest) error {
	for _, e := range m.Entries {
		if e.Kind != "managed-media" {
			continue
		}
		rel := strings.TrimPrefix(e.Name, "managed-media/")
		source := filepath.Join(root, filepath.FromSlash(e.Name))
		dest := filepath.Join(target, filepath.FromSlash(rel))
		if !pathWithin(target, dest) {
			return ErrIntegrity
		}
		if err := rejectSymlinkComponents(target, dest); err != nil {
			return err
		}
		if _, err := os.Stat(dest); err == nil {
			continue
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0750); err != nil {
			return err
		}
		partial, err := os.CreateTemp(filepath.Dir(dest), ".restore-*.partial")
		if err != nil {
			return err
		}
		name := partial.Name()
		input, err := os.Open(source)
		if err != nil {
			_ = partial.Close()
			_ = os.Remove(name)
			return err
		}
		_, copyErr := copyContext(ctx, partial, input)
		_ = input.Close()
		if copyErr == nil {
			copyErr = partial.Sync()
		}
		_ = partial.Close()
		if copyErr == nil {
			copyErr = os.Rename(name, dest)
		}
		if copyErr == nil {
			copyErr = syncDirectory(filepath.Dir(dest))
		}
		if copyErr != nil {
			os.Remove(name)
			return copyErr
		}
	}
	return nil
}
func restoreExtensionIdentity(ctx context.Context, root string, store ExtensionStore, m Manifest) error {
	for _, entry := range m.Entries {
		if entry.Kind != "extension-identity" {
			continue
		}
		file, err := os.Open(filepath.Join(root, filepath.FromSlash(entry.Name)))
		if err != nil {
			return err
		}
		err = store.RestoreIdentity(ctx, file)
		_ = file.Close()
		return err
	}
	return nil
}
func restoreExtensionBundles(ctx context.Context, root string, store ExtensionStore, m Manifest) error {
	entries := map[string]Entry{}
	for _, entry := range m.Entries {
		entries[entry.Name] = entry
	}
	for _, entry := range m.Entries {
		if entry.Kind != "extension-package" {
			continue
		}
		packageFile, err := os.Open(filepath.Join(root, filepath.FromSlash(entry.Name)))
		if err != nil {
			return err
		}
		id := strings.TrimSuffix(strings.TrimPrefix(entry.Name, "extension-packages/"), ".zip")
		ownedData, ok := entries["extensions/"+id+".zip"]
		if !ok {
			_ = packageFile.Close()
			return ErrIntegrity
		}
		dataFile, openErr := os.Open(filepath.Join(root, filepath.FromSlash(ownedData.Name)))
		if openErr != nil {
			_ = packageFile.Close()
			return openErr
		}
		err = store.RestoreBackupBundle(ctx, packageFile, dataFile, ownedData.SHA256)
		_ = packageFile.Close()
		_ = dataFile.Close()
		if err != nil {
			return err
		}
	}
	return nil
}
func inspectExtensionTargets(ctx context.Context, root string, store ExtensionStore, m Manifest) ([]string, error) {
	items, err := store.List(ctx)
	if err != nil {
		return nil, err
	}
	installed := map[string]extensions.Installation{}
	for _, item := range items {
		installed[item.Manifest.ID] = item
	}
	entryByName := map[string]Entry{}
	for _, entry := range m.Entries {
		entryByName[entry.Name] = entry
	}
	conflicts := []string{}
	for _, entry := range m.Entries {
		if entry.Kind != "extension-identity" {
			continue
		}
		file, err := os.Open(filepath.Join(root, filepath.FromSlash(entry.Name)))
		if err != nil {
			return nil, err
		}
		raw, err := io.ReadAll(io.LimitReader(file, 1024))
		_ = file.Close()
		if err != nil {
			return nil, err
		}
		if err = store.CheckBackupIdentity(raw); errors.Is(err, extensions.ErrConflict) {
			conflicts = append(conflicts, "extension-identity")
		} else if err != nil {
			return nil, err
		}
		break
	}
	for _, entry := range m.Entries {
		if entry.Kind != "extension-package" {
			continue
		}
		id := strings.TrimSuffix(strings.TrimPrefix(entry.Name, "extension-packages/"), ".zip")
		// A package backed up under a legacy official ID restores under the
		// current one (RestoreBackupPackage).
		target, _ := pluginid.Canonical(id)
		if target == extensions.UserDataPluginID && !store.PrivateStorageReady() {
			// A legacy plugin archive can contain plaintext documents and a
			// raw identity. Check before restoring any media or host files.
			data, ok := entryByName["extensions/"+id+".zip"]
			if !ok {
				return nil, ErrIntegrity
			}
			archive, err := zip.OpenReader(filepath.Join(root, filepath.FromSlash(data.Name)))
			if err != nil {
				return nil, ErrIntegrity
			}
			defer archive.Close()
			for _, file := range archive.File {
				if strings.HasPrefix(file.Name, "data/") && !file.FileInfo().IsDir() {
					return nil, fmt.Errorf("%w: configure VELVET_USER_DATA_KEY before restoring user data", ErrInvalid)
				}
			}
		}
		current, exists := installed[target]
		if !exists {
			continue
		}
		metadata, err := readExtensionBackupMetadata(ctx, filepath.Join(root, filepath.FromSlash(entry.Name)))
		if err != nil {
			return nil, err
		}
		if current.Digest != metadata.Digest || current.State != extensions.StateAwaitingReview || current.CredentialDigest != "" || len(current.GrantedPermissions) != 0 || !current.InstalledAt.Equal(metadata.InstalledAt) || !equalStringLists(current.AppliedMigrations, metadata.AppliedMigrations) {
			conflicts = append(conflicts, "extension-package:"+id)
			continue
		}
		resumable, resumeErr := store.CanResumeBackupBundle(ctx, target, metadata.Digest)
		if resumeErr != nil {
			return nil, resumeErr
		}
		if resumable {
			// The durable registry placeholder exists but its extension root does
			// not. No current package or owned data can be overwritten; apply can
			// safely finish the previously interrupted atomic publication.
			continue
		}
		dataEntry, hasData := entryByName["extensions/"+id+".zip"]
		if !hasData {
			continue
		}
		temporary, err := os.CreateTemp(root, ".inspect-extension-*.zip")
		if err != nil {
			return nil, err
		}
		name := temporary.Name()
		exportErr := store.Export(ctx, target, temporary)
		closeErr := temporary.Close()
		if exportErr != nil {
			err = exportErr
		} else if closeErr != nil {
			err = closeErr
		} else {
			var digest string
			digest, err = fileDigest(ctx, name)
			if err == nil && digest != dataEntry.SHA256 {
				same := false
				if target == extensions.UserDataPluginID {
					same, err = store.SameUserDataBackup(ctx, name, filepath.Join(root, filepath.FromSlash(dataEntry.Name)), current.Manifest.Limits.MaxStorageBytes)
				}
				if !same {
					conflicts = append(conflicts, "extension-data:"+id)
				}
			}
		}
		_ = os.Remove(name)
		if err != nil {
			return nil, err
		}
	}
	sort.Strings(conflicts)
	return conflicts, nil
}
func equalStringLists(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}
func readExtensionBackupMetadata(ctx context.Context, path string) (extensions.BackupPackage, error) {
	archive, err := zip.OpenReader(path)
	if err != nil {
		return extensions.BackupPackage{}, ErrIntegrity
	}
	defer archive.Close()
	for _, entry := range archive.File {
		if entry.Name != "installation.json" {
			continue
		}
		reader, err := entry.Open()
		if err != nil {
			return extensions.BackupPackage{}, err
		}
		var payload bytes.Buffer
		_, err = copyContext(ctx, &payload, io.LimitReader(reader, 1<<20))
		_ = reader.Close()
		if err != nil {
			return extensions.BackupPackage{}, err
		}
		var metadata extensions.BackupPackage
		if json.Unmarshal(payload.Bytes(), &metadata) != nil {
			return metadata, ErrIntegrity
		}
		return metadata, nil
	}
	return extensions.BackupPackage{}, ErrIntegrity
}
func encryptFile(ctx context.Context, path string, out *os.File, key []byte) error {
	in, err := os.Open(path)
	if err != nil {
		return err
	}
	defer in.Close()
	encryptionKey, macKey := deriveBackupKeys(key)
	block, _ := aes.NewCipher(encryptionKey)
	iv := make([]byte, aes.BlockSize)
	if _, err = rand.Read(iv); err != nil {
		return err
	}
	if _, err = out.Write(append([]byte("VBE1"), iv...)); err != nil {
		return err
	}
	mac := hmac.New(sha256.New, macKey)
	_, _ = mac.Write(iv)
	writer := &cipher.StreamWriter{S: cipher.NewCTR(block, iv), W: io.MultiWriter(out, mac)}
	if _, err = copyContext(ctx, writer, in); err != nil {
		return err
	}
	_, err = out.Write(mac.Sum(nil))
	return err
}
func decryptFile(ctx context.Context, path string, out *os.File, key []byte) error {
	input, err := os.Open(path)
	if err != nil {
		return err
	}
	defer input.Close()
	info, err := input.Stat()
	if err != nil || info.Size() < 4+aes.BlockSize+sha256.Size {
		return ErrIntegrity
	}
	header := make([]byte, 4+aes.BlockSize)
	if _, err = io.ReadFull(input, header); err != nil || string(header[:4]) != "VBE1" {
		return ErrIntegrity
	}
	iv := header[4:]
	ciphertextOffset := int64(len(header))
	ciphertextSize := info.Size() - ciphertextOffset - sha256.Size
	want := make([]byte, sha256.Size)
	if _, err = input.ReadAt(want, info.Size()-sha256.Size); err != nil {
		return ErrIntegrity
	}
	encryptionKey, macKey := deriveBackupKeys(key)
	mac := hmac.New(sha256.New, macKey)
	_, _ = mac.Write(iv)
	if _, err = copyContext(ctx, mac, io.NewSectionReader(input, ciphertextOffset, ciphertextSize)); err != nil {
		return err
	}
	if !hmac.Equal(mac.Sum(nil), want) {
		return ErrIntegrity
	}
	block, _ := aes.NewCipher(encryptionKey)
	reader := &cipher.StreamReader{S: cipher.NewCTR(block, iv), R: io.NewSectionReader(input, ciphertextOffset, ciphertextSize)}
	_, err = copyContext(ctx, out, reader)
	return err
}
func deriveBackupKeys(master []byte) ([]byte, []byte) {
	derive := func(label string) []byte {
		mac := hmac.New(sha256.New, master)
		_, _ = mac.Write([]byte(label))
		return mac.Sum(nil)
	}
	return derive("velvet-backup-encryption-v1"), derive("velvet-backup-authentication-v1")
}
func copyFileContext(ctx context.Context, path string, out io.Writer) error {
	in, err := os.Open(path)
	if err != nil {
		return err
	}
	defer in.Close()
	_, err = copyContext(ctx, out, in)
	return err
}
func copyContext(ctx context.Context, dst io.Writer, src io.Reader) (int64, error) {
	buf := make([]byte, 128*1024)
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		n, rerr := src.Read(buf)
		if n > 0 {
			w, werr := dst.Write(buf[:n])
			total += int64(w)
			if werr != nil {
				return total, werr
			}
			if w != n {
				return total, io.ErrShortWrite
			}
		}
		if rerr == io.EOF {
			return total, nil
		}
		if rerr != nil {
			return total, rerr
		}
	}
}
func fileDigest(ctx context.Context, path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err = copyContext(ctx, h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
func ensureFreeSpace(root string, needed int64) error {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(root, &stat); err != nil {
		return err
	}
	available := int64(stat.Bavail) * int64(stat.Bsize)
	if available < needed+64*1024*1024 {
		return fmt.Errorf("%w: insufficient free space", ErrInvalid)
	}
	return nil
}
func ownedTreeEstimate(ctx context.Context, root string) (int64, int, error) {
	var size int64
	count := 0
	err := filepath.WalkDir(root, func(_ string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if e.IsDir() {
			return nil
		}
		if e.Type()&os.ModeSymlink != 0 || !e.Type().IsRegular() {
			return ErrInvalid
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		if info.Size() > 0 && size > int64(^uint64(0)>>1)-info.Size() {
			return ErrInvalid
		}
		size += info.Size()
		count++
		return nil
	})
	return size, count, err
}
func syncDirectory(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}
func pathWithin(root, path string) bool {
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(path))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}
func rejectSymlinkComponents(root, target string) error {
	relative, err := filepath.Rel(filepath.Clean(root), filepath.Clean(target))
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(os.PathSeparator)) {
		return ErrIntegrity
	}
	current := filepath.Clean(root)
	for _, part := range strings.Split(relative, string(os.PathSeparator)) {
		if part == "" || part == "." {
			continue
		}
		current = filepath.Join(current, part)
		info, statErr := os.Lstat(current)
		if errors.Is(statErr, os.ErrNotExist) {
			continue
		}
		if statErr != nil {
			return statErr
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return ErrIntegrity
		}
	}
	return nil
}
func errorCode(err error) string {
	if err == nil {
		return "interrupted"
	}
	switch {
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, ErrIntegrity):
		return "integrity_failed"
	case errors.Is(err, ErrConflict):
		return "conflict"
	default:
		return "backup_failed"
	}
}
