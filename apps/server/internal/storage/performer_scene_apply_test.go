package storage_test

import (
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// sceneApply applies a provider's scene claims naming one performer.
func (fixture *identityFixture) sceneApply(provider storage.MetadataProvider, sceneIndex int, externalID, name string) {
	fixture.t.Helper()
	if err := fixture.database.AccumulateSceneMetadataClaims(fixture.ctx, provider.ID, fixture.scenes[sceneIndex].ID,
		[]storage.ProviderMetadataClaim{fixture.value(claim{field: "performers", value: []map[string]any{{"performer": map[string]string{
			"id": externalID, "name": name, "namespace": provider.Key}}}})}); err != nil {
		fixture.t.Fatal(err)
	}
}

// performerHolding is the local performer that holds a provider ID.
func (fixture *identityFixture) performerHolding(namespace, externalID string) string {
	fixture.t.Helper()
	page, err := fixture.database.ListCatalogEntityDirectoryPage(fixture.ctx, fixture.library.ID, storage.CatalogEntityPerformer,
		storage.EntityDirectoryFilters{})
	if err != nil {
		fixture.t.Fatal(err)
	}
	for _, entity := range page.Items {
		for _, alias := range fixture.aliasesOf(entity.ID) {
			if alias == namespace+":"+externalID {
				return entity.ID
			}
		}
	}
	return ""
}

// A scene apply attaches an unknown performer ID to a local performer by name or AKA only when
// that performer is already on the scene: the corroboration a merge needs.
// ThePornDB's "Corinne", on a scene of her own, is not Quill Fenwick because Quinn's alias is
// "Corinne"; she becomes a performer of her own. On Quinn's scene, the same name attaches.
func TestASceneApplyAttachesByNameOrAKAOnlyOnTheSameScene(t *testing.T) {
	t.Parallel()
	fixture := newIdentityFixture(t)
	quinn := fixture.performer(fixture.stashdb, "quinn-stash", "Quill Fenwick", claim{field: "aliases", value: []string{"Corinne"}})
	fixture.onScene(0, quinn)
	fixture.sceneApply(fixture.theporndb, 1, "other-corinne", "Corinne")
	if holder := fixture.performerHolding("theporndb", "other-corinne"); holder == "" || holder == quinn.ID {
		t.Fatalf("a bare Corinne alias attached an unrelated ThePornDB ID to %q (Quill Fenwick is %s)", holder, quinn.ID)
	}
	fixture.sceneApply(fixture.theporndb, 0, "quinn-tpdb", "Quill Fenwick")
	if holder := fixture.performerHolding("theporndb", "quinn-tpdb"); holder != quinn.ID {
		t.Fatalf("ThePornDB's Quill Fenwick on Quinn's own scene is on %q, want %s", holder, quinn.ID)
	}
	mia := fixture.performer(fixture.stashdb, "mia-s", "Mia Example")
	fixture.sceneApply(fixture.theporndb, 2, "mia-t", "Mia Example")
	if holder := fixture.performerHolding("theporndb", "mia-t"); holder == "" || holder == mia.ID {
		t.Fatalf("ThePornDB's Mia on a scene StashDB's Mia is not on is on %q", holder)
	}
}
