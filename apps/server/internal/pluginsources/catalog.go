package pluginsources

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/pluginid"
	"github.com/Velvet-Project/velvet-server/internal/pluginsign"
)

var (
	ErrChecksum              = errors.New("plugin package checksum mismatch")
	ErrSourceRequired        = errors.New("a plugin source must be chosen explicitly")
	ErrInvalidRequest        = errors.New("plugin and version must be chosen explicitly")
	ErrVersionNotFound       = errors.New("plugin version not found in source")
	ErrIncompatible          = errors.New("plugin requires a newer server version")
	ErrPackageInvalid        = errors.New("plugin package is invalid or does not match the selected identity and version")
	ErrExtensionsUnavailable = errors.New("extension management is unavailable")
	ErrSourcesUnavailable    = errors.New("plugin sources are unavailable")
	// ErrInstaller wraps failures of the extension installer, which keep
	// their own extension error alongside.
	ErrInstaller = errors.New("extension installer failed")
)

func installerError(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w: %w", ErrInstaller, err)
}

// SourceError reports a source whose index could not be fetched or read, so
// the administrator can disable that source.
type SourceError struct {
	SourceID string
	Err      error
}

func (err *SourceError) Error() string {
	return fmt.Sprintf("plugin source %s: %v", err.SourceID, err.Err)
}

func (err *SourceError) Unwrap() error { return err.Err }

type Version struct {
	Version          string    `json:"version"`
	MinServerVersion string    `json:"minServerVersion"`
	URL              string    `json:"url"`
	SHA256           string    `json:"sha256"`
	ReleasedAt       time.Time `json:"releasedAt"`
	Changelog        string    `json:"changelog"`
	// SigstoreBundle names the package's Sigstore bundle, relative to the
	// index like URL. Only the official source requires it.
	SigstoreBundle string `json:"sigstoreBundle,omitempty"`
	// Signature is set by the catalog for official versions, never read
	// from an index.
	Signature *Signature `json:"signature,omitempty"`
	// Revoked is set by the catalog for a version the official index
	// revokes, never read from an index.
	Revoked bool `json:"revoked,omitempty"`
}

type Plugin struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Versions    []Version `json:"versions"`
	// FormerIDs are IDs the plugin was published under before. Core reads
	// them only from the verified official index and the bundled one, where
	// an installation under a former ID is the same plugin.
	FormerIDs []string `json:"formerIds,omitempty"`
	// Classification, Permissions and Review are optional index fields copied
	// from the plugin descriptor. They inform the administrator before
	// download; the staged package manifest stays authoritative.
	Classification string                  `json:"classification,omitempty"`
	Permissions    []extensions.Permission `json:"permissions,omitempty"`
	Review         *Review                 `json:"review,omitempty"`
}

// Classifications a source index may declare. Any other value reads as
// unclassified so a newer index stays readable.
const (
	ClassificationRecommended   = "recommended"
	ClassificationOptional      = "optional"
	ClassificationExperimental  = "experimental"
	ClassificationMigrationOnly = "migration-only"
)

// Review is the consent summary a descriptor declares for administrators.
type Review struct {
	InReview      bool   `json:"inReview,omitempty"`
	PrivacyRisk   string `json:"privacyRisk,omitempty"`
	SensitiveData bool   `json:"sensitiveData"`
	AdminConsent  bool   `json:"adminConsent"`
}

const (
	maxRevokedVersions      = 10000
	maxFormerIDs            = 8
	maxIndexPermissions     = 8
	maxIndexPermissionBytes = 80
	maxIndexPrivacyRisk     = 120
)

// normalizeConsent bounds the optional descriptor fields and reads an unknown
// classification as unclassified.
func normalizeConsent(plugin *Plugin) error {
	switch plugin.Classification {
	case ClassificationRecommended, ClassificationOptional, ClassificationExperimental, ClassificationMigrationOnly:
	default:
		plugin.Classification = ""
	}
	if len(plugin.Permissions) > maxIndexPermissions {
		return errors.New("invalid plugin permissions")
	}
	for _, permission := range plugin.Permissions {
		if permission == "" || len(permission) > maxIndexPermissionBytes {
			return errors.New("invalid plugin permissions")
		}
	}
	if plugin.Review != nil && len(plugin.Review.PrivacyRisk) > maxIndexPrivacyRisk {
		return errors.New("invalid plugin review")
	}
	return nil
}

