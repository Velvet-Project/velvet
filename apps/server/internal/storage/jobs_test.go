package storage_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestDurableJobsReconnectIdempotentlyAndAcknowledgeCancellation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn := storagetest.DSN(t)
	database, err := storage.Open(ctx, storage.Config{DSN: dsn})
	if err != nil {
		t.Fatalf("open job database: %v", err)
	}
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Job library"})
	if err != nil {
		t.Fatalf("create job library: %v", err)
	}
	job, created, err := database.CreateJob(ctx, storage.CreateJobParams{LibraryID: library.ID,
		Type: storage.JobTypeSyntheticMedia, IdempotencyKey: "request-1", MaxAttempts: 3,
		ProgressTotal: 2, ProgressUnit: "steps"})
	if err != nil || !created {
		t.Fatalf("create durable job: %#v, %v, %v", job, created, err)
	}
	replayed, created, err := database.CreateJob(ctx, storage.CreateJobParams{LibraryID: library.ID,
		Type: storage.JobTypeSyntheticMedia, IdempotencyKey: "request-1", MaxAttempts: 3,
		ProgressTotal: 2, ProgressUnit: "steps"})
	if err != nil || created || replayed.ID != job.ID {
		t.Fatalf("replay idempotent job: %#v, %v, %v", replayed, created, err)
	}
	claimed, err := database.ClaimJob(ctx, job.ID, "worker-one", time.Minute)
	if err != nil || claimed.Status != storage.JobRunning || claimed.Attempt != 1 {
		t.Fatalf("claim durable job: %#v, %v", claimed, err)
	}
	if _, err := database.UpsertJobSubtask(ctx, job.ID, storage.UpsertJobSubtaskParams{Key: "analyze",
		Label: "Analyze media", Status: storage.JobRunning, Progress: storage.JobProgress{Total: 1}}); err != nil {
		t.Fatalf("create job subtask: %v", err)
	}
	if _, err := database.UpdateJobProgress(ctx, job.ID, storage.UpdateJobProgressParams{WorkerID: "worker-one",
		Progress: storage.JobProgress{Current: 1, Total: 2, Unit: "steps"}}, time.Minute); err != nil {
		t.Fatalf("update job progress: %v", err)
	}
	cancelling, err := database.RequestJobCancellation(ctx, library.ID, job.ID)
	if err != nil || cancelling.Status != storage.JobCancelling || cancelling.CancellationRequestedAt == nil {
		t.Fatalf("request acknowledged cancellation: %#v, %v", cancelling, err)
	}
	terminal, err := database.FinishJob(ctx, job.ID, storage.FinishJobParams{WorkerID: "worker-one",
		Status: storage.JobCancelled, EventType: "cancelled"})
	if err != nil || terminal.Status != storage.JobCancelled || terminal.CompletedAt == nil {
		t.Fatalf("acknowledge cancellation: %#v, %v", terminal, err)
	}
	events, err := database.ListJobEvents(ctx, library.ID, job.ID, 0, 20)
	if err != nil || len(events) != 5 {
		t.Fatalf("list durable events: %#v, %v", events, err)
	}
	for index, event := range events {
		if event.Sequence != int64(index+1) {
			t.Fatalf("expected event sequence %d, got %#v", index+1, events)
		}
	}
	lastSequence := events[len(events)-2].Sequence
	if err := database.Close(); err != nil {
		t.Fatalf("close durable job database: %v", err)
	}
	database, err = storage.Open(ctx, storage.Config{DSN: dsn})
	if err != nil {
		t.Fatalf("reopen durable job database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	reconnected, err := database.ListJobEvents(ctx, library.ID, job.ID, lastSequence, 20)
	if err != nil || len(reconnected) != 1 || reconnected[0].Status != storage.JobCancelled {
		t.Fatalf("reconnect after terminal event: %#v, %v", reconnected, err)
	}
	polled, err := database.GetJob(ctx, library.ID, job.ID)
	if err != nil || polled.Status != reconnected[0].Status || len(polled.Subtasks) != 1 {
		t.Fatalf("poll same terminal outcome: %#v, %v", polled, err)
	}
}

func TestDurableJobsRecoverAbandonedWorkersAndPreserveParentChildState(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatalf("open recovery database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Recovery library"})
	if err != nil {
		t.Fatalf("create recovery library: %v", err)
	}
	parent, _, err := database.CreateJob(ctx, storage.CreateJobParams{LibraryID: library.ID,
		Type: storage.JobTypeSyntheticMedia, IdempotencyKey: "parent", MaxAttempts: 2, ProgressTotal: 1})
	if err != nil {
		t.Fatalf("create parent job: %v", err)
	}
	child, _, err := database.CreateJob(ctx, storage.CreateJobParams{LibraryID: library.ID,
		Type: storage.JobTypeSyntheticMedia, IdempotencyKey: "child", ParentJobID: parent.ID,
		MaxAttempts: 2, ProgressTotal: 1})
	if err != nil || child.ParentJobID != parent.ID {
		t.Fatalf("create child job: %#v, %v", child, err)
	}
	claimed, err := database.ClaimJob(ctx, child.ID, "worker-one", time.Second)
	if err != nil || claimed.LeaseExpiresAt == nil {
		t.Fatalf("claim child job: %#v, %v", claimed, err)
	}
	recovered, err := database.RecoverAbandonedJobs(ctx, claimed.LeaseExpiresAt.Add(time.Millisecond), 20)
	if err != nil || len(recovered) != 1 || recovered[0].Status != storage.JobQueued {
		t.Fatalf("queue abandoned job retry: %#v, %v", recovered, err)
	}
	claimed, err = database.ClaimJob(ctx, child.ID, "worker-two", time.Second)
	if err != nil || claimed.Attempt != 2 {
		t.Fatalf("claim retry: %#v, %v", claimed, err)
	}
	recovered, err = database.RecoverAbandonedJobs(ctx, claimed.LeaseExpiresAt.Add(time.Millisecond), 20)
	if err != nil || len(recovered) != 1 || recovered[0].Status != storage.JobFailed ||
		recovered[0].Error.Code != "worker_abandoned" {
		t.Fatalf("fail exhausted abandoned job: %#v, %v", recovered, err)
	}
	if _, err := database.FinishJob(ctx, parent.ID, storage.FinishJobParams{Status: storage.JobFailed,
		Error: storage.JobError{Code: "too_long", Message: strings.Repeat("x", 1001)}}); !errors.Is(err, storage.ErrInvalidJob) {
		t.Fatalf("expected bounded terminal error, got %v", err)
	}
}

