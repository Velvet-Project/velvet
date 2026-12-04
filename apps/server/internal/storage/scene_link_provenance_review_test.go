package storage_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// Link provenance regressions.

func aliasClaim(externalID, evidence string) storage.ProviderMetadataClaim {
	return storage.ProviderMetadataClaim{Field: "external_alias",
		ValueJSON:    json.RawMessage(`{"namespace":"stashdb","externalId":"` + externalID + `"}`),
		EvidenceJSON: json.RawMessage(evidence), Confidence: 1, Authority: 50, ObservedAt: time.Now().UTC()}
}

func (fixture sceneLinkingFixture) applyEntity(t *testing.T, entityID string, claims ...storage.ProviderMetadataClaim) {
	t.Helper()
	if _, err := fixture.database.AccumulateMetadataClaims(fixture.ctx, fixture.provider.ID, entityID, claims); err != nil {
		t.Fatal(err)
	}
}

func (fixture sceneLinkingFixture) mergeItems(t *testing.T, entityID string) []storage.MetadataMatchCandidate {
	t.Helper()
	items, err := fixture.database.ListMetadataMatchCandidatesOfKind(fixture.ctx, fixture.provider.ID, entityID, "",
		storage.MetadataMatchKindEntityMerge, 100)
	if err != nil {
		t.Fatal(err)
	}
	return items
}

const redirectOldToNew = `{"deleted":true,"externalId":"p-old","mergedIntoId":"p-new"}`

// An alias collision alone is no evidence of which entity
// survives. Claims ordered [old, survivor] without a redirect marker move no
// links; the merge is only proposed.
func TestAliasCollisionWithoutRedirectMovesNoLinks(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "collision-no-redirect", 2, func(t *testing.T, fixture sceneLinkingFixture) {
		first, second := fixture.scenes[0].ID, fixture.scenes[1].ID
		fixture.apply(t, first, performerClaim("p-old", "Old Name"))
		fixture.apply(t, second, performerClaim("p-new", "New Name"))
		older, newer := fixture.aliasOwner(t, "stashdb", "p-old"), fixture.aliasOwner(t, "stashdb", "p-new")
		fixture.applyEntity(t, newer, aliasClaim("p-old", `{}`), aliasClaim("p-new", `{}`))
		if got := fixture.linked(t, second, storage.CatalogEntityPerformer); !slices.Equal(got, []string{newer}) {
			t.Fatalf("a collision without a redirect moved the survivor's links: %v", got)
		}
		if got := fixture.linked(t, first, storage.CatalogEntityPerformer); !slices.Equal(got, []string{older}) {
			t.Fatalf("a collision without a redirect moved links: %v", got)
		}
		if fixture.aliasOwner(t, "stashdb", "p-old") != older {
			t.Fatal("a collision moved an alias")
		}
		items := fixture.mergeItems(t, newer)
		if len(items) != 1 || items[0].MatchedEntityID != older || items[0].Status != storage.MetadataMatchPending {
			t.Fatalf("a collision was not proposed for review: %#v", items)
		}
		var evidence struct{ Confirmed bool }
		if err := json.Unmarshal(items[0].EvidenceJSON, &evidence); err != nil || evidence.Confirmed {
			t.Fatalf("an unconfirmed collision reads as a provider merge: %s %v", items[0].EvidenceJSON, err)
		}
	})
}

// A survivor a Stash import linked under the endpoint alias is
// the survivor; the duplicate does not take the provider-key alias.
func TestRedirectFindsTheSurvivorUnderTheStashImportAlias(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "redirect-endpoint-alias", 1, func(t *testing.T, fixture sceneLinkingFixture) {
		scene := fixture.scenes[0].ID
		fixture.apply(t, scene, performerClaim("p-old", "Old Name"))
		duplicate := fixture.aliasOwner(t, "stashdb", "p-old")
		survivor := fixture.entity(t, storage.CatalogEntityPerformer, "Imported Name",
			storage.CreateCatalogEntityAliasParams{Namespace: "stash-box:stash.example:performer", ExternalID: "p-new"})
		fixture.applyEntity(t, duplicate, aliasClaim("p-new", redirectOldToNew), aliasClaim("p-old", redirectOldToNew))
		if owner := fixture.aliasOwner(t, "stashdb", "p-new"); owner == duplicate {
			t.Fatal("the duplicate took the survivor's provider ID")
		}
		if got := fixture.linked(t, scene, storage.CatalogEntityPerformer); !slices.Equal(got, []string{survivor.ID}) {
			t.Fatalf("the provider's link did not move to the imported survivor: %v", got)
		}
		items := fixture.mergeItems(t, duplicate)
		if len(items) != 1 || items[0].MatchedEntityID != survivor.ID {
			t.Fatalf("the merge with the imported survivor was not proposed: %#v", items)
		}
		fixture.decide(t, items[0].ID, storage.MetadataMatchMerge, "")
		if fixture.aliasOwner(t, "stashdb", "p-old") != survivor.ID {
			t.Fatal("the merge decision did not merge into the imported survivor")
		}
	})
}

