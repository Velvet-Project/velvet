package extensions

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strconv"
	"time"
)

// PendingUpdate is a newer version staged beside the running one, awaiting
// the administrator's review of what it asks for. The running
// version keeps its grants and state until the update is approved.
type PendingUpdate struct {
	Manifest Manifest  `json:"manifest"`
	Digest   string    `json:"digest"`
	Origin   Origin    `json:"origin"`
	StagedAt time.Time `json:"stagedAt"`
}

// UpdateFailure is an update that could not be applied. When it
// failed before the new version replaced the old one, Digest is not the
// installed one and the old version runs on. Once the replacement had begun,
// Digest is the installed one: the plugin is disabled at the new version until
// the update is retried. Old code is never put back on data the new version
// may have migrated.
type UpdateFailure struct {
	Version  string            `json:"version"`
	Digest   string            `json:"digest,omitempty"`
	Reason   UpdateFailureCode `json:"reason"`
	FailedAt time.Time         `json:"failedAt"`
}

// UpdateFailureCode says which step of an update failed. The full error stays
// in the server log.
type UpdateFailureCode string

const (
	// UpdateVerificationFailed: the package did not match its index checksum,
	// envelope digest or identity. Nothing was replaced.
	UpdateVerificationFailed UpdateFailureCode = "verification_failed"
	// UpdateStagingFailed: the package could not be staged. Nothing was
	// replaced.
	UpdateStagingFailed UpdateFailureCode = "staging_failed"
	// UpdateActivationFailed: the new version replaced the old one, then
	// activating it, a migration or completing it failed. The plugin is
	// disabled at the new version until the update is retried.
	UpdateActivationFailed UpdateFailureCode = "activation_failed"
	// UpdateInterrupted: the server stopped after the new version had begun
	// replacing the old one. The next start left the plugin disabled at the
	// new version until the update is retried.
	UpdateInterrupted UpdateFailureCode = "interrupted"
)

// UpdateInProgress is the durable marker of an update, or a retry of one,
// being applied. It says what was installed before, so the next
// start can tell an update that never replaced anything from one that did.
type UpdateInProgress struct {
	PreviousVersion string       `json:"previousVersion"`
	PreviousDigest  string       `json:"previousDigest"`
	ToVersion       string       `json:"toVersion"`
	ToDigest        string       `json:"toDigest"`
	Grants          []Permission `json:"grants"`
	// Target is the state the update leaves the plugin in once it finishes:
	// disabled when the administrator had disabled it, enabled otherwise.
	Target    State     `json:"target"`
	StartedAt time.Time `json:"startedAt"`
	// Owner identifies the update that holds the plugin's lifecycle. Only
	// calls made under its context may change the plugin until it ends.
	Owner string `json:"owner"`
}

// ErrUpdateInProgress is a lifecycle change refused because an update owns
// the plugin until it ends.
var ErrUpdateInProgress = errors.New("extension update in progress")

type updateOwnerKey struct{}

// updateOwned reports whether ctx may change item: nothing owns it, or ctx
// belongs to the update that does. Matching the update's digest is not
// ownership.
func updateOwned(ctx context.Context, item Installation) error {
	if item.UpdateInProgress == nil {
		return nil
	}
	if owner, _ := ctx.Value(updateOwnerKey{}).(string); owner != "" && owner == item.UpdateInProgress.Owner {
		return nil
	}
	return ErrUpdateInProgress
}

type expectedInstallationKey struct{}

// expectedInstallation is what an update was decided on.
type expectedInstallation struct {
	digest string
	state  State
	grants []Permission
}

// ExpectInstalled returns ctx for an update decided on item. Upgrade,
// StageUpdate and ApplyUpdate under it refuse with ErrConflict, before
// anything changes, once the installed digest, state or grants differ from
// item's, so a stale decision never downgrades or widens a plugin.
func ExpectInstalled(ctx context.Context, item Installation) context.Context {
	return context.WithValue(ctx, expectedInstallationKey{}, expectedInstallation{digest: item.Digest,
		state: item.State, grants: normalizedPermissions(item.GrantedPermissions)})
}

