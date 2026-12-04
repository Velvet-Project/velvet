package storage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"
	"time"
)

// personCoverFixture is a scene whose cover a metadata agent supplies, with
// helpers for the requests a person makes from the scene media panel:
// the automatic frame cover, Use current frame and an upload.
type personCoverFixture struct {
	database *Database
	library  string
	scene    ArtworkRecipe
	assets   int
}

func newPersonCoverFixture(t *testing.T, ctx context.Context) *personCoverFixture {
	t.Helper()
	ranking := newRankingFixture(t, ctx)
	scene := createCoverFixtureScene(t, ctx, ranking.database, ranking.library.ID)
	return &personCoverFixture{database: ranking.database, library: ranking.library.ID,
		scene: ArtworkRecipe{LibraryID: ranking.library.ID, TargetKind: ArtworkTargetScene, TargetID: scene,
			Role: string(ArtworkRoleCover)}}
}

// still requests a new still of the scene's own blob kind under recipe, ready
// or left pending.
func (fixture *personCoverFixture) still(t *testing.T, ctx context.Context, recipe string) GeneratedAsset {
	t.Helper()
	fixture.assets++
	digest := sha256.Sum256([]byte(fmt.Sprintf("person cover still %d", fixture.assets)))
	source, err := fixture.database.CreateLibrarySource(ctx, CreateLibrarySourceParams{LibraryID: fixture.library,
		Name: fmt.Sprintf("Stills %d", fixture.assets), Kind: LibrarySourceKindFilesystem, Locator: t.TempDir(),
		Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := fixture.database.CommitObservedFiles(ctx, []ObservedFile{{LibraryID: fixture.library,
		SourceID: source.ID, RelativePath: "still.png", SHA256: hex.EncodeToString(digest[:]), Size: 10,
		ModifiedAt: time.Now().UTC(), ObservedAt: time.Now().UTC()}}); err != nil {
		t.Fatal(err)
	}
	var blobID string
	if err := fixture.database.sql.QueryRowContext(ctx, fixture.database.bind(`SELECT blob_id FROM file_locations
		WHERE source_id=?`), source.ID).Scan(&blobID); err != nil {
		t.Fatal(err)
	}
	asset, _, _, err := fixture.database.RequestThumbnail(ctx, fixture.library, blobID,
		fmt.Sprintf("person-cover-%d", fixture.assets), ThumbnailParameters{Width: 1280, Height: 720,
			TimestampMS: int64(fixture.assets) * 1000, RecipeVersion: recipe})
	if err != nil {
		t.Fatal(err)
	}
	return asset
}

func (fixture *personCoverFixture) complete(t *testing.T, ctx context.Context, asset GeneratedAsset) {
	t.Helper()
	if _, err := fixture.database.ClaimGeneratedAsset(ctx, asset.ID, asset.JobID); err != nil {
		t.Fatal(err)
	}
	if err := fixture.database.StartGeneratedAssetAttempt(ctx, asset.ID, asset.JobID, "software",
		"software:default:thumbnail:unprobed"); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.database.CompleteGeneratedAsset(ctx, asset.ID, asset.JobID, asset.ID+".jpg",
		strings.Repeat("a", 64), 10); err != nil {
		t.Fatal(err)
	}
}

// agentCover binds a ready metadata agent cover from provider.
func (fixture *personCoverFixture) agentCover(t *testing.T, ctx context.Context, provider, image string) string {
	t.Helper()
	asset := fixture.still(t, ctx, "provider-scene-cover-v1")
	fixture.complete(t, ctx, asset)
	recipe := fixture.scene
	recipe.Version, recipe.PriorityKey = "provider-scene-cover-v1", provider+"/"+image
	if _, err := fixture.database.BindAutomaticArtwork(ctx, recipe, asset.ID, "system:metadata-provider"); err != nil {
		t.Fatal(err)
	}
	return asset.ID
}

// request is a person's request under recipe whose asset is still being made:
// the candidate the scene media panel leaves until it is ready.
func (fixture *personCoverFixture) request(t *testing.T, ctx context.Context, recipe string) GeneratedAsset {
	t.Helper()
	asset := fixture.still(t, ctx, recipe)
	target := fixture.scene
	target.Version = recipe
	if _, err := fixture.database.RetainArtworkCandidate(ctx, target, asset.ID, "person"); err != nil {
		t.Fatal(err)
	}
	return asset
}

// chosen binds a ready asset under recipe as a person's choice, as a request
// whose asset is already ready, or an upload, is bound.
func (fixture *personCoverFixture) chosen(t *testing.T, ctx context.Context, recipe string) string {
	t.Helper()
	asset := fixture.still(t, ctx, recipe)
	fixture.complete(t, ctx, asset)
	target := fixture.scene
	target.Version = recipe
	if _, err := fixture.database.BindArtwork(ctx, target, asset.ID, "person"); err != nil {
		t.Fatal(err)
	}
	return asset.ID
}

func (fixture *personCoverFixture) cover(t *testing.T, ctx context.Context) CatalogArtwork {
	t.Helper()
	artwork, err := fixture.database.GetArtwork(ctx, fixture.library, fixture.scene.TargetKind,
		fixture.scene.TargetID, fixture.scene.Role)
	if err != nil {
		t.Fatal(err)
	}
	return artwork
}

const (
	automaticFrameRecipe = "scene-cover-v1"
	currentFrameRecipe   = "scene-current-frame-v1"
)

// A person's automatic frame cover, still being made when a
// metadata agent's cover is bound, replaces that cover once it is ready (the
// project rule: it was an explicit click). Until then the agent's ready cover
// stays: a cover still being made never replaces a ready one. One database,
// about a second.
func TestAPersonsFrameReplacesAnAgentCoverBoundWhileItWasMade(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newPersonCoverFixture(t, ctx)
	fixture.agentCover(t, ctx, "babepedia", "image-1")
	frame := fixture.request(t, ctx, automaticFrameRecipe)
	// StashDB outranks Babepedia, so this cover is bound now, after the
	// person asked: the binding is newer than their request.
	later := fixture.agentCover(t, ctx, "stashdb", "image-2")
	if cover := fixture.cover(t, ctx); cover.AssetID != later {
		t.Fatalf("cover = %+v; want the agent cover %s bound while the frame was made", cover, later)
	}
	fixture.complete(t, ctx, frame)
	if cover := fixture.cover(t, ctx); cover.AssetID != frame.ID || cover.SelectedBy != "person" {
		t.Fatalf("cover = %+v; want the person's frame %s over the agent cover bound meanwhile", cover, frame.ID)
	}
}

// A person's newer request replaces their earlier choice
// once ready, even with a ready agent candidate ranked first: Use current
// frame to the automatic frame, the automatic frame to Use current frame, and
// an upload to the automatic frame. One database, about a second each.
func TestAPersonsNewerRequestReplacesTheirEarlierChoiceOverAReadyAgentCover(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, earlier, later string }{
		{"current frame to automatic frame", currentFrameRecipe, automaticFrameRecipe},
		{"automatic frame to current frame", automaticFrameRecipe, currentFrameRecipe},
		{"upload to automatic frame", manualArtworkRecipeVersion, automaticFrameRecipe},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			fixture := newPersonCoverFixture(t, ctx)
			fixture.agentCover(t, ctx, "stashdb", "image-1")
			earlier := fixture.chosen(t, ctx, test.earlier)
			if cover := fixture.cover(t, ctx); cover.AssetID != earlier {
				t.Fatalf("cover = %+v; want the person's first choice %s", cover, earlier)
			}
			later := fixture.request(t, ctx, test.later)
			if cover := fixture.cover(t, ctx); cover.AssetID != earlier {
				t.Fatalf("a request still being made replaced the ready choice: %+v", cover)
			}
			fixture.complete(t, ctx, later)
			if cover := fixture.cover(t, ctx); cover.AssetID != later.ID {
				t.Fatalf("cover = %+v; want the person's newer request %s", cover, later.ID)
			}
		})
	}
}

