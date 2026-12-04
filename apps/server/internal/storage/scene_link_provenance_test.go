package storage_test

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// Link provenance: every scene link's source, links kept when a
// provider stops returning them, manual removals no provider undoes, the
// same-provider studio replacement, upstream merges and the inference of
// existing links' sources.

func (fixture sceneLinkingFixture) sources(t *testing.T, sceneID string,
	kind storage.CatalogEntityKind) map[string]storage.SceneLinkSource {
	t.Helper()
	sources, err := fixture.database.ListSceneLinkSources(fixture.ctx, sceneID, kind)
	if err != nil {
		t.Fatal(err)
	}
	return sources
}

func (fixture sceneLinkingFixture) setLinks(t *testing.T, sceneID string, kind storage.CatalogEntityKind, ids ...string) {
	t.Helper()
	if err := fixture.database.SetSceneCatalogEntities(fixture.ctx, sceneID, kind, ids); err != nil {
		t.Fatal(err)
	}
}

func (fixture sceneLinkingFixture) removed(t *testing.T, sceneID, entityID string) bool {
	t.Helper()
	removed, err := fixture.database.SceneLinkRemoved(fixture.ctx, sceneID, entityID)
	if err != nil {
		t.Fatal(err)
	}
	return removed
}

// secondProvider adds another stash-box provider to the fixture library.
func (fixture sceneLinkingFixture) secondProvider(t *testing.T) storage.MetadataProvider {
	t.Helper()
	provider, err := fixture.database.CreateMetadataProvider(fixture.ctx, storage.CreateMetadataProviderParams{
		LibraryID: fixture.library.ID, Key: "theporndb", Name: "ThePornDB", Version: "stash-box-v1",
		Adapter: storage.MetadataProviderAdapterStashBox, ContentProfile: storage.MetadataContentProfileAdult,
		Endpoint:      "https://tpdb.example/graphql",
		AllowedFields: []string{"external_alias", "performers", "studio", "tags"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return provider
}

func (fixture sceneLinkingFixture) applyAs(t *testing.T, provider storage.MetadataProvider, sceneID string,
	claims ...storage.ProviderMetadataClaim) {
	t.Helper()
	if err := fixture.database.AccumulateSceneMetadataClaims(fixture.ctx, provider.ID, sceneID, claims); err != nil {
		t.Fatal(err)
	}
}

func performersClaim(performers ...[2]string) storage.ProviderMetadataClaim {
	value := []map[string]any{}
	for _, performer := range performers {
		value = append(value, map[string]any{"performer": map[string]string{"id": performer[0], "name": performer[1]}})
	}
	encoded, _ := json.Marshal(value)
	return storage.ProviderMetadataClaim{Field: "performers", ValueJSON: encoded,
		EvidenceJSON: json.RawMessage(`{"match":"fingerprint"}`), Confidence: 1, Authority: 50, ObservedAt: time.Now().UTC()}
}

func wantSource(t *testing.T, sources map[string]storage.SceneLinkSource, entityID, kind, providerID string,
	noLongerReturned bool) {
	t.Helper()
	source, found := sources[entityID]
	if !found || source.Kind != kind || source.ProviderID != providerID || source.NoLongerReturned != noLongerReturned {
		t.Fatalf("source of %s = %#v (found %v), want %s %q no longer returned %v", entityID, source, found, kind,
			providerID, noLongerReturned)
	}
}

// Decision 1: a provider's apply records itself as the source of each link it
// adds; a link added by hand is manual.
func TestSceneLinksRecordTheProviderThatAddedThem(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "link-sources", 1, func(t *testing.T, fixture sceneLinkingFixture) {
		scene := fixture.scenes[0].ID
		fixture.apply(t, scene, studioClaim(`{"id":"studio-1","name":"Provider Studio"}`),
			performerClaim("performer-1", "Provider Performer"), tagClaim("tag-1", "Provider Tag"))
		studio := fixture.aliasOwner(t, "stashdb", "studio-1")
		performer := fixture.aliasOwner(t, "stashdb", "performer-1")
		tag := fixture.aliasOwner(t, "stashdb", "tag-1")
		wantSource(t, fixture.sources(t, scene, storage.CatalogEntityStudio), studio, storage.SceneLinkSourceProvider,
			fixture.provider.ID, false)
		performers := fixture.sources(t, scene, storage.CatalogEntityPerformer)
		wantSource(t, performers, performer, storage.SceneLinkSourceProvider, fixture.provider.ID, false)
		if source := performers[performer]; source.ProviderKey != "stashdb" || source.ProviderName != "StashDB" {
			t.Fatalf("a provider source does not name its provider: %#v", source)
		}
		wantSource(t, fixture.sources(t, scene, storage.CatalogEntityTag), tag, storage.SceneLinkSourceProvider,
			fixture.provider.ID, false)

		manual := fixture.entity(t, storage.CatalogEntityPerformer, "Operator Performer")
		fixture.setLinks(t, scene, storage.CatalogEntityPerformer, performer, manual.ID)
		performers = fixture.sources(t, scene, storage.CatalogEntityPerformer)
		wantSource(t, performers, manual.ID, storage.SceneLinkSourceManual, "", false)
		wantSource(t, performers, performer, storage.SceneLinkSourceProvider, fixture.provider.ID, false)

		// The provider naming a link someone else added does not take it over.
		fixture.apply(t, scene, performersClaim([2]string{"performer-1", "Provider Performer"},
			[2]string{"performer-2", "Operator Performer"}))
		wantSource(t, fixture.sources(t, scene, storage.CatalogEntityPerformer), manual.ID, storage.SceneLinkSourceManual,
			"", false)
		if _, err := fixture.database.ListSceneLinkSources(fixture.ctx, scene, storage.CatalogEntityGroup); err == nil {
			t.Fatal("group memberships have no link source")
		}
	})
}

// Decision 3: a link the provider no longer returns stays and is marked; the
// mark clears when the provider returns it again. An apply that carries no
// field for a kind says nothing about that kind.
func TestSceneLinksAreNeverRemovedAndMarkedNoLongerReturned(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "no-longer-returned", 1, func(t *testing.T, fixture sceneLinkingFixture) {
		scene := fixture.scenes[0].ID
		fixture.apply(t, scene, performersClaim([2]string{"p-a", "Alpha"}, [2]string{"p-b", "Beta"}),
			tagClaim("t-a", "Tag Alpha"))
		alpha, beta := fixture.aliasOwner(t, "stashdb", "p-a"), fixture.aliasOwner(t, "stashdb", "p-b")
		tag := fixture.aliasOwner(t, "stashdb", "t-a")

		fixture.apply(t, scene, performersClaim([2]string{"p-a", "Alpha"}))
		if got := fixture.linked(t, scene, storage.CatalogEntityPerformer); !slices.Equal(sortedLinkIDs(got...),
			sortedLinkIDs(alpha, beta)) {
			t.Fatalf("a link the provider stopped returning was removed: %v", got)
		}
		performers := fixture.sources(t, scene, storage.CatalogEntityPerformer)
		wantSource(t, performers, alpha, storage.SceneLinkSourceProvider, fixture.provider.ID, false)
		wantSource(t, performers, beta, storage.SceneLinkSourceProvider, fixture.provider.ID, true)
		wantSource(t, fixture.sources(t, scene, storage.CatalogEntityTag), tag, storage.SceneLinkSourceProvider,
			fixture.provider.ID, false)

		fixture.apply(t, scene, tagClaim("t-b", "Tag Beta"))
		wantSource(t, fixture.sources(t, scene, storage.CatalogEntityPerformer), beta, storage.SceneLinkSourceProvider,
			fixture.provider.ID, true)
		wantSource(t, fixture.sources(t, scene, storage.CatalogEntityTag), tag, storage.SceneLinkSourceProvider,
			fixture.provider.ID, true)

		fixture.apply(t, scene, performersClaim([2]string{"p-a", "Alpha"}, [2]string{"p-b", "Beta"}))
		wantSource(t, fixture.sources(t, scene, storage.CatalogEntityPerformer), beta, storage.SceneLinkSourceProvider,
			fixture.provider.ID, false)

		// Only the provider that added a link marks it.
		other := fixture.secondProvider(t)
		fixture.applyAs(t, other, scene, performersClaim([2]string{"tp-a", "Alpha"}))
		wantSource(t, fixture.sources(t, scene, storage.CatalogEntityPerformer), beta, storage.SceneLinkSourceProvider,
			fixture.provider.ID, false)

		// A studio the provider stops naming is kept and marked.
		fixture.apply(t, scene, studioClaim(`{"id":"s-a","name":"Studio Alpha"}`))
		studio := fixture.aliasOwner(t, "stashdb", "s-a")
		fixture.apply(t, scene, studioClaim(`null`))
		if got := fixture.linked(t, scene, storage.CatalogEntityStudio); !slices.Equal(got, []string{studio}) {
			t.Fatalf("a studio the provider stopped naming was removed: %v", got)
		}
		wantSource(t, fixture.sources(t, scene, storage.CatalogEntityStudio), studio, storage.SceneLinkSourceProvider,
			fixture.provider.ID, true)
	})
}

// Decision 4: a link removed by hand is remembered; no apply or refresh of
// any provider adds it again until it is added back by hand.
func TestManualRemovalBlocksProviderReAddsUntilAddedBackByHand(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "manual-removal", 1, func(t *testing.T, fixture sceneLinkingFixture) {
		scene := fixture.scenes[0].ID
		fixture.apply(t, scene, performersClaim([2]string{"p-a", "Alpha"}, [2]string{"p-b", "Beta"}),
			studioClaim(`{"id":"s-a","name":"Studio Alpha"}`), tagClaim("t-a", "Tag Alpha"))
		alpha, beta := fixture.aliasOwner(t, "stashdb", "p-a"), fixture.aliasOwner(t, "stashdb", "p-b")
		studio, tag := fixture.aliasOwner(t, "stashdb", "s-a"), fixture.aliasOwner(t, "stashdb", "t-a")

		fixture.setLinks(t, scene, storage.CatalogEntityPerformer, alpha)
		fixture.setLinks(t, scene, storage.CatalogEntityStudio)
		fixture.setLinks(t, scene, storage.CatalogEntityTag)
		for _, id := range []string{beta, studio, tag} {
			if !fixture.removed(t, scene, id) {
				t.Fatalf("a manual removal of %s was not remembered", id)
			}
		}
		if fixture.removed(t, scene, alpha) {
			t.Fatal("a kept link was recorded as removed")
		}
		// The next apply and a later refresh both leave the removals alone.
		for range 2 {
			fixture.apply(t, scene, performersClaim([2]string{"p-a", "Alpha"}, [2]string{"p-b", "Beta"}),
				studioClaim(`{"id":"s-a","name":"Studio Alpha"}`), tagClaim("t-a", "Tag Alpha"))
		}
		if got := fixture.linked(t, scene, storage.CatalogEntityPerformer); !slices.Equal(got, []string{alpha}) {
			t.Fatalf("an apply re-added a removed performer: %v", got)
		}
		if got := fixture.linked(t, scene, storage.CatalogEntityStudio); len(got) != 0 {
			t.Fatalf("an apply re-added a removed studio: %v", got)
		}
		if got := fixture.linked(t, scene, storage.CatalogEntityTag); len(got) != 0 {
			t.Fatalf("an apply re-added a removed tag: %v", got)
		}
		if items := fixture.reviews(t, scene); len(items) != 0 {
			t.Fatalf("a removed link was raised for review: %#v", items)
		}
		// Another provider naming the same performer by its own ID does not
		// re-add it either.
		other := fixture.secondProvider(t)
		fixture.applyAs(t, other, scene, performersClaim([2]string{"tp-b", "Beta"}))
		if got := fixture.linked(t, scene, storage.CatalogEntityPerformer); !slices.Equal(got, []string{alpha}) {
			t.Fatalf("another provider re-added a removed performer: %v", got)
		}

		// Adding it back by hand clears the record; the link is manual and a
		// provider apply does not take it over.
		fixture.setLinks(t, scene, storage.CatalogEntityPerformer, alpha, beta)
		if fixture.removed(t, scene, beta) {
			t.Fatal("adding a link back by hand did not clear its removal")
		}
		fixture.apply(t, scene, performersClaim([2]string{"p-a", "Alpha"}, [2]string{"p-b", "Beta"}))
		wantSource(t, fixture.sources(t, scene, storage.CatalogEntityPerformer), beta, storage.SceneLinkSourceManual, "",
			false)
		fixture.setLinks(t, scene, storage.CatalogEntityTag, tag)
		fixture.setLinks(t, scene, storage.CatalogEntityTag)
		fixture.setLinks(t, scene, storage.CatalogEntityStudio, studio)
		if fixture.removed(t, scene, studio) || !fixture.removed(t, scene, tag) {
			t.Fatal("removals do not follow the latest manual edit")
		}
	})
}

