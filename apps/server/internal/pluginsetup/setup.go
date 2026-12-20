// Package pluginsetup owns the one-time, administrator-confirmed plugin step
// of first-run setup. It offers plugins once per installation, installs and
// enables exactly the plugins the administrator confirmed through the plugin
// catalog and registry, and records that the step was completed or skipped.
package pluginsetup

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/pluginsources"
)

// SettingKey is the installation-wide server setting holding the step state.
const SettingKey = "first_run.plugins"

// MaxSelections bounds one confirmation, and maxConsentedPermissions one
// selection's consent, matching the source index bound.
const (
	MaxSelections           = 16
	maxConsentedPermissions = 8
)

type State string

const (
	StatePending   State = "pending"
	StateCompleted State = "completed"
	StateSkipped   State = "skipped"
)

// Status reports the step. Offer is true while the step should be shown: it
// is still pending and no plugin is installed.
type Status struct {
	State State `json:"state"`
	Offer bool  `json:"offer"`
}

// Selection is one plugin the administrator confirmed, with the consent they
// were shown: the permissions they agreed to grant and whether they agreed
// to sensitive-data handling.
type Selection struct {
	SourceID           string
	ExtensionID        string
	Version            string
	Permissions        []extensions.Permission
	SensitiveData      bool
	AcknowledgeStorage bool
}

type Outcome string

const (
	// OutcomeEnabled: installed, granted the consented permissions, enabled.
	OutcomeEnabled Outcome = "enabled"
	// OutcomeReviewRequired: installed, but the package asks for more than the
	// administrator consented to, so it waits for review in plugin admin.
	OutcomeReviewRequired Outcome = "review_required"
	// OutcomeAlreadyInstalled: the plugin was installed before this step.
	OutcomeAlreadyInstalled Outcome = "already_installed"
	// OutcomeFailed: the plugin could not be installed or enabled; Err says why.
	OutcomeFailed Outcome = "failed"
)

// Result is what happened to one selection.
type Result struct {
	ExtensionID  string
	Version      string
	Outcome      Outcome
	Installation *extensions.Installation
	Err          error
}

var (
	// ErrFinished reports a confirmation after the step was completed or skipped.
	ErrFinished = errors.New("first-run plugin setup is already finished")
	// ErrInvalidSelection reports an empty, oversized, or duplicate selection.
	ErrInvalidSelection = errors.New("invalid first-run plugin selection")
	// ErrEnable wraps a registry failure enabling a staged plugin, which keeps
	// its own extension error alongside. Other result errors come from the
	// plugin catalog.
	ErrEnable = errors.New("staged plugin could not be enabled")
)

// Settings persists installation-wide settings.
type Settings interface {
	ServerSetting(ctx context.Context, key string) (string, bool, error)
	ClaimServerSetting(ctx context.Context, key, value string) (bool, error)
}

// Catalog stages a plugin version from a source for review.
type Catalog interface {
	Install(context.Context, pluginsources.InstallRequest) (extensions.Installation, error)
}

// Plugins lists installed plugins and approves staged ones.
type Plugins interface {
	List(context.Context) ([]extensions.Installation, error)
	Approve(ctx context.Context, id, digest string, grants []extensions.Permission) (extensions.Installation, error)
}

type Config struct {
	Settings Settings
	Catalog  Catalog
	Plugins  Plugins
}

// Setup is the first-run plugin step.
type Setup struct {
	settings Settings
	catalog  Catalog
	plugins  Plugins
	mu       sync.Mutex
}

func New(config Config) *Setup {
	return &Setup{settings: config.Settings, catalog: config.Catalog, plugins: config.Plugins}
}

func (setup *Setup) Status(ctx context.Context) (Status, error) {
	value, found, err := setup.settings.ServerSetting(ctx, SettingKey)
	if err != nil {
		return Status{}, err
	}
	if found {
		state := State(value)
		if state != StateSkipped {
			state = StateCompleted
		}
		return Status{State: state}, nil
	}
	installed, err := setup.plugins.List(ctx)
	if err != nil {
		return Status{}, err
	}
	return Status{State: StatePending, Offer: len(installed) == 0}, nil
}

