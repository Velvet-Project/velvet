package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	dedupeservice "github.com/Velvet-Project/velvet-server/internal/dedupe"
	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

type dedupeDiscoveryStub struct{ actor string }

func (service *dedupeDiscoveryStub) Discover(_ context.Context, libraryID, actor string) (dedupeservice.DiscoveryResult, error) {
	service.actor = actor
	return dedupeservice.DiscoveryResult{LibraryID: libraryID, SceneCount: 2, CandidateCount: 1,
		EvidenceCount: 1, Truncated: false, CompletedAt: time.Date(2026, 8, 10, 19, 0, 0, 0, time.UTC)}, nil
}

func TestDedupeDiscoveryReviewAndDecisionHistoryPublicSeam(t *testing.T) {
	database, library, firstScene := createHTTPCatalogFixture(t)
	ctx := context.Background()
	sources, err := database.ListLibrarySourcesByLibrary(ctx, library.ID)
	if err != nil || len(sources) != 1 {
		t.Fatalf("load dedupe HTTP source: %#v, %v", sources, err)
	}
	now := time.Now().UTC()
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: library.ID,
		SourceID: sources[0].ID, RelativePath: "second-scene.mp4", SHA256: strings.Repeat("e", 64),
		Size: 84, ModifiedAt: now, ObservedAt: now}}); err != nil {
		t.Fatalf("create second dedupe HTTP blob: %v", err)
	}
	locations, err := database.ListFileLocations(ctx, library.ID)
	if err != nil {
		t.Fatalf("list dedupe HTTP blobs: %v", err)
	}
	secondGraph, err := database.CreateCanonicalSceneGraph(ctx, storage.CreateCanonicalSceneGraphParams{
		LibraryID: library.ID, Title: "HTTP scene alternate encode",
		Editions: []storage.CreateEditionParams{{Name: "Original", Presentations: []storage.CreatePresentationParams{{
			Kind: "flat", Projection: "rectilinear", StereoLayout: "mono", EyeOrder: "not_applicable",
			FlatViewMode: "native", Renditions: []storage.CreateRenditionParams{{BlobID: locations[1].BlobID,
				Label: "Alternate", VideoCodec: "hevc", Width: 3840, Height: 2160, DurationMS: 60_000}},
		}}}},
	})
	if err != nil {
		t.Fatalf("create second dedupe HTTP scene: %v", err)
	}
	candidate, err := database.UpsertDedupeCandidate(ctx, storage.UpsertDedupeCandidateParams{
		LibraryID: library.ID, LeftSceneID: firstScene.ID, RightSceneID: secondGraph.Scene.ID,
		SuggestedRelationship: storage.DedupeRelationshipAlternateEncode, Score: 0.88,
		Evidence: []storage.DedupeEvidenceInput{{Kind: storage.DedupeEvidencePerceptualVideo,
			Algorithm: "fixture-phash", AlgorithmVersion: "1", Score: 0.9,
			ObservationsJSON: json.RawMessage(`{"distance":3}`), ObservedAt: now}},
	})
	if err != nil {
		t.Fatalf("seed dedupe HTTP candidate: %v", err)
	}
	discovery := &dedupeDiscoveryStub{}
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser,
			Subject: "dedupe-admin", Roles: []string{"admin"}}},
		Audit:           database,
		Dedupe:          database,
		DedupeDiscovery: discovery,
	})
	routes := handler.Routes()

	discovered := performJSONRequest(t, routes, http.MethodPost,
		"/api/v1/libraries/"+library.ID+"/dedupe/discover", nil, http.StatusOK)
	if discovered["candidateCount"] != float64(1) || discovery.actor != "dedupe-admin" {
		t.Fatalf("dedupe discovery lost result or actor: %#v, %q", discovered, discovery.actor)
	}
	listed := performJSONRequest(t, routes, http.MethodGet,
		"/api/v1/libraries/"+library.ID+"/dedupe/candidates?status=pending&limit=20", nil, http.StatusOK)
	items := listed["items"].([]any)
	if len(items) != 1 || len(items[0].(map[string]any)["evidence"].([]any)) != 1 {
		t.Fatalf("dedupe public list lost bounded evidence: %#v", listed)
	}
	reviewed := performJSONRequest(t, routes, http.MethodPost,
		"/api/v1/libraries/"+library.ID+"/dedupe/candidates/"+candidate.ID+"/review",
		map[string]any{"decision": "keep_separate", "classification": "edition", "evidenceRevision": 1,
			"expectedReviewedRevision": 0, "reason": "Alternate cut"}, http.StatusOK)
	if reviewed["candidate"].(map[string]any)["reviewStatus"] != "keep_separate" ||
		reviewed["decision"].(map[string]any)["actor"] != "dedupe-admin" {
		t.Fatalf("dedupe review did not preserve decision and actor: %#v", reviewed)
	}
	performJSONRequest(t, routes, http.MethodPost,
		"/api/v1/libraries/"+library.ID+"/dedupe/candidates/"+candidate.ID+"/review",
		map[string]any{"decision": "reject", "evidenceRevision": 1, "expectedReviewedRevision": 0,
			"reason": "Stale tab"}, http.StatusConflict)
	history := performJSONRequest(t, routes, http.MethodGet,
		"/api/v1/libraries/"+library.ID+"/dedupe/candidates/"+candidate.ID+"/decisions", nil, http.StatusOK)
	if len(history["items"].([]any)) != 1 {
		t.Fatalf("dedupe decision history is not public: %#v", history)
	}
	performJSONRequest(t, routes, http.MethodGet,
		"/api/v1/libraries/"+library.ID+"/dedupe/candidates?limit=21", nil, http.StatusBadRequest)
	performJSONRequest(t, routes, http.MethodGet,
		"/api/v1/libraries/"+library.ID+"/dedupe/candidates?cursor=not-a-cursor", nil, http.StatusBadRequest)
}

func (service *dedupeDiscoveryStub) DiscoverFilms(ctx context.Context, libraryID, actor string) (dedupeservice.DiscoveryResult, error) {
	return service.Discover(ctx, libraryID, actor)
}
