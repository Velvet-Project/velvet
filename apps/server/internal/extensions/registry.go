package extensions

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/extensionbroker"
	"github.com/Velvet-Project/velvet-server/internal/pluginid"
	"github.com/Velvet-Project/velvet-server/internal/userdata"
)

var (
	ErrNotFound     = errors.New("extension not found")
	ErrInvalid      = errors.New("extension request invalid")
	ErrConflict     = errors.New("extension state conflict")
	ErrIncompatible = errors.New("extension is incompatible with host capabilities")
)

type State string

const (
	StateAwaitingReview State = "awaiting_review"
	StateMigrating      State = "migrating"
	StateEnabled        State = "enabled"
	StateDisabled       State = "disabled"
)

type Installation struct {
	StorageReviewed bool `json:"storageReviewed,omitempty"`
	// UserDataStorage remembers the reviewed storage choice across staged upgrades.
	// It grants no authority; only GrantedPermissions can enable server storage.
	UserDataStorage string   `json:"userDataStorage,omitempty"`
	Manifest        Manifest `json:"manifest"`
	Digest          string   `json:"digest"`
	// Origin is where the package came from. Upgrades keep its class.
	Origin             Origin         `json:"origin"`
	State              State          `json:"state"`
	GrantedPermissions []Permission   `json:"grantedPermissions"`
	CredentialDigest   string         `json:"credentialDigest"`
	AppliedMigrations  []string       `json:"appliedMigrations"`
	InstalledAt        time.Time      `json:"installedAt"`
	UpdatedAt          time.Time      `json:"updatedAt"`
	EventQueueGap      *EventQueueGap `json:"eventQueueGap,omitempty"`
	// PendingUpdate is a newer version staged for review while this version
	// keeps running. Approving its digest applies it.
	PendingUpdate *PendingUpdate `json:"pendingUpdate,omitempty"`
	// UpdateFailure is the last update that could not be applied.
	// At the installed digest, the plugin is disabled at the new
	// version until the update is retried; UpdateTarget is the state the
	// retry leaves it in. A later update clears both.
	UpdateFailure *UpdateFailure `json:"updateFailure,omitempty"`
	UpdateTarget  State          `json:"updateTarget,omitempty"`
	// UpdateInProgress marks an update being applied, durably, so the next
	// start resolves one the server stopped in the middle of.
	UpdateInProgress *UpdateInProgress `json:"updateInProgress,omitempty"`
}

type Registry struct {
	privacy            *userPrivacy
	root, registryPath string
	identityKey        []byte
	identityMu         sync.Mutex
	mu                 sync.Mutex
	deliveryMu         sync.Mutex
	runnerMu           sync.Mutex
	runner             *Runner
	userDataWorker     burstWorker
	compiler           moduleCompiler
	backgroundCancel   context.CancelFunc
	backgroundWait     sync.WaitGroup
	workspaceMu        map[string]*sync.Mutex
	httpBroker         *extensionbroker.Service
	hostMu             sync.RWMutex
	// protocolPool holds compiled protocol modules (runner_protocol.go).
	protocolOnce     sync.Once
	protocolPool     *protocolPool
	hostDatabase     DatabaseCapabilities
	capabilities     *CapabilityMux
	credentialEraser CapabilityDataEraser
	capabilityAudit  extensionbroker.AuditRecorder
	onUserDataReady  func()
	// clearGenerationsMu admits one advance of the user-data plugin's clear
	// generations after a restore at a time, and serializes it with restore
	// publication (taken before the workspace lock).
	clearGenerationsMu sync.Mutex
	// settlementHold holds a restore's advance back while it reports true.
	settlementHold func(context.Context) bool
	// handoffStoppedCheck reports a legacy handoff stopped for good.
	handoffStoppedCheck func() bool
	// handoffHolds counts the accounts the legacy handoff has held
	// (HoldUserDataRestores), so a restore can tell the handoff progressed
	// while its upload was read.
	handoffHolds atomic.Uint64
	// identities caches the identity ledger (rename.go), under identityMu.
	identities map[string]string
	// renameMu admits one plugin ID migration at a time.
	renameMu sync.Mutex
	// clientBundles caches parsed bundles or parse failures of client plugins, by digest, under clientMu.
	clientMu      sync.Mutex
	clientBundles map[string]clientBundleEntry
}

