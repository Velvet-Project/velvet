package storage_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// Scene-data linking, review fixes. Same fixture as
// scene_data_linking_test.go.

// akaClaim records AKAs as a profile provider's aliases claim, stored as the
// raw JSON given.
func (fixture sceneLinkingFixture) akaClaim(t *testing.T, provider storage.MetadataProvider, entity storage.CatalogEntity,
	raw string, observed time.Time) {
	t.Helper()
	if _, err := fixture.database.AccumulateMetadataClaims(fixture.ctx, provider.ID, entity.ID, []storage.ProviderMetadataClaim{{
		Field: "aliases", ValueJSON: json.RawMessage(raw), EvidenceJSON: json.RawMessage(`{}`),
		Confidence: 1, Authority: 50, ObservedAt: observed}}); err != nil {
		t.Fatal(err)
	}
}

func (fixture sceneLinkingFixture) profileProvider(t *testing.T, params storage.CreateMetadataProviderParams) storage.MetadataProvider {
	t.Helper()
	params.LibraryID, params.Name, params.Version = fixture.library.ID, params.Key, "1"
	if len(params.AllowedFields) == 0 {
		params.AllowedFields = []string{"aliases"}
	}
	provider, err := fixture.database.CreateMetadataProvider(fixture.ctx, params)
	if err != nil {
		t.Fatal(err)
	}
	return provider
}

// An AKA collision is a tie however its JSON is escaped or its letters cased,
// never a single match that links by itself (fix 1).
func TestScenePerformerAKACollisionsTieAcrossEscapesAndUnicodeCase(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "aka-collisions", 2, func(t *testing.T, fixture sceneLinkingFixture) {
		profiles := fixture.profileProvider(t, storage.CreateMetadataProviderParams{Key: "profiles"})
		now := time.Now().UTC()
		plain := fixture.entity(t, storage.CatalogEntityPerformer, "Samantha")
		fixture.akaClaim(t, profiles, plain, `["Sam"]`, now)
		escaped := fixture.entity(t, storage.CatalogEntityPerformer, "Samuel")
		// The JSON escapes the S: ["Sam"].
		fixture.akaClaim(t, profiles, escaped, `["\`+`u0053am"]`, now)
		fixture.apply(t, fixture.scenes[0].ID, performerClaim("remote-sam", "sam"))
		items := fixture.reviews(t, fixture.scenes[0].ID)
		if got := fixture.linked(t, fixture.scenes[0].ID, storage.CatalogEntityPerformer); len(got) != 0 || len(items) != 1 ||
			!slices.Equal(localEntityIDs(items[0]), sortedLinkIDs(plain.ID, escaped.ID)) {
			t.Fatalf("escaped AKA collision: linked %v, items %#v", got, items)
		}

		upper := fixture.entity(t, storage.CatalogEntityPerformer, "Élodie One")
		fixture.akaClaim(t, profiles, upper, `["ÉLODIE"]`, now)
		lower := fixture.entity(t, storage.CatalogEntityPerformer, "Élodie Two")
		fixture.aka(t, lower, "élodie")
		fixture.apply(t, fixture.scenes[1].ID, performerClaim("remote-elodie", "Élodie"))
		items = fixture.reviews(t, fixture.scenes[1].ID)
		if got := fixture.linked(t, fixture.scenes[1].ID, storage.CatalogEntityPerformer); len(got) != 0 || len(items) != 1 ||
			!slices.Equal(localEntityIDs(items[0]), sortedLinkIDs(upper.ID, lower.ID)) {
			t.Fatalf("Unicode-case AKA collision: linked %v, items %#v", got, items)
		}
	})
}

// An expired TMDB aliases claim is not a local AKA, as it does not resolve
// (fix 10).
func TestScenePerformerAKAIgnoresExpiredClaims(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "aka-expired", 1, func(t *testing.T, fixture sceneLinkingFixture) {
		accepted := time.Now().UTC()
		tmdb := fixture.profileProvider(t, storage.CreateMetadataProviderParams{Key: "tmdb",
			Adapter: storage.MetadataProviderAdapterTMDB, ContentProfile: storage.MetadataContentProfileGeneral,
			Endpoint: "https://api.themoviedb.org/3", TermsAcceptedAt: &accepted,
			AllowedFields: []string{"external_alias", "aliases"}})
		profiles := fixture.profileProvider(t, storage.CreateMetadataProviderParams{Key: "profiles"})
		expired := fixture.entity(t, storage.CatalogEntityPerformer, "Expired Kim")
		fixture.akaClaim(t, tmdb, expired, `["Kim"]`, time.Now().UTC().AddDate(0, -8, 0))
		current := fixture.entity(t, storage.CatalogEntityPerformer, "Current Kim")
		fixture.akaClaim(t, tmdb, current, `["Kim"]`, time.Now().UTC().AddDate(0, -1, 0))
		other := fixture.entity(t, storage.CatalogEntityPerformer, "Profile Kim")
		fixture.akaClaim(t, profiles, other, `["Kimberly"]`, time.Now().UTC())
		// A single performer matches by name or AKA only on a scene it is already on.
		fixture.setLinks(t, fixture.scenes[0].ID, storage.CatalogEntityPerformer, current.ID)
		fixture.apply(t, fixture.scenes[0].ID, performerClaim("remote-kim", "Kim"))
		if got := fixture.linked(t, fixture.scenes[0].ID, storage.CatalogEntityPerformer); !slices.Equal(got, []string{current.ID}) ||
			fixture.aliasOwner(t, "stashdb", "remote-kim") != current.ID {
			t.Fatalf("expired AKA counted: linked %v, items %#v", got, fixture.reviews(t, fixture.scenes[0].ID))
		}
	})
}

