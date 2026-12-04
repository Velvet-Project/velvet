package storage_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// Scene-data linking: what applying a scene's provider claims
// links, and the links it holds for Match Review instead.

type sceneLinkingFixture struct {
	ctx      context.Context
	database *storage.Database
	library  storage.Library
	scenes   []storage.Scene
	provider storage.MetadataProvider
}

func forEachSceneLinkingDatabase(t *testing.T, name string, sceneCount int, run func(*testing.T, sceneLinkingFixture)) {
	forEachCharacterizationDatabase(t, name, func(t *testing.T, database *storage.Database) {
		ctx := context.Background()
		library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Scene linking"})
		if err != nil {
			t.Fatal(err)
		}
		source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{
			LibraryID: library.ID, Name: "Media", Kind: storage.LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		fixture := sceneLinkingFixture{ctx: ctx, database: database, library: library}
		for index := range sceneCount {
			path := "scene-" + strings.Repeat("x", index+1) + ".mp4"
			now := time.Now().UTC()
			if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: library.ID, SourceID: source.ID,
				RelativePath: path, SHA256: strings.Repeat(string(rune('a'+index)), 64), Size: int64(index + 1),
				ModifiedAt: now, ObservedAt: now}}); err != nil {
				t.Fatal(err)
			}
			locations, err := database.ListFileLocations(ctx, library.ID)
			if err != nil {
				t.Fatal(err)
			}
			blobID := ""
			for _, location := range locations {
				if location.RelativePath == path {
					blobID = location.BlobID
				}
			}
			graph, err := database.CreateCanonicalSceneGraph(ctx, storage.CreateCanonicalSceneGraphParams{
				LibraryID: library.ID, Title: path, Editions: []storage.CreateEditionParams{{Name: "Original",
					Presentations: []storage.CreatePresentationParams{{Kind: "flat", Projection: "rectilinear",
						StereoLayout: "mono", EyeOrder: "not_applicable", FlatViewMode: "native",
						Renditions: []storage.CreateRenditionParams{{BlobID: blobID, Label: "1080p", DurationMS: 60_000}}}}}},
			})
			if err != nil {
				t.Fatal(err)
			}
			fixture.scenes = append(fixture.scenes, graph.Scene)
		}
		fixture.provider, err = database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
			LibraryID: library.ID, Key: "stashdb", Name: "StashDB", Version: "stash-box-v1",
			Adapter: storage.MetadataProviderAdapterStashBox, ContentProfile: storage.MetadataContentProfileAdult,
			Endpoint: "https://Stash.Example/graphql", AllowedFields: []string{"external_alias", "performers", "studio", "tags"},
		})
		if err != nil {
			t.Fatal(err)
		}
		run(t, fixture)
	})
}

func (fixture sceneLinkingFixture) entity(t *testing.T, kind storage.CatalogEntityKind, name string,
	aliases ...storage.CreateCatalogEntityAliasParams) storage.CatalogEntity {
	t.Helper()
	entity, err := fixture.database.CreateCatalogEntity(fixture.ctx, storage.CreateCatalogEntityParams{
		LibraryID: fixture.library.ID, Kind: kind, Name: name, Aliases: aliases})
	if err != nil {
		t.Fatal(err)
	}
	return entity
}

// aka gives entity local AKAs through an operator override, as the
// performer editor saves them.
func (fixture sceneLinkingFixture) aka(t *testing.T, entity storage.CatalogEntity, names ...string) {
	t.Helper()
	value, _ := json.Marshal(names)
	if _, _, err := fixture.database.SetMetadataOverride(fixture.ctx, storage.SetMetadataOverrideParams{
		EntityID: entity.ID, Field: "aliases", ValueJSON: value, Actor: "operator"}); err != nil {
		t.Fatal(err)
	}
}

func (fixture sceneLinkingFixture) apply(t *testing.T, sceneID string, claims ...storage.ProviderMetadataClaim) {
	t.Helper()
	if err := fixture.database.AccumulateSceneMetadataClaims(fixture.ctx, fixture.provider.ID, sceneID, claims); err != nil {
		t.Fatal(err)
	}
}

func studioClaim(value string) storage.ProviderMetadataClaim {
	return storage.ProviderMetadataClaim{Field: "studio", ValueJSON: json.RawMessage(value),
		EvidenceJSON: json.RawMessage(`{"match":"fingerprint"}`), Confidence: 1, Authority: 50, ObservedAt: time.Now().UTC()}
}

func performerClaim(id, name string) storage.ProviderMetadataClaim {
	return storage.ProviderMetadataClaim{Field: "performers",
		ValueJSON:    json.RawMessage(`[{"performer":{"id":"` + id + `","name":"` + name + `"},"as":""}]`),
		EvidenceJSON: json.RawMessage(`{"match":"fingerprint"}`), Confidence: 1, Authority: 50, ObservedAt: time.Now().UTC()}
}

