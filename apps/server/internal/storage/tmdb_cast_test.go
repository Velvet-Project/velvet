package storage_test

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"
)

// Use a custom connection key so a check just for "plugin-tmdb:person" fails.
func tmdbCastFixture(t *testing.T, policy string) (sceneClaimFixture, storage.MetadataProvider, storage.Scene, sceneLinkingFixture) {
	t.Helper()
	db := storagetest.Open(t)
	f := newSceneClaimFixture(t, db)
	now := time.Now().UTC()
	p, err := db.CreateMetadataProvider(f.ctx, storage.CreateMetadataProviderParams{
		LibraryID: f.library.ID, Key: "movies", Name: "TMDB", Version: "1",
		Adapter: storage.MetadataProviderAdapterPlugin, PluginID: storage.MetadataTMDBPluginID,
		ContentProfile: storage.MetadataContentProfileGeneral, TermsAcceptedAt: &now,
		Endpoint: "https://api.themoviedb.org/3", RefreshPolicy: policy,
		AllowedFields: []string{"external_alias", "name", "overview", "performers", "studio"},
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err = db.UpdateMetadataProviderPolicy(f.ctx, p.ID, storage.UpdateMetadataProviderPolicyParams{
		OutboundEnabled: true, ContentProfile: storage.MetadataContentProfileGeneral}, "operator")
	if err != nil {
		t.Fatal(err)
	}
	return f, p, f.scene("A film"), sceneLinkingFixture{ctx: f.ctx, database: db, library: f.library, provider: p}
}

func TestTMDBReviewExistingPairKeepsBothLinks(t *testing.T) {
	f, p, film, links := tmdbCastFixture(t, storage.MetadataRefreshPolicyFull)
	actor := links.entity(t, storage.CatalogEntityPerformer, "Jane Doe",
		storage.CreateCatalogEntityAliasParams{Namespace: "movies:person", ExternalID: "11"},
		storage.CreateCatalogEntityAliasParams{Namespace: "movies:person", ExternalID: "22"})
	if err := f.database.SetSceneCatalogEntities(f.ctx, film.ID, actor.Kind, []string{actor.ID}); err != nil {
		t.Fatal(err)
	}
	var proposals []storage.MetadataMatchCandidateInput
	for _, id := range []string{"11", "22", "33"} {
		proposals = append(proposals, storage.MetadataMatchCandidateInput{ExternalID: id, DisplayName: actor.Name, EvidenceJSON: json.RawMessage(`{}`)})
	}
	items, err := f.database.UpsertMetadataMatchCandidates(f.ctx, p.ID, actor.ID, "performer", proposals, time.Now().UTC())
	if err != nil || len(items) != 3 {
		t.Fatalf("review candidates: %v %v", items, err)
	}
	byID := make(map[string]string)
	for _, item := range items {
		byID[item.ExternalID] = item.ID
	}
	links.decide(t, byID["22"], storage.MetadataMatchMatched, "")
	for _, id := range []string{"11", "33"} {
		if _, err := f.database.ReviewMetadataMatchCandidate(f.ctx, p.ID, byID[id], storage.MetadataMatchMatched, "operator"); !errors.Is(err, storage.ErrTMDBPersonConflict) {
			t.Fatalf("allowed a conflicting approval for %s: %v", id, err)
		}
	}
	if decision, err := f.database.GetMetadataMatchDecision(f.ctx, p.ID, actor.ID, "22"); err != nil || decision != storage.MetadataMatchMatched {
		t.Fatalf("preferred link: %s %v", decision, err)
	}
	if links.aliasOwner(t, "movies:person", "11") != actor.ID || links.aliasOwner(t, "movies:person", "22") != actor.ID ||
		links.aliasOwner(t, "movies:person", "33") != "" {
		t.Fatal("choosing a refresh ID changed alias ownership")
	}
	if ids := links.linked(t, film.ID, actor.Kind); len(ids) != 1 || ids[0] != actor.ID {
		t.Fatalf("changed credits: %v", ids)
	}
}

func TestTMDBCastRespectsReviewedPeople(t *testing.T) {
	for _, tc := range []struct {
		name, decision, incoming string
		aka                      bool
	}{
		{"different ID", "", "33", false},
		{"different ID by alias", "", "33", true},
		{"unlinked", storage.MetadataMatchUnmatched, "22", false},
		{"kept separate by alias", storage.MetadataMatchKeepSeparate, "22", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, p, film, links := tmdbCastFixture(t, storage.MetadataRefreshPolicyFull)
			db := f.database
			actor := links.entity(t, storage.CatalogEntityPerformer, "Jane Doe",
				storage.CreateCatalogEntityAliasParams{Namespace: "stashdb", ExternalID: "actor"})
			name := actor.Name
			if tc.aka {
				name = "Other Name"
				links.aka(t, actor, name)
			}
			if err := db.SetSceneCatalogEntities(f.ctx, film.ID, actor.Kind, []string{actor.ID}); err != nil {
				t.Fatal(err)
			}
			items, err := db.UpsertMetadataMatchCandidates(f.ctx, p.ID, actor.ID, "performer",
				[]storage.MetadataMatchCandidateInput{{ExternalID: "22", DisplayName: name, EvidenceJSON: json.RawMessage(`{}`)}}, time.Now().UTC())
			if err != nil || len(items) != 1 {
				t.Fatalf("person candidate: %v %v", items, err)
			}
			links.decide(t, items[0].ID, storage.MetadataMatchMatched, "")
			if tc.decision != "" {
				links.decide(t, items[0].ID, tc.decision, "")
			}
			cast := `[{"performer":{"id":"` + tc.incoming + `","name":"` + name + `","namespace":"movies:person"}}]`
			f.claim(p, film, sceneClaim{"performers", cast, 50, 1, time.Now().UTC()})
			owner := links.aliasOwner(t, "movies:person", tc.incoming)
			if owner == actor.ID || owner == "" {
				t.Fatalf("expected a separate cast credit, got %q for %q", owner, actor.ID)
			}
			// A shared film and name must not let the identity pass undo a rejection.
			if _, err := db.ReconcilePerformerIdentity(f.ctx, owner, true); err != nil {
				t.Fatal(err)
			}
			if got := links.aliasOwner(t, "movies:person", tc.incoming); got != owner {
				t.Fatalf("identity pass moved the cast credit to %q", got)
			}
			if _, err := db.GetCatalogEntityGraph(f.ctx, actor.ID); err != nil {
				t.Fatalf("lost the original performer: %v", err)
			}
			if tc.decision == "" && links.aliasOwner(t, "movies:person", "22") != actor.ID {
				t.Fatal("lost approved link")
			}
		})
	}
}

func TestTMDBCastRechecksTieBeforeAttaching(t *testing.T) {
	f, p, film, links := tmdbCastFixture(t, storage.MetadataRefreshPolicyFull)
	first := links.entity(t, storage.CatalogEntityPerformer, "Jane")
	second := links.entity(t, storage.CatalogEntityPerformer, "Janet")
	links.aka(t, first, "J Doe")
	links.aka(t, second, "J Doe")
	cast := `[{"performer":{"id":"33","name":"J Doe","namespace":"movies:person"}}]`
	f.claim(p, film, sceneClaim{"performers", cast, 50, 1, time.Now().UTC()})
	ties := links.reviews(t, film.ID)
	if len(ties) != 1 || ties[0].Kind != storage.MetadataMatchKindPerformerTie {
		t.Fatalf("expected a cast tie, got %+v", ties)
	}
	items, err := f.database.UpsertMetadataMatchCandidates(f.ctx, p.ID, first.ID, "performer",
		[]storage.MetadataMatchCandidateInput{{ExternalID: "22", DisplayName: first.Name, EvidenceJSON: json.RawMessage(`{}`)}}, time.Now().UTC())
	if err != nil || len(items) != 1 {
		t.Fatalf("person candidate: %v %v", items, err)
	}
	links.decide(t, items[0].ID, storage.MetadataMatchMatched, "")
	_, err = f.database.DecideMetadataMatchCandidate(f.ctx, storage.MetadataMatchDecisionParams{
		ProviderID: p.ID, CandidateID: ties[0].ID, Decision: storage.MetadataMatchMatched, EntityID: first.ID, Actor: "operator"})
	if !errors.Is(err, storage.ErrMetadataMatchStale) || links.aliasOwner(t, "movies:person", "33") != "" {
		t.Fatalf("expected stale tie without an alias, got %v", err)
	}
	links.decide(t, ties[0].ID, storage.MetadataMatchMatched, second.ID)
	if links.aliasOwner(t, "movies:person", "33") != second.ID {
		t.Fatal("the other choice is still valid")
	}
}

func TestTMDBCastPreservesPendingRefreshAcrossStaleSearchCompletion(t *testing.T) {
	f, p, film, links := tmdbCastFixture(t, storage.MetadataRefreshPolicyFull)
	actor := links.entity(t, storage.CatalogEntityPerformer, "Jane Doe")
	links.setLinks(t, film.ID, actor.Kind, actor.ID)
	now := time.Now().UTC()
	due := func(purpose string) storage.MetadataProviderRefreshTarget {
		t.Helper()
		targets, err := f.database.ListDueMetadataProviderRefreshTargetsFor(f.ctx, now.Add(time.Minute), 20, true)
		if err != nil || len(targets) != 1 || targets[0].EntityID != actor.ID || targets[0].Purpose != purpose {
			t.Fatalf("want one %s for the performer, got %+v: %v", purpose, targets, err)
		}
		return targets[0]
	}
	pending := due("person_search")
	cast := `[{"performer":{"id":"22","name":"Jane Doe","namespace":"movies:person"}}]`
	f.claim(p, film, sceneClaim{"performers", cast, 50, 1, now})
	if err := f.database.MarkMetadataProviderRefreshScheduled(f.ctx, pending, now); !errors.Is(err, storage.ErrJobConflict) {
		t.Fatalf("stale search completion: %v", err)
	}
	if !due("recurring").DueAt.Equal(pending.DueAt) {
		t.Fatal("cast changed the pending deadline")
	}
}

func TestTMDBCastRefreshesLateCreditByID(t *testing.T) {
	for _, policy := range []string{storage.MetadataRefreshPolicyFull, storage.MetadataRefreshPolicyOnInterest} {
		t.Run(policy, func(t *testing.T) {
			f, p, film, links := tmdbCastFixture(t, policy)
			actor := links.entity(t, storage.CatalogEntityPerformer, "Jane Doe",
				storage.CreateCatalogEntityAliasParams{Namespace: "another:person", ExternalID: "33"})
			if err := f.database.SetSceneCatalogEntities(f.ctx, film.ID, actor.Kind, []string{actor.ID}); err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC()
			due := func(at time.Time, count int) []storage.MetadataProviderRefreshTarget {
				t.Helper()
				rows, err := f.database.ListDueMetadataProviderRefreshTargetsFor(f.ctx, at, 20, true)
				if err != nil || len(rows) != count {
					t.Fatalf("want %d due, got %+v: %v", count, rows, err)
				}
				return rows
			}
			advance := func(target storage.MetadataProviderRefreshTarget) {
				t.Helper()
				if err := f.database.MarkMetadataProviderRefreshScheduled(f.ctx, target, now.Add(time.Minute)); err != nil {
					t.Fatal(err)
				}
			}
			later := now.Add(72 * time.Hour)
			if policy == storage.MetadataRefreshPolicyFull {
				advance(due(later, 1)[0])
			}
			due(later, 0)
			cast := `[{"performer":{"id":"22","name":"Jane Doe","namespace":"movies:person"}}]`
			f.claim(p, film, sceneClaim{"performers", cast, 50, 1, now})
			if links.aliasOwner(t, "movies:person", "22") != actor.ID {
				t.Fatal("cast did not link to the credited performer")
			}
			if policy == storage.MetadataRefreshPolicyOnInterest {
				due(later, 0)
				return
			}
			target := due(now.Add(time.Minute), 1)[0]
			if target.EntityID != actor.ID || target.ProviderID != p.ID || target.Purpose != "recurring" {
				t.Fatalf("want linked refresh, got %+v", target)
			}
			advance(target)
			f.claim(p, film, sceneClaim{"performers", cast, 50, 1, now.Add(time.Second)})
			due(now.Add(2*time.Minute), 0)
			due(later, 1)
		})
	}
}
