package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// fingerprintOperationBatch bounds the targets one operation step examines
// between progress updates, which also renew its lease.
const fingerprintOperationBatch = 200

// ErrFingerprintGenerationUnavailable reports that this server cannot run
// fingerprint jobs, so a library-wide fingerprint operation would only queue
// work nothing executes.
var ErrFingerprintGenerationUnavailable = errors.New("fingerprint generation is unavailable")

// FingerprintOperationResult is the durable result of a finished
// library-wide fingerprint operation.
type FingerprintOperationResult struct {
	Examined int64 `json:"examined"`
	Queued   int64 `json:"queued"`
	Skipped  int64 `json:"skipped"`
	// Deferred counts failed pHashes a retry left alone because they were
	// deferred for a slow accurate-seek fallback and their long backoff has
	// not passed (storage.FingerprintDeferredSlowSeek). They are also in
	// Skipped. Retrying one asset on its own still overrides the backoff.
	Deferred int64 `json:"deferred"`
}

// LibraryFingerprintStatus is pHash coverage for one library together with
// the latest library-wide fingerprint operation of each kind, if any.
type LibraryFingerprintStatus struct {
	storage.LibraryFingerprintStatus
	QueueMissing *storage.Job
	RetryFailed  *storage.Job
}

func activeJobStatus(status storage.JobStatus) bool {
	return status == storage.JobQueued || status == storage.JobRunning || status == storage.JobCancelling
}

func (service *Service) latestJob(ctx context.Context, libraryID string, jobType storage.JobType) (*storage.Job, error) {
	jobs, err := service.repository.ListJobs(ctx, storage.ListJobsParams{LibraryID: libraryID, Type: jobType, Limit: 1})
	if err != nil {
		return nil, err
	}
	if len(jobs) == 0 {
		return nil, nil
	}
	return &jobs[0], nil
}

// FingerprintStatus reads pHash coverage and fingerprint work for a library.
func (service *Service) FingerprintStatus(ctx context.Context, libraryID string) (LibraryFingerprintStatus, error) {
	counts, err := service.repository.GetLibraryFingerprintStatus(ctx, libraryID, time.Now().UTC())
	if err != nil {
		return LibraryFingerprintStatus{}, err
	}
	result := LibraryFingerprintStatus{LibraryFingerprintStatus: counts}
	if result.QueueMissing, err = service.latestJob(ctx, libraryID, storage.JobTypeFingerprintBackfill); err != nil {
		return LibraryFingerprintStatus{}, fmt.Errorf("read fingerprint backfill operation: %w", err)
	}
	if result.RetryFailed, err = service.latestJob(ctx, libraryID, storage.JobTypeFingerprintRetry); err != nil {
		return LibraryFingerprintStatus{}, fmt.Errorf("read fingerprint retry operation: %w", err)
	}
	return result, nil
}

// StartFingerprintOperation starts a durable library-wide fingerprint
// operation: JobTypeFingerprintBackfill queues every missing pHash, and
// JobTypeFingerprintRetry requeues every failed one. While one of the same
// kind is queued or running for the library it is returned instead, with
// created false. The operation queues work without starting it; the recovery
// loop starts queued fingerprint jobs in bounded batches.
func (service *Service) StartFingerprintOperation(ctx context.Context, libraryID string,
	jobType storage.JobType, reason string) (storage.Job, bool, error) {
	if jobType != storage.JobTypeFingerprintBackfill && jobType != storage.JobTypeFingerprintRetry {
		return storage.Job{}, false, storage.ErrInvalidJob
	}
	if service.generatedAssets == nil {
		return storage.Job{}, false, ErrFingerprintGenerationUnavailable
	}
	counts, err := service.repository.GetLibraryFingerprintStatus(ctx, libraryID, time.Now().UTC())
	if err != nil {
		return storage.Job{}, false, err
	}
	total, unit := counts.Queueable, "videos"
	if jobType == storage.JobTypeFingerprintRetry {
		total, unit = counts.Failed, "assets"
	}
	var payload json.RawMessage
	if reason != "" {
		total = 0
		for _, failure := range counts.FailedByReason {
			if failure.Reason == reason {
				total = failure.Count
				break
			}
		}
		if total == 0 || jobType != storage.JobTypeFingerprintRetry {
			return storage.Job{}, false, storage.ErrInvalidJob
		}
		payload, _ = json.Marshal(map[string]string{"reason": reason})
	}
	return service.admit(func() (storage.Job, bool, error) {
		latest, err := service.latestJob(ctx, libraryID, jobType)
		if err != nil {
			return storage.Job{}, false, err
		}
		if latest != nil && activeJobStatus(latest.Status) {
			return *latest, false, nil
		}
		return service.repository.CreateJob(ctx, storage.CreateJobParams{LibraryID: libraryID, Type: jobType, RequestJSON: payload,
			IdempotencyKey: string(jobType) + ":" + strconv.FormatInt(time.Now().UTC().UnixNano(), 10),
			MaxAttempts:    defaultMaxRetries, ProgressTotal: total, ProgressUnit: unit})
	})
}