// Every same-name studio is checked, not the first 20: two eligible studios
// past the website exclusions are still a tie (fix 8).
func TestSceneStudioNameMatchChecksEveryCandidate(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "name-limit", 1, func(t *testing.T, fixture sceneLinkingFixture) {
		for index := range 19 {
			// Each is already linked to another StashDB studio, so the URL
			// studio's name fallback rules it out.
			fixture.entity(t, storage.CatalogEntityStudio, "Big Label",
				storage.CreateCatalogEntityAliasParams{Namespace: "stashdb", ExternalID: "other-" + strings.Repeat("o", index+1)})
		}
		first := fixture.entity(t, storage.CatalogEntityStudio, "Big Label")
		last := fixture.entity(t, storage.CatalogEntityStudio, "Big Label")
		fixture.apply(t, fixture.scenes[0].ID, studioClaim(`{"id":"big","name":"Big Label","urls":[{"url":"https://biglabel.example.com"}]}`))
		items := fixture.reviews(t, fixture.scenes[0].ID)
		if got := fixture.linked(t, fixture.scenes[0].ID, storage.CatalogEntityStudio); len(got) != 0 || len(items) != 1 ||
			items[0].Kind != storage.MetadataMatchKindStudioTie ||
			!slices.Equal(localEntityIDs(items[0]), sortedLinkIDs(first.ID, last.ID)) {
			t.Fatalf("a truncated name match linked %v; items %#v", got, items)
		}
	})
}

// A tie is a tie even when the scene's studio is one of the tied studios: the
// provider alias waits for the operator (fix 2).
func TestSceneStudioTieIncludingTheScenesStudioAwaitsReview(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "tie-includes-current", 1, func(t *testing.T, fixture sceneLinkingFixture) {
		scene := fixture.scenes[0].ID
		current := fixture.entity(t, storage.CatalogEntityStudio, "Twin Label")
		other := fixture.entity(t, storage.CatalogEntityStudio, "twin label")
		if err := fixture.database.SetSceneCatalogEntities(fixture.ctx, scene, storage.CatalogEntityStudio, []string{current.ID}); err != nil {
			t.Fatal(err)
		}
		fixture.apply(t, scene, studioClaim(`{"id":"twin","name":"Twin Label"}`))
		if owner := fixture.aliasOwner(t, "stashdb", "twin"); owner != "" {
			t.Fatalf("a tie published the provider alias on %q", owner)
		}
		items := fixture.reviews(t, scene)
		if len(items) != 1 || items[0].Kind != storage.MetadataMatchKindStudioTie ||
			!slices.Equal(localEntityIDs(items[0]), sortedLinkIDs(current.ID, other.ID)) {
			t.Fatalf("tie items = %#v", items)
		}
		fixture.decide(t, items[0].ID, storage.MetadataMatchMatched, current.ID)
		if owner := fixture.aliasOwner(t, "stashdb", "twin"); owner != current.ID {
			t.Fatalf("choosing the scene's studio aliased %q", owner)
		}
		if got := fixture.linked(t, scene, storage.CatalogEntityStudio); !slices.Equal(got, []string{current.ID}) {
			t.Fatalf("scene studio = %v", got)
		}
	})
}

// When a provider studio's review changes kind, the obsolete pending item is
// retired; a decided item stays (fix 7).
func TestSceneStudioReviewKindChangeRetiresThePendingItem(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "kind-transition", 1, func(t *testing.T, fixture sceneLinkingFixture) {
		scene := fixture.scenes[0].ID
		for range 2 {
			fixture.entity(t, storage.CatalogEntityStudio, "Pair Label")
		}
		claim := studioClaim(`{"id":"pair","name":"Pair Label"}`)
		fixture.apply(t, scene, claim)
		if items := fixture.reviews(t, scene); len(items) != 1 || items[0].Kind != storage.MetadataMatchKindStudioTie {
			t.Fatalf("tie items = %#v", items)
		}
		unrelated := fixture.entity(t, storage.CatalogEntityStudio, "Unrelated")
		if err := fixture.database.SetSceneCatalogEntities(fixture.ctx, scene, storage.CatalogEntityStudio, []string{unrelated.ID}); err != nil {
			t.Fatal(err)
		}
		fixture.apply(t, scene, claim)
		items := fixture.reviews(t, scene)
		if len(items) != 1 || items[0].Kind != storage.MetadataMatchKindStudioConflict || items[0].Status != storage.MetadataMatchPending {
			t.Fatalf("after the scene gained a studio: %#v", items)
		}
		// A decided conflict survives the change back to a tie.
		fixture.decide(t, items[0].ID, storage.MetadataMatchKeep, "")
		if err := fixture.database.SetSceneCatalogEntities(fixture.ctx, scene, storage.CatalogEntityStudio, nil); err != nil {
			t.Fatal(err)
		}
		kept, err := fixture.database.ListMetadataMatchCandidates(fixture.ctx, fixture.provider.ID, scene,
			storage.MetadataMatchKeepSeparate, 100)
		if err != nil || len(kept) != 1 {
			t.Fatalf("kept conflict = %#v %v", kept, err)
		}
	})
}