// installedAsExpected checks item, read under registry.mu, against the
// installation ctx's update was decided on, if any.
func installedAsExpected(ctx context.Context, item Installation) error {
	expected, ok := ctx.Value(expectedInstallationKey{}).(expectedInstallation)
	if !ok {
		return nil
	}
	if item.Digest != expected.digest || item.State != expected.state ||
		!slices.Equal(normalizedPermissions(item.GrantedPermissions), expected.grants) {
		return ErrConflict
	}
	return nil
}

// UpdateCleanupTimeout bounds recording a failed update, apart from the
// deadline of the update that failed.
const UpdateCleanupTimeout = 30 * time.Second

// updateStep names a durable step of applying an update.
type updateStep string

const (
	updateStepMarked    updateStep = "marked"
	updateStepReplaced  updateStep = "replaced"
	updateStepActivated updateStep = "activated"
	updateStepMigrated  updateStep = "migrated"
	updateStepFinished  updateStep = "finished"
)

// updateStepHook, when a test sets it, runs after each durable step of an
// update; an error fails the update there.
var updateStepHook func(id string, step updateStep) error

func reachedUpdateStep(id string, step updateStep) error {
	if updateStepHook == nil {
		return nil
	}
	return updateStepHook(id, step)
}

// ErrUpdateFailed is an update that failed after the new version began
// replacing the old one; the plugin is left disabled at the new version.
var ErrUpdateFailed = errors.New("extension update failed")

// UpdateWithinGrants reports whether next asks for nothing current has not
// already been granted or declared. Its permissions are within
// the current grants, and it widens none of the other authority-bearing
// declarations an administrator reviews: event subscriptions, tasks, routes,
// resources and their contracts, identity URLs, outbound HTTP hosts, methods,
// credentials and budgets, provider endpoint hosts, host brokers, database
// requirements, sensitive data and resource limits. Any widening goes to
// review.
func UpdateWithinGrants(next Manifest, current Installation) bool {
	return len(UpdateAuthorityWidening(next, current)) == 0
}

// UpdateOrigin is where an update's package comes from, which decides how
// strictly its resource contracts are compared.
type UpdateOrigin int

const (
	// UpdateFromSource is a package from a plugin source, third-party or
	// remote: every contract it did not declare is a widening.
	UpdateFromSource UpdateOrigin = iota
	// UpdateFromFirstParty is a first-party package: bundled, or signed by the
	// official source. A newer generation of a contract it already declares is
	// not a widening (newerContractGeneration).
	UpdateFromFirstParty
)

// UpdateWithinGrantsFrom is UpdateWithinGrants for an update from origin.
func UpdateWithinGrantsFrom(next Manifest, current Installation, origin UpdateOrigin) bool {
	return len(UpdateAuthorityWideningFrom(next, current, origin)) == 0
}

// UpdateAuthorityWidening names each declaration next widens beyond
// current: a permission it was not granted, a subscription, task, route,
// resource or contract it did not declare, wider outbound HTTP, brokers,
// database requirements or sensitive data, or a higher limit or budget. Every
// numeric limit Core enforces is a ceiling, so a higher one is wider.
func UpdateAuthorityWidening(next Manifest, current Installation) []string {
	return UpdateAuthorityWideningFrom(next, current, UpdateFromSource)
}

