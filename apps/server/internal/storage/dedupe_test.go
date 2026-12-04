package storage_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestDedupeEvidenceAndKeepSeparateDecisionSurviveUnchangedRediscovery(t *testing.T) {
	t.Parallel()
	database, library, scenes := createEntityTestCatalog(t, 2)
	ctx := context.Background()
	observedAt := time.Date(2026, 8, 10, 18, 0, 0, 0, time.UTC)
	params := storage.UpsertDedupeCandidateParams{
		LibraryID: library.ID, LeftSceneID: scenes[1].ID, RightSceneID: scenes[0].ID,
		SuggestedRelationship: storage.DedupeRelationshipAlternateEncode, Score: 0.91,
		Evidence: []storage.DedupeEvidenceInput{{
			Kind: storage.DedupeEvidencePerceptualVideo, Algorithm: "velvet-video-phash",
			AlgorithmVersion: "1", Score: 0.94, ObservationsJSON: json.RawMessage(`{"distance":4}`),
			ObservedAt: observedAt,
		}},
	}
	candidate, err := database.UpsertDedupeCandidate(ctx, params)
	if err != nil || candidate.EvidenceRevision != 1 || candidate.ReviewStatus != storage.DedupeReviewPending ||
		candidate.LeftSceneID > candidate.RightSceneID || len(candidate.Evidence) != 1 {
		t.Fatalf("create explainable dedupe candidate: %#v, %v", candidate, err)
	}
	candidate, decision, err := database.ReviewDedupeCandidate(ctx, candidate.ID, storage.ReviewDedupeCandidateParams{
		Decision: storage.DedupeDecisionKeepSeparate, Classification: storage.DedupeRelationshipEdition,
		EvidenceRevision: candidate.EvidenceRevision, ExpectedReviewedRevision: candidate.ReviewedRevision,
		Actor: "operator-1", Reason: "Director's cut remains a separate edition",
	})
	if err != nil || candidate.ReviewStatus != storage.DedupeReviewKeepSeparate ||
		candidate.Classification != storage.DedupeRelationshipEdition || decision.EvidenceRevision != 1 {
		t.Fatalf("persist keep-separate decision: %#v, %#v, %v", candidate, decision, err)
	}
	if _, _, err := database.ReviewDedupeCandidate(ctx, candidate.ID, storage.ReviewDedupeCandidateParams{
		Decision: storage.DedupeDecisionReject, EvidenceRevision: 1, ExpectedReviewedRevision: 0,
		Actor: "stale-operator", Reason: "Stale browser tab",
	}); !errors.Is(err, storage.ErrDedupeReviewConflict) {
		t.Fatalf("stale dedupe review overwrote a newer decision: %v", err)
	}

	unchanged, err := database.UpsertDedupeCandidate(ctx, params)
	if err != nil || unchanged.EvidenceRevision != 1 || unchanged.ReviewStatus != storage.DedupeReviewKeepSeparate ||
		!unchanged.UpdatedAt.Equal(candidate.UpdatedAt) {
		t.Fatalf("unchanged rediscovery reopened a reviewed pair: %#v, %v", unchanged, err)
	}

	params.Evidence = append(params.Evidence, storage.DedupeEvidenceInput{
		Kind: storage.DedupeEvidenceSegmentOverlap, Algorithm: "velvet-segment-align",
		AlgorithmVersion: "1", Score: 0.72, ObservationsJSON: json.RawMessage(`{"overlapMs":42000}`),
		ObservedAt: observedAt.Add(time.Hour),
	})
	changed, err := database.UpsertDedupeCandidate(ctx, params)
	if err != nil || changed.EvidenceRevision != 2 || changed.ReviewStatus != storage.DedupeReviewPending ||
		len(changed.Evidence) != 2 {
		t.Fatalf("materially new evidence did not reopen candidate: %#v, %v", changed, err)
	}
	history, err := database.ListDedupeDecisionEvents(ctx, candidate.ID, 50)
	if err != nil || len(history) != 1 || history[0].Decision != storage.DedupeDecisionKeepSeparate {
		t.Fatalf("dedupe decision history was not append-only: %#v, %v", history, err)
	}
}

