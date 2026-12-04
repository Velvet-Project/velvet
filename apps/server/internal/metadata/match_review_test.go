package metadata_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/metadata"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// matchReviewStoreStub returns its candidates as stored, provider image URLs
// included, and records the decision it was asked to make.
type matchReviewStoreStub struct {
	candidates []storage.MetadataMatchCandidate
	err        error
	listed     [6]any
	decided    [5]string
}

func (store *matchReviewStoreStub) GetMetadataProvider(context.Context, string) (storage.MetadataProvider, error) {
	return storage.MetadataProvider{}, errors.New("not used")
}

func (store *matchReviewStoreStub) GetMetadataMatchCandidate(context.Context, string, string) (storage.MetadataMatchCandidate, error) {
	return storage.MetadataMatchCandidate{}, errors.New("not used")
}

func (store *matchReviewStoreStub) ListMetadataMatchCandidatesOfKind(_ context.Context, providerID, entityID, status,
	kind string, limit int) ([]storage.MetadataMatchCandidate, error) {
	store.listed = [6]any{"list", providerID, entityID, status, kind, limit}
	return store.candidates, store.err
}

func (store *matchReviewStoreStub) DecideMetadataMatchCandidate(_ context.Context,
	params storage.MetadataMatchDecisionParams) (storage.MetadataMatchCandidate, error) {
	store.decided = [5]string{params.ProviderID, params.CandidateID, params.Decision, params.EntityID, params.Actor}
	if store.err != nil {
		return storage.MetadataMatchCandidate{}, store.err
	}
	return store.candidates[0], nil
}

const (
	coreCandidateEvidence   = `{"nameOnly":true,"images":[{"id":"a","url":"https://images.example/private.jpg","width":1,"height":2}]}`
	pluginCandidateEvidence = `{"plugin":{"id":"app.velvetproject.metadata.stashbox"},"sourceEvidence":{"name":"Performer",` +
		`"images":[{"url":"https://images.example/private.jpg","width":1,"height":2}]}}`
)

func requireEvidence(t *testing.T, label string, got json.RawMessage, want string) {
	t.Helper()
	var gotValue, wantValue any
	if err := json.Unmarshal(got, &gotValue); err != nil {
		t.Fatalf("%s evidence %s: %v", label, got, err)
	}
	_ = json.Unmarshal([]byte(want), &wantValue)
	gotJSON, _ := json.Marshal(gotValue)
	wantJSON, _ := json.Marshal(wantValue)
	if string(gotJSON) != string(wantJSON) {
		t.Fatalf("%s evidence = %s, want %s", label, gotJSON, wantJSON)
	}
}

func TestMatchReviewCandidatesHideProviderImageURLsInBothEvidenceShapes(t *testing.T) {
	store := &matchReviewStoreStub{candidates: []storage.MetadataMatchCandidate{
		{ID: "core", ExternalID: "core-1", Status: storage.MetadataMatchPending, EvidenceJSON: json.RawMessage(coreCandidateEvidence)},
		{ID: "plugin", ExternalID: "plugin-1", Status: storage.MetadataMatchPending, EvidenceJSON: json.RawMessage(pluginCandidateEvidence)},
		{ID: "empty", ExternalID: "empty-1", EvidenceJSON: json.RawMessage(
			`{"plugin":{"id":"app.velvetproject.metadata.stashbox"},"sourceEvidence":{"name":"Performer","images":[]}}`)},
	}}
	review := metadata.NewMatchReview(store, nil)
	candidates, err := review.Candidates(context.Background(), metadata.CandidateQuery{
		ProviderID: "provider-1", EntityID: "performer-1", Status: "pending"})
	if err != nil || len(candidates) != 3 {
		t.Fatalf("candidates = %#v, %v", candidates, err)
	}
	// An unnamed kind lists search candidates, as 0.3.0 clients expect.
	if store.listed != [6]any{"list", "provider-1", "performer-1", "pending", storage.MetadataMatchKindIdentity, 100} {
		t.Fatalf("listed with %#v", store.listed)
	}
	requireEvidence(t, "core", candidates[0].EvidenceJSON, `{"nameOnly":true,"images":[{"id":"a","width":1,"height":2}]}`)
	requireEvidence(t, "plugin", candidates[1].EvidenceJSON,
		`{"plugin":{"id":"app.velvetproject.metadata.stashbox"},"sourceEvidence":{"name":"Performer","images":[{"width":1,"height":2}]}}`)
	requireEvidence(t, "empty", candidates[2].EvidenceJSON,
		`{"plugin":{"id":"app.velvetproject.metadata.stashbox"},"sourceEvidence":{"name":"Performer","images":[]}}`)
	if candidates[0].ID != "core" || candidates[0].ExternalID != "core-1" || candidates[0].Status != storage.MetadataMatchPending {
		t.Fatalf("public candidate lost its fields: %#v", candidates[0])
	}
	if !strings.Contains(string(store.candidates[0].EvidenceJSON), "images.example") {
		t.Fatal("sanitizing rewrote the stored candidate")
	}
}

