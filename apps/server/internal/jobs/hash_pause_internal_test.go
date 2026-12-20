package jobs

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestBackgroundFingerprintProgressesDuringScanWhenResourcesRecover(t *testing.T) {
	checkFingerprintRecovery(t, false)
}

func TestBackgroundFingerprintWaitsForPlaybackBeforeClaim(t *testing.T) {
	checkFingerprintRecovery(t, true)
}

func checkFingerprintRecovery(t *testing.T, playback bool) {
	t.Helper()
	fixture := newBackfillFixture(t)
	blob, rendition := fixture.addVideo(t, "scan.mp4", 'a', 60000)
	service, err := New(fixture.database)
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	service.SetScanActivity(func() bool { return true })
	var pressure atomic.Bool
	pressure.Store(true)
	if playback {
		service.processingControl.SetPlaybackLimit(func() int {
			if pressure.Load() {
				return 0
			}
			return -1
		})
	} else {
		service.SetBackgroundAdmission(func(context.Context) string {
			if pressure.Load() {
				return "Background work deferred: io stall time 40.0% (limit 20.0%)."
			}
			return ""
		}, time.Millisecond)
	}
	service.SetGeneratedAssetRunner(parkedAssetRunner{})
	asset, job, _, err := fixture.database.RequestSeekAsset(context.Background(), fixture.library.ID, blob, "scan-work",
		storage.SeekAssetParameters{Kind: storage.SeekAssetFingerprint, RenditionID: rendition, IntervalMS: 10000})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for service.DeferralReason(job.ID) == "" && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if reason := service.DeferralReason(job.ID); playback && reason != "Waiting for playback to catch up." {
		t.Fatalf("unexpected playback deferral: %q", reason)
	}
	queued, err := fixture.database.GetJob(context.Background(), fixture.library.ID, job.ID)
	if err != nil || queued.Status != storage.JobQueued || queued.Attempt != 0 {
		t.Fatalf("resource pressure consumed an attempt: %#v %v", queued, err)
	}
	pressure.Store(false)
	deadline = time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		current, err := fixture.database.GetJob(context.Background(), fixture.library.ID, job.ID)
		if err == nil && current.Status == storage.JobRunning {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("fingerprint %s stayed queued for the entire scan after resource pressure cleared", asset.ID)
}