type Index struct {
	SchemaVersion string `json:"schemaVersion"`
	Name          string `json:"name"`
	// Serial, Expires and Revoked are optional and enforced on the signed
	// official index only: a monotonic serial, an RFC 3339 expiry and the
	// releases that must no longer install.
	Serial  *uint64          `json:"serial,omitempty"`
	Expires *time.Time       `json:"expires,omitempty"`
	Revoked []RevokedVersion `json:"revoked,omitempty"`
	Plugins []Plugin         `json:"plugins"`
	// signatureErr is the official index's signature failure.
	signatureErr error
}

// AvailablePlugin is one plugin offered by one enabled source, with what is
// installed locally.
type AvailablePlugin struct {
	Private bool `json:"private,omitempty"`
	Plugin
	SourceID         string `json:"sourceId"`
	InstalledVersion string `json:"installedVersion"`
	UpdateAvailable  bool   `json:"updateAvailable"`
}

// Availability is what the enabled sources offer. FailedSources names the
// sources whose index could not be read while at least one other source
// could, so the remaining plugins stay installable.
type Availability struct {
	Items         []AvailablePlugin `json:"items"`
	FailedSources []string          `json:"failedSources"`
}

// InstallRequest names one plugin version from one source. The source is
// always explicit, even when only one source offers the plugin.
type InstallRequest struct {
	SourceID    string
	ExtensionID string
	Version     string
}

// Installer stages verified packages for administrator review and applies
// first-party updates. RecordUpdateFailure makes it a BundledUpgrader too.
type Installer interface {
	List(context.Context) ([]extensions.Installation, error)
	Install(context.Context, extensions.Origin, extensions.Manifest, []byte, string) (extensions.Installation, error)
	Upgrade(context.Context, extensions.Origin, extensions.Manifest, []byte, string) (extensions.Installation, error)
	StageUpdate(context.Context, extensions.Origin, extensions.Manifest, []byte, string) (extensions.Installation, error)
	ApplyUpdate(context.Context, extensions.Origin, extensions.Manifest, []byte, string, []extensions.Permission) (extensions.Installation, error)
	RecordUpdateFailure(context.Context, string, extensions.UpdateFailure) (extensions.Installation, error)
}

// officialIDRecorder keeps the IDs a verified official index lists, which only
// first-party packages may use.
type officialIDRecorder interface {
	RecordOfficialIDs(context.Context, []string) error
}

// CatalogConfig wires a Catalog. Fetcher is the only path to plugin sources.
type CatalogConfig struct {
	Policy        Config
	ServerVersion string
	Sources       Store
	Fetcher       Fetcher
	Installer     Installer
	// Signatures verifies the official source. Without it, official installs
	// fail closed.
	Signatures SignatureVerifier
	// StateDir keeps the official index's highest serial and revocations;
	// empty keeps them in memory.
	StateDir string
}

// Catalog owns plugin sources, their indexes, and installation from them.
type Catalog struct {
	policy        Config
	serverVersion string
	sources       Store
	fetcher       Fetcher
	installer     Installer
	signatures    SignatureVerifier
	stateDir      string
	stateMu       sync.Mutex
	memoryState   *officialIndexState
	now           func() time.Time
}

// NewCatalog builds a catalog. An empty official URL means the default
// official source.
func NewCatalog(config CatalogConfig) *Catalog {
	if config.Policy.OfficialURL == "" {
		config.Policy.OfficialURL = DefaultOfficialURL
	}
	return &Catalog{policy: config.Policy, serverVersion: config.ServerVersion, sources: config.Sources,
		fetcher: config.Fetcher, installer: config.Installer, signatures: config.Signatures,
		stateDir: config.StateDir, now: time.Now}
}

// prepare ensures the configured official source exists before any source
// operation.
func (catalog *Catalog) prepare(ctx context.Context) error {
	if catalog == nil || catalog.sources == nil || catalog.fetcher == nil {
		return ErrSourcesUnavailable
	}
	return catalog.sources.EnsureOfficialPluginSource(ctx, catalog.policy.OfficialURL)
}

