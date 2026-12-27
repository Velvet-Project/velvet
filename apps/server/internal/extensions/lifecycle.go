package extensions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"
)

// ApplyPendingMigrations invokes extension-owned migration tasks in timestamp
// order. The ledger lives beside the extension data, never in Velvet's schema.
// Delivery is at-least-once across a crash, so extension migrations must be
// idempotent.
func (registry *Registry) ApplyPendingMigrations(ctx context.Context, runner *Runner, id, credential string) ([]string, error) {
	items, err := registry.List(ctx)
	if err != nil {
		return nil, err
	}
	index := findInstallation(items, id)
	if index < 0 {
		return nil, ErrNotFound
	}
	item := items[index]
	if len(item.Manifest.Migrations) == 0 {
		return []string{}, nil
	}
	if item.State != StateMigrating || !registry.verifyCredentialForState(id, credential, PermissionTasksRun, StateMigrating) {
		return nil, ErrInvalid
	}
	applied := make(map[string]struct{}, len(item.AppliedMigrations))
	for _, migrationID := range item.AppliedMigrations {
		applied[migrationID] = struct{}{}
	}
	completed := make([]string, 0)
	for _, migration := range item.Manifest.Migrations {
		if _, exists := applied[migration.ID]; exists {
			continue
		}
		payload, _ := json.Marshal(map[string]string{"migrationId": migration.ID})
		requestID := fmt.Sprintf("migration-%s-%d", migration.ID, time.Now().UnixNano())
		request := Request{
			Version: ContractVersion, RequestID: requestID, Kind: "migration", Name: migration.Task, Payload: payload,
		}
		// The migration's data and its ledger entry land in one hold of the
		// workspace lock, so nothing (an owned-data restore) can replace the
		// migrated data before the ledger says the migration ran.
		recorded := false
		request.published = func() error {
			migrationPublishedHook(id, migration.ID)
			recorded = true
			return registry.recordMigrationLocked(id, item.Digest, migration.ID)
		}
		response, err := runner.Invoke(ctx, id, credential, PermissionTasksRun, request)
		if err != nil {
			return completed, fmt.Errorf("run extension migration %s: %w", migration.ID, err)
		}
		if !response.OK {
			return completed, fmt.Errorf("run extension migration %s: extension rejected migration", migration.ID)
		}
		if !recorded {
			if err := registry.recordMigration(ctx, id, item.Digest, migration.ID); err != nil {
				return completed, err
			}
		}
		completed = append(completed, migration.ID)
		if err := migrationRecordedHook(id, migration.ID); err != nil {
			return completed, err
		}
	}
	return completed, nil
}

// RunPendingMigrations is the host lifecycle entry point. Runtime credentials
// remain server-side and are never returned by the versioned admin API.
func (registry *Registry) RunPendingMigrations(ctx context.Context, id string) ([]string, error) {
	credential, err := registry.runtimeCredential(ctx, id)
	if err != nil {
		return nil, err
	}
	return registry.ApplyPendingMigrations(ctx, NewRunner(registry), id, credential)
}

// InvokeCapability dispatches one manifest-declared capability. It is the only
// host-to-extension execution seam and never exposes SQL, host tokens, or a
// JavaScript injection surface.
type Invocation struct {
	Method         string
	Subject        string
	AccountSubject string
	Role           string
	Payload        json.RawMessage
}

