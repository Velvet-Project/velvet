package storage

import (
	"context"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/contentcategory"
)

// A solo woman or man is Straight only. A server that
// stored rule v2's values (a solo woman Straight and Gay) computes every scene again on upgrade:
// the migration queues them all, so the lists, the memberships and the featured categories follow
// within the drain, not at the next six-hourly reconciliation.
func TestRuleV3MigrationQueuesEveryScene(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	config := upgradeTestConfig(t)
	database, err := Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	fixture := &contentRefreshFixture{t: t, database: database}
	fixture.library, err = database.CreateLibrary(ctx, CreateLibraryParams{Name: "Rule v3"})
	if err != nil {
		t.Fatal(err)
	}
	fixture.source, err = database.CreateLibrarySource(ctx, CreateLibrarySourceParams{LibraryID: fixture.library.ID,
		Name: "Media", Kind: LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	fixture.provider, err = database.CreateMetadataProvider(ctx, CreateMetadataProviderParams{LibraryID: fixture.library.ID,
		Key: "profiles", Name: "Profiles", Version: "1", AllowedFields: []string{"gender"}})
	if err != nil {
		t.Fatal(err)
	}
	woman := fixture.entity(CatalogEntityPerformer, "Woman")
	fixture.claim(woman, "FEMALE")
	solo := fixture.scene("solo", woman)
	fixture.refresh()
	revision, err := database.contentCategoryRevision(ctx, fixture.library.ID)
	if err != nil {
		t.Fatal(err)
	}

	// As rule v2 stored it: Straight and Gay, a Gay membership, nothing queued, the reconciliation
	// not due, and the v3 migration not yet applied.
	both := int64(contentcategory.Straight.Bit() | contentcategory.Gay.Bit())
	fixture.run(`UPDATE scenes SET content_categories=? WHERE id=?`, both, solo.Scene.ID)
	fixture.run(`INSERT INTO performer_content_memberships (performer_id,library_id,category,video,scenes)
		VALUES (?,?,?,0,1),(?,?,?,1,1)`, woman.ID, fixture.library.ID, int64(contentcategory.Gay.Bit()),
		woman.ID, fixture.library.ID, int64(contentcategory.Gay.Bit()))
	for _, statement := range []string{`DELETE FROM content_category_dirty_genders`,
		`DELETE FROM content_category_dirty_scenes`, `DELETE FROM content_category_dirty_performers`} {
		fixture.run(statement)
	}
	if state := database.reconcileState(t); state.DueAt == "" {
		t.Fatalf("the reconciliation is due already: %+v", state)
	}
	fixture.run(`DELETE FROM schema_migrations WHERE version>=?`, migrationContentCategoryV3)
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	fixture.database = database

	pending, err := database.ContentCategoriesPending(ctx, fixture.library.ID)
	if err != nil || !pending {
		t.Fatalf("after the upgrade the library is pending: %v, %v; want every scene queued", pending, err)
	}
	if got := fixture.categories(solo.Scene.ID); got != straightBit {
		t.Fatalf("a solo woman after the upgrade = %b, want Straight only", got)
	}
	if got := fixture.member(woman, contentcategory.Gay, ""); got != 0 {
		t.Fatalf("the solo woman's gay scenes after the upgrade = %d, want 0", got)
	}
	if got := fixture.member(woman, contentcategory.Straight, ""); got != 1 {
		t.Fatalf("the solo woman's straight scenes after the upgrade = %d, want 1", got)
	}
	after, err := database.contentCategoryRevision(ctx, fixture.library.ID)
	if err != nil || after <= revision {
		t.Fatalf("the content category revision after the upgrade = %d (was %d), %v: featured is not due", after,
			revision, err)
	}
}

// A content category rule version ships with the migration that computes the stored values again
// under it: bumping contentcategory.Version without one fails here.
func TestTheContentCategoryRuleVersionHasItsMigration(t *testing.T) {
	t.Parallel()
	version, ok := contentCategoryRuleMigrations[contentcategory.Version]
	if !ok {
		t.Fatalf("rule version %q has no migration that queues every scene", contentcategory.Version)
	}
	for _, item := range migrations {
		if item.version == version {
			return
		}
	}
	t.Fatalf("rule version %q names migration %d, which is not registered", contentcategory.Version, version)
}
