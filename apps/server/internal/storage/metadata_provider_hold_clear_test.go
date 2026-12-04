package storage_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestClearingAProviderHoldLetsItRunNow(t *testing.T) {
	t.Parallel()
	assertClearingAProviderHoldLetsItRunNow(t, openReconciliationDatabase(t))
}

func TestPostgresClearingAProviderHoldLetsItRunNow(t *testing.T) {
	t.Parallel()
	assertClearingAProviderHoldLetsItRunNow(t, openPostgresTestDatabase(t))
}

// Clearing ends the hold, pulls the targets the hold deferred back to now,
// leaves targets scheduled for their own reasons alone, and records who
// cleared it without any provider data.
func assertClearingAProviderHoldLetsItRunNow(t *testing.T, database *storage.Database) {
	t.Helper()
	ctx := context.Background()
	provider := createHoldProvider(t, database)
	deferred := createHoldPerformer(t, database, provider, "Deferred performer")
	scheduled := createHoldPerformer(t, database, provider, "Scheduled performer")
	now := time.Now().UTC().Truncate(time.Microsecond)
	// Listing runs the enrollment enabling the provider queued; drain it so
	// the due times set below stay as set.
	findHoldTarget(t, database, scheduled, now)
	holdEnd := now.Add(2 * time.Hour)
	ownDue := now.Add(30 * time.Minute)
	setHoldTargetDue(t, database, provider, deferred, now.Add(-time.Minute))
	setHoldTargetDue(t, database, provider, scheduled, ownDue)
	if _, err := database.ExtendMetadataProviderHold(ctx, provider.ID, holdEnd); err != nil {
		t.Fatal(err)
	}
	if _, held, err := database.DeferHeldMetadataProviderRefresh(ctx, dueHoldTarget(t, database, deferred, now), now); err != nil || !held {
		t.Fatalf("defer the due target to the hold end: %t %v", held, err)
	}
	if listed, err := database.GetMetadataProvider(ctx, provider.ID); err != nil || listed.HoldUntil == nil ||
		!listed.HoldUntil.Equal(holdEnd) {
		t.Fatalf("the provider reports its hold: %v %v", listed.HoldUntil, err)
	}

	cleared, err := database.ClearMetadataProviderHold(ctx, provider.ID, "operator-admin")
	if err != nil {
		t.Fatalf("clear hold: %v", err)
	}
	if cleared.HoldUntil != nil {
		t.Fatalf("a cleared provider reports no hold: %v", cleared.HoldUntil)
	}
	if held, err := database.MetadataProviderHold(ctx, provider.ID); err != nil || !held.IsZero() {
		t.Fatalf("hold after clearing = %v, %v", held, err)
	}
	after := time.Now().UTC().Add(time.Second)
	if target := findHoldTarget(t, database, deferred, after); target == nil || target.DueAt.After(after) {
		t.Fatalf("the target the hold deferred is due now: %#v", target)
	}
	if target := findHoldTarget(t, database, scheduled, ownDue.Add(time.Second)); target == nil ||
		!target.DueAt.Equal(ownDue) {
		t.Fatalf("a target due for its own reasons keeps its time: %#v", target)
	}

	events, err := database.ListMetadataProviderEvents(ctx, provider.ID, 10)
	if err != nil || len(events) == 0 {
		t.Fatalf("provider events: %#v, %v", events, err)
	}
	event := events[0]
	if event.Action != storage.MetadataProviderHoldCleared || event.Actor != "operator-admin" {
		t.Fatalf("clearing is recorded: %#v", event)
	}
	var detail map[string]any
	if err := json.Unmarshal(event.DetailJSON, &detail); err != nil {
		t.Fatal(err)
	}
	if detail["rescheduledTargets"] != float64(1) || detail["previousHoldUntil"] == nil || len(detail) != 2 {
		t.Fatalf("the event records only the hold and the rescheduled count: %s", event.DetailJSON)
	}
	if strings.Contains(string(event.DetailJSON), provider.Endpoint) {
		t.Fatalf("the event carries no provider connection data: %s", event.DetailJSON)
	}

	// Clearing an unheld provider changes nothing and still succeeds.
	if _, err := database.ClearMetadataProviderHold(ctx, provider.ID, "operator-admin"); err != nil {
		t.Fatalf("clear an unheld provider: %v", err)
	}
	if _, err := database.ClearMetadataProviderHold(ctx, "00000000-0000-4000-8000-00000000dead",
		"operator-admin"); !errors.Is(err, storage.ErrMetadataProviderNotFound) {
		t.Fatalf("clearing an unknown provider = %v", err)
	}
	if _, err := database.ClearMetadataProviderHold(ctx, provider.ID, " "); !errors.Is(err, storage.ErrMetadataProviderInvalid) {
		t.Fatalf("clearing needs an actor: %v", err)
	}
}