// Decision 4, Match Review: a tie decision settles other scenes only where
// the entity was not removed by hand, while the decided scene is the
// operator's own choice and clears its removal.
func TestTieDecisionHonoursRemovalsOnTheScenesItSettles(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "tie-removal", 2, func(t *testing.T, fixture sceneLinkingFixture) {
		first, second := fixture.scenes[0].ID, fixture.scenes[1].ID
		chosen := fixture.entity(t, storage.CatalogEntityPerformer, "Shared Name")
		fixture.entity(t, storage.CatalogEntityPerformer, "Shared Name")
		fixture.setLinks(t, second, storage.CatalogEntityPerformer, chosen.ID)
		fixture.setLinks(t, second, storage.CatalogEntityPerformer)
		fixture.setLinks(t, first, storage.CatalogEntityPerformer, chosen.ID)
		fixture.setLinks(t, first, storage.CatalogEntityPerformer)
		fixture.apply(t, first, performerClaim("p-shared", "Shared Name"))
		fixture.apply(t, second, performerClaim("p-shared", "Shared Name"))
		items := fixture.reviews(t, first)
		if len(items) != 1 || items[0].Kind != storage.MetadataMatchKindPerformerTie {
			t.Fatalf("tie items = %#v", items)
		}
		fixture.decide(t, items[0].ID, storage.MetadataMatchMatched, chosen.ID)
		if got := fixture.linked(t, first, storage.CatalogEntityPerformer); !slices.Equal(got, []string{chosen.ID}) {
			t.Fatalf("the decided scene did not link the chosen performer: %v", got)
		}
		wantSource(t, fixture.sources(t, first, storage.CatalogEntityPerformer), chosen.ID,
			storage.SceneLinkSourceManual, "", false)
		if fixture.removed(t, first, chosen.ID) {
			t.Fatal("the operator's decision did not clear the decided scene's removal")
		}
		if got := fixture.linked(t, second, storage.CatalogEntityPerformer); len(got) != 0 {
			t.Fatalf("a settled tie re-added a removed performer: %v", got)
		}
	})
}