// An operator's "Don't link" holds on that scene after the tie collapses to
// one entity, and after another scene links the identity (fix 4).
func TestScenePerformerTieRejectionHoldsAfterTheTieResolves(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "tie-rejection-holds", 2, func(t *testing.T, fixture sceneLinkingFixture) {
		rejecting, other := fixture.scenes[0].ID, fixture.scenes[1].ID
		first := fixture.entity(t, storage.CatalogEntityPerformer, "Twin Star")
		second := fixture.entity(t, storage.CatalogEntityPerformer, "Twin Star")
		claim := performerClaim("remote-twin-star", "Twin Star")
		fixture.apply(t, rejecting, claim)
		items := fixture.reviews(t, rejecting)
		if len(items) != 1 {
			t.Fatalf("tie items = %#v", items)
		}
		fixture.decide(t, items[0].ID, storage.MetadataMatchUnmatched, "")
		// The tie collapses: one twin is merged into the other.
		if _, err := fixture.database.MergeCatalogEntities(fixture.ctx, first.ID, second.ID, "duplicate"); err != nil {
			t.Fatal(err)
		}
		fixture.apply(t, rejecting, claim)
		if got := fixture.linked(t, rejecting, storage.CatalogEntityPerformer); len(got) != 0 {
			t.Fatalf("a rejected identity linked after the tie collapsed: %v", got)
		}
		// Another scene, which the surviving twin is on, links the identity; the rejecting scene
		// still doesn't.
		fixture.setLinks(t, other, storage.CatalogEntityPerformer, first.ID)
		fixture.apply(t, other, claim)
		if got := fixture.linked(t, other, storage.CatalogEntityPerformer); !slices.Equal(got, []string{first.ID}) {
			t.Fatalf("other scene = %v", got)
		}
		fixture.apply(t, rejecting, claim)
		if got := fixture.linked(t, rejecting, storage.CatalogEntityPerformer); len(got) != 0 {
			t.Fatalf("a rejected identity linked through another scene's alias: %v", got)
		}
	})
}

// A kept studio conflict holds after the scene's studio is cleared (fix 5).
func TestSceneStudioKeepHoldsWhenTheSceneLosesItsStudio(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "keep-holds", 1, func(t *testing.T, fixture sceneLinkingFixture) {
		scene := fixture.scenes[0].ID
		manual := fixture.entity(t, storage.CatalogEntityStudio, "Operator Studio")
		if err := fixture.database.SetSceneCatalogEntities(fixture.ctx, scene, storage.CatalogEntityStudio, []string{manual.ID}); err != nil {
			t.Fatal(err)
		}
		claim := studioClaim(`{"id":"remote-studio","name":"Provider Studio"}`)
		fixture.apply(t, scene, claim)
		items := fixture.reviews(t, scene)
		if len(items) != 1 {
			t.Fatalf("conflict items = %#v", items)
		}
		fixture.decide(t, items[0].ID, storage.MetadataMatchKeep, "")
		if err := fixture.database.SetSceneCatalogEntities(fixture.ctx, scene, storage.CatalogEntityStudio, nil); err != nil {
			t.Fatal(err)
		}
		fixture.apply(t, scene, claim)
		if got := fixture.linked(t, scene, storage.CatalogEntityStudio); len(got) != 0 {
			t.Fatalf("a kept conflict linked the provider studio once the scene had none: %v", got)
		}
	})
}

// A conflict shows the scene's studio as it is now, and a replace made against
// a studio the scene no longer has is refused and the item refreshed (fix 3).
func TestSceneStudioConflictReplaceRefusesAStaleItem(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "stale-replace", 1, func(t *testing.T, fixture sceneLinkingFixture) {
		scene := fixture.scenes[0].ID
		before := fixture.entity(t, storage.CatalogEntityStudio, "Before Studio")
		after := fixture.entity(t, storage.CatalogEntityStudio, "After Studio")
		if err := fixture.database.SetSceneCatalogEntities(fixture.ctx, scene, storage.CatalogEntityStudio, []string{before.ID}); err != nil {
			t.Fatal(err)
		}
		fixture.apply(t, scene, studioClaim(`{"id":"remote-studio","name":"Provider Studio"}`))
		if err := fixture.database.SetSceneCatalogEntities(fixture.ctx, scene, storage.CatalogEntityStudio, []string{after.ID}); err != nil {
			t.Fatal(err)
		}
		items := fixture.reviews(t, scene)
		if len(items) != 1 || !slices.Equal(localEntityIDs(items[0]), []string{after.ID}) {
			t.Fatalf("conflict does not show the current studio: %#v", items)
		}
		_, err := fixture.database.DecideMetadataMatchCandidate(fixture.ctx, storage.MetadataMatchDecisionParams{
			ProviderID: fixture.provider.ID, CandidateID: items[0].ID, Decision: storage.MetadataMatchReplace, Actor: "operator"})
		if !errors.Is(err, storage.ErrMetadataMatchStale) {
			t.Fatalf("a stale replace was not refused: %v", err)
		}
		if got := fixture.linked(t, scene, storage.CatalogEntityStudio); !slices.Equal(got, []string{after.ID}) {
			t.Fatalf("a stale replace changed the studio: %v", got)
		}
		// The refreshed item replaces what the operator now sees.
		fixture.decide(t, items[0].ID, storage.MetadataMatchReplace, "")
		owner := fixture.aliasOwner(t, "stashdb", "remote-studio")
		if got := fixture.linked(t, scene, storage.CatalogEntityStudio); owner == "" || !slices.Equal(got, []string{owner}) {
			t.Fatalf("replace after refresh = %v (owner %q)", got, owner)
		}
	})
}

