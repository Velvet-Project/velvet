package pluginsources_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/pluginsources"
)

const bundledPluginID = "app.velvetproject.metadata.tmdb"

// countingFetcher records every fetch so bundled operations can prove they
// stay off the network.
type countingFetcher struct {
	*pluginsources.MemoryFetcher
	calls atomic.Int32
}

func (fetcher *countingFetcher) Fetch(ctx context.Context, url string, limit int64) ([]byte, error) {
	fetcher.calls.Add(1)
	return fetcher.MemoryFetcher.Fetch(ctx, url, limit)
}

type bundleFixture struct {
	fixture
	dir     string
	counter *countingFetcher
}

// newBundleFixture builds a catalog whose bundle directory offers the TMDB
// plugin as recommended, and whose official source serves nothing, as on an
// offline first run.
func newBundleFixture(t *testing.T) bundleFixture {
	t.Helper()
	dir := t.TempDir()
	f := bundleFixture{dir: dir, counter: &countingFetcher{MemoryFetcher: pluginsources.NewMemoryFetcher()}}
	f.store, f.installer = &memoryStore{}, &recordingInstaller{}
	f.fetcher = f.counter.MemoryFetcher
	f.catalog = pluginsources.NewCatalog(pluginsources.CatalogConfig{
		Policy: pluginsources.Config{OfficialURL: officialURL, BundledDir: dir}, ServerVersion: "1.0.0",
		Sources: f.store, Fetcher: f.counter, Installer: f.installer,
	})
	body := extensionPackage(t, bundledPluginID, "0.1.0")
	f.writeBundle(t, map[string][]byte{"metadata-tmdb-0.1.0.vpkg": body}, "metadata-tmdb-0.1.0.vpkg", checksum(body))
	return f
}

