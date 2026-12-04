package storage_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestMetadataRefreshWaitsForItsOwnLibraryFingerprintOutcome(t *testing.T) {
	t.Parallel()
	database := openReconciliationDatabase(t)
	ctx := context.Background()
	library := createReconciliationLibrary(t, database, "Waiting for fingerprint")
	other := createReconciliationLibrary(t, database, "Failed fingerprint")
	for _, collection := range []storage.Library{library, other} {
		source := createReconciliationSource(t, database, collection.ID, collection.Name, t.TempDir())
		observeReconciliationFile(t, database, collection.ID, source.ID, "Shared Movie.mp4", strings.Repeat("a", 64), 100)
	}
	work, err := database.ClaimPendingInspection(ctx)
	if err != nil {
		t.Fatalf("claim shared blob inspection: %v", err)
	}
	if err := database.CompleteInspection(ctx, storage.InspectionResult{BlobID: work.BlobID,
		Container: "mp4", VideoCodec: "h264", Width: 1920, Height: 1080, DurationMS: 60_000}); err != nil {
		t.Fatalf("complete shared blob inspection: %v", err)
	}
	scenes, err := database.ListScenes(ctx, library.ID)
	if err != nil || len(scenes) != 1 {
		t.Fatalf("waiting scene: %#v, %v", scenes, err)
	}
	provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "fingerprint-test", Name: "Fingerprint test", Version: "stash-box-v1",
		Adapter: storage.MetadataProviderAdapterStashBox, ContentProfile: storage.MetadataContentProfileAdult,
		Endpoint: "https://metadata.invalid/graphql", AllowedFields: []string{"external_alias", "title"},
	})
	if err != nil {
		t.Fatalf("create refresh provider: %v", err)
	}
	if _, err := database.UpdateMetadataProviderPolicy(ctx, provider.ID, storage.UpdateMetadataProviderPolicyParams{
		OutboundEnabled: true, IncludeFingerprints: true, RefreshIntervalHours: 24,
		ContentProfile: storage.MetadataContentProfileAdult,
	}, "operator"); err != nil {
		t.Fatalf("enable provider fingerprints: %v", err)
	}
	now := time.Now().UTC().Add(time.Second)
	if err := database.DeferMetadataProviderRefresh(ctx, storage.MetadataProviderRefreshTarget{
		ProviderID: provider.ID, LibraryID: library.ID, EntityID: scenes[0].ID, Purpose: "recurring", DueAt: now,
	}); err != nil {
		t.Fatalf("queue recurring refresh retry: %v", err)
	}
	if targets, err := database.ListDueMetadataProviderRefreshTargets(ctx, now, 100); err != nil || len(targets) != 0 {
		t.Fatalf("refresh must wait while its fingerprint is pending: %#v, %v", targets, err)
	}

	otherScenes, err := database.ListScenes(ctx, other.ID)
	if err != nil || len(otherScenes) != 1 {
		t.Fatalf("other library scene: %#v, %v", otherScenes, err)
	}
	graph, err := database.GetCanonicalSceneGraph(ctx, otherScenes[0].ID)
	if err != nil {
		t.Fatalf("other library graph: %v", err)
	}
	rendition := graph.Editions[0].Presentations[0].Renditions[0].Rendition
	if rendition.BlobID != work.BlobID {
		t.Fatal("fixture libraries must share the same media bytes")
	}
	asset, job, created, err := database.RequestSeekAsset(ctx, other.ID, work.BlobID, "other-library-phash",
		storage.SeekAssetParameters{Kind: storage.SeekAssetFingerprint, RenditionID: rendition.ID, IntervalMS: 10_000})
	if err != nil || !created {
		t.Fatalf("request other library fingerprint: created=%t err=%v", created, err)
	}
	if _, err := database.ClaimGeneratedAsset(ctx, asset.ID, job.ID); err != nil {
		t.Fatalf("claim other library fingerprint: %v", err)
	}
	if err := database.StartGeneratedAssetAttempt(ctx, asset.ID, job.ID, "software", "software:default"); err != nil {
		t.Fatalf("start other library fingerprint: %v", err)
	}
	if err := database.FailGeneratedAsset(ctx, asset.ID, job.ID, "media_decode_failed", "The media could not be decoded."); err != nil {
		t.Fatalf("fail other library fingerprint: %v", err)
	}
	if targets, err := database.ListDueMetadataProviderRefreshTargets(ctx, now, 100); err != nil || len(targets) != 0 {
		t.Fatalf("another library's failure must not release this refresh: %#v, %v", targets, err)
	}

	graph, err = database.GetCanonicalSceneGraph(ctx, scenes[0].ID)
	if err != nil {
		t.Fatalf("waiting library graph: %v", err)
	}
	rendition = graph.Editions[0].Presentations[0].Renditions[0].Rendition
	asset, job, created, err = database.RequestSeekAsset(ctx, library.ID, work.BlobID, "own-library-phash",
		storage.SeekAssetParameters{Kind: storage.SeekAssetFingerprint, RenditionID: rendition.ID, IntervalMS: 10_000})
	if err != nil || !created {
		t.Fatalf("request own library fingerprint: created=%t err=%v", created, err)
	}
	if _, err := database.ClaimGeneratedAsset(ctx, asset.ID, job.ID); err != nil {
		t.Fatalf("claim own library fingerprint: %v", err)
	}
	if err := database.StartGeneratedAssetAttempt(ctx, asset.ID, job.ID, "software", "software:default"); err != nil {
		t.Fatalf("start own library fingerprint: %v", err)
	}
	if err := database.FailGeneratedAsset(ctx, asset.ID, job.ID, "media_decode_failed", "The media could not be decoded."); err != nil {
		t.Fatalf("fail own library fingerprint: %v", err)
	}
	targets, err := database.ListDueMetadataProviderRefreshTargets(ctx, now, 100)
	if err != nil || len(targets) != 1 || targets[0].LibraryID != library.ID ||
		targets[0].ProviderID != provider.ID || targets[0].EntityID != scenes[0].ID || targets[0].Purpose != "recurring" {
		t.Fatalf("own library's terminal failure must release its recurring refresh: %#v, %v", targets, err)
	}
}