// Resolving a tie settles another scene's pending tie only when that tie
// offered the chosen entity and linking it is valid there (fix 6).
func TestSceneTieResolutionSettlesOnlyCompatibleTies(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "tie-fanout", 3, func(t *testing.T, fixture sceneLinkingFixture) {
		first := fixture.entity(t, storage.CatalogEntityPerformer, "Echo")
		second := fixture.entity(t, storage.CatalogEntityPerformer, "Echo")
		claim := performerClaim("remote-echo", "Echo")
		fixture.apply(t, fixture.scenes[0].ID, claim) // tie: first, second
		third := fixture.entity(t, storage.CatalogEntityPerformer, "Echo")
		fixture.apply(t, fixture.scenes[1].ID, claim) // tie: first, second, third
		items := fixture.reviews(t, fixture.scenes[1].ID)
		if len(items) != 1 || len(items[0].LocalEntities) != 3 {
			t.Fatalf("second tie = %#v", items)
		}
		fixture.decide(t, items[0].ID, storage.MetadataMatchMatched, third.ID)
		if got := fixture.linked(t, fixture.scenes[0].ID, storage.CatalogEntityPerformer); len(got) != 0 {
			t.Fatalf("a tie that never offered the chosen performer was settled: %v", got)
		}
		if pending := fixture.reviews(t, fixture.scenes[0].ID); len(pending) != 1 || pending[0].Status != storage.MetadataMatchPending {
			t.Fatalf("the incompatible tie was closed: %#v", pending)
		}
		_ = first
		_ = second

		// Studios: a scene that has since gained another studio is not linked
		// and stays pending.
		for range 2 {
			fixture.entity(t, storage.CatalogEntityStudio, "Echo Studio")
		}
		studioTie := studioClaim(`{"id":"echo-studio","name":"Echo Studio"}`)
		fixture.apply(t, fixture.scenes[1].ID, studioTie)
		fixture.apply(t, fixture.scenes[2].ID, studioTie)
		other := fixture.entity(t, storage.CatalogEntityStudio, "Other Studio")
		if err := fixture.database.SetSceneCatalogEntities(fixture.ctx, fixture.scenes[2].ID, storage.CatalogEntityStudio,
			[]string{other.ID}); err != nil {
			t.Fatal(err)
		}
		var studioItem storage.MetadataMatchCandidate
		for _, item := range fixture.reviews(t, fixture.scenes[1].ID) {
			if item.Kind == storage.MetadataMatchKindStudioTie {
				studioItem = item
			}
		}
		fixture.decide(t, studioItem.ID, storage.MetadataMatchMatched, studioItem.LocalEntities[0].ID)
		if got := fixture.linked(t, fixture.scenes[2].ID, storage.CatalogEntityStudio); !slices.Equal(got, []string{other.ID}) {
			t.Fatalf("a scene with another studio was linked: %v", got)
		}
		// The scene's own studio tie is still there and still pending, not
		// merely absent.
		var kept []storage.MetadataMatchCandidate
		for _, item := range fixture.reviews(t, fixture.scenes[2].ID) {
			if item.Kind == storage.MetadataMatchKindStudioTie && item.ExternalID == "echo-studio" {
				kept = append(kept, item)
			}
		}
		if len(kept) != 1 || kept[0].Status != storage.MetadataMatchPending {
			t.Fatalf("the invalid studio tie was not left pending: %#v", kept)
		}
	})
}

