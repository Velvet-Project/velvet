package metadata_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/metadata"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// These pin the run's provider steps that the plugin parity and stash-box
// suites leave implicit.

func TestRunGalleryPullFindsThePerformerByItsStashBoxPerformerAlias(t *testing.T) {
	for name, test := range map[string]struct {
		endpoint string
		alias    string
		pulled   bool
	}{
		"endpoint host":            {endpoint: "https://stashdb.org/graphql", alias: "stash-box:stashdb.org:performer", pulled: true},
		"endpoint host any case":   {endpoint: "https://StashDB.org/graphql", alias: "stash-box:stashdb.org:performer", pulled: true},
		"another stash-box's host": {endpoint: "https://stashdb.org/graphql", alias: "stash-box:fansdb.cc:performer"},
		"not a performer alias":    {endpoint: "https://stashdb.org/graphql", alias: "stash-box:stashdb.org:scene"},
	} {
		t.Run(name, func(t *testing.T) {
			plugins := recordedStashBox(t, "performer-merged-identity-with-images")
			repository := stashBoxPluginRepository(catalogEntity("performer-1", storage.CatalogEntityPerformer, "Local name",
				storage.CatalogEntityAlias{Namespace: test.alias, ExternalID: "new-id"}),
				"external_alias", "name", "aliases", "images", "performer_image_set")
			// The provider key names no alias, so only the stash-box
			// performer alias can identify the performer.
			repository.provider.Key, repository.provider.Endpoint = "box", test.endpoint
			repository.provider.ImageHosts = []string{"images.stashdb.org"}
			approvedHosts(&repository.provider, "stashdb.org", "images.stashdb.org")
			service := metadata.New(repository, metadata.Config{HTTPClient: imageResponses(http.StatusOK), Secrets: secretResolverStub{},
				Plugins: plugins, ImageRoot: t.TempDir(), RuntimeRoot: t.TempDir(), MaxImageBytes: 1024, ImageImportsEnabled: true})
			_, err := service.RunWithOptions(context.Background(), "provider-1", "performer-1", "operator",
				metadata.RunOptions{PullGalleries: true})
			if !test.pulled {
				if !errors.Is(err, storage.ErrMetadataProviderInvalid) || len(plugins.calls) != 0 {
					t.Fatalf("an unidentified performer started a gallery pull: %v (%d calls)", err, len(plugins.calls))
				}
				return
			}
			// The recorded claims name the stashdb namespace, not this
			// provider's key, so only the request is pinned here.
			if len(plugins.calls) != 1 || plugins.calls[0].Request.Entity.ExternalID != "new-id" {
				t.Fatalf("the stash-box performer alias did not identify the pull: %v %#v", err, plugins.calls)
			}
		})
	}
}

func TestRunGalleryPullIgnoresTheStashBoxPerformerAliasWhenTheProviderKeyMatches(t *testing.T) {
	plugins := recordedStashBox(t, "performer-merged-identity-with-images")
	repository := stashBoxPluginRepository(catalogEntity("performer-1", storage.CatalogEntityPerformer, "Local name",
		storage.CatalogEntityAlias{Namespace: "stash-box:stashdb.org:performer", ExternalID: "other-id"},
		storage.CatalogEntityAlias{Namespace: "stashdb", ExternalID: "new-id"}),
		"external_alias", "name", "aliases", "images", "performer_image_set")
	repository.provider.ImageHosts = []string{"images.stashdb.org"}
	approvedHosts(&repository.provider, "stashdb.org", "images.stashdb.org")
	service := metadata.New(repository, metadata.Config{HTTPClient: imageResponses(http.StatusOK), Secrets: secretResolverStub{},
		Plugins: plugins, ImageRoot: t.TempDir(), RuntimeRoot: t.TempDir(), MaxImageBytes: 1024, ImageImportsEnabled: true})
	if _, err := service.RunWithOptions(context.Background(), "provider-1", "performer-1", "operator",
		metadata.RunOptions{PullGalleries: true}); err != nil || len(plugins.calls) != 1 ||
		plugins.calls[0].Request.Entity.ExternalID != "new-id" {
		t.Fatalf("the provider key alias did not win: %v %#v", err, plugins.calls)
	}
}

func TestRunSendsSceneMatchHintsOnlyForStashBoxScenes(t *testing.T) {
	const stashID = "00000000-0000-4000-8000-000000000133"
	repository := pluginRepository()
	repository.entity.Aliases = nil
	repository.matchPaths = []string{"Virtual Taboo/It Tastes So Good {stashdb-" + stashID + "}/Amazing.Scene.2160p.mp4"}
	repository.sceneStudios = []storage.CatalogEntity{{ID: "studio-1", Kind: storage.CatalogEntityStudio, Name: "Linked Studio"}}
	plugins := readyPlugin()
	plugins.result = extensions.MetadataProviderResult{Outcome: extensions.MetadataOutcomeNoMatch}
	service := metadata.New(repository, metadata.Config{Secrets: secretResolverStub{value: "row-secret"}, Plugins: plugins})
	_, _ = service.Run(context.Background(), "provider-1", "scene-1", "operator-1")
	if len(plugins.calls) != 1 {
		t.Fatalf("plugin was invoked %d times", len(plugins.calls))
	}
	if request := plugins.calls[0].Request.Entity; request.ExternalID != "" || len(request.TitleHints) != 0 ||
		len(request.StudioHints) != 0 {
		t.Fatalf("a provider without stash-box scene matching received scene hints: %#v", request)
	}
}

func TestRunWithoutAPluginRuntimeFailsBeforeTMDBEligibility(t *testing.T) {
	repository := pluginRepository()
	repository.sceneContentType = "film"
	repository.provider.Key, repository.provider.PluginID = "tmdb", storage.MetadataTMDBPluginID
	repository.provider.ContentProfile = storage.MetadataContentProfileAdult
	service := metadata.New(repository, metadata.Config{Secrets: secretResolverStub{value: "token"}})
	_, err := service.Run(context.Background(), "provider-1", "scene-1", "operator-1")
	if !errors.Is(err, metadata.ErrPluginUnavailable) || errors.Is(err, metadata.ErrContentIneligible) {
		t.Fatalf("an ineligible TMDB provider without a plugin runtime: %v", err)
	}
	if code, ok := metadata.FailureCode(err); !ok || code != "plugin_unavailable" {
		t.Fatalf("failure code %q (%v)", code, ok)
	}
	accepted := time.Now().UTC()
	repository.provider.ContentProfile, repository.provider.TermsAcceptedAt = storage.MetadataContentProfileGeneral, &accepted
	plugins := readyPlugin()
	plugins.status.ID = storage.MetadataTMDBPluginID
	service = metadata.New(repository, metadata.Config{Secrets: secretResolverStub{value: "token"}, Plugins: plugins})
	repository.provider.TermsAcceptedAt = nil
	_, err = service.Run(context.Background(), "provider-1", "scene-1", "operator-1")
	if code, ok := metadata.FailureCode(err); !ok || code != "unsupported_definition" || len(plugins.calls) != 0 {
		t.Fatalf("failure code %q (%v), %d calls", code, ok, len(plugins.calls))
	}
}
