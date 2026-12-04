package extensions

import (
	"context"
	"errors"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/clientbundle/clientbundletest"
)

func TestClientPluginUpdateRacedForItsSlugFailsAtTheNewVersion(t *testing.T) {
	ctx := context.Background()
	const twoID = "app.velvetproject.webxr-hub-two"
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
	twoManifest, twoBundle, twoDigest, err := VerifyPackage(clientbundletest.Package(t, twoID, "0.1.0",
		clientbundletest.Bundle(t, clientbundletest.Options{Slug: "other-hub"})))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Install(ctx, cacheOfficial, twoManifest, twoBundle, twoDigest); err != nil {
		t.Fatal(err)
	}
	manifest, bundle, digest = verifiedCacheHub(t, "0.2.0", clientbundletest.Options{Slug: "other-hub"})
	// The other plugin takes the slug after the pre-check passed.
	atUpdatePoint(t, updatePoint(updateStepMarked), func() error {
		_, err := registry.Approve(ctx, twoID, twoDigest, nil)
		return err
	})
	_, err = registry.ApplyUpdate(ctx, cacheOfficial, manifest, bundle, digest, nil)
	if !errors.Is(err, ErrUpdateFailed) || !errors.Is(err, ErrClientPluginSlugTaken) {
		t.Fatalf("apply: %v", err)
	}
	items, err := registry.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := items[findInstallation(items, cacheHubID)]
	if got.Digest != digest || got.State != StateDisabled || !failedAtInstalledVersion(got) {
		t.Fatalf("installation: %#v", got)
	}
}
