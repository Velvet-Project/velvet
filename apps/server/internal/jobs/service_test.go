package jobs_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/generatedassets"
	"github.com/Velvet-Project/velvet-server/internal/jobs"
	metadataservice "github.com/Velvet-Project/velvet-server/internal/metadata"
	"github.com/Velvet-Project/velvet-server/internal/scanner"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

type metadataRunnerStub struct {
	providerID, entityID, actor string
	options                     metadataservice.RunOptions
}

type retryingMetadataRunner struct {
	mutex sync.Mutex
	calls int
}

type outcomeMetadataRunner struct {
	code  string
	cause error
}

func (runner *outcomeMetadataRunner) RunWithIDOptions(_ context.Context, _, _, _ string,
	_ string, _ metadataservice.RunOptions) (metadataservice.RunResult, error) {
	return metadataservice.RunResult{}, &metadataservice.RunFailure{Code: runner.code, Cause: runner.cause}
}

// ProviderPluginReady reports every provider ready, as one without a plugin is.
func (*outcomeMetadataRunner) ProviderPluginReady(context.Context, string, string) (bool, error) {
	return true, nil
}

func (runner *retryingMetadataRunner) RunWithIDOptions(_ context.Context, providerID, entityID, _ string,
	_ string, _ metadataservice.RunOptions) (metadataservice.RunResult, error) {
	runner.mutex.Lock()
	defer runner.mutex.Unlock()
	runner.calls++
	if runner.calls == 1 {
		return metadataservice.RunResult{}, metadataservice.ErrProviderFailed
	}
	return metadataservice.RunResult{ProviderID: providerID, EntityID: entityID, CompletedAt: time.Now().UTC()}, nil
}

// ProviderPluginReady reports every provider ready, as one without a plugin is.
func (*retryingMetadataRunner) ProviderPluginReady(context.Context, string, string) (bool, error) {
	return true, nil
}

type blockingMetadataRunner struct {
	entered chan struct{}
	release chan struct{}
}

type prioritizedMetadataRunner struct {
	backgroundEntered chan struct{}
	backgroundRelease chan struct{}
}

func (runner *prioritizedMetadataRunner) RunWithIDOptions(ctx context.Context, providerID, entityID, actor, _ string,
	_ metadataservice.RunOptions) (metadataservice.RunResult, error) {
	if strings.HasPrefix(actor, "system:") {
		select {
		case runner.backgroundEntered <- struct{}{}:
		default:
		}
		select {
		case <-runner.backgroundRelease:
		case <-ctx.Done():
			return metadataservice.RunResult{}, ctx.Err()
		}
	}
	return metadataservice.RunResult{ProviderID: providerID, EntityID: entityID, CompletedAt: time.Now().UTC()}, nil
}

// ProviderPluginReady reports every provider ready, as one without a plugin is.
func (*prioritizedMetadataRunner) ProviderPluginReady(context.Context, string, string) (bool, error) {
	return true, nil
}

func (runner *blockingMetadataRunner) RunWithIDOptions(ctx context.Context, providerID, entityID, _ string,
	_ string, _ metadataservice.RunOptions) (metadataservice.RunResult, error) {
	select {
	case runner.entered <- struct{}{}:
	default:
	}
	select {
	case <-runner.release:
		return metadataservice.RunResult{ProviderID: providerID, EntityID: entityID, CompletedAt: time.Now().UTC()}, nil
	case <-ctx.Done():
		return metadataservice.RunResult{}, ctx.Err()
	}
}

// ProviderPluginReady reports every provider ready, as one without a plugin is.
func (*blockingMetadataRunner) ProviderPluginReady(context.Context, string, string) (bool, error) {
	return true, nil
}

type unavailableFingerprintRunner struct{}

type successfulAssetRunner struct{ database *storage.Database }

type blockingFingerprintAssetRunner struct {
	database *storage.Database
	release  <-chan struct{}
}

type laneRecoveryRepository struct {
	*storage.Database
	fingerprints []storage.Job
	background   []storage.Job
}

func (repository *laneRecoveryRepository) ListRunnableJobs(ctx context.Context, jobType storage.JobType,
	limit int) ([]storage.Job, error) {
	if jobType == storage.JobTypeGeneratedAsset {
		return repository.fingerprints, nil
	}
	return repository.Database.ListRunnableJobs(ctx, jobType, limit)
}

func (repository *laneRecoveryRepository) ListRunnableGeneratedAssetJobs(_ context.Context,
	lane storage.GeneratedAssetJobLane, _ int) ([]storage.Job, error) {
	if lane == storage.GeneratedAssetJobLaneBackground {
		return repository.background, nil
	}
	if lane == storage.GeneratedAssetJobLaneFingerprint {
		return repository.fingerprints, nil
	}
	return nil, nil
}

func (repository *laneRecoveryRepository) GetGeneratedAsset(ctx context.Context, libraryID, assetID string) (storage.GeneratedAsset, error) {
	if strings.HasPrefix(assetID, "fingerprint-") {
		return storage.GeneratedAsset{ID: assetID, LibraryID: libraryID,
			Type: string(storage.SeekAssetFingerprint)}, nil
	}
	return repository.Database.GetGeneratedAsset(ctx, libraryID, assetID)
}

func (runner successfulAssetRunner) Run(ctx context.Context, assetID, jobID string) (storage.GeneratedAsset, error) {
	_, err := runner.database.ClaimGeneratedAsset(ctx, assetID, jobID)
	if err != nil {
		return storage.GeneratedAsset{}, err
	}
	if err := runner.database.StartGeneratedAssetAttempt(ctx, assetID, jobID, "test", "test:software"); err != nil {
		return storage.GeneratedAsset{}, err
	}
	return runner.database.CompleteGeneratedAsset(ctx, assetID, jobID, assetID+".bin", strings.Repeat("a", 64), 1)
}

func (successfulAssetRunner) Capabilities(context.Context) ([]generatedassets.Capability, error) {
	return []generatedassets.Capability{}, nil
}

// The fake runs no hardware: fingerprints decode in software, no playback
// encoder is sensed and capability results are not recorded.
func (successfulAssetRunner) FingerprintHardwareReady(context.Context) bool { return false }

func (successfulAssetRunner) SensedPlaybackEncoder(context.Context) (generatedassets.Capability, bool, error) {
	return generatedassets.Capability{}, false, nil
}

func (successfulAssetRunner) RecordCapabilityResult(string, bool) {}

func (runner blockingFingerprintAssetRunner) Run(ctx context.Context, assetID, jobID string) (storage.GeneratedAsset, error) {
	if strings.HasPrefix(assetID, "fingerprint-") {
		select {
		case <-runner.release:
			return storage.GeneratedAsset{}, errors.New("fingerprint test released")
		case <-ctx.Done():
			return storage.GeneratedAsset{}, ctx.Err()
		}
	}
	return (successfulAssetRunner{database: runner.database}).Run(ctx, assetID, jobID)
}

func (blockingFingerprintAssetRunner) Capabilities(context.Context) ([]generatedassets.Capability, error) {
	return []generatedassets.Capability{}, nil
}

// The fake runs no hardware: fingerprints decode in software, no playback
// encoder is sensed and capability results are not recorded.
func (blockingFingerprintAssetRunner) FingerprintHardwareReady(context.Context) bool { return false }

func (blockingFingerprintAssetRunner) SensedPlaybackEncoder(context.Context) (generatedassets.Capability, bool, error) {
	return generatedassets.Capability{}, false, nil
}

func (blockingFingerprintAssetRunner) RecordCapabilityResult(string, bool) {}

type promotionFingerprintRunner struct {
	database     *storage.Database
	firstAssetID string
	started      chan string
	releaseFirst chan struct{}
}

func (runner promotionFingerprintRunner) Run(ctx context.Context, assetID, jobID string) (storage.GeneratedAsset, error) {
	work, err := runner.database.ClaimGeneratedAsset(ctx, assetID, jobID)
	if err != nil {
		return storage.GeneratedAsset{}, err
	}
	if work.Asset.Type == string(storage.SeekAssetFingerprint) {
		runner.started <- jobID
		if assetID == runner.firstAssetID {
			select {
			case <-runner.releaseFirst:
			case <-ctx.Done():
				return storage.GeneratedAsset{}, ctx.Err()
			}
		}
	}
	return runner.database.CompleteGeneratedAsset(ctx, assetID, jobID, assetID+".json", strings.Repeat("a", 64), 1)
}

func (promotionFingerprintRunner) Capabilities(context.Context) ([]generatedassets.Capability, error) {
	return []generatedassets.Capability{}, nil
}