func tagClaim(id, name string) storage.ProviderMetadataClaim {
	return storage.ProviderMetadataClaim{Field: "tags", ValueJSON: json.RawMessage(`[{"id":"` + id + `","name":"` + name + `"}]`),
		EvidenceJSON: json.RawMessage(`{"match":"fingerprint"}`), Confidence: 1, Authority: 50, ObservedAt: time.Now().UTC()}
}

func (fixture sceneLinkingFixture) linked(t *testing.T, sceneID string, kind storage.CatalogEntityKind) []string {
	t.Helper()
	entities, err := fixture.database.ListSceneCatalogEntities(fixture.ctx, sceneID, kind)
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, len(entities))
	for index, entity := range entities {
		ids[index] = entity.ID
	}
	return ids
}

func (fixture sceneLinkingFixture) reviews(t *testing.T, sceneID string) []storage.MetadataMatchCandidate {
	t.Helper()
	items, err := fixture.database.ListMetadataMatchCandidates(fixture.ctx, fixture.provider.ID, sceneID, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	return items
}

func (fixture sceneLinkingFixture) aliasOwner(t *testing.T, namespace, externalID string) string {
	t.Helper()
	owner, err := fixture.database.ResolveCatalogEntityAlias(fixture.ctx, fixture.library.ID, namespace, externalID)
	if err != nil && !errors.Is(err, storage.ErrCatalogEntityNotFound) {
		t.Fatal(err)
	}
	return owner
}

func (fixture sceneLinkingFixture) decide(t *testing.T, candidateID, decision, entityID string) storage.MetadataMatchCandidate {
	t.Helper()
	item, err := fixture.database.DecideMetadataMatchCandidate(fixture.ctx, storage.MetadataMatchDecisionParams{
		ProviderID: fixture.provider.ID, CandidateID: candidateID, Decision: decision, EntityID: entityID, Actor: "operator"})
	if err != nil {
		t.Fatalf("decide %s: %v", decision, err)
	}
	return item
}

func localEntityIDs(item storage.MetadataMatchCandidate) []string {
	ids := make([]string, len(item.LocalEntities))
	for index, entity := range item.LocalEntities {
		ids[index] = entity.ID
	}
	slices.Sort(ids)
	return ids
}

func sortedLinkIDs(ids ...string) []string {
	sorted := slices.Clone(ids)
	slices.Sort(sorted)
	return sorted
}

// A provider studio that differs from the scene's studio is held for
// Match Review as "provider says X, scene has Y", and the scene keeps Y.
func TestSceneStudioConflictAwaitsMatchReviewAndRemembersKeep(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "studio-conflict-keep", 1, func(t *testing.T, fixture sceneLinkingFixture) {
		scene := fixture.scenes[0].ID
		manual := fixture.entity(t, storage.CatalogEntityStudio, "Operator Studio")
		if err := fixture.database.SetSceneCatalogEntities(fixture.ctx, scene, storage.CatalogEntityStudio, []string{manual.ID}); err != nil {
			t.Fatal(err)
		}
		fixture.apply(t, scene, studioClaim(`{"id":"remote-studio","name":"Provider Studio"}`))
		if got := fixture.linked(t, scene, storage.CatalogEntityStudio); !slices.Equal(got, []string{manual.ID}) {
			t.Fatalf("the provider overwrote the scene's studio: %v", got)
		}
		studios, err := fixture.database.ListCatalogEntities(fixture.ctx, fixture.library.ID, storage.CatalogEntityStudio)
		if err != nil || len(studios) != 1 {
			t.Fatalf("a held studio conflict created a studio: %#v %v", studios, err)
		}
		items := fixture.reviews(t, scene)
		if len(items) != 1 {
			t.Fatalf("conflict items = %#v", items)
		}
		item := items[0]
		if item.Kind != storage.MetadataMatchKindStudioConflict || item.Status != storage.MetadataMatchPending ||
			item.EntityKind != "scene" || item.ExternalID != "remote-studio" || item.DisplayName != "Provider Studio" ||
			!item.Available || !slices.Equal(localEntityIDs(item), []string{manual.ID}) ||
			item.LocalEntities[0].Name != "Operator Studio" || item.LocalEntities[0].Kind != storage.CatalogEntityStudio {
			t.Fatalf("conflict item = %#v", item)
		}
		var evidence struct {
			Incoming struct{ Kind, ExternalID, Name string } `json:"incoming"`
		}
		if err := json.Unmarshal(item.EvidenceJSON, &evidence); err != nil || evidence.Incoming.Kind != "studio" ||
			evidence.Incoming.ExternalID != "remote-studio" || evidence.Incoming.Name != "Provider Studio" {
			t.Fatalf("conflict evidence = %s %v", item.EvidenceJSON, err)
		}
		for _, wrong := range []string{storage.MetadataMatchMatched, storage.MetadataMatchUnmatched} {
			if _, err := fixture.database.DecideMetadataMatchCandidate(fixture.ctx, storage.MetadataMatchDecisionParams{
				ProviderID: fixture.provider.ID, CandidateID: item.ID, Decision: wrong, Actor: "operator"}); !errors.Is(err, storage.ErrMetadataClaimInvalid) {
				t.Fatalf("a studio conflict accepted %s: %v", wrong, err)
			}
		}
		// The review inbox lists the scene under linking, not ambiguous.
		for review, want := range map[string]int{"linking": 1, "ambiguous": 0} {
			page, err := fixture.database.ListScenesPage(fixture.ctx, storage.ListScenesPageParams{LibraryID: fixture.library.ID,
				Limit: 10, Review: review})
			if err != nil || len(page.Items) != want {
				t.Fatalf("%s inbox = %#v %v", review, page.Items, err)
			}
		}
		kept := fixture.decide(t, item.ID, storage.MetadataMatchKeep, "")
		if page, err := fixture.database.ListScenesPage(fixture.ctx, storage.ListScenesPageParams{LibraryID: fixture.library.ID,
			Limit: 10, Review: "linking"}); err != nil || len(page.Items) != 0 {
			t.Fatalf("a decided conflict stayed in the inbox: %#v %v", page.Items, err)
		}
		if kept.Status != storage.MetadataMatchKeepSeparate || kept.Kind != storage.MetadataMatchKindStudioConflict {
			t.Fatalf("kept = %#v", kept)
		}
		// The same conflict from the same provider isn't raised again.
		fixture.apply(t, scene, studioClaim(`{"id":"remote-studio","name":"Provider Studio"}`))
		items = fixture.reviews(t, scene)
		if len(items) != 1 || items[0].Status != storage.MetadataMatchKeepSeparate {
			t.Fatalf("a kept conflict was raised again: %#v", items)
		}
		if got := fixture.linked(t, scene, storage.CatalogEntityStudio); !slices.Equal(got, []string{manual.ID}) {
			t.Fatalf("keep changed the studio: %v", got)
		}
		// A different studio from the provider is a new conflict.
		fixture.apply(t, scene, studioClaim(`{"id":"other-remote","name":"Other Studio"}`))
		pending, err := fixture.database.ListMetadataMatchCandidates(fixture.ctx, fixture.provider.ID, scene,
			storage.MetadataMatchPending, 100)
		if err != nil || len(pending) != 1 || pending[0].ExternalID != "other-remote" {
			t.Fatalf("a new conflict was not raised: %#v %v", pending, err)
		}
	})
}