func (registry *Registry) StartDelivery() {
	registry.mu.Lock()
	if registry.backgroundCancel != nil {
		registry.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	registry.backgroundCancel = cancel
	registry.backgroundWait.Add(1)
	registry.mu.Unlock()
	go func() {
		defer registry.backgroundWait.Done()
		registry.compileUserData()
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			registry.deliverAll(ctx)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

func (registry *Registry) Close() error {
	registry.mu.Lock()
	cancel := registry.backgroundCancel
	registry.backgroundCancel = nil
	registry.mu.Unlock()
	if cancel != nil {
		cancel()
		registry.backgroundWait.Wait()
	}
	registry.compiler.close()
	registry.userDataWorker.close()
	if registry.protocolPool != nil {
		registry.protocolPool.close()
	}
	return nil
}

func NewRegistry(root string) (*Registry, error) {
	if strings.TrimSpace(root) == "" {
		return nil, ErrInvalid
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolve extension root: %w", err)
	}
	if err := os.MkdirAll(root, 0o750); err != nil {
		return nil, fmt.Errorf("create extension root: %w", err)
	}
	return &Registry{root: root, registryPath: filepath.Join(root, "registry.json"), workspaceMu: map[string]*sync.Mutex{}}, nil
}

func loadOrCreateIdentityKey(path string) ([]byte, error) {
	key, err := os.ReadFile(path)
	if err == nil {
		if len(key) != 32 {
			return nil, fmt.Errorf("extension identity key has an invalid length")
		}
		return key, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read extension identity key: %w", err)
	}
	key = make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("create extension identity key: %w", err)
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return loadOrCreateIdentityKey(path)
	}
	if err != nil {
		return nil, fmt.Errorf("create extension identity key: %w", err)
	}
	if _, err := file.Write(key); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("write extension identity key: %w", err)
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("sync extension identity key: %w", err)
	}
	if err := file.Close(); err != nil {
		return nil, fmt.Errorf("close extension identity key: %w", err)
	}
	directory, err := os.Open(filepath.Dir(path))
	if err != nil {
		return nil, fmt.Errorf("open extension identity directory: %w", err)
	}
	if err := directory.Sync(); err != nil {
		_ = directory.Close()
		return nil, fmt.Errorf("sync extension identity directory: %w", err)
	}
	if err := directory.Close(); err != nil {
		return nil, fmt.Errorf("close extension identity directory: %w", err)
	}
	return key, nil
}

func (registry *Registry) ensureIdentityKey() error {
	registry.identityMu.Lock()
	defer registry.identityMu.Unlock()
	if len(registry.identityKey) != 0 {
		return nil
	}
	key, err := loadOrCreateIdentityKey(filepath.Join(registry.root, ".identity-key"))
	if err != nil {
		return err
	}
	registry.identityKey = key
	return nil
}

func (registry *Registry) extensionActor(id, subject, role string) (*Actor, error) {
	validSystemActor := role == "system" && subject == pluginid.SystemSubject(id)
	if subject == "" || (role != "user" && role != "admin" && !validSystemActor) {
		return nil, ErrInvalid
	}
	registry.identityMu.Lock()
	defer registry.identityMu.Unlock()
	if len(registry.identityKey) == 0 {
		identityKey, err := os.ReadFile(filepath.Join(registry.root, ".identity-key"))
		if err != nil {
			return nil, fmt.Errorf("read extension identity key: %w", err)
		}
		if len(identityKey) != 32 {
			return nil, errors.New("extension identity key has an invalid length")
		}
		registry.identityKey = identityKey
	}
	// A renamed plugin keeps the pseudonyms of the ID it had before.
	identity, err := registry.identityIDLocked(id)
	if err != nil {
		return nil, err
	}
	if validSystemActor {
		subject = pluginid.SystemSubject(identity)
	}
	mac := hmac.New(sha256.New, registry.identityKey)
	_, _ = mac.Write([]byte(identity))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write([]byte(subject))
	return &Actor{ID: hex.EncodeToString(mac.Sum(nil)), Role: role}, nil
}

func (registry *Registry) workspaceLock(id string) *sync.Mutex {
	registry.runnerMu.Lock()
	defer registry.runnerMu.Unlock()
	lock := registry.workspaceMu[id]
	if lock == nil {
		lock = &sync.Mutex{}
		registry.workspaceMu[id] = lock
	}
	return lock
}

func (registry *Registry) sharedRunner() *Runner {
	registry.runnerMu.Lock()
	defer registry.runnerMu.Unlock()
	if registry.runner == nil {
		registry.runner = &Runner{registry: registry, active: map[string]int{}}
	}
	return registry.runner
}

// Install stages a verified package from origin for review. Data an earlier
// installation of the same ID kept is reused only when it came from the same
// origin class; otherwise it is erased first (resetForeignData).
func (registry *Registry) Install(ctx context.Context, origin Origin, manifest Manifest, executable []byte, digest string) (Installation, error) {
	if err := ctx.Err(); err != nil {
		return Installation{}, err
	}
	if err := ValidateManifest(manifest); err != nil || !validDigest(digest) || len(executable) == 0 || len(executable) > 64<<20 {
		return Installation{}, ErrInvalid
	}
	if err := clientOriginAllowed(manifest, origin); err != nil {
		return Installation{}, err
	}
	manifest = normalizeManifest(manifest)
	workspaceLock := registry.workspaceLock(manifest.ID)
	if err := lockContext(ctx, workspaceLock); err != nil {
		return Installation{}, err
	}
	defer workspaceLock.Unlock()
	registry.mu.Lock()
	defer registry.mu.Unlock()
	if err := registry.checkOrigin(manifest.ID, origin); err != nil {
		return Installation{}, err
	}
	items, err := registry.load()
	if err != nil {
		return Installation{}, err
	}
	for _, item := range items {
		if item.Manifest.ID == manifest.ID {
			return Installation{}, ErrConflict
		}
	}
	if err := registry.resetForeignData(ctx, manifest.ID, origin); err != nil {
		return Installation{}, err
	}
	if err := registry.writeOrigin(manifest.ID, origin); err != nil {
		return Installation{}, err
	}
	now := time.Now().UTC()
	item := Installation{Manifest: manifest, Digest: digest, Origin: origin, State: StateAwaitingReview,
		GrantedPermissions: []Permission{}, AppliedMigrations: []string{}, InstalledAt: now, UpdatedAt: now}
	item.UserDataStorage = item.UserDataStorageMode()
	packageRoot := filepath.Join(registry.extensionRoot(manifest.ID), "package", digest)
	if err := os.MkdirAll(packageRoot, 0o750); err != nil {
		return Installation{}, fmt.Errorf("create extension package directory: %w", err)
	}
	executablePath := filepath.Join(packageRoot, manifest.Executable)
	_ = os.Chmod(executablePath, 0o700)
	if err := os.WriteFile(executablePath, executable, 0o500); err != nil {
		return Installation{}, fmt.Errorf("write extension executable: %w", err)
	}
	if err := os.Chmod(executablePath, 0o500); err != nil {
		return Installation{}, fmt.Errorf("protect extension executable: %w", err)
	}
	items = append(items, item)
	if err := registry.save(items); err != nil {
		return Installation{}, err
	}
	return item, nil
}

// Upgrade stages a verified package while preserving only extension-owned data.
// Every upgrade returns to explicit administrator review, even when permissions
// are unchanged. The package must come from the installation's origin class.
func (registry *Registry) Upgrade(ctx context.Context, origin Origin, manifest Manifest, executable []byte, digest string) (Installation, error) {
	if err := ctx.Err(); err != nil {
		return Installation{}, err
	}
	if err := ValidateManifest(manifest); err != nil || !validDigest(digest) || len(executable) == 0 || len(executable) > 64<<20 {
		return Installation{}, ErrInvalid
	}
	if err := clientOriginAllowed(manifest, origin); err != nil {
		return Installation{}, err
	}
	manifest = normalizeManifest(manifest)
	workspaceLock := registry.workspaceLock(manifest.ID)
	if err := lockContext(ctx, workspaceLock); err != nil {
		return Installation{}, err
	}
	defer workspaceLock.Unlock()
	registry.mu.Lock()
	defer registry.mu.Unlock()
	items, err := registry.load()
	if err != nil {
		return Installation{}, err
	}
	index := findInstallation(items, manifest.ID)
	if index < 0 {
		return Installation{}, ErrNotFound
	}
	if err := registry.checkOrigin(manifest.ID, origin); err != nil {
		return Installation{}, err
	}
	if !items[index].Origin.SameClass(origin) {
		return Installation{}, ErrOriginMismatch
	}
	if err := registry.ensureNoDurableInvocation(manifest.ID); err != nil {
		return Installation{}, err
	}
	if err := updateOwned(ctx, items[index]); err != nil {
		return Installation{}, err
	}
	if err := installedAsExpected(ctx, items[index]); err != nil {
		return Installation{}, err
	}
	if items[index].Digest == digest || items[index].Manifest.Version == manifest.Version {
		return Installation{}, ErrConflict
	}
	// Recover an interrupted data publication before any runtime entry is
	// removed: previous-data may still hold the only copy of the data.
	if err := registry.recoverWorkspace(manifest.ID); err != nil {
		return Installation{}, err
	}
	if err := registry.writePackage(manifest, executable, digest); err != nil {
		return Installation{}, err
	}
	if err := registry.writeOrigin(manifest.ID, origin); err != nil {
		return Installation{}, err
	}
	item := items[index]
	item.Origin = origin
	item.UserDataStorage = item.UserDataStorageMode()
	// This version replaces any update staged beside the old one and any
	// failed one recorded on it.
	item.PendingUpdate, item.UpdateFailure, item.UpdateTarget = nil, nil, ""
	item.Manifest, item.Digest, item.State = manifest, digest, StateAwaitingReview
	item.GrantedPermissions, item.CredentialDigest = []Permission{}, ""
	item.UpdatedAt = time.Now().UTC()
	items[index] = item
	// The replacement is committed before the old runtime is revoked: until
	// this write the old version keeps its credential and runs on, and once
	// it lands the old credential no longer verifies, so a failure revoking
	// the runtime leaves only files that grant nothing.
	if err := registry.save(items); err != nil {
		return Installation{}, err
	}
	if err := registry.revokeReplacedRuntime(manifest.ID); err != nil {
		return Installation{}, err
	}
	return item, nil
}

// upgradeRevokeHook, when a test sets it, runs before an upgrade revokes the
// replaced version's runtime; an error fails the revocation.
var upgradeRevokeHook func(id string) error

// revokeReplacedRuntime removes the replaced version's credential and
// workspaces, and previous data no recovery journal still owns.
func (registry *Registry) revokeReplacedRuntime(id string) error {
	if upgradeRevokeHook != nil {
		if err := upgradeRevokeHook(id); err != nil {
			return fmt.Errorf("revoke upgraded extension runtime: %w", err)
		}
	}
	entries := []string{"credential", "workspaces"}
	if owned, err := registry.previousDataOwned(id); err != nil {
		return err
	} else if !owned {
		entries = append(entries, "previous-data")
	}
	for _, runtimeEntry := range entries {
		if err := os.RemoveAll(filepath.Join(registry.extensionRoot(id), "runtime", runtimeEntry)); err != nil {
			return fmt.Errorf("revoke upgraded extension runtime: %w", err)
		}
	}
	return nil
}

// writePackage writes a verified package's executable under its digest. A
// package already written there (an explicit downgrade, or an update staged
// before) is reused when its bytes are the same; a read-only executable is
// never overwritten.
func (registry *Registry) writePackage(manifest Manifest, executable []byte, digest string) error {
	packageRoot := filepath.Join(registry.extensionRoot(manifest.ID), "package", digest)
	if err := os.MkdirAll(packageRoot, 0o750); err != nil {
		return fmt.Errorf("create upgraded extension package directory: %w", err)
	}
	executablePath := filepath.Join(packageRoot, manifest.Executable)
	previous, readErr := os.ReadFile(executablePath)
	if errors.Is(readErr, os.ErrNotExist) {
		if err := os.WriteFile(executablePath, executable, 0o500); err != nil {
			return fmt.Errorf("write upgraded extension executable: %w", err)
		}
		return nil
	}
	if readErr != nil {
		return fmt.Errorf("read staged extension executable: %w", readErr)
	}
	if !bytes.Equal(previous, executable) {
		return ErrConflict
	}
	return nil
}

// readPackage reads the executable written for manifest under digest.
func (registry *Registry) readPackage(manifest Manifest, digest string) ([]byte, error) {
	executable, err := os.ReadFile(filepath.Join(registry.extensionRoot(manifest.ID), "package", digest,
		manifest.Executable))
	if err != nil {
		return nil, fmt.Errorf("read staged extension executable: %w", err)
	}
	return executable, nil
}

func validDigest(value string) bool {
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == sha256.Size && value == strings.ToLower(value)
}

func normalizeManifest(manifest Manifest) Manifest {
	if manifest.Permissions == nil {
		manifest.Permissions = []Permission{}
	}
	if manifest.Events == nil {
		manifest.Events = []string{}
	}
	if manifest.Tasks == nil {
		manifest.Tasks = []string{}
	}
	if manifest.Routes == nil {
		manifest.Routes = []string{}
	}
	if manifest.Resources == nil {
		manifest.Resources = []string{}
	}
	if manifest.Migrations == nil {
		manifest.Migrations = []Migration{}
	}
	if manifest.RequiredBrokers == nil {
		manifest.RequiredBrokers = []BrokerCapability{}
	}
	if manifest.DatabaseRequirements == nil {
		manifest.DatabaseRequirements = []DatabaseRequirement{}
	}
	if manifest.Distribution == DistributionClientPlugin {
		manifest.Limits = clientPluginLimits
	}
	return manifest
}

func (registry *Registry) Activate(ctx context.Context, id, digest string, grants []Permission) (Installation, string, error) {
	registry.compiler.retry(id)
	if err := ctx.Err(); err != nil {
		return Installation{}, "", err
	}
	workspaceLock := registry.workspaceLock(id)
	if err := lockContext(ctx, workspaceLock); err != nil {
		return Installation{}, "", err
	}
	defer workspaceLock.Unlock()
	registry.mu.Lock()
	defer registry.mu.Unlock()
	items, err := registry.load()
	if err != nil {
		return Installation{}, "", err
	}
	index := findInstallation(items, id)
	if index < 0 {
		return Installation{}, "", ErrNotFound
	}
	item := items[index]
	if err := registry.ensureNoDurableInvocation(id); err != nil {
		return Installation{}, "", err
	}
	if item.Digest != digest || !permissionsSubset(grants, item.Manifest.Permissions) {
		return Installation{}, "", ErrInvalid
	}
	if err := updateOwned(ctx, item); err != nil {
		return Installation{}, "", err
	}
	if !manifestCompatibleWithHost(item.Manifest, registry.hostCapabilitiesSnapshot()) {
		return Installation{}, "", ErrIncompatible
	}
	if len(item.Manifest.Tasks) != 0 || len(item.Manifest.Routes) != 0 || len(item.Manifest.Resources) != 0 {
		if err := registry.ensureIdentityKey(); err != nil {
			return Installation{}, "", err
		}
	}
	credentialBytes := make([]byte, 32)
	if _, err := rand.Read(credentialBytes); err != nil {
		return Installation{}, "", fmt.Errorf("create extension credential: %w", err)
	}
	credential := hex.EncodeToString(credentialBytes)
	credentialDigest := sha256.Sum256([]byte(credential))
	if id == UserDataPluginID && registry.privacy != nil {
		if permissionsSubset([]Permission{PermissionUserData}, grants) {
			if len(registry.privacy.records) == 0 || (!item.StorageReviewed && ctx.Value(storageReview{}) != true) {
				return Installation{}, "", ErrInvalid
			}
			item.StorageReviewed = true
		} else {
			// A later grant must not silently re-enable earlier users.
			if err := os.RemoveAll(filepath.Join(registry.extensionRoot(id), "consent")); err != nil {
				return Installation{}, "", err
			}
			item.StorageReviewed = false
		}
	}
	item.GrantedPermissions = normalizedPermissions(grants)
	item.UserDataStorage = (Installation{Manifest: item.Manifest, GrantedPermissions: item.GrantedPermissions}).UserDataStorageMode()
	item.CredentialDigest = hex.EncodeToString(credentialDigest[:])
	item.State, item.UpdatedAt = StateMigrating, time.Now().UTC()
	items[index] = item
	// Recover an interrupted data publication before creating data, so an
	// empty data directory never hides the previous data.
	if err := registry.recoverWorkspace(id); err != nil {
		return Installation{}, "", err
	}
	if err := registry.ensureOwnedStorage(item); err != nil {
		return Installation{}, "", err
	}
	if id == UserDataPluginID && registry.privacy != nil && len(registry.privacy.records) > 0 {
		if err := registry.protectUserData(ctx, item.Manifest.Limits.MaxStorageBytes); err != nil {
			return Installation{}, "", err
		}
	}
	if err := registry.writeRuntimeCredential(item.Manifest.ID, credential); err != nil {
		return Installation{}, "", err
	}
	if err := registry.save(items); err != nil {
		return Installation{}, "", err
	}
	return item, credential, nil
}

func (registry *Registry) Disable(ctx context.Context, id string) (Installation, error) {
	defer registry.compiler.end(id)
	return registry.changeState(ctx, id, StateDisabled)
}

func (registry *Registry) CompleteActivation(ctx context.Context, id string) (Installation, error) {
	item, err := registry.completeActivation(ctx, id)
	if err == nil {
		registry.notifyUserDataReady(item)
		if item.Manifest.ID == UserDataPluginID {
			registry.compileUserData()
		}
	}
	return item, err
}

func (registry *Registry) completeActivation(ctx context.Context, id string) (Installation, error) {
	if err := ctx.Err(); err != nil {
		return Installation{}, err
	}
	workspaceLock := registry.workspaceLock(id)
	if err := lockContext(ctx, workspaceLock); err != nil {
		return Installation{}, err
	}
	defer workspaceLock.Unlock()
	registry.mu.Lock()
	defer registry.mu.Unlock()
	items, err := registry.load()
	if err != nil {
		return Installation{}, err
	}
	index := findInstallation(items, id)
	if index < 0 {
		return Installation{}, ErrNotFound
	}
	if err := registry.ensureNoDurableInvocation(id); err != nil {
		return Installation{}, err
	}
	if err := updateOwned(ctx, items[index]); err != nil {
		return Installation{}, err
	}
	if items[index].State != StateMigrating || hasPendingMigrations(items[index]) || protocolConflict(items, index) {
		return Installation{}, ErrConflict
	}
	if err := registry.checkClientEnable(items, items[index]); err != nil {
		return Installation{}, err
	}
	items[index].State, items[index].UpdatedAt = StateEnabled, time.Now().UTC()
	if err := registry.save(items); err != nil {
		return Installation{}, err
	}
	return items[index], nil
}

func (registry *Registry) Enable(ctx context.Context, id string) (Installation, error) {
	registry.compiler.retry(id)
	item, err := registry.changeState(ctx, id, StateEnabled)
	if err == nil {
		registry.notifyUserDataReady(item)
	}
	return item, err
}

// SetUserDataReadyHook runs after the user-data plugin becomes enabled with
// its store grant. The hook only signals: it is invoked without the caller's
// context and without the registry lock, and it must return without importing.
func (registry *Registry) SetUserDataReadyHook(hook func()) {
	if registry == nil {
		return
	}
	registry.hostMu.Lock()
	registry.onUserDataReady = hook
	registry.hostMu.Unlock()
}

func (registry *Registry) notifyUserDataReady(item Installation) {
	if item.Manifest.ID != UserDataPluginID || item.State != StateEnabled ||
		!containsString(item.Manifest.Resources, UserDataResource) ||
		!permissionsSubset([]Permission{PermissionUserData}, item.GrantedPermissions) {
		return
	}
	registry.hostMu.RLock()
	hook := registry.onUserDataReady
	registry.hostMu.RUnlock()
	if hook != nil {
		hook()
	}
}

func (registry *Registry) changeState(ctx context.Context, id string, state State) (Installation, error) {
	if err := ctx.Err(); err != nil {
		return Installation{}, err
	}
	workspaceLock := registry.workspaceLock(id)
	if err := lockContext(ctx, workspaceLock); err != nil {
		return Installation{}, err
	}
	defer workspaceLock.Unlock()
	registry.mu.Lock()
	defer registry.mu.Unlock()
	items, err := registry.load()
	if err != nil {
		return Installation{}, err
	}
	index := findInstallation(items, id)
	if index < 0 {
		return Installation{}, ErrNotFound
	}
	if err := updateOwned(ctx, items[index]); err != nil {
		return Installation{}, err
	}
	if items[index].CredentialDigest == "" {
		return Installation{}, ErrConflict
	}
	if state != StateDisabled {
		if err := registry.ensureNoDurableInvocation(id); err != nil {
			return Installation{}, err
		}
	}
	if state == StateDisabled && items[index].State == StateDisabled {
		return items[index], syncDirectory(registry.root)
	}
	if state == StateEnabled && (hasPendingMigrations(items[index]) || protocolConflict(items, index)) {
		return Installation{}, ErrConflict
	}
	if state == StateEnabled {
		if err := registry.checkClientEnable(items, items[index]); err != nil {
			return Installation{}, err
		}
	}
	// Enabling a failed update is possible only once it was activated and
	// every migration ran: the new version is complete, so the failure ends.
	if state == StateEnabled && failedAtInstalledVersion(items[index]) {
		items[index].UpdateFailure, items[index].UpdateTarget = nil, ""
	}
	items[index].State, items[index].UpdatedAt = state, time.Now().UTC()
	if err := registry.save(items); err != nil {
		return Installation{}, err
	}
	return items[index], nil
}

func hasPendingMigrations(item Installation) bool {
	applied := make(map[string]struct{}, len(item.AppliedMigrations))
	for _, migrationID := range item.AppliedMigrations {
		applied[migrationID] = struct{}{}
	}
	for _, migration := range item.Manifest.Migrations {
		if _, exists := applied[migration.ID]; !exists {
			return true
		}
	}
	return false
}

func (registry *Registry) Uninstall(ctx context.Context, id string, deleteData bool) error {
	defer registry.compiler.end(id) // Once the locks are free.
	if err := ctx.Err(); err != nil {
		return err
	}
	workspaceLock := registry.workspaceLock(id)
	if err := lockContext(ctx, workspaceLock); err != nil {
		return err
	}
	defer workspaceLock.Unlock()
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
	if err := updateOwned(ctx, items[index]); err != nil {
		return err
	}
	if err := registry.ensureNoDurableInvocation(id); err != nil {
		return err
	}
	if err := registry.recoverProtectedRestore(ctx, items[index]); err != nil {
		return err
	}
	if deleteData {
		if eraser := registry.capabilityMux(); eraser != nil {
			if err := eraser.DeleteExtensionData(ctx, id); err != nil {
				return fmt.Errorf("delete broker-owned extension data: %w", err)
			}
		}
		if err := os.RemoveAll(registry.extensionRoot(id)); err != nil {
			return fmt.Errorf("delete extension-owned data: %w", err)
		}
		if id == UserDataPluginID {
			if err := registry.deleteUserDataSeed(); err != nil {
				return err
			}
		}
		if err := registry.purgeInvocationEvidence(ctx, id); err != nil {
			return err
		}
	} else {
		directories := []string{"package", "runtime"}
		if id == UserDataPluginID {
			directories = append(directories, "consent")
		}
		for _, directory := range directories {
			if err := os.RemoveAll(filepath.Join(registry.extensionRoot(id), directory)); err != nil {
				return fmt.Errorf("remove uninstalled extension %s: %w", directory, err)
			}
		}
	}
	items = append(items[:index], items[index+1:]...)
	if err := registry.save(items); err != nil {
		return err
	}
	return nil
}

func (registry *Registry) writeRuntimeCredential(id, credential string) error {
	directory := filepath.Join(registry.extensionRoot(id), "runtime")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return fmt.Errorf("create extension runtime directory: %w", err)
	}
	if err := os.WriteFile(filepath.Join(directory, "credential"), []byte(credential), 0o600); err != nil {
		return fmt.Errorf("write extension runtime credential: %w", err)
	}
	return nil
}

