package pluginsources

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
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
type BundledUpgradeOutcome = UpdateOutcome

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
		plugin, version, ok := catalog.newestVersion(index, item, false)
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
	outcome, reason, err := applyFirstParty(ctx, upgrader, item, extensions.BundledOrigin(), manifest, executable, digest)
	if reason != "" {
		return fail(reason, err)
	}
	if err != nil {
		slog.Error("bundled plugin upgrade failed", "extension_id", item.Manifest.ID,
			"version", version.Version, "error", err)
	}
	result.Outcome = outcome
	return result
}