func TestSceneStudioConflictReplaceLinksTheProviderStudio(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "studio-conflict-replace", 1, func(t *testing.T, fixture sceneLinkingFixture) {
		scene := fixture.scenes[0].ID
		manual := fixture.entity(t, storage.CatalogEntityStudio, "Operator Studio")
		if err := fixture.database.SetSceneCatalogEntities(fixture.ctx, scene, storage.CatalogEntityStudio, []string{manual.ID}); err != nil {
			t.Fatal(err)
		}
		fixture.apply(t, scene, studioClaim(`{"id":"remote-studio","name":"Provider Studio","urls":[{"url":"https://providerstudio.com"}]}`))
		items := fixture.reviews(t, scene)
		if len(items) != 1 {
			t.Fatalf("conflict items = %#v", items)
		}
		replaced := fixture.decide(t, items[0].ID, storage.MetadataMatchReplace, "")
		if replaced.Status != storage.MetadataMatchMatched {
			t.Fatalf("replaced = %#v", replaced)
		}
		owner := fixture.aliasOwner(t, "stashdb", "remote-studio")
		if owner == "" || owner == manual.ID || replaced.MatchedEntityID != owner {
			t.Fatalf("replace did not create and alias the provider studio: owner=%q item=%#v", owner, replaced)
		}
		if got := fixture.linked(t, scene, storage.CatalogEntityStudio); !slices.Equal(got, []string{owner}) {
			t.Fatalf("scene studio after replace = %v", got)
		}
		graph, err := fixture.database.GetCatalogEntityGraph(fixture.ctx, owner)
		if err != nil || graph.Entity.Name != "Provider Studio" {
			t.Fatalf("replaced studio = %#v %v", graph.Entity, err)
		}
		hasURLs := false
		for _, claim := range graph.Claims {
			hasURLs = hasURLs || claim.Field == "urls"
		}
		if !hasURLs {
			t.Fatalf("replace skipped the identity claims a normal apply records: %#v", graph.Claims)
		}
		if _, err := fixture.database.GetCatalogEntityGraph(fixture.ctx, manual.ID); err != nil {
			t.Fatalf("replace deleted the previous studio: %v", err)
		}
		// The provider now agrees with the scene; nothing is raised again.
		fixture.apply(t, scene, studioClaim(`{"id":"remote-studio","name":"Provider Studio"}`))
		pending, err := fixture.database.ListMetadataMatchCandidates(fixture.ctx, fixture.provider.ID, scene,
			storage.MetadataMatchPending, 100)
		if err != nil || len(pending) != 0 {
			t.Fatalf("a replaced conflict was raised again: %#v %v", pending, err)
		}
	})
}