// A person's older request never undoes their newer
// choice: an automatic frame asked for before an upload, ready after it,
// leaves the upload as the cover. One database, about a second.
func TestAPersonsOlderRequestLeavesTheirNewerChoice(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newPersonCoverFixture(t, ctx)
	fixture.agentCover(t, ctx, "stashdb", "image-1")
	frame := fixture.request(t, ctx, automaticFrameRecipe)
	upload := fixture.chosen(t, ctx, manualArtworkRecipeVersion)
	fixture.complete(t, ctx, frame)
	if cover := fixture.cover(t, ctx); cover.AssetID != upload {
		t.Fatalf("cover = %+v; want the newer upload %s kept", cover, upload)
	}
}

// automaticCover binds Velvet's own ready frame cover, the one a scan picks
// with no person's request.
func (fixture *personCoverFixture) automaticCover(t *testing.T, ctx context.Context) string {
	t.Helper()
	asset := fixture.still(t, ctx, automaticFrameRecipe)
	fixture.complete(t, ctx, asset)
	recipe := fixture.scene
	recipe.Version = automaticFrameRecipe
	if _, err := fixture.database.RetainArtworkCandidate(ctx, recipe, asset.ID, "automatic"); err != nil {
		t.Fatal(err)
	}
	if cover := fixture.cover(t, ctx); cover.AssetID != asset.ID {
		t.Fatalf("cover = %+v; want the automatic frame %s", cover, asset.ID)
	}
	return asset.ID
}