// Replacing a scene's studio in Match Review removes the old
// studio by hand, so a later apply naming it does not swap it back.
func TestReplaceDecisionRemembersTheDisplacedStudio(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "replace-removal", 1, func(t *testing.T, fixture sceneLinkingFixture) {
		scene := fixture.scenes[0].ID
		manual := fixture.entity(t, storage.CatalogEntityStudio, "Operator Studio")
		fixture.setLinks(t, scene, storage.CatalogEntityStudio, manual.ID)
		fixture.apply(t, scene, studioClaim(`{"id":"s-b","name":"Provider Studio"}`))
		items := fixture.reviews(t, scene)
		if len(items) != 1 || items[0].Kind != storage.MetadataMatchKindStudioConflict {
			t.Fatalf("conflict items = %#v", items)
		}
		fixture.decide(t, items[0].ID, storage.MetadataMatchReplace, "")
		replacement := fixture.aliasOwner(t, "stashdb", "s-b")
		wantSource(t, fixture.sources(t, scene, storage.CatalogEntityStudio), replacement,
			storage.SceneLinkSourceManual, "", false)
		if !fixture.removed(t, scene, manual.ID) {
			t.Fatal("replace did not record the displaced studio as removed")
		}
		fixture.apply(t, scene, studioClaim(`{"id":"s-a","name":"Operator Studio"}`))
		if got := fixture.linked(t, scene, storage.CatalogEntityStudio); !slices.Equal(got, []string{replacement}) {
			t.Fatalf("a refresh swapped the replaced studio back: %v", got)
		}
		fixture.apply(t, scene, studioClaim(`{"id":"s-c","name":"Third Studio"}`))
		if got := fixture.linked(t, scene, storage.CatalogEntityStudio); !slices.Equal(got, []string{replacement}) {
			t.Fatalf("the provider replaced the studio chosen by the operator: %v", got)
		}
	})
}

// A confirmed redirect carries the operator's removals to the
// survivor, including scenes with no live link to the duplicate.
func TestRedirectCarriesManualRemovalsToTheSurvivor(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "redirect-removals", 2, func(t *testing.T, fixture sceneLinkingFixture) {
		scene, other := fixture.scenes[0].ID, fixture.scenes[1].ID
		fixture.apply(t, scene, performerClaim("p-old", "Old Name"))
		duplicate := fixture.aliasOwner(t, "stashdb", "p-old")
		fixture.setLinks(t, scene, storage.CatalogEntityPerformer)
		fixture.apply(t, other, performerClaim("p-new", "New Name"))
		survivor := fixture.aliasOwner(t, "stashdb", "p-new")
		fixture.applyEntity(t, duplicate, aliasClaim("p-new", redirectOldToNew), aliasClaim("p-old", redirectOldToNew))
		if !fixture.removed(t, scene, survivor) {
			t.Fatal("the redirect did not carry the removal to the survivor")
		}
		fixture.apply(t, scene, performerClaim("p-new", "New Name"))
		if got := fixture.linked(t, scene, storage.CatalogEntityPerformer); len(got) != 0 {
			t.Fatalf("an apply brought back the performer the operator removed: %v", got)
		}
	})
}