func TestSceneStudioConflictReplaceLinksAnExistingStudioByName(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "studio-conflict-replace-existing", 1, func(t *testing.T, fixture sceneLinkingFixture) {
		scene := fixture.scenes[0].ID
		manual := fixture.entity(t, storage.CatalogEntityStudio, "Operator Studio")
		existing := fixture.entity(t, storage.CatalogEntityStudio, "Provider Studio")
		if err := fixture.database.SetSceneCatalogEntities(fixture.ctx, scene, storage.CatalogEntityStudio, []string{manual.ID}); err != nil {
			t.Fatal(err)
		}
		fixture.apply(t, scene, studioClaim(`{"id":"remote-studio","name":"Provider Studio"}`))
		items := fixture.reviews(t, scene)
		if len(items) != 1 || items[0].Kind != storage.MetadataMatchKindStudioConflict {
			t.Fatalf("conflict items = %#v", items)
		}
		fixture.decide(t, items[0].ID, storage.MetadataMatchReplace, "")
		if got := fixture.linked(t, scene, storage.CatalogEntityStudio); !slices.Equal(got, []string{existing.ID}) {
			t.Fatalf("replace did not link the existing studio: %v", got)
		}
		if owner := fixture.aliasOwner(t, "stashdb", "remote-studio"); owner != existing.ID {
			t.Fatalf("replace aliased %q, want the existing studio", owner)
		}
	})
}

// A studio with URLs but no website match falls back to one exact name
// or local AKA match before a new studio is created.
func TestSceneStudioWithoutWebsiteMatchFallsBackToItsName(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "studio-name-fallback", 3, func(t *testing.T, fixture sceneLinkingFixture) {
		byName := fixture.entity(t, storage.CatalogEntityStudio, "Same Label")
		fixture.apply(t, fixture.scenes[0].ID, studioClaim(`{"id":"same","name":"Same Label","urls":[{"url":"https://differentlabel.com"}]}`))
		if got := fixture.linked(t, fixture.scenes[0].ID, storage.CatalogEntityStudio); !slices.Equal(got, []string{byName.ID}) {
			t.Fatalf("URL studio did not fall back to its name: %v", got)
		}
		if owner := fixture.aliasOwner(t, "stashdb", "same"); owner != byName.ID {
			t.Fatalf("name fallback aliased %q", owner)
		}
		byAKA := fixture.entity(t, storage.CatalogEntityStudio, "Brand")
		fixture.aka(t, byAKA, "Brand Label")
		fixture.apply(t, fixture.scenes[1].ID, studioClaim(`{"id":"brand","name":"brand label","urls":[{"url":"https://brandlabel.com"}]}`))
		if got := fixture.linked(t, fixture.scenes[1].ID, storage.CatalogEntityStudio); !slices.Equal(got, []string{byAKA.ID}) {
			t.Fatalf("URL studio did not fall back to a local AKA: %v", got)
		}
		// A scene that already has the studio, by name, is not a conflict.
		existing := fixture.entity(t, storage.CatalogEntityStudio, "Kept Label")
		if err := fixture.database.SetSceneCatalogEntities(fixture.ctx, fixture.scenes[2].ID, storage.CatalogEntityStudio,
			[]string{existing.ID}); err != nil {
			t.Fatal(err)
		}
		fixture.apply(t, fixture.scenes[2].ID, studioClaim(`{"id":"kept","name":"Kept Label","urls":[{"url":"https://elsewhere.com"}]}`))
		if items := fixture.reviews(t, fixture.scenes[2].ID); len(items) != 0 {
			t.Fatalf("a name match on the scene's studio raised %#v", items)
		}
		if owner := fixture.aliasOwner(t, "stashdb", "kept"); owner != existing.ID {
			t.Fatalf("matched studio was not aliased: %q", owner)
		}
		studios, err := fixture.database.ListCatalogEntities(fixture.ctx, fixture.library.ID, storage.CatalogEntityStudio)
		if err != nil || len(studios) != 3 {
			t.Fatalf("name fallback created studios: %#v %v", studios, err)
		}
	})
}

