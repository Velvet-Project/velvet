package extensions

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/userdata"
)

// The user-data operations themselves (contracts, bounds, decoding, timeout,
// and audit), including release following, belong to the userdata catalog.
// This file is the catalog's host: it finds the enabled provider that holds
// the user-data:store grant, delivers encoded calls to the resource or task
// they name through the WASI runner under an extension-scoped pseudonym, and
// makes acknowledged imports durable.
const (
	UserDataPluginID = userdata.PluginID
	UserDataResource = userdata.Resource
)

// ActorSubject is the identity string Core pseudonymizes for every extension
// invocation. OIDC subjects are qualified by issuer so a reused `sub` from a
// different identity provider never maps to the same pseudonym; device
// subjects (only when OIDC is not configured) live in their own namespace.
func ActorSubject(oidc bool, issuer, subject string) string {
	if subject == "" {
		return ""
	}
	if oidc {
		return "oidc\x00" + issuer + "\x00" + subject
	}
	return "device\x00" + subject
}

// UserDataStorageMode is the administrator's saved choice, not runtime authority.
// Legacy installations retain the storage grant their administrator already approved.
func (item Installation) UserDataStorageMode() string {
	if item.Manifest.ID != UserDataPluginID {
		return ""
	}
	if item.UserDataStorage == "browser" || item.UserDataStorage == "server" {
		return item.UserDataStorage
	}
	if permissionsSubset([]Permission{PermissionUserData}, item.GrantedPermissions) {
		return "server"
	}
	return "browser"
}

// UserDataProvider returns the enabled first-party user-data installation.
// Without the user-data:store grant the plugin keeps every collection in the
// browser, so it is not a provider.
func (registry *Registry) UserDataProvider(ctx context.Context) (Installation, error) {
	if registry == nil {
		return Installation{}, userdata.ErrUnavailable
	}
	item, err := registry.userDataStore(ctx)
	if err != nil {
		return Installation{}, err
	}
	// After an owned-data restore no user data is served until every
	// account's clear generations have been advanced.
	if err := registry.settleRestoredClearGenerations(ctx, item, false); err != nil {
		return Installation{}, fmt.Errorf("%w: %v", userdata.ErrUnavailable, err)
	}
	return item, nil
}

// userDataStore is the enabled user-data installation holding the
// user-data:store grant, whether or not a restore is still settling.
func (registry *Registry) userDataStore(ctx context.Context) (Installation, error) {
	items, err := registry.List(ctx)
	if err != nil {
		return Installation{}, fmt.Errorf("%w: %v", userdata.ErrUnavailable, err)
	}
	for _, item := range items {
		if item.Manifest.ID == UserDataPluginID && item.State == StateEnabled && containsString(item.Manifest.Resources, UserDataResource) &&
			permissionsSubset([]Permission{PermissionUserData}, item.GrantedPermissions) {
			if registry.privacy != nil && (!registry.PrivateStorageReady() || !item.StorageReviewed) {
				return Installation{}, userdata.ErrUnavailable
			}
			return item, nil
		}
	}
	return Installation{}, userdata.ErrUnavailable
}

// UserDataHost is the registry as the userdata catalog's host.
func (registry *Registry) UserDataHost() userdata.Host { return userDataHost{registry: registry} }

// UserDataHandoffHost is the host for Core's legacy handoff only. A restore's
// pending advance does not gate it: the advance is held while the handoff has
// rows (SetUserDataSettlementHold), so the handoff imports against the
// generations as they were before the advance.
func (registry *Registry) UserDataHandoffHost() userdata.Host {
	return userDataHost{registry: registry, handoff: true}
}

type userDataHost struct {
	registry *Registry
	handoff  bool
}

// Activated includes browser-only activation without the storage grant.
func (host userDataHost) Activated(ctx context.Context) bool {
	if host.registry == nil {
		return false
	}
	items, err := host.registry.List(ctx)
	if err != nil {
		return false
	}
	for _, item := range items {
		if item.Manifest.ID == UserDataPluginID && item.State == StateEnabled {
			return true
		}
	}
	return false
}

func (host userDataHost) Provider(ctx context.Context) (userdata.Provider, error) {
	lookup := host.registry.UserDataProvider
	if host.handoff {
		lookup = host.registry.userDataStore
	}
	if host.registry == nil {
		return userdata.Provider{}, userdata.ErrUnavailable
	}
	item, err := lookup(ctx)
	if err != nil {
		return userdata.Provider{}, err
	}
	resources := make(map[string][]string, len(item.Manifest.ResourceContracts))
	for resource, contracts := range item.Manifest.ResourceContracts {
		resources[resource] = append([]string(nil), contracts...)
	}
	return userdata.Provider{ID: item.Manifest.ID, Resources: resources, Tasks: append([]string(nil), item.Manifest.Tasks...),
		Timeout: time.Duration(item.Manifest.Limits.TimeoutSeconds) * time.Second}, nil
}

