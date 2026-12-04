package storage

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestRemovingOneMergedFileKeepsTheOtherRendition(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := Open(ctx, Config{DSN: testDSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, CreateLibraryParams{Name: "Merged versions"})
	if err != nil {
		t.Fatal(err)
	}
	source, err := database.CreateLibrarySource(ctx, CreateLibrarySourceParams{
		LibraryID: library.ID, Name: "Videos", Kind: LibrarySourceKindFilesystem,
		Locator: t.TempDir(), Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for index, name := range []string{"4k.mp4", "1080p.mp4"} {
		if err := database.CommitObservedFiles(ctx, []ObservedFile{{
			LibraryID: library.ID, SourceID: source.ID, RelativePath: name,
			SHA256: strings.Repeat(string(rune('a'+index)), 64), Size: int64(index + 1),
			ModifiedAt: now, ObservedAt: now,
		}}); err != nil {
			t.Fatal(err)
		}
	}
	locations, err := database.ListFileLocations(ctx, library.ID)
	if err != nil || len(locations) != 2 {
		t.Fatalf("list versions: %#v %v", locations, err)
	}
	aliases := []CreateExternalAliasParams{{Namespace: "stashdb", ExternalID: "shared-scene"}}
	var canonicalID string
	for _, location := range locations {
		graph, err := database.CreateCanonicalSceneGraph(ctx, CreateCanonicalSceneGraphParams{
			LibraryID: library.ID, Title: "Same scene",
			Editions: []CreateEditionParams{{Name: location.RelativePath,
				Presentations: []CreatePresentationParams{{
					Kind: "flat", Projection: "rectilinear", StereoLayout: "mono", EyeOrder: "not_applicable",
					FlatViewMode: "native", Renditions: []CreateRenditionParams{{
						BlobID: location.BlobID, Label: location.RelativePath,
					}},
				}},
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if canonicalID == "" {
			canonicalID = graph.Scene.ID
		}
		presentation := graph.Editions[0].Presentations[0]
		if _, err := database.sql.ExecContext(ctx, database.bind(`INSERT INTO scanner_renditions
			(library_id,blob_id,scene_id,presentation_id,rendition_id,managed,created_at,updated_at)
			VALUES (?,?,?,?,?,?,?,?)`), library.ID, location.BlobID, graph.Scene.ID,
			presentation.Presentation.ID, presentation.Renditions[0].Rendition.ID, true, formatTime(now), formatTime(now)); err != nil {
			t.Fatal(err)
		}
		if _, err := database.UpdateScene(ctx, graph.Scene.ID, UpdateSceneParams{
			Title: graph.Scene.Title, Actor: "operator", Aliases: &aliases,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := database.RemoveFileCatalogMetadata(ctx, library.ID, locations[0].ID); err != nil {
		t.Fatal(err)
	}
	graph, err := database.GetCanonicalSceneGraph(ctx, canonicalID)
	if err != nil || len(graph.Editions) != 1 || graph.Editions[0].Presentations[0].Renditions[0].Rendition.BlobID != locations[1].BlobID {
		t.Fatalf("removing one file removed another version: %#v %v", graph, err)
	}
}
