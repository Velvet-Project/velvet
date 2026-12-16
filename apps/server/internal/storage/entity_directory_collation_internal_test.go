package storage

import (
	"context"
	"fmt"
	"slices"
	"testing"
)

// collationNames sort differently under a byte-order (C) collation and a linguistic one
// (en_US.utf8 on glibc): spaces and punctuation, accents, case, digits against letters.
var collationNames = []string{"Ada", "a b", "ab", "Émile", "eve", "Zed", "'Bob", "_x", "10 Guys",
	"9 Lives", "O'Neil", "Oneil", "Åsa", "ß", "Ω", "zz top", "Zz-Top"}

// walkDirectory reads filters page by page through Next and returns the IDs in walk order.
func walkDirectory(t *testing.T, ctx context.Context, database *Database, filters EntityDirectoryFilters, limit int) []string {
	t.Helper()
	filters.Limit = limit
	ids := []string{}
	for pages := 0; ; pages++ {
		if pages > len(collationNames)+2 {
			t.Fatalf("%+v: walk does not end", filters)
		}
		page, err := database.ListCatalogEntityDirectoryPage(ctx, defaultLibraryID, CatalogEntityPerformer, filters)
		if err != nil {
			t.Fatalf("%+v: %v", filters, err)
		}
		ids = append(ids, entityIDs(page.Items)...)
		if page.Next == nil {
			return ids
		}
		filters.After = page.Next
	}
}

// The directory's keyset cursor compares name keys and sort values in the database, with the
// collation its ORDER BY uses, so a walk is the unpaged order whatever the database's collation.
// PostgreSQL images differ here: Alpine's musl collates close to byte order, Debian's
// glibc en_US.utf8 does not. Scene counts are compared as numbers, so 10 follows 9.
func TestEntityDirectoryKeysetAgreesWithItsOrderUnderTheDatabaseCollation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := Open(ctx, upgradeTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	var collation string
	if err := database.sql.QueryRowContext(ctx, `SELECT datcollate FROM pg_database WHERE datname = current_database()`).Scan(&collation); err != nil {
		t.Fatal(err)
	}
	t.Logf("database collation %q", collation)

	sceneCounts := map[int]int{0: 10, 1: 9, 2: 11, 3: 2, 4: 10}
	for index, name := range collationNames {
		id := fmt.Sprintf("col-%02d", index)
		created := fmt.Sprintf("2026-01-01T00:%02d:00Z", index%5)
		if _, err := database.sql.ExecContext(ctx, database.bind(`INSERT INTO catalog_entities
			(id,library_id,kind,name,name_key,description,created_at,updated_at) VALUES (?,?,'performer',?,LOWER(?),'',?,?)`),
			id, defaultLibraryID, name, name, created, created); err != nil {
			t.Fatal(err)
		}
		for scene := range sceneCounts[index] {
			sceneID := fmt.Sprintf("%s-scene-%02d", id, scene)
			if _, err := database.sql.ExecContext(ctx, database.bind(`INSERT INTO scenes (id,library_id,title,created_at,updated_at)
				VALUES (?,?,?,?,?)`), sceneID, defaultLibraryID, sceneID, created, created); err != nil {
				t.Fatal(err)
			}
			if _, err := database.sql.ExecContext(ctx, database.bind(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position)
				VALUES (?,?,0)`), sceneID, id); err != nil {
				t.Fatal(err)
			}
		}
	}

	for _, sort := range []string{"name", "created_at", "sceneCount", "random"} {
		for _, direction := range []string{"asc", "desc"} {
			filters := EntityDirectoryFilters{Sort: sort, Direction: direction, Seed: "0123456789abcdef"}
			whole, err := database.ListCatalogEntityDirectoryPage(ctx, defaultLibraryID, CatalogEntityPerformer, filters)
			if err != nil {
				t.Fatal(err)
			}
			want := entityIDs(whole.Items)
			if sort == "name" && direction == "asc" {
				order := make([]string, len(whole.Items))
				for index, item := range whole.Items {
					order[index] = item.Name
				}
				t.Logf("name order under %q: %q", collation, order)
			}
			if len(want) != len(collationNames) {
				t.Fatalf("%s %s: %d of %d entities", sort, direction, len(want), len(collationNames))
			}
			if sort == "sceneCount" {
				for index := 1; index < len(whole.Items); index++ {
					previous, current := whole.Items[index-1].SceneCount, whole.Items[index].SceneCount
					if (direction == "desc" && current > previous) || (direction == "asc" && current < previous) {
						t.Fatalf("sceneCount %s orders %d after %d", direction, current, previous)
					}
				}
			}
			for _, limit := range []int{1, 2, 3} {
				if got := walkDirectory(t, ctx, database, filters, limit); !slices.Equal(got, want) {
					t.Fatalf("%s %s limit %d under %q: walk\n%v\nwant the unpaged order\n%v", sort, direction, limit, collation, got, want)
				}
			}
		}
	}

	// Each letter's start is a row with that letter, and the whole order's letters agree.
	for _, direction := range []string{"asc", "desc"} {
		filters := EntityDirectoryFilters{Sort: "name", Direction: direction}
		order, err := database.ListCatalogEntityDirectoryOrder(ctx, defaultLibraryID, CatalogEntityPerformer, filters)
		if err != nil {
			t.Fatal(err)
		}
		names := map[string]string{}
		for index, name := range collationNames {
			names[fmt.Sprintf("col-%02d", index)] = name
		}
		if len(order.IDs) != len(names) {
			t.Fatal("directory lost entries")
		}
		for i := 1; i < len(order.IDs); i++ {
			prev, next := DirectoryLetter(names[order.IDs[i-1]]), DirectoryLetter(names[order.IDs[i]])
			if direction == "asc" && prev > next || direction == "desc" && prev < next {
				t.Fatalf("%s: %s followed by %s", direction, prev, next)
			}
		}
		for _, start := range order.LetterStarts {
			if got := DirectoryLetter(names[order.IDs[start.Index]]); got != start.Letter {
				t.Fatalf("%s: letter %s starts at %q (letter %s)", direction, start.Letter, names[order.IDs[start.Index]], got)
			}
		}
		starts, err := database.ListCatalogEntityDirectoryLetters(ctx, defaultLibraryID, CatalogEntityPerformer, filters)
		if err != nil {
			t.Fatal(err)
		}
		for _, start := range starts {
			page, err := database.ListCatalogEntityDirectoryPage(ctx, defaultLibraryID, CatalogEntityPerformer,
				EntityDirectoryFilters{Sort: "name", Direction: direction, Limit: 1, After: start.After})
			if err != nil {
				t.Fatal(err)
			}
			if len(page.Items) != 1 || DirectoryLetter(page.Items[0].Name) != start.Letter {
				t.Fatalf("%s: letter %s's cursor opens at %v", direction, start.Letter, page.Items)
			}
		}
	}
}
