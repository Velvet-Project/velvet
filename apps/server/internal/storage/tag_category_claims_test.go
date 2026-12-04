package storage_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// A stash-box scene's tags may carry the tag's aliases and StashDB category.
// Core stores them as the tag's "aliases" and "category"
// claims, for a tag it creates and for a local tag the provider tag links to.
// The fixture is the shape the stash-box plugin sends for
// `tags { id name aliases category { id name group } }`.
func TestSceneTagClaimsStoreStashDBAliasesAndCategory(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "tag categories", 2, func(t *testing.T, fixture sceneLinkingFixture) {
		local := fixture.entity(t, storage.CatalogEntityTag, "Doggystyle")
		claim := storage.ProviderMetadataClaim{Field: "tags", ValueJSON: json.RawMessage(`[
			{"id":"tag-cowgirl","name":"Cowgirl","aliases":["Cow Girl"," Cow Girl ",""],
			 "category":{"id":"cat-1","name":"Position","group":"action"}},
			{"id":"tag-doggy","name":"Doggystyle","aliases":["Doggy Style"],
			 "category":{"id":"cat-1","name":" Position ","group":"ACTION"}},
			{"id":"tag-plain","name":"Outdoors"},
			{"id":"tag-empty","name":"Mystery","category":{"name":"","group":""}}
		]`), EvidenceJSON: json.RawMessage(`{"match":"fingerprint"}`), Confidence: 1, Authority: 50,
			ObservedAt: time.Now().UTC()}
		fixture.apply(t, fixture.scenes[0].ID, claim)

		resolved := func(entityID, field string) string {
			t.Helper()
			resolution, err := fixture.database.ResolveMetadataField(fixture.ctx, entityID, field)
			if err != nil {
				return ""
			}
			return string(resolution.ValueJSON)
		}
		cowgirl := fixture.aliasOwner(t, "stashdb", "tag-cowgirl")
		if cowgirl == "" {
			t.Fatal("the provider tag was not created")
		}
		if got := resolved(cowgirl, "category"); got != `{"id":"cat-1","name":"Position","group":"ACTION"}` {
			t.Fatalf("created tag category = %s", got)
		}
		if got := resolved(cowgirl, "aliases"); got != `["Cow Girl"]` {
			t.Fatalf("created tag aliases = %s", got)
		}
		// The provider tag linked to the existing local tag, which gains both.
		if owner := fixture.aliasOwner(t, "stashdb", "tag-doggy"); owner != local.ID {
			t.Fatalf("doggy linked to %s, want the local tag %s", owner, local.ID)
		}
		if got := resolved(local.ID, "category"); got != `{"id":"cat-1","name":"Position","group":"ACTION"}` {
			t.Fatalf("local tag category = %s", got)
		}
		// A tag without a category, or with an empty one, gets no claim.
		for _, id := range []string{"tag-plain", "tag-empty"} {
			owner := fixture.aliasOwner(t, "stashdb", id)
			claims, err := fixture.database.ListMetadataClaims(fixture.ctx, owner, "category")
			if err != nil || len(claims) != 0 {
				t.Fatalf("%s category claims = %v %v", id, claims, err)
			}
		}
		// The earlier shape, {id, name} only, still applies.
		fixture.apply(t, fixture.scenes[1].ID, tagClaim("tag-cowgirl", "Cowgirl"))
		if linked := fixture.linked(t, fixture.scenes[1].ID, storage.CatalogEntityTag); len(linked) != 1 || linked[0] != cowgirl {
			t.Fatalf("scene 2 tags = %v", linked)
		}
	})
}
