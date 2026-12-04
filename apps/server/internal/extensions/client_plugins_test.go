package extensions_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/clientbundle/clientbundletest"
	"github.com/Velvet-Project/velvet-server/internal/extensions"
)

const hubID = "app.velvetproject.webxr-hub"

func TestVerifyPackageAcceptsAClientPluginAndChecksItsBundle(t *testing.T) {
	bundle := clientbundletest.Bundle(t, clientbundletest.Options{})
	manifest, executable, digest, err := extensions.VerifyPackage(clientbundletest.Package(t, hubID, "0.1.0", bundle))
	if err != nil || manifest.Distribution != extensions.DistributionClientPlugin || !bytes.Equal(executable, bundle) || digest == "" {
		t.Fatalf("verify: %#v %v", manifest, err)
	}
	tampered := clientbundletest.Bundle(t, clientbundletest.Options{Corrupt: true})
	if _, _, _, err := extensions.VerifyPackage(clientbundletest.Package(t, hubID, "0.1.0", tampered)); err == nil {
		t.Fatal("a tampered bundle verified")
	}
}

func TestClientManifestsDeclareNoCapabilities(t *testing.T) {
	valid := extensions.Manifest{ID: hubID, Name: "Velvet VR Hub", Version: "0.1.0", ContractRange: "webxr-player-v1",
		Distribution: extensions.DistributionClientPlugin, Executable: extensions.ClientBundleExecutable}
	if err := extensions.ValidateManifest(valid); err != nil {
		t.Fatal(err)
	}
	minimums := extensions.Limits{TimeoutSeconds: 1, MaxConcurrentTasks: 1, MaxResponseBytes: 1024}
	stored := valid
	stored.Limits = minimums
	if err := extensions.ValidateManifest(stored); err != nil {
		t.Fatalf("stored minimum limits: %v", err)
	}
	for name, change := range map[string]func(*extensions.Manifest){
		"server contract": func(m *extensions.Manifest) { m.ContractRange = "v1" },
		"wasm":            func(m *extensions.Manifest) { m.Executable = "hub.wasm" },
		"permission": func(m *extensions.Manifest) {
			m.Permissions = []extensions.Permission{extensions.PermissionCatalogRead}
		},
		"event":    func(m *extensions.Manifest) { m.Events = []string{"catalog.changed"} },
		"task":     func(m *extensions.Manifest) { m.Tasks = []string{"run"} },
		"route":    func(m *extensions.Manifest) { m.Routes = []string{"/extensions/x"} },
		"resource": func(m *extensions.Manifest) { m.Resources = []string{"profile"} },
		"migration": func(m *extensions.Manifest) {
			m.Migrations = []extensions.Migration{{ID: "20260101000000_a", Task: "run"}}
		},
		"broker":         func(m *extensions.Manifest) { m.HTTPBroker = &extensions.HTTPBrokerDeclaration{} },
		"sensitive":      func(m *extensions.Manifest) { m.SensitiveData = true },
		"limits":         func(m *extensions.Manifest) { m.Limits.TimeoutSeconds = 30 },
		"partial limits": func(m *extensions.Manifest) { m.Limits = extensions.Limits{TimeoutSeconds: 1} },
		"distribution":   func(m *extensions.Manifest) { m.Distribution = "server-wasi" },
	} {
		manifest := valid
		change(&manifest)
		if extensions.ValidateManifest(manifest) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestServerManifestsRejectAClientDistribution(t *testing.T) {
	manifest := extensions.Manifest{ID: "app.velvetproject.example", Name: "Example", Version: "1.0.0",
		ContractRange: extensions.ContractVersion, Executable: "example.wasm", Distribution: extensions.DistributionClientPlugin,
		Limits: extensions.Limits{TimeoutSeconds: 10, MaxConcurrentTasks: 1, MaxResponseBytes: 1 << 20}}
	if extensions.ValidateManifest(manifest) == nil {
		t.Fatal("a wasm manifest with a client distribution was accepted")
	}
	manifest.Distribution = ""
	if err := extensions.ValidateManifest(manifest); err != nil {
		t.Fatalf("plain server manifest: %v", err)
	}
}

var official = extensions.OfficialOrigin("official",
	"https://github.com/Velvet-Project/velvet-plugins/.github/workflows/release.yml@refs/tags/v0.1.0")

// clientPackage verifies a client plugin package built from options.
func clientPackage(t *testing.T, id, version string, options clientbundletest.Options) (extensions.Manifest, []byte, string) {
	t.Helper()
	manifest, bundle, digest, err := extensions.VerifyPackage(
		clientbundletest.Package(t, id, version, clientbundletest.Bundle(t, options)))
	if err != nil {
		t.Fatalf("verify %s: %v", id, err)
	}
	return manifest, bundle, digest
}

// installHub installs a client plugin package built from options.
func installHub(t *testing.T, registry *extensions.Registry, origin extensions.Origin, id string,
	options clientbundletest.Options) extensions.Installation {
	t.Helper()
	manifest, bundle, digest := clientPackage(t, id, "0.1.0", options)
	item, err := registry.Install(context.Background(), origin, manifest, bundle, digest)
	if err != nil {
		t.Fatalf("install %s: %v", id, err)
	}
	return item
}

func newClientRegistry(t *testing.T) *extensions.Registry {
	t.Helper()
	registry, err := extensions.NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return registry
}

func clientState(t *testing.T, registry *extensions.Registry, id string) extensions.State {
	t.Helper()
	return clientItem(t, registry, id).State
}

func clientItem(t *testing.T, registry *extensions.Registry, id string) extensions.Installation {
	t.Helper()
	items, err := registry.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		if item.Manifest.ID == id {
			return item
		}
	}
	t.Fatalf("%s is not installed", id)
	return extensions.Installation{}
}

func TestClientPluginInstallRefusesEveryOriginButOfficialSigned(t *testing.T) {
	ctx := context.Background()
	for name, origin := range map[string]extensions.Origin{
		"upload":      extensions.ThirdPartyOrigin(extensions.UploadSourceID),
		"third party": extensions.ThirdPartyOrigin("other"),
		"bundled":     extensions.BundledOrigin(),
		"inferred":    {SourceID: "official", Kind: extensions.OriginOfficial, Inferred: true},
	} {
		registry := newClientRegistry(t)
		manifest, bundle, digest := clientPackage(t, hubID, "0.1.0", clientbundletest.Options{})
		if _, err := registry.Install(ctx, origin, manifest, bundle, digest); !errors.Is(err, extensions.ErrClientPluginOrigin) {
			t.Errorf("%s: install err = %v", name, err)
		}
		if items, err := registry.List(ctx); err != nil || len(items) != 0 {
			t.Errorf("%s: installed %d, %v", name, len(items), err)
		}
	}
	registry := newClientRegistry(t)
	item := installHub(t, registry, official, hubID, clientbundletest.Options{})
	want := extensions.Limits{TimeoutSeconds: 1, MaxConcurrentTasks: 1, MaxResponseBytes: 1024}
	if item.State != extensions.StateAwaitingReview || item.Manifest.Limits != want {
		t.Fatalf("official install: %s %#v", item.State, item.Manifest.Limits)
	}
	enabled, err := registry.Approve(ctx, hubID, item.Digest, nil)
	if err != nil || enabled.State != extensions.StateEnabled {
		t.Fatalf("approve: %s %v", enabled.State, err)
	}
}

func TestClientPluginSlugBelongsToOneEnabledPlugin(t *testing.T) {
	ctx := context.Background()
	const twoID = "app.velvetproject.webxr-hub-two"
	registry := newClientRegistry(t)
	first := installHub(t, registry, official, hubID, clientbundletest.Options{})
	if _, err := registry.Approve(ctx, hubID, first.Digest, nil); err != nil {
		t.Fatal(err)
	}
	second := installHub(t, registry, official, twoID, clientbundletest.Options{Slug: "vr-hub"})
	if _, err := registry.Approve(ctx, twoID, second.Digest, nil); !errors.Is(err, extensions.ErrClientPluginSlugTaken) {
		t.Fatalf("approve clash: %v", err)
	}
	if state := clientState(t, registry, twoID); state != extensions.StateDisabled {
		t.Fatalf("clashing plugin is %s", state)
	}
	if _, err := registry.Disable(ctx, hubID); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Enable(ctx, twoID); err != nil {
		t.Fatalf("enable second: %v", err)
	}
	if _, err := registry.Enable(ctx, hubID); !errors.Is(err, extensions.ErrClientPluginSlugTaken) {
		t.Fatalf("enable first: %v", err)
	}
	if state := clientState(t, registry, hubID); state != extensions.StateDisabled {
		t.Fatalf("first plugin is %s", state)
	}
}

func TestClientPluginWithAnUnsupportedAPIVersionStaysDisabled(t *testing.T) {
	ctx := context.Background()
	registry := newClientRegistry(t)
	item := installHub(t, registry, official, hubID, clientbundletest.Options{APIVersion: "v2"})
	if _, err := registry.Approve(ctx, hubID, item.Digest, nil); !errors.Is(err, extensions.ErrClientPluginAPIUnsupported) {
		t.Fatalf("approve: %v", err)
	}
	if state := clientState(t, registry, hubID); state != extensions.StateDisabled {
		t.Fatalf("state %s", state)
	}
	if _, err := registry.Enable(ctx, hubID); !errors.Is(err, extensions.ErrClientPluginAPIUnsupported) {
		t.Fatalf("enable: %v", err)
	}
}

func TestClientPluginUpdatesRefuseUnsignedOrigins(t *testing.T) {
	ctx := context.Background()
	registry := newClientRegistry(t)
	item := installHub(t, registry, official, hubID, clientbundletest.Options{})
	if _, err := registry.Approve(ctx, hubID, item.Digest, nil); err != nil {
		t.Fatal(err)
	}
	manifest, bundle, digest := clientPackage(t, hubID, "0.2.0", clientbundletest.Options{})
	for name, origin := range map[string]extensions.Origin{
		"bundled":     extensions.BundledOrigin(),
		"third party": extensions.ThirdPartyOrigin("other"),
		"upload":      extensions.ThirdPartyOrigin(extensions.UploadSourceID),
	} {
		if _, err := registry.Upgrade(ctx, origin, manifest, bundle, digest); !errors.Is(err, extensions.ErrClientPluginOrigin) {
			t.Errorf("%s upgrade: %v", name, err)
		}
		if _, err := registry.StageUpdate(ctx, origin, manifest, bundle, digest); !errors.Is(err, extensions.ErrClientPluginOrigin) {
			t.Errorf("%s stage: %v", name, err)
		}
		if _, err := registry.ApplyUpdate(ctx, origin, manifest, bundle, digest, nil); !errors.Is(err, extensions.ErrClientPluginOrigin) {
			t.Errorf("%s apply: %v", name, err)
		}
	}
	items, err := registry.List(ctx)
	if err != nil || len(items) != 1 {
		t.Fatalf("list: %d %v", len(items), err)
	}
	if got := items[0]; got.Digest != item.Digest || got.State != extensions.StateEnabled || got.PendingUpdate != nil ||
		got.UpdateInProgress != nil || got.UpdateFailure != nil {
		t.Fatalf("installation changed: %#v", got)
	}
}

func TestClientPluginUpdateThatCouldNotBeEnabledReplacesNothing(t *testing.T) {
	ctx := context.Background()
	const twoID = "app.velvetproject.webxr-hub-two"
	for name, test := range map[string]struct {
		options clientbundletest.Options
		want    error
	}{
		"unsupported API": {clientbundletest.Options{APIVersion: "v2"}, extensions.ErrClientPluginAPIUnsupported},
		"slug taken":      {clientbundletest.Options{Slug: "other-hub"}, extensions.ErrClientPluginSlugTaken},
	} {
		registry := newClientRegistry(t)
		item := approvedHub(t, registry)
		other := installHub(t, registry, official, twoID, clientbundletest.Options{Slug: "other-hub"})
		if _, err := registry.Approve(ctx, twoID, other.Digest, nil); err != nil {
			t.Fatal(err)
		}
		manifest, bundle, digest := clientPackage(t, hubID, "0.2.0", test.options)
		_, err := registry.ApplyUpdate(ctx, official, manifest, bundle, digest, nil)
		if !errors.Is(err, test.want) || errors.Is(err, extensions.ErrUpdateFailed) {
			t.Errorf("%s: apply err = %v", name, err)
		}
		got := clientItem(t, registry, hubID)
		if got.Digest != item.Digest || got.State != extensions.StateEnabled || got.UpdateFailure != nil ||
			got.UpdateInProgress != nil || got.PendingUpdate != nil {
			t.Errorf("%s: installation changed: %#v", name, got)
		}
		plugins, err := registry.ClientPlugins(ctx)
		if err != nil || len(plugins) != 2 || plugins[0].ID != hubID || plugins[0].Digest != item.Digest {
			t.Errorf("%s: listing: %v %v", name, plugins, err)
		}
	}
}

func TestClientPluginUpdateOfADisabledPluginMayShareASlug(t *testing.T) {
	ctx := context.Background()
	const twoID = "app.velvetproject.webxr-hub-two"
	registry := newClientRegistry(t)
	approvedHub(t, registry)
	if _, err := registry.Disable(ctx, hubID); err != nil {
		t.Fatal(err)
	}
	other := installHub(t, registry, official, twoID, clientbundletest.Options{Slug: "other-hub"})
	if _, err := registry.Approve(ctx, twoID, other.Digest, nil); err != nil {
		t.Fatal(err)
	}
	manifest, bundle, digest := clientPackage(t, hubID, "0.2.0", clientbundletest.Options{Slug: "other-hub"})
	if _, err := registry.ApplyUpdate(ctx, official, manifest, bundle, digest, nil); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if got := clientItem(t, registry, hubID); got.Digest != digest || got.State != extensions.StateDisabled ||
		got.UpdateFailure != nil {
		t.Fatalf("installation: %#v", got)
	}
	if _, err := registry.Enable(ctx, hubID); !errors.Is(err, extensions.ErrClientPluginSlugTaken) {
		t.Fatalf("enable: %v", err)
	}
}

func TestClientPluginNeverReachesTheRunner(t *testing.T) {
	ctx := context.Background()
	registry := newClientRegistry(t)
	item := installHub(t, registry, official, hubID, clientbundletest.Options{})
	if _, err := registry.Approve(ctx, hubID, item.Digest, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.InvokeCapability(ctx, hubID, "route", "/x", extensions.Invocation{}); !errors.Is(err, extensions.ErrNotFound) {
		t.Fatalf("invoke: %v", err)
	}
}

func TestClientPluginBackupPackageDoesNotRestore(t *testing.T) {
	ctx := context.Background()
	registry := newClientRegistry(t)
	item := installHub(t, registry, official, hubID, clientbundletest.Options{})
	if _, err := registry.Approve(ctx, hubID, item.Digest, nil); err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	if err := registry.ExportBackupPackage(ctx, hubID, &archive); err != nil {
		t.Fatal(err)
	}
	target := newClientRegistry(t)
	if err := target.RestoreBackupPackage(ctx, bytes.NewReader(archive.Bytes())); !errors.Is(err, extensions.ErrClientPluginOrigin) {
		t.Fatalf("restore: %v", err)
	}
	if items, err := target.List(ctx); err != nil || len(items) != 0 {
		t.Fatalf("restored %d, %v", len(items), err)
	}
}

func TestClientPluginEnableChecksTheRecordedOriginAgain(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	registry, err := extensions.NewRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	item := installHub(t, registry, official, hubID, clientbundletest.Options{})
	if _, err := registry.Approve(ctx, hubID, item.Digest, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Disable(ctx, hubID); err != nil {
		t.Fatal(err)
	}
	// An installation recorded before origins existed reads back as an inferred, unsigned origin.
	path := filepath.Join(root, "registry.json")
	payload, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var items []map[string]any
	if err := json.Unmarshal(payload, &items); err != nil {
		t.Fatal(err)
	}
	delete(items[0], "origin")
	if payload, err = json.Marshal(items); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Enable(ctx, hubID); !errors.Is(err, extensions.ErrClientPluginOrigin) {
		t.Fatalf("enable: %v", err)
	}
	if state := clientState(t, registry, hubID); state != extensions.StateDisabled {
		t.Fatalf("state %s", state)
	}
}

func fileSum(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

func approvedHub(t *testing.T, registry *extensions.Registry) extensions.Installation {
	t.Helper()
	item := installHub(t, registry, official, hubID, clientbundletest.Options{})
	if _, err := registry.Approve(context.Background(), hubID, item.Digest, nil); err != nil {
		t.Fatal(err)
	}
	return item
}

func requireFilesFound(t *testing.T, registry *extensions.Registry, plugin extensions.ClientPlugin) {
	t.Helper()
	for _, file := range plugin.Manifest.Files {
		body, got, err := registry.ClientPluginFile(context.Background(), plugin.ID, file.SHA256)
		if err != nil || got != file || fileSum(body) != file.SHA256 {
			t.Fatalf("file %s: %v", file.Path, err)
		}
	}
}

func requireNoFiles(t *testing.T, registry *extensions.Registry, plugin extensions.ClientPlugin) {
	t.Helper()
	for _, file := range plugin.Manifest.Files {
		if _, _, err := registry.ClientPluginFile(context.Background(), plugin.ID, file.SHA256); !errors.Is(err, extensions.ErrNotFound) {
			t.Fatalf("file %s: %v", file.Path, err)
		}
	}
}

func TestClientPluginsListEnabledOfficialPluginsAndServeTheirFiles(t *testing.T) {
	ctx := context.Background()
	registry := newClientRegistry(t)
	item := installHub(t, registry, official, hubID, clientbundletest.Options{})
	if plugins, err := registry.ClientPlugins(ctx); err != nil || len(plugins) != 0 {
		t.Fatalf("before approve: %v %v", plugins, err)
	}
	if _, err := registry.Approve(ctx, hubID, item.Digest, nil); err != nil {
		t.Fatal(err)
	}
	plugins, err := registry.ClientPlugins(ctx)
	if err != nil || len(plugins) != 1 {
		t.Fatalf("after approve: %v %v", plugins, err)
	}
	plugin := plugins[0]
	if plugin.ID != hubID || plugin.Digest != item.Digest || plugin.Version != "0.1.0" || plugin.Name == "" ||
		plugin.Manifest.Slug != "vr-hub" || len(plugin.Manifest.Files) != 2 {
		t.Fatalf("plugin: %#v", plugin)
	}
	requireFilesFound(t, registry, plugin)
	if _, _, err := registry.ClientPluginFile(ctx, hubID, strings.Repeat("0", 64)); !errors.Is(err, extensions.ErrNotFound) {
		t.Fatalf("unknown hash: %v", err)
	}
	if _, _, err := registry.ClientPluginFile(ctx, "app.velvetproject.other", plugin.Manifest.Files[0].SHA256); !errors.Is(err, extensions.ErrNotFound) {
		t.Fatalf("unknown id: %v", err)
	}
	if _, err := registry.Disable(ctx, hubID); err != nil {
		t.Fatal(err)
	}
	if listed, err := registry.ClientPlugins(ctx); err != nil || len(listed) != 0 {
		t.Fatalf("after disable: %v %v", listed, err)
	}
	requireNoFiles(t, registry, plugin)
	if _, err := registry.Enable(ctx, hubID); err != nil {
		t.Fatal(err)
	}
	if listed, err := registry.ClientPlugins(ctx); err != nil || len(listed) != 1 {
		t.Fatalf("after enable: %v %v", listed, err)
	}
	requireFilesFound(t, registry, plugin)
	if err := registry.Uninstall(ctx, hubID, false); err != nil {
		t.Fatal(err)
	}
	if listed, err := registry.ClientPlugins(ctx); err != nil || len(listed) != 0 {
		t.Fatalf("after uninstall: %v %v", listed, err)
	}
	requireNoFiles(t, registry, plugin)
}

func TestClientPluginUpgradeServesNothingUntilApproved(t *testing.T) {
	ctx := context.Background()
	registry := newClientRegistry(t)
	approvedHub(t, registry)
	before, err := registry.ClientPlugins(ctx)
	if err != nil || len(before) != 1 {
		t.Fatalf("before: %v %v", before, err)
	}
	files := map[string][]byte{
		"index.html": []byte(`<!doctype html><title>Hub</title><script type="module" src="app.js"></script>`),
		"app.js":     []byte(`export const v = 2;`)}
	manifest, bundle, digest := clientPackage(t, hubID, "0.2.0", clientbundletest.Options{Files: files})
	upgraded, err := registry.Upgrade(ctx, official, manifest, bundle, digest)
	if err != nil || upgraded.State != extensions.StateAwaitingReview {
		t.Fatalf("upgrade: %s %v", upgraded.State, err)
	}
	if listed, err := registry.ClientPlugins(ctx); err != nil || len(listed) != 0 {
		t.Fatalf("awaiting review: %v %v", listed, err)
	}
	if _, err := registry.Approve(ctx, hubID, digest, nil); err != nil {
		t.Fatal(err)
	}
	after, err := registry.ClientPlugins(ctx)
	if err != nil || len(after) != 1 || after[0].Digest != digest || after[0].Version != "0.2.0" {
		t.Fatalf("after approve: %v %v", after, err)
	}
	requireFilesFound(t, registry, after[0])
	changed := 0
	for _, file := range before[0].Manifest.Files {
		if _, _, err := registry.ClientPluginFile(ctx, hubID, file.SHA256); errors.Is(err, extensions.ErrNotFound) {
			changed++
		}
	}
	if changed != 1 {
		t.Fatalf("%d old hashes are gone, want 1 (app.js)", changed)
	}
}

// tamperRegistry edits registry.json items in place.
func tamperRegistry(t *testing.T, root string, edit func(items []map[string]any)) {
	t.Helper()
	path := filepath.Join(root, "registry.json")
	payload, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var items []map[string]any
	if err := json.Unmarshal(payload, &items); err != nil {
		t.Fatal(err)
	}
	edit(items)
	if payload, err = json.Marshal(items); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, payload, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestClientPluginsNeverListTwoWithOneSlug(t *testing.T) {
	ctx := context.Background()
	const twoID = "app.velvetproject.webxr-hub-two"
	root := t.TempDir()
	registry, err := extensions.NewRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	approvedHub(t, registry)
	installHub(t, registry, official, twoID, clientbundletest.Options{Slug: "vr-hub"})
	// Two enabled plugins sharing a slug cannot be reached through the API, so edit the registry.
	tamperRegistry(t, root, func(items []map[string]any) {
		for _, item := range items {
			item["state"] = "enabled"
		}
	})
	plugins, err := registry.ClientPlugins(ctx)
	if err != nil || len(plugins) != 1 || plugins[0].ID != hubID {
		t.Fatalf("listing: %v %v", plugins, err)
	}
	if _, _, err := registry.ClientPluginFile(ctx, twoID, plugins[0].Manifest.Files[0].SHA256); !errors.Is(err, extensions.ErrNotFound) {
		t.Fatalf("dropped plugin served a file: %v", err)
	}
}

// removePackage deletes the stored package of a digest.
func removePackage(t *testing.T, root, digest string) {
	t.Helper()
	found := false
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err == nil && entry.IsDir() && entry.Name() == digest && filepath.Base(filepath.Dir(path)) == "package" {
			found = true
			if err := os.Chmod(path, 0o700); err != nil {
				return err
			}
			if err := os.RemoveAll(path); err != nil {
				return err
			}
			return filepath.SkipDir
		}
		return err
	})
	if err != nil || !found {
		t.Fatalf("remove package: %v found=%v", err, found)
	}
}

func TestClientPluginEnableFailsClosedWhenAnotherBundleCannotBeRead(t *testing.T) {
	ctx := context.Background()
	const twoID = "app.velvetproject.webxr-hub-two"
	root := t.TempDir()
	registry, err := extensions.NewRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	first := approvedHub(t, registry)
	second := installHub(t, registry, official, twoID, clientbundletest.Options{Slug: "vr-hub"})
	// A fresh registry has an empty bundle cache, so the first plugin's bundle is read from disk.
	fresh, err := extensions.NewRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	removePackage(t, root, first.Digest)
	_, err = fresh.Approve(ctx, twoID, second.Digest, nil)
	if err == nil || errors.Is(err, extensions.ErrClientPluginSlugTaken) {
		t.Fatalf("approve: %v", err)
	}
	if state := clientState(t, fresh, twoID); state == extensions.StateEnabled {
		t.Fatal("second plugin enabled although the first plugin's bundle could not be read")
	}
}

func TestClientPluginEnableSkipsAnotherPluginWhoseBundleIsCorrupt(t *testing.T) {
	ctx := context.Background()
	const twoID = "app.velvetproject.webxr-hub-two"
	root := t.TempDir()
	registry, err := extensions.NewRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	first := approvedHub(t, registry)
	second := installHub(t, registry, official, twoID, clientbundletest.Options{Slug: "vr-hub"})
	fresh, err := extensions.NewRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	corruptPackage(t, root, first.Digest)
	if _, err := fresh.Approve(ctx, twoID, second.Digest, nil); err != nil {
		t.Fatalf("approve: %v", err)
	}
	if plugins, err := fresh.ClientPlugins(ctx); err != nil || len(plugins) != 1 || plugins[0].ID != twoID {
		t.Fatalf("listing: %v %v", plugins, err)
	}
}

// corruptPackage flips a byte of a stored bundle.
func corruptPackage(t *testing.T, root, digest string) {
	t.Helper()
	found := false
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() || filepath.Base(filepath.Dir(path)) != digest {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		data[len(data)-1] ^= 0xff
		found = true
		if err := os.Chmod(path, 0o600); err != nil {
			return err
		}
		return os.WriteFile(path, data, 0o600)
	})
	if err != nil || !found {
		t.Fatalf("corrupt package: %v found=%v", err, found)
	}
}