func (registry *Registry) runtimeCredential(ctx context.Context, id string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	payload, err := os.ReadFile(filepath.Join(registry.extensionRoot(id), "runtime", "credential"))
	if err != nil {
		return "", fmt.Errorf("read extension runtime credential: %w", err)
	}
	return string(payload), nil
}

func (registry *Registry) List(ctx context.Context) ([]Installation, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	registry.mu.Lock()
	defer registry.mu.Unlock()
	return registry.load()
}

// Export writes a bounded ZIP containing only the extension's owned data and
// migration ledger. Packages and credentials are deliberately excluded.
func (registry *Registry) Export(ctx context.Context, id string, destination io.Writer) error {
	return registry.ExportForBackup(ctx, id, destination, true)
}

// ExportForBackup rechecks the data under the publication lock. If the first
// private write raced the identity snapshot, restart with a protected snapshot.
func (registry *Registry) ExportForBackup(ctx context.Context, id string, destination io.Writer, privateSnapshot bool) error {
	workspaceLock := registry.workspaceLock(id)
	if err := lockContext(ctx, workspaceLock); err != nil {
		return err
	}
	defer workspaceLock.Unlock()
	items, err := registry.List(ctx)
	if err != nil {
		return err
	}
	index := findInstallation(items, id)
	if index < 0 {
		return ErrNotFound
	}
	item := items[index]
	if err := registry.ensureNoDurableInvocation(id); err != nil {
		return err
	}
	if err := registry.recoverProtectedRestore(ctx, item); err != nil {
		return err
	}
	if canonical, _ := pluginid.Canonical(id); canonical == UserDataPluginID && !privateSnapshot {
		present, err := hasDocuments(ctx, filepath.Join(registry.extensionRoot(id), "data"))
		if err != nil {
			return err
		}
		if present {
			return errors.New("private records require a fresh encrypted backup")
		}
	}
	archive := zip.NewWriter(destination)
	var total int64
	for _, directory := range []string{"data", "migrations"} {
		root := filepath.Join(registry.extensionRoot(id), directory)
		err := filepath.WalkDir(root, func(filePath string, entry fs.DirEntry, walkErr error) error {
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
			if total > item.Manifest.Limits.MaxStorageBytes {
				return ErrConflict
			}
			relative, err := filepath.Rel(registry.extensionRoot(id), filePath)
			if err != nil {
				return err
			}
			writer, err := archive.Create(filepath.ToSlash(relative))
			if err != nil {
				return err
			}
			file, err := os.Open(filePath)
			if err != nil {
				return err
			}
			_, copyErr := io.Copy(writer, file)
			closeErr := file.Close()
			if copyErr != nil {
				return copyErr
			}
			return closeErr
		})
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			_ = archive.Close()
			return fmt.Errorf("export extension-owned %s: %w", directory, err)
		}
	}
	if exporter := registry.capabilityMux(); exporter != nil {
		writer, err := archive.Create("broker/capability-data.json")
		if err != nil {
			_ = archive.Close()
			return err
		}
		bounded := &extensionExportWriter{destination: writer, total: &total,
			limit: item.Manifest.Limits.MaxStorageBytes}
		if err := exporter.ExportExtensionData(ctx, id, bounded); err != nil {
			_ = archive.Close()
			return fmt.Errorf("export broker-owned extension data: %w", err)
		}
	}
	if err := archive.Close(); err != nil {
		return fmt.Errorf("finalize extension export: %w", err)
	}
	return nil
}