// A combine where the canonical scene links an entity the source
// scene's operator removed keeps both the link and the removal.
func TestSceneCombineKeepsARemovalTheCanonicalSceneContradicts(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "combine-keeps-removal", 2, func(t *testing.T, fixture sceneLinkingFixture) {
		canonical, source := fixture.scenes[0].ID, fixture.scenes[1].ID
		fixture.apply(t, canonical, performerClaim("p-1", "Performer"))
		performer := fixture.aliasOwner(t, "stashdb", "p-1")
		fixture.setLinks(t, source, storage.CatalogEntityPerformer, performer)
		fixture.setLinks(t, source, storage.CatalogEntityPerformer)
		if err := storage.AttachSceneIdentityForTest(fixture.database, "stashdb", "scene-1", canonical); err != nil {
			t.Fatal(err)
		}
		if err := storage.AttachSceneIdentityForTest(fixture.database, "stashdb", "scene-1", source); err != nil {
			t.Fatal(err)
		}
		if got := fixture.linked(t, canonical, storage.CatalogEntityPerformer); !slices.Equal(got, []string{performer}) {
			t.Fatalf("the combine dropped the canonical scene's link: %v", got)
		}
		if !fixture.removed(t, canonical, performer) {
			t.Fatal("the combine erased the source scene's removal")
		}
		// The provider still names the link it added: it is not marked.
		fixture.apply(t, canonical, performerClaim("p-1", "Performer"))
		wantSource(t, fixture.sources(t, canonical, storage.CatalogEntityPerformer), performer,
			storage.SceneLinkSourceProvider, fixture.provider.ID, false)
		// Once it goes, no provider brings it back.
		fixture.setLinks(t, canonical, storage.CatalogEntityPerformer)
		fixture.apply(t, canonical, performerClaim("p-1", "Performer"))
		if got := fixture.linked(t, canonical, storage.CatalogEntityPerformer); len(got) != 0 {
			t.Fatalf("an apply re-added a removed performer: %v", got)
		}
	})
}

// A re-pointed link keeps its "no longer returned" mark.
func TestRedirectKeepsTheNoLongerReturnedMark(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "redirect-mark", 2, func(t *testing.T, fixture sceneLinkingFixture) {
		scene, other := fixture.scenes[0].ID, fixture.scenes[1].ID
		fixture.apply(t, scene, performerClaim("p-old", "Old Name"))
		duplicate := fixture.aliasOwner(t, "stashdb", "p-old")
		fixture.apply(t, scene, performersClaim())
		fixture.apply(t, other, performerClaim("p-new", "New Name"))
		survivor := fixture.aliasOwner(t, "stashdb", "p-new")
		fixture.applyEntity(t, duplicate, aliasClaim("p-new", redirectOldToNew), aliasClaim("p-old", redirectOldToNew))
		if got := fixture.linked(t, scene, storage.CatalogEntityPerformer); !slices.Equal(got, []string{survivor}) {
			t.Fatalf("the link was not re-pointed: %v", got)
		}
		wantSource(t, fixture.sources(t, scene, storage.CatalogEntityPerformer), survivor,
			storage.SceneLinkSourceProvider, fixture.provider.ID, true)
	})
}

// A portable snapshot preserves explicit manual authority through import and inference.
func TestPortableCatalogPreservesManualAuthority(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "import-manual", 1, func(t *testing.T, fixture sceneLinkingFixture) {
		scene := fixture.scenes[0].ID
		manual := fixture.entity(t, storage.CatalogEntityPerformer, "Alpha",
			storage.CreateCatalogEntityAliasParams{Namespace: fixture.provider.Key, ExternalID: "p-alpha"})
		imported := fixture.entity(t, storage.CatalogEntityPerformer, "Beta",
			storage.CreateCatalogEntityAliasParams{Namespace: fixture.provider.Key, ExternalID: "p-beta"})
		fixture.setLinks(t, scene, storage.CatalogEntityPerformer, manual.ID)
		if err := storage.AddSceneRelationshipForTest(fixture.database, scene, imported.ID); err != nil {
			t.Fatal(err)
		}
		snapshot, err := fixture.database.ExportPortableCatalog(fixture.ctx, fixture.library.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, test := range []struct {
			name    string
			version int
		}{
			{name: "v1", version: 1},
			{name: "v2", version: 2},
			{name: "current", version: storage.PortableCatalogVersion},
		} {
			t.Run(test.name, func(t *testing.T) {
				copy := snapshot
				if test.version != storage.PortableCatalogVersion {
					// The v1 wire format omitted manual on every relationship.
					// The exported records are already in checksum order.
					copy.Manifest.Version = test.version
					copy.Manifest.Checksum = ""
					if test.version == 1 {
						copy.Relationships = slices.Clone(snapshot.Relationships)
						for index := range copy.Relationships {
							copy.Relationships[index].Manual = false
						}
					}
					encoded, err := json.Marshal(copy)
					if err != nil {
						t.Fatal(err)
					}
					checksum := sha256.Sum256(encoded)
					copy.Manifest.Checksum = hex.EncodeToString(checksum[:])
				}
				encoded, err := json.Marshal(copy)
				if err != nil {
					t.Fatal(err)
				}
				var restored storage.PortableCatalogSnapshot
				if err := json.Unmarshal(encoded, &restored); err != nil {
					t.Fatal(err)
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
					LibraryID: library.ID, Key: fixture.provider.Key, Name: fixture.provider.Name,
					Version: fixture.provider.Version, Adapter: fixture.provider.Adapter, PluginID: fixture.provider.PluginID,
					ContentProfile: fixture.provider.ContentProfile, Endpoint: fixture.provider.Endpoint,
					AllowedFields: fixture.provider.AllowedFields})
				if err != nil {
					t.Fatal(err)
				}
				if result, err := target.ImportPortableCatalog(fixture.ctx, library.ID, restored,
					storage.PortableCatalogImportOptions{}); err != nil || !result.Applied {
					t.Fatalf("import = %#v, %v", result, err)
				}
				targetFixture := sceneLinkingFixture{ctx: fixture.ctx, database: target, provider: provider}
				if test.version != 1 {
					wantSource(t, targetFixture.sources(t, scene, storage.CatalogEntityPerformer), imported.ID,
						storage.SceneLinkSourceImported, "", false)
				}
				targetFixture.apply(t, scene, performersClaim([2]string{"p-alpha", "Alpha"}, [2]string{"p-beta", "Beta"}))
				if err := target.RunSceneLinkSourceInference(fixture.ctx); err != nil {
					t.Fatal(err)
				}
				sources := targetFixture.sources(t, scene, storage.CatalogEntityPerformer)
				wantSource(t, sources, manual.ID, storage.SceneLinkSourceManual, "", false)
				if test.version == 1 {
					wantSource(t, sources, imported.ID, storage.SceneLinkSourceManual, "", false)
				} else {
					wantSource(t, sources, imported.ID, storage.SceneLinkSourceProvider, provider.ID, false)
				}
			})
		}
	})
}