// Skip records that the administrator chose not to install plugins now. It is
// idempotent: a finished step keeps its recorded state.
func (setup *Setup) Skip(ctx context.Context) (Status, error) {
	setup.mu.Lock()
	defer setup.mu.Unlock()
	if _, err := setup.settings.ClaimServerSetting(ctx, SettingKey, string(StateSkipped)); err != nil {
		return Status{}, err
	}
	return setup.Status(ctx)
}

// Confirm records the step as completed, then installs and enables exactly
// the selected plugins, one result per selection in order. A plugin whose
// package asks for permissions or sensitive-data handling beyond the
// selection's consent stays staged for review. The step is recorded before
// installing so it can never run twice; failed plugins remain installable
// from plugin administration.
func (setup *Setup) Confirm(ctx context.Context, selections []Selection) ([]Result, error) {
	if len(selections) > MaxSelections {
		return nil, ErrInvalidSelection
	}
	seen := map[string]bool{}
	for _, selection := range selections {
		if selection.SourceID == "" || selection.ExtensionID == "" || selection.Version == "" ||
			len(selection.Permissions) > maxConsentedPermissions || seen[selection.ExtensionID] {
			return nil, ErrInvalidSelection
		}
		seen[selection.ExtensionID] = true
	}
	setup.mu.Lock()
	defer setup.mu.Unlock()
	claimed, err := setup.settings.ClaimServerSetting(ctx, SettingKey, string(StateCompleted))
	if err != nil {
		return nil, err
	}
	if !claimed {
		return nil, ErrFinished
	}
	installed, err := setup.plugins.List(ctx)
	if err != nil {
		return nil, err
	}
	present := map[string]bool{}
	for _, item := range installed {
		present[item.Manifest.ID] = true
	}
	results := make([]Result, 0, len(selections))
	for _, selection := range selections {
		result := Result{ExtensionID: selection.ExtensionID, Version: selection.Version}
		if present[selection.ExtensionID] {
			result.Outcome = OutcomeAlreadyInstalled
			results = append(results, result)
			continue
		}
		result.Outcome, result.Installation, result.Err = setup.install(ctx, selection)
		results = append(results, result)
	}
	return results, nil
}

func (setup *Setup) install(ctx context.Context, selection Selection) (Outcome, *extensions.Installation, error) {
	staged, err := setup.catalog.Install(ctx, pluginsources.InstallRequest{SourceID: selection.SourceID,
		ExtensionID: selection.ExtensionID, Version: selection.Version})
	if err != nil {
		return OutcomeFailed, nil, err
	}
	if !consented(staged.Manifest, selection) {
		return OutcomeReviewRequired, &staged, nil
	}
	grants := slices.Clone(staged.Manifest.Permissions)
	if staged.Manifest.ID == extensions.UserDataPluginID && !slices.Contains(selection.Permissions, extensions.PermissionUserData) {
		grants = slices.DeleteFunc(grants, func(permission extensions.Permission) bool { return permission == extensions.PermissionUserData })
	}
	if selection.AcknowledgeStorage {
		ctx = extensions.WithStorageReview(ctx)
	}
	enabled, err := setup.plugins.Approve(ctx, staged.Manifest.ID, staged.Digest, grants)
	if err != nil {
		return OutcomeFailed, nil, fmt.Errorf("%w: %w", ErrEnable, err)
	}
	return OutcomeEnabled, &enabled, nil
}

// consented requires the manifest permissions and sensitive-data consent.
// The first-party user-data storage grant is optional: omitting it keeps data
// in the browser, even while the plugin is enabled.
func consented(manifest extensions.Manifest, selection Selection) bool {
	if manifest.SensitiveData && !selection.SensitiveData {
		return false
	}
	agreed := map[extensions.Permission]bool{}
	for _, permission := range selection.Permissions {
		agreed[permission] = true
	}
	for _, permission := range manifest.Permissions {
		if manifest.ID == extensions.UserDataPluginID && permission == extensions.PermissionUserData {
			continue
		}
		if !agreed[permission] {
			return false
		}
	}
	return true
}
