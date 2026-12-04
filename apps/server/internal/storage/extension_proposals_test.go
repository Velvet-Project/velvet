package storage_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestReviewRequiredExtensionRelationshipProposalsAreIdempotentAndNeverApplyRelationships(t *testing.T) {
	t.Parallel()
	database, library, source := createImageCatalogFixture(t)
	ctx := context.Background()
	performer, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Reviewed person",
	})
	if err != nil {
		t.Fatalf("create performer: %v", err)
	}
	blobID := addImageBlob(t, database, library.ID, source.ID, 70)
	image, err := database.CreateCatalogImage(ctx, storage.CreateCatalogImageParams{LibraryID: library.ID,
		BlobID: blobID, IdentityNamespace: "sha256", IdentityKey: "proposal-image", Title: "Proposal image"})
	if err != nil {
		t.Fatalf("create image: %v", err)
	}
	params := storage.UpsertExtensionRelationshipProposalParams{ExtensionID: "app.velvetproject.people-identification",
		LibraryID: library.ID, TargetKind: "image", TargetID: image.ID, EntityID: performer.ID,
		DetectionID: "face-1", EvidenceDigest: strings.Repeat("a", 64), Confidence: .94, Separation: .2,
		Status: "review_required"}
	first, err := database.UpsertExtensionRelationshipProposal(ctx, params)
	if err != nil {
		t.Fatalf("write proposal: %v", err)
	}
	params.Confidence = .96
	second, err := database.UpsertExtensionRelationshipProposal(ctx, params)
	if err != nil || second.ID != first.ID || second.Confidence != .96 {
		t.Fatalf("idempotent proposal update failed: first=%#v second=%#v err=%v", first, second, err)
	}
	items, err := database.ListExtensionRelationshipProposals(ctx, library.ID,
		"app.velvetproject.people-identification", "review_required", 10)
	if err != nil || len(items) != 1 || items[0].EntityID != performer.ID {
		t.Fatalf("list proposals: %#v err=%v", items, err)
	}
	loaded, err := database.GetCatalogImage(ctx, library.ID, image.ID)
	if err != nil || len(loaded.Relationships) != 0 {
		t.Fatalf("proposal bypassed human relationship authority: %#v err=%v", loaded.Relationships, err)
	}
	reviewed, err := database.ReviewExtensionRelationshipProposal(ctx, library.ID, first.ID, "confirmed",
		strings.Repeat("d", 64))
	if err != nil || reviewed.Status != "confirmed" || reviewed.ReviewedAt == nil {
		t.Fatalf("review proposal: %#v err=%v", reviewed, err)
	}
	otherPerformer, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Different person",
	})
	if err != nil {
		t.Fatal(err)
	}
	otherBlobID := addImageBlob(t, database, library.ID, source.ID, 71)
	otherImage, err := database.CreateCatalogImage(ctx, storage.CreateCatalogImageParams{LibraryID: library.ID,
		BlobID: otherBlobID, IdentityNamespace: "sha256", IdentityKey: "other-proposal-image", Title: "Other"})
	if err != nil {
		t.Fatal(err)
	}
	mutated := params
	mutated.TargetID, mutated.EntityID, mutated.DetectionID = otherImage.ID, otherPerformer.ID, "other-face"
	mutated.Confidence, mutated.Separation = .5, .01
	terminal, err := database.UpsertExtensionRelationshipProposal(ctx, mutated)
	if err != nil || terminal.TargetID != image.ID || terminal.EntityID != performer.ID ||
		terminal.DetectionID != params.DetectionID || terminal.Confidence != params.Confidence {
		t.Fatalf("terminal proposal history was mutated: %#v err=%v", terminal, err)
	}
	if _, err := database.ReviewExtensionRelationshipProposal(ctx, library.ID, first.ID, "rejected",
		strings.Repeat("e", 64)); !errors.Is(err, storage.ErrJobConflict) {
		t.Fatalf("contradictory terminal review was accepted: %v", err)
	}
	loaded, err = database.GetCatalogImage(ctx, library.ID, image.ID)
	if err != nil || len(loaded.Relationships) != 1 || loaded.Relationships[0].ID != performer.ID {
		t.Fatalf("confirmed relationship was not applied: %#v err=%v", loaded.Relationships, err)
	}
	events, err := database.ListPendingCatalogEvents(ctx, 100)
	if err != nil {
		t.Fatalf("list proposal review event: %v", err)
	}
	foundReview := false
	for _, event := range events {
		if event.OrderingKey == "catalog.relationships" && strings.Contains(string(event.Payload), first.EvidenceDigest) {
			if strings.Contains(string(event.Payload), strings.Repeat("d", 64)) {
				t.Fatalf("proposal review event leaked actor identity digest: %s", event.Payload)
			}
			foundReview = true
		}
	}
	if !foundReview {
		t.Fatal("confirmed proposal did not enqueue durable correction feedback")
	}
}

