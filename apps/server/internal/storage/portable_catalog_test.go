package storage_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestPortableCatalogRoundTripIsDeterministicAndIdempotent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	sourceDB, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatalf("open source database: %v", err)
	}
	t.Cleanup(func() { _ = sourceDB.Close() })
	library, err := sourceDB.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Portable source"})
	if err != nil {
		t.Fatalf("create source library: %v", err)
	}
	source, err := sourceDB.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{
		LibraryID: library.ID, Name: "Primary", Kind: storage.LibrarySourceKindFilesystem,
		Locator: "/media/source", Enabled: true,
	})
	if err != nil {
		t.Fatalf("create source: %v", err)
	}
	digest := sha256.Sum256([]byte("portable-scene"))
	sha := hex.EncodeToString(digest[:])
	now := time.Now().UTC()
	if err := sourceDB.CommitObservedFiles(ctx, []storage.ObservedFile{{
		LibraryID: library.ID, SourceID: source.ID, RelativePath: "collection/scene.mp4", SHA256: sha,
		Size: 1234, ModifiedAt: now, ObservedAt: now,
	}}); err != nil {
		t.Fatalf("commit source file: %v", err)
	}
	locations, err := sourceDB.ListFileLocations(ctx, library.ID)
	if err != nil || len(locations) != 1 {
		t.Fatalf("list source locations: %#v, %v", locations, err)
	}
	scene, err := sourceDB.CreateCanonicalSceneGraph(ctx, storage.CreateCanonicalSceneGraphParams{
		LibraryID: library.ID, Title: "Portable scene",
		Aliases: []storage.CreateExternalAliasParams{{Namespace: "fixture", ExternalID: "scene-1"}},
		Editions: []storage.CreateEditionParams{{Name: "Original", Presentations: []storage.CreatePresentationParams{{
			Kind: "vr", Projection: "fisheye_200", HorizontalFOV: 200, VerticalFOV: 200,
			StereoLayout: "mono", EyeOrder: "not_applicable", LensProfile: "MKX200",
			FlatViewMode: "viewport", Renditions: []storage.CreateRenditionParams{{
				BlobID: locations[0].BlobID, Label: "Source", Container: "mp4", VideoCodec: "h264",
				AudioCodec: "aac", Width: 1920, Height: 1080, DurationMS: 10_000,
			}},
		}}}},
	})
	if err != nil {
		t.Fatalf("create scene: %v", err)
	}
	performer, err := sourceDB.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Portable performer",
		Aliases: []storage.CreateCatalogEntityAliasParams{{Namespace: "fixture", ExternalID: "performer-1"}},
		Claims: []storage.CreateMetadataClaimParams{{
			Field: "description", Provider: "fixture", ProviderVersion: "1",
			ValueJSON: json.RawMessage(`"portable claim"`), EvidenceJSON: json.RawMessage(`{"source":"fixture"}`),
			Confidence: 0.9, Authority: 10, ObservedAt: now,
		}},
	})
	if err != nil {
		t.Fatalf("create performer: %v", err)
	}
	if err := sourceDB.SetSceneCatalogEntities(ctx, scene.Scene.ID, storage.CatalogEntityPerformer, []string{performer.ID}); err != nil {
		t.Fatalf("relate performer: %v", err)
	}
	marker, err := sourceDB.CreateSceneMarker(ctx, storage.CreateSceneMarkerParams{
		SceneID: scene.Scene.ID, Title: "Portable marker", TitleLanguage: "en", StartMS: 1000, TagIDs: nil,
		EditionTimings: []storage.SceneMarkerEditionTiming{{EditionID: scene.Editions[0].Edition.ID, StartMS: 1000}},
	})
	if err != nil {
		t.Fatalf("create portable marker: %v", err)
	}

	first, err := sourceDB.ExportPortableCatalog(ctx, library.ID)
	if err != nil {
		t.Fatalf("export portable catalog: %v", err)
	}
	second, err := sourceDB.ExportPortableCatalog(ctx, library.ID)
	if err != nil {
		t.Fatalf("repeat export: %v", err)
	}
	firstJSON, _ := json.Marshal(first)
	secondJSON, _ := json.Marshal(second)
	if string(firstJSON) != string(secondJSON) || first.Manifest.Checksum == "" {
		t.Fatalf("export is not deterministic:\n%s\n%s", firstJSON, secondJSON)
	}
	if err := storage.VerifyPortableCatalog(first); err != nil {
		t.Fatalf("verify export: %v", err)
	}

	targetDB, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatalf("open target database: %v", err)
	}
	t.Cleanup(func() { _ = targetDB.Close() })
	targetLibrary, err := targetDB.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Portable target"})
	if err != nil {
		t.Fatalf("create target library: %v", err)
	}
	targetSource, err := targetDB.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{
		LibraryID: targetLibrary.ID, Name: "Remapped", Kind: storage.LibrarySourceKindFilesystem,
		Locator: "/media/target", Enabled: true,
	})
	if err != nil {
		t.Fatalf("create remapped source: %v", err)
	}
	if err := targetDB.CommitObservedFiles(ctx, []storage.ObservedFile{{
		LibraryID: targetLibrary.ID, SourceID: targetSource.ID, RelativePath: "moved/scene.mp4", SHA256: sha,
		Size: 1234, ModifiedAt: now, ObservedAt: now,
	}}); err != nil {
		t.Fatalf("commit remapped file: %v", err)
	}
	options := storage.PortableCatalogImportOptions{DryRun: true,
		SourceRemap: map[string]string{source.ID: targetSource.ID}, PathRemap: map[string]string{"collection": "moved"}}
	dryRun, err := targetDB.ImportPortableCatalog(ctx, targetLibrary.ID, first, options)
	if err != nil || dryRun.Applied || dryRun.SceneCount != 1 || dryRun.EntityCount != 1 || dryRun.ResolvedLocations != 1 {
		t.Fatalf("dry run was not explanatory: %#v, %v", dryRun, err)
	}
	result, err := targetDB.ImportPortableCatalog(ctx, targetLibrary.ID, first, storage.PortableCatalogImportOptions{})
	if err != nil || !result.Applied {
		t.Fatalf("import portable catalog: %#v, %v", result, err)
	}
	repeated, err := targetDB.ImportPortableCatalog(ctx, targetLibrary.ID, first, storage.PortableCatalogImportOptions{})
	if err != nil || !repeated.Resumed || repeated.Applied {
		t.Fatalf("repeat import was not idempotent: %#v, %v", repeated, err)
	}
	importedScene, err := targetDB.GetCanonicalSceneGraph(ctx, scene.Scene.ID)
	if err != nil || importedScene.Scene.LibraryID != targetLibrary.ID || len(importedScene.Aliases) != 1 {
		t.Fatalf("imported scene identity/alias differs: %#v, %v", importedScene, err)
	}
	importedPresentation := importedScene.Editions[0].Presentations[0].Presentation
	if importedPresentation.Projection != "fisheye_200" || importedPresentation.HorizontalFOV != 200 ||
		importedPresentation.VerticalFOV != 200 || importedPresentation.Rendering.LeftLens.Version != "mkx200-v1" ||
		importedPresentation.Rendering.RightLens.Version != "mkx200-v1" {
		t.Fatalf("imported MKX200 presentation differs: %#v", importedPresentation)
	}
	importedEntity, err := targetDB.GetCatalogEntityGraph(ctx, performer.ID)
	if err != nil || importedEntity.Entity.LibraryID != targetLibrary.ID || len(importedEntity.Aliases) != 1 ||
		len(importedEntity.Claims) != 1 || len(importedEntity.Scenes) != 1 || importedEntity.Scenes[0].ID != scene.Scene.ID {
		t.Fatalf("imported entity graph differs: %#v, %v", importedEntity, err)
	}
	importedMarker, err := targetDB.GetSceneMarker(ctx, marker.ID)
	if err != nil || len(importedMarker.EditionTimings) != 1 || importedMarker.EditionTimings[0].StartMS != 1000 ||
		importedMarker.TitleLanguage != "en" {
		t.Fatalf("imported marker timeline differs: %#v, %v", importedMarker, err)
	}
}

