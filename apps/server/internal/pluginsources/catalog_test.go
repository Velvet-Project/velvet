package pluginsources_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/pluginsign"
	"github.com/Velvet-Project/velvet-server/internal/pluginsign/signtest"
	"github.com/Velvet-Project/velvet-server/internal/pluginsources"
)

const (
	officialURL  = "https://plugins.example.test/official/index.json"
	communityURL = "https://community.example.test/index.json"
	pluginID     = "app.velvetproject.user-data"
)

type memoryStore struct {
	mu      sync.Mutex
	sources []pluginsources.Source
}

func (store *memoryStore) EnsureOfficialPluginSource(_ context.Context, url string) error {
	store.mu.Lock()
	defer store.mu.Unlock()
	for i := range store.sources {
		if store.sources[i].ID == pluginsources.OfficialID {
			store.sources[i].URL = url
			return nil
		}
	}
	store.sources = append([]pluginsources.Source{{ID: pluginsources.OfficialID, Name: "Velvet Project", URL: url,
		Enabled: true, Official: true}}, store.sources...)
	return nil
}

func (store *memoryStore) ListPluginSources(context.Context) ([]pluginsources.Source, error) {
	store.mu.Lock()
	defer store.mu.Unlock()
	return append([]pluginsources.Source(nil), store.sources...), nil
}

func (store *memoryStore) AddPluginSource(_ context.Context, name, url string) (pluginsources.Source, error) {
	store.mu.Lock()
	defer store.mu.Unlock()
	source := pluginsources.Source{ID: name, Name: name, URL: url, Enabled: true}
	store.sources = append(store.sources, source)
	return source, nil
}

func (store *memoryStore) SetPluginSourceEnabled(_ context.Context, id string, enabled bool) (pluginsources.Source, error) {
	store.mu.Lock()
	defer store.mu.Unlock()
	for i := range store.sources {
		if store.sources[i].ID == id {
			store.sources[i].Enabled = enabled
			return store.sources[i], nil
		}
	}
	return pluginsources.Source{}, pluginsources.ErrNotFound
}

func (store *memoryStore) RemovePluginSource(_ context.Context, id string) error {
	store.mu.Lock()
	defer store.mu.Unlock()
	if id == pluginsources.OfficialID {
		return pluginsources.ErrOfficial
	}
	for i := range store.sources {
		if store.sources[i].ID == id {
			store.sources = append(store.sources[:i], store.sources[i+1:]...)
			return nil
		}
	}
	return pluginsources.ErrNotFound
}

type recordingInstaller struct {
	installed []extensions.Installation
	actions   []string
	origins   []extensions.Origin
	failWith  error
}

func (installer *recordingInstaller) List(context.Context) ([]extensions.Installation, error) {
	return append([]extensions.Installation(nil), installer.installed...), nil
}

func (installer *recordingInstaller) Install(_ context.Context, origin extensions.Origin, manifest extensions.Manifest,
	_ []byte, digest string) (extensions.Installation, error) {
	if installer.failWith != nil {
		return extensions.Installation{}, installer.failWith
	}
	installer.actions = append(installer.actions, "install "+manifest.Version)
	installer.origins = append(installer.origins, origin)
	item := extensions.Installation{Manifest: manifest, Digest: digest, Origin: origin, State: extensions.StateAwaitingReview}
	installer.installed = append(installer.installed, item)
	return item, nil
}

func (installer *recordingInstaller) Upgrade(_ context.Context, origin extensions.Origin, manifest extensions.Manifest,
	_ []byte, digest string) (extensions.Installation, error) {
	installer.actions = append(installer.actions, "upgrade "+manifest.Version)
	installer.origins = append(installer.origins, origin)
	item := extensions.Installation{Manifest: manifest, Digest: digest, Origin: origin, State: extensions.StateAwaitingReview}
	installer.installed = []extensions.Installation{item}
	return item, nil
}

