package assisted_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/assisted"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

type repositoryStub struct {
	scenes           []assisted.SceneInput
	targets          []assisted.PreviewTarget
	created          assisted.CreatePreviewParams
	requestedScenes  []string
	requestedSources []string
	requestedKinds   []storage.CatalogEntityKind
}

func (repository *repositoryStub) ListAssistedSceneInputs(
	_ context.Context,
	_ string,
	sceneIDs []string,
	sourceIDs []string,
	_ string,
	_ string,
	_ int,
) ([]assisted.SceneInput, error) {
	repository.requestedScenes = append([]string(nil), sceneIDs...)
	repository.requestedSources = append([]string(nil), sourceIDs...)
	return repository.scenes, nil
}

func (repository *repositoryStub) ListAssistedTargets(
	_ context.Context,
	_ string,
	kinds []storage.CatalogEntityKind,
) ([]assisted.PreviewTarget, error) {
	repository.requestedKinds = append([]storage.CatalogEntityKind(nil), kinds...)
	return repository.targets, nil
}

func (repository *repositoryStub) CreateAssistedPreview(
	_ context.Context,
	params assisted.CreatePreviewParams,
) (assisted.Preview, error) {
	repository.created = params
	return assisted.Preview{ID: "preview-1", LibraryID: params.LibraryID, Type: params.Type,
		Parser: params.Parser, ParserVersion: params.ParserVersion, ScopeJSON: params.ScopeJSON,
		EvidenceDigest: params.EvidenceDigest, Counts: params.Counts, Proposals: params.Proposals,
		CreatedAt: time.Date(2026, 8, 11, 12, 0, 0, 0, time.UTC)}, nil
}

func (repository *repositoryStub) GetAssistedPreview(
	context.Context,
	string,
	string,
) (assisted.Preview, error) {
	return assisted.Preview{}, assisted.ErrPreviewNotFound
}

func TestAutoTagPreviewScopesTargetsExpandsHierarchyAndHonorsExclusions(t *testing.T) {
	now := time.Date(2026, 8, 11, 10, 0, 0, 0, time.UTC)
	repository := &repositoryStub{
		scenes: []assisted.SceneInput{{
			SceneID: "scene-1", CreatedAt: now, UpdatedAt: now, Managed: true,
			Locations: []assisted.SceneLocationInput{{SourceID: "source-1",
				RelativePath: "Alice/Action/Moonlight.mp4"}},
		}},
		targets: []assisted.PreviewTarget{
			{ID: "tag-parent", Kind: storage.CatalogEntityTag, Name: "Genre"},
			{ID: "tag-action", Kind: storage.CatalogEntityTag, Name: "Action", ParentID: "tag-parent"},
			{ID: "tag-vr", Kind: storage.CatalogEntityTag, Name: "VR"},
			{ID: "performer-alice", Kind: storage.CatalogEntityPerformer, Name: "Alice"},
			{ID: "studio-hidden", Kind: storage.CatalogEntityStudio, Name: "Moonlight"},
		},
	}
	preview, err := assisted.New(repository).PreviewAutoTag(context.Background(), "library-1",
		assisted.AutoTagPreviewParams{SceneIDs: []string{"scene-1"}, SourceIDs: []string{"source-1"},
			TargetKinds: []string{"tag", "performer"}, ExcludedEntityIDs: []string{"tag-vr"},
			IncludeAncestors: true, DryRun: true})
	if err != nil {
		t.Fatalf("preview Auto Tag proposals: %v", err)
	}
	if preview.Type != assisted.PreviewAutoTag || preview.Parser != "velvet-path-match" ||
		preview.ParserVersion != "1.0.0" || len(preview.Proposals) != 3 {
		t.Fatalf("unexpected Auto Tag preview: %#v", preview)
	}
	got := map[string]bool{}
	for _, proposal := range preview.Proposals {
		got[proposal.TargetEntityID] = true
		if proposal.Kind != assisted.ProposalRelationship || proposal.Evidence.Origin != "auto_tag" ||
			proposal.Evidence.MatchedValue == "" || proposal.Conflict {
			t.Fatalf("Auto Tag proposal lost deterministic evidence: %#v", proposal)
		}
	}
	if !got["tag-action"] || !got["tag-parent"] || !got["performer-alice"] ||
		got["tag-vr"] || got["studio-hidden"] {
		t.Fatalf("Auto Tag hierarchy, exclusions, or target kinds drifted: %#v", got)
	}
	if len(repository.requestedScenes) != 1 || len(repository.requestedSources) != 1 ||
		len(repository.requestedKinds) != 2 || preview.Counts.Relations != 3 {
		t.Fatalf("Auto Tag scope was not preserved: %#v %#v %#v %#v",
			repository.requestedScenes, repository.requestedSources, repository.requestedKinds, preview.Counts)
	}
}

