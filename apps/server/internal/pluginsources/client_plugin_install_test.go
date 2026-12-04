package pluginsources_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/clientbundle/clientbundletest"
	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/pluginsign"
	"github.com/Velvet-Project/velvet-server/internal/pluginsign/signtest"
	"github.com/Velvet-Project/velvet-server/internal/pluginsources"
)

const hubID = "app.velvetproject.vr-hub"

type clientFixture struct {
	fixture
	registry *extensions.Registry
}

// newClientFixture builds a catalog whose installer is a real extension registry.
func newClientFixture(t *testing.T) clientFixture {
	t.Helper()
	registry, err := extensions.NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := fixture{fetcher: pluginsources.NewMemoryFetcher(), store: &memoryStore{}, authority: signtest.New(t)}
	f.catalog = pluginsources.NewCatalog(pluginsources.CatalogConfig{
		Policy: pluginsources.Config{OfficialURL: officialURL}, ServerVersion: "1.0.0",
		Sources: f.store, Fetcher: f.fetcher, Installer: registry,
		Signatures: f.authority.Verifier(t, pluginsign.OfficialIdentities...),
	})
	return clientFixture{fixture: f, registry: registry}
}

// publishClient serves a signed index offering one hubID version; signed false omits the bundle reference.
func publishClient(t *testing.T, f clientFixture, indexURL, version string, body []byte, signed bool) {
	t.Helper()
	base := indexURL[:strings.LastIndex(indexURL, "/")+1]
	entry := pluginsources.Version{Version: version, MinServerVersion: "0.9.0", URL: version + ".vpkg", SHA256: checksum(body),
		ReleasedAt: time.Date(2026, 10, 6, 0, 0, 0, 0, time.UTC)}
	if signed {
		f.authority.ServeSigned(t, f.fetcher, base+version+".vpkg", body)
		entry.SigstoreBundle = version + ".vpkg.sigstore.json"
	} else {
		f.fetcher.Serve(base+version+".vpkg", body)
	}
	index, err := json.Marshal(pluginsources.Index{SchemaVersion: "1", Name: "Test", Plugins: []pluginsources.Plugin{{
		ID: hubID, Name: "Velvet VR Hub", Description: "Test", Versions: []pluginsources.Version{entry}}}})
	if err != nil {
		t.Fatal(err)
	}
	f.authority.ServeSigned(t, f.fetcher, indexURL, index)
}

func installHub(f clientFixture, sourceID string) (extensions.Installation, error) {
	return f.catalog.Install(context.Background(), pluginsources.InstallRequest{SourceID: sourceID, ExtensionID: hubID, Version: "0.1.0"})
}

func TestClientPluginInstallsFromTheSignedOfficialSource(t *testing.T) {
	f := newClientFixture(t)
	ctx := context.Background()
	publishClient(t, f, officialURL, "0.1.0", clientbundletest.Package(t, hubID, "0.1.0", clientbundletest.Bundle(t, clientbundletest.Options{})), true)
	item, err := installHub(f, pluginsources.OfficialID)
	if err != nil {
		t.Fatal(err)
	}
	if item.State != extensions.StateAwaitingReview || item.Origin.Kind != extensions.OriginOfficial || item.Origin.Signer == "" {
		t.Fatalf("staged installation: %#v", item)
	}
	if _, err := f.registry.Approve(ctx, hubID, item.Digest, nil); err != nil {
		t.Fatal(err)
	}
	plugins, err := f.registry.ClientPlugins(ctx)
	if err != nil || len(plugins) != 1 || plugins[0].ID != hubID {
		t.Fatalf("client plugins: %#v %v", plugins, err)
	}
}

func TestClientPluginWithTamperedBundleIsRejected(t *testing.T) {
	f := newClientFixture(t)
	bundle := clientbundletest.Bundle(t, clientbundletest.Options{Corrupt: true})
	publishClient(t, f, officialURL, "0.1.0", clientbundletest.Package(t, hubID, "0.1.0", bundle), true)
	if _, err := installHub(f, pluginsources.OfficialID); !errors.Is(err, pluginsources.ErrPackageInvalid) {
		t.Fatalf("tampered bundle: %v", err)
	}
	if items, err := f.registry.List(context.Background()); err != nil || len(items) != 0 {
		t.Fatalf("tampered bundle was installed: %#v %v", items, err)
	}
}

func TestClientPluginFromAThirdPartySourceIsRejected(t *testing.T) {
	f := newClientFixture(t)
	ctx := context.Background()
	body := clientbundletest.Package(t, hubID, "0.1.0", clientbundletest.Bundle(t, clientbundletest.Options{}))
	publishClient(t, f, officialURL, "0.1.0", body, true)
	if _, err := f.catalog.Sources(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.AddPluginSource(ctx, "community", communityURL); err != nil {
		t.Fatal(err)
	}
	publishClient(t, f, communityURL, "0.1.0", body, true)
	_, err := installHub(f, "community")
	if !errors.Is(err, pluginsources.ErrInstaller) || !errors.Is(err, extensions.ErrClientPluginOrigin) {
		t.Fatalf("third-party client plugin: %v", err)
	}
	if items, err := f.registry.List(ctx); err != nil || len(items) != 0 {
		t.Fatalf("third-party client plugin was installed: %#v %v", items, err)
	}
}

func TestUnsignedOfficialClientPluginFailsClosed(t *testing.T) {
	f := newClientFixture(t)
	publishClient(t, f, officialURL, "0.1.0", clientbundletest.Package(t, hubID, "0.1.0", clientbundletest.Bundle(t, clientbundletest.Options{})), false)
	if _, err := installHub(f, pluginsources.OfficialID); !errors.Is(err, pluginsign.ErrMissingBundle) {
		t.Fatalf("unsigned official client plugin: %v", err)
	}
	if items, err := f.registry.List(context.Background()); err != nil || len(items) != 0 {
		t.Fatalf("unsigned client plugin was installed: %#v %v", items, err)
	}
}
