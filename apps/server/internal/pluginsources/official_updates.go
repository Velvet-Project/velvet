package pluginsources

import (
	"context"
	"errors"
	"log/slog"
	"slices"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/pluginsign"
)

const (
	// OfficialDisabledRevoked: the installed client plugin version was
	// revoked and no newer version replaced it, so it was disabled.
	OfficialDisabledRevoked UpdateOutcome = "disabled_revoked"
	// OfficialRevokedInstalled: the installed server plugin version was
	// revoked and no newer version replaced it; it keeps running.
	OfficialRevokedInstalled UpdateOutcome = "revoked_installed"
)

// OfficialUpdater is the extension registry as the official update uses it.
type OfficialUpdater interface {
	BundledUpgrader
	Disable(context.Context, string) (extensions.Installation, error)
}

// OfficialUpdateResult is one plugin the official update acted on.
type OfficialUpdateResult struct {
	ExtensionID string
	FromVersion string
	ToVersion   string
	Outcome     UpdateOutcome
}

// OfficialUpdateAudit records one result, for the audit log.
type OfficialUpdateAudit func(context.Context, OfficialUpdateResult)

// UpdateOfficial applies newer signed versions of plugins installed from the
// official source. Within the running grants a version replaces the running
// one in the same state; asking for more, it is staged for review beside it.
// Only compatible, unrevoked versions signed in a verified index count, and
// each package passes Install's checks. A verification or staging failure is
// recorded on the plugin, which keeps its version; an unreachable package or
// bundle, a busy plugin, or a state race is left for the next check. An
// enabled client plugin whose revoked version is still installed after its
// update (none, staged, failed or left for the next check) is disabled.
// Without an enabled official source or an official installation, nothing is
// fetched. It returns an error only when the installed plugins or the index
// cannot be read at all.
func (catalog *Catalog) UpdateOfficial(ctx context.Context, upgrader OfficialUpdater,
	audit OfficialUpdateAudit) ([]OfficialUpdateResult, error) {
	if catalog == nil || upgrader == nil || !catalog.policy.AutoUpdateOfficial {
		return nil, nil
	}
	if err := catalog.prepare(ctx); err != nil {
		return nil, err
	}
	sources, err := catalog.listSources(ctx)
	if err != nil {
		return nil, err
	}
	at := slices.IndexFunc(sources, func(source Source) bool {
		return source.Enabled && source.Official && !source.Bundled
	})
	if at < 0 {
		return nil, nil
	}
	source := sources[at]
	installed, err := upgrader.List(ctx)
	if err != nil {
		return nil, installerError(err)
	}
	candidates := []extensions.Installation{}
	for _, item := range installed {
		if item.Origin.Kind != extensions.OriginOfficial || item.UpdateInProgress != nil {
			continue
		}
		switch item.State {
		case extensions.StateEnabled, extensions.StateDisabled, extensions.StateAwaitingReview:
			candidates = append(candidates, item)
		}
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	official, err := catalog.officialIndex(ctx, source)
	if err != nil {
		return nil, err
	}
	if official.signatureErr != nil {
		slog.Warn("official plugin updates skipped: the index did not verify", "error", official.signatureErr)
		return nil, nil
	}
	results := []OfficialUpdateResult{}
	for _, item := range candidates {
		// A stop ends the check between plugins, never inside one.
		if ctx.Err() != nil {
			break
		}
		results = append(results, catalog.updateOfficialPlugin(ctx, upgrader, source, official, item, audit)...)
	}
	return results, nil
}

// updateOfficialPlugin updates one plugin and handles its revoked installed
// version. Once begun, its update, revocation and audit run apart from ctx's
// cancellation, bounded by BundledUpgradeTimeout, so a stop never leaves the
// plugin half-updated or unaudited; only the download stops with ctx.
func (catalog *Catalog) updateOfficialPlugin(ctx context.Context, upgrader OfficialUpdater, source Source,
	official Index, item extensions.Installation, audit OfficialUpdateAudit) []OfficialUpdateResult {
	work, cancel := context.WithTimeout(context.WithoutCancel(ctx), BundledUpgradeTimeout)
	defer cancel()
	deadline, _ := work.Deadline()
	download, cancelDownload := context.WithDeadline(ctx, deadline)
	defer cancelDownload()
	results := []OfficialUpdateResult{}
	report := func(result OfficialUpdateResult) {
		results = append(results, result)
		slog.Info("official plugin update", "extension_id", result.ExtensionID, "from", result.FromVersion,
			"to", result.ToVersion, "outcome", string(result.Outcome))
		if audit != nil {
			audit(work, result)
		}
	}
	if plugin, version, ok := catalog.newestVersion(official, item, true); ok {
		if result, done := catalog.updateOfficialOne(download, work, upgrader, source, official, item, plugin,
			version); done {
			report(result)
		}
	}
	// Whatever the update did, a revoked version still installed and enabled
	// is handled; one the update replaced is not.
	if installedRevoked(official, item) {
		if result, ok := revokedInstalled(work, upgrader, item); ok {
			report(result)
		}
	}
	return results
}

// officialIndex reads the official index, bounded as an install's is.
func (catalog *Catalog) officialIndex(ctx context.Context, source Source) (Index, error) {
	ctx, cancel := context.WithTimeout(ctx, DownloadTimeout)
	defer cancel()
	return catalog.sourceIndex(ctx, source)
}

// updateOfficialOne verifies and applies one newer version. done is false
// when the attempt is left for the next check and nothing is reported.
// The package is read under download and applied under ctx.
func (catalog *Catalog) updateOfficialOne(download, ctx context.Context, upgrader OfficialUpdater, source Source,
	index Index, item extensions.Installation, plugin Plugin, version Version) (OfficialUpdateResult, bool) {
	result := OfficialUpdateResult{ExtensionID: item.Manifest.ID, FromVersion: item.Manifest.Version,
		ToVersion: version.Version}
	fail := func(reason extensions.UpdateFailureCode, err error) (OfficialUpdateResult, bool) {
		if transientUpdateError(ctx, err) {
			slog.Warn("official plugin update left for the next check", "extension_id", item.Manifest.ID,
				"version", version.Version, "error", err)
			return result, false
		}
		slog.Error("official plugin update failed", "extension_id", item.Manifest.ID, "version", version.Version,
			"reason", string(reason), "error", err)
		if _, recordErr := upgrader.RecordUpdateFailure(ctx, item.Manifest.ID, extensions.UpdateFailure{
			Version: version.Version, Reason: reason}); recordErr != nil {
			slog.Error("record official plugin update failure", "extension_id", item.Manifest.ID, "error", recordErr)
		}
		result.Outcome = BundledFailed
		return result, true
	}
	verified, err := catalog.verifiedPackage(download, source, index, plugin.ID, version)
	if err != nil {
		if !verificationError(err) || download.Err() != nil {
			// The package or its bundle could not be read, or the check stopped; try again next time.
			slog.Warn("official plugin update left for the next check", "extension_id", item.Manifest.ID,
				"version", version.Version, "error", err)
			return result, false
		}
		return fail(extensions.UpdateVerificationFailed, err)
	}
	outcome, reason, err := applyFirstParty(ctx, upgrader, item, extensions.OfficialOrigin(source.ID, verified.signer),
		verified.manifest, verified.executable, verified.digest)
	if reason != "" {
		return fail(reason, err)
	}
	if err != nil {
		slog.Error("official plugin update failed", "extension_id", item.Manifest.ID,
			"version", version.Version, "error", err)
	}
	result.Outcome = outcome
	return result, true
}

// verificationError reports whether err is a package that failed its checks,
// rather than one that could not be read. The index names every candidate's
// bundle, so a missing bundle is one that could not be read.
func verificationError(err error) bool {
	if errors.Is(err, pluginsign.ErrMissingBundle) {
		return false
	}
	return errors.Is(err, ErrChecksum) || errors.Is(err, ErrPackageInvalid) || errors.Is(err, ErrInvalidSource) ||
		signatureError(err)
}

// transientUpdateError reports whether an update failed only for now: its
// deadline passed, the plugin was busy with another update or a recovery, or
// its state changed under the update (ErrConflict, which covers recovery).
func transientUpdateError(ctx context.Context, err error) bool {
	return ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, extensions.ErrUpdateInProgress) || errors.Is(err, extensions.ErrConflict)
}