func TestSceneStudioNameTieAwaitsMatchReview(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "studio-name-tie", 4, func(t *testing.T, fixture sceneLinkingFixture) {
		first := fixture.entity(t, storage.CatalogEntityStudio, "Duplicate")
		second := fixture.entity(t, storage.CatalogEntityStudio, "duplicate")
		claim := studioClaim(`{"id":"dup","name":"Duplicate","urls":[{"url":"https://duplicate.example.com"}]}`)
		fixture.apply(t, fixture.scenes[0].ID, claim)
		fixture.apply(t, fixture.scenes[1].ID, claim)
		studios, err := fixture.database.ListCatalogEntities(fixture.ctx, fixture.library.ID, storage.CatalogEntityStudio)
		if err != nil || len(studios) != 2 {
			t.Fatalf("a tie created a studio: %#v %v", studios, err)
		}
		var ties []storage.MetadataMatchCandidate
		for _, scene := range fixture.scenes[:2] {
			if got := fixture.linked(t, scene.ID, storage.CatalogEntityStudio); len(got) != 0 {
				t.Fatalf("a tie linked %v", got)
			}
			items := fixture.reviews(t, scene.ID)
			if len(items) != 1 || items[0].Kind != storage.MetadataMatchKindStudioTie || items[0].Status != storage.MetadataMatchPending ||
				items[0].ExternalID != "dup" || !slices.Equal(localEntityIDs(items[0]), sortedLinkIDs(first.ID, second.ID)) {
				t.Fatalf("tie items = %#v", items)
			}
			ties = append(ties, items[0])
		}
		outsider := fixture.entity(t, storage.CatalogEntityStudio, "Outsider")
		for _, wrong := range []storage.MetadataMatchDecisionParams{
			{Decision: storage.MetadataMatchMatched, EntityID: outsider.ID},
			{Decision: storage.MetadataMatchMatched},
			{Decision: storage.MetadataMatchReplace},
			{Decision: storage.MetadataMatchKeep},
		} {
			wrong.ProviderID, wrong.CandidateID, wrong.Actor = fixture.provider.ID, ties[0].ID, "operator"
			if _, err := fixture.database.DecideMetadataMatchCandidate(fixture.ctx, wrong); !errors.Is(err, storage.ErrMetadataClaimInvalid) {
				t.Fatalf("a tie accepted %#v: %v", wrong, err)
			}
		}
		chosen := fixture.decide(t, ties[0].ID, storage.MetadataMatchMatched, second.ID)
		if chosen.Status != storage.MetadataMatchMatched || chosen.MatchedEntityID != second.ID {
			t.Fatalf("chosen = %#v", chosen)
		}
		if owner := fixture.aliasOwner(t, "stashdb", "dup"); owner != second.ID {
			t.Fatalf("choice aliased %q", owner)
		}
		// Resolving the tie once resolves it on every scene that held it.
		for _, scene := range fixture.scenes[:2] {
			if got := fixture.linked(t, scene.ID, storage.CatalogEntityStudio); !slices.Equal(got, []string{second.ID}) {
				t.Fatalf("scene %s studio = %v", scene.ID, got)
			}
			if items := fixture.reviews(t, scene.ID); len(items) != 1 || items[0].Status != storage.MetadataMatchMatched {
				t.Fatalf("tie on %s was not resolved: %#v", scene.ID, items)
			}
		}

		// Two local AKAs tie too; keep_separate creates the provider's studio.
		cee := fixture.entity(t, storage.CatalogEntityStudio, "Cee")
		fixture.aka(t, cee, "Shared")
		dee := fixture.entity(t, storage.CatalogEntityStudio, "Dee")
		fixture.aka(t, dee, "Shared")
		fixture.apply(t, fixture.scenes[2].ID, studioClaim(`{"id":"shared","name":"Shared"}`))
		items := fixture.reviews(t, fixture.scenes[2].ID)
		if len(items) != 1 || items[0].Kind != storage.MetadataMatchKindStudioTie ||
			!slices.Equal(localEntityIDs(items[0]), sortedLinkIDs(cee.ID, dee.ID)) {
			t.Fatalf("AKA tie items = %#v", items)
		}
		fixture.decide(t, items[0].ID, storage.MetadataMatchKeepSeparate, "")
		created := fixture.aliasOwner(t, "stashdb", "shared")
		if created == "" || created == cee.ID || created == dee.ID {
			t.Fatalf("keep_separate aliased %q", created)
		}
		if got := fixture.linked(t, fixture.scenes[2].ID, storage.CatalogEntityStudio); !slices.Equal(got, []string{created}) {
			t.Fatalf("keep_separate linked %v", got)
		}

		// An exact name wins over AKAs elsewhere: no tie.
		exact := fixture.entity(t, storage.CatalogEntityStudio, "Exact Label")
		other := fixture.entity(t, storage.CatalogEntityStudio, "Another")
		fixture.aka(t, other, "Exact Label")
		fixture.apply(t, fixture.scenes[3].ID, studioClaim(`{"id":"exact","name":"Exact Label"}`))
		if got := fixture.linked(t, fixture.scenes[3].ID, storage.CatalogEntityStudio); !slices.Equal(got, []string{exact.ID}) {
			t.Fatalf("exact name did not win over an AKA: %v", got)
		}
	})
}

