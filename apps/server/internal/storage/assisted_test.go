package storage_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestAssistedPreviewPersistsLibraryScopedInputsTargetsAndEvidence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatalf("open assisted database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Assisted library"})
	if err != nil {
		t.Fatalf("create assisted library: %v", err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{
		LibraryID: library.ID, Name: "Incoming", Kind: storage.LibrarySourceKindFilesystem,
		Locator: "/media/incoming", Enabled: true,
	})
	if err != nil {
		t.Fatalf("create assisted source: %v", err)
	}
	digest := sha256.Sum256([]byte("assisted-media"))
	now := time.Now().UTC()
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{
		LibraryID: library.ID, SourceID: source.ID,
		RelativePath: "Alice/Action/Moonlight [Featured].mp4",
		SHA256:       hex.EncodeToString(digest[:]), Size: 42, ModifiedAt: now, ObservedAt: now,
	}}); err != nil {
		t.Fatalf("observe assisted media: %v", err)
	}
	locations, err := database.ListFileLocations(ctx, library.ID)
	if err != nil || len(locations) != 1 {
		t.Fatalf("list assisted location: %#v, %v", locations, err)
	}
	graph, err := database.CreateCanonicalSceneGraph(ctx, storage.CreateCanonicalSceneGraphParams{
		LibraryID: library.ID, Title: "Moonlight",
		Editions: []storage.CreateEditionParams{{Name: "Original",
			Presentations: []storage.CreatePresentationParams{{Kind: "flat", Projection: "rectilinear",
				StereoLayout: "mono", EyeOrder: "not_applicable", FlatViewMode: "native",
				Renditions: []storage.CreateRenditionParams{{BlobID: locations[0].BlobID, Label: "Original"}}}}}},
	})
	if err != nil {
		t.Fatalf("create assisted scene: %v", err)
	}
	tag, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityTag, Name: "Featured"})
	if err != nil {
		t.Fatalf("create assisted target: %v", err)
	}
	inputs, err := database.ListAssistedSceneInputs(ctx, library.ID, []string{graph.Scene.ID},
		[]string{source.ID}, "velvet-path-match", "1.0.0", 10)
	if err != nil || len(inputs) != 1 || len(inputs[0].Locations) != 1 ||
		inputs[0].Locations[0].RelativePath != "Alice/Action/Moonlight [Featured].mp4" {
		t.Fatalf("assisted input scope drifted: %#v, %v", inputs, err)
	}
	targets, err := database.ListAssistedTargets(ctx, library.ID, []storage.CatalogEntityKind{storage.CatalogEntityTag})
	if err != nil || len(targets) != 1 || targets[0].ID != tag.ID {
		t.Fatalf("assisted target scope drifted: %#v, %v", targets, err)
	}
	evidenceDigest := strings.Repeat("a", 64)
	preview, err := database.CreateAssistedPreview(ctx, storage.CreateAssistedPreviewParams{
		LibraryID: library.ID, Type: "auto_tag", Parser: "velvet-path-match",
		ParserVersion: "1.0.0", ScopeJSON: json.RawMessage(`{"dryRun":true}`),
		EvidenceDigest: evidenceDigest,
		Counts:         storage.AssistedPreviewCounts{Scenes: 1, Proposals: 1, Relations: 1},
		Proposals: []storage.AssistedProposal{{
			SceneID: graph.Scene.ID, Kind: "relationship", TargetEntityID: tag.ID,
			TargetKind: "tag", TargetName: tag.Name, ValueJSON: json.RawMessage("null"),
			Confidence: 0.9, Evidence: storage.AssistedProposalEvidence{Origin: "auto_tag",
				Version: "1.0.0", InputDigest: strings.Repeat("b", 64),
				Filename: "Moonlight [Featured].mp4", MatchedValue: "Featured"},
		}},
	})
	if err != nil {
		t.Fatalf("persist assisted preview: %v", err)
	}
	reloaded, err := database.GetAssistedPreview(ctx, library.ID, preview.ID)
	if err != nil || reloaded.EvidenceDigest != evidenceDigest || len(reloaded.Proposals) != 1 ||
		reloaded.Proposals[0].TargetEntityID != tag.ID ||
		reloaded.Proposals[0].Evidence.MatchedValue != "Featured" {
		t.Fatalf("assisted preview evidence did not round-trip: %#v, %v", reloaded, err)
	}
}