// Sources lists the bundled source, when the server ships one, before the
// persisted sources.
func (catalog *Catalog) Sources(ctx context.Context) ([]Source, error) {
	if err := catalog.prepare(ctx); err != nil {
		return nil, err
	}
	return catalog.listSources(ctx)
}

func (catalog *Catalog) listSources(ctx context.Context) ([]Source, error) {
	persisted, err := catalog.sources.ListPluginSources(ctx)
	if err != nil {
		return nil, err
	}
	if catalog.policy.PrivateTokenFile != "" {
		persisted = append(persisted, Source{ID: PrivateID, Name: "Velvet Private", URL: privateAPI + "latest", Private: true, Enabled: true})
	}
	bundled, ok := catalog.bundledSource()
	if !ok {
		return persisted, nil
	}
	return append([]Source{bundled}, persisted...), nil
}

// AddSource persists a source after checking its URL and DNS against the
// source policy.
func (catalog *Catalog) AddSource(ctx context.Context, name, rawURL string) (Source, error) {
	if err := catalog.prepare(ctx); err != nil {
		return Source{}, err
	}
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 160 || catalog.policy.ValidateSource(ctx, rawURL) != nil {
		return Source{}, ErrInvalidSource
	}
	return catalog.sources.AddPluginSource(ctx, name, rawURL)
}

func (catalog *Catalog) SetSourceEnabled(ctx context.Context, id string, enabled bool) (Source, error) {
	if err := catalog.prepare(ctx); err != nil {
		return Source{}, err
	}
	if id == PrivateID {
		return Source{}, ErrPrivate
	}
	if id == BundledID {
		return Source{}, ErrBundled
	}
	if id == OfficialID && !enabled {
		return Source{}, ErrOfficial
	}
	return catalog.sources.SetPluginSourceEnabled(ctx, id, enabled)
}

func (catalog *Catalog) RemoveSource(ctx context.Context, id string) error {
	if err := catalog.prepare(ctx); err != nil {
		return err
	}
	if id == PrivateID {
		return ErrPrivate
	}
	if id == BundledID {
		return ErrBundled
	}
	return catalog.sources.RemovePluginSource(ctx, id)
}

// Available lists every plugin of every enabled source, keeping sources
// apart. A failing source is named in FailedSources while another source
// succeeds; when every enabled source fails, the first is reported as a
// *SourceError.
func (catalog *Catalog) Available(ctx context.Context) (Availability, error) {
	if err := catalog.prepare(ctx); err != nil {
		return Availability{}, err
	}
	if catalog.installer == nil {
		return Availability{}, ErrExtensionsUnavailable
	}
	sources, err := catalog.listSources(ctx)
	if err != nil {
		return Availability{}, err
	}
	installed, err := catalog.installer.List(ctx)
	if err != nil {
		return Availability{}, installerError(err)
	}
	versions := map[string]string{}
	origins := map[string]extensions.Origin{}
	for _, item := range installed {
		versions[item.Manifest.ID] = item.Manifest.Version
		origins[item.Manifest.ID] = item.Origin
	}
	ctx, cancel := context.WithTimeout(ctx, DownloadTimeout)
	defer cancel()
	available := Availability{Items: []AvailablePlugin{}, FailedSources: []string{}}
	var failure *SourceError
	read := 0
	for _, source := range sources {
		if !source.Enabled {
			continue
		}
		index, err := catalog.sourceIndex(ctx, source)
		if err != nil {
			if failure == nil {
				failure = &SourceError{SourceID: source.ID, Err: err}
			}
			available.FailedSources = append(available.FailedSources, source.ID)
			continue
		}
		read++
		for _, plugin := range index.Plugins {
			if !source.Private && strings.HasPrefix(plugin.ID, extensions.PrivatePrefix) {
				continue
			}
			installedID := installedAs(plugin, origins)
			item := AvailablePlugin{Private: source.Private, Plugin: plugin, SourceID: source.ID, InstalledVersion: versions[installedID]}
			// Only a source of the installation's origin class can update it.
			origin, installed := origins[installedID]
			if installed && !origin.SameClass(sourceOrigin(source, "")) {
				available.Items = append(available.Items, item)
				continue
			}
			for _, version := range plugin.Versions {
				newer, ok := CompareVersions(version.Version, item.InstalledVersion)
				signed := version.Signature == nil || version.Signature.Status == SignatureVerified
				if ok && newer > 0 && catalog.compatible(version) && signed && !version.Revoked {
					item.UpdateAvailable = true
				}
			}
			available.Items = append(available.Items, item)
		}
	}
	if failure != nil && read == 0 {
		return Availability{}, failure
	}
	return available, nil
}