// The latest observation is the latest instant, whatever its
// RFC 3339 text: a whole second sorts after a fraction of it as text.
func TestInferenceComparesObservationTimesAsInstants(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "inference-instants", 1, func(t *testing.T, fixture sceneLinkingFixture) {
		scene := fixture.scenes[0].ID
		second := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
		earlier := studioClaim(`null`)
		earlier.EvidenceJSON, earlier.ObservedAt = json.RawMessage(`{"match":"earlier"}`), second
		later := studioClaim(`{"id":"s-1","name":"Studio"}`)
		later.EvidenceJSON, later.ObservedAt = json.RawMessage(`{"match":"later"}`), second.Add(500*time.Millisecond)
		fixture.apply(t, scene, later)
		fixture.apply(t, scene, earlier)
		studio := fixture.aliasOwner(t, "stashdb", "s-1")
		if err := storage.ForgetSceneLinkSourcesForTest(fixture.database); err != nil {
			t.Fatal(err)
		}
		if err := fixture.database.RunSceneLinkSourceInference(fixture.ctx); err != nil {
			t.Fatal(err)
		}
		wantSource(t, fixture.sources(t, scene, storage.CatalogEntityStudio), studio, storage.SceneLinkSourceProvider,
			fixture.provider.ID, false)
	})
}

// The repair sees an apply that lands while it prepares the batch.
// A link stays imported if the latest claim stops naming it before the repair
// takes its lock.
func TestInferenceDoesNotOverwriteAConcurrentApply(t *testing.T) {
	forEachSceneLinkingDatabase(t, "inference-concurrent", 1, func(t *testing.T, fixture sceneLinkingFixture) {
		scene := fixture.scenes[0].ID
		fixture.apply(t, scene, performerClaim("p-1", "Performer"))
		performer := fixture.aliasOwner(t, "stashdb", "p-1")
		if err := storage.ForgetSceneLinkSourcesForTest(fixture.database); err != nil {
			t.Fatal(err)
		}
		applied := false
		storage.SetSceneLinkInferenceBeforeBatchForTest(func() {
			if applied {
				return
			}
			applied = true
			// The provider stops returning the performer.
			stop := performersClaim()
			stop.ObservedAt = time.Now().UTC().Add(time.Minute)
			fixture.apply(t, scene, stop)
		})
		t.Cleanup(func() { storage.SetSceneLinkInferenceBeforeBatchForTest(nil) })
		if err := fixture.database.RunSceneLinkSourceInference(fixture.ctx); err != nil {
			t.Fatal(err)
		}
		if !applied {
			t.Fatal("fixture: the concurrent apply did not run")
		}
		wantSource(t, fixture.sources(t, scene, storage.CatalogEntityPerformer), performer,
			storage.SceneLinkSourceImported, "", false)
	})
}