func TestDedupeClassificationVocabularyIsExplicitAndNonDestructive(t *testing.T) {
	t.Parallel()
	database, library, scenes := createEntityTestCatalog(t, 2)
	ctx := context.Background()
	relationships := []storage.DedupeRelationship{
		storage.DedupeRelationshipExactBytes,
		storage.DedupeRelationshipLikelyRemux,
		storage.DedupeRelationshipAlternateEncode,
		storage.DedupeRelationshipLogicalScene,
		storage.DedupeRelationshipEdition,
		storage.DedupeRelationshipPartialOverlap,
	}
	for index, relationship := range relationships {
		candidate, err := database.UpsertDedupeCandidate(ctx, storage.UpsertDedupeCandidateParams{
			LibraryID: library.ID, LeftSceneID: scenes[0].ID, RightSceneID: scenes[1].ID,
			SuggestedRelationship: relationship, Score: float64(index+1) / 10,
			Evidence: []storage.DedupeEvidenceInput{{Kind: storage.DedupeEvidenceTechnicalMetadata,
				Algorithm: "fixture", AlgorithmVersion: string(rune('1' + index)), Score: 0.5,
				ObservationsJSON: json.RawMessage(`{"fixture":true}`), ObservedAt: time.Now().UTC()}},
		})
		if err != nil || candidate.SuggestedRelationship != relationship {
			t.Fatalf("relationship %q was not representable: %#v, %v", relationship, candidate, err)
		}
	}
	candidates, err := database.ListDedupeCandidates(ctx, storage.ListDedupeCandidatesParams{
		LibraryID: library.ID, Limit: 20,
	})
	if err != nil || len(candidates) != 1 || len(candidates[0].Evidence) != len(relationships) {
		t.Fatalf("candidate list did not retain layered evidence: %#v, %v", candidates, err)
	}
	candidate, firstDecision, err := database.ReviewDedupeCandidate(ctx, candidates[0].ID,
		storage.ReviewDedupeCandidateParams{Decision: storage.DedupeDecisionAccept,
			Classification: storage.DedupeRelationshipAlternateEncode, Actor: "operator-1",
			EvidenceRevision: candidates[0].EvidenceRevision, ExpectedReviewedRevision: candidates[0].ReviewedRevision,
			Reason: "One logical scene with another rendition"})
	if err != nil || candidate.Classification != storage.DedupeRelationshipAlternateEncode ||
		firstDecision.Decision != storage.DedupeDecisionAccept {
		t.Fatalf("apply metadata-only dedupe classification: %#v, %#v, %v", candidate, firstDecision, err)
	}
	candidate, _, err = database.ReviewDedupeCandidate(ctx, candidates[0].ID,
		storage.ReviewDedupeCandidateParams{Decision: storage.DedupeDecisionKeepSeparate,
			Classification: storage.DedupeRelationshipEdition, Actor: "operator-1",
			EvidenceRevision: candidate.EvidenceRevision, ExpectedReviewedRevision: candidate.ReviewedRevision,
			Reason: "Review proved this is an alternate cut"})
	history, historyErr := database.ListDedupeDecisionEvents(ctx, candidate.ID, 50)
	if err != nil || historyErr != nil || candidate.Classification != storage.DedupeRelationshipEdition || len(history) != 2 {
		t.Fatalf("reverse metadata-only dedupe classification: %#v, %#v, %v, %v", candidate, history, err, historyErr)
	}
	if scenesAfter, listErr := database.ListScenes(ctx, library.ID); listErr != nil || len(scenesAfter) != 2 {
		t.Fatalf("dedupe evidence changed or deleted physical catalog identity: %#v, %v", scenesAfter, listErr)
	}
}

func TestDedupeCandidateListUsesDurableDescendingKeysetPagination(t *testing.T) {
	t.Parallel()
	database, library, scenes := createEntityTestCatalog(t, 4)
	ctx := context.Background()
	for index := 0; index < 3; index++ {
		if _, err := database.UpsertDedupeCandidate(ctx, storage.UpsertDedupeCandidateParams{
			LibraryID: library.ID, LeftSceneID: scenes[index].ID, RightSceneID: scenes[index+1].ID,
			SuggestedRelationship: storage.DedupeRelationshipLogicalScene, Score: 0.6,
			Evidence: []storage.DedupeEvidenceInput{{Kind: storage.DedupeEvidenceNormalizedMetadata,
				Algorithm: "fixture", AlgorithmVersion: string(rune('1' + index)), Score: 0.6,
				ObservationsJSON: json.RawMessage(`{"title":"match"}`), ObservedAt: time.Now().UTC()}},
		}); err != nil {
			t.Fatalf("create paged dedupe candidate: %v", err)
		}
	}
	first, err := database.ListDedupeCandidatesPage(ctx, storage.ListDedupeCandidatesParams{
		LibraryID: library.ID, Status: storage.DedupeReviewPending, Limit: 2,
	})
	if err != nil || len(first.Items) != 2 || !first.HasMore {
		t.Fatalf("list first dedupe candidate page: %#v, %v", first, err)
	}
	anchor := first.Items[len(first.Items)-1]
	second, err := database.ListDedupeCandidatesPage(ctx, storage.ListDedupeCandidatesParams{
		LibraryID: library.ID, Status: storage.DedupeReviewPending, Limit: 2, HasCursor: true,
		AfterUpdatedUnixNano: anchor.UpdatedUnixNano, AfterID: anchor.ID,
	})
	if err != nil || len(second.Items) != 1 || second.HasMore || second.Items[0].ID == first.Items[0].ID ||
		second.Items[0].ID == first.Items[1].ID {
		t.Fatalf("list second dedupe candidate page: %#v, %v", second, err)
	}
}