func TestPortableCatalogRejectsUnsupportedVersionAndTampering(t *testing.T) {
	t.Parallel()
	snapshot := storage.PortableCatalogSnapshot{Manifest: storage.PortableCatalogManifest{
		Format: storage.PortableCatalogFormat, Version: storage.PortableCatalogVersion + 1,
	}}
	if err := storage.VerifyPortableCatalog(snapshot); !errors.Is(err, storage.ErrPortableCatalogVersion) {
		t.Fatalf("unsupported version error = %v", err)
	}
	snapshot.Manifest.Version = storage.PortableCatalogVersion
	snapshot.Manifest.Checksum = "bad"
	if err := storage.VerifyPortableCatalog(snapshot); !errors.Is(err, storage.ErrPortableCatalogChecksum) {
		t.Fatalf("tamper error = %v", err)
	}
}

func TestPortableCatalogImportValidatesHierarchy(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name           string
		kind           storage.CatalogEntityKind
		parent         string
		secondParent   string
		secondKind     storage.CatalogEntityKind
		existingParent bool
		foreignParent  bool
		want           error
	}{
		{name: "self-parent", kind: storage.CatalogEntityStudio, parent: "child", want: storage.ErrCatalogHierarchyCycle},
		{name: "two-node-cycle", kind: storage.CatalogEntityTag, parent: "parent", secondParent: "child", want: storage.ErrCatalogHierarchyCycle},
		{name: "performer-parent", kind: storage.CatalogEntityPerformer, parent: "parent", want: storage.ErrCatalogRelationshipInvalid},
		{name: "group-parent", kind: storage.CatalogEntityGroup, parent: "parent", want: storage.ErrCatalogRelationshipInvalid},
		{name: "different-kind", kind: storage.CatalogEntityStudio, parent: "parent", secondKind: storage.CatalogEntityTag, want: storage.ErrCatalogRelationshipInvalid},
		{name: "missing-parent", kind: storage.CatalogEntityStudio, parent: "missing", want: storage.ErrCatalogRelationshipInvalid},
		{name: "foreign-library-parent", kind: storage.CatalogEntityStudio, parent: "parent", existingParent: true, foreignParent: true, want: storage.ErrCatalogRelationshipInvalid},
		{name: "existing-parent", kind: storage.CatalogEntityStudio, parent: "parent", existingParent: true},
		{name: "studio-hierarchy", kind: storage.CatalogEntityStudio, parent: "parent"},
		{name: "tag-hierarchy", kind: storage.CatalogEntityTag, parent: "parent"},
	} {
		for _, dryRun := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/dryRun=%t", test.name, dryRun), func(t *testing.T) {
				ctx := context.Background()
				database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = database.Close() })
				library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Import target"})
				if err != nil {
					t.Fatal(err)
				}
				now := time.Now().UTC()
				entity := func(id string, kind storage.CatalogEntityKind, parent string) storage.PortableCatalogEntity {
					value := storage.CatalogEntity{ID: id, LibraryID: "supplier-library", Kind: kind, Name: id, CreatedAt: now, UpdatedAt: now}
					if parent != "" {
						value.ParentID = &parent
					}
					return storage.PortableCatalogEntity{Entity: value}
				}
				entities := []storage.PortableCatalogEntity{entity("child", test.kind, test.parent)}
				parentKind := test.secondKind
				if parentKind == "" {
					parentKind = test.kind
				}
				parentID := "parent"
				if test.existingParent {
					parentLibrary := library.ID
					if test.foreignParent {
						foreign, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Other library"})
						if err != nil {
							t.Fatal(err)
						}
						parentLibrary = foreign.ID
					}
					parent, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{LibraryID: parentLibrary, Kind: parentKind, Name: "Existing parent"})
					if err != nil {
						t.Fatal(err)
					}
					parentID = parent.ID
					entities[0].Entity.ParentID = &parentID
				} else if test.parent == "parent" {
					entities = append(entities, entity("parent", parentKind, test.secondParent))
				}
				snapshot, err := storage.FinalizePortableCatalog(storage.PortableCatalogSnapshot{
					Entities: entities,
					Scenes:   []storage.PortableCatalogScene{{Scene: storage.Scene{ID: "import-scene", Title: "Rollback witness", CreatedAt: now, UpdatedAt: now}}},
				})
				if err != nil {
					t.Fatal(err)
				}
				if err := storage.VerifyPortableCatalog(snapshot); err != nil {
					t.Fatal(err)
				}
				result, err := database.ImportPortableCatalog(ctx, library.ID, snapshot, storage.PortableCatalogImportOptions{DryRun: dryRun})
				if !errors.Is(err, test.want) {
					t.Errorf("import hierarchy: got %v, want %v (applied=%t)", err, test.want, result.Applied)
				}
				shouldApply := test.want == nil && !dryRun
				if result.Applied != shouldApply {
					t.Errorf("applied=%t, want %t", result.Applied, shouldApply)
				}
				graph, graphErr := database.GetCatalogEntityGraph(ctx, "child")
				_, sceneErr := database.GetCanonicalSceneGraph(ctx, "import-scene")
				if shouldApply {
					if graphErr != nil || graph.Entity.ParentID == nil || *graph.Entity.ParentID != parentID || sceneErr != nil {
						t.Fatalf("valid hierarchy not imported: %#v, %v, %v", graph.Entity, graphErr, sceneErr)
					}
				} else {
					for _, value := range entities {
						if _, err := database.GetCatalogEntityGraph(ctx, value.Entity.ID); !errors.Is(err, storage.ErrCatalogEntityNotFound) {
							t.Errorf("rejected/dry-run entity %s survived: %v", value.Entity.ID, err)
						}
					}
					if !errors.Is(sceneErr, storage.ErrSceneNotFound) {
						t.Errorf("rejected/dry-run scene survived: %v", sceneErr)
					}
				}
			})
		}
	}
}