// Install fetches the requested version from the chosen enabled source,
// checks compatibility, checksum and, for the official source, signatures,
// verifies the package, and stages it as an install or, when the plugin is
// already present, an upgrade. A newer official version of an enabled or
// disabled plugin is applied as the official update applies it instead.
func (catalog *Catalog) Install(ctx context.Context, request InstallRequest) (extensions.Installation, error) {
	if err := catalog.prepare(ctx); err != nil {
		return extensions.Installation{}, err
	}
	if catalog.installer == nil {
		return extensions.Installation{}, ErrExtensionsUnavailable
	}
	request.SourceID = strings.TrimSpace(request.SourceID)
	if request.SourceID == "" {
		return extensions.Installation{}, ErrSourceRequired
	}
	if len(request.SourceID) > 36 || request.ExtensionID == "" || len(request.ExtensionID) > 160 ||
		request.Version == "" || len(request.Version) > 80 {
		return extensions.Installation{}, ErrInvalidRequest
	}
	sources, err := catalog.listSources(ctx)
	if err != nil {
		return extensions.Installation{}, err
	}
	var selected *Source
	for i := range sources {
		if sources[i].ID == request.SourceID && sources[i].Enabled {
			selected = &sources[i]
			break
		}
	}
	if selected == nil {
		return extensions.Installation{}, ErrNotFound
	}
	// The download deadline does not bound applying an official update.
	requestCtx := ctx
	ctx, cancel := context.WithTimeout(ctx, DownloadTimeout)
	defer cancel()
	index, err := catalog.sourceIndex(ctx, *selected)
	if err != nil {
		return extensions.Installation{}, err
	}
	version, found := findVersion(index, request.ExtensionID, request.Version)
	if !found {
		return extensions.Installation{}, ErrVersionNotFound
	}
	if version.Revoked {
		return extensions.Installation{}, fmt.Errorf("package %s %s: %w", request.ExtensionID, version.Version,
			ErrVersionRevoked)
	}
	if !catalog.compatible(version) {
		return extensions.Installation{}, ErrIncompatible
	}
	verified, err := catalog.verifiedPackage(ctx, *selected, index, request.ExtensionID, version)
	if err != nil {
		return extensions.Installation{}, err
	}
	manifest, executable, digest := verified.manifest, verified.executable, verified.digest
	installed, err := catalog.installer.List(ctx)
	if err != nil {
		return extensions.Installation{}, installerError(err)
	}
	origins := map[string]extensions.Origin{}
	for _, item := range installed {
		origins[item.Manifest.ID] = item.Origin
	}
	// The plugin still installed under a former ID moves to this one on
	// the next start; a second copy is never installed beside it.
	for _, plugin := range index.Plugins {
		if plugin.ID == manifest.ID {
			if former := installedAs(plugin, origins); former != manifest.ID && former != "" {
				return extensions.Installation{}, installerError(fmt.Errorf("plugin %s is installed as %s: %w",
					manifest.ID, former, extensions.ErrConflict))
			}
		}
	}
	origin := sourceOrigin(*selected, verified.signer)
	stage := catalog.installer.Install
	for _, item := range installed {
		if item.Manifest.ID != manifest.ID {
			continue
		}
		if catalog.appliesOfficialUpdate(*selected, item, manifest.Version) {
			return catalog.applyOfficialUpdate(requestCtx, item, origin, verified)
		}
		stage = catalog.installer.Upgrade
		break
	}
	result, err := stage(ctx, origin, manifest, executable, digest)
	return result, installerError(err)
}

// appliesOfficialUpdate reports whether a click on version from source skips
// review and goes through applyFirstParty, as the official update does: a
// newer version from the official source of an enabled or disabled plugin,
// with AutoUpdateOfficial on. A bundled installation is first party too, so
// a click applies to it while the timer leaves it to the bundle.
func (catalog *Catalog) appliesOfficialUpdate(source Source, item extensions.Installation, version string) bool {
	if !catalog.policy.AutoUpdateOfficial || !source.Official || source.Bundled {
		return false
	}
	if item.State != extensions.StateEnabled && item.State != extensions.StateDisabled {
		return false
	}
	newer, ok := CompareVersions(version, item.Manifest.Version)
	return ok && newer > 0
}

