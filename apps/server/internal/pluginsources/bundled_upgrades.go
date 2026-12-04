package pluginsources

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
)

// BundledUpgradeTimeout bounds one plugin's automatic upgrade, migrations
// included, so one slow plugin cannot hold startup.
const BundledUpgradeTimeout = 2 * time.Minute

// BundledUpgrader is the extension registry as the bundled upgrade uses it.
type BundledUpgrader interface {
	List(context.Context) ([]extensions.Installation, error)
	Upgrade(context.Context, extensions.Origin, extensions.Manifest, []byte, string) (extensions.Installation, error)
	StageUpdate(context.Context, extensions.Origin, extensions.Manifest, []byte, string) (extensions.Installation, error)
	ApplyUpdate(context.Context, extensions.Origin, extensions.Manifest, []byte, string, []extensions.Permission) (extensions.Installation, error)
	RecordUpdateFailure(context.Context, string, extensions.UpdateFailure) (extensions.Installation, error)
}

// BundledUpgradeOutcome is what the bundled upgrade did with one plugin.
type BundledUpgradeOutcome string

const (
	// BundledUpgraded: the newer version runs with the grants it had.
	BundledUpgraded BundledUpgradeOutcome = "upgraded"
	// BundledStagedForReview: the newer version asks for more than was
	// granted; it waits for review while the installed version keeps running.
	BundledStagedForReview BundledUpgradeOutcome = "staged_for_review"
	// BundledRestaged: the plugin was awaiting review, nothing was running,
	// and the newer package now awaits that review instead.
	BundledRestaged BundledUpgradeOutcome = "restaged"
	// BundledFailed: the newer version could not be applied; the installed
	// version keeps running and the failure is recorded on it.
	BundledFailed BundledUpgradeOutcome = "failed"
)

// BundledUpgradeResult is one plugin the bundled upgrade acted on.
type BundledUpgradeResult struct {
	ExtensionID string
	FromVersion string
	ToVersion   string
	Outcome     BundledUpgradeOutcome
}

// BundledUpgradeAudit records one result, for the audit log.
type BundledUpgradeAudit func(context.Context, BundledUpgradeResult)

// UpgradeBundled upgrades installed plugins to the newest compatible version
// the server ships in its bundle. A version that asks for
// nothing beyond what the installed one was granted replaces it and runs with
// the same grants and state; one that asks for more is staged for review
// beside the running version. Its packages are the server's own first-party
// bundle, so a newer generation of a contract the installed version declares
// is not asking for more. Plugins that are not installed, versions that
// are not newer, and every other source are left alone. A failure is recorded
// on the plugin, which keeps its installed version; it never stops the
// others, and UpgradeBundled returns an error only when the bundle or the
// installed plugins cannot be read at all.
func (catalog *Catalog) UpgradeBundled(ctx context.Context, upgrader BundledUpgrader,
	audit BundledUpgradeAudit) ([]BundledUpgradeResult, error) {
	if catalog == nil || upgrader == nil || !catalog.policy.AutoUpgradeBundled {
		return nil, nil
	}
	if _, ok := catalog.bundledSource(); !ok {
		return nil, nil
	}
	index, err := catalog.bundledIndex(ctx)
	if err != nil {
		return nil, err
	}
	installed, err := upgrader.List(ctx)
	if err != nil {
		return nil, installerError(err)
	}
	results := []BundledUpgradeResult{}
	for _, item := range installed {
		// The bundle updates only first-party installations.
		if !item.Origin.FirstParty() {
			continue
		}
		plugin, version, ok := catalog.newestBundled(index, item)
		if !ok {
			continue
		}
		result := catalog.upgradeOne(ctx, upgrader, item, plugin, version)
		results = append(results, result)
		slog.Info("bundled plugin upgrade", "extension_id", result.ExtensionID, "from", result.FromVersion,
			"to", result.ToVersion, "outcome", string(result.Outcome))
		if audit != nil {
			audit(ctx, result)
		}
	}
	return results, nil
}