// installedRevoked reports whether the verified index revokes item's version
// under its ID or another ID of the same plugin.
func installedRevoked(index Index, item extensions.Installation) bool {
	ids := []string{item.Manifest.ID}
	for _, plugin := range index.Plugins {
		if plugin.ID == item.Manifest.ID || slices.Contains(plugin.FormerIDs, item.Manifest.ID) {
			ids = append(append(ids, plugin.ID), plugin.FormerIDs...)
		}
	}
	for _, revoked := range index.Revoked {
		if revoked.Version == item.Manifest.Version && slices.Contains(ids, revoked.ID) {
			return true
		}
	}
	return false
}

// revokedInstalled handles a revoked version that is still installed and
// enabled: a client plugin is disabled so it stops serving; a server plugin
// is only reported. ok is false when there is nothing to report.
func revokedInstalled(ctx context.Context, upgrader OfficialUpdater, seen extensions.Installation) (OfficialUpdateResult, bool) {
	installed, err := upgrader.List(ctx)
	if err != nil {
		slog.Error("read revoked official plugin", "extension_id", seen.Manifest.ID, "error", err)
		return OfficialUpdateResult{}, false
	}
	index := slices.IndexFunc(installed, func(item extensions.Installation) bool {
		return item.Manifest.ID == seen.Manifest.ID
	})
	// A failed update may already have replaced the revoked version.
	if index < 0 || installed[index].Digest != seen.Digest || installed[index].State != extensions.StateEnabled {
		return OfficialUpdateResult{}, false
	}
	item := installed[index]
	result := OfficialUpdateResult{ExtensionID: item.Manifest.ID, FromVersion: item.Manifest.Version,
		ToVersion: item.Manifest.Version, Outcome: OfficialRevokedInstalled}
	if item.Manifest.Distribution != extensions.DistributionClientPlugin {
		slog.Warn("installed official plugin version was revoked", "extension_id", item.Manifest.ID,
			"version", item.Manifest.Version)
		return result, true
	}
	if _, err := upgrader.Disable(ctx, item.Manifest.ID); err != nil {
		slog.Error("disable revoked client plugin", "extension_id", item.Manifest.ID, "error", err)
		return OfficialUpdateResult{}, false
	}
	result.Outcome = OfficialDisabledRevoked
	return result, true
}