func (installer *recordingInstaller) StageUpdate(_ context.Context, _ extensions.Origin, manifest extensions.Manifest,
	_ []byte, _ string) (extensions.Installation, error) {
	installer.actions = append(installer.actions, "stage "+manifest.Version)
	return extensions.Installation{}, errors.New("recordingInstaller does not stage updates")
}

func (installer *recordingInstaller) ApplyUpdate(_ context.Context, _ extensions.Origin, manifest extensions.Manifest,
	_ []byte, _ string, _ []extensions.Permission) (extensions.Installation, error) {
	installer.actions = append(installer.actions, "apply "+manifest.Version)
	return extensions.Installation{}, errors.New("recordingInstaller does not apply updates")
}

func (installer *recordingInstaller) RecordUpdateFailure(_ context.Context, id string,
	_ extensions.UpdateFailure) (extensions.Installation, error) {
	installer.actions = append(installer.actions, "record failure "+id)
	return extensions.Installation{}, errors.New("recordingInstaller does not record failures")
}

type fixture struct {
	catalog   *pluginsources.Catalog
	fetcher   *pluginsources.MemoryFetcher
	store     *memoryStore
	installer *recordingInstaller
	authority *signtest.Authority
}

var releaseSigner = signtest.Release

func newFixture(t *testing.T, serverVersion string) fixture {
	t.Helper()
	f := fixture{fetcher: pluginsources.NewMemoryFetcher(), store: &memoryStore{}, installer: &recordingInstaller{},
		authority: signtest.New(t)}
	f.catalog = pluginsources.NewCatalog(pluginsources.CatalogConfig{
		Policy: pluginsources.Config{OfficialURL: officialURL}, ServerVersion: serverVersion,
		Sources: f.store, Fetcher: f.fetcher, Installer: f.installer,
		Signatures: f.authority.Verifier(t, pluginsign.OfficialIdentities...),
	})
	return f
}

func extensionPackage(t *testing.T, id, version string) []byte {
	t.Helper()
	manifest := extensions.Manifest{
		ID: id, Name: "Optional user data", Version: version, ContractRange: extensions.ContractVersion,
		Executable: "user-data.wasm", Permissions: []extensions.Permission{extensions.PermissionUserData},
		Resources: []string{"profiles"}, Limits: extensions.Limits{TimeoutSeconds: 5, MaxConcurrentTasks: 1,
			MaxEventRetries: 3, MaxStorageBytes: 1 << 20, MaxResponseBytes: 1 << 20},
	}
	manifestBytes, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	executable := []byte("\x00asm fixture")
	hash := sha256.New()
	hash.Write(manifestBytes)
	hash.Write([]byte{0})
	hash.Write(executable)
	envelope, err := json.Marshal(extensions.PackageEnvelope{Manifest: manifestBytes,
		Executable: base64.StdEncoding.EncodeToString(executable), Digest: hex.EncodeToString(hash.Sum(nil))})
	if err != nil {
		t.Fatal(err)
	}
	return envelope
}

