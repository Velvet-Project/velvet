package storage

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/contentcategory"
)

// addDirectoryTies adds performers that tie the fixture on name and on creation
// time, so every sort's ID tie break is walked.
func addDirectoryTies(t *testing.T, ctx context.Context, database *Database) {
	t.Helper()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tie := range []struct {
		id, name   string
		createdMin int
	}{{"pa-2", "Alpha", 5}, {"pa-3", "alpha", 9}, {"pz", "Zulu", 5}} {
		created := formatTime(base.Add(time.Duration(tie.createdMin) * time.Minute))
		if _, err := database.sql.ExecContext(ctx, database.bind(`INSERT INTO catalog_entities
			(id,library_id,kind,name,name_key,description,created_at,updated_at) VALUES (?,?,'performer',?,LOWER(?),'',?,?)`),
			tie.id, defaultLibraryID, tie.name, tie.name, created, created); err != nil {
			t.Fatal(err)
		}
	}
}

// TestEntityDirectoryCursorWalksEverySortWithoutDuplicatesOrGaps:
// for every sort, direction, video filter, category and name search, walking
// the directory page by page through Next returns exactly the unpaged order,
// and every page reports the unpaged total.
func TestEntityDirectoryCursorWalksEverySortWithoutDuplicatesOrGaps(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := Open(ctx, upgradeTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	loadDirectoryLimitFixture(t, ctx, database)
	addDirectoryTies(t, ctx, database)
	const seed = "0123456789abcdef"
	walked := 0
	for _, sort := range []string{"name", "created_at", "sceneCount", "birth_date", "random"} {
		for _, direction := range []string{"asc", "desc"} {
			for _, video := range []string{"", "vr", "flat"} {
				for _, category := range []contentcategory.Category{contentcategory.All, contentcategory.Straight} {
					for _, query := range []string{"", "a"} {
						base := EntityDirectoryFilters{Sort: sort, Direction: direction, Video: video,
							Category: category, Query: query}
						if sort == "random" {
							base.Seed = seed
						}
						whole, err := database.ListCatalogEntityDirectoryPage(ctx, defaultLibraryID, CatalogEntityPerformer, base)
						if err != nil {
							t.Fatalf("%+v: %v", base, err)
						}
						want := entityIDs(whole.Items)
						if whole.Next != nil || whole.Total != int64(len(want)) {
							t.Fatalf("%+v: unpaged read next=%v total=%d of %d", base, whole.Next, whole.Total, len(want))
						}
						for _, limit := range []int{1, 2, 3} {
							filters := base
							filters.Limit = limit
							got := []string{}
							for pages := 0; ; pages++ {
								if pages > len(want)+1 {
									t.Fatalf("%+v: walk does not end", filters)
								}
								page, err := database.ListCatalogEntityDirectoryPage(ctx, defaultLibraryID, CatalogEntityPerformer, filters)
								if err != nil {
									t.Fatalf("%+v: %v", filters, err)
								}
								if page.Total != int64(len(want)) {
									t.Fatalf("%+v: page total %d, want %d", filters, page.Total, len(want))
								}
								if len(page.Items) > limit || (page.Next != nil && len(page.Items) != limit) {
									t.Fatalf("%+v: page of %d items, next=%v", filters, len(page.Items), page.Next)
								}
								got = append(got, entityIDs(page.Items)...)
								if page.Next == nil {
									break
								}
								filters.After = page.Next
							}
							if !slices.Equal(got, want) {
								t.Fatalf("%+v limit %d: walked %v, want %v", base, limit, got, want)
							}
							walked++
						}
					}
				}
			}
		}
	}
	if walked != 5*2*3*2*2*3 {
		t.Fatalf("walked %d combinations", walked)
	}
}

// TestEntityDirectoryCursorSurvivesConcurrentInserts: rows added during a walk
// never repeat or hide a row the walk had not reached yet.
func TestEntityDirectoryCursorSurvivesConcurrentInserts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := Open(ctx, upgradeTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	loadDirectoryLimitFixture(t, ctx, database)
	for _, sort := range []string{"name", "created_at", "sceneCount"} {
		filters := EntityDirectoryFilters{Sort: sort, Direction: "asc", Limit: 2}
		whole, err := database.ListCatalogEntityDirectoryPage(ctx, defaultLibraryID, CatalogEntityPerformer,
			EntityDirectoryFilters{Sort: sort, Direction: "asc"})
		if err != nil {
			t.Fatal(err)
		}
		seen := map[string]int{}
		for step := 0; ; step++ {
			page, err := database.ListCatalogEntityDirectoryPage(ctx, defaultLibraryID, CatalogEntityPerformer, filters)
			if err != nil {
				t.Fatal(err)
			}
			for _, entity := range page.Items {
				seen[entity.ID]++
			}
			if page.Next == nil {
				break
			}
			filters.After = page.Next
			created := formatTime(time.Date(2026, 1, 1, 0, step, 30, 0, time.UTC))
			if _, err := database.sql.ExecContext(ctx, database.bind(`INSERT INTO catalog_entities
				(id,library_id,kind,name,name_key,description,created_at,updated_at) VALUES (?,?,'performer',?,?,'',?,?)`),
				fmt.Sprintf("new-%s-%d", sort, step), defaultLibraryID, fmt.Sprintf("Mid %d", step),
				fmt.Sprintf("mid %d", step), created, created); err != nil {
				t.Fatal(err)
			}
		}
		for id, count := range seen {
			if count != 1 {
				t.Fatalf("%s: %s returned %d times", sort, id, count)
			}
		}
		for _, entity := range whole.Items {
			if seen[entity.ID] != 1 {
				t.Fatalf("%s: %s, present before the walk, was skipped", sort, entity.ID)
			}
		}
	}
}

// TestEntityDirectoryCursorRequiresALimitAndASeededRandom: a cursor without a
// limit, a random cursor without a seed, an invalid seed or an overlong search
// is invalid.
func TestEntityDirectoryCursorRequiresALimitAndASeededRandom(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := Open(ctx, upgradeTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	after := &EntityDirectoryCursor{SortValue: "a", NameKey: "a", ID: "a"}
	for _, filters := range []EntityDirectoryFilters{
		{After: after},
		{Sort: "random", Limit: 2, After: after},
		{Sort: "random", Limit: 2, Seed: "XYZ0123456789abc"},
		{Sort: "random", Limit: 2, Seed: "0123"},
		{Limit: 2, Query: string(make([]rune, MaxEntityDirectoryQueryLength+1))},
	} {
		if _, err := database.ListCatalogEntityDirectoryPage(ctx, defaultLibraryID, CatalogEntityPerformer, filters); err != ErrCatalogEntityInvalid {
			t.Fatalf("%+v: err = %v, want ErrCatalogEntityInvalid", filters, err)
		}
	}
}

func entityIDs(entities []CatalogEntity) []string {
	ids := make([]string, 0, len(entities))
	for _, entity := range entities {
		ids = append(ids, entity.ID)
	}
	return ids
}

// TestEntityDirectoryLettersStartEachLetterWithACursor: each letter's cursor
// continues the name order at that letter's first entity, in both directions
// and under a search, so an A-Z index jumps without the whole directory.
func TestEntityDirectoryLettersStartEachLetterWithACursor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := Open(ctx, upgradeTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	loadDirectoryLimitFixture(t, ctx, database)
	addDirectoryTies(t, ctx, database)
	for _, filters := range []EntityDirectoryFilters{
		{Direction: "asc"}, {Direction: "desc"}, {Direction: "asc", Query: "o"}, {Direction: "desc", Video: "flat"},
	} {
		starts, err := database.ListCatalogEntityDirectoryLetters(ctx, defaultLibraryID, CatalogEntityPerformer, filters)
		if err != nil {
			t.Fatal(err)
		}
		whole, err := database.ListCatalogEntityDirectoryPage(ctx, defaultLibraryID, CatalogEntityPerformer,
			EntityDirectoryFilters{Sort: "name", Direction: filters.Direction, Query: filters.Query, Video: filters.Video})
		if err != nil {
			t.Fatal(err)
		}
		want := []string{}
		for _, entity := range whole.Items {
			if letter := DirectoryLetter(entity.Name); !slices.Contains(want, letter) {
				want = append(want, letter)
			}
		}
		got := []string{}
		for _, start := range starts {
			got = append(got, start.Letter)
			page := filters
			page.Sort, page.Limit, page.After = "name", 1, start.After
			first, err := database.ListCatalogEntityDirectoryPage(ctx, defaultLibraryID, CatalogEntityPerformer, page)
			if err != nil {
				t.Fatal(err)
			}
			if len(first.Items) != 1 || DirectoryLetter(first.Items[0].Name) != start.Letter {
				t.Fatalf("%+v: letter %s starts at %+v", filters, start.Letter, first.Items)
			}
		}
		if !slices.Equal(got, want) || len(got) == 0 {
			t.Fatalf("%+v: letters %v, want %v", filters, got, want)
		}
	}
	for name, letter := range map[string]string{"Émile": "E", "  \"zed\"": "Z", "9 Lives": "#", "!!!": "#", "ßeta": "#"} {
		if got := DirectoryLetter(name); got != letter {
			t.Fatalf("DirectoryLetter(%q) = %q, want %q", name, got, letter)
		}
	}
}

// TestEntityDirectoryParentFilterSplitsStudios keeps top-level or subsidiary
// studios, and is invalid for other kinds.
func TestEntityDirectoryParentFilterSplitsStudios(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := Open(ctx, upgradeTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	for _, studio := range []struct{ id, name, parent string }{{"s1", "Network", ""}, {"s2", "Label", "s1"}, {"s3", "Indie", ""}} {
		var parent any
		if studio.parent != "" {
			parent = studio.parent
		}
		if _, err := database.sql.ExecContext(ctx, database.bind(`INSERT INTO catalog_entities
			(id,library_id,kind,name,name_key,description,parent_id,created_at,updated_at)
			VALUES (?,?,'studio',?,LOWER(?),'',?,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`),
			studio.id, defaultLibraryID, studio.name, studio.name, parent); err != nil {
			t.Fatal(err)
		}
	}
	for parent, want := range map[string][]string{"": {"s3", "s2", "s1"}, "top": {"s3", "s1"}, "subsidiary": {"s2"}} {
		page, err := database.ListCatalogEntityDirectoryPage(ctx, defaultLibraryID, CatalogEntityStudio,
			EntityDirectoryFilters{Parent: parent})
		if err != nil {
			t.Fatal(err)
		}
		if got := entityIDs(page.Items); !slices.Equal(got, want) || page.Total != int64(len(want)) {
			t.Fatalf("parent %q: %v (total %d), want %v", parent, got, page.Total, want)
		}
	}
	for _, filters := range []EntityDirectoryFilters{{Parent: "orphan"}} {
		if _, err := database.ListCatalogEntityDirectoryPage(ctx, defaultLibraryID, CatalogEntityStudio, filters); err != ErrCatalogEntityInvalid {
			t.Fatalf("%+v: %v", filters, err)
		}
	}
	if _, err := database.ListCatalogEntityDirectoryPage(ctx, defaultLibraryID, CatalogEntityPerformer,
		EntityDirectoryFilters{Parent: "top"}); err != ErrCatalogEntityInvalid {
		t.Fatalf("performer parent filter: %v", err)
	}
}
