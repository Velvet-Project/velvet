package jobs_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/jobs"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

type refreshCreationFailure struct {
	*storage.Database
	entityID string
	err      error
}

func (database refreshCreationFailure) CreateJob(ctx context.Context, params storage.CreateJobParams) (storage.Job, bool, error) {
	if params.Type == storage.JobTypeMetadataProvider {
		var request struct{ EntityID string }
		if err := json.Unmarshal(params.RequestJSON, &request); err != nil {
			return storage.Job{}, false, err
		}
		if request.EntityID == database.entityID {
			return storage.Job{}, false, database.err
		}
	}
	return database.Database.CreateJob(ctx, params)
}

func TestRefreshRecoveryIsolatesInvalidTarget(t *testing.T) {
	ctx := context.Background()
	fixture := newSceneOpenFixture(t)
	fixture.placeTarget(t, time.Now().Add(-2*time.Hour))
	healthyID := fixture.addOverdueScenes(t, 1)[0]

	service, err := jobs.New(refreshCreationFailure{fixture.database, fixture.sceneID, storage.ErrInvalidJob})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.Close() })
	service.SetBackgroundAdmission(func(context.Context) string { return "Background work paused" }, time.Second)
	if err := service.Recover(ctx); err != nil {
		t.Fatalf("recover past invalid refresh target: %v", err)
	}
	listed := fixture.lookupJobs(t)
	if len(listed) != 1 || listed[0].Status != storage.JobQueued {
		t.Fatalf("healthy refresh did not queue: %+v", listed)
	}
	var request struct{ EntityID string }
	if err := json.Unmarshal(listed[0].RequestJSON, &request); err != nil || request.EntityID != healthyID {
		t.Fatalf("unexpected queued refresh: %+v, %v", request, err)
	}
	soon, err := fixture.database.ListDueMetadataProviderRefreshTargets(ctx, time.Now().Add(time.Minute), 10)
	if err != nil || len(soon) != 0 {
		t.Fatalf("invalid target can retry too soon: %+v, %v", soon, err)
	}
	later, err := fixture.database.ListDueMetadataProviderRefreshTargets(ctx, time.Now().Add(time.Hour), 10)
	if err != nil || len(later) != 1 || later[0].EntityID != fixture.sceneID {
		t.Fatalf("invalid target did not remain scheduled for a later retry: %+v, %v", later, err)
	}
}

func TestRefreshRecoveryPropagatesDatabaseFailure(t *testing.T) {
	ctx := context.Background()
	fixture := newSceneOpenFixture(t)
	fixture.placeTarget(t, time.Now().Add(-time.Hour))

	service, err := jobs.New(refreshCreationFailure{fixture.database, fixture.sceneID, sql.ErrConnDone})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.Close() })
	if err := service.Recover(ctx); !errors.Is(err, sql.ErrConnDone) {
		t.Fatalf("recovery did not propagate the database failure: %v", err)
	}
}

type failedLeaseSweep struct{ *storage.Database }

func (failedLeaseSweep) RecoverAbandonedJobs(context.Context, time.Time, int) ([]storage.Job, error) {
	return nil, sql.ErrConnDone
}

func TestRecoveryReportsLeaseFailureAndStillQueuesDueRefresh(t *testing.T) {
	fixture := newSceneOpenFixture(t)
	fixture.placeTarget(t, time.Now().Add(-2*time.Hour))
	service, err := jobs.New(failedLeaseSweep{fixture.database})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	service.SetBackgroundAdmission(func(context.Context) string { return "paused" }, time.Second)
	if err := service.Recover(context.Background()); !errors.Is(err, sql.ErrConnDone) {
		t.Fatalf("lost lease failure: %v", err)
	}
	if jobs := fixture.lookupJobs(t); len(jobs) != 1 || jobs[0].Status != storage.JobQueued {
		t.Fatalf("refresh starved: %+v", jobs)
	}
}