// Decision 5: the provider that set the scene's studio replaces it with its
// new studio; a studio set by hand or by another provider awaits Match Review.
func TestSameProviderStudioIsReplacedOtherwiseItIsAConflict(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "studio-replacement", 3, func(t *testing.T, fixture sceneLinkingFixture) {
		scene := fixture.scenes[0].ID
		fixture.apply(t, scene, studioClaim(`{"id":"s-old","name":"Old Studio"}`))
		fixture.apply(t, scene, studioClaim(`{"id":"s-new","name":"New Studio"}`))
		replacement := fixture.aliasOwner(t, "stashdb", "s-new")
		if got := fixture.linked(t, scene, storage.CatalogEntityStudio); !slices.Equal(got, []string{replacement}) {
			t.Fatalf("the same provider's new studio did not replace its old one: %v", got)
		}
		wantSource(t, fixture.sources(t, scene, storage.CatalogEntityStudio), replacement,
			storage.SceneLinkSourceProvider, fixture.provider.ID, false)
		if items := fixture.reviews(t, scene); len(items) != 0 {
			t.Fatalf("a same-provider replacement awaited review: %#v", items)
		}

		manualScene := fixture.scenes[1].ID
		manual := fixture.entity(t, storage.CatalogEntityStudio, "Operator Studio")
		fixture.setLinks(t, manualScene, storage.CatalogEntityStudio, manual.ID)
		fixture.apply(t, manualScene, studioClaim(`{"id":"s-new","name":"New Studio"}`))
		if got := fixture.linked(t, manualScene, storage.CatalogEntityStudio); !slices.Equal(got, []string{manual.ID}) {
			t.Fatalf("a provider replaced a manual studio: %v", got)
		}
		if items := fixture.reviews(t, manualScene); len(items) != 1 ||
			items[0].Kind != storage.MetadataMatchKindStudioConflict ||
			items[0].LocalEntities[0].LinkSource == nil ||
			items[0].LocalEntities[0].LinkSource.Kind != storage.SceneLinkSourceManual {
			t.Fatalf("a manual studio's conflict = %#v", items)
		}

		otherScene := fixture.scenes[2].ID
		other := fixture.secondProvider(t)
		fixture.applyAs(t, other, otherScene, studioClaim(`{"id":"tp-studio","name":"Other Provider Studio"}`))
		fixture.apply(t, otherScene, studioClaim(`{"id":"s-shared","name":"Other Provider Studio"}`))
		sharedStudio := fixture.aliasOwner(t, "theporndb", "tp-studio")
		wantSupportingProviders(t, fixture.sources(t, otherScene, storage.CatalogEntityStudio)[sharedStudio],
			fixture.provider.ID, other.ID)
		owned := fixture.linked(t, otherScene, storage.CatalogEntityStudio)
		fixture.apply(t, otherScene, studioClaim(`{"id":"s-new","name":"New Studio"}`))
		if got := fixture.linked(t, otherScene, storage.CatalogEntityStudio); !slices.Equal(got, owned) {
			t.Fatalf("a provider replaced another provider's studio: %v", got)
		}
		items := fixture.reviews(t, otherScene)
		if len(items) != 1 || items[0].Kind != storage.MetadataMatchKindStudioConflict {
			t.Fatalf("another provider's studio conflict = %#v", items)
		}
		source := items[0].LocalEntities[0].LinkSource
		if source == nil || source.Kind != storage.SceneLinkSourceProvider || source.ProviderID != other.ID {
			t.Fatalf("a conflict does not show the current studio's provider: %#v", source)
		}
		fixture.applyAs(t, other, otherScene, studioClaim(`{"id":"tp-replacement","name":"Replacement Studio"}`))
		if got := fixture.linked(t, otherScene, storage.CatalogEntityStudio); !slices.Equal(got,
			[]string{fixture.aliasOwner(t, "theporndb", "tp-replacement")}) {
			t.Fatalf("the original provider could not replace its studio: %v", got)
		}
	})
}