func TestDueMetadataTargetsListDiscoveryBeforeRecurring(t *testing.T) {
	t.Parallel()
	database := openReconciliationDatabase(t)
	ctx := context.Background()
	library := createReconciliationLibrary(t, database, "Discovery first")
	source := createReconciliationSource(t, database, library.ID, "Media", t.TempDir())
	for index, name := range []string{"Matched Movie.mp4", "New Movie.mp4"} {
		observeReconciliationFile(t, database, library.ID, source.ID, name, strings.Repeat(string(rune('a'+index)), 64), 100)
		work, err := database.ClaimPendingInspection(ctx)
		if err != nil {
			t.Fatalf("claim inspection: %v", err)
		}
		if err := database.CompleteInspection(ctx, storage.InspectionResult{BlobID: work.BlobID,
			Container: "mp4", VideoCodec: "h264", Width: 1920, Height: 1080, DurationMS: 60_000}); err != nil {
			t.Fatalf("complete inspection: %v", err)
		}
	}
	scenes, err := database.ListScenes(ctx, library.ID)
	if err != nil || len(scenes) != 2 {
		t.Fatalf("scenes: %#v, %v", scenes, err)
	}
	provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "discovery-order", Name: "Discovery order", Version: "stash-box-v1",
		Adapter: storage.MetadataProviderAdapterStashBox, ContentProfile: storage.MetadataContentProfileAdult,
		Endpoint: "https://metadata.invalid/graphql", AllowedFields: []string{"external_alias", "title"},
	})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	if _, err := database.UpdateMetadataProviderPolicy(ctx, provider.ID, storage.UpdateMetadataProviderPolicyParams{
		OutboundEnabled: true, RefreshIntervalHours: 24, ContentProfile: storage.MetadataContentProfileAdult,
	}, "operator"); err != nil {
		t.Fatalf("enable provider: %v", err)
	}
	now := time.Now().UTC().Add(time.Second)
	if err := database.DeferMetadataProviderRefresh(ctx, storage.MetadataProviderRefreshTarget{
		ProviderID: provider.ID, LibraryID: library.ID, EntityID: scenes[0].ID, Purpose: "recurring",
		DueAt: now.Add(-time.Hour)}); err != nil {
		t.Fatalf("queue older recurring refresh: %v", err)
	}
	if err := database.DeferMetadataProviderRefresh(ctx, storage.MetadataProviderRefreshTarget{
		ProviderID: provider.ID, LibraryID: library.ID, EntityID: scenes[1].ID, Purpose: "discovery",
		DueAt: now}); err != nil {
		t.Fatalf("queue newer discovery: %v", err)
	}
	targets, err := database.ListDueMetadataProviderRefreshTargets(ctx, now, 100)
	if err != nil || len(targets) != 2 || targets[0].Purpose != "discovery" || targets[0].EntityID != scenes[1].ID ||
		targets[1].Purpose != "recurring" || targets[0].EntityKind != "scene" || targets[1].EntityKind != "scene" {
		t.Fatalf("discovery must be listed before an older refresh: %#v, %v", targets, err)
	}
	performer, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{LibraryID: library.ID,
		Kind: "performer", Name: "Listed Performer"})
	if err != nil {
		t.Fatalf("create performer: %v", err)
	}
	if err := database.DeferMetadataProviderRefresh(ctx, storage.MetadataProviderRefreshTarget{
		ProviderID: provider.ID, LibraryID: library.ID, EntityID: performer.ID, Purpose: "recurring",
		DueAt: now.Add(-2 * time.Hour)}); err != nil {
		t.Fatalf("queue performer refresh: %v", err)
	}
	people, err := database.ListDueMetadataProviderRefreshTargetsFor(ctx, now, 100, true)
	if err != nil || len(people) != 1 || people[0].EntityID != performer.ID || people[0].EntityKind != "performer" {
		t.Fatalf("people targets = %#v, %v", people, err)
	}
	others, err := database.ListDueMetadataProviderRefreshTargetsFor(ctx, now, 100, false)
	if err != nil || len(others) != 2 || others[0].EntityID != scenes[1].ID {
		t.Fatalf("scene targets = %#v, %v", others, err)
	}
}