func TestClearingAProviderHoldRacesExtensionAndDeferral(t *testing.T) {
	t.Parallel()
	assertClearingAProviderHoldRacesExtensionAndDeferral(t, openReconciliationDatabase(t))
}

func TestPostgresClearingAProviderHoldRacesExtensionAndDeferral(t *testing.T) {
	t.Parallel()
	assertClearingAProviderHoldRacesExtensionAndDeferral(t, openPostgresTestDatabase(t))
}

// A clear racing a new hold ends either cleared (the hold came first) or
// with the new hold (the clear came first), never with the old hold back.
// A clear racing the scheduler's deferral never strands the target at the
// old hold's end.
func assertClearingAProviderHoldRacesExtensionAndDeferral(t *testing.T, database *storage.Database) {
	t.Helper()
	ctx := context.Background()
	provider := createHoldProvider(t, database)
	performer := createHoldPerformer(t, database, provider, "Raced performer")
	findHoldTarget(t, database, performer, time.Now())
	for round := range 12 {
		now := time.Now().UTC().Truncate(time.Microsecond)
		old, newer := now.Add(time.Hour), now.Add(3*time.Hour)
		if _, err := database.ExtendMetadataProviderHold(ctx, provider.ID, old); err != nil {
			t.Fatal(err)
		}
		setHoldTargetDue(t, database, provider, performer, now.Add(-time.Minute))
		target := dueHoldTarget(t, database, performer, now)
		var group sync.WaitGroup
		errs := make(chan error, 3)
		group.Add(3)
		go func() {
			defer group.Done()
			_, err := database.ClearMetadataProviderHold(ctx, provider.ID, "operator-admin")
			errs <- err
		}()
		go func() {
			defer group.Done()
			_, err := database.ExtendMetadataProviderHold(ctx, provider.ID, newer)
			errs <- err
		}()
		go func() {
			defer group.Done()
			_, _, err := database.DeferHeldMetadataProviderRefresh(ctx, target, now)
			if errors.Is(err, storage.ErrJobConflict) {
				err = nil
			}
			errs <- err
		}()
		group.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatalf("round %d: %v", round, err)
			}
		}
		held, err := database.MetadataProviderHold(ctx, provider.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !held.IsZero() && !held.Equal(newer) {
			t.Fatalf("round %d: hold after racing a clear = %v; want none or %v", round, held, newer)
		}
		due := findHoldTarget(t, database, performer, newer.Add(time.Second))
		if due == nil || due.DueAt.Equal(old) {
			t.Fatalf("round %d: the target is stranded at the cleared hold's end: %#v", round, due)
		}
		if _, err := database.ClearMetadataProviderHold(ctx, provider.ID, "operator-admin"); err != nil {
			t.Fatal(err)
		}
	}
}

func createHoldPerformer(t *testing.T, database *storage.Database, provider storage.MetadataProvider,
	name string) storage.CatalogEntity {
	t.Helper()
	performer, err := database.CreateCatalogEntity(context.Background(), storage.CreateCatalogEntityParams{
		LibraryID: provider.LibraryID, Kind: storage.CatalogEntityPerformer, Name: name})
	if err != nil {
		t.Fatal(err)
	}
	return performer
}

func setHoldTargetDue(t *testing.T, database *storage.Database, provider storage.MetadataProvider,
	entity storage.CatalogEntity, due time.Time) {
	t.Helper()
	if err := database.DeferMetadataProviderRefresh(context.Background(), storage.MetadataProviderRefreshTarget{
		ProviderID: provider.ID, LibraryID: provider.LibraryID, EntityID: entity.ID,
		Purpose: "recurring", DueAt: due}); err != nil {
		t.Fatal(err)
	}
}

// findHoldTarget returns the entity's target if it is due by at.
func findHoldTarget(t *testing.T, database *storage.Database, entity storage.CatalogEntity,
	at time.Time) *storage.MetadataProviderRefreshTarget {
	t.Helper()
	targets, err := database.ListDueMetadataProviderRefreshTargetsFor(context.Background(), at, 100, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range targets {
		if target.EntityID == entity.ID {
			return &target
		}
	}
	return nil
}

func dueHoldTarget(t *testing.T, database *storage.Database, entity storage.CatalogEntity,
	now time.Time) storage.MetadataProviderRefreshTarget {
	t.Helper()
	target := findHoldTarget(t, database, entity, now)
	if target == nil {
		t.Fatalf("%s has no due target", entity.Name)
	}
	return *target
}