// applyOfficialUpdate applies a clicked official update under its own
// deadline, as the timer does, and returns the installation after it.
func (catalog *Catalog) applyOfficialUpdate(ctx context.Context, item extensions.Installation,
	origin extensions.Origin, verified verifiedPackage) (extensions.Installation, error) {
	ctx, cancel := context.WithTimeout(ctx, BundledUpgradeTimeout)
	defer cancel()
	if _, _, err := applyFirstParty(ctx, catalog.installer, item, origin, verified.manifest, verified.executable,
		verified.digest); err != nil {
		return extensions.Installation{}, installerError(err)
	}
	return catalog.installation(ctx, verified.manifest.ID)
}

// installation re-reads one installed plugin.
func (catalog *Catalog) installation(ctx context.Context, id string) (extensions.Installation, error) {
	installed, err := catalog.installer.List(ctx)
	if err != nil {
		return extensions.Installation{}, installerError(err)
	}
	for _, item := range installed {
		if item.Manifest.ID == id {
			return item, nil
		}
	}
	return extensions.Installation{}, installerError(extensions.ErrNotFound)
}

// verifiedPackage is a package that passed a source's checks; signer is the
// verified signer of an official one.
type verifiedPackage struct {
	manifest   extensions.Manifest
	executable []byte
	digest     string
	signer     string
}

// verifiedPackage reads version of extensionID from source and checks it:
// on the official source the index signature and the package's Sigstore
// bundle, then the checksum, the package itself, and its ID and version.
func (catalog *Catalog) verifiedPackage(ctx context.Context, source Source, index Index, extensionID string,
	version Version) (verifiedPackage, error) {
	official := source.Official && !source.Bundled
	if official && index.signatureErr != nil {
		return verifiedPackage{}, index.signatureErr
	}
	if official && version.SigstoreBundle == "" {
		return verifiedPackage{}, fmt.Errorf("package %s %s: %w", extensionID, version.Version,
			pluginsign.ErrMissingBundle)
	}
	packageBytes, err := catalog.sourcePackage(ctx, source, version.URL)
	if err != nil {
		return verifiedPackage{}, err
	}
	checksum := sha256.Sum256(packageBytes)
	if hex.EncodeToString(checksum[:]) != version.SHA256 {
		return verifiedPackage{}, ErrChecksum
	}
	signer := ""
	if official {
		verified, err := catalog.verifySignature(ctx, version.SigstoreBundle, packageBytes)
		if err != nil {
			return verifiedPackage{}, fmt.Errorf("package %s %s: %w", extensionID, version.Version, err)
		}
		signer = verified.Subject
	}
	manifest, executable, digest, err := extensions.VerifyPackage(packageBytes)
	if err == nil {
		manifest = underEntryID(manifest, findPlugin(index, extensionID))
	}
	if err != nil || manifest.ID != extensionID || manifest.Version != version.Version {
		return verifiedPackage{}, ErrPackageInvalid
	}
	return verifiedPackage{manifest: manifest, executable: executable, digest: digest, signer: signer}, nil
}

// installedAs is the ID plugin is installed under: its own, else a former
// ID with a first-party installation, else "".
func installedAs(plugin Plugin, origins map[string]extensions.Origin) string {
	if _, ok := origins[plugin.ID]; ok {
		return plugin.ID
	}
	for _, former := range plugin.FormerIDs {
		if origin, ok := origins[former]; ok && origin.FirstParty() {
			return former
		}
	}
	return ""
}