func TestAutoTagPreviewDistinguishesProvenanceChangesFromTrueNoOps(t *testing.T) {
	now := time.Date(2026, 8, 11, 10, 0, 0, 0, time.UTC)
	repository := &repositoryStub{
		scenes: []assisted.SceneInput{{SceneID: "scene-1", CreatedAt: now, UpdatedAt: now,
			Managed: true, Locations: []assisted.SceneLocationInput{{SourceID: "source-1",
				RelativePath: "Featured/Moonlight.mp4"}}, RelationshipIDs: []string{"tag-featured"}}},
		targets: []assisted.PreviewTarget{{ID: "tag-featured", Kind: storage.CatalogEntityTag,
			Name: "Featured"}},
	}
	service := assisted.New(repository)
	preview, err := service.PreviewAutoTag(context.Background(), "library-1",
		assisted.AutoTagPreviewParams{SceneIDs: []string{"scene-1"}, TargetKinds: []string{"tag"},
			DryRun: true})
	if err != nil || len(preview.Proposals) != 1 || !preview.Proposals[0].RelationshipPresent {
		t.Fatalf("existing relationship without provenance was not retained as a claim change: %#v, %v",
			preview, err)
	}
	repository.scenes[0].ExistingClaims = []assisted.ExistingClaim{{Kind: "relationship",
		TargetEntityID: "tag-featured", Provider: "velvet-path-match", ProviderVersion: "1.0.0",
		EvidenceDigest: preview.Proposals[0].Evidence.InputDigest}}
	preview, err = service.PreviewAutoTag(context.Background(), "library-1",
		assisted.AutoTagPreviewParams{SceneIDs: []string{"scene-1"}, TargetKinds: []string{"tag"},
			DryRun: true})
	if err != nil || len(preview.Proposals) != 0 || preview.Counts.Proposals != 0 {
		t.Fatalf("true assisted no-op remained in the preview: %#v, %v", preview, err)
	}
	repository.scenes[0].RelationshipIDs = nil
	preview, err = service.PreviewAutoTag(context.Background(), "library-1",
		assisted.AutoTagPreviewParams{SceneIDs: []string{"scene-1"}, TargetKinds: []string{"tag"},
			DryRun: true})
	if err != nil || len(preview.Proposals) != 0 || preview.Counts.Proposals != 0 {
		t.Fatalf("manual removal of an assisted relationship was not authoritative: %#v, %v",
			preview, err)
	}
}