// Decision 4, scene combine: the combined scene keeps both scenes' manual
// removals and does not take over a link the canonical scene's operator
// removed.
func TestSceneCombineHonoursManualRemovals(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "combine-removal", 2, func(t *testing.T, fixture sceneLinkingFixture) {
		canonical, source := fixture.scenes[0].ID, fixture.scenes[1].ID
		removedHere := fixture.entity(t, storage.CatalogEntityPerformer, "Removed On Canonical")
		removedThere := fixture.entity(t, storage.CatalogEntityPerformer, "Removed On Source")
		shared := fixture.entity(t, storage.CatalogEntityTag, "Shared Tag")
		fixture.setLinks(t, canonical, storage.CatalogEntityPerformer, removedHere.ID)
		fixture.setLinks(t, canonical, storage.CatalogEntityPerformer)
		fixture.setLinks(t, source, storage.CatalogEntityPerformer, removedThere.ID)
		fixture.setLinks(t, source, storage.CatalogEntityPerformer, removedHere.ID)
		fixture.setLinks(t, canonical, storage.CatalogEntityTag, shared.ID)
		fixture.setLinks(t, source, storage.CatalogEntityTag, shared.ID)
		if err := storage.AttachSceneIdentityForTest(fixture.database, "stashdb", "scene-1", canonical); err != nil {
			t.Fatal(err)
		}
		if err := storage.AttachSceneIdentityForTest(fixture.database, "stashdb", "scene-1", source); err != nil {
			t.Fatal(err)
		}
		if got := fixture.linked(t, canonical, storage.CatalogEntityPerformer); len(got) != 0 {
			t.Fatalf("a combine re-added a performer the canonical scene removed: %v", got)
		}
		if !fixture.removed(t, canonical, removedHere.ID) || !fixture.removed(t, canonical, removedThere.ID) {
			t.Fatal("the combined scene lost a manual removal")
		}
		if got := fixture.linked(t, canonical, storage.CatalogEntityTag); !slices.Equal(got, []string{shared.ID}) {
			t.Fatalf("combined tags = %v", got)
		}
		fixture.apply(t, canonical, performersClaim([2]string{"p-x", "Removed On Source"}))
		if got := fixture.linked(t, canonical, storage.CatalogEntityPerformer); len(got) != 0 {
			t.Fatalf("an apply re-added a performer removed on the combined source: %v", got)
		}
	})
}

