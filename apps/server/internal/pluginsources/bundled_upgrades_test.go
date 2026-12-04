package pluginsources_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/pluginsources"
)

const upgradePluginID = "app.velvetproject.user-data"

// upgradePackage is a first-party package. Its executable is not runnable
// WebAssembly: activation never runs it unless the package has a migration.
func upgradePackage(t *testing.T, version string, permissions []extensions.Permission,
	migrations []extensions.Migration) []byte {
	t.Helper()
	return packageFor(t, upgradeManifest(version, permissions, migrations))
}

func upgradeManifest(version string, permissions []extensions.Permission,
	migrations []extensions.Migration) extensions.Manifest {
	return extensions.Manifest{
		ID: upgradePluginID, Name: "User data", Version: version, ContractRange: extensions.ContractVersion,
		Executable: "user-data.wasm", Permissions: permissions, Tasks: []string{"migrate"},
		Migrations: migrations, Limits: extensions.Limits{TimeoutSeconds: 5, MaxConcurrentTasks: 1,
			MaxEventRetries: 3, MaxStorageBytes: 1 << 20, MaxResponseBytes: 1 << 20},
	}
}

func packageFor(t *testing.T, manifest extensions.Manifest) []byte {
	t.Helper()
	manifestBytes, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	executable := []byte("\x00asm fixture " + manifest.Version)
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

var runTasks = []extensions.Permission{extensions.PermissionTasksRun}

type bundledVersion struct {
	version string
	body    []byte
	sha256  string // defaults to the body's checksum
}

type upgradeFixture struct {
	dir      string
	registry *extensions.Registry
	catalog  *pluginsources.Catalog
	audited  []pluginsources.BundledUpgradeResult
}

func newUpgradeFixture(t *testing.T, autoUpgrade bool, bundled ...bundledVersion) *upgradeFixture {
	t.Helper()
	registry, err := extensions.NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &upgradeFixture{dir: t.TempDir(), registry: registry}
	versions := []any{}
	for _, item := range bundled {
		name := "user-data-" + item.version + ".vpkg"
		if err := os.WriteFile(filepath.Join(f.dir, name), item.body, 0o644); err != nil {
			t.Fatal(err)
		}
		sum := item.sha256
		if sum == "" {
			sum = checksum(item.body)
		}
		versions = append(versions, map[string]any{"version": item.version, "minServerVersion": "0.9.0", "url": name,
			"sha256": sum, "releasedAt": "2026-11-19T00:00:00Z", "changelog": "Bundled"})
	}
	index, err := json.Marshal(map[string]any{"schemaVersion": "1", "name": "Bundled", "plugins": []any{map[string]any{
		"id": upgradePluginID, "name": "User data", "description": "Test", "classification": "recommended",
		"permissions": []string{"tasks:run"}, "versions": versions}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.dir, "index.json"), index, 0o644); err != nil {
		t.Fatal(err)
	}
	f.catalog = pluginsources.NewCatalog(pluginsources.CatalogConfig{
		Policy:        pluginsources.Config{OfficialURL: officialURL, BundledDir: f.dir, AutoUpgradeBundled: autoUpgrade},
		ServerVersion: "1.0.0", Sources: &memoryStore{}, Fetcher: pluginsources.NewMemoryFetcher(), Installer: registry,
	})
	return f
}

// install installs body and, when grants is not nil, approves it with them.
func (f *upgradeFixture) install(t *testing.T, body []byte, grants []extensions.Permission) extensions.Installation {
	t.Helper()
	ctx := context.Background()
	manifest, executable, digest, err := extensions.VerifyPackage(body)
	if err != nil {
		t.Fatal(err)
	}
	item, err := f.registry.Install(ctx, extensions.BundledOrigin(), manifest, executable, digest)
	if err != nil {
		t.Fatal(err)
	}
	if grants == nil {
		return item
	}
	item, err = f.registry.Approve(ctx, manifest.ID, digest, grants)
	if err != nil {
		t.Fatalf("approve installed version: %v", err)
	}
	return item
}

func (f *upgradeFixture) run(t *testing.T) []pluginsources.BundledUpgradeResult {
	t.Helper()
	results, err := f.catalog.UpgradeBundled(context.Background(), f.registry,
		func(_ context.Context, result pluginsources.BundledUpgradeResult) {
			f.audited = append(f.audited, result)
		})
	if err != nil {
		t.Fatalf("upgrade bundled plugins: %v", err)
	}
	return results
}

func (f *upgradeFixture) installed(t *testing.T) extensions.Installation {
	t.Helper()
	items, err := f.registry.List(context.Background())
	if err != nil || len(items) != 1 {
		t.Fatalf("installed plugins: %#v %v", items, err)
	}
	return items[0]
}

func TestBundledUpgradeAppliesAVersionAskingForNothingNew(t *testing.T) {
	current := upgradePackage(t, "0.1.0", runTasks, nil)
	next := upgradePackage(t, "0.2.0", runTasks, nil)
	f := newUpgradeFixture(t, true, bundledVersion{version: "0.2.0", body: next})
	f.install(t, current, runTasks)

	results := f.run(t)
	if len(results) != 1 || results[0].Outcome != pluginsources.BundledUpgraded || results[0].FromVersion != "0.1.0" ||
		results[0].ToVersion != "0.2.0" {
		t.Fatalf("results = %#v", results)
	}
	item := f.installed(t)
	if item.Manifest.Version != "0.2.0" || item.State != extensions.StateEnabled ||
		len(item.GrantedPermissions) != 1 || item.GrantedPermissions[0] != extensions.PermissionTasksRun ||
		item.PendingUpdate != nil || item.UpdateFailure != nil {
		t.Fatalf("upgraded plugin = %#v", item)
	}
	if len(f.audited) != 1 || f.audited[0].Outcome != pluginsources.BundledUpgraded {
		t.Fatalf("audited = %#v", f.audited)
	}
	// The next start finds nothing newer.
	if again := f.run(t); len(again) != 0 {
		t.Fatalf("second run acted again: %#v", again)
	}
}

func TestBundledUpgradeKeepsADisabledPluginDisabled(t *testing.T) {
	current := upgradePackage(t, "0.1.0", runTasks, nil)
	f := newUpgradeFixture(t, true, bundledVersion{version: "0.2.0", body: upgradePackage(t, "0.2.0", runTasks, nil)})
	f.install(t, current, runTasks)
	if _, err := f.registry.Disable(context.Background(), upgradePluginID); err != nil {
		t.Fatal(err)
	}
	f.run(t)
	if item := f.installed(t); item.Manifest.Version != "0.2.0" || item.State != extensions.StateDisabled {
		t.Fatalf("disabled plugin after upgrade = %#v", item)
	}
}

func TestBundledUpgradeStagesAVersionAskingForMoreForReview(t *testing.T) {
	ctx := context.Background()
	current := upgradePackage(t, "0.1.0", runTasks, nil)
	next := upgradePackage(t, "0.2.0", []extensions.Permission{extensions.PermissionTasksRun,
		extensions.PermissionCatalogRead}, nil)
	f := newUpgradeFixture(t, true, bundledVersion{version: "0.2.0", body: next})
	before := f.install(t, current, runTasks)

	results := f.run(t)
	if len(results) != 1 || results[0].Outcome != pluginsources.BundledStagedForReview {
		t.Fatalf("results = %#v", results)
	}
	item := f.installed(t)
	// The installed version keeps running with its grants; the update waits.
	if item.Manifest.Version != "0.1.0" || item.Digest != before.Digest || item.State != extensions.StateEnabled ||
		len(item.GrantedPermissions) != 1 || item.PendingUpdate == nil ||
		item.PendingUpdate.Manifest.Version != "0.2.0" {
		t.Fatalf("plugin with an update awaiting review = %#v", item)
	}
	// Staged once: the next start does not stage it again.
	if again := f.run(t); len(again) != 0 {
		t.Fatalf("second run acted again: %#v", again)
	}
	// Approving the staged digest applies it with the reviewed grants.
	approved, err := f.registry.Approve(ctx, upgradePluginID, item.PendingUpdate.Digest,
		[]extensions.Permission{extensions.PermissionTasksRun, extensions.PermissionCatalogRead})
	if err != nil || approved.Manifest.Version != "0.2.0" || approved.State != extensions.StateEnabled ||
		approved.PendingUpdate != nil {
		t.Fatalf("approved update = %#v, %v", approved, err)
	}
}

// There is no automatic rollback. An upgrade that fails
// after the new version replaced the old one leaves the plugin disabled at the
// new version, with the failure recorded at its digest for Retry update.
func TestFailedBundledUpgradeIsLeftDisabledAtTheNewVersion(t *testing.T) {
	current := upgradePackage(t, "0.1.0", runTasks, nil)
	// The new version's migration runs the fixture executable, which is not
	// WebAssembly, so activation fails.
	next := upgradePackage(t, "0.2.0", runTasks,
		[]extensions.Migration{{ID: "20261119000000_reshape", Task: "migrate"}})
	f := newUpgradeFixture(t, true, bundledVersion{version: "0.2.0", body: next})
	before := f.install(t, current, runTasks)

	results := f.run(t)
	if len(results) != 1 || results[0].Outcome != pluginsources.BundledFailed {
		t.Fatalf("results = %#v", results)
	}
	item := f.installed(t)
	if item.Manifest.Version != "0.2.0" || item.Digest == before.Digest || item.State != extensions.StateDisabled ||
		item.UpdateInProgress != nil || len(item.GrantedPermissions) != 1 || item.UpdateFailure == nil ||
		item.UpdateFailure.Version != "0.2.0" || item.UpdateFailure.Digest != item.Digest ||
		item.UpdateFailure.Reason != extensions.UpdateActivationFailed {
		t.Fatalf("plugin after a failed upgrade = %#v (failure %#v)", item, item.UpdateFailure)
	}
	// The failed version is not applied again on every start; it waits for
	// Retry update.
	if again := f.run(t); len(again) != 0 {
		t.Fatalf("second run retried the failed version: %#v", again)
	}
	if item := f.installed(t); item.State != extensions.StateDisabled || item.UpdateFailure == nil {
		t.Fatalf("plugin after the second run = %#v", item)
	}
}

// The reproduced case. Raising a limit, here storage from
// 1 MiB to 1 TiB, is wider authority: the update waits for review.
func TestBundledUpdateRaisingALimitWaitsForReview(t *testing.T) {
	current := upgradePackage(t, "0.1.0", runTasks, nil)
	nextManifest := upgradeManifest("0.2.0", runTasks, nil)
	nextManifest.Limits.MaxStorageBytes = 1 << 40
	f := newUpgradeFixture(t, true, bundledVersion{version: "0.2.0", body: packageFor(t, nextManifest)})
	before := f.install(t, current, runTasks)

	results := f.run(t)
	if len(results) != 1 || results[0].Outcome != pluginsources.BundledStagedForReview {
		t.Fatalf("results = %#v", results)
	}
	item := f.installed(t)
	if item.Digest != before.Digest || item.State != extensions.StateEnabled || item.PendingUpdate == nil ||
		item.PendingUpdate.Manifest.Limits.MaxStorageBytes != 1<<40 {
		t.Fatalf("plugin with a raised limit = %#v", item)
	}
}

func TestBundledUpgradeRefusesAPackageThatDoesNotVerify(t *testing.T) {
	current := upgradePackage(t, "0.1.0", runTasks, nil)
	next := upgradePackage(t, "0.2.0", runTasks, nil)
	f := newUpgradeFixture(t, true, bundledVersion{version: "0.2.0", body: append(next, ' '), sha256: checksum(next)})
	before := f.install(t, current, runTasks)

	results := f.run(t)
	item := f.installed(t)
	if len(results) != 1 || results[0].Outcome != pluginsources.BundledFailed ||
		item.Digest != before.Digest || item.State != extensions.StateEnabled || item.UpdateFailure == nil ||
		item.UpdateFailure.Reason != extensions.UpdateVerificationFailed {
		t.Fatalf("results %#v, plugin %#v", results, item)
	}
}

func TestBundledUpgradeLeavesUninstalledOlderAndSwitchedOffPluginsAlone(t *testing.T) {
	next := upgradePackage(t, "0.2.0", runTasks, nil)
	t.Run("not installed", func(t *testing.T) {
		f := newUpgradeFixture(t, true, bundledVersion{version: "0.2.0", body: next})
		if results := f.run(t); len(results) != 0 {
			t.Fatalf("results = %#v", results)
		}
		if items, err := f.registry.List(context.Background()); err != nil || len(items) != 0 {
			t.Fatalf("a bundled plugin was installed: %#v %v", items, err)
		}
	})
	t.Run("bundled version is older", func(t *testing.T) {
		f := newUpgradeFixture(t, true, bundledVersion{version: "0.1.0",
			body: upgradePackage(t, "0.1.0", runTasks, nil)})
		f.install(t, upgradePackage(t, "0.3.0", runTasks, nil), runTasks)
		if results := f.run(t); len(results) != 0 {
			t.Fatalf("results = %#v", results)
		}
		if item := f.installed(t); item.Manifest.Version != "0.3.0" || item.State != extensions.StateEnabled {
			t.Fatalf("plugin was downgraded: %#v", item)
		}
	})
	t.Run("setting off", func(t *testing.T) {
		f := newUpgradeFixture(t, false, bundledVersion{version: "0.2.0", body: next})
		f.install(t, upgradePackage(t, "0.1.0", runTasks, nil), runTasks)
		if results := f.run(t); len(results) != 0 {
			t.Fatalf("results = %#v", results)
		}
		if item := f.installed(t); item.Manifest.Version != "0.1.0" || item.PendingUpdate != nil {
			t.Fatalf("plugin was upgraded with the setting off: %#v", item)
		}
	})
}

func TestBundledUpgradeRestagesAPluginStillAwaitingReview(t *testing.T) {
	f := newUpgradeFixture(t, true, bundledVersion{version: "0.2.0",
		body: upgradePackage(t, "0.2.0", runTasks, nil)})
	f.install(t, upgradePackage(t, "0.1.0", runTasks, nil), nil)
	results := f.run(t)
	item := f.installed(t)
	if len(results) != 1 || results[0].Outcome != pluginsources.BundledRestaged ||
		item.Manifest.Version != "0.2.0" || item.State != extensions.StateAwaitingReview ||
		len(item.GrantedPermissions) != 0 {
		t.Fatalf("results %#v, plugin %#v", results, item)
	}
}

func TestUpdateWithinGrantsComparesEveryReviewedAuthority(t *testing.T) {
	base := extensions.Manifest{Permissions: []extensions.Permission{extensions.PermissionHTTPFetch},
		HTTPBroker: &extensions.HTTPBrokerDeclaration{AllowedHosts: []string{"api.example.test"},
			AllowedMethods: []string{"GET"}, CredentialHandles: []string{"token"}}}
	current := extensions.Installation{Manifest: base, GrantedPermissions: base.Permissions}
	if !extensions.UpdateWithinGrants(base, current) {
		t.Fatal("the same authority was not within the grants")
	}
	widen := func(change func(*extensions.Manifest)) extensions.Manifest {
		next := base
		broker := *base.HTTPBroker
		next.HTTPBroker = &broker
		change(&next)
		return next
	}
	for name, next := range map[string]extensions.Manifest{
		"permission": widen(func(m *extensions.Manifest) {
			m.Permissions = append([]extensions.Permission{extensions.PermissionCatalogRead}, m.Permissions...)
		}),
		"host":       widen(func(m *extensions.Manifest) { m.HTTPBroker.AllowedHosts = []string{"api.example.test", "x.test"} }),
		"method":     widen(func(m *extensions.Manifest) { m.HTTPBroker.AllowedMethods = []string{"GET", "POST"} }),
		"credential": widen(func(m *extensions.Manifest) { m.HTTPBroker.CredentialHandles = []string{"token", "other"} }),
		"endpoints":  widen(func(m *extensions.Manifest) { m.HTTPBroker.ProviderEndpointHosts = true }),
		"broker": widen(func(m *extensions.Manifest) {
			m.RequiredBrokers = []extensions.BrokerCapability{extensions.BrokerJobSubmit}
		}),
		"sensitive": widen(func(m *extensions.Manifest) { m.SensitiveData = true }),
	} {
		if extensions.UpdateWithinGrants(next, current) {
			t.Errorf("%s: a wider manifest was within the grants", name)
		}
	}
	// A withheld permission the new version still asks for needs review too.
	withheld := extensions.Installation{Manifest: base, GrantedPermissions: []extensions.Permission{}}
	if extensions.UpdateWithinGrants(base, withheld) {
		t.Error("a permission the administrator withheld was treated as granted")
	}
}

// A plugin holding events:read with no subscriptions that
// adds one in a bundled update waits for review instead of receiving events.
func TestBundledUpdateAddingAnEventSubscriptionWaitsForReview(t *testing.T) {
	quiet := []extensions.Permission{extensions.PermissionEventsRead, extensions.PermissionTasksRun}
	current := upgradePackage(t, "0.1.0", quiet, nil)
	var manifest extensions.Manifest
	nextBody := upgradePackage(t, "0.2.0", quiet, nil)
	verified, _, _, err := extensions.VerifyPackage(nextBody)
	if err != nil {
		t.Fatal(err)
	}
	manifest = verified
	manifest.Events = []string{"catalog.changed"}
	next := packageFor(t, manifest)
	f := newUpgradeFixture(t, true, bundledVersion{version: "0.2.0", body: next})
	f.install(t, current, quiet)
	results := f.run(t)
	item := f.installed(t)
	if len(results) != 1 || results[0].Outcome != pluginsources.BundledStagedForReview ||
		item.Manifest.Version != "0.1.0" || len(item.Manifest.Events) != 0 || item.PendingUpdate == nil {
		t.Fatalf("results %#v, plugin %#v", results, item)
	}
}

// A bundled first-party update whose only change is a newer
// generation of a contract it already declares (user-data adding
// home-rails.v8 beside home-rails.v1..v7) upgrades itself, as one does for an
// update asking for nothing new; the same update asking for a permission too
// is staged for review while the running version keeps working. It catches
// the deployment that staged user-data 0.6.0 for a contract generation alone.
// In memory, well under 50 ms each.
func TestBundledUpgradeAcceptsANewerGenerationOfADeclaredContract(t *testing.T) {
	userData := func(version string, permissions []extensions.Permission, generations ...string) extensions.Manifest {
		manifest := upgradeManifest(version, permissions, nil)
		contracts := make([]string, len(generations))
		for index, generation := range generations {
			contracts[index] = "home-rails.v" + generation
		}
		manifest.Resources = []string{"home-rails"}
		manifest.ResourceContracts = map[string][]string{"home-rails": contracts}
		return manifest
	}
	declared := []string{"1", "2", "3", "4", "5", "6", "7"}
	t.Run("only a newer generation", func(t *testing.T) {
		running := userData("0.5.0", runTasks, declared...)
		next := userData("0.6.0", runTasks, append(declared, "8")...)
		f := newUpgradeFixture(t, true, bundledVersion{version: "0.6.0", body: packageFor(t, next)})
		f.install(t, packageFor(t, running), runTasks)
		results := f.run(t)
		item := f.installed(t)
		if len(results) != 1 || results[0].Outcome != pluginsources.BundledUpgraded || item.Manifest.Version != "0.6.0" ||
			item.State != extensions.StateEnabled || item.PendingUpdate != nil ||
			!slices.Contains(item.Manifest.ResourceContracts["home-rails"], "home-rails.v8") {
			t.Fatalf("results %#v, plugin %#v; want 0.6.0 running with home-rails.v8", results, item)
		}
	})
	t.Run("a newer generation and a new permission", func(t *testing.T) {
		running := userData("0.5.0", runTasks, declared...)
		next := userData("0.6.0", []extensions.Permission{extensions.PermissionTasksRun, extensions.PermissionCatalogRead},
			append(declared, "8")...)
		f := newUpgradeFixture(t, true, bundledVersion{version: "0.6.0", body: packageFor(t, next)})
		before := f.install(t, packageFor(t, running), runTasks)
		results := f.run(t)
		item := f.installed(t)
		if len(results) != 1 || results[0].Outcome != pluginsources.BundledStagedForReview ||
			item.Manifest.Version != "0.5.0" || item.Digest != before.Digest || item.PendingUpdate == nil ||
			item.PendingUpdate.Manifest.Version != "0.6.0" {
			t.Fatalf("results %#v, plugin %#v; want 0.6.0 staged beside running 0.5.0", results, item)
		}
	})
}

// The TMDB plugin version that also declares
// provider-query-api-key, so it can send a v3 API Key as TMDB's api_key
// parameter, asks for one more credential handle and nothing else: the same
// permissions, host, method and budgets. The upgrade rules count the handle as wider
// authority, so the bundled update waits for an administrator's review while
// the running version keeps working. It catches a handle added without
// review, or the version widening anything beyond the handle. In memory,
// well under 50 ms.
func TestBundledUpdateAddingTheQueryCredentialHandleWaitsForReview(t *testing.T) {
	grants := []extensions.Permission{extensions.PermissionHTTPFetch, extensions.PermissionProviderCredential}
	tmdb := func(version string, handles ...string) extensions.Manifest {
		manifest := upgradeManifest(version, grants, nil)
		manifest.Resources = []string{extensions.MetadataProviderResource}
		manifest.ResourceContracts = map[string][]string{extensions.MetadataProviderResource: {extensions.MetadataProviderContract}}
		// The TMDB plugin's broker declaration, as velvet-plugins ships it.
		manifest.HTTPBroker = &extensions.HTTPBrokerDeclaration{AllowedHosts: []string{"api.themoviedb.org"},
			AllowedMethods: []string{http.MethodGet}, CredentialHandles: handles, MaxRequests: 2, MaxRequestBytes: 0,
			MaxResponseBytes: 1 << 20, TimeoutSeconds: 10, MaxRedirects: 0}
		return manifest
	}
	running := tmdb("0.0.0", extensions.MetadataCredentialBearer)
	next := tmdb("0.1.0", extensions.MetadataCredentialBearer, extensions.MetadataCredentialQueryAPIKey)
	f := newUpgradeFixture(t, true, bundledVersion{version: "0.1.0", body: packageFor(t, next)})
	before := f.install(t, packageFor(t, running), grants)
	if widened := extensions.UpdateAuthorityWidening(next, before); !slices.Equal(widened,
		[]string{"httpBroker.credentialHandles"}) {
		t.Fatalf("the TMDB update widens %v, want only its credential handles", widened)
	}
	results := f.run(t)
	item := f.installed(t)
	if len(results) != 1 || results[0].Outcome != pluginsources.BundledStagedForReview ||
		item.Manifest.Version != "0.0.0" || item.Digest != before.Digest || item.State != extensions.StateEnabled ||
		item.PendingUpdate == nil || item.PendingUpdate.Manifest.Version != "0.1.0" ||
		!slices.Equal(item.Manifest.HTTPBroker.CredentialHandles, []string{extensions.MetadataCredentialBearer}) {
		t.Fatalf("results %#v, plugin %#v", results, item)
	}
}