// Unmerging an entity restores its links' sources and the
// removals of both entities.
func TestUnmergeRestoresSceneLinkProvenance(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "unmerge-provenance", 4, func(t *testing.T, fixture sceneLinkingFixture) {
		provided, manualScene, removedScene, destinationRemoved := fixture.scenes[0].ID, fixture.scenes[1].ID,
			fixture.scenes[2].ID, fixture.scenes[3].ID
		fixture.apply(t, provided, performerClaim("p-source", "Source"))
		source := fixture.aliasOwner(t, "stashdb", "p-source")
		fixture.apply(t, provided, performersClaim())
		destination := fixture.entity(t, storage.CatalogEntityPerformer, "Destination")
		fixture.setLinks(t, manualScene, storage.CatalogEntityPerformer, source)
		fixture.setLinks(t, removedScene, storage.CatalogEntityPerformer, source)
		fixture.setLinks(t, removedScene, storage.CatalogEntityPerformer)
		fixture.setLinks(t, destinationRemoved, storage.CatalogEntityPerformer, destination.ID)
		fixture.setLinks(t, destinationRemoved, storage.CatalogEntityPerformer, source)
		if !fixture.removed(t, destinationRemoved, destination.ID) {
			t.Fatal("fixture: the destination's removal was not recorded")
		}
		if _, err := fixture.database.MergeCatalogEntities(fixture.ctx, destination.ID, source, "duplicate"); err != nil {
			t.Fatal(err)
		}
		if _, err := fixture.database.UnmergeCatalogEntity(fixture.ctx, destination.ID); err != nil {
			t.Fatal(err)
		}
		wantSource(t, fixture.sources(t, provided, storage.CatalogEntityPerformer), source,
			storage.SceneLinkSourceProvider, fixture.provider.ID, true)
		wantSource(t, fixture.sources(t, manualScene, storage.CatalogEntityPerformer), source,
			storage.SceneLinkSourceManual, "", false)
		if !fixture.removed(t, removedScene, source) || fixture.removed(t, removedScene, destination.ID) {
			t.Fatal("the unmerge did not give the source's removal back")
		}
		if !fixture.removed(t, destinationRemoved, destination.ID) {
			t.Fatal("the unmerge did not restore the destination's removal")
		}
		// The restored provider source still behaves as one: the provider
		// returns the link and the mark clears.
		fixture.apply(t, provided, performerClaim("p-source", "Source"))
		wantSource(t, fixture.sources(t, provided, storage.CatalogEntityPerformer), source,
			storage.SceneLinkSourceProvider, fixture.provider.ID, false)
	})
}

// Review 1: keep_separate on an entity merge sticks; a later apply with the
// same redirect moves no more links.
func TestKeepSeparateStopsLaterRedirectsMovingLinks(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "redirect-keep-separate", 3, func(t *testing.T, fixture sceneLinkingFixture) {
		first, second, survivorScene := fixture.scenes[0].ID, fixture.scenes[1].ID, fixture.scenes[2].ID
		fixture.apply(t, first, performerClaim("p-old", "Old Name"))
		duplicate := fixture.aliasOwner(t, "stashdb", "p-old")
		fixture.apply(t, survivorScene, performerClaim("p-new", "New Name"))
		survivor := fixture.aliasOwner(t, "stashdb", "p-new")
		fixture.applyEntity(t, duplicate, aliasClaim("p-new", redirectOldToNew), aliasClaim("p-old", redirectOldToNew))
		if got := fixture.linked(t, first, storage.CatalogEntityPerformer); !slices.Equal(got, []string{survivor}) {
			t.Fatalf("fixture: the first redirect did not move the link: %v", got)
		}
		items := fixture.mergeItems(t, duplicate)
		if len(items) != 1 {
			t.Fatalf("entity merge items = %#v", items)
		}
		fixture.decide(t, items[0].ID, storage.MetadataMatchKeepSeparate, "")
		// The provider links the duplicate to another scene by its old ID.
		fixture.apply(t, second, performerClaim("p-old", "Old Name"))
		fixture.applyEntity(t, duplicate, aliasClaim("p-new", redirectOldToNew), aliasClaim("p-old", redirectOldToNew))
		if got := fixture.linked(t, second, storage.CatalogEntityPerformer); !slices.Equal(got, []string{duplicate}) {
			t.Fatalf("a redirect moved links after the operator kept the entities separate: %v", got)
		}
		if items := fixture.mergeItems(t, duplicate); len(items) != 1 || items[0].Status != storage.MetadataMatchKeepSeparate {
			t.Fatalf("keep_separate was not remembered: %#v", items)
		}
	})
}

