package storage

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestMetadataDiscoveryEnrollmentIsIdempotentInsideItsTransaction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := Open(ctx, Config{DSN: testDSN(t)})
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })

	now := time.Now().UTC()
	const sceneID = "10000000-0000-4000-8000-000000000001"
	if _, err := database.sql.ExecContext(ctx, database.bind(`INSERT INTO scenes
		(id,library_id,title,created_at,updated_at,content_type_override) VALUES (?,?,?,?,?,'film')`), sceneID, DefaultLibraryID,
		"Existing scene", formatTime(now), formatTime(now)); err != nil {
		t.Fatalf("seed scene: %v", err)
	}
	acceptedAt := now
	provider, err := database.CreateMetadataProviderWithCredential(ctx, CreateMetadataProviderParams{
		LibraryID: DefaultLibraryID, Key: "tmdb", Name: "TMDB", Version: "tmdb-v3-credits-v1",
		Adapter: MetadataProviderAdapterTMDB, ContentProfile: MetadataContentProfileGeneral,
		Endpoint: "https://api.themoviedb.org/3", AllowedFields: []string{"external_alias", "name"},
		RequestBudget: 25, TermsAcceptedAt: &acceptedAt,
	}, "nonce", "ciphertext", "operator", true)
	if err != nil {
		t.Fatalf("connect provider: %v", err)
	}
	if _, err := database.sql.ExecContext(ctx, database.bind(`INSERT INTO metadata_provider_refresh_targets
		(provider_id,library_id,entity_id,next_refresh_at,updated_at,purpose)
		VALUES (?,?,?,?,?,'discovery')`), provider.ID, DefaultLibraryID, sceneID, formatTime(now), formatTime(now)); err != nil {
		t.Fatalf("seed existing discovery target: %v", err)
	}

	targets, err := database.ListDueMetadataProviderRefreshTargets(ctx, now.Add(time.Second), 100)
	if err != nil {
		t.Fatalf("idempotent enrollment: %v", err)
	}
	if len(targets) != 1 || targets[0].ProviderID != provider.ID || targets[0].EntityID != sceneID {
		t.Fatalf("discovery targets = %#v", targets)
	}
	// A target can become ineligible while it waits. Do not dispatch it
	// even if a previous release already enrolled the title.
	if _, err := database.sql.ExecContext(ctx, database.bind("UPDATE scenes SET content_type_override='scene' WHERE id=?"), sceneID); err != nil {
		t.Fatal(err)
	}
	if due, err := database.ListDueMetadataProviderRefreshTargets(ctx, now.Add(time.Minute), 100); err != nil || len(due) > 0 {
		t.Fatalf("TMDB targets after reclassification: %#v, %v", due, err)
	}

}

func TestInterleaveDueRefreshTargetsRotatesTheStartingProvider(t *testing.T) {
	t.Parallel()
	perProvider := [][]MetadataProviderRefreshTarget{
		{{ProviderID: "a", EntityID: "a1", Purpose: "recurring"}, {ProviderID: "a", EntityID: "a2", Purpose: "recurring"}},
		{{ProviderID: "b", EntityID: "b1", Purpose: "recurring"}},
		{{ProviderID: "c", EntityID: "c1", Purpose: "recurring"}, {ProviderID: "c", EntityID: "c2", Purpose: "discovery"}},
	}
	// Discovery still comes first whatever the starting provider.
	for start := uint64(0); start < 3; start++ {
		if got := interleaveDueRefreshTargets(perProvider, 1, start); len(got) != 1 || got[0].EntityID != "c2" {
			t.Fatalf("start %d: discovery must lead: %#v", start, got)
		}
	}
	recurring := [][]MetadataProviderRefreshTarget{perProvider[0], perProvider[1], perProvider[2][:1]}
	for start, want := range []string{"a", "b", "c", "a"} {
		got := interleaveDueRefreshTargets(recurring, 1, uint64(start))
		if len(got) != 1 || got[0].ProviderID != want {
			t.Fatalf("start %d = %#v, want provider %s", start, got, want)
		}
	}
	got := interleaveDueRefreshTargets(recurring, 4, 2)
	order := make([]string, 0, len(got))
	for _, target := range got {
		order = append(order, target.EntityID)
	}
	if fmt.Sprint(order) != "[c1 a1 b1 a2]" {
		t.Fatalf("rotated order = %v", order)
	}
}