func TestAssistedApplyPreservesKeepSeparateDecisionAndExistingUserRelationships(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, library, scenes := createEntityTestCatalog(t, 2)
	candidate, err := database.UpsertDedupeCandidate(ctx, storage.UpsertDedupeCandidateParams{
		LibraryID: library.ID, LeftSceneID: scenes[0].ID, RightSceneID: scenes[1].ID,
		SuggestedRelationship: storage.DedupeRelationshipAlternateEncode, Score: 0.9,
		Evidence: []storage.DedupeEvidenceInput{{Kind: storage.DedupeEvidenceNormalizedMetadata,
			Algorithm: "assisted-fixture", AlgorithmVersion: "1", Score: 0.9,
			ObservationsJSON: json.RawMessage(`{"title":"same"}`), ObservedAt: time.Now().UTC()}},
	})
	if err != nil {
		t.Fatalf("create assisted dedupe fixture: %v", err)
	}
	candidate, _, err = database.ReviewDedupeCandidate(ctx, candidate.ID,
		storage.ReviewDedupeCandidateParams{Decision: storage.DedupeDecisionKeepSeparate,
			Classification: storage.DedupeRelationshipEdition, Actor: "operator",
			Reason: "Keep both editions", EvidenceRevision: candidate.EvidenceRevision,
			ExpectedReviewedRevision: candidate.ReviewedRevision})
	if err != nil {
		t.Fatalf("keep assisted scenes separate: %v", err)
	}
	existingTag, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityTag, Name: "User tag"})
	if err != nil {
		t.Fatalf("create user relationship tag: %v", err)
	}
	assistedTag, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityTag, Name: "Assisted tag"})
	if err != nil {
		t.Fatalf("create assisted relationship tag: %v", err)
	}
	if err := database.SetSceneCatalogEntities(ctx, scenes[0].ID, storage.CatalogEntityTag,
		[]string{existingTag.ID}); err != nil {
		t.Fatalf("set user-authored scene relationship: %v", err)
	}
	preview, err := database.CreateAssistedPreview(ctx, storage.CreateAssistedPreviewParams{
		LibraryID: library.ID, Type: "auto_tag", Parser: "velvet-path-match",
		ParserVersion: "1.0.0", ScopeJSON: json.RawMessage(`{"dryRun":true}`),
		EvidenceDigest: strings.Repeat("c", 64),
		Counts:         storage.AssistedPreviewCounts{Scenes: 1, Proposals: 1, Relations: 1},
		Proposals: []storage.AssistedProposal{{SceneID: scenes[0].ID, Kind: "relationship",
			TargetEntityID: assistedTag.ID, TargetKind: "tag", TargetName: assistedTag.Name,
			ValueJSON: json.RawMessage("null"), Confidence: 0.9,
			Evidence: storage.AssistedProposalEvidence{Origin: "auto_tag", Version: "1.0.0",
				InputDigest: strings.Repeat("d", 64), Filename: "Assisted tag.mp4",
				MatchedValue: assistedTag.Name}}},
	})
	if err != nil {
		t.Fatalf("create authoritative-boundary preview: %v", err)
	}
	job, _, err := database.CreateJob(ctx, storage.CreateJobParams{LibraryID: library.ID,
		Type: storage.JobTypeAssistedApply, IdempotencyKey: "authoritative-boundary",
		MaxAttempts: 2, ProgressTotal: 1, ProgressUnit: "preview",
		RequestJSON: json.RawMessage(`{"previewId":"fixture","actor":"operator"}`)})
	if err != nil {
		t.Fatalf("create authoritative-boundary job: %v", err)
	}
	if _, err := database.ClaimJob(ctx, job.ID, "assisted-test", time.Minute); err != nil {
		t.Fatalf("claim authoritative-boundary job: %v", err)
	}
	if _, err := database.ApplyAssistedPreview(ctx, job.ID, preview.ID, "operator"); err != nil {
		t.Fatalf("apply authoritative-boundary preview: %v", err)
	}
	relationships, err := database.ListSceneCatalogEntities(ctx, scenes[0].ID, storage.CatalogEntityTag)
	if err != nil || len(relationships) != 2 {
		t.Fatalf("assisted apply erased a user relationship: %#v, %v", relationships, err)
	}
	if err := database.SetSceneCatalogEntities(ctx, scenes[0].ID, storage.CatalogEntityTag,
		[]string{existingTag.ID}); err != nil {
		t.Fatalf("record removal of previously assisted relationship: %v", err)
	}
	rerunJob, _, err := database.CreateJob(ctx, storage.CreateJobParams{LibraryID: library.ID,
		Type: storage.JobTypeAssistedApply, IdempotencyKey: "authoritative-rerun",
		MaxAttempts: 2, ProgressTotal: 1, ProgressUnit: "preview",
		RequestJSON: json.RawMessage(`{"previewId":"rerun","actor":"operator"}`)})
	if err != nil {
		t.Fatalf("create authoritative rerun job: %v", err)
	}
	if _, err := database.ClaimJob(ctx, rerunJob.ID, "assisted-test", time.Minute); err != nil {
		t.Fatalf("claim authoritative rerun job: %v", err)
	}
	rerunResult, err := database.ApplyAssistedPreview(ctx, rerunJob.ID, preview.ID, "operator")
	if err != nil || rerunResult.AppliedClaims != 0 || rerunResult.AppliedRelationships != 0 {
		t.Fatalf("rerun reported historical assisted work as newly applied: %#v, %v", rerunResult, err)
	}
	relationships, err = database.ListSceneCatalogEntities(ctx, scenes[0].ID, storage.CatalogEntityTag)
	if err != nil || len(relationships) != 1 || relationships[0].ID != existingTag.ID {
		t.Fatalf("rerun restored an administrator-removed relationship: %#v, %v", relationships, err)
	}
	reviewedPreview, err := database.CreateAssistedPreview(ctx, storage.CreateAssistedPreviewParams{
		LibraryID: library.ID, Type: "auto_tag", Parser: "velvet-path-match",
		ParserVersion: "1.0.0", ScopeJSON: json.RawMessage(`{"dryRun":true}`),
		EvidenceDigest: strings.Repeat("e", 64),
		Counts:         storage.AssistedPreviewCounts{Scenes: 1, Proposals: 1, Relations: 1},
		Proposals: []storage.AssistedProposal{{SceneID: scenes[0].ID, Kind: "relationship",
			TargetEntityID: assistedTag.ID, TargetKind: "tag", TargetName: assistedTag.Name,
			RelationshipPresent: true, ValueJSON: json.RawMessage("null"), Confidence: 0.9,
			Evidence: storage.AssistedProposalEvidence{Origin: "auto_tag", Version: "1.0.0",
				InputDigest: strings.Repeat("f", 64), Filename: "Assisted tag.mp4",
				MatchedValue: assistedTag.Name}}},
	})
	if err != nil {
		t.Fatalf("create reviewed relationship-state preview: %v", err)
	}
	if err := database.SetSceneCatalogEntities(ctx, scenes[0].ID, storage.CatalogEntityTag,
		[]string{existingTag.ID}); err != nil {
		t.Fatalf("record user relationship removal after preview: %v", err)
	}
	removalJob, _, err := database.CreateJob(ctx, storage.CreateJobParams{LibraryID: library.ID,
		Type: storage.JobTypeAssistedApply, IdempotencyKey: "preserve-reviewed-removal",
		MaxAttempts: 2, ProgressTotal: 1, ProgressUnit: "preview",
		RequestJSON: json.RawMessage(`{"previewId":"removal","actor":"operator"}`)})
	if err != nil {
		t.Fatalf("create reviewed-removal job: %v", err)
	}
	if _, err := database.ClaimJob(ctx, removalJob.ID, "assisted-test", time.Minute); err != nil {
		t.Fatalf("claim reviewed-removal job: %v", err)
	}
	result, err := database.ApplyAssistedPreview(ctx, removalJob.ID, reviewedPreview.ID, "operator")
	if err != nil {
		t.Fatalf("apply reviewed-removal preview: %v", err)
	}
	relationships, err = database.ListSceneCatalogEntities(ctx, scenes[0].ID, storage.CatalogEntityTag)
	if err != nil || len(relationships) != 1 || relationships[0].ID != existingTag.ID ||
		result.AppliedClaims != 1 || result.AppliedRelationships != 0 {
		t.Fatalf("assisted apply overrode a post-preview user removal: %#v, %#v, %v",
			relationships, result, err)
	}
	after, err := database.GetDedupeCandidate(ctx, candidate.ID)
	if err != nil || after.ReviewStatus != storage.DedupeReviewKeepSeparate ||
		after.Classification != storage.DedupeRelationshipEdition {
		t.Fatalf("assisted apply erased keep-separate authority: %#v, %v", after, err)
	}
}
