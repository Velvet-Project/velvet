package extensions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
)

const peopleIdentificationExtensionID = "app.velvetproject.people-identification"

func (registry *Registry) recoverInvocationData(ctx context.Context, item Installation) error {
	if err := registry.recoverProtectedRestore(ctx, item); err != nil {
		return err
	}
	return registry.recoverWorkspace(item.Manifest.ID)
}

func (registry *Registry) prepareWorkspace(ctx context.Context, item Installation, persistsOwnedData, readOnly bool) (string, error) {
	dataRoot := filepath.Join(registry.extensionRoot(item.Manifest.ID), "data")
	if readOnly || (item.Manifest.ID == peopleIdentificationExtensionID && persistsOwnedData) {
		if err := os.MkdirAll(dataRoot, 0o700); err != nil {
			return "", fmt.Errorf("create extension-owned data root: %w", err)
		}
		if readOnly {
			if _, err := ownedTreeSize(ctx, dataRoot, item.Manifest.Limits.MaxStorageBytes); err != nil {
				return "", err
			}
		}
		return dataRoot, nil
	}
	workspaceRoot := filepath.Join(registry.extensionRoot(item.Manifest.ID), "runtime", "workspaces")
	if err := os.MkdirAll(workspaceRoot, 0o700); err != nil {
		return "", fmt.Errorf("create extension workspace root: %w", err)
	}
	workspace, err := os.MkdirTemp(workspaceRoot, "invoke-*")
	if err != nil {
		return "", fmt.Errorf("create extension workspace: %w", err)
	}
	if (item.Manifest.ID == peopleIdentificationExtensionID || item.Manifest.ID == UserDataPluginID && registry.privacy != nil) && !persistsOwnedData {
		// A read-only route has no authority over this potentially very large
		// store. Give it an empty disposable workspace, without walking data.
		return workspace, nil
	}
	if err := copyOwnedTree(ctx, dataRoot, workspace, item.Manifest.Limits.MaxStorageBytes); err != nil {
		_ = os.RemoveAll(workspace)
		return "", err
	}
	return workspace, nil
}

const protectedRestoreJournalVersion = "protected-extension-restore-v1"

type protectedRestoreJournal struct {
	Version string `json:"version"`
	Phase   string `json:"phase"`
}

func (registry *Registry) protectedRestorePaths(id string) (string, string) {
	runtime := filepath.Join(registry.extensionRoot(id), "runtime")
	return filepath.Join(runtime, "protected-restore.json"), filepath.Join(runtime, "protected-restore-broker.json")
}

func (registry *Registry) beginProtectedRestore(ctx context.Context, item Installation,
	exporter CapabilityDataExporter) error {
	journalPath, brokerPath := registry.protectedRestorePaths(item.Manifest.ID)
	if err := os.MkdirAll(filepath.Dir(journalPath), 0o700); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(brokerPath), ".broker-snapshot-*")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if err := temporary.Chmod(0o600); err != nil {
		_ = temporary.Close()
		return err
	}
	bounded := &extensionExportWriter{destination: temporary, total: new(int64), limit: item.Manifest.Limits.MaxStorageBytes}
	if err := exporter.ExportExtensionData(ctx, item.Manifest.ID, bounded); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("snapshot previous broker-owned extension data: %w", err)
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := os.Rename(temporaryPath, brokerPath); err != nil {
		return err
	}
	directory, err := os.Open(filepath.Dir(brokerPath))
	if err != nil {
		return err
	}
	if err := errors.Join(directory.Sync(), directory.Close()); err != nil {
		return err
	}
	return registry.writeProtectedRestoreJournal(journalPath, "prepared")
}

func (registry *Registry) writeProtectedRestoreJournal(path, phase string) error {
	payload, _ := json.Marshal(protectedRestoreJournal{Version: protectedRestoreJournalVersion, Phase: phase})
	return atomicWriteFile(path, payload, 0o600)
}

func atomicWriteFile(path string, payload []byte, mode os.FileMode) error {
	return atomicWriteFileFrom(filepath.Dir(path), path, payload, mode)
}

func atomicWriteFileFrom(stagingDir, path string, payload []byte, mode os.FileMode) error {
	temporary, err := os.CreateTemp(stagingDir, ".atomic-*")
	if err != nil {
		return err
	}
	name := temporary.Name()
	defer os.Remove(name)
	if err := temporary.Chmod(mode); err != nil {
		_ = temporary.Close()
		return err
	}
	if _, err := temporary.Write(payload); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, path); err != nil {
		return err
	}
	directory, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	syncErr := directory.Sync()
	closeErr := directory.Close()
	return errors.Join(syncErr, closeErr)
}