// Decision 6: a performer refresh that answers with another local
// performer's ID is an upstream merge. The provider's scene links move to
// the survivor at once, and merging the two awaits Match Review; the merge
// decision runs the local entity merge.
func TestUpstreamMergeRepointsProviderLinksAndProposesTheEntityMerge(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "upstream-merge", 2, func(t *testing.T, fixture sceneLinkingFixture) {
		first, second := fixture.scenes[0].ID, fixture.scenes[1].ID
		fixture.apply(t, first, performerClaim("p-old", "Old Name"))
		fixture.apply(t, second, performerClaim("p-old", "Old Name"))
		duplicate := fixture.aliasOwner(t, "stashdb", "p-old")
		other := fixture.secondProvider(t)
		fixture.applyAs(t, other, first, performerClaim("tp-old", "Old Name"))
		wantSupportingProviders(t, fixture.sources(t, first, storage.CatalogEntityPerformer)[duplicate],
			fixture.provider.ID, other.ID)
		// Upstream merged p-old into p-new; a scene apply already returns the
		// survivor, which this server does not know as the same person.
		fixture.apply(t, first, performerClaim("p-new", "New Name"))
		survivor := fixture.aliasOwner(t, "stashdb", "p-new")
		if survivor == duplicate {
			t.Fatal("fixture: the survivor matched the duplicate")
		}
		wantSource(t, fixture.sources(t, first, storage.CatalogEntityPerformer), duplicate,
			storage.SceneLinkSourceProvider, other.ID, false)
		// A link to the duplicate added by hand stays where it is.
		third := fixture.entity(t, storage.CatalogEntityPerformer, "Someone Else")
		fixture.setLinks(t, second, storage.CatalogEntityPerformer, third.ID)
		fixture.setLinks(t, second, storage.CatalogEntityPerformer, duplicate, third.ID)

		evidence := json.RawMessage(`{"deleted":true,"externalId":"p-old","mergedIntoId":"p-new"}`)
		claims := []storage.ProviderMetadataClaim{
			{Field: "external_alias", ValueJSON: json.RawMessage(`{"namespace":"stashdb","externalId":"p-new"}`),
				EvidenceJSON: evidence, Confidence: 1, Authority: 50, ObservedAt: time.Now().UTC()},
			{Field: "external_alias", ValueJSON: json.RawMessage(`{"namespace":"stashdb","externalId":"p-old"}`),
				EvidenceJSON: evidence, Confidence: 1, Authority: 50, ObservedAt: time.Now().UTC()},
		}
		if _, err := fixture.database.AccumulateMetadataClaims(fixture.ctx, fixture.provider.ID, duplicate, claims); err != nil {
			t.Fatalf("an upstream merge failed the apply: %v", err)
		}
		if got := fixture.linked(t, first, storage.CatalogEntityPerformer); !slices.Equal(got, []string{survivor}) {
			t.Fatalf("the provider's link was not re-pointed onto a scene already linked to the survivor: %v", got)
		}
		if got := fixture.linked(t, second, storage.CatalogEntityPerformer); !slices.Equal(sortedLinkIDs(got...),
			sortedLinkIDs(duplicate, third.ID)) {
			t.Fatalf("a manual link to the duplicate moved: %v", got)
		}
		items, err := fixture.database.ListMetadataMatchCandidatesOfKind(fixture.ctx, fixture.provider.ID, duplicate, "",
			storage.MetadataMatchKindLinking, 100)
		if err != nil {
			t.Fatal(err)
		}
		if len(items) != 1 || items[0].Kind != storage.MetadataMatchKindEntityMerge || items[0].ExternalID != "p-new" ||
			items[0].MatchedEntityID != survivor || items[0].EntityKind != "performer" ||
			!slices.Equal(localEntityIDs(items[0]), sortedLinkIDs(duplicate, survivor)) {
			t.Fatalf("entity merge items = %#v", items)
		}
		if fixture.aliasOwner(t, "stashdb", "p-old") != duplicate {
			t.Fatal("an upstream merge moved an alias without the operator")
		}
		for _, wrong := range []string{storage.MetadataMatchMatched, storage.MetadataMatchReplace} {
			if _, err := fixture.database.DecideMetadataMatchCandidate(fixture.ctx, storage.MetadataMatchDecisionParams{
				ProviderID: fixture.provider.ID, CandidateID: items[0].ID, Decision: wrong, Actor: "operator"}); err == nil {
				t.Fatalf("an entity merge accepted %s", wrong)
			}
		}
		decided := fixture.decide(t, items[0].ID, storage.MetadataMatchMerge, "")
		if decided.Status != storage.MetadataMatchMatched {
			t.Fatalf("merge decision = %#v", decided)
		}
		if fixture.aliasOwner(t, "stashdb", "p-old") != survivor {
			t.Fatal("the merge decision did not merge the duplicate into the survivor")
		}
		if got := fixture.linked(t, second, storage.CatalogEntityPerformer); !slices.Equal(sortedLinkIDs(got...),
			sortedLinkIDs(survivor, third.ID)) {
			t.Fatalf("the merge did not move the duplicate's links: %v", got)
		}
		wantSource(t, fixture.sources(t, second, storage.CatalogEntityPerformer), survivor, storage.SceneLinkSourceManual,
			"", false)
	})
}

// Decision 6: keep_separate on an entity merge is remembered.
func TestUpstreamMergeKeepSeparateIsRemembered(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "upstream-merge-keep", 1, func(t *testing.T, fixture sceneLinkingFixture) {
		duplicate := fixture.entity(t, storage.CatalogEntityPerformer, "Duplicate",
			storage.CreateCatalogEntityAliasParams{Namespace: "stashdb", ExternalID: "p-old"})
		survivor := fixture.entity(t, storage.CatalogEntityPerformer, "Survivor",
			storage.CreateCatalogEntityAliasParams{Namespace: "stashdb", ExternalID: "p-new"})
		claims := []storage.ProviderMetadataClaim{{Field: "external_alias",
			ValueJSON:    json.RawMessage(`{"namespace":"stashdb","externalId":"p-new"}`),
			EvidenceJSON: json.RawMessage(`{}`), Confidence: 1, Authority: 50, ObservedAt: time.Now().UTC()}}
		for range 2 {
			if _, err := fixture.database.AccumulateMetadataClaims(fixture.ctx, fixture.provider.ID, duplicate.ID,
				claims); err != nil {
				t.Fatal(err)
			}
			items, err := fixture.database.ListMetadataMatchCandidatesOfKind(fixture.ctx, fixture.provider.ID,
				duplicate.ID, "", storage.MetadataMatchKindEntityMerge, 100)
			if err != nil || len(items) != 1 {
				t.Fatalf("entity merge items = %#v %v", items, err)
			}
			if items[0].Status == storage.MetadataMatchPending {
				fixture.decide(t, items[0].ID, storage.MetadataMatchKeepSeparate, "")
			} else if items[0].Status != storage.MetadataMatchKeepSeparate {
				t.Fatalf("keep_separate was not remembered: %#v", items[0])
			}
		}
		if fixture.aliasOwner(t, "stashdb", "p-new") != survivor.ID || fixture.aliasOwner(t, "stashdb", "p-old") != duplicate.ID {
			t.Fatal("keep_separate merged the entities")
		}
		// An alias held by an entity of another kind still fails the apply.
		fixture.entity(t, storage.CatalogEntityStudio, "Studio",
			storage.CreateCatalogEntityAliasParams{Namespace: "stashdb", ExternalID: "s-1"})
		if _, err := fixture.database.AccumulateMetadataClaims(fixture.ctx, fixture.provider.ID, duplicate.ID,
			[]storage.ProviderMetadataClaim{{Field: "external_alias",
				ValueJSON:    json.RawMessage(`{"namespace":"stashdb","externalId":"s-1"}`),
				EvidenceJSON: json.RawMessage(`{}`), Confidence: 1, Authority: 50, ObservedAt: time.Now().UTC()}}); err == nil {
			t.Fatal("an alias of another kind was accepted")
		}
	})
}