// A person asks for frame
// A, then frame B, both still being made. A is ready first and is not bound
// while B, the newer request, is still being made; once B is ready it is the
// cover. Over Velvet's automatic cover, which a newer request outranks, the
// previous rule bound A, whose binding time then postdated B's request and
// rejected B as older. Over an agent's cover or none, A is not bound either.
// One database, about a second each.
func TestAPersonsNewestFrameWinsWhenAnOlderOneIsReadyFirst(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		cover func(*personCoverFixture, *testing.T, context.Context) string
	}{
		{"over the automatic cover", (*personCoverFixture).automaticCover},
		{"over an agent cover", func(fixture *personCoverFixture, t *testing.T, ctx context.Context) string {
			return fixture.agentCover(t, ctx, "stashdb", "image-1")
		}},
		{"no cover", nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			fixture := newPersonCoverFixture(t, ctx)
			before := ""
			if test.cover != nil {
				before = test.cover(fixture, t, ctx)
			}
			older := fixture.request(t, ctx, automaticFrameRecipe)
			newer := fixture.request(t, ctx, currentFrameRecipe)
			fixture.complete(t, ctx, older)
			cover := fixture.cover(t, ctx)
			if cover.AssetID == older.ID || (before != "" && cover.AssetID != before) {
				t.Fatalf("cover = %+v; want the older frame %s not bound while the newer request %s is made",
					cover, older.ID, newer.ID)
			}
			fixture.complete(t, ctx, newer)
			if cover := fixture.cover(t, ctx); cover.AssetID != newer.ID || cover.SelectedBy != "person" {
				t.Fatalf("cover = %+v; want the person's newest request %s", cover, newer.ID)
			}
		})
	}
}

