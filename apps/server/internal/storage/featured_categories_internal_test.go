package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/contentcategory"
	"github.com/Velvet-Project/velvet-server/internal/featured"
)

// featuredFixture is a small library whose scenes have fixed added times, so
// "most recently added" is exact rather than dependent on the clock.
type featuredFixture struct {
	database *Database
	library  Library
	blobID   string
	tags     map[string]CatalogEntity
	scenes   map[string]string
	links    map[string][]string
	covers   int
	provider *MetadataProvider
	// withWomen gives each new scene performers: a solo woman, Straight only under
	// rule v3; two women, Gay only, on a scene tagged Gay. women are the two.
	withWomen bool
	women     []CatalogEntity
}

// newFeaturedFixture opens a new database with one library and source.
func newFeaturedFixture(t *testing.T) *featuredFixture {
	t.Helper()
	ctx := context.Background()
	database, err := Open(ctx, Config{DSN: testDSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, CreateLibraryParams{Name: "Featured"})
	if err != nil {
		t.Fatal(err)
	}
	source, err := database.CreateLibrarySource(ctx, CreateLibrarySourceParams{LibraryID: library.ID, Name: "Source",
		Kind: LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := database.CommitObservedFiles(ctx, []ObservedFile{{LibraryID: library.ID, SourceID: source.ID,
		RelativePath: "scene.mp4", SHA256: strings.Repeat("a", 64), Size: 1, ModifiedAt: now, ObservedAt: now}}); err != nil {
		t.Fatal(err)
	}
	locations, err := database.ListFileLocations(ctx, library.ID)
	if err != nil || len(locations) != 1 {
		t.Fatalf("locations: %v %d", err, len(locations))
	}
	return &featuredFixture{database: database, library: library, blobID: locations[0].BlobID,
		tags: map[string]CatalogEntity{}, scenes: map[string]string{}, links: map[string][]string{}}
}

func (fixture *featuredFixture) tag(t *testing.T, name string) CatalogEntity {
	t.Helper()
	created, err := fixture.database.CreateCatalogEntity(context.Background(), CreateCatalogEntityParams{
		LibraryID: fixture.library.ID, Kind: CatalogEntityTag, Name: name})
	if err != nil {
		t.Fatal(err)
	}
	fixture.tags[name] = created
	return created
}

// scene adds a scene added on the given day of November 2026 and tags it.
func (fixture *featuredFixture) scene(t *testing.T, title string, day int, tags ...string) string {
	t.Helper()
	ctx := context.Background()
	graph, err := fixture.database.CreateCanonicalSceneGraph(ctx, CreateCanonicalSceneGraphParams{LibraryID: fixture.library.ID,
		Title: title, Editions: []CreateEditionParams{{Name: "Original", Presentations: []CreatePresentationParams{{
			Kind: "flat", Projection: "rectilinear", StereoLayout: "mono", EyeOrder: "not_applicable", FlatViewMode: "native",
			Renditions: []CreateRenditionParams{{BlobID: fixture.blobID, Label: "Original", DurationMS: 60_000}}}}}}})
	if err != nil {
		t.Fatal(err)
	}
	added := formatTime(time.Date(2026, time.November, day, 12, 0, 0, 0, time.UTC))
	if _, err := fixture.database.sql.ExecContext(ctx, fixture.database.bind(`UPDATE scenes SET created_at=? WHERE id=?`),
		added, graph.Scene.ID); err != nil {
		t.Fatal(err)
	}
	ids := []string{}
	for _, name := range tags {
		ids = append(ids, fixture.tags[name].ID)
	}
	if err := fixture.database.SetSceneCatalogEntities(ctx, graph.Scene.ID, CatalogEntityTag, ids); err != nil {
		t.Fatal(err)
	}
	if fixture.withWomen {
		performers := []string{fixture.woman(t, 0).ID}
		if slices.Contains(tags, "Gay") {
			performers = append(performers, fixture.woman(t, 1).ID)
		}
		if err := fixture.database.SetSceneCatalogEntities(ctx, graph.Scene.ID, CatalogEntityPerformer, performers); err != nil {
			t.Fatal(err)
		}
	}
	fixture.scenes[title] = graph.Scene.ID
	return graph.Scene.ID
}

// woman is the fixture's index-th woman, created with her gender claim on first use.
func (fixture *featuredFixture) woman(t *testing.T, index int) CatalogEntity {
	t.Helper()
	ctx := context.Background()
	if len(fixture.women) == 0 {
		provider, err := fixture.database.CreateMetadataProvider(ctx, CreateMetadataProviderParams{
			LibraryID: fixture.library.ID, Key: "profiles", Name: "Profiles", Version: "1", AllowedFields: []string{"gender"}})
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"Woman", "Partner"} {
			created, err := fixture.database.CreateCatalogEntity(ctx, CreateCatalogEntityParams{
				LibraryID: fixture.library.ID, Kind: CatalogEntityPerformer, Name: name})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := fixture.database.AccumulateMetadataClaims(ctx, provider.ID, created.ID, []ProviderMetadataClaim{{
				Field: "gender", ValueJSON: []byte(`"FEMALE"`), EvidenceJSON: []byte(`{}`), Confidence: 1, Authority: 100,
				ObservedAt: time.Now().UTC()}}); err != nil {
				t.Fatal(err)
			}
			fixture.women = append(fixture.women, created)
		}
	}
	return fixture.women[index]
}

// cover gives a scene a ready cover.
func (fixture *featuredFixture) cover(t *testing.T, title string) {
	t.Helper()
	ctx := context.Background()
	sceneID := fixture.scenes[title]
	recipe, err := fixture.database.ResolveArtworkRecipe(ctx, fixture.library.ID, ArtworkTargetScene, sceneID, string(ArtworkRoleCover))
	if err != nil {
		t.Fatal(err)
	}
	fixture.bindReadyArtwork(t, recipe, "")
}

// bindReadyArtwork completes an artwork request with an optional shared checksum.
func (fixture *featuredFixture) bindReadyArtwork(t *testing.T, recipe ArtworkRecipe, checksum string) string {
	t.Helper()
	ctx := context.Background()
	fixture.covers++
	if checksum == "" {
		checksum = fmt.Sprintf("%064x", fixture.covers)
	}
	asset, job, _, err := fixture.database.RequestThumbnail(ctx, fixture.library.ID, recipe.BlobID, "featured-"+recipe.TargetID,
		ThumbnailParameters{Width: 640, Height: 360, TimestampMS: int64(fixture.covers * 1000), RecipeVersion: recipe.Version})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.database.ClaimGeneratedAsset(ctx, asset.ID, job.ID); err != nil {
		t.Fatal(err)
	}
	if err := fixture.database.StartGeneratedAssetAttempt(ctx, asset.ID, job.ID, "software", "software:cover"); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.database.CompleteGeneratedAsset(ctx, asset.ID, job.ID, asset.ID+".jpg", checksum, 10); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.database.BindArtwork(ctx, recipe, asset.ID, "test"); err != nil {
		t.Fatal(err)
	}
	return asset.ID
}

func TestFeaturedArtworkUsesTaggedFramesAndDistinctSpecificCovers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newFeaturedFixture(t)
	for _, name := range []string{"Sailing", "Climbing", "Surfing", "Water", "Kayaking", "Paddling", "Blonde"} {
		fixture.tag(t, name)
	}
	fixture.curate(t, 6, 0.7, []string{"Sailing", "Climbing", "Surfing", "Kayaking", "Paddling", "Blonde"}, nil)
	commonTags := []string{"Blonde"}
	for n := range 15 {
		name := fmt.Sprintf("Common %d", n)
		fixture.tag(t, name)
		commonTags = append(commonTags, name)
	}
	generic := fixture.scene(t, "Kayaking with 20 tags", 10, append(slices.Clone(commonTags), "Sailing", "Water", "Surfing", "Kayaking")...)
	fixture.scene(t, "Background one", 1, commonTags...)
	fixture.scene(t, "Background two", 1, commonTags...)
	sail := fixture.scene(t, "Sailing", 5, "Sailing")
	climb := fixture.scene(t, "Climbing", 5, "Climbing")
	alternate := fixture.scene(t, "Climbing alternate", 3, "Climbing", "Water")
	olderAlternate := fixture.scene(t, "Climbing older alternate", 2, "Climbing", "Water")
	fixture.tag(t, "Surf break")
	fixture.tag(t, "Surfboard")
	surf := fixture.scene(t, "Surfing marker", 1, "Surfing", "Water", "Paddling", "Surf break", "Surfboard")
	paddle := fixture.scene(t, "Paddling", 1, "Paddling")
	cover := func(scene, checksum string, manual bool) string {
		t.Helper()
		recipe, err := fixture.database.ResolveArtworkRecipe(ctx, fixture.library.ID, ArtworkTargetScene, scene, string(ArtworkRoleCover))
		if err != nil {
			t.Fatal(err)
		}
		if manual {
			recipe.Version = ManualArtworkRecipeVersion
		}
		return fixture.bindReadyArtwork(t, recipe, checksum)
	}
	shared := strings.Repeat("f", 64)
	sailingArtwork := cover(sail, shared, true)
	cover(climb, shared, true)
	cover(paddle, shared, false)
	cover(alternate, "", false)
	alternateArtwork := cover(olderAlternate, "", true)
	kayakingArtwork := cover(generic, "", false)
	surfArtwork := cover(surf, "", false)
	marker, err := fixture.database.CreateSceneMarker(ctx, CreateSceneMarkerParams{
		SceneID: surf, Title: "Surfing", StartMS: 1500, TagIDs: []string{fixture.tags["Surfing"].ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	recipe, err := fixture.database.ResolveArtworkRecipe(ctx, fixture.library.ID, ArtworkTargetMarker, marker.ID, string(ArtworkRoleMarker))
	if err != nil {
		t.Fatal(err)
	}
	var surfChecksum string
	if err := fixture.database.sql.QueryRowContext(ctx, fixture.database.bind(`SELECT checksum FROM generated_assets WHERE id=?`),
		surfArtwork).Scan(&surfChecksum); err != nil {
		t.Fatal(err)
	}
	markerArtwork := fixture.bindReadyArtwork(t, recipe, surfChecksum)
	fixture.refresh(t)
	checkCovers := func(t *testing.T, want []string) {
		t.Helper()
		list, err := fixture.database.ListFeaturedCategories(ctx, fixture.library.ID, contentcategory.All)
		if err != nil {
			t.Fatal(err)
		}
		if len(list.Items) != len(want) {
			t.Fatalf("featured tiles %+v", list.Items)
		}
		for i, asset := range want {
			if list.Items[i].CoverAssetID != asset {
				t.Errorf("cover for %s is %q, want %q", list.Items[i].Name, list.Items[i].CoverAssetID, asset)
			}
		}
	}
	t.Run("current snapshot", func(t *testing.T) {
		checkCovers(t, []string{sailingArtwork, alternateArtwork, markerArtwork, kayakingArtwork, "", ""})
	})
	t.Run("legacy snapshots", func(t *testing.T) {
		category := featuredSnapshotCategory(contentcategory.All)
		snapshot, err := fixture.database.readFeaturedSnapshot(ctx, fixture.library.ID, category)
		if err != nil {
			t.Fatal(err)
		}
		for _, version := range []int{0, 1, 2} {
			t.Run(fmt.Sprint(version), func(t *testing.T) {
				pinned := make(map[string]featured.Pick, len(snapshot.Pinned))
				for id, pick := range snapshot.Pinned {
					switch pick.Name {
					case "Surfing":
						// The stored scene asset carries the tagged marker's checksum even though
						// the two ready assets have different IDs.
						pick.CoverScene, pick.CoverAsset, pick.Covers = surf, surfArtwork, nil
					case "Kayaking", "Blonde":
						pick.CoverScene, pick.CoverAsset, pick.Covers = generic, kayakingArtwork, nil
					}
					pinned[id] = pick
				}
				payload, err := json.Marshal(featuredSnapshotPayload{ArtworkVersion: version, Picks: snapshot.Picks, Pinned: pinned})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := fixture.database.sql.ExecContext(ctx, fixture.database.bind(
					`UPDATE featured_category_snapshots SET picks_json=? WHERE library_id=? AND content_category=?`),
					string(payload), fixture.library.ID, category); err != nil {
					t.Fatal(err)
				}
				checkCovers(t, []string{sailingArtwork, alternateArtwork, surfArtwork, kayakingArtwork, "", ""})
			})
		}
	})
}

func TestFeaturedArtworkKeepsAlternativesThroughPageCapacity(t *testing.T) {
	t.Parallel()
	for _, reserved := range []int{12, featured.MaxPicks - 1} {
		t.Run(fmt.Sprint(reserved), func(t *testing.T) {
			input := featured.Input{
				Tags:      []featured.Tag{{ID: "shared", Name: "Shared"}},
				TagScenes: map[string][]int32{},
				Groups:    [][]string{{"shared"}},
			}
			items := make([]FeaturedCategory, reserved+1)
			var picks []featured.Pick
			for index := range items {
				id := fmt.Sprintf("scene-%d", index)
				checksum := fmt.Sprintf("%064x", index)
				input.Scenes = append(input.Scenes, featured.Scene{
					ID: id, CoverAssetID: "cover-" + id, CoverIdentity: checksum,
					TagCount: 2, AddedUnixNano: int64(reserved - index),
				})
				input.TagScenes["shared"] = append(input.TagScenes["shared"], int32(index))
				if index < reserved {
					picks = append(picks, featured.Pick{Covers: []featured.Cover{{
						SceneID: id, AssetID: "other-cover-" + id, Identity: checksum,
					}}})
				}
			}
			if reserved == featured.MaxPicks-1 {
				// One of the reservations is a marker with the same checksum as a scene cover.
				first := picks[0].Covers[0]
				picks[0].Covers[0].Marker = true
				input.MarkerCovers = map[string][]featured.MarkerCover{
					"shared": {{SceneIndex: 0, AssetID: "marker", Identity: first.Identity}},
				}
			}
			// An additional automatic frame must rank below every selected cover.
			input.TagScenes["shared"] = append(input.TagScenes["shared"], int32(len(input.Scenes)))
			input.Scenes = append(input.Scenes, featured.Scene{
				ID: "frame", CoverAssetID: "automatic-frame", CoverIsFrame: true,
			})
			last, ok := featured.FamilyOf(input, "shared")
			if !ok {
				t.Fatal("missing shared family")
			}
			picks = append(picks, last)

			assignFeaturedCovers(items, picks)
			if want := input.Scenes[reserved].CoverAssetID; items[reserved].CoverAssetID != want {
				t.Fatalf("cover after %d reservations = %q, want %q", reserved, items[reserved].CoverAssetID, want)
			}
			if len(last.Covers) > featured.MaxPicks {
				t.Fatalf("saved %d artwork choices for a maximum of %d tiles", len(last.Covers), featured.MaxPicks)
			}
		})
	}
}

// studio links a scene to a studio, created on first use.
func (fixture *featuredFixture) studio(t *testing.T, title, name string) {
	t.Helper()
	ctx := context.Background()
	entity, ok := fixture.tags["studio:"+name]
	if !ok {
		created, err := fixture.database.CreateCatalogEntity(ctx, CreateCatalogEntityParams{
			LibraryID: fixture.library.ID, Kind: CatalogEntityStudio, Name: name})
		if err != nil {
			t.Fatal(err)
		}
		fixture.tags["studio:"+name], entity = created, created
	}
	if err := fixture.database.SetSceneCatalogEntities(ctx, fixture.scenes[title], CatalogEntityStudio,
		[]string{entity.ID}); err != nil {
		t.Fatal(err)
	}
}

// categorize gives tags a StashDB category the way the stash-box provider
// stores it: a "category" claim from a provider of the library.
func (fixture *featuredFixture) categorize(t *testing.T, category, group string, names ...string) {
	t.Helper()
	ctx := context.Background()
	if fixture.provider == nil {
		provider, err := fixture.database.CreateMetadataProvider(ctx, CreateMetadataProviderParams{
			LibraryID: fixture.library.ID, Key: "stashdb", Name: "StashDB", Version: "1",
			AllowedFields: []string{"category", "aliases"}})
		if err != nil {
			t.Fatal(err)
		}
		fixture.provider = &provider
	}
	provider := *fixture.provider
	value := mustMetadataJSON(ProviderTagCategory{Name: category, Group: group})
	for _, name := range names {
		if _, err := fixture.database.AccumulateMetadataClaims(ctx, provider.ID, fixture.tags[name].ID, []ProviderMetadataClaim{{
			Field: "category", ValueJSON: value, EvidenceJSON: []byte(`{}`), Confidence: 1, Authority: 100,
			ObservedAt: time.Now().UTC()}}); err != nil {
			t.Fatal(err)
		}
	}
}

func (fixture *featuredFixture) curate(t *testing.T, limit int, overlap float64, pinned, hidden []string) {
	t.Helper()
	ids := func(names []string) []string {
		result := []string{}
		for _, name := range names {
			result = append(result, fixture.tags[name].ID)
		}
		return result
	}
	if _, err := fixture.database.SetFeaturedCategoryCuration(context.Background(), fixture.library.ID,
		FeaturedCategoryCuration{Limit: limit, OverlapThreshold: overlap, Pinned: ids(pinned), Hidden: ids(hidden)}); err != nil {
		t.Fatal(err)
	}
}

// refresh recalculates under a lease, as the job service does.
func (fixture *featuredFixture) refresh(t *testing.T) {
	t.Helper()
	if err := fixture.refreshWith(t, nil); err != nil {
		t.Fatal(err)
	}
}

// refreshWith recalculates under a lease with pace and returns the run's error.
func (fixture *featuredFixture) refreshWith(t *testing.T, pace FeaturedCategoryPace) error {
	t.Helper()
	ctx := context.Background()
	// The scenes' stored categories, which the per-category lists read, follow the fixture's writes.
	if err := fixture.database.RefreshContentCategoriesNow(ctx); err != nil {
		t.Fatal(err)
	}
	claim, ok, err := fixture.database.ClaimFeaturedCategoryRun(ctx, fixture.library.ID, "fixture", time.Minute)
	if err != nil || !ok {
		t.Fatalf("claim = %v %v", ok, err)
	}
	runErr := fixture.database.RefreshFeaturedCategories(ctx, fixture.library.ID, claim, pace)
	if err := fixture.database.FinishFeaturedCategoryRun(ctx, fixture.library.ID, claim, time.Now(), ""); err != nil {
		t.Fatal(err)
	}
	return runErr
}

// sceneTotal counts the scenes the featuredCategory filter finds for a tag.
func (fixture *featuredFixture) sceneTotal(t *testing.T, tagID string, category contentcategory.Category) int64 {
	t.Helper()
	if err := fixture.database.RefreshContentCategoriesNow(context.Background()); err != nil {
		t.Fatal(err)
	}
	page, err := fixture.database.ListScenesPage(context.Background(), ListScenesPageParams{LibraryID: fixture.library.ID,
		Limit: 50, FeaturedCategory: tagID, Category: category})
	if err != nil {
		t.Fatal(err)
	}
	return page.Total
}

// featured lists tiles as "Name:scenes:studios[:pinned][:cover title][+members]".
func (fixture *featuredFixture) featured(t *testing.T, category contentcategory.Category) []string {
	t.Helper()
	list, err := fixture.database.ListFeaturedCategories(context.Background(), fixture.library.ID, category)
	if err != nil {
		t.Fatal(err)
	}
	titles := map[string]string{}
	for title, id := range fixture.scenes {
		titles[id] = title
	}
	names := map[string]string{}
	for name, tag := range fixture.tags {
		names[tag.ID] = name
	}
	result := []string{}
	for _, item := range list.Items {
		entry := fmt.Sprintf("%s:%d:%d", item.Name, item.SceneCount, item.StudioCount)
		if item.Pinned {
			entry += ":pinned"
		}
		if item.CoverSceneID != "" {
			entry += ":" + titles[item.CoverSceneID]
		}
		if len(item.TagIDs) > 1 {
			members := []string{}
			for _, id := range item.TagIDs[1:] {
				members = append(members, names[id])
			}
			entry += "+" + strings.Join(members, "+")
		}
		result = append(result, entry)
	}
	return result
}

func TestFeaturedCategoriesCalculation(t *testing.T) {
	fixture := newFeaturedFixture(t)
	ctx := context.Background()
	for _, name := range []string{"Doggy Style", "Doggystyle", "Outdoor", "Backyard", "Brown Hair", "Indoors",
		"Massage", "Gay", "Solo", "Unused"} {
		fixture.tag(t, name)
	}
	fixture.categorize(t, "Position", "ACTION", "Doggy Style")
	fixture.categorize(t, "Location", "SCENE", "Outdoor", "Backyard")
	fixture.categorize(t, "Hair Color", "PEOPLE", "Brown Hair")
	// Backyard sits under Outdoor in the tag hierarchy: a parent link is not a
	// duplicate, so the two stay separate families.
	parent := fixture.tags["Outdoor"].ID
	if _, err := fixture.database.UpdateCatalogEntity(ctx, fixture.tags["Backyard"].ID,
		UpdateCatalogEntityParams{ParentID: &parent}); err != nil {
		t.Fatal(err)
	}
	// Twelve scenes over four studios. Doggy Style and Doggystyle are one
	// family; Backyard's scenes all sit inside Outdoor's; Brown Hair is on
	// every scene but is appearance; Indoors is filler by the fallback list.
	studios := []string{"North", "South", "East", "West"}
	fixture.withWomen = true
	for day := 1; day <= 12; day++ {
		title := fmt.Sprintf("s%02d", day)
		tags := []string{"Brown Hair", "Indoors"}
		switch {
		case day <= 3:
			tags = append(tags, "Doggy Style")
		case day <= 6:
			tags = append(tags, "Doggystyle")
		case day <= 10:
			tags = append(tags, "Outdoor")
		default:
			tags = append(tags, "Massage")
		}
		if day == 7 || day == 8 {
			tags = append(tags, "Backyard")
		}
		if day == 6 {
			tags = append(tags, "Gay")
		}
		if day == 12 {
			tags = append(tags, "Solo")
		}
		fixture.scene(t, title, day, tags...)
		fixture.studio(t, title, studios[day%4])
		if day%2 == 1 {
			fixture.cover(t, title)
		}
	}
	fixture.withWomen = false

	if got := fixture.featured(t, contentcategory.All); len(got) != 0 {
		t.Fatalf("featured before the first calculation = %v", got)
	}
	if due, err := fixture.database.FeaturedCategoryRefreshDue(ctx, fixture.library.ID, time.Now()); err != nil || !due {
		t.Fatalf("a library never calculated is due: %v %v", due, err)
	}
	fixture.refresh(t)

	t.Run("families, eligibility, score, overlap and covers", func(t *testing.T) {
		// Doggy Style (6 scenes, 4 studios) leads; Outdoor (4, 4) next;
		// Backyard overlaps Outdoor completely and Solo sits inside Massage,
		// so both are skipped, as is Gay (one scene, inside Doggy's). Brown
		// Hair (appearance) and Indoors (fallback list) never appear.
		// The featured families each have a rare tag on their cover scene.
		want := []string{"Doggy Style:6:4:s05+Doggystyle", "Outdoor:4:4:s09", "Massage:2:2:s11"}
		if got := fixture.featured(t, contentcategory.All); !slices.Equal(got, want) {
			t.Fatalf("featured = %v, want %v", got, want)
		}
		// Straight leaves out the scene of two women (Gay only, rule v2): the family loses it and the
		// other tile counts stay the same.
		want = []string{"Doggy Style:5:4:s05+Doggystyle", "Outdoor:4:4:s09", "Massage:2:2:s11"}
		if got := fixture.featured(t, contentcategory.Straight); !slices.Equal(got, want) {
			t.Fatalf("straight featured = %v, want %v", got, want)
		}
	})

	t.Run("a family tile opens every member's scenes", func(t *testing.T) {
		members, err := fixture.database.FeaturedCategoryTagIDs(ctx, fixture.library.ID, fixture.tags["Doggy Style"].ID)
		if err != nil || len(members) != 2 {
			t.Fatalf("family members = %v %v", members, err)
		}
		if total := fixture.sceneTotal(t, fixture.tags["Doggy Style"].ID, contentcategory.All); total != 6 {
			t.Fatalf("featured family scenes = %d", total)
		}
		// A link names any member: the family's other tag opens the same
		// scenes, in every content type.
		if total := fixture.sceneTotal(t, fixture.tags["Doggystyle"].ID, contentcategory.All); total != 6 {
			t.Fatalf("a member's link opens %d scenes, want the family's 6", total)
		}
		if total := fixture.sceneTotal(t, fixture.tags["Doggystyle"].ID, contentcategory.Straight); total != 5 {
			t.Fatalf("a member's straight link opens %d scenes, want 5", total)
		}
		// A tag the calculation does not know is its own family.
		if total := fixture.sceneTotal(t, fixture.tags["Backyard"].ID, contentcategory.All); total != 2 {
			t.Fatalf("unpicked tag scenes = %d", total)
		}
		// A family no content type picks or pins (Backyard sits inside
		// Outdoor) still resolves through its stored membership.
		backYard := fixture.tag(t, "Back Yard")
		fixture.refresh(t)
		if total := fixture.sceneTotal(t, backYard.ID, contentcategory.All); total != 2 {
			t.Fatalf("an unpicked family's member opens %d scenes, want Backyard's 2", total)
		}
		if err := fixture.database.DeleteCatalogEntity(ctx, backYard.ID); err != nil {
			t.Fatal(err)
		}
		delete(fixture.tags, "Back Yard")
		fixture.refresh(t)
	})

	t.Run("the recalculation reads in pages and holds no connection between them", func(t *testing.T) {
		before := fixture.featured(t, contentcategory.All)
		page := featuredReadPage
		featuredReadPage = 2
		defer func() { featuredReadPage = page }()
		calls, held := 0, 0
		pace := func(ctx context.Context) error {
			calls++
			// A stream open between pages gets a connection at once.
			if stats := fixture.database.sql.Stats(); stats.InUse != 0 {
				held++
			}
			quick, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			_, err := fixture.database.GetLibrary(quick, fixture.library.ID)
			return err
		}
		if err := fixture.refreshWith(t, pace); err != nil {
			t.Fatal(err)
		}
		if calls < 10 || held != 0 {
			t.Fatalf("pace ran %d times, %d of them holding a connection", calls, held)
		}
		if got := fixture.featured(t, contentcategory.All); !slices.Equal(got, before) {
			t.Fatalf("paged reads changed the result: %v, want %v", got, before)
		}
	})

	t.Run("the read only reads the stored calculation", func(t *testing.T) {
		before := fixture.featured(t, contentcategory.All)
		fixture.scene(t, "late", 20, "Massage")
		fixture.studio(t, "late", "Elsewhere")
		if got := fixture.featured(t, contentcategory.All); !slices.Equal(got, before) {
			t.Fatalf("the read recalculated: %v", got)
		}
		fixture.refresh(t)
		if got := fixture.featured(t, contentcategory.All); got[2] != "Massage:3:3:s11" {
			t.Fatalf("after the recalculation = %v", got)
		}
	})

	t.Run("pins come from the calculation; hides and the cap apply at once", func(t *testing.T) {
		// Pinning Doggystyle pins its family; Unused has no scene; Backyard
		// was never picked, so the calculation counts its family for the pin.
		fixture.curate(t, 4, 0.7, []string{"Backyard", "Doggystyle", "Unused"}, []string{"Outdoor"})
		// Hides apply at once; the new pins need the calculation the save starts.
		if got := fixture.featured(t, contentcategory.All); !slices.Equal(got,
			[]string{"Doggy Style:6:4:s05+Doggystyle", "Massage:3:3:s11"}) {
			t.Fatalf("before the recalculation = %v", got)
		}
		if due, _ := fixture.database.FeaturedCategoryRefreshDue(ctx, fixture.library.ID, time.Now()); !due {
			t.Fatal("a curation change makes the library due")
		}
		fixture.refresh(t)
		want := []string{"Backyard:2:2:pinned:s07", "Doggy Style:6:4:pinned:s05+Doggystyle", "Massage:3:3:s11"}
		if got := fixture.featured(t, contentcategory.All); !slices.Equal(got, want) {
			t.Fatalf("curated featured = %v, want %v", got, want)
		}
		// The cap counts pins.
		fixture.curate(t, 2, 0.7, []string{"Backyard", "Doggystyle"}, nil)
		fixture.refresh(t)
		if got := fixture.featured(t, contentcategory.All); !slices.Equal(got, want[:2]) {
			t.Fatalf("capped featured = %v, want %v", got, want[:2])
		}
		// A pin the content type empties drops out. The combined scene tagged Massage has no
		// performers and no category tag, so it is in All only (rule v2): Straight counts two.
		fixture.curate(t, 3, 0.7, []string{"Gay"}, nil)
		fixture.refresh(t)
		if got := fixture.featured(t, contentcategory.Straight); !slices.Equal(got,
			[]string{"Doggy Style:5:4:s05+Doggystyle", "Outdoor:4:4:s09", "Massage:2:2:s11"}) {
			t.Fatalf("straight curated featured = %v", got)
		}
	})

	t.Run("a hide wins over a pin in the same family", func(t *testing.T) {
		// Saving such a curation is refused, naming both tags.
		_, err := fixture.database.SetFeaturedCategoryCuration(ctx, fixture.library.ID, FeaturedCategoryCuration{
			Limit: 5, OverlapThreshold: 0.7, Pinned: []string{fixture.tags["Doggystyle"].ID},
			Hidden: []string{fixture.tags["Doggy Style"].ID}})
		var conflict *FeaturedCategoryConflictError
		if !errors.As(err, &conflict) || !errors.Is(err, ErrFeaturedCategoryCurationConflict) ||
			conflict.Pairs[0] != [2]string{"Doggystyle", "Doggy Style"} {
			t.Fatalf("conflicting curation: %v", err)
		}
		// One stored before the two tags became a family still hides it.
		current, _ := fixture.database.GetFeaturedCategoryCuration(ctx, fixture.library.ID)
		raw, _ := json.Marshal(FeaturedCategoryCuration{Limit: 5, OverlapThreshold: 0.7, Revision: current.Revision + 1,
			Pinned: []string{fixture.tags["Doggystyle"].ID}, Hidden: []string{fixture.tags["Doggy Style"].ID}})
		if _, err := fixture.database.sql.ExecContext(ctx, fixture.database.bind(`UPDATE server_settings SET value=? WHERE key=?`),
			string(raw), featuredCategoryCurationKey(fixture.library.ID)); err != nil {
			t.Fatal(err)
		}
		fixture.refresh(t)
		if got := fixture.featured(t, contentcategory.All); slices.ContainsFunc(got, func(entry string) bool {
			return strings.HasPrefix(entry, "Doggy")
		}) {
			t.Fatalf("a hidden family was featured through its pin: %v", got)
		}
		// A link saved while the family was featured still opens the whole
		// family after a recalculation that no longer picks it.
		if total := fixture.sceneTotal(t, fixture.tags["Doggystyle"].ID, contentcategory.All); total != 6 {
			t.Fatalf("an unpicked family's old link opens %d scenes, want 6", total)
		}
		fixture.curate(t, 60, 0.7, nil, nil)
		fixture.refresh(t)
	})

	t.Run("the recalculation is due nightly, on a curation change and on many link writes", func(t *testing.T) {
		if due, err := fixture.database.FeaturedCategoryRefreshDue(ctx, fixture.library.ID, time.Now()); err != nil || due {
			t.Fatalf("just calculated: due=%v %v", due, err)
		}
		if due, _ := fixture.database.FeaturedCategoryRefreshDue(ctx, fixture.library.ID, time.Now().Add(25*time.Hour)); !due {
			t.Fatal("a day-old calculation is due")
		}
		// Retagging a scene counts its link writes although the net counts stay.
		before, _ := fixture.database.featuredLinkChanges(ctx, fixture.library.ID)
		scene := fixture.scenes["s01"]
		for range 2 {
			if err := fixture.database.SetSceneCatalogEntities(ctx, scene, CatalogEntityTag,
				[]string{fixture.tags["Doggy Style"].ID, fixture.tags["Brown Hair"].ID, fixture.tags["Indoors"].ID}); err != nil {
				t.Fatal(err)
			}
		}
		if after, _ := fixture.database.featuredLinkChanges(ctx, fixture.library.ID); after-before != 12 {
			t.Fatalf("link writes counted = %d, want 12", after-before)
		}
		if due, _ := fixture.database.FeaturedCategoryRefreshDue(ctx, fixture.library.ID, time.Now()); due {
			t.Fatal("a few link writes are not a large change")
		}
		if _, err := fixture.database.sql.ExecContext(ctx, fixture.database.bind(`UPDATE featured_category_changes
			SET changes=changes+600 WHERE library_id=?`), fixture.library.ID); err != nil {
			t.Fatal(err)
		}
		if due, _ := fixture.database.FeaturedCategoryRefreshDue(ctx, fixture.library.ID, time.Now()); !due {
			t.Fatal("600 link writes since the snapshot are a large change")
		}
		fixture.refresh(t)
		if !largeChange(10_000, 600) || largeChange(10_000, 400) || largeChange(100, 300) || !largeChange(0, -600) {
			t.Fatal("a large change is 5% and at least 500")
		}
	})

	t.Run("every link row changed counts, combines and cascades included", func(t *testing.T) {
		changes := func() int64 {
			value, err := fixture.database.featuredLinkChanges(ctx, fixture.library.ID)
			if err != nil {
				t.Fatal(err)
			}
			return value
		}
		source := fixture.scene(t, "combine-source", 21, "Massage", "Outdoor", "Solo")
		canonical := fixture.scene(t, "combine-canonical", 22, "Massage")
		// Combining moves Outdoor and Solo (two updates) and drops the
		// duplicate Massage (one delete): three rows, not one combine.
		before := changes()
		tx, err := fixture.database.sql.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := fixture.database.mergeSceneIdentityTx(ctx, tx, source, canonical, "test", "combine"); err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		if got := changes() - before; got != 3 {
			t.Fatalf("a combine counted %d link changes, want 3 (rows moved or dropped)", got)
		}
		// Deleting a scene cascades to its three links, each counted.
		before = changes()
		if _, err := fixture.database.sql.ExecContext(ctx, fixture.database.bind(`DELETE FROM scenes WHERE id=?`),
			canonical); err != nil {
			t.Fatal(err)
		}
		if got := changes() - before; got != 3 {
			t.Fatalf("a cascade delete counted %d link changes, want 3", got)
		}
		delete(fixture.scenes, "combine-source")
		delete(fixture.scenes, "combine-canonical")
		fixture.refresh(t)
	})

	t.Run("an older run never replaces a newer snapshot", func(t *testing.T) {
		if _, err := fixture.database.sql.ExecContext(ctx, fixture.database.bind(`UPDATE featured_category_snapshots
			SET input_stamp=?, picks_json=? WHERE library_id=?`), int64(1)<<40, `{"picks":[],"pinned":{}}`,
			fixture.library.ID); err != nil {
			t.Fatal(err)
		}
		// The refused write is not a success: the run says another is needed.
		if err := fixture.refreshWith(t, nil); !errors.Is(err, ErrFeaturedCategoryRerunNeeded) {
			t.Fatalf("a refused snapshot write answered %v, want a rerun", err)
		}
		if got := fixture.featured(t, contentcategory.All); len(got) != 0 {
			t.Fatalf("a run from an older generation replaced the snapshot: %v", got)
		}
		if _, err := fixture.database.sql.ExecContext(ctx, `DELETE FROM featured_category_snapshots`); err != nil {
			t.Fatal(err)
		}
		fixture.refresh(t)
		// Nor one that read an older curation, at the same catalog generation:
		// a save during a run makes that run's snapshot stale.
		if _, err := fixture.database.sql.ExecContext(ctx, fixture.database.bind(`UPDATE featured_category_snapshots
			SET curation_revision=?, picks_json=? WHERE library_id=?`), int64(1)<<62, `{"picks":[],"pinned":{}}`,
			fixture.library.ID); err != nil {
			t.Fatal(err)
		}
		if err := fixture.refreshWith(t, nil); !errors.Is(err, ErrFeaturedCategoryRerunNeeded) {
			t.Fatalf("a run that read an older curation answered %v, want a rerun", err)
		}
		if got := fixture.featured(t, contentcategory.All); len(got) != 0 {
			t.Fatalf("a run that read an older curation replaced the snapshot: %v", got)
		}
		if _, err := fixture.database.sql.ExecContext(ctx, `DELETE FROM featured_category_snapshots`); err != nil {
			t.Fatal(err)
		}
		fixture.refresh(t)
		// Each save stores a larger revision, so a later run wins.
		first, _ := fixture.database.GetFeaturedCategoryCuration(ctx, fixture.library.ID)
		fixture.curate(t, 60, 0.7, nil, nil)
		second, _ := fixture.database.GetFeaturedCategoryCuration(ctx, fixture.library.ID)
		if second.Revision <= first.Revision {
			t.Fatalf("curation revisions %d then %d", first.Revision, second.Revision)
		}
		fixture.refresh(t)
	})

	t.Run("one server holds a library's lease and the outcome is kept", func(t *testing.T) {
		library := fixture.library.ID
		expire := func() {
			t.Helper()
			if _, err := fixture.database.sql.ExecContext(ctx, fixture.database.bind(`UPDATE featured_category_runs
				SET lease_expires_unix=1 WHERE library_id=?`), library); err != nil {
				t.Fatal(err)
			}
		}
		claimA, ok, err := fixture.database.ClaimFeaturedCategoryRun(ctx, library, "server-a", time.Minute)
		if err != nil || !ok {
			t.Fatalf("first claim = %v %v", ok, err)
		}
		// The lease runs by the database's clock: a minute from now.
		var expires int64
		if err := fixture.database.sql.QueryRowContext(ctx, fixture.database.bind(`SELECT lease_expires_unix
			FROM featured_category_runs WHERE library_id=?`), library).Scan(&expires); err != nil {
			t.Fatal(err)
		}
		if drift := time.Until(time.Unix(0, expires)) - time.Minute; drift < -5*time.Second || drift > 5*time.Second {
			t.Fatalf("the lease expires %v from the expected minute", drift)
		}
		if _, ok, _ := fixture.database.ClaimFeaturedCategoryRun(ctx, library, "server-b", time.Minute); ok {
			t.Fatal("a second server took a held lease")
		}
		// A renewal extends a held lease from the database's clock: a lease
		// ten seconds from lapsing is a minute from lapsing again.
		if _, err := fixture.database.sql.ExecContext(ctx, fixture.database.bind(`UPDATE featured_category_runs
			SET lease_expires_unix=`+fixture.database.featuredNowSQL()+`+? WHERE library_id=?`),
			int64(10*time.Second), library); err != nil {
			t.Fatal(err)
		}
		if err := fixture.database.RenewFeaturedCategoryRun(ctx, library, claimA, time.Minute); err != nil {
			t.Fatalf("renewing a held lease: %v", err)
		}
		if err := fixture.database.sql.QueryRowContext(ctx, fixture.database.bind(`SELECT lease_expires_unix
			FROM featured_category_runs WHERE library_id=?`), library).Scan(&expires); err != nil {
			t.Fatal(err)
		}
		if drift := time.Until(time.Unix(0, expires)) - time.Minute; drift < -5*time.Second || drift > 5*time.Second {
			t.Fatalf("the renewed lease expires %v from the expected minute", drift)
		}
		status, err := fixture.database.GetFeaturedCategoryStatus(ctx, library)
		if err != nil || !status.Running || status.ComputedAt == nil {
			t.Fatalf("status while running = %+v %v", status, err)
		}
		// A's lease lapses: B takes the library, and A can neither renew nor
		// publish, so the two never both write a snapshot.
		expire()
		if err := fixture.database.RenewFeaturedCategoryRun(ctx, library, claimA, time.Minute); !errors.Is(err,
			ErrFeaturedCategoryLeaseLost) {
			t.Fatalf("renewing a lapsed lease: %v", err)
		}
		claimB, ok, err := fixture.database.ClaimFeaturedCategoryRun(ctx, library, "server-b", time.Minute)
		if err != nil || !ok || claimB.Epoch != claimA.Epoch+1 {
			t.Fatalf("an expired lease was not taken over: %+v %v %v", claimB, ok, err)
		}
		var computed string
		readComputed := func() string {
			var value string
			if err := fixture.database.sql.QueryRowContext(ctx, fixture.database.bind(`SELECT computed_at
				FROM featured_category_snapshots WHERE library_id=? AND content_category='all'`), library).Scan(&value); err != nil {
				t.Fatal(err)
			}
			return value
		}
		computed = readComputed()
		if err := fixture.database.RefreshFeaturedCategories(ctx, library, claimA, nil); !errors.Is(err, ErrFeaturedCategoryLeaseLost) {
			t.Fatalf("a run whose lease was taken published: %v", err)
		}
		// Not even the same server with an older epoch.
		expire()
		claimA2, ok, err := fixture.database.ClaimFeaturedCategoryRun(ctx, library, "server-a", time.Minute)
		if err != nil || !ok {
			t.Fatalf("reclaim = %v %v", ok, err)
		}
		if err := fixture.database.RefreshFeaturedCategories(ctx, library, claimA, nil); !errors.Is(err, ErrFeaturedCategoryLeaseLost) {
			t.Fatalf("an older epoch of the same server published: %v", err)
		}
		if got := readComputed(); got != computed {
			t.Fatal("a fenced run replaced the snapshot")
		}
		if err := fixture.database.FinishFeaturedCategoryRun(ctx, library, claimB, time.Now(), "stale"); err != nil {
			t.Fatal(err)
		}
		if err := fixture.database.FinishFeaturedCategoryRun(ctx, library, claimA2, time.Now(), "the disk went away"); err != nil {
			t.Fatal(err)
		}
		status, _ = fixture.database.GetFeaturedCategoryStatus(ctx, library)
		if status.Running || status.LastOutcome != "failed" || status.LastError != "the disk went away" ||
			status.LastFinishedAt == nil || status.LastStartedAt == nil {
			t.Fatalf("status after a failed run = %+v", status)
		}
		// A crashed holder frees the library within its lease, not later.
		if _, ok, _ := fixture.database.ClaimFeaturedCategoryRun(ctx, library, "crashed", 50*time.Millisecond); !ok {
			t.Fatal("claim before the crash")
		}
		time.Sleep(120 * time.Millisecond)
		recovered, ok, err := fixture.database.ClaimFeaturedCategoryRun(ctx, library, "server-b", time.Minute)
		if err != nil || !ok {
			t.Fatalf("a crashed holder's lease was not recovered: %v %v", ok, err)
		}
		if err := fixture.database.FinishFeaturedCategoryRun(ctx, library, recovered, time.Now(), ""); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("an installation restore clears the derived state", func(t *testing.T) {
		snapshot, err := fixture.database.ExportInstallationDatabase(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, table := range snapshot.Tables {
			if strings.HasPrefix(table.Name, "featured_category_") {
				t.Fatalf("installation snapshot carries %s", table.Name)
			}
		}
		if _, err := fixture.database.ApplyInstallationDatabase(ctx, snapshot); err != nil {
			t.Fatal(err)
		}
		if due, _ := fixture.database.FeaturedCategoryRefreshDue(ctx, fixture.library.ID, time.Now()); !due {
			t.Fatal("a restored library is due")
		}
		fixture.refresh(t)
	})

	t.Run("curation is validated and forgets deleted tags", func(t *testing.T) {
		performer, err := fixture.database.CreateCatalogEntity(ctx, CreateCatalogEntityParams{LibraryID: fixture.library.ID,
			Kind: CatalogEntityPerformer, Name: "Someone"})
		if err != nil {
			t.Fatal(err)
		}
		outdoor, massage := fixture.tags["Outdoor"].ID, fixture.tags["Massage"].ID
		for name, curation := range map[string]FeaturedCategoryCuration{
			"performer":       {Limit: 5, OverlapThreshold: 0.7, Pinned: []string{performer.ID}},
			"unknown tag":     {Limit: 5, OverlapThreshold: 0.7, Hidden: []string{"00000000-0000-4000-8000-000000000000"}},
			"pinned hidden":   {Limit: 5, OverlapThreshold: 0.7, Pinned: []string{outdoor}, Hidden: []string{outdoor}},
			"duplicate pin":   {Limit: 5, OverlapThreshold: 0.7, Pinned: []string{outdoor, outdoor}},
			"pins over cap":   {Limit: 1, OverlapThreshold: 0.7, Pinned: []string{outdoor, massage}},
			"zero cap":        {Limit: 0, OverlapThreshold: 0.7},
			"cap too large":   {Limit: MaxFeaturedCategoryLimit + 1, OverlapThreshold: 0.7},
			"overlap too low": {Limit: 5, OverlapThreshold: 0.29},
			"overlap above 1": {Limit: 5, OverlapThreshold: 1.01},
		} {
			if _, err := fixture.database.SetFeaturedCategoryCuration(ctx, fixture.library.ID, curation); !errors.Is(err,
				ErrFeaturedCategoryCurationInvalid) {
				t.Errorf("%s: err = %v", name, err)
			}
		}
		if _, err := fixture.database.SetFeaturedCategoryCuration(ctx, "00000000-0000-4000-8000-000000000000",
			DefaultFeaturedCategoryCuration()); !errors.Is(err, ErrLibraryNotFound) {
			t.Fatalf("unknown library: %v", err)
		}
		fixture.curate(t, 10, 0.8, []string{"Unused", "Massage"}, []string{"Outdoor"})
		if err := fixture.database.DeleteCatalogEntity(ctx, fixture.tags["Unused"].ID); err != nil {
			t.Fatal(err)
		}
		curation, err := fixture.database.GetFeaturedCategoryCuration(ctx, fixture.library.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(curation.Pinned, []string{massage}) || !slices.Equal(curation.Hidden, []string{outdoor}) ||
			curation.Limit != 10 || curation.OverlapThreshold != 0.8 {
			t.Fatalf("curation after delete = %#v", curation)
		}
	})
}

// Concurrent curation saves each get the next revision from the database, in
// the statement that writes the setting, so the stored revision never goes
// down.
func TestFeaturedCategoryCurationRevisionsAreAllocatedAtomically(t *testing.T) {
	t.Parallel()
	fixture := newFeaturedFixture(t)
	ctx := context.Background()
	const saves = 12
	type result struct {
		revision int64
		err      error
	}
	results := make(chan result, saves)
	for index := range saves {
		go func() {
			saved, err := fixture.database.SetFeaturedCategoryCuration(ctx, fixture.library.ID,
				FeaturedCategoryCuration{Limit: 10 + index, OverlapThreshold: 0.7})
			results <- result{saved.Revision, err}
		}()
	}
	got := []int64{}
	for range saves {
		item := <-results
		if item.err != nil {
			t.Fatal(item.err)
		}
		got = append(got, item.revision)
	}
	slices.Sort(got)
	for index, revision := range got {
		if revision != int64(index+1) {
			t.Fatalf("revisions = %v, want 1 to %d, each once", got, saves)
		}
	}
	stored, err := fixture.database.GetFeaturedCategoryCuration(ctx, fixture.library.ID)
	if err != nil || stored.Revision != saves {
		t.Fatalf("stored revision = %d %v, want %d", stored.Revision, err, saves)
	}
}

// The link counter is updated once per statement, on a shard
// no other transaction holds, and not at all inside an installation restore.
// Set VELVET_FEATURED_COUNTER_BENCH=1 to also measure a
// 50,000-link bulk insert with no trigger, the round-4 per-row trigger and
// this one.
func TestFeaturedLinkCounting(t *testing.T) {
	t.Parallel()
	fixture := newFeaturedFixture(t)
	ctx := context.Background()
	database := fixture.database
	for index := range 100 {
		fixture.tag(t, fmt.Sprintf("bulk-%03d", index))
	}
	first := fixture.scene(t, "first", 1)
	second := fixture.scene(t, "second", 2)
	third := fixture.scene(t, "third", 3)
	linkAll := func(tx *sql.Tx, sceneID string) {
		t.Helper()
		if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO scene_entity_relationships (scene_id, entity_id, position)
			SELECT ?, id, 0 FROM catalog_entities WHERE library_id=? AND kind='tag'`), sceneID, fixture.library.ID); err != nil {
			t.Fatal(err)
		}
	}
	changes := func() int64 {
		value, err := database.featuredLinkChanges(ctx, fixture.library.ID)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}

	t.Run("one counter write per statement", func(t *testing.T) {
		before := changes()
		tx, err := database.sql.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback() }()
		linkAll(tx, first)
		var writes int64
		if err := tx.QueryRowContext(ctx, `SELECT n_tup_ins + n_tup_upd FROM pg_stat_xact_user_tables
			WHERE relname='featured_category_changes'`).Scan(&writes); err != nil {
			t.Fatal(err)
		}
		if writes != 1 {
			t.Fatalf("100 links in one statement wrote the counter %d times, want once", writes)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		if got := changes() - before; got != 100 {
			t.Fatalf("counted %d link changes, want 100", got)
		}
	})

	t.Run("concurrent writers do not wait on the counter", func(t *testing.T) {
		before := changes()
		holder, err := database.sql.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = holder.Rollback() }()
		linkAll(holder, second)
		writer, err := database.sql.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = writer.Rollback() }()
		if _, err := writer.ExecContext(ctx, `SET LOCAL lock_timeout = '2s'`); err != nil {
			t.Fatal(err)
		}
		// The holder's transaction is still open on the counter it updated.
		linkAll(writer, third)
		if err := writer.Commit(); err != nil {
			t.Fatal(err)
		}
		if err := holder.Commit(); err != nil {
			t.Fatal(err)
		}
		if got := changes() - before; got != 200 {
			t.Fatalf("counted %d link changes, want 200", got)
		}
		var shards int
		if err := database.sql.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM featured_category_changes
			WHERE library_id=?`), fixture.library.ID).Scan(&shards); err != nil || shards < 2 {
			t.Fatalf("shards = %d %v, want at least 2", shards, err)
		}
	})

	t.Run("an installation restore does not count its links", func(t *testing.T) {
		before := changes()
		tx, err := database.sql.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback() }()
		if err := database.pauseFeaturedLinkCountingTx(ctx, tx); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM scene_entity_relationships WHERE scene_id=?`), first); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		if got := changes() - before; got != 0 {
			t.Fatalf("a paused transaction counted %d link changes", got)
		}
		// The pause ended with its transaction.
		if _, err := database.sql.ExecContext(ctx, database.bind(`DELETE FROM scene_entity_relationships WHERE scene_id=?`),
			second); err != nil {
			t.Fatal(err)
		}
		if got := changes() - before; got != 100 {
			t.Fatalf("after the paused transaction counted %d, want 100", got)
		}
	})

	if os.Getenv("VELVET_FEATURED_COUNTER_BENCH") == "1" {
		measureFeaturedLinkCounting(t, fixture)
	}
}

// measureFeaturedLinkCounting times 50,000 links (50 scenes x 1,000 tags)
// inserted in one statement, and as 500 statements of 100 in one
// transaction, with no counting trigger, the round-4 per-row trigger and the
// statement-level trigger. Each figure is the median of three runs.
func measureFeaturedLinkCounting(t *testing.T, fixture *featuredFixture) {
	ctx := context.Background()
	database := fixture.database
	tags := []string{}
	for index := range 1000 {
		tags = append(tags, fixture.tag(t, fmt.Sprintf("bench-%04d", index)).ID)
	}
	scenes := []string{}
	for index := range 50 {
		scenes = append(scenes, fixture.scene(t, fmt.Sprintf("bench-%02d", index), 10))
	}
	execSQL := func(statement string, arguments ...any) {
		t.Helper()
		if _, err := database.sql.ExecContext(ctx, database.bind(statement), arguments...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	dropTriggers := func() {
		for _, name := range []string{"featured_category_links_inserted", "featured_category_links_updated",
			"featured_category_links_deleted", "featured_category_links_changed"} {
			execSQL(`DROP TRIGGER IF EXISTS ` + name + ` ON scene_entity_relationships`)
		}
	}
	install := map[string]func(){
		"no trigger": dropTriggers,
		"round-4 per-row trigger": func() {
			dropTriggers()
			execSQL(`CREATE OR REPLACE FUNCTION featured_category_count_link_change_per_row() RETURNS trigger AS $$
DECLARE
	link_library VARCHAR(36);
BEGIN
	SELECT COALESCE((SELECT library_id FROM catalog_entities WHERE id = NEW.entity_id),
		(SELECT library_id FROM scenes WHERE id = NEW.scene_id)) INTO link_library;
	IF link_library IS NOT NULL AND EXISTS (SELECT 1 FROM libraries WHERE id = link_library) THEN
		INSERT INTO featured_category_changes (library_id, shard, changes) VALUES (link_library, 0, 1)
		ON CONFLICT (library_id, shard) DO UPDATE SET changes = featured_category_changes.changes + 1;
	END IF;
	RETURN NULL;
END
$$ LANGUAGE plpgsql`)
			execSQL(`CREATE TRIGGER featured_category_links_changed AFTER INSERT ON scene_entity_relationships
				FOR EACH ROW EXECUTE FUNCTION featured_category_count_link_change_per_row()`)
		},
		"statement-level trigger": func() {
			dropTriggers()
			tx, err := database.sql.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := database.createFeaturedLinkTriggersTx(ctx, tx); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
		},
	}
	clearLinks := func() {
		// Dropping the links is not part of the measurement.
		tx, err := database.sql.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := database.pauseFeaturedLinkCountingTx(ctx, tx); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(ctx, `ALTER TABLE scene_entity_relationships DISABLE TRIGGER USER`); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM scene_entity_relationships WHERE entity_id IN
			(SELECT id FROM catalog_entities WHERE library_id=? AND name LIKE 'bench-%')`), fixture.library.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(ctx, `ALTER TABLE scene_entity_relationships ENABLE TRIGGER USER`); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	median := func(run func()) time.Duration {
		times := []time.Duration{}
		for range 3 {
			clearLinks()
			started := time.Now()
			run()
			times = append(times, time.Since(started))
		}
		slices.Sort(times)
		return times[1]
	}
	bulk := func() {
		values := []string{}
		for _, scene := range scenes {
			values = append(values, "'"+scene+"'")
		}
		execSQL(`INSERT INTO scene_entity_relationships (scene_id, entity_id, position)
			SELECT scene.id, tag.id, 0 FROM scenes scene CROSS JOIN catalog_entities tag
			WHERE scene.id IN (`+strings.Join(values, ",")+`) AND tag.library_id=? AND tag.name LIKE 'bench-%'`,
			fixture.library.ID)
	}
	batched := func() {
		tx, err := database.sql.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, scene := range scenes {
			for offset := 0; offset < len(tags); offset += 100 {
				values, arguments := []string{}, []any{}
				for _, tag := range tags[offset : offset+100] {
					values = append(values, "(?,?,0)")
					arguments = append(arguments, scene, tag)
				}
				if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO scene_entity_relationships (scene_id, entity_id, position)
					VALUES `+strings.Join(values, ",")), arguments...); err != nil {
					t.Fatal(err)
				}
			}
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"no trigger", "round-4 per-row trigger", "statement-level trigger"} {
		install[name]()
		t.Logf("%-24s one 50k-row statement %8s; 500 statements of 100 in one transaction %8s",
			name, median(bulk).Round(time.Millisecond), median(batched).Round(time.Millisecond))
	}
	// The statement-level figure counted every link.
	install["statement-level trigger"]()
	clearLinks()
	before, err := database.featuredLinkChanges(ctx, fixture.library.ID)
	if err != nil {
		t.Fatal(err)
	}
	bulk()
	if after, _ := database.featuredLinkChanges(ctx, fixture.library.ID); after-before != 50_000 {
		t.Fatalf("the measured trigger counted %d of 50,000 links", after-before)
	}
	clearLinks()
}