func (registry *Registry) stageProtectedWorkspace(ctx context.Context, item Installation, workspace string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := ownedTreeSize(ctx, workspace, item.Manifest.Limits.MaxStorageBytes); err != nil {
		return err
	}
	root := registry.extensionRoot(item.Manifest.ID)
	data, backup := filepath.Join(root, "data"), filepath.Join(root, "runtime", "previous-data")
	if err := os.RemoveAll(backup); err != nil {
		return err
	}
	if err := os.Rename(data, backup); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.Rename(workspace, data); err != nil {
		_ = os.Rename(backup, data)
		return err
	}
	journalPath, _ := registry.protectedRestorePaths(item.Manifest.ID)
	return registry.writeProtectedRestoreJournal(journalPath, "workspace-published")
}

func (registry *Registry) finishProtectedRestore(item Installation) error {
	journalPath, brokerPath := registry.protectedRestorePaths(item.Manifest.ID)
	if err := registry.writeProtectedRestoreJournal(journalPath, "committed"); err != nil {
		return err
	}
	backup := filepath.Join(registry.extensionRoot(item.Manifest.ID), "runtime", "previous-data")
	if err := os.RemoveAll(backup); err != nil {
		return err
	}
	if err := os.Remove(brokerPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Remove(journalPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (registry *Registry) recoverProtectedRestore(ctx context.Context, item Installation) error {
	journalPath, brokerPath := registry.protectedRestorePaths(item.Manifest.ID)
	payload, err := registry.readRecoveryFile(protectedRestoreName(item.Manifest.ID), 1<<20)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	var journal protectedRestoreJournal
	if err != nil || json.Unmarshal(payload, &journal) != nil || journal.Version != protectedRestoreJournalVersion {
		return fmt.Errorf("recover protected extension restore: %w", ErrInvalid)
	}
	if journal.Phase == "committed" {
		return registry.finishProtectedRestore(item)
	}
	root := registry.extensionRoot(item.Manifest.ID)
	data, backup := filepath.Join(root, "data"), filepath.Join(root, "runtime", "previous-data")
	if backupInfo, backupErr := os.Lstat(backup); backupErr == nil {
		if !backupInfo.IsDir() || backupInfo.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("recover previous extension data: %w", ErrInvalid)
		}
		if err := os.RemoveAll(data); err != nil {
			return err
		}
		if err := os.Rename(backup, data); err != nil {
			return err
		}
	} else if !errors.Is(backupErr, os.ErrNotExist) {
		return backupErr
	}
	importer := registry.capabilityMux()
	recoveryRoot, err := registry.openRecoveryRoot()
	if err != nil {
		return err
	}
	defer recoveryRoot.Close()
	snapshotName := path.Join("installed", item.Manifest.ID, "runtime", filepath.Base(brokerPath))
	snapshot, _, err := openRecoveryRegular(recoveryRoot, snapshotName)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, ErrRecoveryConflict) {
			return fmt.Errorf("recover previous broker-owned extension data: %w", ErrInvalid)
		}
		return err
	}
	if importer == nil {
		_ = snapshot.Close()
		return ErrConflict
	}
	importErr := importer.ImportExtensionData(context.WithoutCancel(ctx), item.Manifest.ID, snapshot)
	closeErr := snapshot.Close()
	if err := errors.Join(importErr, closeErr); err != nil {
		return fmt.Errorf("restore previous broker-owned extension data: %w", err)
	}
	_ = os.Remove(brokerPath)
	return os.Remove(journalPath)
}

// protectedRestorePending reports whether a protected restore of id left its
// journal behind.
func (registry *Registry) protectedRestorePending(id string) (bool, error) {
	return registry.recoveryJournalExists(protectedRestoreName(id))
}

// previousDataOwned reports whether a journal owns id's runtime/previous-data:
// a protected restore's, or a durable invocation's. Each one's own recovery
// decides which store survives (an intentionally emptied store with a
// committed broker result keeps its emptiness), so generic workspace recovery
// and revocation leave previous-data alone while either exists.
func (registry *Registry) previousDataOwned(id string) (bool, error) {
	for _, name := range []string{protectedRestoreName(id), invocationName(id)} {
		if exists, err := registry.recoveryJournalExists(name); err != nil || exists {
			return exists, err
		}
	}
	return false, nil
}