// Review 1: claims that state different redirects are ambiguous: nothing moves.
func TestAmbiguousRedirectMovesNoLinks(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "redirect-ambiguous", 2, func(t *testing.T, fixture sceneLinkingFixture) {
		first, second := fixture.scenes[0].ID, fixture.scenes[1].ID
		fixture.apply(t, first, performerClaim("p-old", "Old Name"))
		duplicate := fixture.aliasOwner(t, "stashdb", "p-old")
		fixture.apply(t, second, performerClaim("p-new", "New Name"))
		fixture.applyEntity(t, duplicate, aliasClaim("p-new", redirectOldToNew),
			aliasClaim("p-old", `{"deleted":true,"externalId":"p-new","mergedIntoId":"p-old"}`))
		if got := fixture.linked(t, first, storage.CatalogEntityPerformer); !slices.Equal(got, []string{duplicate}) {
			t.Fatalf("an ambiguous redirect moved links: %v", got)
		}
	})
}

// A provider ID new to the scene, named like the performer the scene already links from that
// provider, is another person to the provider: the linked performer is not a
// candidate, so the tie is among the other records of that name, and once the operator refuses it
// ("Don't link") the provider no longer names the linked performer on the scene, so its link is
// marked no longer returned. (Older builds kept the linked performer as a tie candidate and
// returned.)
func TestRefusedTieOverAnotherProviderIDMarksTheLinkedPerformer(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "refused-returned", 1, func(t *testing.T, fixture sceneLinkingFixture) {
		scene := fixture.scenes[0].ID
		fixture.apply(t, scene, performerClaim("p-twin", "Twin"))
		linked := fixture.aliasOwner(t, "stashdb", "p-twin")
		// Two more local Twins, and the provider names a Twin by a new ID. The linked Twin holds
		// another of the provider's IDs, so it is another person to the provider and not a
		// candidate; the two others tie.
		fixture.entity(t, storage.CatalogEntityPerformer, "Twin")
		fixture.entity(t, storage.CatalogEntityPerformer, "Twin")
		fixture.apply(t, scene, performerClaim("p-twin-2", "Twin"))
		items := fixture.reviews(t, scene)
		if len(items) != 1 || items[0].Kind != storage.MetadataMatchKindPerformerTie {
			t.Fatalf("tie items = %#v", items)
		}
		for _, candidate := range items[0].LocalEntities {
			if candidate.ID == linked {
				t.Fatal("the performer holding another of the provider's IDs is a tie candidate")
			}
		}
		fixture.decide(t, items[0].ID, storage.MetadataMatchUnmatched, "")
		fixture.apply(t, scene, performerClaim("p-twin-2", "Twin"))
		wantSource(t, fixture.sources(t, scene, storage.CatalogEntityPerformer), linked,
			storage.SceneLinkSourceProvider, fixture.provider.ID, true)
	})
}

// A studio tie decision replaces the deciding scene's tied studio; like a
// conflict's replace, that removes the displaced studio by hand.
func TestStudioTieDecisionRemembersTheDisplacedStudio(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "tie-replace-removal", 1, func(t *testing.T, fixture sceneLinkingFixture) {
		scene := fixture.scenes[0].ID
		held := fixture.entity(t, storage.CatalogEntityStudio, "Shared Studio")
		chosen := fixture.entity(t, storage.CatalogEntityStudio, "Shared Studio")
		fixture.setLinks(t, scene, storage.CatalogEntityStudio, held.ID)
		fixture.apply(t, scene, studioClaim(`{"id":"s-shared","name":"Shared Studio"}`))
		items := fixture.reviews(t, scene)
		if len(items) != 1 || items[0].Kind != storage.MetadataMatchKindStudioTie {
			t.Fatalf("tie items = %#v", items)
		}
		fixture.decide(t, items[0].ID, storage.MetadataMatchMatched, chosen.ID)
		if got := fixture.linked(t, scene, storage.CatalogEntityStudio); !slices.Equal(got, []string{chosen.ID}) {
			t.Fatalf("the tie decision did not replace the scene's studio: %v", got)
		}
		if !fixture.removed(t, scene, held.ID) {
			t.Fatal("the tie decision did not record the displaced studio as removed")
		}
		wantSource(t, fixture.sources(t, scene, storage.CatalogEntityStudio), chosen.ID,
			storage.SceneLinkSourceManual, "", false)
	})
}