// moveLegacyEntries lists each entry of a first-party index under a legacy
// official ID under its current ID, with the legacy one as a former ID, so an
// index from before the move still matches moved installations.
func moveLegacyEntries(index *Index) {
	current := map[string]int{}
	for i, plugin := range index.Plugins {
		current[plugin.ID] = i
	}
	plugins := index.Plugins[:0]
	merged := map[string][]string{}
	for _, plugin := range index.Plugins {
		moved, legacy := pluginid.Canonical(plugin.ID)
		if !legacy {
			plugins = append(plugins, plugin)
			continue
		}
		if _, listed := current[moved]; listed {
			// The current entry is the plugin; the legacy one only adds its ID.
			merged[moved] = append(merged[moved], plugin.ID)
			continue
		}
		if !slices.Contains(plugin.FormerIDs, plugin.ID) {
			plugin.FormerIDs = append(plugin.FormerIDs, plugin.ID)
		}
		plugin.ID = moved
		plugins = append(plugins, plugin)
	}
	for i := range plugins {
		for _, former := range merged[plugins[i].ID] {
			if !slices.Contains(plugins[i].FormerIDs, former) {
				plugins[i].FormerIDs = append(plugins[i].FormerIDs, former)
			}
		}
	}
	index.Plugins = plugins
}

// underEntryID installs a package built under one of the entry's former IDs
// under the entry's ID, as the ID migration does for installed plugins.
func underEntryID(manifest extensions.Manifest, plugin Plugin) extensions.Manifest {
	if manifest.ID != plugin.ID && slices.Contains(plugin.FormerIDs, manifest.ID) {
		manifest.ID = plugin.ID
	}
	return manifest
}

func findPlugin(index Index, id string) Plugin {
	for _, plugin := range index.Plugins {
		if plugin.ID == id {
			return plugin
		}
	}
	return Plugin{}
}

// withoutFormerIDs drops the former IDs an index declares.
func withoutFormerIDs(index *Index) {
	for i := range index.Plugins {
		index.Plugins[i].FormerIDs = nil
	}
}

// sourceOrigin is the origin of a package from source: official only with a
// verified signer, bundled for the bundled directory, third party otherwise.
func sourceOrigin(source Source, signer string) extensions.Origin {
	switch {
	case source.Bundled:
		return extensions.BundledOrigin()
	case source.Official:
		return extensions.OfficialOrigin(source.ID, signer)
	default:
		return extensions.ThirdPartyOrigin(source.ID)
	}
}

func findVersion(index Index, extensionID, version string) (Version, bool) {
	for _, plugin := range index.Plugins {
		if plugin.ID != extensionID {
			continue
		}
		for _, candidate := range plugin.Versions {
			if candidate.Version == version {
				return candidate, true
			}
		}
	}
	return Version{}, false
}

// compatible reports whether this server satisfies the version's minimum
// server version. Development builds accept every version.
func (catalog *Catalog) compatible(version Version) bool {
	if catalog.serverVersion == "dev" || catalog.serverVersion == "" {
		return true
	}
	comparison, ok := CompareVersions(catalog.serverVersion, version.MinServerVersion)
	return ok && comparison >= 0
}

// sourceIndex reads a source's index: the bundled one from disk, every other
// one through the fetcher.
func (catalog *Catalog) sourceIndex(ctx context.Context, source Source) (Index, error) {
	if source.Bundled {
		return catalog.bundledIndex(ctx)
	}
	if source.Private {
		return catalog.privateIndex(ctx)
	}
	return catalog.index(ctx, source.URL, source.Official)
}

// sourcePackage reads one package a source's index lists.
func (catalog *Catalog) sourcePackage(ctx context.Context, source Source, location string) ([]byte, error) {
	if source.Bundled {
		return catalog.readBundle(ctx, location, MaxPackageBytes)
	}
	if source.Private {
		fetcher, ok := catalog.fetcher.(privateFetcher)
		raw, valid := strings.CutPrefix(location, privateAssets)
		id, err := strconv.ParseInt(raw, 10, 64)
		if !ok || !valid || err != nil || id <= 0 {
			return nil, ErrInvalidSource
		}
		return fetcher.FetchPrivate(ctx, id, MaxPackageBytes)
	}
	return catalog.fetcher.Fetch(ctx, location, MaxPackageBytes)
}