type extensionExportWriter struct {
	destination io.Writer
	total       *int64
	limit       int64
}

func (writer *extensionExportWriter) Write(payload []byte) (int, error) {
	if writer == nil || writer.destination == nil || writer.total == nil ||
		int64(len(payload)) > writer.limit-*writer.total {
		return 0, ErrConflict
	}
	written, err := writer.destination.Write(payload)
	*writer.total += int64(written)
	return written, err
}

type BackupPackage struct {
	Manifest          Manifest  `json:"manifest"`
	Digest            string    `json:"digest"`
	Origin            *Origin   `json:"origin,omitempty"`
	ExecutableSHA256  string    `json:"executableSha256"`
	AppliedMigrations []string  `json:"appliedMigrations"`
	InstalledAt       time.Time `json:"installedAt"`
	// IdentityID is the ID the plugin's actor pseudonyms derive from, when
	// it is not the manifest ID (see IdentityID).
	IdentityID string `json:"identityId,omitempty"`
}

// ExportIdentity preserves the host key used to derive extension-scoped actor
// pseudonyms. It is not an extension runtime credential, but it is required to
// make restored user-owned records addressable by the same users.
func (registry *Registry) ExportIdentity(ctx context.Context, destination io.Writer) error {
	private, err := registry.BackupNeedsEncryption(ctx)
	if err != nil {
		return err
	}
	return registry.ExportBackupIdentity(ctx, destination, private)
}

