package jobs

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

type startupRepository struct {
	*storage.Database
	leaseErr  error
	discovery chan struct{}
	stopped   chan struct{}
}

func (r startupRepository) RecoverAbandonedJobs(ctx context.Context, now time.Time, limit int) ([]storage.Job, error) {
	if r.leaseErr != nil {
		return nil, r.leaseErr
	}
	return r.Database.RecoverAbandonedJobs(ctx, now, limit)
}

func (r startupRepository) ListFingerprintGenerationTargetPage(ctx context.Context, _ storage.FingerprintTargetPage) ([]storage.FingerprintGenerationTarget, string, error) {
	close(r.discovery)
	<-ctx.Done()
	close(r.stopped)
	return nil, "", ctx.Err()
}

func TestStartDefersCatalogDiscoveryAndJoinsItOnClose(t *testing.T) {
	f := newBackfillFixture(t)
	repo := startupRepository{Database: f.database, discovery: make(chan struct{}), stopped: make(chan struct{})}
	service, err := New(repo)
	if err != nil {
		t.Fatal(err)
	}
	service.safetyNetInterval = 20 * time.Millisecond
	service.SetGeneratedAssetRunner(parkedAssetRunner{})
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := service.Start(ctx); err != nil {
		t.Fatal(err)
	}
	cancel() // the startup deadline must not own background work
	select {
	case <-repo.discovery:
	case <-time.After(5 * time.Second):
		_ = service.Close()
		t.Fatal("maintenance did not run")
	}
	select {
	case <-repo.stopped:
		t.Fatal("maintenance used startup context")
	default:
	}
	if err := service.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-repo.stopped:
	default:
		t.Fatal("Close did not wait for maintenance")
	}
}

func TestStartRequiresLeaseRecovery(t *testing.T) {
	f := newBackfillFixture(t)
	failure := errors.New("lease recovery failed")
	service, err := New(startupRepository{Database: f.database, leaseErr: failure})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	if err := service.Start(t.Context()); !errors.Is(err, failure) {
		t.Fatalf("lost lease recovery failure: %v", err)
	}
	if service.recoveryCancel != nil {
		t.Fatal("started background work despite failed recovery")
	}
}