// Invoke delivers one encoded call to the provider resource or task it names.
// The provider receives only its extension-scoped HMAC pseudonym of the
// subject (or of its own system actor for a task).
func (host userDataHost) Invoke(ctx context.Context, provider userdata.Provider, call userdata.Call) (userdata.Reply, error) {
	registry := host.registry
	if host.handoff {
		ctx = context.WithValue(ctx, restoreGateExempt{}, true)
	}
	actor, err := registry.extensionActor(provider.ID, call.Subject, call.Role)
	if err != nil {
		return userdata.Reply{}, err
	}
	credential, err := registry.runtimeCredential(ctx, provider.ID)
	if err != nil {
		return userdata.Reply{}, err
	}
	runner := NewRunner(registry)
	response, err := runner.Invoke(ctx, provider.ID, credential, PermissionUserData, Request{
		Version: ContractVersion, RequestID: call.RequestID, Kind: call.Kind, Name: call.Name,
		Method: call.Method, Actor: actor, Payload: call.Payload, userDataCall: &call,
	})
	return userdata.Reply{OK: response.OK, Error: response.Error, Payload: response.Payload}, err
}

// Persist runs after an import is acknowledged; a migration may discard
// Core's source rows after it. Flush the published namespace and identity key
// before granting it.
func (host userDataHost) Persist(ctx context.Context, provider userdata.Provider) error {
	registry := host.registry
	lock := registry.workspaceLock(provider.ID)
	if err := lockContext(ctx, lock); err != nil {
		return err
	}
	defer lock.Unlock()
	root := registry.extensionRoot(provider.ID)
	directories := []string{}
	err := filepath.WalkDir(filepath.Join(root, "data"), func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() {
			directories = append(directories, path)
			return nil
		}
		return syncUserDataPath(path)
	})
	if err != nil {
		return err
	}
	for index := len(directories) - 1; index >= 0; index-- {
		if err := syncUserDataPath(directories[index]); err != nil {
			return err
		}
	}
	for _, path := range []string{root, filepath.Dir(root), filepath.Join(registry.root, ".identity-key"), registry.root} {
		if err := syncUserDataPath(path); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func syncUserDataPath(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	syncErr := file.Sync()
	closeErr := file.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}

// Even a lookup can establish the actor's clear counters on first use.
// Check after restore recovery under the workspace lock. The plugin validates the contents.
func (registry *Registry) establishedActor(actor *Actor) bool {
	if actor == nil {
		return false
	}
	info, err := os.Lstat(filepath.Join(registry.extensionRoot(UserDataPluginID), "data", "clear-generations-established", actor.ID+".json"))
	return err == nil && info.Mode().IsRegular()
}

// Only these typed lookups are free of migrations once established.
// A GET alone is insufficient: some resources migrate legacy state on first use.
func (registry *Registry) readOnlyRail(call *userdata.Call, actor *Actor) bool {
	if call == nil || call.Kind != "resource" || call.Name != userdata.Resource || call.Method != http.MethodGet {
		return false
	}
	switch call.Operation {
	case userdata.OpListContinue, userdata.OpListFavorites, userdata.OpGetResume:
		return registry.establishedActor(actor)
	case userdata.OpListEntityFavorites, userdata.OpGetRecommendationFeedback, userdata.OpListWatched:
		// loadCollections writes a projection of legacy state on first use.
		// A missing document (including after erasure) needs the staged workspace.
		if !registry.establishedActor(actor) {
			return false
		}
		info, err := os.Lstat(filepath.Join(registry.extensionRoot(UserDataPluginID), "data", "collections", actor.ID+".json"))
		return err == nil && info.Mode().IsRegular()
	}
	return false
}

// The user-data provider normally admits one invocation. Queue contenders once
// rather than repeatedly validating credentials and racing on a retry timer.
type userDataWaiter struct {
	ready   chan struct{}
	maximum int
	read    bool
	resume  bool
}

func (runner *Runner) admitUserData(ctx context.Context, maximum int, call userdata.Call) error {
	runner.mu.Lock()
	if runner.active[UserDataPluginID] < maximum && len(runner.userDataQueue) == 0 {
		runner.active[UserDataPluginID]++
		runner.mu.Unlock()
		return nil
	}
	waiter := &userDataWaiter{
		ready: make(chan struct{}), maximum: maximum,
		read:   call.Kind == "resource" && call.Method == http.MethodGet,
		resume: call.Operation == userdata.OpListContinue,
	}
	runner.userDataQueue = append(runner.userDataQueue, waiter)
	runner.mu.Unlock()
	select {
	case <-waiter.ready:
		return nil
	case <-ctx.Done():
		runner.mu.Lock()
		defer runner.mu.Unlock()
		if i := slices.Index(runner.userDataQueue, waiter); i >= 0 {
			runner.userDataQueue = slices.Delete(runner.userDataQueue, i, i+1)
		} else {
			// Cancellation raced a grant. Return its reserved slot.
			runner.active[UserDataPluginID]--
		}
		runner.wakeUserData()
		return ctx.Err()
	}
}

// Called with runner.mu held. A resume read may pass queued reads, never a
// mutation. Always serve the oldest waiter after a promotion to prevent starvation.
func (runner *Runner) wakeUserData() {
	for len(runner.userDataQueue) > 0 {
		next := 0
		if !runner.continuePromoted {
			for i, waiter := range runner.userDataQueue {
				if !waiter.read {
					break
				}
				if waiter.resume {
					next = i
					break
				}
			}
		}
		waiter := runner.userDataQueue[next]
		if runner.active[UserDataPluginID] >= waiter.maximum {
			return
		}
		runner.continuePromoted = next != 0
		runner.userDataQueue = slices.Delete(runner.userDataQueue, next, next+1)
		runner.active[UserDataPluginID]++
		close(waiter.ready)
	}
	runner.continuePromoted = false
}