// ExportBackupIdentity binds the key snapshot to the same decision as the data
// export. A pre-upgrade archive has only the original identity key.
func (registry *Registry) ExportBackupIdentity(ctx context.Context, destination io.Writer, private bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	raw, err := os.ReadFile(filepath.Join(registry.root, ".identity-key"))
	if errors.Is(err, os.ErrNotExist) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if len(raw) != 32 {
		return ErrInvalid
	}
	if private {
		if _, err := os.Stat(registry.seedPath()); err == nil {
			if registry.privacy == nil || !registry.privacy.persisted {
				return errors.New("unlock User Data before backing up encrypted documents")
			}
			if len(registry.privacy.seed) != 32 {
				return ErrInvalid
			}
			encoded, err := sealRecord(registry.privacy.wrapping, "backup-identity", append(bytes.Clone(raw), registry.privacy.seed...))
			if err != nil {
				return err
			}
			raw = encoded
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		} else if _, err := os.Stat(filepath.Join(registry.extensionRoot(UserDataPluginID), ".sealed-v1")); !errors.Is(err, fs.ErrNotExist) {
			return errors.New("missing User Data storage seed")
		}
	}
	_, err = destination.Write(raw)
	return err
}

// RestoreIdentity writes the backed-up pseudonym key only when the target has
// no key. An existing different key is a conflict and is never overwritten.
func (registry *Registry) RestoreIdentity(ctx context.Context, source io.Reader) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	raw, err := io.ReadAll(io.LimitReader(source, wrappedIdentitySize+1))
	if err != nil {
		return err
	}
	registry.identityMu.Lock()
	defer registry.identityMu.Unlock()
	if err := registry.CheckBackupIdentity(raw); err != nil {
		return err
	}
	key, seed, err := registry.decodeIdentity(raw)
	if err != nil {
		return err
	}
	if seed != nil {
		// Defer persistence until the corresponding bundle clears conflict
		// checks. Staging only needs the seed in memory.
		registry.useSeed(seed)
	}
	path := filepath.Join(registry.root, ".identity-key")
	if _, err = os.Stat(path); err == nil {
		return nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	if _, err = file.Write(key); err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = syncUserDataPath(registry.root); err != nil {
		return err
	}
	registry.identityKey = bytes.Clone(key)
	return nil
}

// ExportBackupPackage preserves the exact verified executable and non-secret
// installation identity. Credentials, grants, runtime state, and identity keys
// are deliberately omitted.
func (registry *Registry) ExportBackupPackage(ctx context.Context, id string, destination io.Writer) error {
	items, err := registry.List(ctx)
	if err != nil {
		return err
	}
	index := findInstallation(items, id)
	if index < 0 {
		return ErrNotFound
	}
	item := items[index]
	executablePath := filepath.Join(registry.extensionRoot(id), "package", item.Digest, item.Manifest.Executable)
	executableFile, err := os.Open(executablePath)
	if err != nil {
		return err
	}
	var executableBuffer bytes.Buffer
	_, err = copyExtensionContext(ctx, &executableBuffer, io.LimitReader(executableFile, (64<<20)+1))
	_ = executableFile.Close()
	if err != nil || executableBuffer.Len() == 0 || executableBuffer.Len() > 64<<20 {
		return ErrInvalid
	}
	executable := executableBuffer.Bytes()
	sum := sha256.Sum256(executable)
	origin := item.Origin
	identity, err := registry.IdentityID(id)
	if err != nil {
		return err
	}
	metadata := BackupPackage{Manifest: item.Manifest, Digest: item.Digest, Origin: &origin, ExecutableSHA256: hex.EncodeToString(sum[:]), AppliedMigrations: append([]string(nil), item.AppliedMigrations...), InstalledAt: item.InstalledAt}
	if identity != id {
		metadata.IdentityID = identity
	}
	payload, err := json.Marshal(metadata)
	if err != nil {
		return err
	}
	archive := zip.NewWriter(destination)
	writer, err := archive.Create("installation.json")
	if err == nil {
		_, err = writer.Write(payload)
	}
	if err == nil {
		writer, err = archive.Create("package/" + item.Manifest.Executable)
	}
	if err == nil {
		_, err = copyExtensionContext(ctx, writer, bytes.NewReader(executable))
	}
	closeErr := archive.Close()
	if err != nil {
		return err
	}
	return closeErr
}

