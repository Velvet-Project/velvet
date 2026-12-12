package storage_test

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"
)

func TestTMDBReclassificationKeepsProvenanceButHidesClaimsAndBlocksStaleWork(t *testing.T) {
	t.Parallel()
	db := storagetest.Open(t)
	f := newSceneClaimFixture(t, db)
	film := f.scene("A film")
	provider := f.tmdbProvider("plugin-tmdb")
	now := time.Now().UTC()
	f.claim(provider, film, sceneClaim{"description", `"Film synopsis"`, 10, 1, now})
	candidates := []storage.MetadataMatchCandidateInput{{ExternalID: "123", DisplayName: "Movie", EvidenceJSON: json.RawMessage(`{}`)}}
	pending, err := db.UpsertMetadataMatchCandidates(f.ctx, provider.ID, film.ID, "scene", candidates, now)
	if err != nil || len(pending) != 1 {
		t.Fatalf("seed review: %v %#v", err, pending)
	}
	update := func(kind, want string) {
		t.Helper()
		graph, err := db.UpdateScene(f.ctx, film.ID, storage.UpdateSceneParams{Title: film.Title, ContentTypeOverride: &kind, Actor: "operator"})
		if err != nil || graph.Scene.Description != want {
			t.Fatalf("set %s: description=%q, err=%v", kind, graph.Scene.Description, err)
		}
	}
	update("scene", "")
	if err := db.AccumulateSceneMetadataClaims(f.ctx, provider.ID, film.ID, []storage.ProviderMetadataClaim{{
		Field: "description", ValueJSON: json.RawMessage(`"Late answer"`), EvidenceJSON: json.RawMessage(`{}`), Authority: 10, Confidence: 1, ObservedAt: now,
	}}); !errors.Is(err, storage.ErrMetadataClaimInvalid) {
		t.Fatalf("late answer: %v", err)
	}
	if _, err := db.UpsertMetadataMatchCandidates(f.ctx, provider.ID, film.ID, "scene", candidates, now); !errors.Is(err, storage.ErrMetadataClaimInvalid) {
		t.Fatalf("late candidates: %v", err)
	}
	if items, err := db.ListMetadataMatchCandidates(f.ctx, provider.ID, film.ID, "", 10); err != nil || len(items) > 0 {
		t.Fatalf("non-film review: %v %#v", err, items)
	}
	if _, err := db.DecideMetadataMatchCandidate(f.ctx, storage.MetadataMatchDecisionParams{ProviderID: provider.ID, CandidateID: pending[0].ID, Decision: storage.MetadataMatchMatched, Actor: "operator"}); !errors.Is(err, storage.ErrMetadataClaimInvalid) {
		t.Fatalf("stale match: %v", err)
	}
	update("inherit", "Film synopsis")
}