// UpdateAuthorityWideningFrom is UpdateAuthorityWidening for an update from
// origin: a first-party update's newer generation of a contract it
// already declares is not listed; anything else is, as for any source.
func UpdateAuthorityWideningFrom(next Manifest, current Installation, origin UpdateOrigin) []string {
	previous := current.Manifest
	widened := []string{}
	check := func(name string, ok bool) {
		if !ok {
			widened = append(widened, name)
		}
	}
	check("permissions", permissionsSubset(next.Permissions, current.GrantedPermissions))
	check("privateStorage", reflect.DeepEqual(previous.PrivateStorage, next.PrivateStorage))
	check("events", subsetOf(next.Events, previous.Events))
	check("tasks", subsetOf(next.Tasks, previous.Tasks))
	check("routes", subsetOf(next.Routes, previous.Routes))
	check("resources", subsetOf(next.Resources, previous.Resources))
	check("resourceContracts", contractsWithin(next.ResourceContracts, previous.ResourceContracts,
		origin == UpdateFromFirstParty))
	check("identityUrls", subsetOf(next.IdentityURLs, previous.IdentityURLs))
	check("sensitiveData", !next.SensitiveData || previous.SensitiveData)
	check("requiredBrokers", subsetOf(next.RequiredBrokers, previous.RequiredBrokers))
	check("databaseRequirements", subsetOf(next.DatabaseRequirements, previous.DatabaseRequirements))
	check("limits.timeoutSeconds", next.Limits.TimeoutSeconds <= previous.Limits.TimeoutSeconds)
	check("limits.maxConcurrentTasks", next.Limits.MaxConcurrentTasks <= previous.Limits.MaxConcurrentTasks)
	check("limits.maxEventRetries", next.Limits.MaxEventRetries <= previous.Limits.MaxEventRetries)
	check("limits.maxStorageBytes", next.Limits.MaxStorageBytes <= previous.Limits.MaxStorageBytes)
	check("limits.maxResponseBytes", next.Limits.MaxResponseBytes <= previous.Limits.MaxResponseBytes)
	if next.HTTPBroker != nil {
		if previous.HTTPBroker == nil {
			check("httpBroker", false)
		} else {
			broker, was := next.HTTPBroker, previous.HTTPBroker
			check("httpBroker.allowedHosts", subsetOf(broker.AllowedHosts, was.AllowedHosts))
			check("httpBroker.allowedMethods", subsetOf(broker.AllowedMethods, was.AllowedMethods))
			check("httpBroker.credentialHandles", subsetOf(broker.CredentialHandles, was.CredentialHandles))
			check("httpBroker.providerEndpointHosts", !broker.ProviderEndpointHosts || was.ProviderEndpointHosts)
			check("httpBroker.administratorBaseUrl", !broker.AdministratorBaseURL || was.AdministratorBaseURL)
			check("httpBroker.administratorBaseUrlLocalNetwork",
				!broker.AdministratorBaseURLLocalNetwork || was.AdministratorBaseURLLocalNetwork)
			check("httpBroker.maxRequests", broker.MaxRequests <= was.MaxRequests)
			check("httpBroker.maxRequestBytes", broker.MaxRequestBytes <= was.MaxRequestBytes)
			check("httpBroker.maxResponseBytes", broker.MaxResponseBytes <= was.MaxResponseBytes)
			check("httpBroker.timeoutSeconds", broker.TimeoutSeconds <= was.TimeoutSeconds)
			check("httpBroker.maxRedirects", broker.MaxRedirects <= was.MaxRedirects)
		}
	}
	return widened
}

// contractsWithin reports whether every resource contract next declares was
// declared, for the same resource, by previous. With generations, a contract
// that is a newer generation of a family previous declares for the resource
// counts as declared too (newerContractGeneration).
func contractsWithin(next, previous map[string][]string, generations bool) bool {
	for resource, contracts := range next {
		for _, contract := range contracts {
			if subsetOf([]string{contract}, previous[resource]) {
				continue
			}
			if !generations || !newerContractGeneration(contract, previous[resource]) {
				return false
			}
		}
	}
	return true
}

// newerContractGeneration reports whether contract is a newer generation of a
// contract family already declared for its resource: it is named
// "<family>.v<N>", declared lists that family's earlier generations, and N is
// higher than every one of them, as home-rails.v8 follows home-rails.v1 to v7.
// Each generation is a new version of the same capability over the same
// resource, which the administrator already granted. A resource with no
// contracts declared, a new family, or a generation that is not the highest
// is not one.
func newerContractGeneration(contract string, declared []string) bool {
	family, generation, ok := contractGeneration(contract)
	if !ok {
		return false
	}
	highest := 0
	for _, existing := range declared {
		if existingFamily, existingGeneration, ok := contractGeneration(existing); ok && existingFamily == family {
			highest = max(highest, existingGeneration)
		}
	}
	return highest > 0 && generation > highest
}

// contractGeneration splits a contract name "<family>.v<N>" into its family
// and generation, by the pattern manifests are validated with
// (resourceContractPattern), where the family is the resource's name.
func contractGeneration(contract string) (string, int, bool) {
	match := resourceContractPattern.FindStringSubmatch(contract)
	if match == nil {
		return "", 0, false
	}
	generation, err := strconv.Atoi(match[2])
	if err != nil {
		return "", 0, false
	}
	return match[1], generation, true
}

func subsetOf[T comparable](values, allowed []T) bool {
	set := make(map[T]struct{}, len(allowed))
	for _, value := range allowed {
		set[value] = struct{}{}
	}
	for _, value := range values {
		if _, ok := set[value]; !ok {
			return false
		}
	}
	return true
}