// index fetches and validates a source index, resolving package URLs against
// the index URL and checking each against the source policy. The official
// index is also checked against its Sigstore bundle.
func (catalog *Catalog) index(ctx context.Context, raw string, official bool) (Index, error) {
	if err := catalog.policy.ValidateURL(raw); err != nil {
		return Index{}, err
	}
	bytes, err := catalog.fetcher.Fetch(ctx, raw, MaxIndexBytes)
	if err != nil {
		return Index{}, err
	}
	base, _ := url.Parse(raw)
	index, err := parseIndex(bytes, func(location string) (string, error) {
		reference, err := url.Parse(location)
		if err != nil {
			return "", ErrInvalidSource
		}
		resolved := base.ResolveReference(reference).String()
		return resolved, catalog.policy.ValidateURL(resolved)
	})
	if err != nil {
		return index, err
	}
	if !official {
		// Only a first-party index may say an installation is the same plugin.
		withoutFormerIDs(&index)
	}
	if official {
		if err := catalog.signIndex(ctx, raw, bytes, &index); err != nil {
			return index, err
		}
		// Freshness is enforced only once the index is verified, so an
		// unsigned copy can neither raise the serial nor clear revocations.
		if index.signatureErr == nil {
			if err := catalog.acceptOfficialIndex(raw, index); err != nil {
				return Index{}, err
			}
			catalog.recordOfficialIDs(ctx, index)
			moveLegacyEntries(&index)
		} else {
			withoutFormerIDs(&index)
		}
	}
	return index, catalog.markRevoked(&index)
}

// recordOfficialIDs reserves every ID a verified official index lists.
func (catalog *Catalog) recordOfficialIDs(ctx context.Context, index Index) {
	recorder, ok := catalog.installer.(officialIDRecorder)
	if !ok {
		return
	}
	ids := make([]string, 0, len(index.Plugins))
	for _, plugin := range index.Plugins {
		ids = append(ids, plugin.ID)
	}
	if err := recorder.RecordOfficialIDs(ctx, ids); err != nil {
		slog.Warn("record official plugin IDs", "error", err)
	}
}

// parseIndex validates an index document. resolve maps each package URL to
// the location the source reads it from, or rejects it.
func parseIndex(bytes []byte, resolve func(string) (string, error)) (Index, error) {
	var index Index
	if err := json.Unmarshal(bytes, &index); err != nil {
		return Index{}, err
	}
	if index.SchemaVersion != "1" || strings.TrimSpace(index.Name) == "" || index.Plugins == nil ||
		len(index.Revoked) > maxRevokedVersions {
		return Index{}, errors.New("unsupported or invalid plugin index")
	}
	for _, revoked := range index.Revoked {
		if revoked.ID == "" || len(revoked.ID) > 160 || revoked.Version == "" || len(revoked.Version) > 80 {
			return Index{}, errors.New("invalid revoked plugin version")
		}
	}
	ids := map[string]bool{}
	for i := range index.Plugins {
		plugin := &index.Plugins[i]
		if plugin.ID == "" || len(plugin.ID) > 160 || plugin.Name == "" || len(plugin.Versions) == 0 || ids[plugin.ID] {
			return Index{}, errors.New("invalid or duplicate plugin")
		}
		ids[plugin.ID] = true
	}
	formerIDs := map[string]bool{}
	for i := range index.Plugins {
		plugin := &index.Plugins[i]
		if len(plugin.FormerIDs) > maxFormerIDs {
			return Index{}, errors.New("invalid former plugin IDs")
		}
		for _, former := range plugin.FormerIDs {
			if former == "" || len(former) > 160 || ids[former] || formerIDs[former] {
				return Index{}, errors.New("invalid former plugin IDs")
			}
			formerIDs[former] = true
		}
		if err := normalizeConsent(plugin); err != nil {
			return Index{}, err
		}
		versions := map[string]bool{}
		for j := range plugin.Versions {
			version := &plugin.Versions[j]
			checksum, err := hex.DecodeString(version.SHA256)
			if err != nil || len(checksum) != 32 || version.SHA256 != strings.ToLower(version.SHA256) ||
				versions[version.Version] || version.ReleasedAt.IsZero() {
				return Index{}, errors.New("invalid plugin version")
			}
			if _, ok := CompareVersions(version.Version, version.MinServerVersion); !ok {
				return Index{}, errors.New("invalid plugin version range")
			}
			versions[version.Version] = true
			if version.URL == "" {
				return Index{}, ErrInvalidSource
			}
			resolved, err := resolve(version.URL)
			if err != nil {
				return Index{}, err
			}
			version.URL = resolved
			version.Signature, version.Revoked = nil, false
			if version.SigstoreBundle != "" {
				if version.SigstoreBundle, err = resolve(version.SigstoreBundle); err != nil {
					return Index{}, err
				}
			}
		}
	}
	return index, nil
}