func TestLibraryScanLifecycleProjectsThroughSharedDurableJob(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatalf("open scan job database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Shared scan job library"})
	if err != nil {
		t.Fatalf("create shared scan library: %v", err)
	}
	scan, created, err := database.StartScanJob(ctx, library.ID)
	if err != nil || !created {
		t.Fatalf("start shared scan: %#v, %v, %v", scan, created, err)
	}
	shared, err := database.GetJob(ctx, library.ID, scan.ID)
	if err != nil || shared.Type != storage.JobTypeLibraryScan || shared.Status != storage.JobQueued {
		t.Fatalf("scan did not create shared job: %#v, %v", shared, err)
	}
	if err := database.MarkScanJobRunning(ctx, scan.ID); err != nil {
		t.Fatalf("start shared scan lifecycle: %v", err)
	}
	counters := storage.ScanCounters{ObservedFiles: 4, HashedFiles: 3, UnchangedFiles: 1, BytesHashed: 900}
	if err := database.UpdateScanJobProgress(ctx, scan.ID, counters); err != nil {
		t.Fatalf("update shared scan progress: %v", err)
	}
	if err := database.FinishScanJob(ctx, scan.ID, storage.ScanJobCompleted, counters, ""); err != nil {
		t.Fatalf("finish shared scan: %v", err)
	}
	shared, err = database.GetJob(ctx, library.ID, scan.ID)
	if err != nil || shared.Status != storage.JobSucceeded || shared.Progress.Current != 4 || shared.CompletedAt == nil {
		t.Fatalf("shared scan terminal state diverged: %#v, %v", shared, err)
	}
	events, err := database.ListJobEvents(ctx, library.ID, scan.ID, 0, 20)
	if err != nil || len(events) != 4 || events[len(events)-1].Status != storage.JobSucceeded {
		t.Fatalf("shared scan events diverged: %#v, %v", events, err)
	}
}

func TestCountQueuedBackgroundMetadataJobsCountsOnlyServerStartedMetadata(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatalf("open job database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Metadata queue"})
	if err != nil {
		t.Fatalf("create library: %v", err)
	}
	for index, request := range []string{
		`{"providerId":"p","entityId":"a","actor":"system:metadata-refresh"}`,
		`{"providerId":"p","entityId":"b","actor":"system:stash-migration-discovery"}`,
		`{"providerId":"p","entityId":"c","actor":"operator"}`,
		`{"providerId":"p","entityId":"d","actor":"system:metadata-refresh","kind":"performer"}`,
		`{"providerId":"p","entityId":"e","actor":"system:metadata-refresh","kind":"studio"}`,
	} {
		if _, _, err := database.CreateJob(ctx, storage.CreateJobParams{LibraryID: library.ID,
			Type: storage.JobTypeMetadataProvider, IdempotencyKey: fmt.Sprintf("metadata-%d", index), MaxAttempts: 3,
			ProgressTotal: 1, ProgressUnit: "entity", RequestJSON: []byte(request)}); err != nil {
			t.Fatalf("create metadata job: %v", err)
		}
	}
	if _, _, err := database.CreateJob(ctx, storage.CreateJobParams{LibraryID: library.ID,
		Type: storage.JobTypeSyntheticMedia, IdempotencyKey: "other", MaxAttempts: 3, ProgressTotal: 1,
		ProgressUnit: "steps", RequestJSON: []byte(`{"actor":"system:metadata-refresh"}`)}); err != nil {
		t.Fatalf("create other job: %v", err)
	}
	if count, err := database.CountQueuedBackgroundMetadataJobs(ctx, false); err != nil || count != 2 {
		t.Fatalf("queued background scene metadata jobs = %d, %v", count, err)
	}
	if count, err := database.CountQueuedBackgroundMetadataJobs(ctx, true); err != nil || count != 2 {
		t.Fatalf("queued background people metadata jobs = %d, %v", count, err)
	}
}
