package storage

import (
	"context"
	"testing"
	"time"
)

type interestTestTarget struct {
	providerID, entityID, purpose, nextRefreshAt string
}

type interestTestFixture struct {
	database        *Database
	libraryID       string
	site, stashdb   MetadataProvider
	linked, unknown CatalogEntity
	sceneID         string
}

func TestInterestQueuesOnlyLinkedPerformersOfOnInterestProviders(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := openInterestTestFixture(t)
	database, site, linked := fixture.database, fixture.site, fixture.linked
	now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	if err := database.RecordSceneMetadataInterest(ctx, fixture.sceneID, now); err != nil {
		t.Fatal(err)
	}
	targets := listInterestTestTargets(t, database)
	if len(targets) != 1 || targets[0].providerID != site.ID || targets[0].entityID != linked.ID || targets[0].purpose != "interest" {
		t.Fatalf("targets %+v", targets)
	}
	due, err := database.ListDueMetadataProviderRefreshTargetsFor(ctx, now, 10, true)
	if err != nil || len(due) != 1 || due[0].EntityID != linked.ID {
		t.Fatalf("due %+v %v", due, err)
	}
	if err := database.MarkMetadataProviderRefreshScheduled(ctx, due[0], now); err != nil {
		t.Fatal(err)
	}
	// Fresh for 168 hours: more interest queues nothing and nothing is due.
	if err := database.RecordMetadataInterest(ctx, []string{linked.ID}, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if due, _ := database.ListDueMetadataProviderRefreshTargetsFor(ctx, now.Add(2*time.Hour), 10, true); len(due) != 0 {
		t.Fatalf("fresh target due again: %+v", due)
	}
	// After the interval the recurring row is never due by itself...
	if due, _ := database.ListDueMetadataProviderRefreshTargetsFor(ctx, now.Add(200*time.Hour), 10, true); len(due) != 0 {
		t.Fatalf("on-interest provider refreshed without interest: %+v", due)
	}
	// ...but interest after the interval queues it again.
	if err := database.RecordMetadataInterest(ctx, []string{linked.ID}, now.Add(200*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if due, _ := database.ListDueMetadataProviderRefreshTargetsFor(ctx, now.Add(200*time.Hour), 10, true); len(due) != 1 {
		t.Fatalf("stale interest not queued: %+v", due)
	}
}

func TestExplicitGalleryBackfillRunsLinkedWebsitePerformersWithoutChangingInterestPolicy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := openInterestTestFixture(t)
	if _, err := f.database.UpdateMetadataProviderPolicy(ctx, f.site.ID, UpdateMetadataProviderPolicyParams{
		OutboundEnabled: true, AutoGalleryPull: true, RefreshIntervalHours: 168,
		ContentProfile: f.site.ContentProfile,
	}, "operator"); err != nil {
		t.Fatal(err)
	}
	queued, err := f.database.QueueLibraryMetadataRefresh(ctx, LibraryMetadataRefresh{LibraryID: f.libraryID,
		Scope: MetadataRefreshPerformerGalleries, Actor: "operator", ProviderIDs: []string{f.site.ID}})
	if err != nil || queued.ProviderCount != 1 {
		t.Fatalf("website gallery provider was not queued: %+v %v", queued, err)
	}
	now := time.Now().UTC().Add(time.Minute)
	due, err := f.database.ListDueMetadataProviderRefreshTargetsFor(ctx, now, 100, true)
	if err != nil || len(due) != 1 || due[0].ProviderID != f.site.ID || due[0].EntityID != f.linked.ID || due[0].Purpose != "interest" {
		t.Fatalf("expected only the known website profile, runnable under on-interest policy: %+v %v", due, err)
	}
	if err := f.database.MarkMetadataProviderRefreshScheduled(ctx, due[0], now); err != nil {
		t.Fatal(err)
	}
	if due, err := f.database.ListDueMetadataProviderRefreshTargetsFor(ctx, now.Add(200*time.Hour), 100, true); err != nil || len(due) != 0 {
		t.Fatalf("one explicit pull enabled recurring website crawling: %+v %v", due, err)
	}
	site, err := f.database.GetMetadataProvider(ctx, f.site.ID)
	if err != nil || site.RefreshPolicy != MetadataRefreshPolicyOnInterest {
		t.Fatalf("explicit pull changed the stored policy: %+v %v", site, err)
	}
}

func TestGalleryImportKeepsAQueuedInterestRefresh(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := openInterestTestFixture(t)
	database, site, linked := fixture.database, fixture.site, fixture.linked
	now := time.Now().UTC()
	if err := database.RequeueMetadataInterest(ctx, site.ID, linked.ID, now); err != nil {
		t.Fatal(err)
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := upsertMetadataRefreshTargetTx(ctx, tx, database, site.ID, site.LibraryID, linked.ID, now.Add(168*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	targets := listInterestTestTargets(t, database)
	if len(targets) != 1 || targets[0].purpose != "interest" || targets[0].nextRefreshAt != formatTime(now) {
		t.Fatalf("import overwrote queued interest: %+v", targets)
	}
}

func TestDeferredInterestRefreshStaysQueued(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := openInterestTestFixture(t)
	database, site, stashdb, linked := fixture.database, fixture.site, fixture.stashdb, fixture.linked
	now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	if err := database.RecordMetadataInterest(ctx, []string{linked.ID}, now); err != nil {
		t.Fatal(err)
	}
	due, err := database.ListDueMetadataProviderRefreshTargetsFor(ctx, now, 10, true)
	if err != nil || len(due) != 1 || due[0].ProviderID != site.ID {
		t.Fatalf("due %+v %v", due, err)
	}
	if err := database.MarkMetadataProviderRefreshScheduled(ctx, due[0], now); err != nil {
		t.Fatal(err)
	}
	// The job is rate-limited; jobs defers every scheduled refresh as recurring.
	for _, providerID := range []string{site.ID, stashdb.ID} {
		if err := database.DeferMetadataProviderRefresh(ctx, MetadataProviderRefreshTarget{ProviderID: providerID,
			LibraryID: fixture.libraryID, EntityID: linked.ID, Purpose: "recurring", DueAt: now.Add(time.Minute)}); err != nil {
			t.Fatal(err)
		}
	}
	purposes := map[string]string{}
	for _, target := range listInterestTestTargets(t, database) {
		purposes[target.providerID] = target.purpose
	}
	if purposes[site.ID] != "interest" || purposes[stashdb.ID] != "recurring" {
		t.Fatalf("deferred purposes %+v", purposes)
	}
	due, err = database.ListDueMetadataProviderRefreshTargetsFor(ctx, now.Add(2*time.Minute), 10, true)
	if err != nil {
		t.Fatal(err)
	}
	retried := false
	for _, target := range due {
		retried = retried || (target.ProviderID == site.ID && target.EntityID == linked.ID && target.Purpose == "interest")
	}
	if !retried {
		t.Fatalf("deferred interest refresh not due: %+v", due)
	}
}

func openInterestTestFixture(t *testing.T) interestTestFixture {
	t.Helper()
	ctx := context.Background()
	database, libraryID := openIdentityAliasTestDatabase(t)
	linked := createIdentityAliasTestPerformer(t, database, libraryID, "Rilla Rook")
	unknown := createIdentityAliasTestPerformer(t, database, libraryID, "Someone Else")
	site, err := database.CreateMetadataProvider(ctx, CreateMetadataProviderParams{
		LibraryID: libraryID, Key: "babepedia", Name: "Babepedia", Version: "1", Adapter: MetadataProviderAdapterPlugin,
		PluginID: MetadataBabepediaPluginID, Endpoint: "https://www.babepedia.com",
		AllowedFields: []string{"external_alias", "performer_image_set"}, ImageHosts: []string{"www.babepedia.com"},
		RefreshPolicy: MetadataRefreshPolicyOnInterest,
	})
	if err != nil {
		t.Fatal(err)
	}
	stashdb, err := database.CreateMetadataProvider(ctx, CreateMetadataProviderParams{
		LibraryID: libraryID, Key: "stashdb", Name: "StashDB", Version: "1", Adapter: MetadataProviderAdapterStashBox,
		Endpoint: "https://stashdb.org/graphql", AllowedFields: []string{"external_alias", "urls"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, provider := range []*MetadataProvider{&site, &stashdb} {
		updated, err := database.UpdateMetadataProviderPolicy(ctx, provider.ID, UpdateMetadataProviderPolicyParams{
			OutboundEnabled: true, RefreshIntervalHours: 168, ContentProfile: provider.ContentProfile}, "operator")
		if err != nil {
			t.Fatalf("enable %s: %v", provider.Key, err)
		}
		*provider = updated
	}
	// StashDB's own enrollment of every performer is not under test here.
	for _, table := range []string{"metadata_provider_refresh_backfills", "metadata_provider_gallery_backfills"} {
		if _, err := database.sql.ExecContext(ctx, database.bind(`DELETE FROM `+table+` WHERE provider_id=?`),
			stashdb.ID); err != nil {
			t.Fatalf("clear stashdb enrollment: %v", err)
		}
	}
	if added, err := database.LinkMetadataIdentityAlias(ctx, site.ID, linked.ID, "Riley_Reid"); err != nil || !added {
		t.Fatalf("link alias: %v %v", added, err)
	}
	const sceneID = "10000000-0000-4000-8000-000000000071"
	now := formatTime(time.Now().UTC())
	if _, err := database.sql.ExecContext(ctx, database.bind(`INSERT INTO scenes
		(id,library_id,title,created_at,updated_at) VALUES (?,?,?,?,?)`), sceneID, libraryID, "Scene", now, now); err != nil {
		t.Fatalf("seed scene: %v", err)
	}
	for position, entityID := range []string{unknown.ID, linked.ID} {
		if _, err := database.sql.ExecContext(ctx, database.bind(`INSERT INTO scene_entity_relationships
			(scene_id,entity_id,position) VALUES (?,?,?)`), sceneID, entityID, position); err != nil {
			t.Fatalf("relate scene performer: %v", err)
		}
	}
	return interestTestFixture{database: database, libraryID: libraryID, site: site, stashdb: stashdb,
		linked: linked, unknown: unknown, sceneID: sceneID}
}

func listInterestTestTargets(t *testing.T, database *Database) []interestTestTarget {
	t.Helper()
	rows, err := database.sql.QueryContext(context.Background(), `SELECT provider_id,entity_id,purpose,next_refresh_at
		FROM metadata_provider_refresh_targets ORDER BY provider_id,entity_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var targets []interestTestTarget
	for rows.Next() {
		var target interestTestTarget
		if err := rows.Scan(&target.providerID, &target.entityID, &target.purpose, &target.nextRefreshAt); err != nil {
			t.Fatal(err)
		}
		targets = append(targets, target)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return targets
}