func checksum(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

// publish serves a release-signed index at indexURL offering each package as
// a version requiring minServerVersion, with packages and bundles next to it.
func (f fixture) publish(t *testing.T, indexURL, minServerVersion string, packages map[string][]byte) {
	t.Helper()
	base := indexURL[:strings.LastIndex(indexURL, "/")+1]
	plugin := pluginsources.Plugin{ID: pluginID, Name: "User data", Description: "Test"}
	for version, body := range packages {
		f.authority.ServeSigned(t, f.fetcher, base+version+".vpkg", body)
		plugin.Versions = append(plugin.Versions, pluginsources.Version{Version: version, MinServerVersion: minServerVersion,
			URL: version + ".vpkg", SHA256: checksum(body), ReleasedAt: time.Date(2026, 10, 6, 0, 0, 0, 0, time.UTC),
			SigstoreBundle: version + ".vpkg.sigstore.json"})
	}
	f.serveSignedIndex(t, indexURL, pluginsources.Index{SchemaVersion: "1", Name: "Test", Plugins: []pluginsources.Plugin{plugin}})
}

// serveSignedIndex serves index with a release bundle beside it.
func (f fixture) serveSignedIndex(t *testing.T, indexURL string, index pluginsources.Index) {
	t.Helper()
	body, err := json.Marshal(index)
	if err != nil {
		t.Fatal(err)
	}
	f.authority.ServeSigned(t, f.fetcher, indexURL, body)
}

func TestInstallStagesNewPluginsAndUpgradesInstalledOnes(t *testing.T) {
	f := newFixture(t, "1.0.0")
	f.publish(t, officialURL, "0.9.0", map[string][]byte{
		"0.1.0": extensionPackage(t, pluginID, "0.1.0"), "0.2.0": extensionPackage(t, pluginID, "0.2.0")})
	for _, version := range []string{"0.1.0", "0.2.0"} {
		item, err := f.catalog.Install(context.Background(), pluginsources.InstallRequest{
			SourceID: pluginsources.OfficialID, ExtensionID: pluginID, Version: version})
		if err != nil || item.Manifest.Version != version || item.State != extensions.StateAwaitingReview {
			t.Fatalf("install %s: %#v %v", version, item, err)
		}
	}
	if strings.Join(f.installer.actions, ",") != "install 0.1.0,upgrade 0.2.0" {
		t.Fatalf("install/upgrade choice: %v", f.installer.actions)
	}
}

func TestInstallRejectsChecksumMismatchBeforeStaging(t *testing.T) {
	f := newFixture(t, "1.0.0")
	f.publish(t, officialURL, "0.9.0", map[string][]byte{"0.1.0": extensionPackage(t, pluginID, "0.1.0")})
	f.fetcher.Serve("https://plugins.example.test/official/0.1.0.vpkg", extensionPackage(t, pluginID, "0.1.1"))
	_, err := f.catalog.Install(context.Background(), pluginsources.InstallRequest{
		SourceID: pluginsources.OfficialID, ExtensionID: pluginID, Version: "0.1.0"})
	if !errors.Is(err, pluginsources.ErrChecksum) || len(f.installer.actions) != 0 {
		t.Fatalf("checksum mismatch: err=%v actions=%v", err, f.installer.actions)
	}
}

func TestInstallRejectsVersionsRequiringANewerServer(t *testing.T) {
	f := newFixture(t, "1.0.0")
	f.publish(t, officialURL, "2.0.0", map[string][]byte{"0.1.0": extensionPackage(t, pluginID, "0.1.0")})
	request := pluginsources.InstallRequest{SourceID: pluginsources.OfficialID, ExtensionID: pluginID, Version: "0.1.0"}
	if _, err := f.catalog.Install(context.Background(), request); !errors.Is(err, pluginsources.ErrIncompatible) ||
		len(f.installer.actions) != 0 {
		t.Fatalf("incompatible version: err=%v actions=%v", err, f.installer.actions)
	}
	dev := newFixture(t, "dev")
	dev.publish(t, officialURL, "2.0.0", map[string][]byte{"0.1.0": extensionPackage(t, pluginID, "0.1.0")})
	if _, err := dev.catalog.Install(context.Background(), request); err != nil {
		t.Fatalf("development server rejected a version: %v", err)
	}
}

func TestInstallRequiresAnExplicitEnabledSource(t *testing.T) {
	f := newFixture(t, "1.0.0")
	f.publish(t, officialURL, "0.9.0", map[string][]byte{"0.1.0": extensionPackage(t, pluginID, "0.1.0")})
	ctx := context.Background()
	for name, test := range map[string]struct {
		request pluginsources.InstallRequest
		want    error
	}{
		"blank source":   {pluginsources.InstallRequest{SourceID: " ", ExtensionID: pluginID, Version: "0.1.0"}, pluginsources.ErrSourceRequired},
		"unknown source": {pluginsources.InstallRequest{SourceID: "missing", ExtensionID: pluginID, Version: "0.1.0"}, pluginsources.ErrNotFound},
		"no version":     {pluginsources.InstallRequest{SourceID: pluginsources.OfficialID, ExtensionID: pluginID}, pluginsources.ErrInvalidRequest},
		"unknown version": {pluginsources.InstallRequest{SourceID: pluginsources.OfficialID, ExtensionID: pluginID,
			Version: "9.9.9"}, pluginsources.ErrVersionNotFound},
	} {
		if _, err := f.catalog.Install(ctx, test.request); !errors.Is(err, test.want) {
			t.Errorf("%s: got %v, want %v", name, err, test.want)
		}
	}
	source, err := f.store.AddPluginSource(ctx, "Community", communityURL)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.catalog.SetSourceEnabled(ctx, source.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := f.catalog.Install(ctx, pluginsources.InstallRequest{SourceID: source.ID,
		ExtensionID: pluginID, Version: "0.1.0"}); !errors.Is(err, pluginsources.ErrNotFound) {
		t.Fatalf("disabled source was used: %v", err)
	}
	if len(f.installer.actions) != 0 {
		t.Fatalf("rejected requests staged packages: %v", f.installer.actions)
	}
}

func TestInstallRejectsPackagesWhoseIdentityDiffersFromTheSelection(t *testing.T) {
	f := newFixture(t, "1.0.0")
	f.publish(t, officialURL, "0.9.0", map[string][]byte{"0.1.0": extensionPackage(t, "app.velvetproject.other", "0.1.0")})
	_, err := f.catalog.Install(context.Background(), pluginsources.InstallRequest{
		SourceID: pluginsources.OfficialID, ExtensionID: pluginID, Version: "0.1.0"})
	if !errors.Is(err, pluginsources.ErrPackageInvalid) || len(f.installer.actions) != 0 {
		t.Fatalf("mismatched package: err=%v actions=%v", err, f.installer.actions)
	}
}

func TestAvailableKeepsSourcesApartAndOffersUpdatesOnlyFromTheSameOriginClass(t *testing.T) {
	f := newFixture(t, "1.0.0")
	ctx := context.Background()
	packages := map[string][]byte{"0.1.0": extensionPackage(t, pluginID, "0.1.0"), "0.2.0": extensionPackage(t, pluginID, "0.2.0")}
	f.publish(t, officialURL, "0.9.0", packages)
	if _, err := f.catalog.Sources(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.AddPluginSource(ctx, "community", communityURL); err != nil {
		t.Fatal(err)
	}
	f.publish(t, communityURL, "0.9.0", packages)
	if _, err := f.catalog.Install(ctx, pluginsources.InstallRequest{SourceID: pluginsources.OfficialID,
		ExtensionID: pluginID, Version: "0.1.0"}); err != nil {
		t.Fatal(err)
	}
	available, err := f.catalog.Available(ctx)
	items := available.Items
	if err != nil || len(items) != 2 || items[0].SourceID == items[1].SourceID {
		t.Fatalf("available plugins: %#v %v", items, err)
	}
	for _, item := range items {
		// A third-party version is never offered as an update to an official installation.
		official := item.SourceID == pluginsources.OfficialID
		if item.InstalledVersion != "0.1.0" || item.UpdateAvailable != official {
			t.Fatalf("installed/update projection: %#v", item)
		}
	}
}

func TestAvailableIdentifiesTheFailingSource(t *testing.T) {
	f := newFixture(t, "1.0.0")
	f.fetcher.Serve(officialURL, []byte(`{"schemaVersion":"2","name":"Test","plugins":[]}`))
	_, err := f.catalog.Available(context.Background())
	var sourceErr *pluginsources.SourceError
	if !errors.As(err, &sourceErr) || sourceErr.SourceID != pluginsources.OfficialID {
		t.Fatalf("unknown index schema was not attributed to its source: %v", err)
	}
	f.fetcher.Serve(officialURL, nil)
	if _, err := f.catalog.Available(context.Background()); !errors.As(err, &sourceErr) {
		t.Fatalf("unreadable index was not attributed to its source: %v", err)
	}
}

func TestIndexPackageURLsMustSatisfyTheSourcePolicy(t *testing.T) {
	f := newFixture(t, "1.0.0")
	f.fetcher.ServeIndex(officialURL, pluginsources.Index{SchemaVersion: "1", Name: "Test", Plugins: []pluginsources.Plugin{{
		ID: pluginID, Name: "User data", Versions: []pluginsources.Version{{Version: "0.1.0", MinServerVersion: "0.9.0",
			URL: "http://plugins.example.test/0.1.0.vpkg", SHA256: strings.Repeat("0", 64),
			ReleasedAt: time.Date(2026, 10, 6, 0, 0, 0, 0, time.UTC)}},
	}}})
	_, err := f.catalog.Install(context.Background(), pluginsources.InstallRequest{
		SourceID: pluginsources.OfficialID, ExtensionID: pluginID, Version: "0.1.0"})
	if !errors.Is(err, pluginsources.ErrInvalidSource) {
		t.Fatalf("insecure package URL was accepted: %v", err)
	}
}

func TestOfficialSourceUsesTheConfiguredURLAndInvalidSourcesAreRejected(t *testing.T) {
	f := newFixture(t, "1.0.0")
	ctx := context.Background()
	sources, err := f.catalog.Sources(ctx)
	if err != nil || len(sources) != 1 || sources[0].URL != officialURL || !sources[0].Official {
		t.Fatalf("official source: %#v %v", sources, err)
	}
	for _, url := range []string{"http://example.com/index.json", "https://127.0.0.1/index.json",
		"https://10.0.0.1/index.json", "https://user:secret@example.com/index.json"} {
		if _, err := f.catalog.AddSource(ctx, "Invalid", url); !errors.Is(err, pluginsources.ErrInvalidSource) {
			t.Errorf("%s was accepted: %v", url, err)
		}
	}
	if err := f.catalog.RemoveSource(ctx, pluginsources.OfficialID); !errors.Is(err, pluginsources.ErrOfficial) {
		t.Fatalf("official source removal: %v", err)
	}
}

func TestCatalogWithoutInstallerReportsExtensionsUnavailable(t *testing.T) {
	catalog := pluginsources.NewCatalog(pluginsources.CatalogConfig{Policy: pluginsources.Config{OfficialURL: officialURL},
		Sources: &memoryStore{}, Fetcher: pluginsources.NewMemoryFetcher()})
	if _, err := catalog.Available(context.Background()); !errors.Is(err, pluginsources.ErrExtensionsUnavailable) {
		t.Fatalf("available without installer: %v", err)
	}
	if _, err := catalog.Install(context.Background(), pluginsources.InstallRequest{}); !errors.Is(err,
		pluginsources.ErrExtensionsUnavailable) {
		t.Fatalf("install without installer: %v", err)
	}
	if _, err := (*pluginsources.Catalog)(nil).Sources(context.Background()); !errors.Is(err, pluginsources.ErrSourcesUnavailable) {
		t.Fatalf("nil catalog: %v", err)
	}
}

func TestInstallKeepsInstallerErrorsDistinctFromSourceErrors(t *testing.T) {
	f := newFixture(t, "1.0.0")
	f.installer.failWith = extensions.ErrConflict
	f.publish(t, officialURL, "0.9.0", map[string][]byte{"0.1.0": extensionPackage(t, pluginID, "0.1.0")})
	_, err := f.catalog.Install(context.Background(), pluginsources.InstallRequest{
		SourceID: pluginsources.OfficialID, ExtensionID: pluginID, Version: "0.1.0"})
	if !errors.Is(err, pluginsources.ErrInstaller) || !errors.Is(err, extensions.ErrConflict) {
		t.Fatalf("installer failure: %v", err)
	}
}

func TestAvailableCarriesClassificationAndConsentFromTheIndex(t *testing.T) {
	f := newFixture(t, "1.0.0")
	body := extensionPackage(t, pluginID, "0.1.0")
	f.fetcher.Serve("https://plugins.example.test/official/0.1.0.vpkg", body)
	version := map[string]any{"version": "0.1.0", "minServerVersion": "0.9.0", "url": "0.1.0.vpkg",
		"sha256": checksum(body), "releasedAt": "2026-10-06T00:00:00Z", "changelog": "Test"}
	index, err := json.Marshal(map[string]any{"schemaVersion": "1", "name": "Test", "plugins": []any{
		map[string]any{"id": pluginID, "name": "User data", "description": "Test", "versions": []any{version},
			"classification": "recommended", "permissions": []string{"user-data:store"},
			"review": map[string]any{"privacyRisk": "high", "sensitiveData": true, "adminConsent": true, "inReview": true}},
		map[string]any{"id": "app.velvetproject.future", "name": "Future", "description": "Test", "versions": []any{version},
			"classification": "a-future-class"},
		map[string]any{"id": "app.velvetproject.plain", "name": "Plain", "description": "Test", "versions": []any{version}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	f.fetcher.Serve(officialURL, index)
	available, err := f.catalog.Available(context.Background())
	items := available.Items
	if err != nil || len(items) != 3 {
		t.Fatalf("available plugins: %#v %v", items, err)
	}
	recommended := items[0]
	if recommended.Classification != pluginsources.ClassificationRecommended ||
		len(recommended.Permissions) != 1 || recommended.Permissions[0] != extensions.PermissionUserData ||
		recommended.Review == nil || !recommended.Review.SensitiveData || !recommended.Review.AdminConsent ||
		!recommended.Review.InReview || recommended.Review.PrivacyRisk != "high" {
		t.Fatalf("recommended plugin lost its classification or consent: %#v", recommended)
	}
	if items[1].Classification != "" {
		t.Fatalf("an unknown classification must read as unclassified, got %q", items[1].Classification)
	}
	if items[2].Classification != "" || items[2].Permissions != nil || items[2].Review != nil {
		t.Fatalf("an index without the optional fields must stay valid and unclassified: %#v", items[2])
	}
}

func TestIndexRejectsUnboundedConsentFields(t *testing.T) {
	f := newFixture(t, "1.0.0")
	version := map[string]any{"version": "0.1.0", "minServerVersion": "0.9.0", "url": "0.1.0.vpkg",
		"sha256": strings.Repeat("0", 64), "releasedAt": "2026-10-06T00:00:00Z", "changelog": "Test"}
	for name, plugin := range map[string]map[string]any{
		"too many permissions": {"permissions": []string{"a:1", "a:2", "a:3", "a:4", "a:5", "a:6", "a:7", "a:8", "a:9"}},
		"long permission":      {"permissions": []string{strings.Repeat("p", 81)}},
		"long privacy risk":    {"review": map[string]any{"privacyRisk": strings.Repeat("r", 121)}},
	} {
		plugin["id"], plugin["name"], plugin["description"], plugin["versions"] = pluginID, "User data", "Test", []any{version}
		index, _ := json.Marshal(map[string]any{"schemaVersion": "1", "name": "Test", "plugins": []any{plugin}})
		f.fetcher.Serve(officialURL, index)
		var sourceErr *pluginsources.SourceError
		if _, err := f.catalog.Available(context.Background()); !errors.As(err, &sourceErr) {
			t.Errorf("%s: index was accepted: %v", name, err)
		}
	}
}