// A tie decision on a scene holding several tied studios keeps only the
// chosen one; every studio it removes is recorded as removed by hand, and the
// chosen one keeps the source it had.
func TestStudioTieDecisionRemembersEveryDisplacedStudio(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "tie-replace-every-removal", 1, func(t *testing.T, fixture sceneLinkingFixture) {
		scene := fixture.scenes[0].ID
		first := fixture.entity(t, storage.CatalogEntityStudio, "Shared Studio")
		second := fixture.entity(t, storage.CatalogEntityStudio, "Shared Studio")
		third := fixture.entity(t, storage.CatalogEntityStudio, "Shared Studio")
		fixture.setLinks(t, scene, storage.CatalogEntityStudio, first.ID)
		if err := storage.AddSceneRelationshipForTest(fixture.database, scene, second.ID); err != nil {
			t.Fatal(err)
		}
		if err := storage.AddSceneRelationshipForTest(fixture.database, scene, third.ID); err != nil {
			t.Fatal(err)
		}
		fixture.apply(t, scene, studioClaim(`{"id":"s-shared","name":"Shared Studio"}`))
		items := fixture.reviews(t, scene)
		if len(items) != 1 || items[0].Kind != storage.MetadataMatchKindStudioTie {
			t.Fatalf("tie items = %#v", items)
		}
		fixture.decide(t, items[0].ID, storage.MetadataMatchMatched, first.ID)
		if got := fixture.linked(t, scene, storage.CatalogEntityStudio); !slices.Equal(got, []string{first.ID}) {
			t.Fatalf("the tie decision left other tied studios on the scene: %v", got)
		}
		if !fixture.removed(t, scene, second.ID) || !fixture.removed(t, scene, third.ID) {
			t.Fatal("the tie decision did not record every displaced studio as removed")
		}
		if fixture.removed(t, scene, first.ID) {
			t.Fatal("the chosen studio was recorded as removed")
		}
		wantSource(t, fixture.sources(t, scene, storage.CatalogEntityStudio), first.ID, storage.SceneLinkSourceManual,
			"", false)
	})
}

// Re-check 2: keep_separate is about the pair, whichever direction the
// provider's claims pointed when it was decided.
func TestKeepSeparateHoldsForThePairInEitherDirection(t *testing.T) {
	t.Parallel()
	const redirectNewToOld = `{"deleted":true,"externalId":"p-new","mergedIntoId":"p-old"}`
	forEachSceneLinkingDatabase(t, "keep-separate-pair", 2, func(t *testing.T, fixture sceneLinkingFixture) {
		first, second := fixture.scenes[0].ID, fixture.scenes[1].ID
		fixture.apply(t, first, performerClaim("p-old", "Old Name"))
		older := fixture.aliasOwner(t, "stashdb", "p-old")
		fixture.apply(t, second, performerClaim("p-new", "New Name"))
		newer := fixture.aliasOwner(t, "stashdb", "p-new")

		// An unconfirmed collision on the newer entity, kept separate.
		fixture.applyEntity(t, newer, aliasClaim("p-old", `{}`))
		items := fixture.mergeItems(t, newer)
		if len(items) != 1 {
			t.Fatalf("collision items = %#v", items)
		}
		fixture.decide(t, items[0].ID, storage.MetadataMatchKeepSeparate, "")
		// Then a confirmed redirect the other way: nothing moves.
		fixture.applyEntity(t, older, aliasClaim("p-new", redirectOldToNew), aliasClaim("p-old", redirectOldToNew))
		if got := fixture.linked(t, first, storage.CatalogEntityPerformer); !slices.Equal(got, []string{older}) {
			t.Fatalf("a redirect moved links of a pair kept separate the other way round: %v", got)
		}
		if items := fixture.mergeItems(t, older); len(items) != 1 || items[0].Status != storage.MetadataMatchKeepSeparate {
			t.Fatalf("the other direction's item is not kept separate: %#v", items)
		}

		// And the reverse: a confirmed redirect newer→older, now kept.
		fixture.applyEntity(t, newer, aliasClaim("p-old", redirectNewToOld), aliasClaim("p-new", redirectNewToOld))
		if got := fixture.linked(t, second, storage.CatalogEntityPerformer); !slices.Equal(got, []string{newer}) {
			t.Fatalf("a reverse redirect moved links of a pair kept separate: %v", got)
		}
	})
}