func TestFilenamePreviewNormalizesClaimsAndRetainsVersionedEvidence(t *testing.T) {
	now := time.Date(2026, 8, 11, 10, 0, 0, 0, time.UTC)
	repository := &repositoryStub{
		scenes: []assisted.SceneInput{{
			SceneID: "scene-1", Title: "Scanner title", CreatedAt: now, UpdatedAt: now, Managed: true,
			Locations: []assisted.SceneLocationInput{{SourceID: "source-1",
				RelativePath: "incoming/Acme - 2026-08-10 - Alice & Bob - Moonlight [Featured, VR].mp4"}},
		}},
		targets: []assisted.PreviewTarget{
			{ID: "studio-1", Kind: storage.CatalogEntityStudio, Name: "Acme"},
			{ID: "performer-1", Kind: storage.CatalogEntityPerformer, Name: "Alice"},
			{ID: "performer-2", Kind: storage.CatalogEntityPerformer, Name: "Bob"},
			{ID: "tag-1", Kind: storage.CatalogEntityTag, Name: "Featured"},
			{ID: "tag-2", Kind: storage.CatalogEntityTag, Name: "VR"},
		},
	}

	preview, err := assisted.New(repository).PreviewFilename(
		context.Background(), "library-1", assisted.FilenamePreviewParams{SceneIDs: []string{"scene-1"}})
	if err != nil {
		t.Fatalf("preview filename claims: %v", err)
	}
	if preview.Parser != "velvet-filename" || preview.ParserVersion != "2.1.0" ||
		len(preview.Proposals) != 7 {
		t.Fatalf("unexpected filename preview: %#v", preview)
	}
	fields := map[string]string{}
	relations := map[string]string{}
	for _, proposal := range preview.Proposals {
		if proposal.Evidence.Origin != "filename" || proposal.Evidence.Version != "2.1.0" ||
			len(proposal.Evidence.InputDigest) != 64 || proposal.Evidence.Filename == "" {
			t.Fatalf("proposal lost parser evidence: %#v", proposal)
		}
		if proposal.Kind == assisted.ProposalField {
			var value string
			if err := json.Unmarshal(proposal.ValueJSON, &value); err != nil {
				t.Fatalf("decode field proposal: %v", err)
			}
			fields[proposal.Field] = value
		} else {
			relations[proposal.TargetKind+":"+proposal.TargetName] = proposal.TargetEntityID
		}
	}
	if fields["title"] != "Moonlight" || fields["date"] != "2026-08-10" ||
		relations["studio:Acme"] != "studio-1" || relations["performer:Alice"] != "performer-1" ||
		relations["performer:Bob"] != "performer-2" || relations["tag:Featured"] != "tag-1" ||
		relations["tag:VR"] != "tag-2" {
		t.Fatalf("filename claims were not normalized: fields=%#v relations=%#v", fields, relations)
	}
	if preview.Counts.Scenes != 1 || preview.Counts.Proposals != 7 || preview.Counts.Conflicts != 0 {
		t.Fatalf("filename counts are not deterministic: %#v", preview.Counts)
	}
}

func TestFilenamePreviewUsesDeepParserForExistingManagedScenes(t *testing.T) {
	now := time.Date(2026, 8, 20, 10, 0, 0, 0, time.UTC)
	repository := &repositoryStub{scenes: []assisted.SceneInput{{
		SceneID: "scene-sample", Title: "Big Buck Bunny 720p 30s", CreatedAt: now, UpdatedAt: now, Managed: true,
		Locations: []assisted.SceneLocationInput{{SourceID: "source-1",
			RelativePath: "samples/Big Buck Bunny 720p 30s.mp4"}},
	}}}

	preview, err := assisted.New(repository).PreviewFilename(context.Background(), "library-1",
		assisted.FilenamePreviewParams{SceneIDs: []string{"scene-sample"}})
	if err != nil {
		t.Fatalf("preview parsed filename: %v", err)
	}
	if preview.Parser != "velvet-filename" || preview.ParserVersion != "2.1.0" || len(preview.Proposals) != 1 {
		t.Fatalf("unexpected filename preview: %#v", preview)
	}
	var title string
	if err := json.Unmarshal(preview.Proposals[0].ValueJSON, &title); err != nil || title != "Big Buck Bunny" ||
		preview.Proposals[0].Conflict {
		t.Fatalf("managed title proposal = %#v title=%q err=%v", preview.Proposals[0], title, err)
	}
}

func TestFilenamePreviewNeverOverwritesAuthoritativeSceneTitle(t *testing.T) {
	created := time.Date(2026, 8, 11, 10, 0, 0, 0, time.UTC)
	repository := &repositoryStub{scenes: []assisted.SceneInput{{
		SceneID: "scene-edited", Title: "Operator title", CreatedAt: created,
		UpdatedAt: created.Add(time.Minute), Managed: true,
		Locations: []assisted.SceneLocationInput{{SourceID: "source-1",
			RelativePath: "Acme - 2026-08-10 - Alice - Parsed title.mp4"}},
	}}}
	preview, err := assisted.New(repository).PreviewFilename(context.Background(), "library-1",
		assisted.FilenamePreviewParams{SceneIDs: []string{"scene-edited"}})
	if err != nil {
		t.Fatalf("preview edited scene filename: %v", err)
	}
	for _, proposal := range preview.Proposals {
		if proposal.Field == "title" {
			if !proposal.Conflict || proposal.ConflictReason != "scene title has an authoritative edit" {
				t.Fatalf("authoritative scene title was not protected: %#v", proposal)
			}
			return
		}
	}
	t.Fatal("filename preview omitted title conflict")
}