// A studio a Stash import linked under stash-box:<endpoint host>:studio
// counts as linked for the provider on that endpoint.
func TestSceneStudioImportedStashBoxAliasCountsAsLinked(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "studio-imported-alias", 2, func(t *testing.T, fixture sceneLinkingFixture) {
		imported := fixture.entity(t, storage.CatalogEntityStudio, "Imported Name",
			storage.CreateCatalogEntityAliasParams{Namespace: "stash-box:stash.example:studio", ExternalID: "remote-studio"})
		fixture.entity(t, storage.CatalogEntityStudio, "Provider Name")
		fixture.apply(t, fixture.scenes[0].ID, studioClaim(`{"id":"remote-studio","name":"Provider Name"}`))
		if got := fixture.linked(t, fixture.scenes[0].ID, storage.CatalogEntityStudio); !slices.Equal(got, []string{imported.ID}) {
			t.Fatalf("the imported studio was not linked: %v", got)
		}
		if owner := fixture.aliasOwner(t, "stashdb", "remote-studio"); owner != imported.ID {
			t.Fatalf("the provider alias went to %q", owner)
		}
		// A scene that already has the imported studio is not a conflict.
		second := fixture.entity(t, storage.CatalogEntityStudio, "Second Import",
			storage.CreateCatalogEntityAliasParams{Namespace: "stash-box:stash.example:studio", ExternalID: "second-studio"})
		if err := fixture.database.SetSceneCatalogEntities(fixture.ctx, fixture.scenes[1].ID, storage.CatalogEntityStudio,
			[]string{second.ID}); err != nil {
			t.Fatal(err)
		}
		fixture.apply(t, fixture.scenes[1].ID, studioClaim(`{"id":"second-studio","name":"Renamed"}`))
		if items := fixture.reviews(t, fixture.scenes[1].ID); len(items) != 0 {
			t.Fatalf("an imported link raised %#v", items)
		}
		if owner := fixture.aliasOwner(t, "stashdb", "second-studio"); owner != second.ID {
			t.Fatalf("the linked studio was not aliased: %q", owner)
		}
	})
}

func TestSceneStudioImportedAliasOfAnotherEndpointDoesNotCount(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "studio-imported-other-host", 1, func(t *testing.T, fixture sceneLinkingFixture) {
		fixture.entity(t, storage.CatalogEntityStudio, "Imported Elsewhere",
			storage.CreateCatalogEntityAliasParams{Namespace: "stash-box:other.example:studio", ExternalID: "remote-studio"})
		fixture.apply(t, fixture.scenes[0].ID, studioClaim(`{"id":"remote-studio","name":"Provider Name"}`))
		owner := fixture.aliasOwner(t, "stashdb", "remote-studio")
		graph, err := fixture.database.GetCatalogEntityGraph(fixture.ctx, owner)
		if err != nil || graph.Entity.Name != "Provider Name" {
			t.Fatalf("another endpoint's import alias counted: %#v %v", graph.Entity, err)
		}
	})
}

// Performers match on local AKAs too, and a tie awaits Match Review.
func TestScenePerformerMatchesALocalAKA(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "performer-aka", 1, func(t *testing.T, fixture sceneLinkingFixture) {
		jane := fixture.entity(t, storage.CatalogEntityPerformer, "Jane Doe")
		fixture.aka(t, jane, "Janie", "J. Doe")
		// A single performer matches by name or AKA only on a scene it is already on.
		fixture.setLinks(t, fixture.scenes[0].ID, storage.CatalogEntityPerformer, jane.ID)
		fixture.apply(t, fixture.scenes[0].ID, performerClaim("remote-jane", "janie"))
		if got := fixture.linked(t, fixture.scenes[0].ID, storage.CatalogEntityPerformer); !slices.Equal(got, []string{jane.ID}) {
			t.Fatalf("performer AKA did not match: %v", got)
		}
		if owner := fixture.aliasOwner(t, "stashdb", "remote-jane"); owner != jane.ID {
			t.Fatalf("AKA match aliased %q", owner)
		}
		performers, err := fixture.database.ListCatalogEntities(fixture.ctx, fixture.library.ID, storage.CatalogEntityPerformer)
		if err != nil || len(performers) != 1 {
			t.Fatalf("AKA match created a performer: %#v %v", performers, err)
		}
	})
}

