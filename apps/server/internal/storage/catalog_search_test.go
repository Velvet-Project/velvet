package storage_test

import (
	"context"
	"slices"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// newSearchFixture is an identity fixture over sceneCount scenes.
func newSearchFixture(t *testing.T, sceneCount int) *identityFixture {
	t.Helper()
	database, library, scenes := createEntityTestCatalog(t, sceneCount)
	fixture := &identityFixture{t: t, ctx: context.Background(), database: database, library: library, scenes: scenes,
		performerFieldNames: []string{"name", "aliases", "urls", "gender", "birth_date", "external_alias", "country", "disambiguation", "performers"}}
	fixture.stashdb = fixture.provider("stashdb", "StashDB")
	fixture.theporndb = fixture.provider("theporndb", "ThePornDB")
	return fixture
}

func (fixture *identityFixture) retitle(index int, title string) {
	fixture.t.Helper()
	if _, err := fixture.database.UpdateScene(fixture.ctx, fixture.scenes[index].ID, storage.UpdateSceneParams{Title: title}); err != nil {
		fixture.t.Fatal(err)
	}
}

func (fixture *identityFixture) entity(kind storage.CatalogEntityKind, name string) storage.CatalogEntity {
	fixture.t.Helper()
	entity, err := fixture.database.CreateCatalogEntity(fixture.ctx, storage.CreateCatalogEntityParams{
		LibraryID: fixture.library.ID, Kind: kind, Name: name})
	if err != nil {
		fixture.t.Fatal(err)
	}
	return entity
}

func (fixture *identityFixture) link(index int, kind storage.CatalogEntityKind, entities ...storage.CatalogEntity) {
	fixture.t.Helper()
	ids := []string{}
	for _, entity := range entities {
		ids = append(ids, entity.ID)
	}
	if err := fixture.database.SetSceneCatalogEntities(fixture.ctx, fixture.scenes[index].ID, kind, ids); err != nil {
		fixture.t.Fatal(err)
	}
}

// search runs a relevance search and returns the result IDs in order.
func (fixture *identityFixture) search(params storage.SearchCatalogParams) []string {
	fixture.t.Helper()
	page := fixture.searchPage(params)
	ids := []string{}
	for _, item := range page.Items {
		ids = append(ids, item.ID)
	}
	return ids
}

func (fixture *identityFixture) searchPage(params storage.SearchCatalogParams) storage.DiscoveryPage {
	fixture.t.Helper()
	params.LibraryID = fixture.library.ID
	if params.Limit == 0 {
		params.Limit = 50
	}
	if len(params.Kinds) == 0 {
		params.Kinds = []storage.DiscoveryKind{storage.DiscoveryScene}
	}
	page, err := fixture.database.SearchCatalog(fixture.ctx, params)
	if err != nil {
		fixture.t.Fatalf("search %q: %v", params.Query, err)
	}
	return page
}

func (fixture *identityFixture) sceneIDs(indexes ...int) []string {
	ids := []string{}
	for _, index := range indexes {
		ids = append(ids, fixture.scenes[index].ID)
	}
	return ids
}

// Relevance orders an exact title, then a first word, a whole word, a prefix and a word start; a tag
// is weighted at half a title, so an exact tag ranks between a word start and a substring.
func TestCatalogSearchRanksExactThenPrefixThenWordThenSubstring(t *testing.T) {
	t.Parallel()
	fixture := newSearchFixture(t, 7)
	for index, title := range []string{"Silvervelvet", "Velvet", "Velvety Morning", "Into Velvety Dusk", "Under Velvet",
		"Velvet Ridge", "Plain Title"} {
		fixture.retitle(index, title)
	}
	fixture.link(6, storage.CatalogEntityTag, fixture.entity(storage.CatalogEntityTag, "velvet"))
	got := fixture.search(storage.SearchCatalogParams{Query: "velvet"})
	want := fixture.sceneIDs(1, 5, 4, 2, 3, 6, 0)
	if !slices.Equal(got, want) {
		t.Fatalf("velvet ranks %v, want %v", got, want)
	}
	// Relevance is the default with a query.
	page := fixture.searchPage(storage.SearchCatalogParams{Query: "velvet", Sort: ""})
	if page.Items[0].ID != fixture.scenes[1].ID || page.Items[0].Score <= page.Items[1].Score {
		t.Fatalf("default sort is not relevance: %+v", page.Items)
	}
}

// Each word may match a different field: a performer and a studio, a title and a code.
func TestCatalogSearchMatchesEachWordInAnyField(t *testing.T) {
	t.Parallel()
	fixture := newSearchFixture(t, 4)
	fixture.retitle(0, "Harbor Lights")
	fixture.retitle(1, "Harbor Lights")
	fixture.retitle(2, "Summer Garden")
	ana := fixture.entity(storage.CatalogEntityPerformer, "Ana Lopez")
	studio := fixture.entity(storage.CatalogEntityStudio, "Midnight Studios")
	fixture.link(0, storage.CatalogEntityPerformer, ana)
	fixture.link(2, storage.CatalogEntityPerformer, ana)
	fixture.link(2, storage.CatalogEntityStudio, studio)
	code := "ABC-1234"
	if _, err := fixture.database.UpdateScene(fixture.ctx, fixture.scenes[3].ID, storage.UpdateSceneParams{Title: "Coast",
		SceneMetadataPatch: storage.SceneMetadataPatch{StudioCode: &code}}); err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct {
		query string
		want  []int
	}{
		{"lopez harbor", []int{0}},
		{"midnight lopez", []int{2}},
		{"ana garden", []int{2}},
		{"abc-1234", []int{3}},
		{"abc1234", []int{3}},
		{"coast 1234", []int{3}},
		{"scenescene", []int{1, 3, 2}}, // file names without the extension: exact first
		{"lopez nobody", nil},
	} {
		if got := fixture.search(storage.SearchCatalogParams{Query: item.query}); !slices.Equal(got, fixture.sceneIDs(item.want...)) {
			t.Errorf("%q matched %v, want %v", item.query, got, fixture.sceneIDs(item.want...))
		}
	}
	// The scene list's query filter reads the same documents.
	page, err := fixture.database.ListScenesPage(fixture.ctx, storage.ListScenesPageParams{LibraryID: fixture.library.ID,
		Query: "Lopez Harbor", Limit: 10})
	if err != nil || len(page.Items) != 1 || page.Items[0].ID != fixture.scenes[0].ID {
		t.Fatalf("scene list query: %+v %v", page.Items, err)
	}
}

// Case and accents fold both ways; a typo of a long enough word still matches, below exact matches.
func TestCatalogSearchIgnoresAccentsAndToleratesTypos(t *testing.T) {
	t.Parallel()
	fixture := newSearchFixture(t, 3)
	fixture.retitle(0, "Zoë at the Café")
	fixture.retitle(1, "Plain")
	fixture.retitle(2, "Kowalski Kowalski")
	chloe := fixture.entity(storage.CatalogEntityPerformer, "Chloé Dubois")
	fixture.link(1, storage.CatalogEntityPerformer, chloe)
	// The background refresh adds new words to those typos are corrected to.
	storage.WaitForSearchMatchingForTest(fixture.database)
	if _, err := fixture.database.RefreshSearchDocuments(fixture.ctx, 10); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.database.RefreshSearchWords(fixture.ctx); err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct {
		query string
		want  []int
	}{
		{"zoe cafe", []int{0}},
		{"ZOË CAFÉ", []int{0}},
		{"chloe", []int{1}},
		{"Chloé", []int{1}},
		{"kowalsky", []int{2}},
	} {
		if got := fixture.search(storage.SearchCatalogParams{Query: item.query}); !slices.Equal(got, fixture.sceneIDs(item.want...)) {
			t.Errorf("%q matched %v, want %v", item.query, got, fixture.sceneIDs(item.want...))
		}
	}
	performers := fixture.search(storage.SearchCatalogParams{Query: "chloe duboiss",
		Kinds: []storage.DiscoveryKind{storage.DiscoveryPerformer}})
	if !slices.Equal(performers, []string{chloe.ID}) {
		t.Fatalf("performer with an accent and a typo: %v", performers)
	}
}

// A one-word alias is searchable: it finds its performer, says which alias matched, and finds the
// performer's scenes. A performer named the same stays a separate performer.
func TestCatalogSearchFindsPerformersAndScenesByAlias(t *testing.T) {
	t.Parallel()
	fixture := newSearchFixture(t, 3)
	quinn := fixture.performer(fixture.stashdb, "quinn", "Quill Fenwick", claim{field: "aliases", value: []string{"Corinne"}})
	corinne := fixture.performer(fixture.theporndb, "corinne", "Corinne")
	fixture.onScene(0, quinn)
	fixture.onScene(1, corinne)
	page := fixture.searchPage(storage.SearchCatalogParams{Query: "corinne",
		Kinds: []storage.DiscoveryKind{storage.DiscoveryPerformer, storage.DiscoveryScene}})
	performers, scenes := map[string]string{}, []string{}
	for _, item := range page.Items {
		if item.Kind == storage.DiscoveryPerformer {
			performers[item.ID] = item.MatchedAlias
		} else {
			scenes = append(scenes, item.ID)
		}
	}
	if len(performers) != 2 || performers[quinn.ID] != "Corinne" || performers[corinne.ID] != "" {
		t.Fatalf("alias search performers: %+v", page.Items)
	}
	if page.Items[0].ID != corinne.ID {
		t.Fatalf("the performer named Corinne ranks below an alias match: %+v", page.Items)
	}
	slices.Sort(scenes)
	want := fixture.sceneIDs(0, 1)
	slices.Sort(want)
	if !slices.Equal(scenes, want) {
		t.Fatalf("alias search scenes: %v, want %v", scenes, want)
	}
}

// Documents follow renames, alias changes, links, titles and entity merges.
func TestCatalogSearchDocumentsFollowEveryWrite(t *testing.T) {
	t.Parallel()
	fixture := newSearchFixture(t, 2)
	fixture.retitle(0, "Coast")
	fixture.retitle(1, "River")
	performer := fixture.entity(storage.CatalogEntityPerformer, "Mila Strand")
	tag := fixture.entity(storage.CatalogEntityTag, "sunset")
	fixture.link(0, storage.CatalogEntityPerformer, performer)
	fixture.link(0, storage.CatalogEntityTag, tag)
	expect := func(query string, indexes ...int) {
		t.Helper()
		// Renames reach their scenes through the background refresh.
		if _, err := fixture.database.RefreshSearchDocuments(fixture.ctx, 10); err != nil {
			t.Fatal(err)
		}
		if got := fixture.search(storage.SearchCatalogParams{Query: query}); !slices.Equal(got, fixture.sceneIDs(indexes...)) {
			t.Fatalf("%q matched %v, want %v", query, got, fixture.sceneIDs(indexes...))
		}
	}
	expect("strand sunset", 0)
	renamed := "Mila Lindqvist"
	if _, err := fixture.database.UpdateCatalogEntity(fixture.ctx, performer.ID, storage.UpdateCatalogEntityParams{Name: &renamed}); err != nil {
		t.Fatal(err)
	}
	expect("strand")
	expect("lindqvist", 0)
	sunrise := "sunrise"
	if _, err := fixture.database.UpdateCatalogEntity(fixture.ctx, tag.ID, storage.UpdateCatalogEntityParams{Name: &sunrise}); err != nil {
		t.Fatal(err)
	}
	expect("sunset")
	expect("sunrise", 0)
	if _, err := fixture.database.AccumulateMetadataClaims(fixture.ctx, fixture.stashdb.ID, performer.ID,
		[]storage.ProviderMetadataClaim{fixture.value(claim{field: "aliases", value: []string{"Mimi Harbor"}})}); err != nil {
		t.Fatal(err)
	}
	expect("mimi", 0)
	fixture.link(0, storage.CatalogEntityPerformer)
	fixture.link(1, storage.CatalogEntityPerformer, performer)
	expect("lindqvist", 1)
	fixture.retitle(1, "Estuary")
	expect("river")
	expect("estuary lindqvist", 1)
	other := fixture.entity(storage.CatalogEntityPerformer, "Mila Lindqvist")
	fixture.link(0, storage.CatalogEntityPerformer, other)
	if _, err := fixture.database.MergeCatalogEntities(fixture.ctx, performer.ID, other.ID, "same person"); err != nil {
		t.Fatal(err)
	}
	expect("mimi", 0, 1)
}

// Under relevance, a typeahead keeps the best few of each kind, and a full search pages by cursor
// without repeats and counts every kind.
func TestCatalogSearchLimitsEachKindAndPagesByScore(t *testing.T) {
	t.Parallel()
	fixture := newSearchFixture(t, 5)
	for index := range 5 {
		fixture.retitle(index, []string{"Garden", "Garden Party", "Night Garden", "Gardens", "Rose Garden"}[index])
	}
	for _, name := range []string{"Garden Studio", "Gardenia Studio", "Old Garden Studio"} {
		fixture.entity(storage.CatalogEntityStudio, name)
	}
	kinds := []storage.DiscoveryKind{storage.DiscoveryScene, storage.DiscoveryStudio}
	page := fixture.searchPage(storage.SearchCatalogParams{Query: "garden", Kinds: kinds, Limit: 24, PerKindLimit: 2})
	perKind := map[storage.DiscoveryKind]int{}
	for _, item := range page.Items {
		perKind[item.Kind]++
	}
	if perKind[storage.DiscoveryScene] != 2 || perKind[storage.DiscoveryStudio] != 2 || page.HasMore ||
		page.Items[0].ID != fixture.scenes[0].ID {
		t.Fatalf("per-kind page: %+v", page)
	}
	counts := map[storage.DiscoveryKind]int64{}
	for _, count := range page.Counts {
		counts[count.Kind] = count.Total
	}
	if counts[storage.DiscoveryScene] != 5 || counts[storage.DiscoveryStudio] != 3 {
		t.Fatalf("counts: %+v", page.Counts)
	}
	seen := []string{}
	params := storage.SearchCatalogParams{Query: "garden", Kinds: kinds, Limit: 3}
	for range 5 {
		page := fixture.searchPage(params)
		for _, item := range page.Items {
			if slices.Contains(seen, item.ID) {
				t.Fatalf("repeated %s", item.ID)
			}
			seen = append(seen, item.ID)
		}
		if len(page.Counts) != 2 {
			t.Fatalf("a later page lost its counts: %+v", page.Counts)
		}
		if !page.HasMore {
			break
		}
		last := page.Items[len(page.Items)-1]
		params.HasCursor, params.AfterScore, params.AfterValue, params.AfterKind, params.AfterID =
			true, last.Score, last.SortValue, last.Kind, last.ID
	}
	if len(seen) != 8 {
		t.Fatalf("paged %d results, want 8", len(seen))
	}
	for _, invalid := range []storage.SearchCatalogParams{
		{Kinds: kinds, Sort: storage.DiscoverySortRelevance},
		{Query: "garden", Kinds: kinds, Sort: "name", PerKindLimit: 2},
		{Query: "garden", Kinds: kinds, PerKindLimit: 51},
		{Query: "garden", Kinds: kinds, Category: "unknown"},
	} {
		invalid.LibraryID, invalid.Limit = fixture.library.ID, 10
		if _, err := fixture.database.SearchCatalog(fixture.ctx, invalid); err == nil {
			t.Fatalf("accepted %+v", invalid)
		}
	}
}

// Blocked scenes, performers, studios and tags leave the results, with the scenes they are on.
func TestCatalogSearchLeavesOutBlockedContent(t *testing.T) {
	t.Parallel()
	fixture := newSearchFixture(t, 4)
	for index := range 4 {
		fixture.retitle(index, "Lights")
	}
	performer := fixture.entity(storage.CatalogEntityPerformer, "Lights Performer")
	studio := fixture.entity(storage.CatalogEntityStudio, "Lights Studio")
	tag := fixture.entity(storage.CatalogEntityTag, "lights tag")
	fixture.link(0, storage.CatalogEntityPerformer, performer)
	fixture.link(1, storage.CatalogEntityStudio, studio)
	fixture.link(2, storage.CatalogEntityTag, tag)
	all := []storage.DiscoveryKind{storage.DiscoveryScene, storage.DiscoveryPerformer, storage.DiscoveryStudio, storage.DiscoveryTag}
	got := fixture.search(storage.SearchCatalogParams{Query: "lights", Kinds: all, ExcludePerformerIDs: []string{performer.ID},
		ExcludeStudioIDs: []string{studio.ID}, ExcludeTagIDs: []string{tag.ID}, ExcludeSceneIDs: []string{fixture.scenes[3].ID}})
	if len(got) != 0 {
		t.Fatalf("blocked content showed: %v", got)
	}
	got = fixture.search(storage.SearchCatalogParams{Query: "lights", Kinds: all, ExcludeTagIDs: []string{tag.ID}})
	if len(got) != 5 || slices.Contains(got, tag.ID) || slices.Contains(got, fixture.scenes[2].ID) {
		t.Fatalf("a blocked tag: %v", got)
	}
}

// An operator's code or alias override replaces the claims; it does not add to them.
func TestCatalogSearchOverridesReplaceClaims(t *testing.T) {
	t.Parallel()
	fixture := newSearchFixture(t, 1)
	performer := fixture.performer(fixture.stashdb, "nova", "Nova Reyes", claim{field: "aliases", value: []string{"Starlight"}})
	fixture.onScene(0, performer)
	wrong, right := "ABC-999", "ABC-123"
	for _, code := range []*string{&wrong, &right} {
		if _, err := fixture.database.UpdateScene(fixture.ctx, fixture.scenes[0].ID, storage.UpdateSceneParams{Title: "Coast",
			SceneMetadataPatch: storage.SceneMetadataPatch{StudioCode: code}}); err != nil {
			t.Fatal(err)
		}
	}
	if got := fixture.search(storage.SearchCatalogParams{Query: "abc999"}); len(got) != 0 {
		t.Fatalf("a replaced code still matches: %v", got)
	}
	if got := fixture.search(storage.SearchCatalogParams{Query: "abc123"}); len(got) != 1 {
		t.Fatalf("the override code: %v", got)
	}
	if got := fixture.search(storage.SearchCatalogParams{Query: "starlight"}); len(got) != 1 {
		t.Fatalf("the alias claim before an override: %v", got)
	}
	if _, _, err := fixture.database.SetMetadataOverride(fixture.ctx, storage.SetMetadataOverrideParams{EntityID: performer.ID,
		Field: "aliases", Actor: "admin", ValueJSON: []byte(`["Nova R"]`)}); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.database.RefreshSearchDocuments(fixture.ctx, 10); err != nil {
		t.Fatal(err)
	}
	if got := fixture.search(storage.SearchCatalogParams{Query: "starlight", Kinds: []storage.DiscoveryKind{
		storage.DiscoveryScene, storage.DiscoveryPerformer}}); len(got) != 0 {
		t.Fatalf("an alias the override removed still matches: %v", got)
	}
}

// Equal scores page by name, kind and ID without repeats or gaps.
func TestCatalogSearchPagesTiesByCursor(t *testing.T) {
	t.Parallel()
	fixture := newSearchFixture(t, 4)
	for index := range 4 {
		fixture.retitle(index, "Echo")
	}
	fixture.entity(storage.CatalogEntityStudio, "Echo")
	fixture.entity(storage.CatalogEntityTag, "Echo")
	kinds := []storage.DiscoveryKind{storage.DiscoveryScene, storage.DiscoveryStudio, storage.DiscoveryTag}
	all := fixture.search(storage.SearchCatalogParams{Query: "echo", Kinds: kinds})
	if len(all) != 6 {
		t.Fatalf("ties: %v", all)
	}
	paged := []string{}
	params := storage.SearchCatalogParams{Query: "echo", Kinds: kinds, Limit: 1}
	for {
		page := fixture.searchPage(params)
		for _, item := range page.Items {
			paged = append(paged, item.ID)
		}
		if !page.HasMore {
			break
		}
		last := page.Items[len(page.Items)-1]
		params.HasCursor, params.AfterScore, params.AfterValue, params.AfterKind, params.AfterID =
			true, last.Score, last.SortValue, last.Kind, last.ID
	}
	if !slices.Equal(paged, all) {
		t.Fatalf("one at a time %v, at once %v", paged, all)
	}
}

// Entities made in bulk, as imports make them, are searchable at once, and a word of one or two
// characters matches at a word start, not inside one.
func TestCatalogSearchFindsBulkCreatedEntitiesAndMatchesShortWordsAtWordStarts(t *testing.T) {
	t.Parallel()
	fixture := newSearchFixture(t, 1)
	fixture.retitle(0, "Scene 0021")
	created, err := fixture.database.BulkCreateCatalogEntities(fixture.ctx, []storage.CreateCatalogEntityParams{
		{LibraryID: fixture.library.ID, Kind: storage.CatalogEntityPerformer, Name: "Performer 0021"},
		{LibraryID: fixture.library.ID, Kind: storage.CatalogEntityPerformer, Name: "Performer 2100"},
	})
	if err != nil || len(created) != 2 {
		t.Fatalf("bulk create: %v %v", created, err)
	}
	fixture.link(0, storage.CatalogEntityPerformer, created[0])
	kinds := []storage.DiscoveryKind{storage.DiscoveryScene, storage.DiscoveryPerformer}
	if got := fixture.search(storage.SearchCatalogParams{Query: "0021", Kinds: kinds}); len(got) != 2 ||
		!slices.Contains(got, created[0].ID) || !slices.Contains(got, fixture.scenes[0].ID) {
		t.Fatalf("0021: %v", got)
	}
	if got := fixture.search(storage.SearchCatalogParams{Query: "21", Kinds: kinds}); !slices.Equal(got, []string{created[1].ID}) {
		t.Fatalf("21 matched %v, want only the name with a word starting 21", got)
	}
}
