package extensions

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/clientbundle"
	"github.com/Velvet-Project/velvet-server/internal/clientbundle/clientbundletest"
)

const cacheHubID = "app.velvetproject.webxr-hub"

var cacheOfficial = OfficialOrigin("official",
	"https://github.com/Velvet-Project/velvet-plugins/.github/workflows/release.yml@refs/tags/v0.1.0")

func (registry *Registry) cachedBundles() int {
	registry.clientMu.Lock()
	defer registry.clientMu.Unlock()
	return len(registry.clientBundles)
}

func verifiedCacheHub(t *testing.T, version string, options clientbundletest.Options) (Manifest, []byte, string) {
	t.Helper()
	manifest, bundle, digest, err := VerifyPackage(clientbundletest.Package(t, cacheHubID, version, clientbundletest.Bundle(t, options)))
	if err != nil {
		t.Fatal(err)
	}
	return manifest, bundle, digest
}

func TestClientBundleCacheDropsDigestsThatAreNoLongerInstalled(t *testing.T) {
	ctx := context.Background()
	registry, err := NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	manifest, bundle, digest := verifiedCacheHub(t, "0.1.0", clientbundletest.Options{})
	if _, err := registry.Install(ctx, cacheOfficial, manifest, bundle, digest); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Approve(ctx, cacheHubID, digest, nil); err != nil {
		t.Fatal(err)
	}
	if plugins, err := registry.ClientPlugins(ctx); err != nil || len(plugins) != 1 || registry.cachedBundles() != 1 {
		t.Fatalf("listing: %v %v cached=%d", plugins, err, registry.cachedBundles())
	}
	manifest, bundle, digest = verifiedCacheHub(t, "0.2.0", clientbundletest.Options{Files: map[string][]byte{
		"index.html": []byte(`<!doctype html><script type="module" src="app.js"></script>`), "app.js": []byte(`export const v = 2;`)}})
	if _, err := registry.Upgrade(ctx, cacheOfficial, manifest, bundle, digest); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Approve(ctx, cacheHubID, digest, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.ClientPlugins(ctx); err != nil {
		t.Fatal(err)
	}
	if registry.cachedBundles() != 1 {
		t.Fatalf("cached %d bundles after the upgrade, want 1", registry.cachedBundles())
	}
	if err := registry.Uninstall(ctx, cacheHubID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.ClientPlugins(ctx); err != nil || registry.cachedBundles() != 0 {
		t.Fatalf("cached %d bundles after uninstall, %v", registry.cachedBundles(), err)
	}
}

func TestClientBundleCacheRemembersAFailedParse(t *testing.T) {
	ctx := context.Background()
	registry, err := NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	manifest, bundle, digest := verifiedCacheHub(t, "0.1.0", clientbundletest.Options{})
	if _, err := registry.Install(ctx, cacheOfficial, manifest, bundle, digest); err != nil {
		t.Fatal(err)
	}
	items, err := registry.List(ctx)
	if err != nil || len(items) != 1 {
		t.Fatal(err)
	}
	path := filepath.Join(registry.extensionRoot(cacheHubID), "package", digest, manifest.Executable)
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("not a bundle"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.clientBundle(items[0]); !errors.Is(err, clientbundle.ErrInvalid) {
		t.Fatalf("first parse: %v", err)
	}
	// With the file gone, only the cached failure can explain a parse error.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.clientBundle(items[0]); !errors.Is(err, clientbundle.ErrInvalid) {
		t.Fatalf("second call: %v", err)
	}
}

func TestClientBundleCacheIsSafeForConcurrentReads(t *testing.T) {
	ctx := context.Background()
	registry, err := NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	manifest, bundle, digest := verifiedCacheHub(t, "0.1.0", clientbundletest.Options{})
	if _, err := registry.Install(ctx, cacheOfficial, manifest, bundle, digest); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Approve(ctx, cacheHubID, digest, nil); err != nil {
		t.Fatal(err)
	}
	var group sync.WaitGroup
	for range 8 {
		group.Add(1)
		go func() {
			defer group.Done()
			plugins, err := registry.ClientPlugins(ctx)
			if err != nil || len(plugins) != 1 {
				t.Errorf("listing: %v %v", plugins, err)
				return
			}
			if _, _, err := registry.ClientPluginFile(ctx, cacheHubID, plugins[0].Manifest.Files[0].SHA256); err != nil {
				t.Errorf("file: %v", err)
			}
		}()
	}
	group.Wait()
}