func TestStagedProposalGenerationIsInvisibleUntilActivatedAndCanBeInvalidated(t *testing.T) {
	t.Parallel()
	database, library, source := createImageCatalogFixture(t)
	ctx := context.Background()
	performer, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Staged person"})
	if err != nil {
		t.Fatal(err)
	}
	blobID := addImageBlob(t, database, library.ID, source.ID, 72)
	image, err := database.CreateCatalogImage(ctx, storage.CreateCatalogImageParams{LibraryID: library.ID,
		BlobID: blobID, IdentityNamespace: "sha256", IdentityKey: "staged-proposal-image", Title: "Staged"})
	if err != nil {
		t.Fatal(err)
	}
	extensionID := "app.velvetproject.people-identification"
	generation := strings.Repeat("a", 64)
	params := storage.UpsertExtensionRelationshipProposalParams{ExtensionID: extensionID, LibraryID: library.ID,
		TargetKind: "image", TargetID: image.ID, EntityID: performer.ID, DetectionID: "staged-face",
		EvidenceDigest: strings.Repeat("b", 64), Confidence: .95, Separation: .3, Status: "staged",
		GenerationID: generation}
	if _, err := database.UpsertExtensionRelationshipProposal(ctx, params); err != nil {
		t.Fatal(err)
	}
	items, err := database.ListExtensionRelationshipProposals(ctx, library.ID, extensionID, "review_required", 10)
	if err != nil || len(items) != 0 {
		t.Fatalf("staged generation became reviewable before activation: %#v err=%v", items, err)
	}
	if err := database.ResolveExtensionRelationshipProposalGeneration(ctx, extensionID, library.ID,
		generation, "invalidate"); err != nil {
		t.Fatal(err)
	}
	items, err = database.ListExtensionRelationshipProposals(ctx, library.ID, extensionID, "review_required", 10)
	if err != nil || len(items) != 0 {
		t.Fatalf("invalidated generation left a live proposal: %#v err=%v", items, err)
	}
	params.EvidenceDigest, params.GenerationID = strings.Repeat("c", 64), strings.Repeat("d", 64)
	if _, err := database.UpsertExtensionRelationshipProposal(ctx, params); err != nil {
		t.Fatal(err)
	}
	if err := database.ResolveExtensionRelationshipProposalGeneration(ctx, extensionID, library.ID,
		params.GenerationID, "activate"); err != nil {
		t.Fatal(err)
	}
	items, err = database.ListExtensionRelationshipProposals(ctx, library.ID, extensionID, "review_required", 10)
	if err != nil || len(items) != 1 || items[0].EvidenceDigest != params.EvidenceDigest {
		t.Fatalf("activated generation was not published atomically: %#v err=%v", items, err)
	}
	retryGeneration := strings.Repeat("e", 64)
	params.GenerationID = retryGeneration
	proposal, err := database.UpsertExtensionRelationshipProposal(ctx, params)
	if err != nil || proposal.Status != "review_required" {
		t.Fatalf("staged retry hid an existing live proposal: %#v err=%v", proposal, err)
	}
	if err := database.ResolveExtensionRelationshipProposalGeneration(ctx, extensionID, library.ID,
		retryGeneration, "invalidate"); err != nil {
		t.Fatal(err)
	}
	items, err = database.ListExtensionRelationshipProposals(ctx, library.ID, extensionID, "review_required", 10)
	if err != nil || len(items) != 1 || items[0].EvidenceDigest != params.EvidenceDigest {
		t.Fatalf("invalidating a retry removed its pre-existing live proposal: %#v err=%v", items, err)
	}
}