// Combining scenes moves the source's linking items to the canonical scene,
// pending and decided, and a decided item wins over a pending duplicate
// (fix 12).
func TestCombinedScenesKeepTheirLinkingItems(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "combined-linking", 2, func(t *testing.T, fixture sceneLinkingFixture) {
		canonical, source := fixture.scenes[0].ID, fixture.scenes[1].ID
		for index, scene := range []string{canonical, source} {
			studio := fixture.entity(t, storage.CatalogEntityStudio, "Manual "+strings.Repeat("I", index+1))
			if err := fixture.database.SetSceneCatalogEntities(fixture.ctx, scene, storage.CatalogEntityStudio, []string{studio.ID}); err != nil {
				t.Fatal(err)
			}
		}
		for range 2 {
			fixture.entity(t, storage.CatalogEntityPerformer, "Combined Twin")
		}
		conflict := studioClaim(`{"id":"remote-studio","name":"Provider Studio"}`)
		fixture.apply(t, canonical, conflict)
		fixture.apply(t, source, conflict, performerClaim("remote-twin", "Combined Twin"))
		var sourceTie string
		for _, item := range fixture.reviews(t, source) {
			if item.Kind == storage.MetadataMatchKindStudioConflict {
				fixture.decide(t, item.ID, storage.MetadataMatchKeep, "")
			} else {
				sourceTie = item.ID
			}
		}
		const sceneID = "e0000000-0000-4000-8000-0000000000b3"
		for _, scene := range []string{canonical, source} {
			candidates, err := fixture.database.UpsertMetadataMatchCandidates(fixture.ctx, fixture.provider.ID, scene, "scene",
				[]storage.MetadataMatchCandidateInput{{ExternalID: sceneID, DisplayName: "Same scene",
					EvidenceJSON: json.RawMessage(`{}`)}}, time.Now().UTC())
			if err != nil || len(candidates) != 1 {
				t.Fatalf("scene candidate = %#v %v", candidates, err)
			}
			fixture.decide(t, candidates[0].ID, storage.MetadataMatchMatched, "")
		}
		linking := func(scene string) []storage.MetadataMatchCandidate {
			items, err := fixture.database.ListMetadataMatchCandidatesOfKind(fixture.ctx, fixture.provider.ID, scene, "",
				storage.MetadataMatchKindLinking, 100)
			if err != nil {
				t.Fatal(err)
			}
			return items
		}
		if left := linking(source); len(left) != 0 {
			t.Fatalf("the source scene kept linking items: %#v", left)
		}
		byKind := map[string]storage.MetadataMatchCandidate{}
		for _, item := range linking(canonical) {
			byKind[item.Kind] = item
		}
		if len(byKind) != 2 || byKind[storage.MetadataMatchKindStudioConflict].Status != storage.MetadataMatchKeepSeparate ||
			byKind[storage.MetadataMatchKindPerformerTie].ID != sourceTie {
			t.Fatalf("canonical linking items = %#v", byKind)
		}
		// The moved tie is decided on the canonical scene.
		tie := byKind[storage.MetadataMatchKindPerformerTie]
		decided := fixture.decide(t, tie.ID, storage.MetadataMatchMatched, tie.LocalEntities[0].ID)
		if decided.EntityID != canonical ||
			!slices.Equal(fixture.linked(t, canonical, storage.CatalogEntityPerformer), []string{tie.LocalEntities[0].ID}) {
			t.Fatalf("moved tie decision = %#v", decided)
		}
	})
}

// Accepting a scene on an on-interest provider queues one interest refresh;
// once scheduled it becomes recurring, which that provider skips.
func TestAcceptingASceneOnAnOnInterestProviderQueuesOneInterestRun(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "on-interest-accept", 1, func(t *testing.T, fixture sceneLinkingFixture) {
		provider := fixture.profileProvider(t, storage.CreateMetadataProviderParams{Key: "interest-box",
			Adapter: storage.MetadataProviderAdapterStashBox, ContentProfile: storage.MetadataContentProfileAdult,
			Endpoint: "https://interest.example/graphql", AllowedFields: []string{"external_alias"},
			RefreshPolicy: storage.MetadataRefreshPolicyOnInterest})
		if _, err := fixture.database.UpdateMetadataProviderPolicy(fixture.ctx, provider.ID, storage.UpdateMetadataProviderPolicyParams{
			OutboundEnabled: true, RefreshIntervalHours: 24, ContentProfile: provider.ContentProfile}, "operator"); err != nil {
			t.Fatal(err)
		}
		candidates, err := fixture.database.UpsertMetadataMatchCandidates(fixture.ctx, provider.ID, fixture.scenes[0].ID, "scene",
			[]storage.MetadataMatchCandidateInput{{ExternalID: "remote-scene", DisplayName: "Remote", EvidenceJSON: json.RawMessage(`{}`)}},
			time.Now().UTC())
		if err != nil || len(candidates) != 1 {
			t.Fatalf("candidates = %#v %v", candidates, err)
		}
		if _, err := fixture.database.ReviewMetadataMatchCandidate(fixture.ctx, provider.ID, candidates[0].ID,
			storage.MetadataMatchMatched, "operator"); err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC()
		due, err := fixture.database.ListDueMetadataProviderRefreshTargets(fixture.ctx, now.Add(time.Minute), 10)
		if err != nil || len(due) != 1 || due[0].Purpose != "interest" || due[0].EntityID != fixture.scenes[0].ID {
			t.Fatalf("accepting did not queue one interest run: %#v %v", due, err)
		}
		if err := fixture.database.MarkMetadataProviderRefreshScheduled(fixture.ctx, due[0], now); err != nil {
			t.Fatal(err)
		}
		for _, at := range []time.Time{now.Add(time.Minute), now.Add(48 * time.Hour)} {
			if again, err := fixture.database.ListDueMetadataProviderRefreshTargets(fixture.ctx, at, 10); err != nil || len(again) != 0 {
				t.Fatalf("the on-interest provider ran the scene again at %s: %#v %v", at, again, err)
			}
		}
	})
}