func (registry *Registry) InvokeCapability(ctx context.Context, id, kind, name string, invocation Invocation) (Response, error) {
	items, err := registry.List(ctx)
	if err != nil {
		return Response{}, err
	}
	index := findInstallation(items, id)
	if index < 0 {
		return Response{}, ErrNotFound
	}
	item := items[index]
	// Installed is not enabled. Do not resolve credentials or invoke owned resources
	// while the package is disabled, awaiting review, or otherwise unavailable.
	if item.State != StateEnabled {
		return Response{}, ErrNotFound
	}
	// A client plugin's files are served to browsers; nothing in Core runs them.
	if item.Manifest.Distribution == DistributionClientPlugin {
		return Response{}, ErrNotFound
	}
	var permission Permission
	var declared []string
	switch kind {
	case "event":
		permission, declared = PermissionEventsRead, item.Manifest.Events
	case "task", "migration":
		permission, declared = PermissionTasksRun, item.Manifest.Tasks
	case "route":
		permission, declared = PermissionCatalogRead, item.Manifest.Routes
	case "resource":
		// The metadata provider resource is a host contract: only Core sends
		// it, with a typed request and a Core-bound credential.
		//
		// Every resource of the user-data plugin is reserved for Core's typed
		// operation catalog (internal/userdata), which sends every user
		// operation under home-rails.v6 with its clear generation and the
		// handoff import only from the handoff. Through this path
		// a caller could choose an older contract, skip the clear-generation
		// check, send the import, or erase the legacy state document in the
		// middle of the handoff, so no caller reaches home-rails,
		// release-following or state here. No first-party client uses it for
		// user data.
		if name == MetadataProviderResource || name == releaseSourceResource || id == UserDataPluginID {
			return Response{}, ErrInvalid
		}
		declared = item.Manifest.Resources
		permission = PermissionResourcesWrite
		if permissionsSubset([]Permission{PermissionUserData}, item.GrantedPermissions) {
			permission = PermissionUserData
		}
	default:
		return Response{}, ErrInvalid
	}
	if !containsString(declared, name) {
		return Response{}, ErrInvalid
	}
	if err := registry.admitSystemTask(ctx, item.Manifest, kind, name, invocation); err != nil {
		return Response{}, err
	}
	credential, err := registry.runtimeCredential(ctx, id)
	if err != nil {
		return Response{}, err
	}
	var actor *Actor
	if invocation.Subject != "" || invocation.Role != "" {
		actor, err = registry.extensionActor(id, invocation.Subject, invocation.Role)
		if err != nil {
			return Response{}, err
		}
	}
	// Legacy state keeps its original bucket; newer account data uses issuer-qualified identity.
	if actor != nil && item.Manifest.ID == UserDataPluginID && invocation.AccountSubject != "" {
		account, err := registry.extensionActor(id, invocation.AccountSubject, invocation.Role)
		if err != nil {
			return Response{}, err
		}
		actor.AccountID = account.ID
	}
	return NewRunner(registry).Invoke(ctx, id, credential, permission, Request{
		Version: ContractVersion, RequestID: fmt.Sprintf("%s-%d", kind, time.Now().UnixNano()),
		Kind: kind, Name: name, Method: invocation.Method, Actor: actor, Payload: invocation.Payload,
	})
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func (registry *Registry) recordMigration(ctx context.Context, id, digest, migrationID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	lock := registry.workspaceLock(id)
	if err := lockContext(ctx, lock); err != nil {
		return err
	}
	defer lock.Unlock()
	return registry.recordMigrationLocked(id, digest, migrationID)
}

// migrationPublishedHook runs once a migration's data is published, before
// its ledger entry is written, under the workspace lock; tests replace it.
var migrationPublishedHook = func(id, migrationID string) {}

// migrationRecordedHook runs once a migration's ledger entry is written; tests
// replace it, and an error fails the migrations there.
var migrationRecordedHook = func(id, migrationID string) error { return nil }

// recordMigrationLocked appends migrationID to the ledger; the caller holds
// the installation's workspace lock.
func (registry *Registry) recordMigrationLocked(id, digest, migrationID string) error {
	registry.mu.Lock()
	defer registry.mu.Unlock()
	items, err := registry.load()
	if err != nil {
		return err
	}
	index := findInstallation(items, id)
	if index < 0 {
		return ErrNotFound
	}
	if err := registry.ensureNoDurableInvocation(id); err != nil {
		return err
	}
	item := items[index]
	if item.Digest != digest || item.State != StateMigrating {
		return ErrConflict
	}
	for _, existing := range item.AppliedMigrations {
		if existing == migrationID {
			return nil
		}
	}
	item.AppliedMigrations = append(item.AppliedMigrations, migrationID)
	item.UpdatedAt = time.Now().UTC()
	items[index] = item
	if err := writeMigrationReceipt(registry.extensionRoot(id), migrationID); err != nil {
		return err
	}
	return registry.save(items)
}

func writeMigrationReceipt(root, migrationID string) error {
	if !migrationPattern.MatchString(migrationID) {
		return ErrInvalid
	}
	directory := filepath.Join(root, "migrations", "applied")
	if err := os.MkdirAll(directory, 0o750); err != nil {
		return fmt.Errorf("create extension migration ledger: %w", err)
	}
	receipt := filepath.Join(directory, migrationID+".json")
	file, err := os.OpenFile(receipt, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("create extension migration receipt: %w", err)
	}
	payload, _ := json.Marshal(map[string]string{"id": migrationID})
	if _, err := file.Write(payload); err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err != nil {
		return fmt.Errorf("write extension migration receipt: %w", err)
	}
	if closeErr != nil {
		return fmt.Errorf("close extension migration receipt: %w", closeErr)
	}
	return nil
}

// Approve is the one path from awaiting review to enabled: it grants the
// reviewed permissions for the staged digest, runs pending migrations, and
// completes activation. A failed migration or completion leaves the plugin
// disabled rather than half-enabled.
//
// Approving the digest of an update staged beside the running version
// applies it with ApplyUpdate; approving the installed digest of an update
// that failed after replacing the old version retries it with RetryUpdate.
// Either way a failure leaves the plugin disabled at the new
// version, never back on the old one.
//
// The disable after a failure runs under its own bounded context, so an
// expired request does not leave the plugin migrating.
func (registry *Registry) Approve(ctx context.Context, id, digest string, grants []Permission) (Installation, error) {
	if pending, ok := registry.stagedUpdate(ctx, id, digest); ok {
		executable, err := registry.readPackage(pending.Manifest, pending.Digest)
		if err != nil {
			return Installation{}, err
		}
		return registry.ApplyUpdate(ctx, pending.Origin, pending.Manifest, executable, pending.Digest, grants)
	}
	if registry.failedUpdate(ctx, id, digest) {
		return registry.RetryUpdate(ctx, id, digest, grants)
	}
	if _, _, err := registry.Activate(ctx, id, digest, grants); err != nil {
		return Installation{}, err
	}
	cleanup, cancel := updateCleanupContext(ctx)
	defer cancel()
	if _, err := registry.RunPendingMigrations(ctx, id); err != nil {
		// Not Disable, which ends a compile: if that took too long, approving again works once it is done.
		if _, disableErr := registry.changeState(cleanup, id, StateDisabled); disableErr != nil {
			slog.Error("disable after failed extension approval", "extension_id", id, "failure_class", approvalDisableFailureClass(disableErr))
			return Installation{}, errors.Join(err, fmt.Errorf("disable after failed approval: %w", disableErr))
		}
		return Installation{}, err
	}
	installed, err := registry.CompleteActivation(ctx, id)
	if err != nil {
		if _, disableErr := registry.Disable(cleanup, id); disableErr != nil {
			slog.Error("disable after failed extension approval", "extension_id", id, "failure_class", approvalDisableFailureClass(disableErr))
			return Installation{}, errors.Join(err, fmt.Errorf("disable after failed approval: %w", disableErr))
		}
		return Installation{}, err
	}
	return installed, nil
}

func approvalDisableFailureClass(err error) string {
	switch {
	case errors.Is(err, ErrNotFound):
		return "not_found"
	case errors.Is(err, ErrConflict):
		return "state_conflict"
	case errors.Is(err, ErrRecoveryRequired):
		return "recovery_required"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline"
	default:
		return "storage_or_internal"
	}
}
