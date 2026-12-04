package storage_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// Scene applies match names and AKAs on the shared
// match key, for performers, studios and tags alike.
func TestSceneLinkingMatchesNamesOnTheSharedKey(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "shared-key", 3, func(t *testing.T, fixture sceneLinkingFixture) {
		requireNameMatching(t, fixture)
	})
}

// The same holds once lookups read the key tables, which every write keeps.
func TestSceneLinkingMatchesNamesOnTheSharedKeyAfterTheBackfill(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "shared-key-indexed", 3, func(t *testing.T, fixture sceneLinkingFixture) {
		if done, err := fixture.database.BackfillNameMatchKeys(fixture.ctx, 0); err != nil || !done {
			t.Fatalf("backfill = %v %v", done, err)
		}
		requireNameMatching(t, fixture)
		if missing, err := storage.MissingNameMatchKeysForTest(fixture.database); err != nil || missing != 0 {
			t.Fatalf("writes left %d rows without match keys: %v", missing, err)
		}
	})
}

// requireNameMatching checks every kind against the owner's variants on the
// fixture's scenes 0, 1 and 2.
func requireNameMatching(t *testing.T, fixture sceneLinkingFixture) {
	t.Helper()
	chloe := fixture.entity(t, storage.CatalogEntityPerformer, "Chloé  Doe")
	stop := fixture.entity(t, storage.CatalogEntityPerformer, "Someone Else")
	fixture.aka(t, stop, "Don’t Stop")
	plain := fixture.entity(t, storage.CatalogEntityPerformer, "Chloe Doe")
	mia := fixture.entity(t, storage.CatalogEntityPerformer, "Mia Example")
	profiles := fixture.profileProvider(t, storage.CreateMetadataProviderParams{Key: "profiles"})
	fixture.akaClaim(t, profiles, mia, `["Ｍｉａ & Co"]`, time.Now().UTC())
	studio := fixture.entity(t, storage.CatalogEntityStudio, "Tuxly & Vesta")
	tag := fixture.entity(t, storage.CatalogEntityTag, "Big – Thing")
	// A single performer matches by name or AKA only on a scene it is already on.
	fixture.setLinks(t, fixture.scenes[0].ID, storage.CatalogEntityPerformer, chloe.ID, stop.ID, mia.ID)
	fixture.apply(t, fixture.scenes[0].ID, performerClaim("remote-chloe", "chloé doe."),
		performerClaim("remote-stop", "Don't  stop"), performerClaim("remote-mia", "mia and co"),
		studioClaim(`{"id":"remote-tv","name":"Tuxly And Vesta"}`), tagClaim("remote-tag", "big - thing"))
	if got := fixture.linked(t, fixture.scenes[0].ID, storage.CatalogEntityPerformer); !slices.Equal(sortedLinkIDs(got...),
		sortedLinkIDs(chloe.ID, stop.ID, mia.ID)) {
		t.Fatalf("performers = %v, want Chloé %s, the AKAs %s and %s (not %s)", got, chloe.ID, stop.ID, mia.ID, plain.ID)
	}
	if got := fixture.linked(t, fixture.scenes[0].ID, storage.CatalogEntityStudio); !slices.Equal(got, []string{studio.ID}) {
		t.Fatalf("studio = %v", got)
	}
	if got := fixture.linked(t, fixture.scenes[0].ID, storage.CatalogEntityTag); !slices.Equal(got, []string{tag.ID}) {
		t.Fatalf("tag = %v", got)
	}
	// Accents stay significant.
	fixture.setLinks(t, fixture.scenes[1].ID, storage.CatalogEntityPerformer, plain.ID)
	fixture.apply(t, fixture.scenes[1].ID, performerClaim("remote-plain", "CHLOE DOE"))
	if got := fixture.linked(t, fixture.scenes[1].ID, storage.CatalogEntityPerformer); !slices.Equal(got, []string{plain.ID}) {
		t.Fatalf("Chloe matched %v, want %s", got, plain.ID)
	}
	// A renamed entity matches on its new name.
	renamed := "Ｒｅｎａｍｅｄ Studio"
	other := fixture.entity(t, storage.CatalogEntityStudio, "Old Name")
	if _, err := fixture.database.UpdateCatalogEntity(fixture.ctx, other.ID, storage.UpdateCatalogEntityParams{Name: &renamed}); err != nil {
		t.Fatal(err)
	}
	fixture.apply(t, fixture.scenes[2].ID, studioClaim(`{"id":"remote-renamed","name":"renamed studio!"}`))
	if got := fixture.linked(t, fixture.scenes[2].ID, storage.CatalogEntityStudio); !slices.Equal(got, []string{other.ID}) {
		t.Fatalf("renamed studio = %v", got)
	}
}