func TestExistingSceneLinkSourcesAreInferred(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "link-source-inference", 2, func(t *testing.T, fixture sceneLinkingFixture) {
		scene, quiet := fixture.scenes[0].ID, fixture.scenes[1].ID
		other := fixture.secondProvider(t)
		fixture.apply(t, scene, performersClaim([2]string{"p-only", "Only StashDB"}, [2]string{"p-both", "Both"}),
			studioClaim(`{"id":"s-1","name":"Studio"}`))
		fixture.applyAs(t, other, scene, performersClaim([2]string{"tp-both", "Both"}))
		only, both := fixture.aliasOwner(t, "stashdb", "p-only"), fixture.aliasOwner(t, "stashdb", "p-both")
		studio := fixture.aliasOwner(t, "stashdb", "s-1")
		if fixture.aliasOwner(t, "theporndb", "tp-both") != both {
			t.Fatal("fixture: the second provider did not alias the shared performer")
		}
		// A later observation no longer names the studio.
		later := studioClaim(`null`)
		later.EvidenceJSON = json.RawMessage(`{"match":"later"}`)
		later.ObservedAt = time.Now().UTC().Add(time.Minute)
		fixture.apply(t, scene, later)
		unnamed := fixture.entity(t, storage.CatalogEntityTag, "Unnamed")
		fixture.setLinks(t, scene, storage.CatalogEntityTag, unnamed.ID)
		quietPerformer := fixture.entity(t, storage.CatalogEntityPerformer, "Quiet")
		fixture.setLinks(t, quiet, storage.CatalogEntityPerformer, quietPerformer.ID)

		if err := storage.ForgetSceneLinkSourcesForTest(fixture.database); err != nil {
			t.Fatal(err)
		}
		complete, err := fixture.database.SceneLinkSourceInferenceComplete(fixture.ctx)
		if err != nil || complete {
			t.Fatalf("inference complete before running: %v %v", complete, err)
		}
		// Before inference, links without recorded authority read as imported.
		wantSource(t, fixture.sources(t, scene, storage.CatalogEntityPerformer), only, storage.SceneLinkSourceImported, "",
			false)
		if done, err := fixture.database.InferSceneLinkSourcesBatch(fixture.ctx, 1); err != nil || done {
			t.Fatalf("first inference batch = %v, %v", done, err)
		}
		if err := fixture.database.RunSceneLinkSourceInference(fixture.ctx); err != nil {
			t.Fatal(err)
		}
		if complete, err := fixture.database.SceneLinkSourceInferenceComplete(fixture.ctx); err != nil || !complete {
			t.Fatalf("inference did not complete: %v %v", complete, err)
		}
		performers := fixture.sources(t, scene, storage.CatalogEntityPerformer)
		wantSource(t, performers, only, storage.SceneLinkSourceProvider, fixture.provider.ID, false)
		wantSource(t, performers, both, storage.SceneLinkSourceProvider, fixture.provider.ID, false)
		wantSupportingProviders(t, performers[both], fixture.provider.ID, other.ID)
		wantSource(t, fixture.sources(t, scene, storage.CatalogEntityStudio), studio, storage.SceneLinkSourceImported,
			"", false)
		wantSource(t, fixture.sources(t, scene, storage.CatalogEntityTag), unnamed.ID, storage.SceneLinkSourceImported, "",
			false)
		wantSource(t, fixture.sources(t, quiet, storage.CatalogEntityPerformer), quietPerformer.ID,
			storage.SceneLinkSourceImported, "", false)
		// Running again changes nothing.
		if done, err := fixture.database.InferSceneLinkSourcesBatch(fixture.ctx, 10); err != nil || !done {
			t.Fatalf("a finished inference ran again: %v %v", done, err)
		}
	})
}