// StageUpdate stages a verified newer version beside the running one for
// review. The running version keeps its state, grants and runtime. Staging
// the same package again changes nothing. The package must come from the
// installation's origin class.
func (registry *Registry) StageUpdate(ctx context.Context, origin Origin, manifest Manifest, executable []byte, digest string) (Installation, error) {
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
	item := items[index]
	if err := registry.checkOrigin(manifest.ID, origin); err != nil {
		return Installation{}, err
	}
	if !item.Origin.SameClass(origin) {
		return Installation{}, ErrOriginMismatch
	}
	if err := updateOwned(ctx, item); err != nil {
		return Installation{}, err
	}
	if err := installedAsExpected(ctx, item); err != nil {
		return Installation{}, err
	}
	if item.Digest == digest || item.Manifest.Version == manifest.Version {
		return Installation{}, ErrConflict
	}
	if item.PendingUpdate != nil && item.PendingUpdate.Digest == digest {
		return item, nil
	}
	if err := registry.writePackage(manifest, executable, digest); err != nil {
		return Installation{}, err
	}
	item.PendingUpdate = &PendingUpdate{Manifest: manifest, Digest: digest, Origin: origin, StagedAt: time.Now().UTC()}
	item.UpdatedAt = item.PendingUpdate.StagedAt
	items[index] = item
	if err := registry.save(items); err != nil {
		return Installation{}, err
	}
	return item, nil
}

// RecordUpdateFailure records why an update of id could not be applied before
// it replaced anything. The installation itself is left as it is, and so is a
// failure already recorded at the installed version: that one keeps the
// plugin disabled until Retry update, and a later failure never hides it.
func (registry *Registry) RecordUpdateFailure(ctx context.Context, id string, failure UpdateFailure) (Installation, error) {
	if err := ctx.Err(); err != nil {
		return Installation{}, err
	}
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
	if failedAtInstalledVersion(items[index]) {
		return items[index], nil
	}
	if failure.FailedAt.IsZero() {
		failure.FailedAt = time.Now().UTC()
	}
	items[index].UpdateFailure = &failure
	if err := registry.save(items); err != nil {
		return Installation{}, err
	}
	return items[index], nil
}

// ApplyUpdate replaces the running version of manifest.ID with the verified
// package and activates it with grants, running its migrations.
// There is no automatic rollback. A durable marker is written first:
//
//   - a failure before the new version replaced the old one changes nothing;
//     the old version keeps running and the error is returned as it is;
//   - once the replacement began, any failure leaves the plugin disabled at
//     the new version with the failure recorded, and returns ErrUpdateFailed.
//     Retrying the update (Approve on the installed digest) finishes it.
//
// The failure is recorded under its own bounded context, so the deadline that
// failed the update does not also stop recording it. An update of a disabled
// plugin leaves it disabled.
func (registry *Registry) ApplyUpdate(ctx context.Context, origin Origin, manifest Manifest, executable []byte, digest string,
	grants []Permission) (Installation, error) {
	if err := ValidateManifest(manifest); err != nil || !validDigest(digest) {
		return Installation{}, ErrInvalid
	}
	// A client plugin update writes no marker unless it is an official signed release.
	if err := clientOriginAllowed(manifest, origin); err != nil {
		return Installation{}, err
	}
	// Refused before the marker, so a cross-origin update replaces nothing.
	if err := registry.checkUpdateOrigin(ctx, manifest.ID, origin); err != nil {
		return Installation{}, err
	}
	// A client plugin update that could not be enabled is refused before the marker too.
	if err := registry.checkClientUpdate(ctx, manifest, executable); err != nil {
		return Installation{}, err
	}
	ctx, marker, err := registry.beginUpdate(ctx, manifest.ID, func(item Installation) (*UpdateInProgress, error) {
		if item.State != StateEnabled && item.State != StateDisabled {
			return nil, ErrConflict
		}
		// An automatic update must never replace an otherwise working
		// installation before discovering it needs the hosting warning.
		if item.Manifest.ID == UserDataPluginID && registry.privacy != nil && permissionsSubset([]Permission{PermissionUserData}, grants) && (!registry.PrivateStorageReady() || !item.StorageReviewed && ctx.Value(storageReview{}) != true) {
			return nil, ErrInvalid
		}
		if err := installedAsExpected(ctx, item); err != nil {
			return nil, err
		}
		return &UpdateInProgress{PreviousVersion: item.Manifest.Version, PreviousDigest: item.Digest,
			ToVersion: manifest.Version, ToDigest: digest, Grants: normalizedPermissions(grants),
			Target: retryTarget(item), StartedAt: time.Now().UTC()}, nil
	})
	if err != nil {
		return Installation{}, err
	}
	stepErr := reachedUpdateStep(manifest.ID, updateStepMarked)
	if stepErr == nil {
		// Upgrade checks everything before it writes the registry, so a
		// failure here has replaced nothing.
		_, stepErr = registry.Upgrade(ctx, origin, manifest, executable, digest)
		if stepErr == nil {
			stepErr = reachedUpdateStep(manifest.ID, updateStepReplaced)
		}
	}
	if stepErr == nil {
		return registry.finishUpdate(ctx, manifest.ID, *marker)
	}
	cleanup, cancel := updateCleanupContext(ctx)
	defer cancel()
	failed, err := registry.failUpdate(cleanup, manifest.ID, UpdateActivationFailed)
	if err != nil {
		slog.Error("record failed extension update", "extension_id", manifest.ID, "error", err)
		return Installation{}, errors.Join(stepErr, err)
	}
	if failed.Digest == marker.PreviousDigest {
		return Installation{}, stepErr
	}
	return Installation{}, fmt.Errorf("%w: %w", ErrUpdateFailed, stepErr)
}