// A cover an earlier version bound from a person's older
// request, after their newer request was made, gives way to the newer one
// once it is ready: choices compare by when they were asked for, not by when
// one was bound. One database, about a second.
func TestAPersonsNewerRequestReplacesAnOlderOneBoundAfterIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newPersonCoverFixture(t, ctx)
	older := fixture.request(t, ctx, automaticFrameRecipe)
	newer := fixture.request(t, ctx, currentFrameRecipe)
	fixture.complete(t, ctx, older)
	// As the earlier rule left it: the older frame bound once ready, after
	// the newer request.
	now := formatTime(time.Now().UTC())
	if _, err := fixture.database.sql.ExecContext(ctx, fixture.database.bind(`INSERT INTO catalog_artwork_bindings
		(library_id,target_kind,target_id,role,asset_id,recipe_version,selected_by,created_at,updated_at)
		VALUES (?,?,?,?,?,?,?,?,?) ON CONFLICT (library_id,target_kind,target_id,role) DO UPDATE
		SET asset_id=excluded.asset_id,recipe_version=excluded.recipe_version,selected_by=excluded.selected_by,
		updated_at=excluded.updated_at`), fixture.library, fixture.scene.TargetKind, fixture.scene.TargetID,
		fixture.scene.Role, older.ID, automaticFrameRecipe, "person", now, now); err != nil {
		t.Fatal(err)
	}
	fixture.complete(t, ctx, newer)
	if cover := fixture.cover(t, ctx); cover.AssetID != newer.ID {
		t.Fatalf("cover = %+v; want the newer request %s over the older one bound after it", cover, newer.ID)
	}
}

// A person asks for frame A, then frame B. When B,
// the newer request, fails (or is canceled), it holds nothing back, so A is
// the cover once A is ready, in either order: A ready first and then B fails,
// where the failure itself ranks the scene again (a reproduction:
// the agent's cover stayed), or B fails first and then A is ready. With no
// cover before, B was bound while it was made; failed, it gives way too. One
// database, about a second each.
func TestAPersonsOlderFrameIsTheCoverWhenTheirNewestRequestFails(t *testing.T) {
	t.Parallel()
	end := map[string]func(*personCoverFixture, *testing.T, context.Context, GeneratedAsset){
		"fails": func(fixture *personCoverFixture, t *testing.T, ctx context.Context, asset GeneratedAsset) {
			t.Helper()
			if err := fixture.database.FailGeneratedAsset(ctx, asset.ID, asset.JobID, "ffmpeg_failed",
				"The frame could not be read."); err != nil {
				t.Fatal(err)
			}
		},
		"is canceled": func(fixture *personCoverFixture, t *testing.T, ctx context.Context, asset GeneratedAsset) {
			t.Helper()
			if err := fixture.database.CancelGeneratedAsset(ctx, asset.ID, asset.JobID); err != nil {
				t.Fatal(err)
			}
		},
	}
	for _, test := range []struct {
		name         string
		agent        bool
		end          string
		olderIsFirst bool
	}{
		{"the older is ready, then the newest fails, over an agent cover", true, "fails", true},
		{"the older is ready, then the newest fails, with no cover", false, "fails", true},
		{"the newest fails, then the older is ready, over an agent cover", true, "fails", false},
		{"the newest fails, then the older is ready, with no cover", false, "fails", false},
		{"the older is ready, then the newest is canceled, over an agent cover", true, "is canceled", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			fixture := newPersonCoverFixture(t, ctx)
			agent := ""
			if test.agent {
				agent = fixture.agentCover(t, ctx, "stashdb", "image-1")
			}
			older := fixture.request(t, ctx, automaticFrameRecipe)
			newer := fixture.request(t, ctx, currentFrameRecipe)
			if test.olderIsFirst {
				fixture.complete(t, ctx, older)
				if cover := fixture.cover(t, ctx); cover.AssetID == older.ID ||
					(agent != "" && cover.AssetID != agent) {
					t.Fatalf("cover = %+v; want the older frame held while the newest is made", cover)
				}
				end[test.end](fixture, t, ctx, newer)
			} else {
				end[test.end](fixture, t, ctx, newer)
				fixture.complete(t, ctx, older)
			}
			if cover := fixture.cover(t, ctx); cover.AssetID != older.ID || cover.Status != string(GeneratedAssetReady) {
				t.Fatalf("cover = %+v; want the older frame %s once the newest request %s", cover, older.ID, test.end)
			}
		})
	}
}
