package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	metadataservice "github.com/Velvet-Project/velvet-server/internal/metadata"
	"github.com/Velvet-Project/velvet-server/internal/processing"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// metadataProviderReader reads a provider's current state when a run starts.
type metadataProviderReader interface {
	GetMetadataProvider(context.Context, string) (storage.MetadataProvider, error)
}

// reasonedHolds records why a Provider Hold was set.
type reasonedHolds interface {
	ExtendMetadataProviderHoldBecause(context.Context, string, time.Time, string) (time.Time, error)
}

// holdThrottledProvider holds a provider whose run was throttled until
// until, recording whether the provider named the wait (retry_after) or got
// the minimum hold (rate_limited).
func (service *Service) holdThrottledProvider(ctx context.Context, providerID string, until time.Time, named bool) {
	reason := storage.MetadataProviderHoldRateLimited
	if named {
		reason = storage.MetadataProviderHoldRetryAfter
	}
	if reasoned, ok := service.repository.(reasonedHolds); ok {
		_, _ = reasoned.ExtendMetadataProviderHoldBecause(ctx, providerID, until, reason)
		return
	}
	_, _ = service.repository.ExtendMetadataProviderHold(ctx, providerID, until)
}

// metadataRunSkip is why a server lookup that reached execution is skipped,
// and when its refresh target is due again.
type metadataRunSkip struct {
	outcome string
	dueAt   time.Time
}

// skipServerLookup re-checks, as a lookup a scene open or play queued (or
// raised) starts, what was checked when it was queued: metadata lookups are
// not paused, and the provider is enabled (outbound access on) and not held.
// Any of them may have changed while the lookup waited. These lookups run on
// the interactive lane, which skips background admission; a background
// lookup re-checks the pause at admission and the runner refuses a disabled
// or held provider. A lookup a person asked for is never skipped here. A
// state that cannot be read lets the run go ahead, as before.
func (service *Service) skipServerLookup(ctx context.Context, request metadataProviderRequest) (metadataRunSkip, bool) {
	if !request.Interactive || request.Background || !metadataservice.SystemActor(request.Actor) {
		return metadataRunSkip{}, false
	}
	now := time.Now().UTC()
	if store, ok := service.repository.(processing.Store); ok {
		if policy, err := store.GetProcessingPolicy(ctx); err == nil && policy.MetadataLookupsPaused {
			return metadataRunSkip{outcome: "metadata_lookups_paused", dueAt: now}, true
		}
	}
	reader, ok := service.repository.(metadataProviderReader)
	if !ok {
		return metadataRunSkip{}, false
	}
	provider, err := reader.GetMetadataProvider(ctx, request.ProviderID)
	if errors.Is(err, storage.ErrMetadataProviderNotFound) || err != nil {
		// The run reports a missing provider as it always has.
		return metadataRunSkip{}, false
	}
	if !provider.Enabled || !provider.OutboundEnabled {
		// Disabling removed the provider's targets on purpose; enabling
		// again enrolls them, so none is put back.
		return metadataRunSkip{outcome: "provider_disabled"}, true
	}
	if provider.HoldUntil != nil && provider.HoldUntil.After(now) {
		return metadataRunSkip{outcome: "provider_held", dueAt: provider.HoldUntil.UTC()}, true
	}
	return metadataRunSkip{}, false
}

// finishSkippedServerLookup completes a skipped lookup without calling the
// provider and, unless skip.dueAt is zero, makes its refresh target due
// again then, so the backlog runs it after the pause or hold.
func (service *Service) finishSkippedServerLookup(ctx context.Context, job storage.Job,
	request metadataProviderRequest, skip metadataRunSkip) {
	purpose := metadataservice.ParseRefreshPurpose(request.Purpose, request.Actor)
	if purpose.Scheduled() && !skip.dueAt.IsZero() {
		targetPurpose := string(metadataservice.RefreshRecurring)
		if purpose == metadataservice.RefreshDiscovery {
			targetPurpose = string(metadataservice.RefreshDiscovery)
		}
		deferCtx, cancel := context.WithTimeout(context.Background(), terminalTimeout)
		_ = service.repository.DeferMetadataProviderRefresh(deferCtx, storage.MetadataProviderRefreshTarget{
			ProviderID: request.ProviderID, EntityID: request.EntityID, LibraryID: job.LibraryID,
			Purpose: targetPurpose, DueAt: skip.dueAt, SceneMatchTransferID: request.SceneMatchTransferID})
		cancel()
	}
	detail := json.RawMessage(`{"step":"refresh","outcome":"` + skip.outcome + `"}`)
	if _, err := service.repository.UpdateJobProgress(ctx, job.ID, storage.UpdateJobProgressParams{
		WorkerID: service.workerID, Progress: storage.JobProgress{Current: 1, Total: 1, Unit: "entity"},
		Detail: detail}, leaseDuration); err != nil {
		service.fail(job.ID, "progress_failed", "The metadata provider outcome could not be recorded.")
		return
	}
	resultJSON, err := json.Marshal(map[string]any{"providerId": request.ProviderID,
		"entityId": request.EntityID, "outcome": skip.outcome, "completedAt": time.Now().UTC()})
	if err != nil {
		service.fail(job.ID, "result_failed", "The metadata provider outcome could not be recorded.")
		return
	}
	service.finish(job.ID, storage.FinishJobParams{WorkerID: service.workerID, Status: storage.JobSucceeded,
		Result: resultJSON, Detail: detail})
}