// The fake runs no hardware: fingerprints decode in software, no playback
// encoder is sensed and capability results are not recorded.
func (promotionFingerprintRunner) FingerprintHardwareReady(context.Context) bool { return false }

func (promotionFingerprintRunner) SensedPlaybackEncoder(context.Context) (generatedassets.Capability, bool, error) {
	return generatedassets.Capability{}, false, nil
}

func (promotionFingerprintRunner) RecordCapabilityResult(string, bool) {}

func TestForcedFingerprintReplacesWaiterAndUsesInteractivePool(t *testing.T) {
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Fingerprint promotion"})
	if err != nil {
		t.Fatal(err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID,
		Name: "Media", Kind: storage.LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte("fingerprint promotion source"))
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: library.ID, SourceID: source.ID,
		RelativePath: "scene.mp4", SHA256: hex.EncodeToString(digest[:]), Size: 11,
		ModifiedAt: time.Now().UTC(), ObservedAt: time.Now().UTC()}}); err != nil {
		t.Fatal(err)
	}
	locations, err := database.ListFileLocations(ctx, library.ID)
	if err != nil || len(locations) != 1 {
		t.Fatalf("list source: %#v, %v", locations, err)
	}
	graph, err := database.CreateCanonicalSceneGraph(ctx, storage.CreateCanonicalSceneGraphParams{LibraryID: library.ID,
		Title: "Promotion fixture", Editions: []storage.CreateEditionParams{{Name: "Default",
			Presentations: []storage.CreatePresentationParams{{Kind: "flat", Projection: "rectilinear",
				StereoLayout: "mono", EyeOrder: "not_applicable", FlatViewMode: "viewport",
				Renditions: []storage.CreateRenditionParams{{BlobID: locations[0].BlobID, Label: "Main",
					Container: "mp4", VideoCodec: "h264", Width: 640, Height: 360, DurationMS: 60_000}}}}}}})
	if err != nil {
		t.Fatal(err)
	}
	renditionID := graph.Editions[0].Presentations[0].Renditions[0].Rendition.ID
	service, err := jobs.New(database)
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan string, 3)
	releaseFirst := make(chan struct{})
	firstAsset, _, created, err := database.RequestSeekAsset(ctx, library.ID, locations[0].BlobID,
		"first-blocking-fingerprint", storage.SeekAssetParameters{Kind: storage.SeekAssetFingerprint,
			RenditionID: renditionID, IntervalMS: 10_000})
	if err != nil || !created {
		t.Fatalf("seed first fingerprint: %#v, %v, %v", firstAsset, created, err)
	}
	service.SetGeneratedAssetRunner(promotionFingerprintRunner{database: database, firstAssetID: firstAsset.ID,
		started: started, releaseFirst: releaseFirst})
	t.Cleanup(func() {
		select {
		case <-releaseFirst:
		default:
			close(releaseFirst)
		}
		_ = service.Close()
	})
	if err := service.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("first fingerprint did not occupy fingerprint pool")
	}
	secondAsset, waitingJob, created, err := service.StartSeekAsset(ctx, library.ID, jobs.StartSeekAssetParams{
		BlobID: locations[0].BlobID, IdempotencyKey: "second-waiting-fingerprint", Kind: storage.SeekAssetFingerprint,
		RenditionID: renditionID, IntervalMS: 20_000})
	if err != nil || !created {
		t.Fatalf("queue second fingerprint: %#v %#v %v %v", secondAsset, waitingJob, created, err)
	}
	promotedAsset, promotedJob, created, err := service.StartSeekAsset(ctx, library.ID, jobs.StartSeekAssetParams{
		BlobID: locations[0].BlobID, IdempotencyKey: "force-scene-fingerprint:scene-1",
		Kind: storage.SeekAssetFingerprint, RenditionID: renditionID, IntervalMS: 20_000, Interactive: true})
	if err != nil || !created || promotedAsset.ID != secondAsset.ID || promotedJob.ID == waitingJob.ID {
		t.Fatalf("replace waiting fingerprint: %#v %#v %v %v", promotedAsset, promotedJob, created, err)
	}
	select {
	case startedJobID := <-started:
		if startedJobID != promotedJob.ID {
			t.Fatalf("wrong job bypassed saturated fingerprint pool: got %s want %s", startedJobID, promotedJob.ID)
		}
	case <-time.After(time.Second):
		t.Fatal("forced fingerprint remained blocked behind fingerprint pool")
	}
}

func TestRecoveryAdmitsArtworkBehindFullFingerprintBatch(t *testing.T) {
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Lane recovery"})
	if err != nil {
		t.Fatalf("create library: %v", err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID,
		Name: "Images", Kind: storage.LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatalf("create source: %v", err)
	}
	digest := sha256.Sum256([]byte("artwork source"))
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: library.ID, SourceID: source.ID,
		RelativePath: "logo.jpg", SHA256: hex.EncodeToString(digest[:]), Size: 14,
		ModifiedAt: time.Now().UTC(), ObservedAt: time.Now().UTC()}}); err != nil {
		t.Fatalf("record artwork source: %v", err)
	}
	locations, err := database.ListFileLocations(ctx, library.ID)
	if err != nil || len(locations) != 1 {
		t.Fatalf("list artwork location: %#v, %v", locations, err)
	}
	fingerprintJobs := make([]storage.Job, 500)
	for index := range fingerprintJobs {
		assetID := fmt.Sprintf("fingerprint-%03d", index)
		fingerprintJobs[index], _, err = database.CreateJob(ctx, storage.CreateJobParams{LibraryID: library.ID,
			Type: storage.JobTypeGeneratedAsset, IdempotencyKey: "old-" + assetID, MaxAttempts: 1,
			RequestJSON: []byte(fmt.Sprintf(`{"assetId":%q}`, assetID))})
		if err != nil {
			t.Fatalf("create old fingerprint job %d: %v", index, err)
		}
	}
	_, artworkJob, created, err := database.RequestThumbnail(ctx, library.ID, locations[0].BlobID,
		"studio-artwork", storage.ThumbnailParameters{Width: 640, Height: 640, RecipeVersion: "provider-studio-logo-v1"})
	if err != nil || !created {
		t.Fatalf("request studio artwork: %#v, %v, %v", artworkJob, created, err)
	}
	repository := &laneRecoveryRepository{Database: database, fingerprints: fingerprintJobs,
		background: []storage.Job{artworkJob}}
	service, err := jobs.New(repository)
	if err != nil {
		t.Fatalf("create job service: %v", err)
	}
	releaseFingerprints := make(chan struct{})
	service.SetGeneratedAssetRunner(blockingFingerprintAssetRunner{database: database, release: releaseFingerprints})
	t.Cleanup(func() {
		close(releaseFingerprints)
		_ = service.Close()
	})
	if err := service.Recover(ctx); err != nil {
		t.Fatalf("recover jobs: %v", err)
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		artworkJob, err = database.GetJob(ctx, library.ID, artworkJob.ID)
		if err == nil && artworkJob.Status == storage.JobSucceeded {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("artwork remained blocked behind the fingerprint batch: %#v, %v", artworkJob, err)
}

func (unavailableFingerprintRunner) Run(context.Context, string, string) (storage.GeneratedAsset, error) {
	return storage.GeneratedAsset{}, errors.New("test worker unavailable")
}

func (unavailableFingerprintRunner) Capabilities(context.Context) ([]generatedassets.Capability, error) {
	return []generatedassets.Capability{}, nil
}

// The fake runs no hardware: fingerprints decode in software, no playback
// encoder is sensed and capability results are not recorded.
func (unavailableFingerprintRunner) FingerprintHardwareReady(context.Context) bool { return false }

func (unavailableFingerprintRunner) SensedPlaybackEncoder(context.Context) (generatedassets.Capability, bool, error) {
	return generatedassets.Capability{}, false, nil
}

func (unavailableFingerprintRunner) RecordCapabilityResult(string, bool) {}

func TestRecoveryDurablySchedulesMissingLegacyVideoFingerprints(t *testing.T) {
	ctx := context.Background()
	const durationMS int64 = 111_537_141
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "pHash backfill"})
	if err != nil {
		t.Fatal(err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID,
		Name: "Media", Kind: storage.LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: library.ID, SourceID: source.ID,
		RelativePath: "legacy.mp4", SHA256: strings.Repeat("e", 64), Size: 100,
		ModifiedAt: now, ObservedAt: now}}); err != nil {
		t.Fatal(err)
	}
	inspection, err := database.ClaimPendingInspection(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.CompleteInspection(ctx, storage.InspectionResult{BlobID: inspection.BlobID,
		Container: "mp4", VideoCodec: "h264", Width: 1280, Height: 720, DurationMS: durationMS}); err != nil {
		t.Fatal(err)
	}
	targets, err := database.ListMissingFingerprintGenerationTargets(ctx, 10)
	if err != nil || len(targets) != 1 {
		t.Fatalf("missing targets = %#v, %v", targets, err)
	}
	service, err := jobs.New(database)
	if err != nil {
		t.Fatal(err)
	}
	service.SetGeneratedAssetRunner(unavailableFingerprintRunner{})
	t.Cleanup(func() { _ = service.Close() })
	if err := service.Recover(ctx); err != nil {
		t.Fatalf("recover jobs: %v", err)
	}
	asset, _, created, err := database.RequestSeekAsset(ctx, library.ID, inspection.BlobID,
		"verify-recovered-phash", storage.SeekAssetParameters{Kind: storage.SeekAssetFingerprint,
			RenditionID: targets[0].RenditionID, IntervalMS: (durationMS + 9_999) / 10_000})
	if err != nil || created || asset.Type != string(storage.SeekAssetFingerprint) {
		t.Fatalf("recovery did not durably schedule pHash: %#v created=%t err=%v", asset, created, err)
	}
}