// RestoreBackupPackage installs an exact backed-up package in awaiting-review
// state. Existing identical packages are left untouched; no extension is
// silently enabled and no credential is recreated.
func (registry *Registry) RestoreBackupPackage(ctx context.Context, source io.Reader) error {
	temporary, err := os.CreateTemp(registry.root, ".restore-package-*.zip")
	if err != nil {
		return err
	}
	name := temporary.Name()
	defer os.Remove(name)
	if _, err = copyExtensionContext(ctx, temporary, io.LimitReader(source, (65<<20)+1)); err != nil {
		_ = temporary.Close()
		return err
	}
	info, statErr := temporary.Stat()
	if statErr != nil || info == nil || info.Size() > 65<<20 {
		_ = temporary.Close()
		return ErrInvalid
	}
	if err = temporary.Close(); err != nil {
		return err
	}
	archive, err := zip.OpenReader(name)
	if err != nil {
		return ErrInvalid
	}
	defer archive.Close()
	var metadata BackupPackage
	var executable []byte
	metadataEntries, executableEntries := 0, 0
	executableEntry := ""
	for _, entry := range archive.File {
		switch entry.Name {
		case "installation.json":
			metadataEntries++
			reader, openErr := entry.Open()
			if openErr != nil {
				return openErr
			}
			payload, readErr := io.ReadAll(io.LimitReader(reader, 1<<20))
			_ = reader.Close()
			if readErr != nil || json.Unmarshal(payload, &metadata) != nil {
				return ErrInvalid
			}
		default:
			if !strings.HasPrefix(entry.Name, "package/") || entry.FileInfo().IsDir() {
				return ErrInvalid
			}
			executableEntries++
			executableEntry = entry.Name
			reader, openErr := entry.Open()
			if openErr != nil {
				return openErr
			}
			executable, err = io.ReadAll(io.LimitReader(reader, (64<<20)+1))
			_ = reader.Close()
			if err != nil {
				return err
			}
		}
	}
	if metadataEntries != 1 || executableEntries != 1 || executableEntry != "package/"+metadata.Manifest.Executable || ValidateManifest(metadata.Manifest) != nil || !validDigest(metadata.Digest) || len(executable) == 0 || len(executable) > 64<<20 {
		return ErrInvalid
	}
	// A backup's origin is not a verified signature.
	if metadata.Manifest.Distribution == DistributionClientPlugin {
		return ErrClientPluginOrigin
	}
	sum := sha256.Sum256(executable)
	if !hmac.Equal([]byte(strings.ToLower(metadata.ExecutableSHA256)), []byte(hex.EncodeToString(sum[:]))) {
		return ErrInvalid
	}
	allowed := map[string]bool{}
	for _, migration := range metadata.Manifest.Migrations {
		allowed[migration.ID] = true
	}
	for _, migrationID := range metadata.AppliedMigrations {
		if !allowed[migrationID] {
			return ErrInvalid
		}
	}
	if metadata.InstalledAt.IsZero() || metadata.IdentityID != "" && !identifierPattern.MatchString(metadata.IdentityID) {
		return ErrInvalid
	}
	metadata.Manifest = normalizeManifest(metadata.Manifest)
	origin := inferredOrigin(metadata.Manifest.ID)
	if metadata.Origin != nil {
		origin = *metadata.Origin
	}
	identity := metadata.Manifest.ID
	if metadata.IdentityID != "" {
		identity = metadata.IdentityID
	}
	// A package backed up under a legacy official ID restores under its
	// current ID and keeps the pseudonyms of the legacy one.
	if moved, legacy := pluginid.Canonical(metadata.Manifest.ID); legacy && origin.FirstParty() {
		metadata.Manifest.ID = moved
	}
	registry.mu.Lock()
	defer registry.mu.Unlock()
	if err := registry.checkOrigin(metadata.Manifest.ID, origin); err != nil {
		return err
	}
	items, err := registry.load()
	if err != nil {
		return err
	}
	index := findInstallation(items, metadata.Manifest.ID)
	if index >= 0 {
		current := items[index]
		currentIdentity, err := registry.IdentityID(current.Manifest.ID)
		if err != nil {
			return err
		}
		if current.Digest == metadata.Digest && current.Origin.SameClass(origin) && current.State == StateAwaitingReview && current.CredentialDigest == "" && len(current.GrantedPermissions) == 0 && equalStringLists(current.AppliedMigrations, metadata.AppliedMigrations) && current.InstalledAt.Equal(metadata.InstalledAt) && currentIdentity == identity {
			return nil
		}
		return ErrConflict
	}
	packageRoot := filepath.Join(registry.extensionRoot(metadata.Manifest.ID), "package", metadata.Digest)
	if err = os.MkdirAll(packageRoot, 0o750); err != nil {
		return err
	}
	executablePath := filepath.Join(packageRoot, metadata.Manifest.Executable)
	if err = os.WriteFile(executablePath, executable, 0o500); err != nil {
		return err
	}
	if err = os.Chmod(executablePath, 0o500); err != nil {
		return err
	}
	for _, migrationID := range metadata.AppliedMigrations {
		if err = writeMigrationReceipt(registry.extensionRoot(metadata.Manifest.ID), migrationID); err != nil {
			return err
		}
	}
	if err = registry.writeOrigin(metadata.Manifest.ID, origin); err != nil {
		return err
	}
	if err = registry.setIdentityID(metadata.Manifest.ID, identity); err != nil {
		return err
	}
	now := time.Now().UTC()
	items = append(items, Installation{Manifest: metadata.Manifest, Digest: metadata.Digest, Origin: origin, State: StateAwaitingReview, GrantedPermissions: []Permission{}, CredentialDigest: "", AppliedMigrations: append([]string(nil), metadata.AppliedMigrations...), InstalledAt: metadata.InstalledAt, UpdatedAt: now})
	return registry.save(items)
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

// RestoreBackupBundle stages package metadata and owned data under a temporary
// registry, then publishes the complete extension directory in one rename.
// The registry row is written first so a crash leaves an explicit, resumable
// awaiting-review placeholder rather than unowned files.
func (registry *Registry) RestoreBackupBundle(ctx context.Context, packageSource, ownedSource io.Reader, ownedSHA256 string) error {
	if !validDigest(ownedSHA256) {
		return ErrInvalid
	}
	stagingRoot, err := os.MkdirTemp(registry.root, ".restore-bundle-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stagingRoot)
	staged, err := NewRegistry(stagingRoot)
	if err != nil {
		return err
	}
	defer staged.Close()
	staged.privacy = registry.privacy
	if err = staged.RestoreBackupPackage(ctx, packageSource); err != nil {
		return err
	}
	items, err := staged.List(ctx)
	if err != nil || len(items) != 1 {
		return ErrInvalid
	}
	item := items[0]
	identity, err := staged.IdentityID(item.Manifest.ID)
	if err != nil {
		return err
	}
	owned, err := os.CreateTemp(stagingRoot, ".owned-data-*.zip")
	if err != nil {
		return err
	}
	ownedName := owned.Name()
	defer os.Remove(ownedName)
	hash := sha256.New()
	if _, err = copyExtensionContext(ctx, io.MultiWriter(owned, hash), io.LimitReader(ownedSource, item.Manifest.Limits.MaxStorageBytes+1)); err != nil {
		_ = owned.Close()
		return err
	}
	info, statErr := owned.Stat()
	if statErr != nil || info.Size() > item.Manifest.Limits.MaxStorageBytes || !hmac.Equal([]byte(hex.EncodeToString(hash.Sum(nil))), []byte(ownedSHA256)) {
		_ = owned.Close()
		return ErrInvalid
	}
	if _, err = owned.Seek(0, io.SeekStart); err != nil {
		_ = owned.Close()
		return err
	}
	if err = staged.ImportOwnedData(ctx, item.Manifest.ID, owned); err != nil {
		_ = owned.Close()
		return err
	}
	if err = owned.Close(); err != nil {
		return err
	}
	needsSeed := false
	if item.Manifest.ID == UserDataPluginID && registry.privacy != nil {
		needsSeed, err = staged.PrivateDataPresent(ctx)
		if err != nil {
			return err
		}
		if needsSeed {
			if err = atomicWriteFile(filepath.Join(staged.extensionRoot(UserDataPluginID), ".sealed-v1"), []byte("1"), 0600); err != nil {
				return err
			}
		}
	}
	current, err := registry.List(ctx)
	if err != nil {
		return err
	}
	currentIndex := findInstallation(current, item.Manifest.ID)
	if currentIndex >= 0 {
		if err := updateOwned(ctx, current[currentIndex]); err != nil {
			return err
		}
		currentIdentity, err := registry.IdentityID(item.Manifest.ID)
		if err != nil {
			return err
		}
		if !sameRestoredInstallation(current[currentIndex], item) || currentIdentity != identity {
			return ErrConflict
		}
		if _, statErr = os.Stat(registry.extensionRoot(item.Manifest.ID)); statErr == nil {
			currentArchive, createErr := os.CreateTemp(stagingRoot, ".current-data-*.zip")
			if createErr != nil {
				return createErr
			}
			currentName := currentArchive.Name()
			defer os.Remove(currentName)
			currentHash := sha256.New()
			err = registry.Export(ctx, item.Manifest.ID, io.MultiWriter(currentArchive, currentHash))
			if closeErr := currentArchive.Close(); err == nil && closeErr != nil {
				return closeErr
			}
			if err != nil {
				if errors.Is(err, ErrRecoveryRequired) {
					return err
				}
				return ErrConflict
			}
			if hmac.Equal([]byte(hex.EncodeToString(currentHash.Sum(nil))), []byte(ownedSHA256)) {
				return nil
			}
			// The user-data plugin's clear generations are merged upward, never
			// copied, so a repeat of the same restore is a no-op when merging
			// the archive's into the current ones changes nothing and every
			// other file is the same.
			if item.Manifest.ID == UserDataPluginID {
				same, compareErr := registry.SameUserDataBackup(ctx, currentName, ownedName, item.Manifest.Limits.MaxStorageBytes)
				if compareErr != nil {
					return compareErr
				}
				if same {
					return nil
				}
			}
			return ErrConflict
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return statErr
		}
	}
	registry.mu.Lock()
	defer registry.mu.Unlock()
	current, err = registry.load()
	if err != nil {
		return err
	}
	currentIndex = findInstallation(current, item.Manifest.ID)
	if currentIndex >= 0 {
		if err := updateOwned(ctx, current[currentIndex]); err != nil {
			return err
		}
		if !sameRestoredInstallation(current[currentIndex], item) {
			return ErrConflict
		}
	} else {
		if _, statErr = os.Lstat(registry.extensionRoot(item.Manifest.ID)); statErr == nil {
			return ErrConflict
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return statErr
		}
		// The restored data keeps the pseudonyms it was written under.
		if err = registry.setIdentityID(item.Manifest.ID, identity); err != nil {
			return err
		}
		current = append(current, item)
		if err = registry.save(current); err != nil {
			return err
		}
	}
	if err = os.MkdirAll(filepath.Dir(registry.extensionRoot(item.Manifest.ID)), 0o750); err != nil {
		return err
	}
	// Publish the seed only after every check, and before the first
	// encrypted record becomes visible in this installation.
	if needsSeed {
		if err = registry.saveSeed(); err != nil {
			return err
		}
	}
	if err = os.Rename(staged.extensionRoot(item.Manifest.ID), registry.extensionRoot(item.Manifest.ID)); err != nil {
		return err
	}
	return syncDirectory(registry.root)
}

func sameRestoredInstallation(current, wanted Installation) bool {
	return current.Digest == wanted.Digest && current.Origin.SameClass(wanted.Origin) && current.State == StateAwaitingReview && current.CredentialDigest == "" && len(current.GrantedPermissions) == 0 && equalStringLists(current.AppliedMigrations, wanted.AppliedMigrations) && current.InstalledAt.Equal(wanted.InstalledAt)
}

func (registry *Registry) CanResumeBackupBundle(ctx context.Context, id, digest string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	items, err := registry.List(ctx)
	if err != nil {
		return false, err
	}
	index := findInstallation(items, id)
	if index < 0 || items[index].Digest != digest || items[index].State != StateAwaitingReview || items[index].CredentialDigest != "" || len(items[index].GrantedPermissions) != 0 {
		return false, nil
	}
	_, err = os.Lstat(registry.extensionRoot(id))
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	return false, err
}

func copyExtensionContext(ctx context.Context, destination io.Writer, source io.Reader) (int64, error) {
	buffer := make([]byte, 32*1024)
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		read, readErr := source.Read(buffer)
		if read > 0 {
			written, writeErr := destination.Write(buffer[:read])
			total += int64(written)
			if writeErr != nil {
				return total, writeErr
			}
			if written != read {
				return total, io.ErrShortWrite
			}
		}
		if errors.Is(readErr, io.EOF) {
			return total, nil
		}
		if readErr != nil {
			return total, readErr
		}
	}
}

// ImportOwnedData restores only the extension-owned data portion of an Export
// archive. Package bytes, credentials, runtime queues, and registry state are
// never accepted from a backup. The restore is refused while the installation
// is migrating, when it changed while the upload was read, and for the
// user-data plugin while Core's legacy handoff is pending (see
// restoreRefusal and publicationRefusal).
//
// For the user-data plugin the accounts' clear generations are never lowered:
// the archive's counters and tombstones are merged upward into
// the current ones, and once the data is published every account's
// generations are advanced past anything a client may hold, before any
// ordinary user data is served again. When the installation can serve user
// data now, that happens here and a failure fails the restore; otherwise
// (awaiting review, or the legacy handoff pending again) the first user-data
// use after that does it (see settleRestoredClearGenerations). Until it
// succeeds user data stays unavailable.
func (registry *Registry) ImportOwnedData(ctx context.Context, id string, source io.Reader) error {
	if err := registry.importOwnedData(ctx, id, source); err != nil {
		return err
	}
	if id != UserDataPluginID {
		return nil
	}
	item, err := registry.userDataStore(ctx)
	if errors.Is(err, userdata.ErrUnavailable) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := registry.settleRestoredClearGenerations(ctx, item, true); err != nil && !errors.Is(err, errClearGenerationsHeld) {
		return err
	}
	return nil
}

func (registry *Registry) importOwnedData(ctx context.Context, id string, source io.Reader) error {
	items, err := registry.List(ctx)
	if err != nil {
		return err
	}
	index := findInstallation(items, id)
	if index < 0 {
		return ErrNotFound
	}
	// The upload is spooled before any lock is taken, so a slow or stalled
	// upload holds up no invocation, advance or handoff. What publication
	// depends on is taken now and compared under the locks before publishing.
	started, err := registry.takeRestoreSnapshot(ctx, items[index])
	if err != nil {
		return err
	}
	if err := registry.restoreRefusal(started); err != nil {
		return err
	}
	runtimeRoot := filepath.Join(registry.extensionRoot(id), "runtime")
	if err := os.MkdirAll(runtimeRoot, 0o700); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(runtimeRoot, ".restore-*.zip")
	if err != nil {
		return err
	}
	temporaryName := temporary.Name()
	defer os.Remove(temporaryName)
	limit := items[index].Manifest.Limits.MaxStorageBytes
	if _, err = copyExtensionContext(ctx, temporary, io.LimitReader(source, limit+1)); err != nil {
		_ = temporary.Close()
		return err
	}
	if info, statErr := temporary.Stat(); statErr != nil || info.Size() > limit {
		_ = temporary.Close()
		return ErrConflict
	}
	if err = temporary.Close(); err != nil {
		return err
	}
	if id == UserDataPluginID {
		// Publication and the restore marker are serialized with any advance
		// and with the legacy handoff's accounts, which take this lock before
		// the workspace lock too.
		restoreLockWaitHook()
		if err := lockContext(ctx, &registry.clearGenerationsMu); err != nil {
			return err
		}
		defer registry.clearGenerationsMu.Unlock()
	}
	lock := registry.workspaceLock(id)
	if err := lockContext(ctx, lock); err != nil {
		return err
	}
	defer lock.Unlock()
	items, err = registry.List(ctx)
	if err != nil {
		return err
	}
	index = findInstallation(items, id)
	if index < 0 {
		return ErrNotFound
	}
	item := items[index]
	current, err := registry.takeRestoreSnapshot(ctx, item)
	if err != nil {
		return err
	}
	if err := registry.publicationRefusal(started, current); err != nil {
		return err
	}
	if err := registry.ensureNoDurableInvocation(id); err != nil {
		return err
	}
	if err := registry.recoverProtectedRestore(ctx, item); err != nil {
		return err
	}
	workspaceRoot := filepath.Join(runtimeRoot, "workspaces")
	if err := os.MkdirAll(workspaceRoot, 0o700); err != nil {
		return err
	}
	workspace, err := os.MkdirTemp(workspaceRoot, "restore-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(workspace)
	archive, err := zip.OpenReader(temporaryName)
	if err != nil {
		return ErrInvalid
	}
	defer archive.Close()
	var total int64
	var brokerSnapshot *zip.File
	for _, entry := range archive.File {
		if err := ctx.Err(); err != nil {
			return err
		}
		clean := filepath.Clean(filepath.FromSlash(entry.Name))
		if clean == filepath.Join("broker", "capability-data.json") {
			if brokerSnapshot != nil || entry.FileInfo().Mode()&os.ModeSymlink != 0 || entry.FileInfo().IsDir() {
				return ErrInvalid
			}
			total += int64(entry.UncompressedSize64)
			if total > item.Manifest.Limits.MaxStorageBytes {
				return ErrConflict
			}
			brokerSnapshot = entry
			continue
		}
		if clean == "data" || !strings.HasPrefix(clean, "data"+string(os.PathSeparator)) {
			continue
		}
		relative := strings.TrimPrefix(clean, "data"+string(os.PathSeparator))
		destination := filepath.Join(workspace, relative)
		resolved, relErr := filepath.Rel(workspace, destination)
		if relErr != nil || resolved == ".." || strings.HasPrefix(resolved, ".."+string(os.PathSeparator)) || entry.FileInfo().Mode()&os.ModeSymlink != 0 {
			return ErrInvalid
		}
		if entry.FileInfo().IsDir() {
			if err := os.MkdirAll(destination, 0o700); err != nil {
				return err
			}
			continue
		}
		total += int64(entry.UncompressedSize64)
		if total > item.Manifest.Limits.MaxStorageBytes {
			return ErrConflict
		}
		if err := os.MkdirAll(filepath.Dir(destination), 0o700); err != nil {
			return err
		}
		input, err := entry.Open()
		if err != nil {
			return err
		}
		output, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			_ = input.Close()
			return err
		}
		_, copyErr := io.Copy(output, io.LimitReader(input, int64(entry.UncompressedSize64)+1))
		inputErr, outputErr := input.Close(), output.Close()
		if copyErr != nil {
			return copyErr
		}
		if inputErr != nil {
			return inputErr
		}
		if outputErr != nil {
			return outputErr
		}
	}
	if id == UserDataPluginID {
		if registry.privacy != nil {
			present, err := hasDocuments(ctx, workspace)
			if err != nil {
				return err
			}
			if present {
				if err := registry.protectTree(ctx, workspace, item.Manifest.Limits.MaxStorageBytes, true); err != nil {
					return err
				}
			}
		}
		if err := registry.mergeClearGenerations(item, workspace); err != nil {
			return err
		}
	}
	if brokerSnapshot != nil {
		mux := registry.capabilityMux()
		if mux == nil {
			return ErrConflict
		}
		importer, exporter := mux, mux
		input, err := brokerSnapshot.Open()
		if err != nil {
			return err
		}
		if err := registry.beginProtectedRestore(ctx, item, exporter); err != nil {
			_ = input.Close()
			return err
		}
		rollback := func(cause error) error {
			if recoveryErr := registry.recoverProtectedRestore(context.WithoutCancel(ctx), item); recoveryErr != nil {
				return errors.Join(cause, recoveryErr)
			}
			return cause
		}
		if err := registry.stageProtectedWorkspace(ctx, item, workspace); err != nil {
			_ = input.Close()
			return rollback(err)
		}
		importErr := importer.ImportExtensionData(ctx, id, input)
		closeErr := input.Close()
		if importErr != nil {
			return rollback(fmt.Errorf("restore broker-owned extension data: %w", importErr))
		}
		if closeErr != nil {
			return rollback(closeErr)
		}
		if err := registry.finishProtectedRestore(item); err != nil {
			return rollback(err)
		}
		return nil
	}
	if err := registry.publishWorkspace(ctx, item, workspace); err != nil {
		return err
	}
	return nil
}

func (registry *Registry) VerifyCredential(ctx context.Context, id, credential string, permission Permission) bool {
	items, err := registry.List(ctx)
	if err != nil {
		return false
	}
	digest := sha256.Sum256([]byte(credential))
	for _, item := range items {
		if item.Manifest.ID == id && item.State == StateEnabled && item.CredentialDigest == hex.EncodeToString(digest[:]) &&
			permissionsSubset([]Permission{permission}, item.GrantedPermissions) {
			return true
		}
	}
	return false
}

func (registry *Registry) verifyCredentialForState(id, credential string, permission Permission, state State) bool {
	registry.mu.Lock()
	defer registry.mu.Unlock()
	items, err := registry.load()
	if err != nil {
		return false
	}
	digest := sha256.Sum256([]byte(credential))
	for _, item := range items {
		if item.Manifest.ID == id && item.State == state && item.CredentialDigest == hex.EncodeToString(digest[:]) &&
			permissionsSubset([]Permission{permission}, item.GrantedPermissions) {
			return true
		}
	}
	return false
}

func (registry *Registry) ensureOwnedStorage(item Installation) error {
	root := registry.extensionRoot(item.Manifest.ID)
	for _, directory := range []string{"data", "migrations", "exports"} {
		if err := os.MkdirAll(filepath.Join(root, directory), 0o750); err != nil {
			return fmt.Errorf("create extension-owned %s directory: %w", directory, err)
		}
	}
	return nil
}

// sharedTestCompilationCache, when set, is the compilation cache the workers
// of every registry use instead of their own. Only this package's TestMain
// sets it: the tests make hundreds of registries, each in its own temporary
// root, and without it every test recompiled its guest module in its first
// worker, which made the package take most of its 10-minute timeout in CI.
// Sharing is safe: the cache is keyed by the module's hash,
// wazero's version and the CPU's features, and written by atomic rename, as
// one registry's workers already share it.
var sharedTestCompilationCache string

// compilationCacheDir returns the directory worker processes share for
// compiled module code, or "" when it cannot be created, in which case each
// worker compiles its module itself. It sits beside installed/, outside every
// workspace a module can mount.
func (registry *Registry) compilationCacheDir() string {
	if sharedTestCompilationCache != "" {
		return sharedTestCompilationCache
	}
	dir := filepath.Join(registry.root, "compilation-cache")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return ""
	}
	return dir
}

