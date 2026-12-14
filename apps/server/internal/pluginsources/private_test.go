package pluginsources_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/pluginsources"
)

type privateFixture struct {
	*pluginsources.MemoryFetcher
	assets map[int64][]byte
}

func (f privateFixture) FetchPrivate(_ context.Context, id, limit int64) ([]byte, error) {
	b, ok := f.assets[id]
	if !ok || int64(len(b)) > limit {
		return nil, pluginsources.ErrInvalidSource
	}
	return b, nil
}

func TestPrivateFeed(t *testing.T) {
	ctx := context.Background()
	const id = "private.velvetproject.metadata.afdb"
	const asset = "metadata-afdb-0.0.1.vpkg"
	body := extensionPackage(t, id, "0.0.1")
	index := pluginsources.Index{SchemaVersion: "1", Name: "Private", Plugins: []pluginsources.Plugin{{ID: id, Name: "Example", Review: &pluginsources.Review{InReview: true}, Versions: []pluginsources.Version{{Version: "0.0.1", MinServerVersion: "0.0.0", URL: asset, SHA256: checksum(body), ReleasedAt: time.Now()}}}}}
	raw, err := json.Marshal(index)
	if err != nil {
		t.Fatal(err)
	}
	// Optional cross-repository smoke test with the actual packaged AFDB build.
	if dir := os.Getenv("VELVET_TEST_AFDB_DIR"); dir != "" {
		raw, err = os.ReadFile(filepath.Join(dir, "index.json"))
		if err != nil {
			t.Fatal(err)
		}
		body, err = os.ReadFile(filepath.Join(dir, asset))
		if err != nil {
			t.Fatal(err)
		}
	}
	f := privateFixture{pluginsources.NewMemoryFetcher(), map[int64][]byte{
		0: []byte(`{"tag_name":"private-123","assets":[{"name":"index.json","id":1},{"name":"metadata-afdb-0.0.1.vpkg","id":2}]}`), 1: raw, 2: body}}
	registry, err := extensions.NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := pluginsources.CatalogConfig{Policy: pluginsources.Config{OfficialURL: officialURL}, Sources: &memoryStore{}, Fetcher: f, Installer: registry, ServerVersion: "1.0.0"}
	sources, err := pluginsources.NewCatalog(cfg).Sources(ctx)
	if err != nil || len(sources) != 1 {
		t.Fatal(sources, err)
	}
	cfg.Policy.PrivateTokenFile = "/run/secrets/private"
	c := pluginsources.NewCatalog(cfg)
	sources, err = c.Sources(ctx)
	if err != nil || len(sources) != 2 || !sources[1].Private || sources[1].Official {
		t.Fatal(sources, err)
	}
	if err := c.RemoveSource(ctx, pluginsources.PrivateID); !errors.Is(err, pluginsources.ErrPrivate) {
		t.Fatal(err)
	}
	available, err := c.Available(ctx)
	if err != nil || len(available.Items) != 1 || !available.Items[0].Private || !available.Items[0].Review.InReview {
		t.Fatal(available, err)
	}
	request := pluginsources.InstallRequest{SourceID: pluginsources.PrivateID, ExtensionID: id, Version: "0.0.1"}
	f.assets[2] = []byte("modified")
	if _, err = c.Install(ctx, request); !errors.Is(err, pluginsources.ErrChecksum) {
		t.Fatal(err)
	}
	f.assets[2] = body
	m, wasm, digest, err := extensions.VerifyPackage(body)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = registry.Install(ctx, extensions.ThirdPartyOrigin("community"), m, wasm, digest); !errors.Is(err, extensions.ErrReservedID) {
		t.Fatal(err)
	}
	item, err := c.Install(ctx, request)
	if err != nil || item.State != extensions.StateAwaitingReview || item.Origin.FirstParty() || item.Origin.SourceID != pluginsources.PrivateID {
		t.Fatalf("%+v %v", item, err)
	}
	// A subsequent snapshot must offer an explicit update under the same private origin.
	if os.Getenv("VELVET_TEST_AFDB_DIR") == "" {
		next := extensionPackage(t, id, "0.0.2")
		index.Plugins[0].Versions[0].Version = "0.0.2"
		index.Plugins[0].Versions[0].SHA256 = checksum(next)
		f.assets[1], _ = json.Marshal(index)
		f.assets[2] = next
		offers, err := c.Available(ctx)
		if err != nil || len(offers.Items) != 1 || !offers.Items[0].UpdateAvailable {
			t.Fatal(offers, err)
		}
		request.Version = "0.0.2"
		update, err := c.Install(ctx, request)
		if err != nil || update.Manifest.Version != "0.0.2" || update.Origin.SourceID != pluginsources.PrivateID || update.State != extensions.StateAwaitingReview {
			t.Fatalf("update: %+v %v", update, err)
		}
	}
	for _, bad := range []string{"https://example.org/file.vpkg", "missing.vpkg", "../file.vpkg"} {
		index.Plugins[0].Versions[0].URL = bad
		f.assets[1], _ = json.Marshal(index)
		if _, err = c.Install(ctx, request); !errors.Is(err, pluginsources.ErrInvalidSource) {
			t.Fatal(bad, err)
		}
	}
}