// newestBundled is the newest compatible bundled version of an installed
// plugin that is newer than the installed one and not already staged.
func (catalog *Catalog) newestBundled(index Index, item extensions.Installation) (Plugin, Version, bool) {
	var best Version
	var owner Plugin
	found := false
	for _, plugin := range index.Plugins {
		if plugin.ID != item.Manifest.ID {
			// The ID migration at startup moves an installation under a
			// former ID first; one it could not move keeps its version.
			if slices.Contains(plugin.FormerIDs, item.Manifest.ID) {
				slog.Warn("bundled plugin upgrade waits for the plugin to move to its new ID",
					"extension_id", item.Manifest.ID, "new_id", plugin.ID)
			}
			continue
		}
		for _, candidate := range plugin.Versions {
			newer, ok := CompareVersions(candidate.Version, item.Manifest.Version)
			if !ok || newer <= 0 || !catalog.compatible(candidate) || candidate.Revoked {
				continue
			}
			if found {
				if better, ok := CompareVersions(candidate.Version, best.Version); !ok || better <= 0 {
					continue
				}
			}
			best, owner, found = candidate, plugin, true
		}
	}
	if !found {
		return Plugin{}, Version{}, false
	}
	// A failed or staged update of this version is not retried on every start.
	if item.PendingUpdate != nil && item.PendingUpdate.Manifest.Version == best.Version {
		return Plugin{}, Version{}, false
	}
	if item.UpdateFailure != nil && item.UpdateFailure.Version == best.Version {
		return Plugin{}, Version{}, false
	}
	return owner, best, true
}

func (catalog *Catalog) upgradeOne(ctx context.Context, upgrader BundledUpgrader, item extensions.Installation,
	plugin Plugin, version Version) BundledUpgradeResult {
	ctx, cancel := context.WithTimeout(ctx, BundledUpgradeTimeout)
	defer cancel()
	result := BundledUpgradeResult{ExtensionID: item.Manifest.ID, FromVersion: item.Manifest.Version,
		ToVersion: version.Version}
	fail := func(reason extensions.UpdateFailureCode, err error) BundledUpgradeResult {
		slog.Error("bundled plugin upgrade failed", "extension_id", item.Manifest.ID, "version", version.Version,
			"reason", string(reason), "error", err)
		if _, recordErr := upgrader.RecordUpdateFailure(ctx, item.Manifest.ID, extensions.UpdateFailure{
			Version: version.Version, Reason: reason}); recordErr != nil {
			slog.Error("record bundled plugin upgrade failure", "extension_id", item.Manifest.ID, "error", recordErr)
		}
		result.Outcome = BundledFailed
		return result
	}
	packageBytes, err := catalog.readBundle(ctx, version.URL, MaxPackageBytes)
	if err != nil {
		return fail(extensions.UpdateVerificationFailed, err)
	}
	checksum := sha256.Sum256(packageBytes)
	if hex.EncodeToString(checksum[:]) != version.SHA256 {
		return fail(extensions.UpdateVerificationFailed, ErrChecksum)
	}
	manifest, executable, digest, err := extensions.VerifyPackage(packageBytes)
	if err == nil {
		manifest = underEntryID(manifest, plugin)
	}
	if err != nil || manifest.ID != item.Manifest.ID || manifest.Version != version.Version {
		return fail(extensions.UpdateVerificationFailed, errors.Join(ErrPackageInvalid, err))
	}
	switch {
	case item.State == extensions.StateAwaitingReview:
		// Nothing runs yet: the newer package awaits the same review.
		if _, err := upgrader.Upgrade(ctx, extensions.BundledOrigin(), manifest, executable, digest); err != nil {
			return fail(extensions.UpdateStagingFailed, err)
		}
		result.Outcome = BundledRestaged
	case item.State != extensions.StateEnabled && item.State != extensions.StateDisabled:
		// A plugin in the middle of activation is left to its own recovery.
		return fail(extensions.UpdateStagingFailed, extensions.ErrConflict)
	case extensions.UpdateWithinGrantsFrom(manifest, item, extensions.UpdateFromBundle):
		if _, err := upgrader.ApplyUpdate(ctx, extensions.BundledOrigin(), manifest, executable, digest,
			manifest.Permissions); err != nil {
			if !errors.Is(err, extensions.ErrUpdateFailed) {
				// It stopped before replacing anything.
				return fail(extensions.UpdateStagingFailed, err)
			}
			// ApplyUpdate left the plugin disabled at the new version and
			// recorded why, for Retry update.
			slog.Error("bundled plugin upgrade failed", "extension_id", item.Manifest.ID,
				"version", version.Version, "error", err)
			result.Outcome = BundledFailed
			return result
		}
		result.Outcome = BundledUpgraded
	default:
		if _, err := upgrader.StageUpdate(ctx, extensions.BundledOrigin(), manifest, executable, digest); err != nil {
			return fail(extensions.UpdateStagingFailed, err)
		}
		result.Outcome = BundledStagedForReview
	}
	return result
}