// An apply adopts identities that were already bound, including imported
// endpoint aliases. A name-only match stays imported even on refresh and repair.
func TestApplyAdoptsUnownedSceneLinksByIdentity(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "link-adoption", 1, func(t *testing.T, fixture sceneLinkingFixture) {
		scene := fixture.scenes[0].ID
		performer := fixture.entity(t, storage.CatalogEntityPerformer, "Imported performer",
			storage.CreateCatalogEntityAliasParams{Namespace: "stash-box:stash.example:performer", ExternalID: "p-imported"})
		studio := fixture.entity(t, storage.CatalogEntityStudio, "Imported studio",
			storage.CreateCatalogEntityAliasParams{Namespace: "stash-box:stash.example:studio", ExternalID: "s-imported"})
		tag := fixture.entity(t, storage.CatalogEntityTag, "Imported tag",
			storage.CreateCatalogEntityAliasParams{Namespace: "stashdb", ExternalID: "t-imported"})
		nameOnly := fixture.entity(t, storage.CatalogEntityPerformer, "Shared Name")
		manual := fixture.entity(t, storage.CatalogEntityPerformer, "Manual performer",
			storage.CreateCatalogEntityAliasParams{Namespace: "stashdb", ExternalID: "p-manual"})
		fixture.setLinks(t, scene, storage.CatalogEntityPerformer, manual.ID)
		for _, id := range []string{performer.ID, studio.ID, tag.ID, nameOnly.ID} {
			if err := storage.AddSceneRelationshipForTest(fixture.database, scene, id); err != nil {
				t.Fatal(err)
			}
		}
		for range 2 {
			fixture.apply(t, scene, studioClaim(`{"id":"s-imported","name":"Renamed studio"}`),
				tagClaim("t-imported", "Renamed tag"),
				performersClaim([2]string{"p-imported", "Renamed performer"},
					[2]string{"p-manual", "Manual performer"}, [2]string{"other-id", "Shared Name"}))
			sources := fixture.sources(t, scene, storage.CatalogEntityPerformer)
			wantSource(t, sources, performer.ID, storage.SceneLinkSourceProvider, fixture.provider.ID, false)
			wantSource(t, sources, nameOnly.ID, storage.SceneLinkSourceImported, "", false)
			wantSource(t, sources, manual.ID, storage.SceneLinkSourceManual, "", false)
		}
		wantSource(t, fixture.sources(t, scene, storage.CatalogEntityStudio), studio.ID,
			storage.SceneLinkSourceProvider, fixture.provider.ID, false)
		wantSource(t, fixture.sources(t, scene, storage.CatalogEntityTag), tag.ID,
			storage.SceneLinkSourceProvider, fixture.provider.ID, false)
		if err := fixture.database.RunSceneLinkSourceInference(fixture.ctx); err != nil {
			t.Fatal(err)
		}
		wantSource(t, fixture.sources(t, scene, storage.CatalogEntityPerformer), nameOnly.ID,
			storage.SceneLinkSourceImported, "", false)
	})
}

func TestStaleSceneApplyCannotTakeOverOrReactivateLinks(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "stale-link-apply", 3, func(t *testing.T, fixture sceneLinkingFixture) {
		earlier := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
		later := earlier.Add(500 * time.Millisecond)
		applyAt := func(t *testing.T, scene string, at time.Time, claim storage.ProviderMetadataClaim) {
			t.Helper()
			claim.ObservedAt = at
			fixture.apply(t, scene, claim)
		}
		linkImported := func(t *testing.T, scene string, kind storage.CatalogEntityKind, name, externalID string) string {
			t.Helper()
			entity := fixture.entity(t, kind, name,
				storage.CreateCatalogEntityAliasParams{Namespace: fixture.provider.Key, ExternalID: externalID})
			if err := storage.AddSceneRelationshipForTest(fixture.database, scene, entity.ID); err != nil {
				t.Fatal(err)
			}
			return entity.ID
		}
		t.Run("imported performer", func(t *testing.T) {
			scene := fixture.scenes[0].ID
			performer := linkImported(t, scene, storage.CatalogEntityPerformer, "Imported Performer", "p-imported")
			applyAt(t, scene, later, performersClaim())
			applyAt(t, scene, earlier, performerClaim("p-imported", "Imported Performer"))
			wantSource(t, fixture.sources(t, scene, storage.CatalogEntityPerformer), performer,
				storage.SceneLinkSourceImported, "", false)
		})
		t.Run("imported studio", func(t *testing.T) {
			scene := fixture.scenes[1].ID
			studio := linkImported(t, scene, storage.CatalogEntityStudio, "Imported Studio", "s-imported")
			applyAt(t, scene, later, studioClaim(`null`))
			applyAt(t, scene, earlier, studioClaim(`{"id":"s-imported","name":"Imported Studio"}`))
			t.Run("source", func(t *testing.T) {
				wantSource(t, fixture.sources(t, scene, storage.CatalogEntityStudio), studio,
					storage.SceneLinkSourceImported, "", false)
			})
			fixture.apply(t, scene, studioClaim(`{"id":"s-new","name":"New Studio"}`))
			if got := fixture.linked(t, scene, storage.CatalogEntityStudio); !slices.Equal(got, []string{studio}) {
				t.Fatalf("stale apply granted studio replacement authority: studios = %v, want %s", got, studio)
			}
		})
		t.Run("provider return status", func(t *testing.T) {
			scene := fixture.scenes[2].ID
			claim := performerClaim("p-owned", "Provider Performer")
			applyAt(t, scene, earlier.Add(-time.Second), claim)
			performer := fixture.aliasOwner(t, fixture.provider.Key, "p-owned")
			applyAt(t, scene, later, performersClaim())
			applyAt(t, scene, earlier, claim)
			wantSource(t, fixture.sources(t, scene, storage.CatalogEntityPerformer), performer,
				storage.SceneLinkSourceProvider, fixture.provider.ID, true)
		})
	})
}

func wantSupportingProviders(t *testing.T, source storage.SceneLinkSource, want ...string) {
	t.Helper()
	var got []string
	for _, provider := range source.Providers {
		got = append(got, provider.ProviderID)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("supporting providers = %v, want %v", got, want)
	}
}