// Re-check 3: an unmerge restores the snapshot exactly. A scene combine can
// leave an entity both linked and removed on a scene; the source's link
// keeps its provider and its removal, and the destination's removal on a
// scene it still links comes back too.
func TestUnmergeRestoresLinksThatAlsoHaveRemovals(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "unmerge-link-and-removal", 2, func(t *testing.T, fixture sceneLinkingFixture) {
		sourceScene, sharedScene := fixture.scenes[0].ID, fixture.scenes[1].ID
		fixture.apply(t, sourceScene, performerClaim("p-source", "Source"))
		source := fixture.aliasOwner(t, "stashdb", "p-source")
		if err := storage.RecordSceneLinkRemovalOnlyForTest(fixture.database, sourceScene, source); err != nil {
			t.Fatal(err)
		}
		destination := fixture.entity(t, storage.CatalogEntityPerformer, "Destination")
		fixture.setLinks(t, sharedScene, storage.CatalogEntityPerformer, destination.ID, source)
		if err := storage.RecordSceneLinkRemovalOnlyForTest(fixture.database, sharedScene, destination.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := fixture.database.MergeCatalogEntities(fixture.ctx, destination.ID, source, "duplicate"); err != nil {
			t.Fatal(err)
		}
		if _, err := fixture.database.UnmergeCatalogEntity(fixture.ctx, destination.ID); err != nil {
			t.Fatal(err)
		}
		wantSource(t, fixture.sources(t, sourceScene, storage.CatalogEntityPerformer), source,
			storage.SceneLinkSourceProvider, fixture.provider.ID, false)
		if !fixture.removed(t, sourceScene, source) {
			t.Fatal("the unmerge lost the source's removal beside its link")
		}
		if !fixture.removed(t, sharedScene, destination.ID) {
			t.Fatal("the unmerge lost the destination's removal on a scene it still links")
		}
	})
}

func TestLegacyPortableCatalogKeepsProviderLinksImportedUntilTheProviderExists(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "import-legacy-provider", 1, func(t *testing.T, fixture sceneLinkingFixture) {
		scene := fixture.scenes[0].ID
		owned := fixture.entity(t, storage.CatalogEntityPerformer, "Gamma",
			storage.CreateCatalogEntityAliasParams{Namespace: fixture.provider.Key, ExternalID: "p-gamma"})
		fixture.apply(t, scene, performersClaim([2]string{"p-gamma", "Gamma"}))
		wantSource(t, fixture.sources(t, scene, storage.CatalogEntityPerformer), owned.ID,
			storage.SceneLinkSourceProvider, fixture.provider.ID, false)
		snapshot, err := fixture.database.ExportPortableCatalog(fixture.ctx, fixture.library.ID)
		if err != nil {
			t.Fatal(err)
		}
		// The v1 wire format: no manual flag, the owning provider's key kept.
		legacy := snapshot
		legacy.Manifest.Version = 1
		legacy.Manifest.Checksum = ""
		legacy.Relationships = slices.Clone(snapshot.Relationships)
		for index := range legacy.Relationships {
			legacy.Relationships[index].Manual = false
		}
		encoded, err := json.Marshal(legacy)
		if err != nil {
			t.Fatal(err)
		}
		checksum := sha256.Sum256(encoded)
		legacy.Manifest.Checksum = hex.EncodeToString(checksum[:])
		if encoded, err = json.Marshal(legacy); err != nil {
			t.Fatal(err)
		}
		var restored storage.PortableCatalogSnapshot
		if err := json.Unmarshal(encoded, &restored); err != nil {
			t.Fatal(err)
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
		// Restored before the provider is configured on this server.
		if result, err := target.ImportPortableCatalog(fixture.ctx, library.ID, restored,
			storage.PortableCatalogImportOptions{}); err != nil || !result.Applied {
			t.Fatalf("import = %#v, %v", result, err)
		}
		targetFixture := sceneLinkingFixture{ctx: fixture.ctx, database: target}
		wantSource(t, targetFixture.sources(t, scene, storage.CatalogEntityPerformer), owned.ID,
			storage.SceneLinkSourceImported, "", false)
		provider, err := target.CreateMetadataProvider(fixture.ctx, storage.CreateMetadataProviderParams{
			LibraryID: library.ID, Key: fixture.provider.Key, Name: fixture.provider.Name,
			Version: fixture.provider.Version, Adapter: fixture.provider.Adapter, PluginID: fixture.provider.PluginID,
			ContentProfile: fixture.provider.ContentProfile, Endpoint: fixture.provider.Endpoint,
			AllowedFields: fixture.provider.AllowedFields})
		if err != nil {
			t.Fatal(err)
		}
		targetFixture.provider = provider
		targetFixture.apply(t, scene, performersClaim([2]string{"p-gamma", "Gamma"}))
		wantSource(t, targetFixture.sources(t, scene, storage.CatalogEntityPerformer), owned.ID,
			storage.SceneLinkSourceProvider, provider.ID, false)
	})
}