// checkUpdateOrigin refuses an update of id from origin when origin may not
// replace the installed package.
func (registry *Registry) checkUpdateOrigin(ctx context.Context, id string, origin Origin) error {
	items, err := registry.List(ctx)
	if err != nil {
		return err
	}
	index := findInstallation(items, id)
	if index < 0 {
		return ErrNotFound
	}
	registry.mu.Lock()
	err = registry.checkOrigin(id, origin)
	registry.mu.Unlock()
	if err != nil {
		return err
	}
	if !items[index].Origin.SameClass(origin) {
		return ErrOriginMismatch
	}
	return nil
}

// RetryUpdate finishes an update that failed after its new version replaced
// the old one. It runs under the same durable marker as the
// update, keeps the installed digest and the migrations already recorded, and
// runs only the migrations that remain. A retry that fails, or that the server
// stops in the middle of, leaves the plugin disabled at the new version with
// the failure recorded, ready to be retried again.
func (registry *Registry) RetryUpdate(ctx context.Context, id, digest string, grants []Permission) (Installation, error) {
	ctx, marker, err := registry.beginUpdate(ctx, id, func(item Installation) (*UpdateInProgress, error) {
		if !failedAtInstalledVersion(item) || item.Digest != digest {
			return nil, ErrConflict
		}
		return &UpdateInProgress{PreviousVersion: item.Manifest.Version, PreviousDigest: item.Digest,
			ToVersion: item.Manifest.Version, ToDigest: item.Digest, Grants: normalizedPermissions(grants),
			Target: retryTarget(item), StartedAt: time.Now().UTC()}, nil
	})
	if err != nil {
		return Installation{}, err
	}
	if err := reachedUpdateStep(id, updateStepMarked); err != nil {
		return Installation{}, registry.recordUpdateFailure(ctx, id, err)
	}
	return registry.finishUpdate(ctx, id, *marker)
}

// failedAtInstalledVersion reports whether item is an update that failed
// after its new version replaced the old one.
func failedAtInstalledVersion(item Installation) bool {
	return item.UpdateFailure != nil && item.UpdateFailure.Digest != "" && item.UpdateFailure.Digest == item.Digest
}

// retryTarget is the state an update of item should leave it in: the state the
// update that failed was to leave it in, or else its current state.
func retryTarget(item Installation) State {
	if failedAtInstalledVersion(item) && item.UpdateTarget != "" {
		return item.UpdateTarget
	}
	if item.State == StateDisabled {
		return StateDisabled
	}
	return StateEnabled
}