func TestDueMetadataTargetsTakeTurnsAcrossProviders(t *testing.T) {
	t.Parallel()
	database := openReconciliationDatabase(t)
	ctx := context.Background()
	now, _ := seedDueProviderPerformerTargets(t, database, 2)
	targets, err := database.ListDueMetadataProviderRefreshTargetsFor(ctx, now, 2, true)
	if err != nil || len(targets) != 2 || targets[0].ProviderID == targets[1].ProviderID {
		t.Fatalf("each provider must get a turn: %#v, %v", targets, err)
	}
}

// A nearly full lane asks for one target per pass, so the first provider by id
// must not win every pass while another provider's targets wait forever.
func TestDueMetadataTargetsRotateProvidersAcrossSingleSlotPasses(t *testing.T) {
	t.Parallel()
	database := openReconciliationDatabase(t)
	ctx := context.Background()
	now, providers := seedDueProviderPerformerTargets(t, database, 3)
	seen := map[string]bool{}
	for range providers {
		targets, err := database.ListDueMetadataProviderRefreshTargetsFor(ctx, now, 1, true)
		if err != nil || len(targets) != 1 {
			t.Fatalf("single slot pass = %#v, %v", targets, err)
		}
		seen[targets[0].ProviderID] = true
	}
	for _, provider := range providers {
		if !seen[provider.ID] {
			t.Fatalf("provider %s never got a pass: %v", provider.Key, seen)
		}
	}
}

// The scheduler lists the scene lane and then the people lane on every pass;
// with an even provider count a shared rotation would hand each lane the same
// starting provider on every pass.
func TestDueMetadataTargetsRotateProvidersPerLane(t *testing.T) {
	t.Parallel()
	database := openReconciliationDatabase(t)
	ctx := context.Background()
	now, providers := seedDueProviderPerformerTargets(t, database, 2)
	seen := map[string]bool{}
	for range providers {
		if _, err := database.ListDueMetadataProviderRefreshTargetsFor(ctx, now, 1, false); err != nil {
			t.Fatalf("scene lane pass: %v", err)
		}
		targets, err := database.ListDueMetadataProviderRefreshTargetsFor(ctx, now, 1, true)
		if err != nil || len(targets) != 1 {
			t.Fatalf("people lane pass = %#v, %v", targets, err)
		}
		seen[targets[0].ProviderID] = true
	}
	for _, provider := range providers {
		if !seen[provider.ID] {
			t.Fatalf("provider %s never got a people pass: %v", provider.Key, seen)
		}
	}
}

// seedDueProviderPerformerTargets enables count providers and leaves three
// performers due for each of them at the same instant, as after a bulk
// reschedule, returning the listing time and the providers.
func seedDueProviderPerformerTargets(t *testing.T, database *storage.Database,
	count int) (time.Time, []storage.MetadataProvider) {
	t.Helper()
	ctx := context.Background()
	library := createReconciliationLibrary(t, database, "Provider turns")
	providers := make([]storage.MetadataProvider, count)
	for index := range providers {
		provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
			LibraryID: library.ID, Key: fmt.Sprintf("turns-%d", index), Name: fmt.Sprintf("Turns %d", index),
			Version: "stash-box-v1", Adapter: storage.MetadataProviderAdapterStashBox,
			ContentProfile: storage.MetadataContentProfileAdult, Endpoint: "https://metadata.invalid/graphql",
			AllowedFields: []string{"external_alias", "name"},
		})
		if err != nil {
			t.Fatalf("create provider: %v", err)
		}
		if _, err := database.UpdateMetadataProviderPolicy(ctx, provider.ID, storage.UpdateMetadataProviderPolicyParams{
			OutboundEnabled: true, RefreshIntervalHours: 24, ContentProfile: storage.MetadataContentProfileAdult,
		}, "operator"); err != nil {
			t.Fatalf("enable provider: %v", err)
		}
		providers[index] = provider
	}
	now := time.Now().UTC().Add(time.Second)
	performers := make([]string, 3)
	for index := range performers {
		performer, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{LibraryID: library.ID,
			Kind: "performer", Name: fmt.Sprintf("Performer %d", index)})
		if err != nil {
			t.Fatalf("create performer: %v", err)
		}
		performers[index] = performer.ID
	}
	// Listing enrolls new performers; let that settle before fixing the due times.
	if _, err := database.ListDueMetadataProviderRefreshTargetsFor(ctx, now, 100, true); err != nil {
		t.Fatalf("settle enrollment: %v", err)
	}
	due := now.Add(-time.Hour)
	for _, performerID := range performers {
		for _, provider := range providers {
			if err := database.DeferMetadataProviderRefresh(ctx, storage.MetadataProviderRefreshTarget{
				ProviderID: provider.ID, LibraryID: library.ID, EntityID: performerID, Purpose: "recurring",
				DueAt: due}); err != nil {
				t.Fatalf("queue performer refresh: %v", err)
			}
		}
	}
	return now, providers
}