// Runs in-process: a cycle regression fails through go test -timeout, never a wall clock that also times database setup.
func TestAutoTagPreviewTerminatesOnStoredHierarchyCycle(t *testing.T) {
	ctx := context.Background()
	dsn := storagetest.DSN(t)
	database, err := storage.Open(ctx, storage.Config{DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Existing malformed hierarchy"})
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{LibraryID: library.ID, Kind: storage.CatalogEntityTag, Name: "Matched"})
	if err != nil {
		t.Fatal(err)
	}
	parent, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{LibraryID: library.ID, Kind: storage.CatalogEntityTag, Name: "Ancestor"})
	if err != nil {
		t.Fatal(err)
	}
	connection, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	for _, test := range []struct {
		name, leafParent, ancestorParent string
		count                            int
	}{
		{name: "self-parent", leafParent: leaf.ID, count: 1},
		{name: "two-node-cycle", leafParent: parent.ID, ancestorParent: leaf.ID, count: 2},
		{name: "ancestor-self-cycle", leafParent: parent.ID, ancestorParent: parent.ID, count: 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Seed legacy malformed rows directly; repaired import must not be needed to reach the preview guard.
			if _, err := connection.ExecContext(ctx, `UPDATE catalog_entities SET parent_id = NULLIF($1, '') WHERE id = $2`, test.leafParent, leaf.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := connection.ExecContext(ctx, `UPDATE catalog_entities SET parent_id = NULLIF($1, '') WHERE id = $2`, test.ancestorParent, parent.ID); err != nil {
				t.Fatal(err)
			}
			stored, err := database.ListAssistedTargets(ctx, library.ID, []storage.CatalogEntityKind{storage.CatalogEntityTag})
			if err != nil {
				t.Fatal(err)
			}
			repository := &repositoryStub{scenes: []assisted.SceneInput{{SceneID: "scene", Locations: []assisted.SceneLocationInput{{RelativePath: "Matched/film.mp4"}}}}}
			for _, target := range stored {
				repository.targets = append(repository.targets, assisted.PreviewTarget{ID: target.ID, Kind: target.Kind, Name: target.Name, ParentID: target.ParentID})
			}
			preview, err := assisted.New(repository).PreviewAutoTag(ctx, library.ID, assisted.AutoTagPreviewParams{TargetKinds: []string{"tag"}, IncludeAncestors: true, DryRun: true})
			if err != nil {
				t.Fatal(err)
			}
			if len(preview.Proposals) != test.count {
				t.Fatalf("cycle proposals=%d, want %d", len(preview.Proposals), test.count)
			}
			seen := map[string]bool{}
			for _, proposal := range preview.Proposals {
				if seen[proposal.TargetEntityID] {
					t.Fatalf("duplicate ancestor %s", proposal.TargetEntityID)
				}
				seen[proposal.TargetEntityID] = true
				if proposal.TargetEntityID == leaf.ID && proposal.Evidence.MatchedValue != "Matched" {
					t.Fatalf("cycle replaced direct-match evidence: %#v", proposal.Evidence)
				}
			}
			if !seen[leaf.ID] || (test.count == 2 && !seen[parent.ID]) {
				t.Fatalf("missing reachable target: %v", seen)
			}
		})
	}
}

func TestAutoTagPreviewPreservesDeepAncestors(t *testing.T) {
	repository := &repositoryStub{scenes: []assisted.SceneInput{{SceneID: "scene", Locations: []assisted.SceneLocationInput{{RelativePath: "Matched/film.mp4"}}}}}
	for index := 0; index <= 10_000; index++ {
		target := assisted.PreviewTarget{ID: fmt.Sprintf("tag-%05d", index), Kind: storage.CatalogEntityTag, Name: fmt.Sprintf("Ancestor %05d", index)}
		if index == 0 {
			target.Name = "Matched"
		}
		if index < 10_000 {
			target.ParentID = fmt.Sprintf("tag-%05d", index+1)
		}
		repository.targets = append(repository.targets, target)
	}
	preview, err := assisted.New(repository).PreviewAutoTag(context.Background(), "library", assisted.AutoTagPreviewParams{TargetKinds: []string{"tag"}, IncludeAncestors: true, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(preview.Proposals) != len(repository.targets) {
		t.Fatalf("deep hierarchy truncated: got %d, want %d", len(preview.Proposals), len(repository.targets))
	}
	seen := map[string]bool{}
	for _, proposal := range preview.Proposals {
		seen[proposal.TargetEntityID] = true
	}
	for _, target := range repository.targets {
		if !seen[target.ID] {
			t.Fatalf("missing ancestor %s", target.ID)
		}
	}
}