func TestSceneLinkUsesTheProvidersStillReturningIt(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "link-current-providers", 1, func(t *testing.T, fixture sceneLinkingFixture) {
		scene := fixture.scenes[0].ID
		other := fixture.secondProvider(t)
		fixture.apply(t, scene, performerClaim("s-1", "Performer"))
		fixture.applyAs(t, other, scene, performerClaim("tp-1", "Performer"))
		id := fixture.aliasOwner(t, "stashdb", "s-1")
		get := func() map[string]storage.SceneLinkSource {
			return fixture.sources(t, scene, storage.CatalogEntityPerformer)
		}
		wantSupportingProviders(t, get()[id], fixture.provider.ID, other.ID)

		fixture.apply(t, scene, performersClaim())
		wantSource(t, get(), id, storage.SceneLinkSourceProvider, other.ID, false)
		wantSupportingProviders(t, get()[id], other.ID)

		fixture.applyAs(t, other, scene, performersClaim())
		wantSource(t, get(), id, storage.SceneLinkSourceProvider, fixture.provider.ID, true)

		fixture.setLinks(t, scene, storage.CatalogEntityPerformer)
		fixture.apply(t, scene, performerClaim("s-1", "Performer"))
		fixture.applyAs(t, other, scene, performerClaim("tp-1", "Performer"))
		if sources := get(); len(sources) != 0 || !fixture.removed(t, scene, id) {
			t.Fatalf("providers resurrected a removed shared link: %#v", sources)
		}
	})
}

// Decision 2: a link added by hand after the upgrade is not attributed to a
// provider by an inference that reaches it later.
func TestInferenceLeavesLinksAddedByHandManual(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "link-source-inference-manual", 1, func(t *testing.T, fixture sceneLinkingFixture) {
		scene := fixture.scenes[0].ID
		fixture.apply(t, scene, performerClaim("p-1", "Performer"))
		performer := fixture.aliasOwner(t, "stashdb", "p-1")
		if err := storage.ForgetSceneLinkSourcesForTest(fixture.database); err != nil {
			t.Fatal(err)
		}
		fixture.setLinks(t, scene, storage.CatalogEntityPerformer)
		fixture.setLinks(t, scene, storage.CatalogEntityPerformer, performer)
		if err := fixture.database.RunSceneLinkSourceInference(fixture.ctx); err != nil {
			t.Fatal(err)
		}
		wantSource(t, fixture.sources(t, scene, storage.CatalogEntityPerformer), performer, storage.SceneLinkSourceManual,
			"", false)
	})
}

// Decisions 1 and 4, portable import: a snapshot carries each link's provider
// by key and the manual removals; the import gives links to the destination
// provider with that key and never links what was removed.
func TestPortableCatalogCarriesLinkSourcesAndRemovals(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "portable-links", 1, func(t *testing.T, fixture sceneLinkingFixture) {
		scene := fixture.scenes[0].ID
		fixture.apply(t, scene, performersClaim([2]string{"p-a", "Alpha"}, [2]string{"p-b", "Beta"},
			[2]string{"p-c", "Gamma"}))
		alpha, beta := fixture.aliasOwner(t, "stashdb", "p-a"), fixture.aliasOwner(t, "stashdb", "p-b")
		gamma := fixture.aliasOwner(t, "stashdb", "p-c")
		fixture.apply(t, scene, performersClaim([2]string{"p-a", "Alpha"}, [2]string{"p-c", "Gamma"}))
		fixture.setLinks(t, scene, storage.CatalogEntityPerformer, alpha, beta)
		snapshot, err := fixture.database.ExportPortableCatalog(fixture.ctx, fixture.library.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(snapshot.RelationshipRemovals) != 1 || snapshot.RelationshipRemovals[0].EntityID != gamma {
			t.Fatalf("exported removals = %#v", snapshot.RelationshipRemovals)
		}
		target, err := storage.Open(fixture.ctx, storage.Config{DSN: storagetest.DSN(t)})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = target.Close() })
		library, err := target.CreateLibrary(fixture.ctx, storage.CreateLibraryParams{Name: "Target"})
		if err != nil {
			t.Fatal(err)
		}
		provider, err := target.CreateMetadataProvider(fixture.ctx, storage.CreateMetadataProviderParams{
			LibraryID: library.ID, Key: "stashdb", Name: "StashDB", Version: "stash-box-v1",
			Adapter: storage.MetadataProviderAdapterStashBox, ContentProfile: storage.MetadataContentProfileAdult,
			Endpoint: "https://Stash.Example/graphql", AllowedFields: []string{"external_alias", "performers"}})
		if err != nil {
			t.Fatal(err)
		}
		if result, err := target.ImportPortableCatalog(fixture.ctx, library.ID, snapshot,
			storage.PortableCatalogImportOptions{}); err != nil || !result.Applied {
			t.Fatalf("import = %#v, %v", result, err)
		}
		sources, err := target.ListSceneLinkSources(fixture.ctx, scene, storage.CatalogEntityPerformer)
		if err != nil {
			t.Fatal(err)
		}
		wantSource(t, sources, alpha, storage.SceneLinkSourceProvider, provider.ID, false)
		wantSource(t, sources, beta, storage.SceneLinkSourceProvider, provider.ID, true)
		if _, linked := sources[gamma]; linked {
			t.Fatal("the import linked a removed performer")
		}
		if err := target.AccumulateSceneMetadataClaims(fixture.ctx, provider.ID, scene, []storage.ProviderMetadataClaim{
			performersClaim([2]string{"p-c", "Gamma"})}); err != nil {
			t.Fatal(err)
		}
		if removed, err := target.SceneLinkRemoved(fixture.ctx, scene, gamma); err != nil || !removed {
			t.Fatalf("imported removal = %v, %v", removed, err)
		}
		linked, err := target.ListSceneCatalogEntities(fixture.ctx, scene, storage.CatalogEntityPerformer)
		if err != nil || len(linked) != 2 {
			t.Fatalf("an apply re-added an imported removal: %#v, %v", linked, err)
		}
	})
}
