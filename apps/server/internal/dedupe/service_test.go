package dedupe_test

import (
	"context"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/dedupe"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

type repositoryStub struct {
	signatures []storage.DedupeSceneSignature
	upserts    []storage.UpsertDedupeCandidateParams
}

func (repository *repositoryStub) ListDedupeSceneSignatures(context.Context, string, int) ([]storage.DedupeSceneSignature, error) {
	return repository.signatures, nil
}

func (repository *repositoryStub) UpsertDedupeCandidate(_ context.Context, params storage.UpsertDedupeCandidateParams) (storage.DedupeCandidate, error) {
	repository.upserts = append(repository.upserts, params)
	return storage.DedupeCandidate{ID: "candidate"}, nil
}

func TestDiscoveryDistinguishesExactRemuxAlternateEncodeAndLogicalMatches(t *testing.T) {
	repository := &repositoryStub{signatures: []storage.DedupeSceneSignature{
		{SceneID: "scene-a", LibraryID: "library", Title: "Feature Film", Renditions: []storage.DedupeRenditionSignature{
			{BlobID: "blob-exact", SHA256: "aaa", Container: "mp4", VideoCodec: "h264", AudioCodec: "aac", Width: 1920, Height: 1080, DurationMS: 60_000},
		}},
		{SceneID: "scene-b", LibraryID: "library", Title: "Exact replica", Renditions: []storage.DedupeRenditionSignature{
			{BlobID: "blob-exact", SHA256: "aaa", Container: "mp4", VideoCodec: "h264", AudioCodec: "aac", Width: 1920, Height: 1080, DurationMS: 60_000},
		}},
		{SceneID: "scene-c", LibraryID: "library", Title: "Feature Film", Renditions: []storage.DedupeRenditionSignature{
			{BlobID: "blob-remux", SHA256: "bbb", Container: "mkv", VideoCodec: "h264", AudioCodec: "aac", Width: 1920, Height: 1080, DurationMS: 60_200},
		}},
		{SceneID: "scene-d", LibraryID: "library", Title: "Feature Film", Renditions: []storage.DedupeRenditionSignature{
			{BlobID: "blob-encode", SHA256: "ccc", Container: "mp4", VideoCodec: "hevc", AudioCodec: "aac", Width: 3840, Height: 2160, DurationMS: 60_500},
		}},
		{SceneID: "scene-e", LibraryID: "library", Title: "Feature Film", Renditions: []storage.DedupeRenditionSignature{
			{BlobID: "blob-cut", SHA256: "ddd", Container: "mp4", VideoCodec: "hevc", AudioCodec: "aac", Width: 3840, Height: 2160, DurationMS: 90_000},
		}},
	}}
	result, err := dedupe.NewService(repository).Discover(context.Background(), "library", "operator")
	if err != nil || result.SceneCount != 5 || result.CandidateCount == 0 {
		t.Fatalf("discover dedupe candidates: %#v, %v", result, err)
	}
	found := map[storage.DedupeRelationship]bool{}
	for _, params := range repository.upserts {
		found[params.SuggestedRelationship] = true
	}
	for _, relationship := range []storage.DedupeRelationship{storage.DedupeRelationshipExactBytes,
		storage.DedupeRelationshipLikelyRemux, storage.DedupeRelationshipAlternateEncode,
		storage.DedupeRelationshipLogicalScene} {
		if !found[relationship] {
			t.Fatalf("discovery did not produce %q evidence: %#v", relationship, repository.upserts)
		}
	}
}

func TestDiscoveryUsesStashCompatiblePHashAsReviewEvidence(t *testing.T) {
	repository := &repositoryStub{signatures: []storage.DedupeSceneSignature{
		{SceneID: "scene-a", LibraryID: "library", Title: "Unrelated scanner title", Renditions: []storage.DedupeRenditionSignature{{
			BlobID: "blob-a", SHA256: "aaa", DurationMS: 60_000, PHashes: []storage.DedupePHash{
				{Version: storage.FingerprintPHashVersion, Value: "0123456789abcdef"}},
		}}},
		{SceneID: "scene-b", LibraryID: "library", Title: "Provider canonical title", Renditions: []storage.DedupeRenditionSignature{{
			BlobID: "blob-b", SHA256: "bbb", DurationMS: 60_500, PHashes: []storage.DedupePHash{
				{Version: storage.FingerprintPHashVersion, Value: "0123456789abcdef"}},
		}}},
	}}
	result, err := dedupe.NewService(repository).Discover(context.Background(), "library", "operator")
	if err != nil || result.CandidateCount != 1 || len(repository.upserts) != 1 {
		t.Fatalf("discover pHash candidate: %#v %#v %v", result, repository.upserts, err)
	}
	proposal := repository.upserts[0]
	if proposal.SuggestedRelationship != storage.DedupeRelationshipLogicalScene || len(proposal.Evidence) != 1 ||
		proposal.Evidence[0].Kind != storage.DedupeEvidencePerceptualVideo ||
		proposal.Evidence[0].Algorithm != string(storage.FingerprintStashVideoPHash) ||
		proposal.Evidence[0].AlgorithmVersion != storage.FingerprintPHashVersion {
		t.Fatalf("unexpected pHash evidence: %#v", proposal)
	}
}

// nextPHashVersion stands in for a future recipe; it is never shipped.
const nextPHashVersion = "stash-v9.99.0-transition-test-v2"

func TestDiscoveryComparesPHashesAtTheNewestRecipeBothRenditionsHave(t *testing.T) {
	oldValue, newValue := "0123456789abcdef", "fedcba9876543210"
	for name, test := range map[string]struct {
		left, right []storage.DedupePHash
		version     string
	}{
		"both renditions on the old recipe only": {
			left:    []storage.DedupePHash{{Version: storage.FingerprintPHashVersion, Value: oldValue}},
			right:   []storage.DedupePHash{{Version: storage.FingerprintPHashVersion, Value: oldValue}},
			version: storage.FingerprintPHashVersion},
		"one rendition backfilled, the other not yet": {
			left: []storage.DedupePHash{{Version: nextPHashVersion, Value: newValue},
				{Version: storage.FingerprintPHashVersion, Value: oldValue}},
			right:   []storage.DedupePHash{{Version: storage.FingerprintPHashVersion, Value: oldValue}},
			version: storage.FingerprintPHashVersion},
		"both renditions backfilled": {
			left: []storage.DedupePHash{{Version: nextPHashVersion, Value: newValue},
				{Version: storage.FingerprintPHashVersion, Value: oldValue}},
			right:   []storage.DedupePHash{{Version: nextPHashVersion, Value: newValue}},
			version: nextPHashVersion},
		"the newer recipe disagrees": {
			left: []storage.DedupePHash{{Version: nextPHashVersion, Value: newValue},
				{Version: storage.FingerprintPHashVersion, Value: oldValue}},
			right: []storage.DedupePHash{{Version: nextPHashVersion, Value: "1111111111111111"},
				{Version: storage.FingerprintPHashVersion, Value: oldValue}}},
		"equal values from different recipes": {
			left:  []storage.DedupePHash{{Version: nextPHashVersion, Value: oldValue}},
			right: []storage.DedupePHash{{Version: storage.FingerprintPHashVersion, Value: oldValue}}},
	} {
		t.Run(name, func(t *testing.T) {
			repository := &repositoryStub{signatures: []storage.DedupeSceneSignature{
				{SceneID: "scene-a", LibraryID: "library", Title: "Unrelated scanner title", Renditions: []storage.DedupeRenditionSignature{{
					BlobID: "blob-a", SHA256: "aaa", DurationMS: 60_000, PHashes: test.left}}},
				{SceneID: "scene-b", LibraryID: "library", Title: "Provider canonical title", Renditions: []storage.DedupeRenditionSignature{{
					BlobID: "blob-b", SHA256: "bbb", DurationMS: 60_500, PHashes: test.right}}},
			}}
			if _, err := dedupe.NewService(repository).Discover(context.Background(), "library", "operator"); err != nil {
				t.Fatalf("discover: %v", err)
			}
			if test.version == "" {
				if len(repository.upserts) != 0 {
					t.Fatalf("pHashes that do not match at a shared recipe proposed a candidate: %#v", repository.upserts)
				}
				return
			}
			if len(repository.upserts) != 1 || len(repository.upserts[0].Evidence) != 1 ||
				repository.upserts[0].Evidence[0].Kind != storage.DedupeEvidencePerceptualVideo ||
				repository.upserts[0].Evidence[0].AlgorithmVersion != test.version {
				t.Fatalf("pHash evidence = %#v, want one at %s", repository.upserts, test.version)
			}
		})
	}
}

func (r *repositoryStub) ListFilmSignatures(context.Context, string, int) ([]storage.DedupeSceneSignature, error) {
	return r.signatures, nil
}
func TestFilmVersionsAndCuts(t *testing.T) {
	for _, tc := range []struct {
		duration int64
		want     storage.DedupeRelationship
	}{{7200000, storage.DedupeRelationshipAlternateEncode}, {7320000, storage.DedupeRelationshipEdition}} {
		r := &repositoryStub{signatures: []storage.DedupeSceneSignature{
			{Film: true, SceneID: "a", Title: "A Film (4K)", Renditions: []storage.DedupeRenditionSignature{{BlobID: "a", Height: 2160, DurationMS: 7200000}}},
			{Film: true, SceneID: "b", Title: "A Film 1080p", Renditions: []storage.DedupeRenditionSignature{{BlobID: "b", Height: 1080, DurationMS: tc.duration}}}}}
		if _, err := dedupe.NewService(r).DiscoverFilms(context.Background(), "library", "operator"); err != nil || len(r.upserts) != 1 || r.upserts[0].SuggestedRelationship != tc.want {
			t.Fatalf("%v %#v", err, r.upserts)
		}
	}
}