func TestScenePerformerAKAFromProviderClaimsMatches(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "performer-aka-claim", 1, func(t *testing.T, fixture sceneLinkingFixture) {
		profile, err := fixture.database.CreateMetadataProvider(fixture.ctx, storage.CreateMetadataProviderParams{
			LibraryID: fixture.library.ID, Key: "profiles", Name: "Profiles", Version: "1", AllowedFields: []string{"aliases"}})
		if err != nil {
			t.Fatal(err)
		}
		mia := fixture.entity(t, storage.CatalogEntityPerformer, "Mia Example")
		if _, err := fixture.database.AccumulateMetadataClaims(fixture.ctx, profile.ID, mia.ID, []storage.ProviderMetadataClaim{{
			Field: "aliases", ValueJSON: json.RawMessage(`["Mae & Co","Mimi"]`), EvidenceJSON: json.RawMessage(`{}`),
			Confidence: 1, Authority: 50, ObservedAt: time.Now().UTC()}}); err != nil {
			t.Fatal(err)
		}
		fixture.setLinks(t, fixture.scenes[0].ID, storage.CatalogEntityPerformer, mia.ID)
		fixture.apply(t, fixture.scenes[0].ID, performerClaim("remote-mia", "Mae & Co"))
		if got := fixture.linked(t, fixture.scenes[0].ID, storage.CatalogEntityPerformer); !slices.Equal(got, []string{mia.ID}) ||
			fixture.aliasOwner(t, "stashdb", "remote-mia") != mia.ID {
			t.Fatalf("a provider AKA claim did not match: %v", got)
		}
	})
}

func TestScenePerformerNameTieAwaitsMatchReview(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "performer-tie", 3, func(t *testing.T, fixture sceneLinkingFixture) {
		alex := fixture.entity(t, storage.CatalogEntityPerformer, "Alex")
		alexandra := fixture.entity(t, storage.CatalogEntityPerformer, "Alexandra")
		fixture.aka(t, alexandra, "Alex")
		// The exact name links, on a scene Alex is on; an AKA on another performer is no tie.
		fixture.setLinks(t, fixture.scenes[0].ID, storage.CatalogEntityPerformer, alex.ID)
		fixture.apply(t, fixture.scenes[0].ID, performerClaim("remote-alex", "Alex"))
		if got := fixture.linked(t, fixture.scenes[0].ID, storage.CatalogEntityPerformer); !slices.Equal(got, []string{alex.ID}) {
			t.Fatalf("exact performer name = %v", got)
		}
		// With no exact name, two AKAs tie.
		samantha := fixture.entity(t, storage.CatalogEntityPerformer, "Samantha")
		fixture.aka(t, samantha, "Sam")
		samuel := fixture.entity(t, storage.CatalogEntityPerformer, "Samuel")
		fixture.aka(t, samuel, "Sam")
		fixture.apply(t, fixture.scenes[1].ID, performerClaim("remote-sam", "Sam"))
		if got := fixture.linked(t, fixture.scenes[1].ID, storage.CatalogEntityPerformer); len(got) != 0 {
			t.Fatalf("a tie was linked: %v", got)
		}
		items := fixture.reviews(t, fixture.scenes[1].ID)
		if len(items) != 1 || items[0].Kind != storage.MetadataMatchKindPerformerTie || items[0].Status != storage.MetadataMatchPending ||
			items[0].ExternalID != "remote-sam" || items[0].DisplayName != "Sam" ||
			!slices.Equal(localEntityIDs(items[0]), sortedLinkIDs(samantha.ID, samuel.ID)) {
			t.Fatalf("performer tie items = %#v", items)
		}
		fixture.decide(t, items[0].ID, storage.MetadataMatchMatched, samuel.ID)
		if got := fixture.linked(t, fixture.scenes[1].ID, storage.CatalogEntityPerformer); !slices.Equal(got, []string{samuel.ID}) {
			t.Fatalf("chosen performer = %v", got)
		}
		if owner := fixture.aliasOwner(t, "stashdb", "remote-sam"); owner != samuel.ID {
			t.Fatalf("chosen performer alias = %q", owner)
		}
		// Later applies resolve through the alias.
		fixture.apply(t, fixture.scenes[2].ID, performerClaim("remote-sam", "Sam"))
		if got := fixture.linked(t, fixture.scenes[2].ID, storage.CatalogEntityPerformer); !slices.Equal(got, []string{samuel.ID}) {
			t.Fatalf("a resolved tie did not link later scenes: %v", got)
		}
		if items := fixture.reviews(t, fixture.scenes[2].ID); len(items) != 0 {
			t.Fatalf("a resolved tie was raised again: %#v", items)
		}
	})
}