// Unmatching a combined scene's candidate removes the refresh queued for the
// canonical scene, where accepting put it (fix 15).
func TestUnmatchingACombinedSceneRemovesTheCanonicalRefresh(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "unmatch-canonical", 2, func(t *testing.T, fixture sceneLinkingFixture) {
		if _, err := fixture.database.UpdateMetadataProviderPolicy(fixture.ctx, fixture.provider.ID, storage.UpdateMetadataProviderPolicyParams{
			OutboundEnabled: true, RefreshIntervalHours: 24, ContentProfile: fixture.provider.ContentProfile}, "operator"); err != nil {
			t.Fatal(err)
		}
		var sourceCandidate string
		for _, scene := range fixture.scenes {
			candidates, err := fixture.database.UpsertMetadataMatchCandidates(fixture.ctx, fixture.provider.ID, scene.ID, "scene",
				[]storage.MetadataMatchCandidateInput{{ExternalID: "same-remote", DisplayName: "Same", EvidenceJSON: json.RawMessage(`{}`)}},
				time.Now().UTC())
			if err != nil || len(candidates) != 1 {
				t.Fatalf("candidates = %#v %v", candidates, err)
			}
			fixture.decide(t, candidates[0].ID, storage.MetadataMatchMatched, "")
			sourceCandidate = candidates[0].ID
		}
		due, err := fixture.database.ListDueMetadataProviderRefreshTargets(fixture.ctx, time.Now().UTC().Add(time.Minute), 10)
		if err != nil || len(due) != 1 || due[0].EntityID != fixture.scenes[0].ID {
			t.Fatalf("canonical refresh = %#v %v", due, err)
		}
		fixture.decide(t, sourceCandidate, storage.MetadataMatchUnmatched, "")
		due, err = fixture.database.ListDueMetadataProviderRefreshTargets(fixture.ctx, time.Now().UTC().Add(time.Minute), 10)
		if err != nil || len(due) != 0 {
			t.Fatalf("unmatching left the canonical refresh: %#v %v", due, err)
		}
	})
}

// A tie's local entities carry their scene counts, so same-name choices can be
// told apart (fix 14).
func TestSceneTieLocalEntitiesCarrySceneCounts(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "tie-scene-counts", 3, func(t *testing.T, fixture sceneLinkingFixture) {
		busy := fixture.entity(t, storage.CatalogEntityPerformer, "Same Name")
		idle := fixture.entity(t, storage.CatalogEntityPerformer, "Same Name")
		for _, scene := range fixture.scenes[1:] {
			if err := fixture.database.SetSceneCatalogEntities(fixture.ctx, scene.ID, storage.CatalogEntityPerformer, []string{busy.ID}); err != nil {
				t.Fatal(err)
			}
		}
		fixture.apply(t, fixture.scenes[0].ID, performerClaim("remote-same", "Same Name"))
		items := fixture.reviews(t, fixture.scenes[0].ID)
		if len(items) != 1 {
			t.Fatalf("tie = %#v", items)
		}
		counts := map[string]int64{}
		for _, entity := range items[0].LocalEntities {
			counts[entity.ID] = entity.SceneCount
		}
		if counts[busy.ID] != 2 || counts[idle.ID] != 0 || len(counts) != 2 {
			t.Fatalf("scene counts = %v", counts)
		}
	})
}

// The website match compares names and AKAs on the shared match key too: AJ
// and A.J. are different names, even at the same website.
func TestSceneStudioWebsiteMatchUsesTheSharedNameKey(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "website-name-key", 2, func(t *testing.T, fixture sceneLinkingFixture) {
		profiles := fixture.profileProvider(t, storage.CreateMetadataProviderParams{Key: "profiles",
			AllowedFields: []string{"urls"}})
		dotted := fixture.entity(t, storage.CatalogEntityStudio, "A.J.")
		if _, err := fixture.database.AccumulateMetadataClaims(fixture.ctx, profiles.ID, dotted.ID, []storage.ProviderMetadataClaim{{
			Field: "urls", ValueJSON: json.RawMessage(`[{"url":"https://aj.example"}]`), EvidenceJSON: json.RawMessage(`{}`),
			Confidence: 1, Authority: 50, ObservedAt: time.Now().UTC()}}); err != nil {
			t.Fatal(err)
		}
		fixture.apply(t, fixture.scenes[0].ID, studioClaim(`{"id":"remote-aj","name":"AJ","urls":[{"url":"https://aj.example"}]}`))
		if owner := fixture.aliasOwner(t, "stashdb", "remote-aj"); owner == dotted.ID {
			t.Fatal("the website match joined AJ to A.J.")
		}
		// The same website and a name equal on the key still join.
		fixture.apply(t, fixture.scenes[1].ID, studioClaim(`{"id":"remote-aj-2","name":"a.j","urls":[{"url":"https://aj.example/"}]}`))
		if owner := fixture.aliasOwner(t, "stashdb", "remote-aj-2"); owner != dotted.ID {
			t.Fatalf("A.J. at its own website went to %q", owner)
		}
	})
}