// Rows written before the match keys existed still match, before and after
// the background backfill, and the backfill fills every key.
func TestNameMatchKeyBackfillKeepsMatchingCorrect(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "key-backfill", 3, func(t *testing.T, fixture sceneLinkingFixture) {
		before := sceneLinkingFixture{ctx: fixture.ctx, database: fixture.database, library: fixture.library,
			scenes: fixture.scenes[:1], provider: fixture.provider}
		// One record per provider ID: a record holding one of the provider's IDs is another person
		// to it, so each match, by name or by AKA, is a record of its own.
		jane := fixture.entity(t, storage.CatalogEntityPerformer, "Jane Old")
		janet := fixture.entity(t, storage.CatalogEntityPerformer, "Janet Other")
		fixture.aka(t, janet, "Janey")
		jo := fixture.entity(t, storage.CatalogEntityPerformer, "Jo Third")
		fixture.aka(t, jo, "Jojo")
		if err := storage.ForgetNameMatchKeysForTest(fixture.database); err != nil {
			t.Fatal(err)
		}
		// A single performer matches by name or AKA only on a scene it is already on.
		fixture.setLinks(t, before.scenes[0].ID, storage.CatalogEntityPerformer, jane.ID, janet.ID)
		fixture.apply(t, before.scenes[0].ID, performerClaim("remote-janey", "janey"), performerClaim("remote-jane", "jane  old"))
		if got, want := slices.Sorted(slices.Values(fixture.linked(t, before.scenes[0].ID, storage.CatalogEntityPerformer))),
			slices.Sorted(slices.Values([]string{jane.ID, janet.ID})); !slices.Equal(got, want) {
			t.Fatalf("before the backfill: %v, want %v", got, want)
		}
		ctx, cancel := context.WithTimeout(fixture.ctx, 30*time.Second)
		defer cancel()
		done, err := fixture.database.BackfillNameMatchKeys(ctx, 2)
		if err != nil || !done {
			t.Fatalf("backfill = %v %v", done, err)
		}
		missing, err := storage.MissingNameMatchKeysForTest(fixture.database)
		if err != nil || missing != 0 {
			t.Fatalf("rows still without a match key: %d %v", missing, err)
		}
		if done, err := fixture.database.BackfillNameMatchKeys(ctx, 2); err != nil || !done {
			t.Fatalf("a finished backfill ran again: %v %v", done, err)
		}
		after := sceneLinkingFixture{ctx: fixture.ctx, database: fixture.database, library: fixture.library,
			scenes: fixture.scenes[1:], provider: fixture.provider}
		fixture.setLinks(t, after.scenes[0].ID, storage.CatalogEntityPerformer, jo.ID)
		after.apply(t, after.scenes[0].ID, performerClaim("remote-jojo", "JOJO"))
		if got := after.linked(t, after.scenes[0].ID, storage.CatalogEntityPerformer); !slices.Equal(got, []string{jo.ID}) {
			t.Fatalf("after the backfill: %v", got)
		}
	})
}