func TestRecoveryDurablySchedulesMissingScenePresentationAssetsIncludingLongVideos(t *testing.T) {
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Presentation asset repair"})
	if err != nil {
		t.Fatal(err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID,
		Name: "Media", Kind: storage.LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: library.ID, SourceID: source.ID,
		RelativePath: "imported.mp4", SHA256: strings.Repeat("d", 64), Size: 100,
		ModifiedAt: now, ObservedAt: now}}); err != nil {
		t.Fatal(err)
	}
	inspection, err := database.ClaimPendingInspection(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.CompleteInspection(ctx, storage.InspectionResult{BlobID: inspection.BlobID,
		Container: "mp4", VideoCodec: "h264", Width: 1920, Height: 1080, DurationMS: 48_000_001}); err != nil {
		t.Fatal(err)
	}
	targets, err := database.ListMissingFingerprintGenerationTargets(ctx, 10)
	if err != nil || len(targets) != 1 {
		t.Fatalf("missing rendition target = %#v, %v", targets, err)
	}
	failedPreview, failedPreviewJob, _, err := database.RequestSeekAsset(ctx, library.ID, inspection.BlobID,
		"seed-failed-preview", storage.SeekAssetParameters{Kind: storage.SeekAssetPreview,
			RenditionID: targets[0].RenditionID, Width: 320, Height: 180, DurationMS: 10_000})
	if err != nil {
		t.Fatalf("seed failed preview: %v", err)
	}
	// The preview fails as a worker fails it: its job is claimed, and failed
	// with its asset. A job left queued would race the repair for the
	// preview trickle's one start, and when it took it first, lose the asset
	// to the repair and hold the repair's job for the rest of the hour.
	const fixtureWorker = "fixture-worker"
	if _, err := database.ClaimJob(ctx, failedPreviewJob.ID, fixtureWorker, time.Minute); err != nil {
		t.Fatalf("claim failed preview job: %v", err)
	}
	if _, err := database.ClaimGeneratedAsset(ctx, failedPreview.ID, failedPreviewJob.ID); err != nil {
		t.Fatalf("claim failed preview: %v", err)
	}
	if err := database.StartGeneratedAssetAttempt(ctx, failedPreview.ID, failedPreviewJob.ID,
		"test", "test:software"); err != nil {
		t.Fatalf("start failed preview attempt: %v", err)
	}
	if err := database.FailGeneratedAsset(ctx, failedPreview.ID, failedPreviewJob.ID,
		"generation_failed", "fixture failure"); err != nil {
		t.Fatalf("fail preview fixture: %v", err)
	}
	if _, err := database.FinishJob(ctx, failedPreviewJob.ID, storage.FinishJobParams{WorkerID: fixtureWorker,
		Status: storage.JobFailed, Error: storage.JobError{Code: "generation_failed",
			Message: "fixture failure"}}); err != nil {
		t.Fatalf("fail preview fixture job: %v", err)
	}
	presentationTargets, err := database.ListMissingPresentationAssetTargets(ctx, 10)
	if err != nil || len(presentationTargets) != 1 {
		t.Fatalf("missing presentation target = %#v, %v", presentationTargets, err)
	}
	service, err := jobs.New(database)
	if err != nil {
		t.Fatal(err)
	}
	service.SetGeneratedAssetRunner(successfulAssetRunner{database: database})
	t.Cleanup(func() { _ = service.Close() })
	if err := service.Recover(ctx); err != nil {
		t.Fatalf("recover jobs: %v", err)
	}
	recipe, err := database.ResolveArtworkRecipe(ctx, library.ID, storage.ArtworkTargetScene,
		presentationTargets[0].SceneID, string(storage.ArtworkRoleCover))
	if err != nil {
		t.Fatalf("resolve repaired scene cover recipe: %v", err)
	}
	thumbnail, _, created, err := database.RequestThumbnail(ctx, library.ID, inspection.BlobID,
		"verify-recovered-thumbnail", jobs.AutomaticSceneCoverParameters(recipe))
	if err != nil || created || thumbnail.Type != "thumbnail" {
		t.Fatalf("recovery did not durably schedule thumbnail: %#v created=%t err=%v", thumbnail, created, err)
	}
	artwork, err := database.GetArtwork(ctx, library.ID, storage.ArtworkTargetScene,
		presentationTargets[0].SceneID, string(storage.ArtworkRoleCover))
	if err != nil || artwork.AssetID != thumbnail.ID {
		t.Fatalf("recovery did not bind canonical scene artwork: %#v err=%v", artwork, err)
	}
	preview, _, created, err := database.RequestSeekAsset(ctx, library.ID, inspection.BlobID,
		"verify-recovered-preview", storage.SeekAssetParameters{Kind: storage.SeekAssetPreview,
			RenditionID: targets[0].RenditionID, Width: 320, Height: 180, StartMS: 0, DurationMS: 10_000})
	if err != nil || created || preview.Type != string(storage.SeekAssetPreview) || preview.ID != failedPreview.ID {
		t.Fatalf("recovery did not durably schedule preview: %#v created=%t err=%v", preview, created, err)
	}
	previewDeadline := time.Now().Add(2 * time.Second)
	for preview.Status != string(storage.GeneratedAssetReady) {
		if time.Now().After(previewDeadline) {
			t.Fatalf("failed preview repair did not complete: %#v", preview)
		}
		time.Sleep(10 * time.Millisecond)
		preview, err = database.GetGeneratedAsset(ctx, library.ID, preview.ID)
		if err != nil {
			t.Fatalf("read repaired preview: %v", err)
		}
	}
	sprite, _, created, err := database.RequestSeekAsset(ctx, library.ID, inspection.BlobID,
		"verify-recovered-sprite", storage.SeekAssetParameters{Kind: storage.SeekAssetSprite,
			RenditionID: targets[0].RenditionID, Width: 160, Height: 90, IntervalMS: 120_001, Columns: 20, Rows: 20})
	if err != nil || created || sprite.Type != string(storage.SeekAssetSprite) {
		t.Fatalf("recovery did not durably schedule seek sprite: %#v created=%t err=%v", sprite, created, err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		current, getErr := database.GetGeneratedAsset(ctx, library.ID, sprite.ID)
		if getErr == nil && current.Status == string(storage.GeneratedAssetReady) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("seek sprite did not become ready: %#v, %v", current, getErr)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := service.Recover(ctx); err != nil {
		t.Fatalf("recover dependent seek manifest: %v", err)
	}
	vtt, _, created, err := database.RequestSeekAsset(ctx, library.ID, inspection.BlobID,
		"verify-recovered-vtt", storage.SeekAssetParameters{Kind: storage.SeekAssetVTT,
			RenditionID: targets[0].RenditionID, SpriteAssetID: sprite.ID})
	if err != nil || created || vtt.Type != string(storage.SeekAssetVTT) {
		t.Fatalf("recovery did not durably schedule seek manifest: %#v created=%t err=%v", vtt, created, err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for {
		remaining, listErr := database.ListMissingPresentationAssetTargets(ctx, 10)
		if listErr == nil && len(remaining) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("presentation repair did not converge: %#v, %v", remaining, listErr)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestRecoveryCreatesPlayablePresentationAssetsWithVelvetBackend(t *testing.T) {
	ffmpegPath, ffmpegErr := exec.LookPath("ffmpeg")
	ffprobePath, ffprobeErr := exec.LookPath("ffprobe")
	if ffmpegErr != nil || ffprobeErr != nil {
		t.Skip("FFmpeg and FFprobe are required for the presentation repair integration test")
	}
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Real presentation repair"})
	if err != nil {
		t.Fatal(err)
	}
	mediaRoot := t.TempDir()
	input := filepath.Join(mediaRoot, "fixture.mp4")
	create := exec.Command(ffmpegPath, "-nostdin", "-v", "error", "-f", "lavfi", "-i",
		"testsrc=size=640x360:rate=5", "-t", "12", "-c:v", "libx264", "-pix_fmt", "yuv420p", "-y", input)
	if output, err := create.CombinedOutput(); err != nil {
		t.Fatalf("create real presentation fixture: %v: %s", err, output)
	}
	bytes, err := os.ReadFile(input)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(bytes)
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID,
		Name: "Media", Kind: storage.LibrarySourceKindFilesystem, Locator: mediaRoot, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: library.ID, SourceID: source.ID,
		RelativePath: "fixture.mp4", SHA256: hex.EncodeToString(digest[:]), Size: int64(len(bytes)),
		ModifiedAt: now, ObservedAt: now}}); err != nil {
		t.Fatal(err)
	}
	inspection, err := database.ClaimPendingInspection(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.CompleteInspection(ctx, storage.InspectionResult{BlobID: inspection.BlobID,
		Container: "mp4", VideoCodec: "h264", Width: 640, Height: 360, DurationMS: 12_000}); err != nil {
		t.Fatal(err)
	}
	generatedRoot := t.TempDir()
	runner := generatedassets.New(database, generatedassets.Config{FFmpegPath: ffmpegPath, FFprobePath: ffprobePath,
		PersistentRoot: generatedRoot, RuntimeRoot: t.TempDir(), Timeout: 30 * time.Second})
	service, err := jobs.New(database)
	if err != nil {
		t.Fatal(err)
	}
	service.SetGeneratedAssetRunner(runner)
	t.Cleanup(func() { _ = service.Close() })
	targets, err := database.ListMissingFingerprintGenerationTargets(ctx, 10)
	if err != nil || len(targets) != 1 {
		t.Fatalf("resolve real rendition: %#v, %v", targets, err)
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		if err := service.Recover(ctx); err != nil {
			t.Fatalf("recover real presentation assets: %v", err)
		}
		remaining, listErr := database.ListMissingPresentationAssetTargets(ctx, 10)
		if listErr == nil && len(remaining) == 0 {
			assets, assetsErr := database.ListRenditionSeekAssets(ctx, library.ID, targets[0].RenditionID)
			ready := map[string]bool{}
			for _, asset := range assets {
				ready[asset.Type] = asset.Status == string(storage.GeneratedAssetReady)
			}
			if assetsErr == nil && ready[string(storage.SeekAssetPreview)] &&
				ready[string(storage.SeekAssetSprite)] && ready[string(storage.SeekAssetVTT)] {
				break
			}
		}
		if time.Now().After(deadline) {
			assets, _ := database.ListRenditionSeekAssets(ctx, library.ID, targets[0].RenditionID)
			t.Fatalf("real presentation repair did not converge: %#v, %v assets=%#v", remaining, listErr, assets)
		}
		time.Sleep(100 * time.Millisecond)
	}
	seekAssets, err := database.ListRenditionSeekAssets(ctx, library.ID, targets[0].RenditionID)
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, asset := range seekAssets {
		if asset.Status != string(storage.GeneratedAssetReady) {
			continue
		}
		content, err := database.ResolveGeneratedAssetContent(ctx, library.ID, asset.ID)
		if err != nil {
			t.Fatalf("resolve real %s content: %v", asset.Type, err)
		}
		info, err := os.Stat(filepath.Join(generatedRoot, filepath.FromSlash(content.StorageKey)))
		if err != nil || info.Size() == 0 {
			t.Fatalf("real %s output is missing: %#v, %v", asset.Type, content, err)
		}
		found[asset.Type] = true
	}
	for _, kind := range []string{string(storage.SeekAssetPreview), string(storage.SeekAssetSprite), string(storage.SeekAssetVTT)} {
		if !found[kind] {
			t.Fatalf("Velvet backend did not create ready %s content: %#v", kind, found)
		}
	}
}

func TestExtensionTaskIdempotencyIsScopedToTheOwningExtension(t *testing.T) {
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Extension jobs"})
	if err != nil {
		t.Fatal(err)
	}
	service, err := jobs.New(database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.Close() })
	start := func(extensionID string) (storage.Job, bool, error) {
		return service.StartExtensionTask(ctx, library.ID, jobs.StartExtensionTaskParams{
			ExtensionID: extensionID, TaskName: "analyze", IdempotencyKey: "same-natural-key",
			Payload: json.RawMessage(`{"imageId":"image-1"}`), ActorSubject: "system", ActorRole: "system"})
	}
	first, firstCreated, err := start("app.velvetproject.people-identification")
	if err != nil || !firstCreated {
		t.Fatalf("start first extension: %#v created=%t err=%v", first, firstCreated, err)
	}
	second, secondCreated, err := start("app.velvetproject.another-extension")
	if err != nil || !secondCreated || second.ID == first.ID || second.IdempotencyKey == first.IdempotencyKey {
		t.Fatalf("cross-extension key collided: first=%#v second=%#v created=%t err=%v",
			first, second, secondCreated, err)
	}
	replayed, replayCreated, err := start("app.velvetproject.people-identification")
	if err != nil || replayCreated || replayed.ID != first.ID {
		t.Fatalf("same-extension replay was not idempotent: %#v created=%t err=%v", replayed, replayCreated, err)
	}
}

func (runner *metadataRunnerStub) Run(_ context.Context, providerID, entityID, actor string) (metadataservice.RunResult, error) {
	runner.providerID, runner.entityID, runner.actor = providerID, entityID, actor
	return metadataservice.RunResult{ProviderID: providerID, EntityID: entityID, ClaimCount: 3,
		Attempts: 1, ImportedImageCount: 2, CompletedAt: time.Now().UTC()}, nil
}

func (runner *metadataRunnerStub) RunWithIDOptions(ctx context.Context, providerID, entityID, actor, _ string,
	options metadataservice.RunOptions) (metadataservice.RunResult, error) {
	runner.options = options
	return runner.Run(ctx, providerID, entityID, actor)
}

// ProviderPluginReady reports every provider ready, as one without a plugin is.
func (*metadataRunnerStub) ProviderPluginReady(context.Context, string, string) (bool, error) {
	return true, nil
}

func TestMetadataProviderRunsAsDurableRecoverableJob(t *testing.T) {
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatalf("open metadata job database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Metadata job library"})
	if err != nil {
		t.Fatalf("create metadata job library: %v", err)
	}
	runner := &metadataRunnerStub{}
	service, err := jobs.New(database)
	if err != nil {
		t.Fatalf("create metadata job service: %v", err)
	}
	service.SetMetadataProviderRunner(runner)
	t.Cleanup(func() { _ = service.Close() })
	job, created, err := service.StartMetadataProvider(ctx, library.ID, jobs.StartMetadataProviderParams{
		ProviderID: "provider-1", EntityID: "entity-1", Actor: "admin", IdempotencyKey: "metadata-1",
		ExternalID: "remote-entity-1"})
	if err != nil || !created {
		t.Fatalf("start metadata provider job: created=%t, err=%v", created, err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		job, err = database.GetJob(ctx, library.ID, job.ID)
		if err == nil && job.Status == storage.JobSucceeded {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err != nil || job.Status != storage.JobSucceeded || runner.providerID != "provider-1" ||
		runner.entityID != "entity-1" || runner.actor != "admin" || runner.options.ExternalID != "remote-entity-1" {
		t.Fatalf("metadata provider job did not complete durably: %#v, %#v, %v", job, runner, err)
	}
	if len(job.Subtasks) != 1 || job.Subtasks[0].Status != storage.JobSucceeded {
		t.Fatalf("metadata provider subtask did not complete: %#v", job.Subtasks)
	}
	reused, created, err := service.StartMetadataProvider(ctx, library.ID, jobs.StartMetadataProviderParams{
		ProviderID: "provider-1", EntityID: "entity-1", Actor: "admin", IdempotencyKey: "metadata-1",
		ExternalID: "remote-entity-1"})
	if err != nil || created || reused.ID != job.ID {
		t.Fatalf("metadata idempotency did not return original job: %#v, %t, %v", reused, created, err)
	}
}

func TestExpectedMetadataProviderOutcomesCompleteWithoutFailedJobs(t *testing.T) {
	tests := []struct {
		name, code, outcome string
		cause               error
	}{
		{name: "no provider match", code: "no_match", outcome: "no_match", cause: metadataservice.ErrAmbiguousMatch},
		{name: "ambiguous match", code: "match_review_required", outcome: "review_required", cause: metadataservice.ErrAmbiguousMatch},
		{name: "claims rejected", code: "claim_rejected", outcome: "claims_rejected", cause: storage.ErrMetadataProviderInvalid},
		{name: "match rejected", code: "match_rejected_by_operator", outcome: "match_rejected", cause: metadataservice.ErrAmbiguousMatch},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = database.Close() })
			library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Metadata outcomes"})
			if err != nil {
				t.Fatal(err)
			}
			service, err := jobs.New(database)
			if err != nil {
				t.Fatal(err)
			}
			service.SetMetadataProviderRunner(&outcomeMetadataRunner{code: test.code, cause: test.cause})
			t.Cleanup(func() { _ = service.Close() })
			job, created, err := service.StartMetadataProvider(ctx, library.ID, jobs.StartMetadataProviderParams{
				ProviderID: "provider-1", EntityID: "scene-1", Actor: "system:metadata-refresh",
				IdempotencyKey: "metadata-outcome-" + test.outcome,
			})
			if err != nil || !created {
				t.Fatalf("start metadata outcome: created=%t err=%v", created, err)
			}
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				job, err = database.GetJob(ctx, library.ID, job.ID)
				if err == nil && (job.Status == storage.JobSucceeded || job.Status == storage.JobFailed) {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
			var result struct {
				Outcome string `json:"outcome"`
			}
			if err := json.Unmarshal(job.ResultJSON, &result); err != nil {
				t.Fatalf("decode metadata outcome: %v, result=%s", err, job.ResultJSON)
			}
			if job.Status != storage.JobSucceeded || result.Outcome != test.outcome || job.Error.Code != "" {
				t.Fatalf("metadata outcome became a failure: job=%#v outcome=%#v", job, result)
			}
		})
	}
}

func TestInvalidMetadataProviderResultRemainsFailed(t *testing.T) {
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Invalid metadata"})
	if err != nil {
		t.Fatal(err)
	}
	service, err := jobs.New(database)
	if err != nil {
		t.Fatal(err)
	}
	service.SetMetadataProviderRunner(&outcomeMetadataRunner{code: "invalid_result", cause: metadataservice.ErrInvalidResult})
	t.Cleanup(func() { _ = service.Close() })
	job, created, err := service.StartMetadataProvider(ctx, library.ID, jobs.StartMetadataProviderParams{
		ProviderID: "provider-1", EntityID: "scene-1", Actor: "system:metadata-refresh",
		IdempotencyKey: "metadata-invalid-result",
	})
	if err != nil || !created {
		t.Fatalf("start invalid metadata result: created=%t err=%v", created, err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		job, err = database.GetJob(ctx, library.ID, job.ID)
		if err == nil && job.Status == storage.JobFailed {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err != nil || job.Status != storage.JobFailed || job.Error.Code != "invalid_result" {
		t.Fatalf("invalid provider result was hidden as a successful outcome: %#v, %v", job, err)
	}
}

func TestInteractiveMetadataMatchDoesNotWaitForBackgroundRefresh(t *testing.T) {
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Metadata priority"})
	if err != nil {
		t.Fatal(err)
	}
	runner := &prioritizedMetadataRunner{backgroundEntered: make(chan struct{}, 1), backgroundRelease: make(chan struct{})}
	service, err := jobs.New(database)
	if err != nil {
		t.Fatal(err)
	}
	service.SetMetadataProviderRunner(runner)
	t.Cleanup(func() { close(runner.backgroundRelease); _ = service.Close() })
	_, created, err := service.StartMetadataProvider(ctx, library.ID, jobs.StartMetadataProviderParams{
		ProviderID: "provider-1", EntityID: "background-1", Actor: "system:metadata-refresh",
		IdempotencyKey: "background-refresh"})
	if err != nil || !created {
		t.Fatalf("start background refresh: created=%t err=%v", created, err)
	}
	select {
	case <-runner.backgroundEntered:
	case <-time.After(time.Second):
		t.Fatal("background metadata refresh did not start")
	}
	interactive, created, err := service.StartMetadataProvider(ctx, library.ID, jobs.StartMetadataProviderParams{
		ProviderID: "provider-1", EntityID: "studio-1", Actor: "admin", SearchQuery: "AZQ Girlfriends",
		IdempotencyKey: "interactive-search"})
	if err != nil || !created {
		t.Fatalf("start interactive match: created=%t err=%v", created, err)
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		interactive, err = database.GetJob(ctx, library.ID, interactive.ID)
		if err == nil && interactive.Status == storage.JobSucceeded {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("interactive match was starved by background work: %#v, %v", interactive, err)
}

func TestMetadataProviderTransientFailureRetriesWithoutAnotherScan(t *testing.T) {
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Metadata retry"})
	if err != nil {
		t.Fatal(err)
	}
	runner := &retryingMetadataRunner{}
	service, err := jobs.New(database)
	if err != nil {
		t.Fatal(err)
	}
	service.SetMetadataProviderRunner(runner)
	t.Cleanup(func() { _ = service.Close() })
	job, created, err := service.StartMetadataProvider(ctx, library.ID, jobs.StartMetadataProviderParams{
		ProviderID: "provider-retry", EntityID: "scene-retry", Actor: "system:metadata-discovery",
		IdempotencyKey: "metadata-retry"})
	if err != nil || !created {
		t.Fatalf("start metadata retry job: created=%t err=%v", created, err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		job, err = database.GetJob(ctx, library.ID, job.ID)
		if err == nil && job.Status == storage.JobSucceeded {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err != nil || job.Status != storage.JobSucceeded || job.Attempt != 2 || runner.calls != 2 {
		t.Fatalf("metadata retry did not converge: job=%#v calls=%d err=%v", job, runner.calls, err)
	}
}

func TestRecoverySchedulesScannerSceneDiscoveryExactlyOnce(t *testing.T) {
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Scanner discovery"})
	if err != nil {
		t.Fatal(err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID,
		Name: "Media", Kind: storage.LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	provider, err := database.CreateMetadataProviderWithCredential(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "stashdb", Name: "StashDB", Version: "stash-box-v1",
		Adapter: storage.MetadataProviderAdapterStashBox, ContentProfile: storage.MetadataContentProfileAdult,
		Endpoint: "https://stashdb.org/graphql", AllowedFields: []string{"external_alias", "title"},
		RequestBudget: 25}, "nonce", "ciphertext", "operator", true)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: library.ID, SourceID: source.ID,
		RelativePath: "scene.mp4", SHA256: strings.Repeat("7", 64), Size: 20,
		ModifiedAt: now, ObservedAt: now}}); err != nil {
		t.Fatal(err)
	}
	work, err := database.ClaimPendingInspection(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.CompleteInspection(ctx, storage.InspectionResult{BlobID: work.BlobID,
		Container: "mp4", VideoCodec: "h264", Width: 1920, Height: 1080, DurationMS: 60_000}); err != nil {
		t.Fatal(err)
	}
	scenes, err := database.ListScenes(ctx, library.ID)
	if err != nil || len(scenes) != 1 {
		t.Fatalf("scanner scenes = %#v, %v", scenes, err)
	}
	runner := &metadataRunnerStub{}
	service, err := jobs.New(database)
	if err != nil {
		t.Fatal(err)
	}
	service.SetMetadataProviderRunner(runner)
	t.Cleanup(func() { _ = service.Close() })
	if err := service.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if err := service.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	firstKey := ""
	var listed []storage.Job
	var listErr error
	for time.Now().Before(deadline) {
		listed, listErr = database.ListJobs(ctx, storage.ListJobsParams{LibraryID: library.ID,
			Type: storage.JobTypeMetadataProvider, Limit: 100})
		if listErr == nil && len(listed) == 1 && listed[0].Status == storage.JobSucceeded {
			if !strings.HasPrefix(listed[0].IdempotencyKey, "stash-migration-discovery-"+provider.ID+"-"+scenes[0].ID+"-") {
				t.Fatalf("stable discovery identity = %q", listed[0].IdempotencyKey)
			}
			firstKey = listed[0].IdempotencyKey
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if firstKey == "" {
		listed, listErr := database.ListJobs(ctx, storage.ListJobsParams{LibraryID: library.ID,
			Type: storage.JobTypeMetadataProvider, Limit: 100})
		t.Fatalf("scanner discovery did not converge exactly once: %#v, %v", listed, listErr)
	}
	// A policy change searches existing scenes only when the operator asks;
	// here the operator turns fingerprints on and asks.
	if _, err := database.UpdateMetadataProviderPolicy(ctx, provider.ID, storage.UpdateMetadataProviderPolicyParams{
		OutboundEnabled: true, IncludeFingerprints: true, RefreshIntervalHours: 24,
		ContentProfile: storage.MetadataContentProfileAdult, SearchExisting: true,
	}, "operator"); err != nil {
		t.Fatal(err)
	}
	if err := service.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	// Discovery matches by oshash at once rather than waiting for the pHash.
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		listed, listErr = database.ListJobs(ctx, storage.ListJobsParams{LibraryID: library.ID,
			Type: storage.JobTypeMetadataProvider, Limit: 100})
		if listErr == nil && len(listed) == 2 && listed[0].Status == storage.JobSucceeded {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if listErr != nil || len(listed) != 2 {
		t.Fatalf("fingerprint policy did not run discovery immediately: %#v, %v", listed, listErr)
	}
	if err := database.UpsertMediaFingerprints(ctx, work.BlobID, []storage.MediaFingerprintInput{{
		Algorithm: storage.FingerprintStashVideoPHash, AlgorithmVersion: storage.FingerprintPHashVersion,
		Value: "0123456789abcdef", DurationMS: 60_000,
	}}); err != nil {
		t.Fatalf("complete scene fingerprint: %v", err)
	}
	if err := service.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		listed, listErr = database.ListJobs(ctx, storage.ListJobsParams{LibraryID: library.ID,
			Type: storage.JobTypeMetadataProvider, Limit: 100})
		if listErr == nil && len(listed) == 3 && listed[0].Status == storage.JobSucceeded {
			if listed[0].IdempotencyKey == firstKey {
				t.Fatalf("fingerprint policy change reused completed discovery identity: %q", firstKey)
			}
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	listed, listErr = database.ListJobs(ctx, storage.ListJobsParams{LibraryID: library.ID,
		Type: storage.JobTypeMetadataProvider, Limit: 100})
	t.Fatalf("fingerprint arrival did not requeue discovery: %#v, %v", listed, listErr)
}

func TestOutboundMetadataCannotConsumeLocalJobCapacity(t *testing.T) {
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Local priority"})
	if err != nil {
		t.Fatal(err)
	}
	runner := &blockingMetadataRunner{entered: make(chan struct{}, 1), release: make(chan struct{})}
	service, err := jobs.New(database)
	if err != nil {
		t.Fatal(err)
	}
	service.SetMetadataProviderRunner(runner)
	t.Cleanup(func() { close(runner.release); _ = service.Close() })
	for index := range 4 {
		if _, created, err := service.StartMetadataProvider(ctx, library.ID, jobs.StartMetadataProviderParams{
			ProviderID: fmt.Sprintf("provider-%d", index), EntityID: fmt.Sprintf("scene-%d", index), Actor: "system",
			IdempotencyKey: fmt.Sprintf("metadata-block-%d", index)}); err != nil || !created {
			t.Fatalf("start blocked metadata job %d: created=%t err=%v", index, created, err)
		}
	}
	select {
	case <-runner.entered:
	case <-time.After(time.Second):
		t.Fatal("metadata worker did not start")
	}
	local, created, err := service.StartSynthetic(ctx, library.ID, jobs.StartSyntheticParams{IdempotencyKey: "local-priority"})
	if err != nil || !created {
		t.Fatalf("start local job: created=%t err=%v", created, err)
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		local, err = database.GetJob(ctx, library.ID, local.ID)
		if err == nil && local.Status == storage.JobSucceeded {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err != nil || local.Status != storage.JobSucceeded {
		t.Fatalf("local work was blocked by outbound metadata: %#v err=%v", local, err)
	}
}

type retryingThumbnailGenerator struct {
	mutex sync.Mutex
	calls int
}

func (generator *retryingThumbnailGenerator) Generate(_ context.Context, _, output string, _ generatedassets.GenerateThumbnailParams) error {
	generator.mutex.Lock()
	defer generator.mutex.Unlock()
	generator.calls++
	if generator.calls < 3 {
		return errors.New("transient encoder failure")
	}
	file, err := os.Create(output)
	if err != nil {
		return err
	}
	err = jpeg.Encode(file, image.NewRGBA(image.Rect(0, 0, 2, 2)), &jpeg.Options{Quality: 80})
	closeErr := file.Close()
	if err != nil {
		return err
	}
	return closeErr
}

func TestUnavailableGeneratedAssetRunnerFailsBothAssetAndJob(t *testing.T) {
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatalf("open generated asset database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Unavailable generated worker"})
	if err != nil {
		t.Fatalf("create library: %v", err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID,
		Name: "Unavailable worker media", Kind: storage.LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatalf("create source: %v", err)
	}
	digest := sha256.Sum256([]byte("unavailable runner media"))
	now := time.Now().UTC()
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: library.ID, SourceID: source.ID,
		RelativePath: "scene.mp4", SHA256: hex.EncodeToString(digest[:]), Size: 24, ModifiedAt: now, ObservedAt: now}}); err != nil {
		t.Fatalf("record source: %v", err)
	}
	locations, err := database.ListFileLocations(ctx, library.ID)
	if err != nil || len(locations) != 1 {
		t.Fatalf("list source: %#v, %v", locations, err)
	}
	service, err := jobs.New(database)
	if err != nil {
		t.Fatalf("create job service: %v", err)
	}
	t.Cleanup(func() { _ = service.Close() })
	asset, job, created, err := service.StartThumbnail(ctx, library.ID, jobs.StartThumbnailParams{BlobID: locations[0].BlobID,
		IdempotencyKey: "missing-runner", Width: 640, Height: 360})
	if err != nil || !created {
		t.Fatalf("queue thumbnail: %#v, %#v, %v, %v", asset, job, created, err)
	}
	// The asset fails first, then its job: two writes, which a concurrent
	// reader can see one at a time.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		asset, err = database.GetGeneratedAsset(ctx, library.ID, asset.ID)
		if err == nil && asset.Status == string(storage.GeneratedAssetFailed) {
			if job, err = database.GetJob(ctx, library.ID, job.ID); err == nil && job.Status == storage.JobFailed {
				break
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	job, err = database.GetJob(ctx, library.ID, job.ID)
	if err != nil || asset.Status != string(storage.GeneratedAssetFailed) || asset.Error.Code != "generated_asset_unavailable" ||
		job.Status != storage.JobFailed {
		t.Fatalf("runner failure stranded asset/job: %#v, %#v, %v", asset, job, err)
	}
}

func TestStartThumbnailRelaunchesAnExistingQueuedAsset(t *testing.T) {
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Queued thumbnail"})
	if err != nil {
		t.Fatal(err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID,
		Name: "Queued thumbnail media", Kind: storage.LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte("queued thumbnail media"))
	now := time.Now().UTC()
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: library.ID, SourceID: source.ID,
		RelativePath: "portrait.jpg", SHA256: hex.EncodeToString(digest[:]), Size: 24, ModifiedAt: now, ObservedAt: now}}); err != nil {
		t.Fatal(err)
	}
	locations, err := database.ListFileLocations(ctx, library.ID)
	if err != nil || len(locations) != 1 {
		t.Fatalf("list thumbnail source: %#v, %v", locations, err)
	}
	_, queued, created, err := database.RequestThumbnail(ctx, library.ID, locations[0].BlobID,
		"queued-before-service", storage.ThumbnailParameters{Width: 640, Height: 640})
	if err != nil || !created {
		t.Fatalf("seed queued thumbnail: %#v created=%t err=%v", queued, created, err)
	}
	service, err := jobs.New(database)
	if err != nil {
		t.Fatal(err)
	}
	service.SetGeneratedAssetRunner(successfulAssetRunner{database: database})
	t.Cleanup(func() { _ = service.Close() })
	_, relaunched, created, err := service.StartThumbnail(ctx, library.ID, jobs.StartThumbnailParams{
		BlobID: locations[0].BlobID, IdempotencyKey: "interactive-retry", Width: 640, Height: 640})
	if err != nil || created || relaunched.ID != queued.ID {
		t.Fatalf("reuse queued thumbnail: %#v created=%t err=%v", relaunched, created, err)
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		relaunched, err = database.GetJob(ctx, library.ID, queued.ID)
		if err == nil && relaunched.Status == storage.JobSucceeded {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("existing queued thumbnail was not relaunched: %#v, %v", relaunched, err)
}

func TestGeneratedAssetRetriesSameJobAndPreservesAttempts(t *testing.T) {
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatalf("open generated asset database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Retry generated worker"})
	if err != nil {
		t.Fatalf("create library: %v", err)
	}
	mediaRoot := t.TempDir()
	if err := os.WriteFile(filepath.Join(mediaRoot, "scene.mp4"), []byte("media"), 0o600); err != nil {
		t.Fatalf("write media fixture: %v", err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID,
		Name: "Retry media", Kind: storage.LibrarySourceKindFilesystem, Locator: mediaRoot, Enabled: true})
	if err != nil {
		t.Fatalf("create source: %v", err)
	}
	digest := sha256.Sum256([]byte("media"))
	now := time.Now().UTC()
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: library.ID, SourceID: source.ID,
		RelativePath: "scene.mp4", SHA256: hex.EncodeToString(digest[:]), Size: 5, ModifiedAt: now, ObservedAt: now}}); err != nil {
		t.Fatalf("record source: %v", err)
	}
	locations, _ := database.ListFileLocations(ctx, library.ID)
	service, err := jobs.New(database)
	if err != nil {
		t.Fatalf("create job service: %v", err)
	}
	generator := &retryingThumbnailGenerator{}
	service.SetGeneratedAssetRunner(generatedassets.NewWithGenerator(database,
		generatedassets.Config{PersistentRoot: t.TempDir(), Timeout: time.Second}, generator))
	t.Cleanup(func() { _ = service.Close() })
	asset, job, created, err := service.StartThumbnail(ctx, library.ID, jobs.StartThumbnailParams{BlobID: locations[0].BlobID,
		IdempotencyKey: "retry-runner", Width: 320, Height: 180})
	if err != nil || !created {
		t.Fatalf("start retrying thumbnail: %#v, %#v, %v, %v", asset, job, created, err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		job, err = database.GetJob(ctx, library.ID, job.ID)
		if err == nil && job.Status == storage.JobSucceeded {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	asset, assetErr := database.GetGeneratedAsset(ctx, library.ID, asset.ID)
	attempts, attemptsErr := database.ListGeneratedAssetAttempts(ctx, library.ID, asset.ID)
	if err != nil || assetErr != nil || attemptsErr != nil || job.Status != storage.JobSucceeded || job.Attempt != 3 ||
		asset.Status != string(storage.GeneratedAssetReady) || len(attempts) != 3 || attempts[0].Status != "failed" ||
		attempts[1].Status != "failed" || attempts[2].Status != string(storage.GeneratedAssetReady) {
		t.Fatalf("automatic retry history mismatch: asset=%#v job=%#v attempts=%#v errors=%v/%v/%v", asset, job, attempts, err, assetErr, attemptsErr)
	}
}

type blockingProgressRepository struct {
	*storage.Database
	started chan struct{}
	once    sync.Once
}

type blockingAssistedRepository struct {
	*storage.Database
	started chan struct{}
	once    sync.Once
}

type blockingGeneratedAssetSubtaskRepository struct {
	*storage.Database
	started chan struct{}
	once    sync.Once
}

func (repository *blockingGeneratedAssetSubtaskRepository) UpsertJobSubtask(
	ctx context.Context,
	_ string,
	_ storage.UpsertJobSubtaskParams,
) (storage.JobSubtask, error) {
	repository.once.Do(func() { close(repository.started) })
	<-ctx.Done()
	return storage.JobSubtask{}, ctx.Err()
}

func TestCancellationBetweenJobAndAssetClaimDoesNotStrandPendingAsset(t *testing.T) {
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatalf("open generated asset database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Preclaim cancellation"})
	if err != nil {
		t.Fatalf("create library: %v", err)
	}
	mediaRoot := t.TempDir()
	if err := os.WriteFile(filepath.Join(mediaRoot, "scene.mp4"), []byte("media"), 0o600); err != nil {
		t.Fatalf("write media fixture: %v", err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID,
		Name: "Cancellation media", Kind: storage.LibrarySourceKindFilesystem, Locator: mediaRoot, Enabled: true})
	if err != nil {
		t.Fatalf("create source: %v", err)
	}
	digest := sha256.Sum256([]byte("preclaim cancellation media"))
	now := time.Now().UTC()
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: library.ID, SourceID: source.ID,
		RelativePath: "scene.mp4", SHA256: hex.EncodeToString(digest[:]), Size: 5, ModifiedAt: now, ObservedAt: now}}); err != nil {
		t.Fatalf("record source: %v", err)
	}
	locations, _ := database.ListFileLocations(ctx, library.ID)
	repository := &blockingGeneratedAssetSubtaskRepository{Database: database, started: make(chan struct{})}
	service, err := jobs.New(repository)
	if err != nil {
		t.Fatalf("create job service: %v", err)
	}
	service.SetGeneratedAssetRunner(generatedassets.NewWithGenerator(database,
		generatedassets.Config{PersistentRoot: t.TempDir(), Timeout: time.Second}, &retryingThumbnailGenerator{}))
	t.Cleanup(func() { _ = service.Close() })
	asset, job, _, err := service.StartThumbnail(ctx, library.ID, jobs.StartThumbnailParams{BlobID: locations[0].BlobID,
		IdempotencyKey: "preclaim-cancel", Width: 320, Height: 180})
	if err != nil {
		t.Fatalf("start thumbnail: %v", err)
	}
	select {
	case <-repository.started:
	case <-time.After(time.Second):
		t.Fatal("generated asset job did not reach preclaim boundary")
	}
	if _, err := service.Cancel(ctx, library.ID, job.ID); err != nil {
		t.Fatalf("cancel generated asset job: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		job, _ = database.GetJob(ctx, library.ID, job.ID)
		asset, _ = database.GetGeneratedAsset(ctx, library.ID, asset.ID)
		if job.Status == storage.JobCancelled && asset.Status == string(storage.GeneratedAssetFailed) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if job.Status != storage.JobCancelled || asset.Status != string(storage.GeneratedAssetFailed) || asset.Error.Code != "cancelled" {
		t.Fatalf("preclaim cancellation stranded state: asset=%#v job=%#v", asset, job)
	}
}

func (repository *blockingAssistedRepository) ApplyAssistedPreview(
	ctx context.Context,
	_ string,
	_ string,
	_ string,
) (storage.AssistedApplyResult, error) {
	repository.once.Do(func() { close(repository.started) })
	<-ctx.Done()
	return storage.AssistedApplyResult{}, ctx.Err()
}

func (repository *blockingProgressRepository) UpdateJobProgress(
	ctx context.Context,
	jobID string,
	params storage.UpdateJobProgressParams,
	leaseDuration time.Duration,
) (storage.Job, error) {
	repository.once.Do(func() { close(repository.started) })
	<-ctx.Done()
	return storage.Job{}, ctx.Err()
}

func TestServiceResumesQueuedSyntheticJobAfterRestart(t *testing.T) {
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatalf("open job service database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Job service library"})
	if err != nil {
		t.Fatalf("create job service library: %v", err)
	}
	queued, _, err := database.CreateJob(ctx, storage.CreateJobParams{LibraryID: library.ID,
		Type: storage.JobTypeSyntheticMedia, IdempotencyKey: "resume-1", MaxAttempts: 3,
		ProgressTotal: 2, ProgressUnit: "steps"})
	if err != nil {
		t.Fatalf("create queued job before restart: %v", err)
	}
	service, err := jobs.New(database)
	if err != nil {
		t.Fatalf("create restarted job service: %v", err)
	}
	if err := service.Recover(ctx); err != nil {
		t.Fatalf("recover queued job: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	var terminal storage.Job
	for time.Now().Before(deadline) {
		terminal, err = database.GetJob(ctx, library.ID, queued.ID)
		if err == nil && terminal.Status == storage.JobSucceeded {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err != nil || terminal.Status != storage.JobSucceeded || terminal.Attempt != 1 || len(terminal.Subtasks) != 2 {
		t.Fatalf("recovered job did not finish once: %#v, %v", terminal, err)
	}
	if err := service.Close(); err != nil {
		t.Fatalf("close recovered job service: %v", err)
	}
	events, err := database.ListJobEvents(ctx, library.ID, queued.ID, 0, 20)
	if err != nil || events[len(events)-1].Status != storage.JobSucceeded {
		t.Fatalf("recovered job terminal event missing: %#v, %v", events, err)
	}
}

func TestServiceCloseLeavesRunningJobRecoverableInsteadOfCancellingIt(t *testing.T) {
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatalf("open job service database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Close recovery library"})
	if err != nil {
		t.Fatalf("create close recovery library: %v", err)
	}
	repository := &blockingProgressRepository{Database: database, started: make(chan struct{})}
	service, err := jobs.New(repository)
	if err != nil {
		t.Fatalf("create job service: %v", err)
	}
	job, created, err := service.StartSynthetic(ctx, library.ID, jobs.StartSyntheticParams{IdempotencyKey: "close-recovery-1"})
	if err != nil || !created {
		t.Fatalf("start synthetic job: created=%t, err=%v", created, err)
	}
	select {
	case <-repository.started:
	case <-time.After(2 * time.Second):
		t.Fatal("synthetic job did not reach progress update")
	}
	if err := service.Close(); err != nil {
		t.Fatalf("close job service: %v", err)
	}
	running, err := database.GetJob(ctx, library.ID, job.ID)
	if err != nil {
		t.Fatalf("read job after service close: %v", err)
	}
	if running.Status != storage.JobRunning || running.LeaseExpiresAt == nil {
		t.Fatalf("service close should preserve a recoverable running lease: %#v", running)
	}
	recovered, err := database.RecoverAbandonedJobs(ctx, running.LeaseExpiresAt.Add(time.Second), 10)
	if err != nil {
		t.Fatalf("recover gracefully interrupted job: %v", err)
	}
	if len(recovered) != 1 || recovered[0].ID != job.ID || recovered[0].Status != storage.JobQueued {
		t.Fatalf("gracefully interrupted job was not requeued: %#v", recovered)
	}
}

func TestServiceResumesQueuedAssistedApplyJobAfterRestart(t *testing.T) {
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatalf("open assisted restart database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Assisted restart library"})
	if err != nil {
		t.Fatalf("create assisted restart library: %v", err)
	}
	preview, err := database.CreateAssistedPreview(ctx, storage.CreateAssistedPreviewParams{
		LibraryID: library.ID, Type: "auto_tag", Parser: "velvet-path-match",
		ParserVersion: "1.0.0", ScopeJSON: json.RawMessage(`{"dryRun":true}`),
		EvidenceDigest: strings.Repeat("a", 64), Counts: storage.AssistedPreviewCounts{},
	})
	if err != nil {
		t.Fatalf("create restartable assisted preview: %v", err)
	}
	requestJSON, _ := json.Marshal(map[string]string{"previewId": preview.ID, "actor": "restart-admin"})
	queued, _, err := database.CreateJob(ctx, storage.CreateJobParams{LibraryID: library.ID,
		Type: storage.JobTypeAssistedApply, IdempotencyKey: "assisted-restart-1", MaxAttempts: 3,
		ProgressTotal: 1, ProgressUnit: "preview", RequestJSON: requestJSON})
	if err != nil {
		t.Fatalf("create queued assisted job: %v", err)
	}
	service, err := jobs.New(database)
	if err != nil {
		t.Fatalf("create restarted assisted service: %v", err)
	}
	if err := service.Recover(ctx); err != nil {
		t.Fatalf("recover queued assisted job: %v", err)
	}
	t.Cleanup(func() { _ = service.Close() })
	deadline := time.Now().Add(2 * time.Second)
	var terminal storage.Job
	for time.Now().Before(deadline) {
		terminal, err = database.GetJob(ctx, library.ID, queued.ID)
		if err == nil && terminal.Status == storage.JobSucceeded {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err != nil || terminal.Status != storage.JobSucceeded ||
		!strings.Contains(string(terminal.ResultJSON), preview.ID) {
		t.Fatalf("recovered assisted job lost deterministic result: %#v, %v", terminal, err)
	}
}

func TestServiceAcknowledgesAssistedApplyCancellation(t *testing.T) {
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatalf("open assisted cancellation database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Assisted cancellation library"})
	if err != nil {
		t.Fatalf("create assisted cancellation library: %v", err)
	}
	repository := &blockingAssistedRepository{Database: database, started: make(chan struct{})}
	service, err := jobs.New(repository)
	if err != nil {
		t.Fatalf("create assisted cancellation service: %v", err)
	}
	job, created, err := service.StartAssistedApply(ctx, library.ID, jobs.StartAssistedApplyParams{
		PreviewID: "preview-blocked", IdempotencyKey: "assisted-cancel-1", Actor: "cancel-admin"})
	if err != nil || !created {
		t.Fatalf("start cancelable assisted job: created=%t, err=%v", created, err)
	}
	select {
	case <-repository.started:
	case <-time.After(2 * time.Second):
		t.Fatal("assisted job did not reach apply step")
	}
	if _, err := service.Cancel(ctx, library.ID, job.ID); err != nil {
		t.Fatalf("request assisted cancellation: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	var terminal storage.Job
	for time.Now().Before(deadline) {
		terminal, err = database.GetJob(ctx, library.ID, job.ID)
		if err == nil && terminal.Status == storage.JobCancelled {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err != nil || terminal.Status != storage.JobCancelled ||
		terminal.CancellationRequestedAt == nil {
		t.Fatalf("assisted cancellation was not durably acknowledged: %#v, %v", terminal, err)
	}
	if err := service.Close(); err != nil {
		t.Fatalf("close assisted cancellation service: %v", err)
	}
}

func TestServiceRejectsIdempotencyKeyReusedForDifferentAssistedPreview(t *testing.T) {
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatalf("open assisted idempotency database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Assisted idempotency library"})
	if err != nil {
		t.Fatalf("create assisted idempotency library: %v", err)
	}
	repository := &blockingAssistedRepository{Database: database, started: make(chan struct{})}
	service, err := jobs.New(repository)
	if err != nil {
		t.Fatalf("create assisted idempotency service: %v", err)
	}
	t.Cleanup(func() { _ = service.Close() })
	first, created, err := service.StartAssistedApply(ctx, library.ID, jobs.StartAssistedApplyParams{
		PreviewID: "preview-one", IdempotencyKey: "shared-assisted-key", Actor: "admin"})
	if err != nil || !created {
		t.Fatalf("start first assisted request: created=%t, err=%v", created, err)
	}
	if _, _, err := service.StartAssistedApply(ctx, library.ID, jobs.StartAssistedApplyParams{
		PreviewID: "preview-two", IdempotencyKey: "shared-assisted-key", Actor: "admin"}); !errors.Is(err, storage.ErrJobConflict) {
		t.Fatalf("mismatched idempotent assisted request was not rejected: %v", err)
	}
	if _, err := service.Cancel(ctx, library.ID, first.ID); err != nil {
		t.Fatalf("cancel first assisted request: %v", err)
	}
}

type panicThenSuccessPathScanRunner struct {
	mutex  sync.Mutex
	panics bool
}

func (runner *panicThenSuccessPathScanRunner) ResolvePath(_ context.Context, _ string, path string) (scanner.PathIdentity, error) {
	return scanner.PathIdentity{Path: path, Size: 1, ModifiedUnixNano: 1}, nil
}

func (runner *panicThenSuccessPathScanRunner) RunPath(context.Context, string, string, string) (scanner.PathScanResult, error) {
	runner.mutex.Lock()
	defer runner.mutex.Unlock()
	if !runner.panics {
		runner.panics = true
		panic("path scan test panic")
	}
	return scanner.PathScanResult{ObservedFiles: 1}, nil
}

func TestServiceRecoversPanickingJobHandler(t *testing.T) {
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatalf("open job database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Panic recovery library"})
	if err != nil {
		t.Fatalf("create library: %v", err)
	}
	service, err := jobs.New(database)
	if err != nil {
		t.Fatalf("create job service: %v", err)
	}
	t.Cleanup(func() { _ = service.Close() })
	service.SetPathScanRunner(&panicThenSuccessPathScanRunner{})

	panicking, created, err := service.StartPathScan(ctx, library.ID, jobs.StartPathScanParams{
		Path: "/library/panicking.mp4", DeliveryID: "panic-recovery-1"})
	if err != nil || !created {
		t.Fatalf("start panicking path scan: created=%t, err=%v", created, err)
	}
	panicking = waitForJobStatus(t, database, library.ID, panicking.ID, storage.JobFailed)
	if panicking.Error.Code != "internal_panic" {
		t.Fatalf("panicking job error = %#v, want internal_panic", panicking.Error)
	}

	subsequent, created, err := service.StartPathScan(ctx, library.ID, jobs.StartPathScanParams{
		Path: "/library/subsequent.mp4", DeliveryID: "panic-recovery-2"})
	if err != nil || !created {
		t.Fatalf("start subsequent path scan: created=%t, err=%v", created, err)
	}
	waitForJobStatus(t, database, library.ID, subsequent.ID, storage.JobSucceeded)
}

func waitForJobStatus(t *testing.T, database *storage.Database, libraryID, jobID string, status storage.JobStatus) storage.Job {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		job, err := database.GetJob(context.Background(), libraryID, jobID)
		if err == nil && job.Status == status {
			return job
		}
		time.Sleep(5 * time.Millisecond)
	}
	job, err := database.GetJob(context.Background(), libraryID, jobID)
	t.Fatalf("job did not reach %s: %#v, %v", status, job, err)
	return storage.Job{}
}