// Deciding a studio tie on a scene whose studio is one of the tied studios
// makes the choice the scene's studio, as a conflict's replace would; a scene
// that has since gained another studio is refused as stale, with nothing
// published or closed.
func TestSceneStudioTieDecisionAppliesToTheDecidingScene(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "tie-deciding-scene", 3, func(t *testing.T, fixture sceneLinkingFixture) {
		current := fixture.entity(t, storage.CatalogEntityStudio, "Twin Label")
		other := fixture.entity(t, storage.CatalogEntityStudio, "twin label")
		tieOn := func(scene, externalID string, studio string) storage.MetadataMatchCandidate {
			t.Helper()
			if err := fixture.database.SetSceneCatalogEntities(fixture.ctx, scene, storage.CatalogEntityStudio, []string{studio}); err != nil {
				t.Fatal(err)
			}
			fixture.apply(t, scene, studioClaim(`{"id":"`+externalID+`","name":"Twin Label"}`))
			items := fixture.reviews(t, scene)
			if len(items) != 1 || items[0].Kind != storage.MetadataMatchKindStudioTie {
				t.Fatalf("tie on %s = %#v", scene, items)
			}
			return items[0]
		}

		// Choosing the other tied studio replaces the scene's studio.
		chosen := tieOn(fixture.scenes[0].ID, "twin-a", current.ID)
		fixture.decide(t, chosen.ID, storage.MetadataMatchMatched, other.ID)
		if got := fixture.linked(t, fixture.scenes[0].ID, storage.CatalogEntityStudio); !slices.Equal(got, []string{other.ID}) {
			t.Fatalf("choosing the other studio left the scene with %v", got)
		}
		if owner := fixture.aliasOwner(t, "stashdb", "twin-a"); owner != other.ID {
			t.Fatalf("alias went to %q", owner)
		}

		// "Create new studio" replaces it with the provider's own studio.
		created := tieOn(fixture.scenes[1].ID, "twin-b", current.ID)
		fixture.decide(t, created.ID, storage.MetadataMatchKeepSeparate, "")
		owner := fixture.aliasOwner(t, "stashdb", "twin-b")
		if owner == "" || owner == current.ID || owner == other.ID {
			t.Fatalf("keep_separate aliased %q", owner)
		}
		if got := fixture.linked(t, fixture.scenes[1].ID, storage.CatalogEntityStudio); !slices.Equal(got, []string{owner}) {
			t.Fatalf("creating a new studio left the scene with %v", got)
		}

		// A studio outside the tie, set since: stale, nothing published.
		stale := tieOn(fixture.scenes[2].ID, "twin-c", current.ID)
		outside := fixture.entity(t, storage.CatalogEntityStudio, "Outside Studio")
		if err := fixture.database.SetSceneCatalogEntities(fixture.ctx, fixture.scenes[2].ID, storage.CatalogEntityStudio,
			[]string{outside.ID}); err != nil {
			t.Fatal(err)
		}
		for _, decision := range []storage.MetadataMatchDecisionParams{
			{Decision: storage.MetadataMatchMatched, EntityID: other.ID}, {Decision: storage.MetadataMatchKeepSeparate},
		} {
			decision.ProviderID, decision.CandidateID, decision.Actor = fixture.provider.ID, stale.ID, "operator"
			if _, err := fixture.database.DecideMetadataMatchCandidate(fixture.ctx, decision); !errors.Is(err, storage.ErrMetadataMatchStale) {
				t.Fatalf("%s on a scene with an outside studio: %v", decision.Decision, err)
			}
		}
		if owner := fixture.aliasOwner(t, "stashdb", "twin-c"); owner != "" {
			t.Fatalf("a stale tie decision published the alias on %q", owner)
		}
		if items := fixture.reviews(t, fixture.scenes[2].ID); len(items) != 1 || items[0].Status != storage.MetadataMatchPending {
			t.Fatalf("a stale tie decision closed the item: %#v", items)
		}
		if got := fixture.linked(t, fixture.scenes[2].ID, storage.CatalogEntityStudio); !slices.Equal(got, []string{outside.ID}) {
			t.Fatalf("a stale tie decision changed the studio: %v", got)
		}
	})
}

// keep_separate never reuses an alias owner of another kind: a performer that
// took the provider's id after the studio tie was recorded is not linked as
// the studio.
func TestSceneStudioTieKeepSeparateRefusesAnOwnerOfAnotherKind(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "keep-separate-kind", 1, func(t *testing.T, fixture sceneLinkingFixture) {
		scene := fixture.scenes[0].ID
		for range 2 {
			fixture.entity(t, storage.CatalogEntityStudio, "Kind Label")
		}
		fixture.apply(t, scene, studioClaim(`{"id":"shared-id","name":"Kind Label"}`))
		items := fixture.reviews(t, scene)
		if len(items) != 1 || items[0].Kind != storage.MetadataMatchKindStudioTie {
			t.Fatalf("tie = %#v", items)
		}
		performer := fixture.entity(t, storage.CatalogEntityPerformer, "Someone",
			storage.CreateCatalogEntityAliasParams{Namespace: "stashdb", ExternalID: "shared-id"})
		if _, err := fixture.database.DecideMetadataMatchCandidate(fixture.ctx, storage.MetadataMatchDecisionParams{
			ProviderID: fixture.provider.ID, CandidateID: items[0].ID, Decision: storage.MetadataMatchKeepSeparate,
			Actor: "operator"}); !errors.Is(err, storage.ErrMetadataMatchOwned) {
			t.Fatalf("keep_separate with a performer owning the id: %v", err)
		}
		if got := fixture.linked(t, scene, storage.CatalogEntityPerformer); len(got) != 0 {
			t.Fatalf("the performer was linked: %v", got)
		}
		graph, err := fixture.database.GetCatalogEntityGraph(fixture.ctx, performer.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, claim := range graph.Claims {
			if claim.Provider == "stashdb" {
				t.Fatalf("studio claims were recorded on the performer: %#v", claim)
			}
		}
		if items := fixture.reviews(t, scene); len(items) != 1 || items[0].Status != storage.MetadataMatchPending {
			t.Fatalf("the tie was closed: %#v", items)
		}
	})
}

