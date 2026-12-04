package pluginsources

import (
	"context"
	"errors"
	"log/slog"
	"slices"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
)

// UpdateOutcome is what a first-party update did with one plugin.
type UpdateOutcome string

const (
	// BundledUpgraded: the newer version runs with the grants it had.
	BundledUpgraded UpdateOutcome = "upgraded"
	// BundledStagedForReview: the newer version asks for more than was
	// granted; it waits for review while the installed version keeps running.
	BundledStagedForReview UpdateOutcome = "staged_for_review"
	// BundledRestaged: the plugin was awaiting review, nothing was running,
	// and the newer package now awaits that review instead.
	BundledRestaged UpdateOutcome = "restaged"
	// BundledFailed: the newer version could not be applied; the installed
	// version keeps running and the failure is recorded on it.
	BundledFailed UpdateOutcome = "failed"
)

// firstPartyUpdater is the extension registry as a first-party update uses it.
type firstPartyUpdater interface {
	Upgrade(context.Context, extensions.Origin, extensions.Manifest, []byte, string) (extensions.Installation, error)
	StageUpdate(context.Context, extensions.Origin, extensions.Manifest, []byte, string) (extensions.Installation, error)
	ApplyUpdate(context.Context, extensions.Origin, extensions.Manifest, []byte, string, []extensions.Permission) (extensions.Installation, error)
}

// newestVersion is the newest compatible, unrevoked version of an installed
// plugin in index that is newer than the installed one and not already staged
// or failed. With signed, only versions with a Sigstore bundle from a
// verified index count.
func (catalog *Catalog) newestVersion(index Index, item extensions.Installation, signed bool) (Plugin, Version, bool) {
	var best Version
	var owner Plugin
	found := false
	for _, plugin := range index.Plugins {
		if plugin.ID != item.Manifest.ID {
			// The ID migration at startup moves an installation under a
			// former ID first; one it could not move keeps its version.
			if slices.Contains(plugin.FormerIDs, item.Manifest.ID) {
				slog.Warn("plugin update waits for the plugin to move to its new ID",
					"extension_id", item.Manifest.ID, "new_id", plugin.ID)
			}
			continue
		}
		for _, candidate := range plugin.Versions {
			newer, ok := CompareVersions(candidate.Version, item.Manifest.Version)
			if !ok || newer <= 0 || !catalog.compatible(candidate) || candidate.Revoked ||
				(signed && !signedVersion(candidate)) {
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
	// A failed or staged update of this version is not retried on every check.
	if item.PendingUpdate != nil && item.PendingUpdate.Manifest.Version == best.Version {
		return Plugin{}, Version{}, false
	}
	if item.UpdateFailure != nil && item.UpdateFailure.Version == best.Version {
		return Plugin{}, Version{}, false
	}
	return owner, best, true
}

// signedVersion reports whether version names a package bundle in an index
// whose own signature verified.
func signedVersion(version Version) bool {
	return version.SigstoreBundle != "" && version.Signature != nil && version.Signature.Status == SignatureVerified
}

// applyFirstParty applies a verified newer first-party package of item from
// origin. Within the running grants it replaces the running version in the
// same state; asking for more, it is staged for review beside it; awaiting
// review, the newer package awaits the same review. The registry refuses
// with ErrConflict once the installation is no longer item, which the
// decision was made on. A failure returns BundledFailed with the code to
// record on the plugin; an empty code means nothing is to be recorded, because
// ApplyUpdate already recorded it.
func applyFirstParty(ctx context.Context, upgrader firstPartyUpdater, item extensions.Installation,
	origin extensions.Origin, manifest extensions.Manifest, executable []byte,
	digest string) (UpdateOutcome, extensions.UpdateFailureCode, error) {
	ctx = extensions.ExpectInstalled(ctx, item)
	switch {
	case item.State == extensions.StateAwaitingReview:
		// Nothing runs yet: the newer package awaits the same review.
		if _, err := upgrader.Upgrade(ctx, origin, manifest, executable, digest); err != nil {
			return BundledFailed, extensions.UpdateStagingFailed, err
		}
		return BundledRestaged, "", nil
	case item.State != extensions.StateEnabled && item.State != extensions.StateDisabled:
		// A plugin in the middle of activation is left to its own recovery.
		return BundledFailed, extensions.UpdateStagingFailed, extensions.ErrConflict
	case extensions.UpdateWithinGrantsFrom(manifest, item, extensions.UpdateFromFirstParty):
		if _, err := upgrader.ApplyUpdate(ctx, origin, manifest, executable, digest,
			manifest.Permissions); err != nil {
			if !errors.Is(err, extensions.ErrUpdateFailed) {
				// It stopped before replacing anything.
				return BundledFailed, extensions.UpdateStagingFailed, err
			}
			// ApplyUpdate left the plugin disabled at the new version and
			// recorded why, for Retry update.
			return BundledFailed, "", err
		}
		return BundledUpgraded, "", nil
	default:
		if _, err := upgrader.StageUpdate(ctx, origin, manifest, executable, digest); err != nil {
			return BundledFailed, extensions.UpdateStagingFailed, err
		}
		return BundledStagedForReview, "", nil
	}
}