// finishUpdate activates the installed new version with the marker's grants,
// runs its pending migrations, and leaves it in the marker's target state.
// Any failure is recorded by failUpdate.
func (registry *Registry) finishUpdate(ctx context.Context, id string, marker UpdateInProgress) (Installation, error) {
	run := func() (Installation, error) {
		if _, _, err := registry.Activate(ctx, id, marker.ToDigest, marker.Grants); err != nil {
			return Installation{}, err
		}
		if err := reachedUpdateStep(id, updateStepActivated); err != nil {
			return Installation{}, err
		}
		if _, err := registry.RunPendingMigrations(ctx, id); err != nil {
			return Installation{}, err
		}
		if err := reachedUpdateStep(id, updateStepMigrated); err != nil {
			return Installation{}, err
		}
		if marker.Target == StateDisabled {
			return registry.Disable(ctx, id)
		}
		return registry.CompleteActivation(ctx, id)
	}
	if _, err := run(); err != nil {
		return Installation{}, registry.recordUpdateFailure(ctx, id, err)
	}
	if err := reachedUpdateStep(id, updateStepFinished); err != nil {
		return Installation{}, registry.recordUpdateFailure(ctx, id, err)
	}
	cleanup, cancel := updateCleanupContext(ctx)
	defer cancel()
	return registry.endUpdate(cleanup, id)
}

// recordUpdateFailure leaves id disabled at its installed version with cause
// recorded, under a bounded context apart from ctx, and returns the error the
// update fails with.
func (registry *Registry) recordUpdateFailure(ctx context.Context, id string, cause error) error {
	cleanup, cancel := updateCleanupContext(ctx)
	defer cancel()
	slog.Error("extension update failed; leaving it disabled at the new version", "extension_id", id, "error", cause)
	if _, err := registry.failUpdate(cleanup, id, UpdateActivationFailed); err != nil {
		slog.Error("record failed extension update", "extension_id", id, "error", err)
		return errors.Join(ErrUpdateFailed, cause, err)
	}
	return fmt.Errorf("%w: %w", ErrUpdateFailed, cause)
}

// updateCleanupContext is a bounded context for recording an update that
// keeps the caller's values but not its cancellation or deadline.
func updateCleanupContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), UpdateCleanupTimeout)
}

// RecoverInterruptedUpdates resolves every update, or retry, the server
// stopped in the middle of. It runs at start, before any plugin
// does, and never rolls back:
//
//   - an update that had not replaced the old version yet (the installed
//     digest is still the one before it) only has its marker cleared;
//   - one that had finished only has its marker cleared;
//   - any other is left disabled at the new version, failed as interrupted,
//     for the update to be retried.
//
// Resolving the same marker again changes nothing more, and one plugin never
// stops the others. First, for every plugin, a data publication the server
// stopped in the middle of is recovered (recoverWorkspace), so the previous
// data is back in place whatever happens next.
func (registry *Registry) RecoverInterruptedUpdates(ctx context.Context) []string {
	items, err := registry.List(ctx)
	if err != nil {
		slog.Error("list extensions for interrupted updates", "error", err)
		return nil
	}
	for _, item := range items {
		if err := registry.recoverPublication(ctx, item.Manifest.ID); err != nil {
			slog.Error("recover interrupted extension data publication", "extension_id", item.Manifest.ID,
				"error", err)
		}
	}
	recovered := []string{}
	for _, item := range items {
		marker := item.UpdateInProgress
		if marker == nil {
			continue
		}
		recovered = append(recovered, item.Manifest.ID)
		cleanup, cancel := updateCleanupContext(ctx)
		finished := item.Digest == marker.ToDigest && item.CredentialDigest != "" && !hasPendingMigrations(item) &&
			item.State == marker.Target
		if finished {
			_, err = registry.endUpdate(cleanup, item.Manifest.ID)
		} else {
			_, err = registry.failUpdate(cleanup, item.Manifest.ID, UpdateInterrupted)
		}
		if err != nil {
			slog.Error("recover interrupted extension update", "extension_id", item.Manifest.ID, "error", err)
		}
		cancel()
	}
	return recovered
}

// recoverPublication recovers id's interrupted data publication under its
// workspace lock.
func (registry *Registry) recoverPublication(ctx context.Context, id string) error {
	cleanup, cancel := updateCleanupContext(ctx)
	defer cancel()
	workspaceLock := registry.workspaceLock(id)
	if err := lockContext(cleanup, workspaceLock); err != nil {
		return err
	}
	defer workspaceLock.Unlock()
	return registry.recoverWorkspace(id)
}