// A provider ID of the full 191 bytes still gets a review item; the stored key
// is bounded and the API shows the whole ID (fix 9).
func TestSceneLinkReviewKeepsAFullLengthProviderID(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "long-provider-id", 1, func(t *testing.T, fixture sceneLinkingFixture) {
		for range 2 {
			fixture.entity(t, storage.CatalogEntityPerformer, "Long Twin")
		}
		longID := strings.Repeat("x", 191)
		fixture.apply(t, fixture.scenes[0].ID, performerClaim(longID, "Long Twin"))
		items := fixture.reviews(t, fixture.scenes[0].ID)
		if len(items) != 1 || items[0].ExternalID != longID || items[0].Kind != storage.MetadataMatchKindPerformerTie {
			t.Fatalf("long-id tie = %#v", items)
		}
		fixture.decide(t, items[0].ID, storage.MetadataMatchKeepSeparate, "")
		if owner := fixture.aliasOwner(t, "stashdb", longID); owner == "" {
			t.Fatal("keep_separate did not alias the long provider ID")
		}
	})
}

func TestSceneStudioTieChoiceReplacesEveryTiedStudioOnTheScene(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "tie-multiple-studios", 1, func(t *testing.T, fixture sceneLinkingFixture) {
		first := fixture.entity(t, storage.CatalogEntityStudio, "Twin Label")
		second := fixture.entity(t, storage.CatalogEntityStudio, "twin label")
		scene := fixture.scenes[0].ID
		if err := fixture.database.SetSceneCatalogEntities(fixture.ctx, scene, storage.CatalogEntityStudio,
			[]string{first.ID, second.ID}); err != nil {
			t.Fatal(err)
		}
		fixture.apply(t, scene, studioClaim(`{"id":"twin-multi","name":"Twin Label"}`))
		items := fixture.reviews(t, scene)
		if len(items) != 1 || items[0].Kind != storage.MetadataMatchKindStudioTie {
			t.Fatalf("tie on a scene holding both studios = %#v", items)
		}
		// The scene already links the chosen studio; the other tied one must
		// still go, so the scene ends with exactly the operator's choice.
		fixture.decide(t, items[0].ID, storage.MetadataMatchMatched, second.ID)
		if got := fixture.linked(t, scene, storage.CatalogEntityStudio); !slices.Equal(got, []string{second.ID}) {
			t.Fatalf("choosing one of two linked tied studios left the scene with %v", got)
		}
		if owner := fixture.aliasOwner(t, "stashdb", "twin-multi"); owner != second.ID {
			t.Fatalf("alias went to %q", owner)
		}
	})
}

func TestSceneStudioTieBeyondTheListCapKeepsTheScenesStudio(t *testing.T) {
	t.Parallel()
	forEachSceneLinkingDatabase(t, "tie-beyond-cap", 1, func(t *testing.T, fixture sceneLinkingFixture) {
		// 21 studios share one match key; the item lists at most 20, the
		// lowest ids. The scene holds the one whose id sorts last.
		var held storage.CatalogEntity
		for i := 0; i < 21; i++ {
			name := []rune("big label")
			for bit, letter := 0, 0; letter < len(name); letter++ {
				if name[letter] == ' ' {
					continue
				}
				if i&(1<<bit) != 0 {
					name[letter] = unicode.ToUpper(name[letter])
				}
				bit++
			}
			created := fixture.entity(t, storage.CatalogEntityStudio, string(name))
			if created.ID > held.ID {
				held = created
			}
		}
		scene := fixture.scenes[0].ID
		if err := fixture.database.SetSceneCatalogEntities(fixture.ctx, scene, storage.CatalogEntityStudio,
			[]string{held.ID}); err != nil {
			t.Fatal(err)
		}
		fixture.apply(t, scene, studioClaim(`{"id":"big-label","name":"Big Label"}`))
		items := fixture.reviews(t, scene)
		if len(items) != 1 || items[0].Kind != storage.MetadataMatchKindStudioTie {
			t.Fatalf("tie of 21 studios = %#v", items)
		}
		// The scene's own studio is one of the tied studios, so choosing it
		// is not stale even though it is past the list's cap.
		fixture.decide(t, items[0].ID, storage.MetadataMatchMatched, held.ID)
		if owner := fixture.aliasOwner(t, "stashdb", "big-label"); owner != held.ID {
			t.Fatalf("alias went to %q", owner)
		}
		if got := fixture.linked(t, scene, storage.CatalogEntityStudio); !slices.Equal(got, []string{held.ID}) {
			t.Fatalf("scene studios = %v", got)
		}
	})
}