// writeBundle writes packages and an index offering one version at url.
func (f bundleFixture) writeBundle(t *testing.T, files map[string][]byte, url, sha256 string) {
	t.Helper()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(f.dir, name), body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	index, err := json.Marshal(map[string]any{"schemaVersion": "1", "name": "Bundled", "plugins": []any{map[string]any{
		"id": bundledPluginID, "name": "TMDB Metadata", "description": "Test", "classification": "recommended",
		"permissions": []string{"user-data:store"},
		"versions": []any{map[string]any{"version": "0.1.0", "minServerVersion": "0.9.0", "url": url, "sha256": sha256,
			"releasedAt": "2026-10-10T00:00:00Z", "changelog": "Bundled"}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.dir, "index.json"), index, 0o644); err != nil {
		t.Fatal(err)
	}
}

func bundledRequest() pluginsources.InstallRequest {
	return pluginsources.InstallRequest{SourceID: pluginsources.BundledID, ExtensionID: bundledPluginID, Version: "0.1.0"}
}

func TestBundledSourceIsListedFirstAndIsReadOnly(t *testing.T) {
	f := newBundleFixture(t)
	ctx := context.Background()
	sources, err := f.catalog.Sources(ctx)
	if err != nil || len(sources) != 2 || sources[0].ID != pluginsources.BundledID || !sources[0].Bundled ||
		!sources[0].Enabled || sources[0].Official || sources[1].ID != pluginsources.OfficialID {
		t.Fatalf("bundled source listing: %#v %v", sources, err)
	}
	if _, err := f.catalog.SetSourceEnabled(ctx, pluginsources.BundledID, false); !errors.Is(err, pluginsources.ErrBundled) {
		t.Fatalf("bundled source was disabled: %v", err)
	}
	if err := f.catalog.RemoveSource(ctx, pluginsources.BundledID); !errors.Is(err, pluginsources.ErrBundled) {
		t.Fatalf("bundled source was removed: %v", err)
	}
	persisted, _ := f.store.ListPluginSources(ctx)
	for _, source := range persisted {
		if source.ID == pluginsources.BundledID {
			t.Fatalf("bundled source was persisted: %#v", persisted)
		}
	}
}

func TestNoBundledSourceWithoutABundleIndex(t *testing.T) {
	for name, dir := range map[string]string{"unset": "", "missing": filepath.Join(t.TempDir(), "absent"), "empty": t.TempDir()} {
		catalog := pluginsources.NewCatalog(pluginsources.CatalogConfig{
			Policy:  pluginsources.Config{OfficialURL: officialURL, BundledDir: dir},
			Sources: &memoryStore{}, Fetcher: pluginsources.NewMemoryFetcher(), Installer: &recordingInstaller{},
		})
		sources, err := catalog.Sources(context.Background())
		if err != nil || len(sources) != 1 || sources[0].ID != pluginsources.OfficialID {
			t.Errorf("%s bundle: %#v %v", name, sources, err)
		}
	}
}

func TestOfflineRemoteSourceDoesNotHideBundledPlugins(t *testing.T) {
	f := newBundleFixture(t)
	available, err := f.catalog.Available(context.Background())
	if err != nil {
		t.Fatalf("an unreachable remote source hid the bundled plugins: %v", err)
	}
	if len(available.Items) != 1 || available.Items[0].SourceID != pluginsources.BundledID ||
		available.Items[0].Classification != pluginsources.ClassificationRecommended {
		t.Fatalf("bundled plugin was not offered as recommended: %#v", available.Items)
	}
	if len(available.FailedSources) != 1 || available.FailedSources[0] != pluginsources.OfficialID {
		t.Fatalf("the unreachable source was not reported: %#v", available.FailedSources)
	}
}

func TestAvailableFailsWhenEveryEnabledSourceFails(t *testing.T) {
	f := newBundleFixture(t)
	if err := os.WriteFile(filepath.Join(f.dir, "index.json"), []byte(`{"schemaVersion":"2"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	var sourceErr *pluginsources.SourceError
	if _, err := f.catalog.Available(context.Background()); !errors.As(err, &sourceErr) {
		t.Fatalf("every source failed but the catalog succeeded: %v", err)
	}
}

func TestInstallFromBundleStagesWithoutNetwork(t *testing.T) {
	f := newBundleFixture(t)
	item, err := f.catalog.Install(context.Background(), bundledRequest())
	if err != nil || item.Manifest.ID != bundledPluginID || item.State != extensions.StateAwaitingReview {
		t.Fatalf("bundled install: %#v %v", item, err)
	}
	if calls := f.counter.calls.Load(); calls != 0 {
		t.Fatalf("bundled install fetched %d documents", calls)
	}
	if len(f.installer.actions) != 1 || f.installer.actions[0] != "install 0.1.0" {
		t.Fatalf("bundled install actions: %v", f.installer.actions)
	}
}

func TestInstallFromBundleRejectsChecksumMismatch(t *testing.T) {
	f := newBundleFixture(t)
	other := extensionPackage(t, bundledPluginID, "0.1.0")
	other = append(other, ' ')
	f.writeBundle(t, map[string][]byte{"metadata-tmdb-0.1.0.vpkg": other}, "metadata-tmdb-0.1.0.vpkg",
		checksum(extensionPackage(t, bundledPluginID, "0.1.0")))
	if _, err := f.catalog.Install(context.Background(), bundledRequest()); !errors.Is(err, pluginsources.ErrChecksum) ||
		len(f.installer.actions) != 0 {
		t.Fatalf("checksum mismatch: err=%v actions=%v", err, f.installer.actions)
	}
}

func TestBundleRejectsPackagePathsOutsideTheBundle(t *testing.T) {
	outside := t.TempDir()
	body := extensionPackage(t, bundledPluginID, "0.1.0")
	if err := os.WriteFile(filepath.Join(outside, "escape.vpkg"), body, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, url := range []string{"../escape.vpkg", filepath.Join(outside, "escape.vpkg"), "sub/escape.vpkg",
		"https://plugins.example.test/escape.vpkg", "file:///escape.vpkg", "./escape.vpkg", "linked.vpkg"} {
		f := newBundleFixture(t)
		if err := os.Symlink(filepath.Join(outside, "escape.vpkg"), filepath.Join(f.dir, "linked.vpkg")); err != nil {
			t.Fatal(err)
		}
		f.writeBundle(t, nil, url, checksum(body))
		if _, err := f.catalog.Install(context.Background(), bundledRequest()); err == nil || len(f.installer.actions) != 0 {
			t.Errorf("%s: package outside the bundle was staged: %v", url, err)
		}
		if f.counter.calls.Load() != 0 {
			t.Errorf("%s: bundled install fetched from the network", url)
		}
	}
}