func (service *Service) runFingerprintOperation(ctx context.Context, job storage.Job) *storage.Job {
	var result FingerprintOperationResult
	report := func() error {
		_, err := service.repository.UpdateJobProgress(ctx, job.ID, storage.UpdateJobProgressParams{
			WorkerID: service.workerID, Progress: storage.JobProgress{Current: result.Examined,
				Total: max(job.Progress.Total, result.Examined), Unit: job.Progress.Unit}},
			generatedAssetLeaseDuration)
		return err
	}
	var err error
	if job.Type == storage.JobTypeFingerprintRetry {
		err = service.retryFailedFingerprints(ctx, job, &result, report)
	} else {
		err = service.queueMissingFingerprints(ctx, job, &result, report)
	}
	if err != nil {
		if ctx.Err() != nil || errors.Is(err, storage.ErrJobCancellation) || errors.Is(err, context.Canceled) {
			service.finishCancellationIfRequested(job)
			return nil
		}
		if errors.Is(err, storage.ErrJobLeaseLost) {
			return nil
		}
		service.fail(job.ID, "fingerprint_operation_failed", "The fingerprint operation could not be completed.")
		return nil
	}
	encoded, _ := json.Marshal(result)
	service.finish(job.ID, storage.FinishJobParams{WorkerID: service.workerID, Status: storage.JobSucceeded,
		Result: encoded})
	return nil
}

// queueMissingFingerprints queues every video in the library with no usable
// pHash. Videos that only need their stored pHash recomputed under the
// preferred recipe are left to the paced background backfill (see
// scheduleBackfillPHashes), so this never puts a whole library's backfill in
// the durable queue at once.
func (service *Service) queueMissingFingerprints(ctx context.Context, job storage.Job,
	result *FingerprintOperationResult, report func() error) error {
	cursor := ""
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		targets, next, err := service.repository.ListFingerprintGenerationTargetPage(ctx,
			storage.FingerprintTargetPage{LibraryID: job.LibraryID, AfterBlobID: cursor, Limit: fingerprintOperationBatch,
				Kind: storage.FingerprintTargetsFirst})
		if err != nil {
			return err
		}
		for _, target := range targets {
			result.Examined++
			queued, scheduleErr := service.scheduleFingerprintTarget(ctx, target, false)
			switch {
			case scheduleErr != nil && ctx.Err() != nil:
				return ctx.Err()
			case scheduleErr != nil:
				result.Skipped++
			case queued:
				result.Queued++
			}
		}
		if err := report(); err != nil {
			return err
		}
		if next == "" {
			return nil
		}
		cursor = next
	}
}

func (service *Service) retryFailedFingerprints(ctx context.Context, job storage.Job,
	result *FingerprintOperationResult, report func() error) error {
	var filter struct {
		Reason string `json:"reason"`
	}
	if len(job.RequestJSON) > 0 {
		if err := json.Unmarshal(job.RequestJSON, &filter); err != nil {
			return err
		}
	}
	after := ""
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		assets, err := service.repository.ListFailedFingerprintAssetPage(ctx, job.LibraryID, after,
			fingerprintOperationBatch, time.Now().UTC())
		if err != nil {
			return err
		}
		for _, asset := range assets {
			if filter.Reason != "" && asset.Reason != filter.Reason {
				continue
			}
			result.Examined++
			if asset.Deferred {
				// A bulk retry must not queue every slow 8K file at once.
				result.Skipped++
				result.Deferred++
				continue
			}
			// The listing is a snapshot: recovery may defer the asset before
			// the loop reaches it, so the queue checks the deferral again,
			// atomically.
			_, _, created, retryErr := service.repository.RetryFailedFingerprintAsset(ctx, job.LibraryID, asset.ID,
				"fingerprint-retry:"+job.ID, time.Now().UTC(), filter.Reason)
			switch {
			case retryErr != nil && ctx.Err() != nil:
				return ctx.Err()
			case errors.Is(retryErr, storage.ErrFingerprintRetryDeferred):
				result.Skipped++
				result.Deferred++
			case retryErr != nil:
				result.Skipped++
			case created:
				result.Queued++
			}
		}
		if err := report(); err != nil {
			return err
		}
		if len(assets) < fingerprintOperationBatch {
			return nil
		}
		after = assets[len(assets)-1].ID
	}
}