func TestScenePerformerTieUnmatchedIsRemembered(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "performer-tie-unmatched", 1, func(t *testing.T, fixture sceneLinkingFixture) {
		for range 2 {
			fixture.entity(t, storage.CatalogEntityPerformer, "Twin")
		}
		fixture.apply(t, fixture.scenes[0].ID, performerClaim("remote-twin", "Twin"))
		items := fixture.reviews(t, fixture.scenes[0].ID)
		if len(items) != 1 {
			t.Fatalf("tie items = %#v", items)
		}
		fixture.decide(t, items[0].ID, storage.MetadataMatchUnmatched, "")
		fixture.apply(t, fixture.scenes[0].ID, performerClaim("remote-twin", "Twin"))
		items = fixture.reviews(t, fixture.scenes[0].ID)
		if len(items) != 1 || items[0].Status != storage.MetadataMatchUnmatched {
			t.Fatalf("an unmatched tie was raised again: %#v", items)
		}
		if got := fixture.linked(t, fixture.scenes[0].ID, storage.CatalogEntityPerformer); len(got) != 0 {
			t.Fatalf("an unmatched tie linked %v", got)
		}
	})
}

// Tags stay exact-name only: no AKA matching and no Match Review for a tie.
func TestSceneTagsStayExactNameOnly(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "tags-exact", 2, func(t *testing.T, fixture sceneLinkingFixture) {
		bondage := fixture.entity(t, storage.CatalogEntityTag, "Bondage")
		fixture.aka(t, bondage, "BDSM")
		tags := tagClaim("remote-bdsm", "BDSM")
		tags.ValueJSON = json.RawMessage(`[{"id":"remote-bdsm","name":"BDSM"},{"id":"remote-bondage","name":"BONDAGE"}]`)
		fixture.apply(t, fixture.scenes[0].ID, tags)
		linked := fixture.linked(t, fixture.scenes[0].ID, storage.CatalogEntityTag)
		bdsm := fixture.aliasOwner(t, "stashdb", "remote-bdsm")
		if bdsm == "" || bdsm == bondage.ID || !slices.Equal(sortedLinkIDs(linked...), sortedLinkIDs(bondage.ID, bdsm)) {
			t.Fatalf("tags = %v (bdsm=%q bondage=%q)", linked, bdsm, bondage.ID)
		}
		for range 2 {
			fixture.entity(t, storage.CatalogEntityTag, "Twin Tag")
		}
		fixture.apply(t, fixture.scenes[1].ID, tagClaim("remote-twin", "Twin Tag"))
		if got := fixture.linked(t, fixture.scenes[1].ID, storage.CatalogEntityTag); len(got) != 0 {
			t.Fatalf("a tag tie linked %v", got)
		}
		if items := fixture.reviews(t, fixture.scenes[1].ID); len(items) != 0 {
			t.Fatalf("a tag tie went to Match Review: %#v", items)
		}
	})
}

// Accepting a scene candidate queues the run that applies its claims,
// whether or not the provider pulls galleries.
func TestAcceptingASceneCandidateQueuesItsApplyRun(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "scene-candidate-apply", 2, func(t *testing.T, fixture sceneLinkingFixture) {
		provider, err := fixture.database.UpdateMetadataProviderPolicy(fixture.ctx, fixture.provider.ID,
			storage.UpdateMetadataProviderPolicyParams{OutboundEnabled: true, RefreshIntervalHours: 168,
				ContentProfile: fixture.provider.ContentProfile}, "operator")
		if err != nil || provider.AutoGalleryPull {
			t.Fatalf("provider = %#v %v", provider, err)
		}
		candidates, err := fixture.database.UpsertMetadataMatchCandidates(fixture.ctx, provider.ID, fixture.scenes[0].ID, "scene",
			[]storage.MetadataMatchCandidateInput{{ExternalID: "remote-scene", DisplayName: "Remote scene",
				EvidenceJSON: json.RawMessage(`{}`)}}, time.Now().UTC())
		if err != nil || len(candidates) != 1 {
			t.Fatalf("candidates = %#v %v", candidates, err)
		}
		before, err := fixture.database.ListDueMetadataProviderRefreshTargets(fixture.ctx, time.Now().UTC().Add(time.Minute), 10)
		if err != nil || len(before) != 0 {
			t.Fatalf("targets before accepting = %#v %v", before, err)
		}
		fixture.decide(t, candidates[0].ID, storage.MetadataMatchMatched, "")
		due, err := fixture.database.ListDueMetadataProviderRefreshTargets(fixture.ctx, time.Now().UTC().Add(time.Minute), 10)
		if err != nil || len(due) != 1 || due[0].EntityID != fixture.scenes[0].ID || due[0].ProviderID != provider.ID ||
			due[0].EntityKind != "scene" {
			t.Fatalf("accepting did not queue the apply run: %#v %v", due, err)
		}
	})
}