func (registry *Registry) extensionRoot(id string) string {
	return filepath.Join(registry.root, "installed", id)
}

func (registry *Registry) load() ([]Installation, error) {
	payload, err := os.ReadFile(registry.registryPath)
	if errors.Is(err, fs.ErrNotExist) {
		return []Installation{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read extension registry: %w", err)
	}
	var items []Installation
	if err := json.Unmarshal(payload, &items); err != nil {
		return nil, fmt.Errorf("decode extension registry: %w", err)
	}
	for index := range items {
		// Installations from before origins were recorded get the inferred
		// origin, which the next registry write persists.
		if items[index].Origin.Kind == "" {
			items[index].Origin = inferredOrigin(items[index].Manifest.ID)
		}
		if pending := items[index].PendingUpdate; pending != nil && pending.Origin.Kind == "" {
			pending.Origin = items[index].Origin
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Manifest.ID < items[j].Manifest.ID })
	return items, nil
}

func (registry *Registry) save(items []Installation) error {
	payload, err := json.MarshalIndent(items, "", "  ")
	if err != nil {
		return fmt.Errorf("encode extension registry: %w", err)
	}
	temporary, err := os.CreateTemp(registry.root, ".registry-*")
	if err != nil {
		return fmt.Errorf("stage extension registry: %w", err)
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if _, err = temporary.Write(payload); err == nil {
		err = temporary.Sync()
	}
	closeErr := temporary.Close()
	if err != nil {
		return fmt.Errorf("write extension registry: %w", err)
	}
	if closeErr != nil {
		return fmt.Errorf("close extension registry: %w", closeErr)
	}
	if err := os.Rename(temporaryPath, registry.registryPath); err != nil {
		return fmt.Errorf("publish extension registry: %w", err)
	}
	return syncDirectory(registry.root)
}

func findInstallation(items []Installation, id string) int {
	for index := range items {
		if items[index].Manifest.ID == id {
			return index
		}
	}
	return -1
}

func permissionsSubset(values, declared []Permission) bool {
	allowed := make(map[Permission]struct{}, len(declared))
	for _, permission := range declared {
		allowed[permission] = struct{}{}
	}
	for _, permission := range values {
		if _, exists := allowed[permission]; !exists {
			return false
		}
	}
	return validPermissions(values)
}
