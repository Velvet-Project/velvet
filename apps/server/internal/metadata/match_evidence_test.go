package metadata_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/metadata"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// matchEvidenceRepository adds the processing read the evidence shows next to
// the run's request.
type matchEvidenceRepository struct {
	*providerRepositoryStub
}

func (matchEvidenceRepository) GetSceneProcessingStatus(context.Context, string, string) (storage.SceneProcessingStatus, error) {
	return storage.SceneProcessingStatus{}, nil
}

func (matchEvidenceRepository) SceneAliasDetails(context.Context, string) (storage.ProviderAliasDetails, error) {
	return storage.ProviderAliasDetails{Items: []storage.ProviderAliasDetail{}}, nil
}

// Match evidence is what a stash-box run would send: the same
// title and studio hints, built by the run's own
// request step.
func TestMatchEvidenceShowsTheHintsAStashBoxRunSends(t *testing.T) {
	for name, test := range map[string]struct {
		film       bool
		paths      []string
		studios    []storage.CatalogEntity
		durationMS int64
	}{
		"linked studio": {
			paths:   []string{"Folder Studio/Folder Studio - Local Title.mp4"},
			studios: []storage.CatalogEntity{{ID: "studio-1", Kind: storage.CatalogEntityStudio, Name: "Linked Studio"}},
		},
		"film title folder": {film: true, paths: []string{"A Film (2021) {tmdb-123}/movie.mp4"}},
		"folder studio": {
			paths: []string{"Folder Studio/Folder Studio - Local Title.mp4"},
		},
		"scene duration": {
			paths:      []string{"Folder Studio/Local Title 1m05s.mp4"},
			durationMS: 65_000,
		},
	} {
		t.Run(name, func(t *testing.T) {
			repository := stashBoxPluginRepository(catalogEntity("scene-1", "scene", "Local title"), "external_alias", "title")
			if test.film {
				repository.sceneContentType = "film"
			}
			repository.matchPaths, repository.sceneStudios, repository.sceneDurationMS = test.paths, test.studios, test.durationMS
			plugins := readyPlugin()
			plugins.status.ID = storage.MetadataStashBoxPluginID
			plugins.result = extensions.MetadataProviderResult{Outcome: extensions.MetadataOutcomeNoMatch}
			service := metadata.New(repository, metadata.Config{Secrets: secretResolverStub{value: "key"}, Plugins: plugins})
			_, _ = service.Run(context.Background(), "provider-1", "scene-1", "operator-1")
			if len(plugins.calls) != 1 {
				t.Fatalf("the run did not reach the provider: %d calls", len(plugins.calls))
			}
			sent := plugins.calls[0].Request.Entity

			evidence, err := metadata.NewMatchEvidence(matchEvidenceRepository{repository}).
				Scene(context.Background(), "library-1", "scene-1")
			if err != nil {
				t.Fatal(err)
			}
			if test.film && len(evidence.StudioHints) != 0 {
				t.Fatal("film folder became a studio")
			}
			if !slices.Equal(evidence.TitleHints, sent.TitleHints) || !slices.Equal(evidence.StudioHints, sent.StudioHints) {
				t.Fatalf("evidence hints %q / %q, the run sent %q / %q",
					evidence.TitleHints, evidence.StudioHints, sent.TitleHints, sent.StudioHints)
			}
		})
	}
}

func TestMatchEvidenceKeepsPathsSourceRelativeAndRedactsFingerprints(t *testing.T) {
	stashID := "00000000-0000-4000-8000-000000000133"
	repository := stashBoxPluginRepository(catalogEntity("scene-1", "scene", "Local title"))
	repository.matchPaths = []string{"\\Studio\\Title {stashdb-" + stashID + "}\\scene.mp4", "Studio/Title {stashdb-" + stashID + "}/scene.mp4", "/"}
	repository.fingerprints = []storage.MediaFingerprint{{BlobID: "blob-1", Algorithm: storage.FingerprintOSHash,
		AlgorithmVersion: storage.FingerprintOSHashVersion, Value: "0000000000020000", DurationMS: 60_000,
		ObservedAt: time.Date(2026, 11, 7, 0, 0, 0, 0, time.UTC)}}
	evidence, err := metadata.NewMatchEvidence(matchEvidenceRepository{repository}).
		Scene(context.Background(), "library-1", "scene-1")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(evidence.FolderPaths, []string{"Studio/Title {stashdb-" + stashID + "}/scene.mp4"}) ||
		!slices.Equal(evidence.PathStashDBIDs, []string{stashID}) {
		t.Fatalf("paths were not source-relative and deduplicated: %#v", evidence)
	}
	if len(evidence.Fingerprints) != 1 || evidence.Fingerprints[0].Algorithm != string(storage.FingerprintOSHash) ||
		evidence.Fingerprints[0].DurationMS != 60_000 || strings.Contains(strings.Join(evidence.FolderPaths, ""), "0000000000020000") {
		t.Fatalf("fingerprint evidence: %#v", evidence.Fingerprints)
	}
}

func TestMatchEvidenceRefusesASceneFromAnotherLibrary(t *testing.T) {
	repository := stashBoxPluginRepository(catalogEntity("scene-1", "scene", "Local title"))
	_, err := metadata.NewMatchEvidence(matchEvidenceRepository{repository}).
		Scene(context.Background(), "library-2", "scene-1")
	if !errors.Is(err, storage.ErrSceneNotFound) {
		t.Fatalf("another library's scene answered: %v", err)
	}
}