// beginUpdate writes id's update marker, the one plan returns for the
// installation as it is, unless an update of it is already in progress. The
// context it returns owns the plugin's lifecycle until the update ends.
func (registry *Registry) beginUpdate(ctx context.Context, id string,
	plan func(Installation) (*UpdateInProgress, error)) (context.Context, *UpdateInProgress, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	owner := make([]byte, 16)
	if _, err := rand.Read(owner); err != nil {
		return nil, nil, fmt.Errorf("create extension update owner: %w", err)
	}
	workspaceLock := registry.workspaceLock(id)
	if err := lockContext(ctx, workspaceLock); err != nil {
		return nil, nil, err
	}
	defer workspaceLock.Unlock()
	registry.mu.Lock()
	defer registry.mu.Unlock()
	items, err := registry.load()
	if err != nil {
		return nil, nil, err
	}
	index := findInstallation(items, id)
	if index < 0 {
		return nil, nil, ErrNotFound
	}
	if items[index].UpdateInProgress != nil {
		return nil, nil, ErrUpdateInProgress
	}
	marker, err := plan(items[index])
	if err != nil {
		return nil, nil, err
	}
	marker.Owner = hex.EncodeToString(owner)
	items[index].UpdateInProgress = marker
	if err := registry.save(items); err != nil {
		return nil, nil, err
	}
	return context.WithValue(ctx, updateOwnerKey{}, marker.Owner), marker, nil
}

// failUpdate resolves id's update marker after a failure, in one registry
// write. When the installed digest is still the one before the update,
// nothing was replaced and only the marker is cleared. Otherwise the plugin
// is left disabled at the installed version, whatever step it reached, with
// the update's grants kept for the retry and reason recorded.
func (registry *Registry) failUpdate(ctx context.Context, id string, reason UpdateFailureCode) (Installation, error) {
	return registry.resolveUpdateMarker(ctx, id, func(item *Installation, marker UpdateInProgress) {
		if item.Digest == marker.PreviousDigest && marker.PreviousDigest != marker.ToDigest {
			return
		}
		item.State = StateDisabled
		if item.CredentialDigest == "" {
			item.GrantedPermissions = normalizedPermissions(marker.Grants)
		}
		item.UpdateFailure = &UpdateFailure{Version: item.Manifest.Version, Digest: item.Digest, Reason: reason,
			FailedAt: time.Now().UTC()}
		item.UpdateTarget = marker.Target
	})
}

// endUpdate clears id's update marker and the failure it finished.
func (registry *Registry) endUpdate(ctx context.Context, id string) (Installation, error) {
	return registry.resolveUpdateMarker(ctx, id, func(item *Installation, _ UpdateInProgress) {
		item.UpdateFailure, item.UpdateTarget = nil, ""
	})
}

// resolveUpdateMarker applies resolve to id under its workspace lock and
// clears the marker in the same write. Without a marker it changes nothing.
func (registry *Registry) resolveUpdateMarker(ctx context.Context, id string,
	resolve func(*Installation, UpdateInProgress)) (Installation, error) {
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
	item := items[index]
	if item.UpdateInProgress == nil {
		return item, nil
	}
	resolve(&item, *item.UpdateInProgress)
	item.UpdateInProgress, item.UpdatedAt = nil, time.Now().UTC()
	items[index] = item
	if err := registry.save(items); err != nil {
		return Installation{}, err
	}
	return item, nil
}

// stagedUpdate is the pending update of id whose digest is digest, if any.
func (registry *Registry) stagedUpdate(ctx context.Context, id, digest string) (*PendingUpdate, bool) {
	items, err := registry.List(ctx)
	if err != nil {
		return nil, false
	}
	index := findInstallation(items, id)
	if index < 0 || items[index].PendingUpdate == nil || items[index].PendingUpdate.Digest != digest ||
		items[index].Digest == digest {
		return nil, false
	}
	return items[index].PendingUpdate, true
}

// failedUpdate reports whether digest is the installed version of id that an
// update failed at, for Approve to retry it.
func (registry *Registry) failedUpdate(ctx context.Context, id, digest string) bool {
	items, err := registry.List(ctx)
	if err != nil {
		return false
	}
	index := findInstallation(items, id)
	return index >= 0 && items[index].Digest == digest && failedAtInstalledVersion(items[index])
}