func TestExtensionProposalKeysetCursorDoesNotSkipAfterReviewMutation(t *testing.T) {
	database, library, source := createImageCatalogFixture(t)
	ctx := context.Background()
	performer, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Cursor person"})
	if err != nil {
		t.Fatal(err)
	}
	for index := 0; index < 3; index++ {
		blobID := addImageBlob(t, database, library.ID, source.ID, 90+index)
		image, err := database.CreateCatalogImage(ctx, storage.CreateCatalogImageParams{LibraryID: library.ID,
			BlobID: blobID, IdentityNamespace: "sha256", IdentityKey: fmt.Sprintf("cursor-image-%d", index),
			Title: "Cursor image"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := database.UpsertExtensionRelationshipProposal(ctx,
			storage.UpsertExtensionRelationshipProposalParams{ExtensionID: "app.velvetproject.people-identification",
				LibraryID: library.ID, TargetKind: "image", TargetID: image.ID, EntityID: performer.ID,
				DetectionID: fmt.Sprintf("cursor-face-%d", index), EvidenceDigest: strings.Repeat(fmt.Sprint(index+1), 64),
				Confidence: .9, Separation: .2, Status: "review_required"}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond)
	}
	first, cursor, err := database.ListExtensionRelationshipProposalPage(ctx, library.ID,
		"app.velvetproject.people-identification", "review_required", "", 1)
	if err != nil || len(first) != 1 || cursor == "" {
		t.Fatalf("first keyset page: %#v cursor=%q err=%v", first, cursor, err)
	}
	if _, err := database.ReviewExtensionRelationshipProposal(ctx, library.ID, first[0].ID, "rejected",
		strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	second, _, err := database.ListExtensionRelationshipProposalPage(ctx, library.ID,
		"app.velvetproject.people-identification", "review_required", cursor, 1)
	if err != nil || len(second) != 1 || second[0].ID == first[0].ID {
		t.Fatalf("mutated page skipped or repeated a proposal: first=%#v second=%#v err=%v", first, second, err)
	}
}

func TestAutoApplyRequestedExtensionRelationshipProposalAppliesAcceptedCoreRelationship(t *testing.T) {
	t.Parallel()
	database, library, source := createImageCatalogFixture(t)
	ctx := context.Background()
	performer, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Automatically matched person",
	})
	if err != nil {
		t.Fatal(err)
	}
	blobID := addImageBlob(t, database, library.ID, source.ID, 72)
	image, err := database.CreateCatalogImage(ctx, storage.CreateCatalogImageParams{LibraryID: library.ID,
		BlobID: blobID, IdentityNamespace: "sha256", IdentityKey: "automatic-proposal-image", Title: "Automatic"})
	if err != nil {
		t.Fatal(err)
	}
	proposal, err := database.UpsertExtensionRelationshipProposal(ctx,
		storage.UpsertExtensionRelationshipProposalParams{ExtensionID: "app.velvetproject.people-identification",
			LibraryID: library.ID, TargetKind: "image", TargetID: image.ID, EntityID: performer.ID,
			DetectionID: "face-auto", EvidenceDigest: strings.Repeat("b", 64), Confidence: .99,
			Separation: .4, Status: "auto_apply_requested"})
	if err != nil || proposal.Status != "confirmed" || proposal.ReviewedAt == nil {
		t.Fatalf("automatic proposal was not accepted atomically: %#v err=%v", proposal, err)
	}
	loaded, err := database.GetCatalogImage(ctx, library.ID, image.ID)
	if err != nil || len(loaded.Relationships) != 1 || loaded.Relationships[0].ID != performer.ID {
		t.Fatalf("automatic relationship was not published: %#v err=%v", loaded.Relationships, err)
	}
	items, err := database.ListExtensionRelationshipProposals(ctx, library.ID,
		"app.velvetproject.people-identification", "confirmed", 10)
	if err != nil || len(items) != 1 || items[0].ID != proposal.ID {
		t.Fatalf("automatic proposal evidence was not retained: %#v err=%v", items, err)
	}
	emptyRelationships := []string{}
	if _, err := database.UpdateCatalogImage(ctx, library.ID, image.ID,
		storage.UpdateCatalogImageParams{RelationshipIDs: &emptyRelationships}); err != nil {
		t.Fatalf("remove incorrect automatic relationship: %v", err)
	}
	corrected, err := database.UpsertExtensionRelationshipProposal(ctx,
		storage.UpsertExtensionRelationshipProposalParams{ExtensionID: "app.velvetproject.people-identification",
			LibraryID: library.ID, TargetKind: "image", TargetID: image.ID, EntityID: performer.ID,
			DetectionID: "face-auto-new-model", EvidenceDigest: strings.Repeat("9", 64), Confidence: .999,
			Separation: .5, Status: "auto_apply_requested"})
	if err != nil || corrected.Status != "rejected" {
		t.Fatalf("manual relationship correction was overridden: %#v err=%v", corrected, err)
	}
	loaded, err = database.GetCatalogImage(ctx, library.ID, image.ID)
	if err != nil || len(loaded.Relationships) != 0 {
		t.Fatalf("corrected relationship was automatically re-added: %#v err=%v", loaded.Relationships, err)
	}
}

func TestManualRejectionPreventsAutomaticReapplicationFromNewEvidence(t *testing.T) {
	t.Parallel()
	database, library, source := createImageCatalogFixture(t)
	ctx := context.Background()
	performer, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Rejected person",
	})
	if err != nil {
		t.Fatal(err)
	}
	blobID := addImageBlob(t, database, library.ID, source.ID, 73)
	image, err := database.CreateCatalogImage(ctx, storage.CreateCatalogImageParams{LibraryID: library.ID,
		BlobID: blobID, IdentityNamespace: "sha256", IdentityKey: "rejected-proposal-image", Title: "Rejected"})
	if err != nil {
		t.Fatal(err)
	}
	base := storage.UpsertExtensionRelationshipProposalParams{ExtensionID: "app.velvetproject.people-identification",
		LibraryID: library.ID, TargetKind: "image", TargetID: image.ID, EntityID: performer.ID,
		DetectionID: "face-rejected", EvidenceDigest: strings.Repeat("c", 64), Confidence: .92,
		Separation: .2, Status: "review_required"}
	proposal, err := database.UpsertExtensionRelationshipProposal(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.ReviewExtensionRelationshipProposal(ctx, library.ID, proposal.ID, "rejected",
		strings.Repeat("f", 64)); err != nil {
		t.Fatal(err)
	}
	base.EvidenceDigest = strings.Repeat("e", 64)
	base.DetectionID = "face-new-model"
	base.Status = "auto_apply_requested"
	newEvidence, err := database.UpsertExtensionRelationshipProposal(ctx, base)
	if err != nil || newEvidence.Status != "rejected" {
		t.Fatalf("new evidence bypassed manual rejection authority: %#v err=%v", newEvidence, err)
	}
	loaded, err := database.GetCatalogImage(ctx, library.ID, image.ID)
	if err != nil || len(loaded.Relationships) != 0 {
		t.Fatalf("manual rejection was automatically re-added: %#v err=%v", loaded.Relationships, err)
	}
	manualRelationships := []string{performer.ID}
	if _, err := database.UpdateCatalogImage(ctx, library.ID, image.ID,
		storage.UpdateCatalogImageParams{RelationshipIDs: &manualRelationships}); err != nil {
		t.Fatalf("record positive manual correction: %v", err)
	}
	base.EvidenceDigest = strings.Repeat("8", 64)
	base.DetectionID = "face-after-positive-correction"
	positive, err := database.UpsertExtensionRelationshipProposal(ctx, base)
	if err != nil || positive.Status != "confirmed" {
		t.Fatalf("positive manual authority did not clear the rejection: %#v err=%v", positive, err)
	}
}
