package jobs

import (
	"context"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestGeneratedAssetHeartbeatRenewsLongRunningJobLease(t *testing.T) {
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Heartbeat"})
	if err != nil {
		t.Fatalf("create library: %v", err)
	}
	queued, _, err := database.CreateJob(ctx, storage.CreateJobParams{LibraryID: library.ID,
		Type: storage.JobTypeGeneratedAsset, IdempotencyKey: "heartbeat", MaxAttempts: 3,
		ProgressTotal: 1, ProgressUnit: "asset"})
	if err != nil {
		t.Fatalf("create job: %v", err)
	}
	claimed, err := database.ClaimJob(ctx, queued.ID, "heartbeat-worker", time.Second)
	if err != nil {
		t.Fatalf("claim job: %v", err)
	}
	initialExpiry := *claimed.LeaseExpiresAt
	service := &Service{repository: database, workerID: "heartbeat-worker"}
	heartbeatContext, stopHeartbeat := context.WithCancel(ctx)
	workContext, cancelWork := context.WithCancel(ctx)
	result := make(chan error, 1)
	go func() {
		result <- service.renewGeneratedAssetLease(heartbeatContext, cancelWork, claimed, 5*time.Millisecond)
	}()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		current, getErr := database.GetJob(ctx, library.ID, queued.ID)
		if getErr == nil && current.LeaseExpiresAt != nil && current.LeaseExpiresAt.After(initialExpiry.Add(time.Minute)) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	stopHeartbeat()
	if err := <-result; err != nil {
		t.Fatalf("renew lease: %v", err)
	}
	current, err := database.GetJob(ctx, library.ID, queued.ID)
	if err != nil || current.LeaseExpiresAt == nil || !current.LeaseExpiresAt.After(initialExpiry.Add(time.Minute)) {
		t.Fatalf("generated asset lease was not renewed: %#v, %v", current, err)
	}
	if workContext.Err() != nil {
		t.Fatalf("successful heartbeat canceled generated work: %v", workContext.Err())
	}
}

func TestGeneratedAssetWorkerLaneKeepsInteractiveArtworkResponsive(t *testing.T) {
	tests := []struct {
		name         string
		job          storage.Job
		asset        storage.GeneratedAsset
		expectedLane generatedAssetWorkerLane
	}{
		{name: "performer primary photo", job: storage.Job{IdempotencyKey: "generated-asset:digest"},
			asset:        storage.GeneratedAsset{Type: "thumbnail", Parameters: []byte(`{"width":640,"height":640,"timestampMs":0}`)},
			expectedLane: generatedAssetWorkerInteractive},
		{name: "perceptual fingerprint", job: storage.Job{IdempotencyKey: "fingerprint-rendition"},
			asset: storage.GeneratedAsset{Type: string(storage.SeekAssetFingerprint)}, expectedLane: generatedAssetWorkerFingerprint},
		{name: "admin-forced perceptual fingerprint", job: storage.Job{RequestJSON: []byte(`{"assetId":"asset-1","interactive":true}`)},
			asset: storage.GeneratedAsset{Type: string(storage.SeekAssetFingerprint)}, expectedLane: generatedAssetWorkerInteractive},
		{name: "automatic sprite", job: storage.Job{IdempotencyKey: "generated-asset:digest"},
			asset: storage.GeneratedAsset{Type: string(storage.SeekAssetSprite)}, expectedLane: generatedAssetWorkerSprite},
		{name: "requested sprite", job: storage.Job{RequestJSON: []byte(`{"assetId":"asset-1","interactive":true}`)},
			asset: storage.GeneratedAsset{Type: string(storage.SeekAssetSprite)}, expectedLane: generatedAssetWorkerInteractive},
		{name: "automatic thumbnail", job: storage.Job{IdempotencyKey: "generated-asset:digest"},
			asset:        storage.GeneratedAsset{Type: "thumbnail", Parameters: []byte(`{"width":640,"height":640,"timestampMs":0,"recipeVersion":"provider-portrait-v1"}`)},
			expectedLane: generatedAssetWorkerArtwork},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if lane := classifyGeneratedAssetWorker(test.job, test.asset); lane != test.expectedLane {
				t.Fatalf("worker lane = %v, want %v", lane, test.expectedLane)
			}
		})
	}
}
