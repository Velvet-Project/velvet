package storage_test

import (
	"slices"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// Directory search finds a performer by an alias too: names match first, then aliases, and an
// alias match says which alias matched, so a client can show "AKA Corinne"; a cursor walk keeps
// that order (a reported bug: searching "Corinne" did not find Quill Fenwick, whose alias it is).
func TestDirectorySearchFindsAliasesAfterNames(t *testing.T) {
	t.Parallel()
	fixture := newIdentityFixture(t)
	quinn := fixture.performer(fixture.stashdb, "quinn", "Quill Fenwick", claim{field: "aliases", value: []string{"Q Fenwick", "Corinne"}})
	corinne := fixture.performer(fixture.theporndb, "corinne", "Corinne")
	corinnea := fixture.performer(fixture.theporndb, "corinnea", "Corinnea Example")
	fixture.performer(fixture.theporndb, "other", "Somebody Else", claim{field: "aliases", value: []string{"Nobody"}})
	filters := storage.EntityDirectoryFilters{Sort: "name", Direction: "asc", Query: "corinne"}
	page, err := fixture.database.ListCatalogEntityDirectoryPage(fixture.ctx, fixture.library.ID, storage.CatalogEntityPerformer, filters)
	if err != nil {
		t.Fatal(err)
	}
	got, aka := []string{}, map[string]string{}
	for _, item := range page.Items {
		got = append(got, item.ID)
		aka[item.ID] = item.MatchedAlias
	}
	if want := []string{corinne.ID, corinnea.ID, quinn.ID}; !slices.Equal(got, want) || page.Total != 3 {
		t.Fatalf("search order %v (total %d), want names then the alias match %v", got, page.Total, want)
	}
	if aka[quinn.ID] != "Corinne" || aka[corinne.ID] != "" {
		t.Fatalf("matched aliases %v", aka)
	}
	// A cursor walk, one row a page, returns the same order.
	walked := []string{}
	for filters.Limit = 1; ; {
		page, err := fixture.database.ListCatalogEntityDirectoryPage(fixture.ctx, fixture.library.ID, storage.CatalogEntityPerformer, filters)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range page.Items {
			walked = append(walked, item.ID)
		}
		if page.Next == nil || len(walked) > 5 {
			break
		}
		filters.After = page.Next
	}
	if !slices.Equal(walked, got) {
		t.Fatalf("cursor walk %v, want %v", walked, got)
	}
	// The catalog entity list's search finds the alias too.
	listed, err := fixture.database.ListCatalogEntitiesPage(fixture.ctx, storage.ListCatalogEntitiesPageParams{
		LibraryID: fixture.library.ID, Kind: storage.CatalogEntityPerformer, Query: "corinne", Limit: 10})
	if err != nil || len(listed.Items) != 3 {
		t.Fatalf("entity list search %+v %v", listed.Items, err)
	}
}

// The catalog search finds a performer by an alias too, in each query mode, and says which alias
// matched; a title match carries none.
func TestCatalogSearchFindsPerformersByAlias(t *testing.T) {
	t.Parallel()
	fixture := newIdentityFixture(t)
	quinn := fixture.performer(fixture.stashdb, "quinn", "Quill Fenwick", claim{field: "aliases", value: []string{"Ann Corinne", "Corinne"}})
	corinne := fixture.performer(fixture.theporndb, "corinne", "Corinne")
	// The alias shown is one that matches in the search's mode: every alias contains "corinne",
	// but only "Corinne" starts with or equals it.
	for mode, want := range map[string]string{"contains": "Ann Corinne", "prefix": "Corinne", "equals": "Corinne"} {
		page, err := fixture.database.SearchCatalog(fixture.ctx, storage.SearchCatalogParams{LibraryID: fixture.library.ID,
			Query: "corinne", QueryMode: mode, DescriptionState: "any", Kinds: []storage.DiscoveryKind{storage.DiscoveryPerformer},
			Sort: "name", Direction: "asc", Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		aka := map[string]string{}
		for _, item := range page.Items {
			aka[item.ID] = item.MatchedAlias
		}
		if len(page.Items) != 2 || aka[quinn.ID] != want || aka[corinne.ID] != "" {
			t.Fatalf("%s: results %+v", mode, page.Items)
		}
	}
}

// Aliases are searched from three characters of the query's match key: shorter queries match so
// many alias keys (on a large library: "a" 14,000 performers, 600 ms; "an" 6,000, 100 ms or more) that the
// directory read would leave its budget, so they match names only, as they did before aliases were
// searchable. Three characters cost 30 to 55 ms there.
func TestShortSearchesMatchNamesOnly(t *testing.T) {
	t.Parallel()
	fixture := newIdentityFixture(t)
	quinn := fixture.performer(fixture.stashdb, "quinn", "Quill Fenwick", claim{field: "aliases", value: []string{"Corinne"}})
	corinne := fixture.performer(fixture.theporndb, "corinne", "Corinne")
	for _, item := range []struct {
		query string
		want  []string
	}{
		{"co", []string{corinne.ID}},
		{" Co ", []string{corinne.ID}},
		{"cor", []string{corinne.ID, quinn.ID}},
	} {
		page, err := fixture.database.ListCatalogEntityDirectoryPage(fixture.ctx, fixture.library.ID, storage.CatalogEntityPerformer,
			storage.EntityDirectoryFilters{Sort: "name", Direction: "asc", Query: item.query})
		if err != nil {
			t.Fatal(err)
		}
		got := []string{}
		for _, entity := range page.Items {
			got = append(got, entity.ID)
		}
		if !slices.Equal(got, item.want) {
			t.Fatalf("directory %q: %v, want %v", item.query, got, item.want)
		}
		listed, err := fixture.database.ListCatalogEntitiesPage(fixture.ctx, storage.ListCatalogEntitiesPageParams{
			LibraryID: fixture.library.ID, Kind: storage.CatalogEntityPerformer, Query: item.query, Limit: 10})
		if err != nil || len(listed.Items) != len(item.want) {
			t.Fatalf("entity list %q: %+v %v", item.query, listed.Items, err)
		}
		for _, mode := range []string{"contains", "prefix"} {
			found, err := fixture.database.SearchCatalog(fixture.ctx, storage.SearchCatalogParams{LibraryID: fixture.library.ID,
				Query: item.query, QueryMode: mode, DescriptionState: "any", Kinds: []storage.DiscoveryKind{storage.DiscoveryPerformer},
				Sort: "name", Direction: "asc", Limit: 10})
			if err != nil || len(found.Items) != len(item.want) {
				t.Fatalf("catalog search %q %s: %+v %v", item.query, mode, found.Items, err)
			}
		}
	}
}

// The entity list's search says which alias an alias-only match matched, as the directory does.
func TestTheEntityListSaysWhichAliasMatched(t *testing.T) {
	t.Parallel()
	fixture := newIdentityFixture(t)
	quinn := fixture.performer(fixture.stashdb, "quinn", "Quill Fenwick", claim{field: "aliases", value: []string{"Corinne"}})
	page, err := fixture.database.ListCatalogEntitiesPage(fixture.ctx, storage.ListCatalogEntitiesPageParams{LibraryID: fixture.library.ID,
		Kind: storage.CatalogEntityPerformer, Query: "Corinne", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].ID != quinn.ID || page.Items[0].MatchedAlias != "Corinne" {
		t.Fatalf("alias-only entity-list match lacks matchedAlias: %+v", page.Items)
	}
}