func TestMatchReviewDecisionReturnsThePublicCandidate(t *testing.T) {
	store := &matchReviewStoreStub{candidates: []storage.MetadataMatchCandidate{
		{ID: "plugin", Status: storage.MetadataMatchMatched, EvidenceJSON: json.RawMessage(pluginCandidateEvidence)},
	}}
	review := metadata.NewMatchReview(store, nil)
	decided, err := review.Decide(context.Background(), metadata.ReviewDecision{ProviderID: "provider-1",
		CandidateID: "plugin", Decision: storage.MetadataMatchMatched, Actor: "operator"})
	if err != nil || decided.Status != storage.MetadataMatchMatched {
		t.Fatalf("decided = %#v, %v", decided, err)
	}
	if store.decided != [5]string{"provider-1", "plugin", storage.MetadataMatchMatched, "", "operator"} {
		t.Fatalf("decision reached storage as %#v", store.decided)
	}
	requireEvidence(t, "decided", decided.EvidenceJSON,
		`{"plugin":{"id":"app.velvetproject.metadata.stashbox"},"sourceEvidence":{"name":"Performer","images":[{"width":1,"height":2}]}}`)

	store.err = storage.ErrMetadataMatchOwned
	if _, err := review.Decide(context.Background(), metadata.ReviewDecision{ProviderID: "provider-1",
		CandidateID: "plugin", Decision: storage.MetadataMatchMatched, Actor: "operator"}); !errors.Is(err, storage.ErrMetadataMatchOwned) {
		t.Fatalf("an owned match was not reported as owned: %v", err)
	}
}

func TestMatchReviewKeepsEvidenceThatIsNotAnObject(t *testing.T) {
	store := &matchReviewStoreStub{candidates: []storage.MetadataMatchCandidate{
		{ID: "list", EvidenceJSON: json.RawMessage(`["https://images.example/private.jpg"]`)},
	}}
	candidates, err := metadata.NewMatchReview(store, nil).Candidates(context.Background(), metadata.CandidateQuery{})
	if err != nil || string(candidates[0].EvidenceJSON) != `["https://images.example/private.jpg"]` {
		t.Fatalf("non-object evidence = %#v, %v", candidates, err)
	}
}

func TestMatchReviewListsAndDecidesSceneLinkingItems(t *testing.T) {
	store := &matchReviewStoreStub{candidates: []storage.MetadataMatchCandidate{
		{ID: "tie", Kind: storage.MetadataMatchKindPerformerTie, Status: storage.MetadataMatchPending,
			EvidenceJSON: json.RawMessage(`{"incoming":{"kind":"performer"}}`)},
	}}
	review := metadata.NewMatchReview(store, nil)
	items, err := review.Candidates(context.Background(), metadata.CandidateQuery{ProviderID: "provider-1",
		EntityID: "scene-1", Kind: storage.MetadataMatchKindLinking})
	if err != nil || len(items) != 1 || items[0].Kind != storage.MetadataMatchKindPerformerTie {
		t.Fatalf("linking items = %#v, %v", items, err)
	}
	if store.listed != [6]any{"list", "provider-1", "scene-1", "", storage.MetadataMatchKindLinking, 100} {
		t.Fatalf("listed with %#v", store.listed)
	}
	if _, err := review.Decide(context.Background(), metadata.ReviewDecision{ProviderID: "provider-1",
		CandidateID: "tie", Decision: storage.MetadataMatchMatched, EntityID: "performer-2", Actor: "operator"}); err != nil {
		t.Fatal(err)
	}
	if store.decided != [5]string{"provider-1", "tie", storage.MetadataMatchMatched, "performer-2", "operator"} {
		t.Fatalf("decision reached storage as %#v", store.decided)
	}
}