func TestPortableCatalogImportPreservesHierarchyDepthCeiling(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Deep hierarchy"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	entities := make([]storage.PortableCatalogEntity, 10_001)
	for index := range entities {
		value := storage.CatalogEntity{ID: fmt.Sprintf("node-%05d", index), Name: fmt.Sprintf("Node %05d", index), Kind: storage.CatalogEntityTag, CreatedAt: now, UpdatedAt: now}
		if index > 0 {
			parent := entities[index-1].Entity.ID
			value.ParentID = &parent
		}
		entities[index].Entity = value
	}
	snapshot, err := storage.FinalizePortableCatalog(storage.PortableCatalogSnapshot{Entities: entities})
	if err != nil {
		t.Fatal(err)
	}
	for _, dryRun := range []bool{true, false} {
		if result, err := database.ImportPortableCatalog(ctx, library.ID, snapshot, storage.PortableCatalogImportOptions{DryRun: dryRun}); err != nil || result.Applied == dryRun {
			t.Fatalf("10,000 ancestors rejected (dryRun=%t): applied=%t, %v", dryRun, result.Applied, err)
		}
	}
	parent := entities[len(entities)-1].Entity.ID
	child := storage.CatalogEntity{ID: "too-deep", Name: "Too deep", Kind: storage.CatalogEntityTag, ParentID: &parent, CreatedAt: now, UpdatedAt: now}
	snapshot, err = storage.FinalizePortableCatalog(storage.PortableCatalogSnapshot{Entities: []storage.PortableCatalogEntity{{Entity: child}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, dryRun := range []bool{true, false} {
		if _, err := database.ImportPortableCatalog(ctx, library.ID, snapshot, storage.PortableCatalogImportOptions{DryRun: dryRun}); !errors.Is(err, storage.ErrCatalogHierarchyCycle) {
			t.Fatalf("10,001 existing ancestors accepted (dryRun=%t): %v", dryRun, err)
		}
	}
}