// recoveryJournalExists reports whether the recovery journal at name, below
// the registry root, exists.
func (registry *Registry) recoveryJournalExists(name string) (bool, error) {
	root, err := registry.openRecoveryRoot()
	if err != nil {
		return false, err
	}
	defer root.Close()
	return recoveryEntryExists(root, name)
}

// recoverWorkspace finishes, the safe way, a data publication the server
// stopped between moving data to runtime/previous-data and moving the new
// workspace to data. The previous data is put back when data is
// missing, or is an empty directory: one created since, by activation, before
// the publication was recovered. An unacknowledged publication is redone by
// its invocation, so nothing acknowledged is lost. The caller holds the
// installation's workspace lock; every path that creates data or removes
// runtime entries recovers first. While a protected-restore or durable
// invocation journal owns previous-data, it is left to that journal's own
// recovery (previousDataOwned).
func (registry *Registry) recoverWorkspace(id string) error {
	root := registry.extensionRoot(id)
	data := filepath.Join(root, "data")
	backup := filepath.Join(root, "runtime", "previous-data")
	if owned, err := registry.previousDataOwned(id); err != nil || owned {
		return err
	}
	backupInfo, err := os.Lstat(backup)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("inspect previous extension data: %w", err)
	}
	if !backupInfo.IsDir() || backupInfo.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("recover previous extension data: %w", ErrInvalid)
	}
	entries, err := os.ReadDir(data)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return fmt.Errorf("inspect extension data: %w", err)
	case len(entries) > 0:
		// The new data was published; only the backup's removal was cut short.
		return nil
	default:
		if err := os.Remove(data); err != nil {
			return fmt.Errorf("remove empty extension data: %w", err)
		}
	}
	if err := os.Rename(backup, data); err != nil {
		return fmt.Errorf("recover extension data: %w", err)
	}
	return syncDirectory(root)
}

func (registry *Registry) publishWorkspace(ctx context.Context, item Installation, workspace string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := ownedTreeSize(ctx, workspace, item.Manifest.Limits.MaxStorageBytes); err != nil {
		return err
	}
	data := filepath.Join(registry.extensionRoot(item.Manifest.ID), "data")
	backup := filepath.Join(registry.extensionRoot(item.Manifest.ID), "runtime", "previous-data")
	if err := os.RemoveAll(backup); err != nil {
		return fmt.Errorf("clear previous extension workspace: %w", err)
	}
	if err := os.Rename(data, backup); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("stage previous extension data: %w", err)
	}
	publishBetweenRenamesHook(item.Manifest.ID)
	if err := os.Rename(workspace, data); err != nil {
		_ = os.Rename(backup, data)
		return fmt.Errorf("publish extension data: %w", err)
	}
	if err := os.RemoveAll(backup); err != nil {
		return fmt.Errorf("remove previous extension data: %w", err)
	}
	return nil
}

// publishBetweenRenamesHook runs after a publication moved data aside and
// before it moves the workspace in; tests replace it.
var publishBetweenRenamesHook = func(id string) {}

func copyOwnedTree(ctx context.Context, source, destination string, limit int64) error {
	var total int64
	err := filepath.WalkDir(source, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		relative, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		target := filepath.Join(destination, relative)
		if entry.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		if entry.Type()&os.ModeSymlink != 0 || !entry.Type().IsRegular() {
			return ErrInvalid
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		total += info.Size()
		if total > limit {
			return ErrConflict
		}
		input, err := os.Open(path)
		if err != nil {
			return err
		}
		output, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			_ = input.Close()
			return err
		}
		_, copyErr := io.Copy(output, input)
		inputCloseErr, outputCloseErr := input.Close(), output.Close()
		if copyErr != nil {
			return copyErr
		}
		if inputCloseErr != nil {
			return inputCloseErr
		}
		return outputCloseErr
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("copy extension-owned data: %w", err)
	}
	return nil
}

func ownedTreeSize(ctx context.Context, root string, limit int64) (int64, error) {
	var total int64
	err := filepath.WalkDir(root, func(_ string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 || !entry.Type().IsRegular() {
			return ErrInvalid
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		total += info.Size()
		if total > limit {
			return ErrConflict
		}
		return nil
	})
	return total, err
}
