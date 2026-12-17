package storage_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// backfillBlob is one video holding a Stash v0.31.1 pHash before the
// v0.32.0 backfill.
type backfillBlob struct {
	video *phashTransitionVideo
	value string
}

// seedBackfillBlobs stores a v0.31.1 pHash for one video per name and then
// adopts the shipped recipes, so every video is a backfill target.
func seedBackfillBlobs(t *testing.T, database *storage.Database, names []string) (storage.Library,
	map[string]*backfillBlob) {
	t.Helper()
	return seedPHashBlobs(t, database, names, true)
}

// seedPHashBlobs is seedBackfillBlobs; without withOldValue no video holds
// any pHash, so each is a first pHash rather than a backfill.
func seedPHashBlobs(t *testing.T, database *storage.Database, names []string, withOldValue bool) (storage.Library,
	map[string]*backfillBlob) {
	t.Helper()
	ctx := context.Background()
	storage.OverridePHashRecipesForTest(t, stashV0311PHashRecipe)
	library := createReconciliationLibrary(t, database, "pHash backfill safety")
	source := createReconciliationSource(t, database, library.ID, "Media", t.TempDir())
	blobs := map[string]*backfillBlob{}
	for index, name := range names {
		now := time.Now().UTC()
		digest := strings.Repeat(string(rune('a'+index%26)), 63) + string(rune('a'+index/26))
		if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: library.ID, SourceID: source.ID,
			RelativePath: name + ".mp4", SHA256: digest, Size: 100, ModifiedAt: now, ObservedAt: now}}); err != nil {
			t.Fatalf("observe %s: %v", name, err)
		}
		work, err := database.ClaimPendingInspection(ctx)
		if err != nil {
			t.Fatalf("claim inspection: %v", err)
		}
		if err := database.CompleteInspection(ctx, storage.InspectionResult{BlobID: work.BlobID, Container: "mp4",
			VideoCodec: "hevc", Width: 5760, Height: 2880, DurationMS: 60_000}); err != nil {
			t.Fatalf("complete inspection: %v", err)
		}
		blobs[name] = &backfillBlob{video: &phashTransitionVideo{name: name, blobID: work.BlobID}}
	}
	targets := phashTargets(t, database, library.ID)
	signatures, err := database.ListDedupeSceneSignatures(ctx, library.ID, len(names)+1)
	if err != nil {
		t.Fatalf("scene signatures: %v", err)
	}
	for index, name := range names {
		blob := blobs[name]
		blob.video.renditionID = targets[blob.video.blobID]
		for _, signature := range signatures {
			if signature.Renditions[0].BlobID == blob.video.blobID {
				blob.video.sceneID = signature.SceneID
			}
		}
		if !withOldValue {
			continue
		}
		blob.value = strings.Repeat("0", 12) + strings.Repeat(string("123456789abcdef"[index%15]), 4)
		completePHash(t, database, requestPHash(t, database, library.ID, blob.video, stashV0311PHashRecipe),
			blob.video.blobID, stashV0311PHashRecipe, blob.value)
	}
	storage.OverridePHashRecipesForTest(t, shippedPHashRecipes...)
	return library, blobs
}

// assertOldPHashUsable checks every reader of a blob's pHash: provider
// lookups (the scene's fingerprint groups), dedupe, the missing filter and
// processing status. usable says whether the v0.31.1 value must still be
// used.
func assertOldPHashUsable(t *testing.T, database *storage.Database, library storage.Library, blob *backfillBlob,
	phase string, usable bool) {
	t.Helper()
	ctx := context.Background()
	rows, err := database.ListSceneMediaFingerprints(ctx, blob.video.sceneID, 64)
	if err != nil {
		t.Fatalf("%s %s: scene fingerprints: %v", phase, blob.video.name, err)
	}
	sent := false
	for _, row := range rows {
		sent = sent || (row.AlgorithmVersion == stashV0311PHashRecipe.AlgorithmVersion && row.Value == blob.value)
	}
	if sent != usable {
		t.Fatalf("%s %s: provider lookup rows %#v, old value usable %t", phase, blob.video.name, rows, usable)
	}
	signatures, err := database.ListDedupeSceneSignatures(ctx, library.ID, 100)
	if err != nil {
		t.Fatalf("%s: dedupe signatures: %v", phase, err)
	}
	for _, signature := range signatures {
		if signature.SceneID != blob.video.sceneID {
			continue
		}
		compared := len(signature.Renditions[0].PHashes) == 1 &&
			signature.Renditions[0].PHashes[0].Version == stashV0311PHashRecipe.AlgorithmVersion
		if compared != usable {
			t.Fatalf("%s %s: dedupe pHashes %#v, old value usable %t", phase, blob.video.name,
				signature.Renditions[0].PHashes, usable)
		}
	}
	page, err := database.ListScenesPage(ctx, storage.ListScenesPageParams{LibraryID: library.ID, Limit: 100,
		FingerprintMissing: true})
	if err != nil {
		t.Fatalf("%s: missing filter: %v", phase, err)
	}
	missing := false
	for _, item := range page.Items {
		missing = missing || item.ID == blob.video.sceneID
	}
	if missing == usable {
		t.Fatalf("%s %s: missing-fingerprint filter lists it %t, old value usable %t", phase, blob.video.name,
			missing, usable)
	}
	processing, err := database.GetSceneProcessingStatus(ctx, library.ID, blob.video.sceneID)
	if err != nil {
		t.Fatalf("%s: processing status: %v", phase, err)
	}
	if (processing.Fingerprint.State == "ready") != usable {
		t.Fatalf("%s %s: processing %#v, old value usable %t", phase, blob.video.name, processing.Fingerprint, usable)
	}
}

// failBackfill claims the blob's current v0.32.0 asset, starts an executor
// attempt when attempt is set, and fails it with code.
func failBackfill(t *testing.T, database *storage.Database, library storage.Library, assetID, code string,
	attempt bool) {
	t.Helper()
	ctx := context.Background()
	asset, err := database.GetGeneratedAsset(ctx, library.ID, assetID)
	if err != nil {
		t.Fatalf("read asset: %v", err)
	}
	if _, err := database.ClaimGeneratedAsset(ctx, asset.ID, asset.JobID); err != nil {
		t.Fatalf("claim asset: %v", err)
	}
	if attempt {
		if err := database.StartGeneratedAssetAttempt(ctx, asset.ID, asset.JobID, "software", "software:default"); err != nil {
			t.Fatalf("start attempt: %v", err)
		}
	}
	if code == "cancelled" {
		if err := database.CancelGeneratedAsset(ctx, asset.ID, asset.JobID); err != nil {
			t.Fatalf("cancel asset: %v", err)
		}
		return
	}
	if err := database.FailGeneratedAsset(ctx, asset.ID, asset.JobID, code, "failed"); err != nil {
		t.Fatalf("fail asset with %s: %v", code, err)
	}
}

func targetsAt(t *testing.T, database *storage.Database, libraryID string, at time.Time) map[string]bool {
	t.Helper()
	targets, _, err := database.ListFingerprintGenerationTargetPage(context.Background(),
		storage.FingerprintTargetPage{LibraryID: libraryID, Limit: 500, Now: at})
	if err != nil {
		t.Fatalf("list targets: %v", err)
	}
	result := map[string]bool{}
	for _, target := range targets {
		result[target.BlobID] = true
	}
	return result
}

// operationalFingerprintFailures are failures that say nothing about a
// source's content. None may retire a stored pHash.
var operationalFingerprintFailures = []string{
	"source_unreadable", "media_decode_failed", "job_lease_renewal_failed", "runtime_storage_unavailable",
	"asset_storage_unavailable", "hardware_unsupported", "hardware_output_mismatch", "hardware_decode_stalled",
	"generated_asset_unavailable",
	"generated_asset_failed", "attempt_start_failed", "attempt_failure_unavailable", "worker_abandoned",
	"cancelled", "software_generation_failed", "executor_resource_exhausted", "invalid_generated_output",
	"source_unavailable", "generation_timeout", storage.FingerprintDeferredSlowSeek, storage.FingerprintFallbackStarved,
}

func TestBackfillKeepsOldPHashThroughOperationalFailures(t *testing.T) {
	assertBackfillKeepsOldPHashThroughOperationalFailures(t, openReconciliationDatabase(t))
}

func TestPostgresBackfillKeepsOldPHashThroughOperationalFailures(t *testing.T) {
	assertBackfillKeepsOldPHashThroughOperationalFailures(t, openPostgresTestDatabase(t))
}

// assertBackfillKeepsOldPHashThroughOperationalFailures fails a backfill of
// each operational kind, some well past the old six-attempt limit, and
// requires the v0.31.1 value to stay in use everywhere and the blob to come
// back to recovery once its backoff passes. Only damage and a reproduced
// decode failure retire the old value.
func assertBackfillKeepsOldPHashThroughOperationalFailures(t *testing.T, database *storage.Database) {
	ctx := context.Background()
	names := append(append([]string{}, operationalFingerprintFailures...), "media_damaged", "media_undecodable")
	library, blobs := seedBackfillBlobs(t, database, names)
	now := time.Now().UTC()
	for _, name := range names {
		blob := blobs[name]
		asset := requestPHash(t, database, library.ID, blob.video, currentPHashRecipe)
		failBackfill(t, database, library, asset.ID, name, name != "attempt_start_failed")
		// The two transient codes fail seven more times, each after its
		// backoff, so attempts pass the old limit of six.
		if name == "source_unavailable" || name == "generation_timeout" {
			at := now
			for repair := range 7 {
				at = at.Add(storage.FingerprintRepairDelay(int64(repair)) + time.Second)
				if _, _, created, err := database.RepairFingerprintAsset(ctx, library.ID, asset.ID, at); err != nil || !created {
					t.Fatalf("%s repair %d: created %t, %v", name, repair, created, err)
				}
				failBackfill(t, database, library, asset.ID, name, true)
			}
			if current, err := database.GetGeneratedAsset(ctx, library.ID, asset.ID); err != nil || current.AttemptCount < 8 {
				t.Fatalf("%s attempts = %d, %v; want past the old limit", name, current.AttemptCount, err)
			}
		}
	}
	for _, name := range operationalFingerprintFailures {
		assertOldPHashUsable(t, database, library, blobs[name], "after "+name, true)
	}
	for _, name := range []string{"media_damaged", "media_undecodable"} {
		assertOldPHashUsable(t, database, library, blobs[name], "after "+name, false)
	}
	// Recovery repairs every operational failure once its backoff passes, and
	// never a content-invalid one. A deferred pHash's first wait is 6 hours.
	later := targetsAt(t, database, library.ID, now.Add(24*time.Hour))
	for _, name := range operationalFingerprintFailures {
		if !later[blobs[name].video.blobID] {
			t.Fatalf("recovery never retries a %s backfill", name)
		}
	}
	for _, name := range []string{"media_damaged", "media_undecodable"} {
		if later[blobs[name].video.blobID] {
			t.Fatalf("recovery retries a %s backfill", name)
		}
	}
}

func TestBackfillSurvivesAnOfflineMount(t *testing.T) {
	assertBackfillSurvivesAnOfflineMount(t, openReconciliationDatabase(t))
}

func TestPostgresBackfillSurvivesAnOfflineMount(t *testing.T) {
	assertBackfillSurvivesAnOfflineMount(t, openPostgresTestDatabase(t))
}

// assertBackfillSurvivesAnOfflineMount takes the media mount away during a
// backfill: every repair fails as source_unavailable, spaced by a growing
// backoff, and the old value stays in use. When the mount returns, the next
// due repair completes the backfill.
func assertBackfillSurvivesAnOfflineMount(t *testing.T, database *storage.Database) {
	ctx := context.Background()
	library, blobs := seedBackfillBlobs(t, database, []string{"offline"})
	blob := blobs["offline"]
	now := time.Now().UTC()
	asset := requestPHash(t, database, library.ID, blob.video, currentPHashRecipe)
	failBackfill(t, database, library, asset.ID, "source_unavailable", false)
	at := now
	var gaps []time.Duration
	for repair := range 10 {
		if !targetsAt(t, database, library.ID, at)[blob.video.blobID] {
			t.Fatalf("repair %d: the blob is not a recovery target when due", repair)
		}
		if _, _, created, err := database.RepairFingerprintAsset(ctx, library.ID, asset.ID, at); err != nil || !created {
			t.Fatalf("repair %d: created %t, %v", repair, created, err)
		}
		failBackfill(t, database, library, asset.ID, "source_unavailable", true)
		assertOldPHashUsable(t, database, library, blob, "mount offline", true)
		delay := storage.FingerprintRepairDelay(int64(repair + 1))
		if targetsAt(t, database, library.ID, at.Add(delay-time.Second))[blob.video.blobID] {
			t.Fatalf("repair %d: retried before its %s backoff", repair, delay)
		}
		if _, _, created, err := database.RepairFingerprintAsset(ctx, library.ID, asset.ID,
			at.Add(delay-time.Second)); err != nil || created {
			t.Fatalf("repair %d: an early repair was created (%t, %v)", repair, created, err)
		}
		gaps = append(gaps, delay)
		at = at.Add(delay)
	}
	if gaps[1] != 2*gaps[0] || gaps[len(gaps)-1] > 6*time.Hour {
		t.Fatalf("backoff = %v, want doubling up to 6h", gaps)
	}
	// The mount returns: the next repair stores the new value.
	repaired, _, created, err := database.RepairFingerprintAsset(ctx, library.ID, asset.ID, at)
	if err != nil || !created {
		t.Fatalf("repair after the mount returned: %t, %v", created, err)
	}
	completePHash(t, database, repaired, blob.video.blobID, currentPHashRecipe, "00000000deadbeef")
	rows, err := database.ListSceneMediaFingerprints(ctx, blob.video.sceneID, 64)
	if err != nil {
		t.Fatalf("scene fingerprints: %v", err)
	}
	found := false
	for _, row := range rows {
		found = found || (row.AlgorithmVersion == currentPHashRecipe.AlgorithmVersion && row.Value == "00000000deadbeef")
	}
	if !found {
		t.Fatalf("restored mount did not complete the backfill: %#v", rows)
	}
}

func TestDeferredPHashBacksOffForHoursToDays(t *testing.T) {
	assertDeferredPHashBacksOffForHoursToDays(t, openReconciliationDatabase(t))
}

func TestPostgresDeferredPHashBacksOffForHoursToDays(t *testing.T) {
	assertDeferredPHashBacksOffForHoursToDays(t, openPostgresTestDatabase(t))
}

// assertDeferredPHashBacksOffForHoursToDays defers a backfill again and
// again (its accurate-seek fallback runs past its budget every time): it is
// never repaired at once, waits 6 hours, then twice as long after each
// repair up to 7 days, stays repairable however often it repeats, and the
// older pHash stays in use throughout. When the file finally hashes in time
// the new value is stored.
func assertDeferredPHashBacksOffForHoursToDays(t *testing.T, database *storage.Database) {
	ctx := context.Background()
	deferred := storage.FingerprintDeferredSlowSeek
	if !storage.FingerprintFailureRepairable(deferred) {
		t.Fatalf("%s is never repaired", deferred)
	}
	library, blobs := seedBackfillBlobs(t, database, []string{"slow-seek"})
	blob := blobs["slow-seek"]
	asset := requestPHash(t, database, library.ID, blob.video, currentPHashRecipe)
	var gaps []time.Duration
	for repair := range 8 {
		failedAt := time.Now().UTC()
		failBackfill(t, database, library, asset.ID, deferred, true)
		assertOldPHashUsable(t, database, library, blob, "deferred", true)
		delay := storage.FingerprintDeferredRepairDelay(int64(repair + 1))
		// FailGeneratedAsset stamps the wait from its own clock, a moment
		// after failedAt.
		early := failedAt.Add(delay - time.Minute)
		if targetsAt(t, database, library.ID, early)[blob.video.blobID] {
			t.Fatalf("deferral %d: a recovery target before its %s backoff", repair, delay)
		}
		if _, _, created, err := database.RepairFingerprintAsset(ctx, library.ID, asset.ID, early); err != nil || created {
			t.Fatalf("deferral %d: an early repair was created (%t, %v)", repair, created, err)
		}
		due := failedAt.Add(delay + time.Minute)
		if !targetsAt(t, database, library.ID, due)[blob.video.blobID] {
			t.Fatalf("deferral %d: not a recovery target once its %s backoff passed", repair, delay)
		}
		if _, _, created, err := database.RepairFingerprintAsset(ctx, library.ID, asset.ID, due); err != nil || !created {
			t.Fatalf("deferral %d: repair once due: created %t, %v", repair, created, err)
		}
		gaps = append(gaps, delay)
	}
	if gaps[0] != 6*time.Hour || gaps[1] != 12*time.Hour || gaps[len(gaps)-1] != 7*24*time.Hour {
		t.Fatalf("deferral backoff = %v, want 6h doubling up to 7 days", gaps)
	}
	repaired, err := database.GetGeneratedAsset(ctx, library.ID, asset.ID)
	if err != nil {
		t.Fatal(err)
	}
	completePHash(t, database, repaired, blob.video.blobID, currentPHashRecipe, "00000000feedface")
	rows, err := database.ListSceneMediaFingerprints(ctx, blob.video.sceneID, 64)
	if err != nil {
		t.Fatalf("scene fingerprints: %v", err)
	}
	found := false
	for _, row := range rows {
		found = found || (row.AlgorithmVersion == currentPHashRecipe.AlgorithmVersion && row.Value == "00000000feedface")
	}
	if !found {
		t.Fatalf("the deferred pHash was never stored once it hashed in time: %#v", rows)
	}
}

func TestInterruptedRepairKeepsTheDeferralLadder(t *testing.T) {
	assertInterruptedRepairKeepsTheDeferralLadder(t, openReconciliationDatabase(t))
}

func TestPostgresInterruptedRepairKeepsTheDeferralLadder(t *testing.T) {
	assertInterruptedRepairKeepsTheDeferralLadder(t, openPostgresTestDatabase(t))
}

// assertInterruptedRepairKeepsTheDeferralLadder lets a deferred pHash's
// first repair come due and then ends it before it ran (canceled, as a
// crash or a cancel between recording the repair and running its job
// leaves it). The wait the repair recorded is the deferral ladder's next
// rung, 12 hours, not the short ladder's minute, so recovery does not pick
// the slow file up again within the hour.
func assertInterruptedRepairKeepsTheDeferralLadder(t *testing.T, database *storage.Database) {
	ctx := context.Background()
	library, blobs := seedBackfillBlobs(t, database, []string{"interrupted"})
	blob := blobs["interrupted"]
	asset := requestPHash(t, database, library.ID, blob.video, currentPHashRecipe)
	failedAt := time.Now().UTC()
	failBackfill(t, database, library, asset.ID, storage.FingerprintDeferredSlowSeek, true)
	due := failedAt.Add(storage.FingerprintDeferredRepairDelay(1) + time.Minute)
	if _, _, created, err := database.RepairFingerprintAsset(ctx, library.ID, asset.ID, due); err != nil || !created {
		t.Fatalf("due repair: created %t, %v", created, err)
	}
	failBackfill(t, database, library, asset.ID, "cancelled", false)
	next := storage.FingerprintDeferredRepairDelay(2)
	if targetsAt(t, database, library.ID, due.Add(time.Hour))[blob.video.blobID] {
		t.Fatalf("the interrupted repair put the deferred pHash back on the short ladder")
	}
	if !targetsAt(t, database, library.ID, due.Add(next+time.Minute))[blob.video.blobID] {
		t.Fatalf("the interrupted deferred pHash was not retried after its %s wait", next)
	}
}

func TestDeferralSurvivesCancelledAndAbandonedRuns(t *testing.T) {
	assertDeferralSurvivesCancelledAndAbandonedRuns(t, openReconciliationDatabase(t))
}

func TestPostgresDeferralSurvivesCancelledAndAbandonedRuns(t *testing.T) {
	assertDeferralSurvivesCancelledAndAbandonedRuns(t, openPostgresTestDatabase(t))
}

// assertDeferralSurvivesCancelledAndAbandonedRuns defers a pHash, then ends
// its next run by a cancel (its code becomes `cancelled`) or by abandoning it
// until the job's attempts run out (worker_abandoned). Neither is an outcome
// of the run: the next repair that comes due must still take the deferral
// ladder (24 h after the second repair), not the short one (2 minutes).
func assertDeferralSurvivesCancelledAndAbandonedRuns(t *testing.T, database *storage.Database) {
	ctx := context.Background()
	library, blobs := seedBackfillBlobs(t, database, []string{"cancelled", "abandoned"})
	for _, name := range []string{"cancelled", "abandoned"} {
		blob := blobs[name]
		asset := requestPHash(t, database, library.ID, blob.video, currentPHashRecipe)
		failedAt := time.Now().UTC()
		failBackfill(t, database, library, asset.ID, storage.FingerprintDeferredSlowSeek, true)
		due := failedAt.Add(storage.FingerprintDeferredRepairDelay(1) + time.Minute)
		repaired, _, created, err := database.RepairFingerprintAsset(ctx, library.ID, asset.ID, due)
		if err != nil || !created {
			t.Fatalf("%s: first repair: created %t, %v", name, created, err)
		}
		if name == "cancelled" {
			failBackfill(t, database, library, asset.ID, "cancelled", true)
		} else {
			abandonUntilFailed(t, database, library, repaired.JobID, asset.ID)
		}
		current, err := database.GetGeneratedAsset(ctx, library.ID, asset.ID)
		if err != nil || current.Status != string(storage.GeneratedAssetFailed) ||
			current.Error.Code == storage.FingerprintDeferredSlowSeek {
			t.Fatalf("%s: asset = %#v, %v; want it failed with another code", name, current, err)
		}
		// The second repair comes due after the first's 12 hour wait.
		second := due.Add(storage.FingerprintDeferredRepairDelay(2) + time.Minute)
		if _, _, created, err := database.RepairFingerprintAsset(ctx, library.ID, asset.ID, second); err != nil || !created {
			t.Fatalf("%s: second repair: created %t, %v", name, created, err)
		}
		failBackfill(t, database, library, asset.ID, "cancelled", true)
		if targetsAt(t, database, library.ID, second.Add(time.Hour))[blob.video.blobID] {
			t.Fatalf("%s: after a %s run the deferred pHash fell back to the short ladder", name, name)
		}
		if !targetsAt(t, database, library.ID, second.Add(storage.FingerprintDeferredRepairDelay(3)+time.Minute))[blob.video.blobID] {
			t.Fatalf("%s: the deferred pHash was not retried after its long wait", name)
		}
	}
}

// abandonUntilFailed claims jobID's asset run and lets its lease expire,
// again and again, until recovery gives up on it and fails the asset.
func abandonUntilFailed(t *testing.T, database *storage.Database, library storage.Library, jobID, assetID string) {
	t.Helper()
	ctx := context.Background()
	for range 10 {
		claimed, err := database.ClaimJob(ctx, jobID, "worker-abandons", time.Second)
		if err != nil {
			t.Fatalf("claim job: %v", err)
		}
		if _, err := database.ClaimGeneratedAsset(ctx, assetID, jobID); err != nil {
			t.Fatalf("claim asset: %v", err)
		}
		if _, err := database.RecoverAbandonedJobs(ctx, claimed.LeaseExpiresAt.Add(time.Millisecond), 20); err != nil {
			t.Fatalf("recover abandoned job: %v", err)
		}
		asset, err := database.GetGeneratedAsset(ctx, library.ID, assetID)
		if err != nil {
			t.Fatal(err)
		}
		if asset.Status == string(storage.GeneratedAssetFailed) {
			if asset.Error.Code != "worker_abandoned" {
				t.Fatalf("abandoned asset failed as %q", asset.Error.Code)
			}
			return
		}
	}
	t.Fatal("recovery never gave up on the abandoned job")
}

func TestFallbackStarvationsCountInARow(t *testing.T) {
	assertFallbackStarvationsCountInARow(t, openReconciliationDatabase(t))
}

func TestPostgresFallbackStarvationsCountInARow(t *testing.T) {
	assertFallbackStarvationsCountInARow(t, openPostgresTestDatabase(t))
}

// assertFallbackStarvationsCountInARow fails a pHash as starved twice and
// reads the count each claim hands the generator; a failure for another
// reason starts it again, a canceled run keeps it, and a completed run
// clears it.
func assertFallbackStarvationsCountInARow(t *testing.T, database *storage.Database) {
	ctx := context.Background()
	library, blobs := seedBackfillBlobs(t, database, []string{"starved"})
	blob := blobs["starved"]
	asset := requestPHash(t, database, library.ID, blob.video, currentPHashRecipe)
	at := time.Now().UTC()
	run := func(code string) int64 {
		t.Helper()
		current, err := database.GetGeneratedAsset(ctx, library.ID, asset.ID)
		if err != nil {
			t.Fatal(err)
		}
		if current.Status == string(storage.GeneratedAssetFailed) {
			at = at.Add(8 * 24 * time.Hour)
			if current, _, _, err = database.RepairFingerprintAsset(ctx, library.ID, asset.ID, at); err != nil {
				t.Fatalf("repair: %v", err)
			}
		}
		work, err := database.ClaimGeneratedAsset(ctx, asset.ID, current.JobID)
		if err != nil {
			t.Fatalf("claim: %v", err)
		}
		switch code {
		case "ready":
			if _, err := database.CompleteGeneratedAssetWithFingerprints(ctx, asset.ID, current.JobID, asset.ID+".json",
				strings.Repeat("f", 64), 10, blob.video.blobID, []storage.MediaFingerprintInput{{
					Algorithm: storage.FingerprintStashVideoPHash, AlgorithmVersion: currentPHashRecipe.AlgorithmVersion,
					Value: "00000000c0ffee00", DurationMS: 60_000}}); err != nil {
				t.Fatalf("complete: %v", err)
			}
		case "cancelled":
			if err := database.CancelGeneratedAsset(ctx, asset.ID, current.JobID); err != nil {
				t.Fatalf("cancel: %v", err)
			}
		default:
			if err := database.FailGeneratedAsset(ctx, asset.ID, current.JobID, code, "failed"); err != nil {
				t.Fatalf("fail %s: %v", code, err)
			}
		}
		return work.FallbackStarvations
	}
	starved := storage.FingerprintFallbackStarved
	for index, step := range []struct {
		code string
		seen int64
	}{
		{starved, 0}, {starved, 1}, {"cancelled", 2}, {starved, 2}, {"source_unavailable", 3}, {starved, 0},
		{storage.FingerprintDeferredSlowSeek, 1}, {starved, 0}, {"ready", 1},
	} {
		if seen := run(step.code); seen != step.seen {
			t.Fatalf("step %d (%s): the claim saw %d starved attempts in a row, want %d", index, step.code, seen, step.seen)
		}
	}
	regenerated, _, _, err := database.RegenerateThumbnail(ctx, library.ID, asset.ID, "after-ready", false)
	if err != nil {
		t.Fatal(err)
	}
	if work, err := database.ClaimGeneratedAsset(ctx, asset.ID, regenerated.JobID); err != nil || work.FallbackStarvations != 0 {
		t.Fatalf("after a completed run the claim saw %d starved attempts, %v; want 0", work.FallbackStarvations, err)
	}
}

func TestRepairDoesNotOverwriteAFreshDeferral(t *testing.T) {
	assertRepairDoesNotOverwriteAFreshDeferral(t, openReconciliationDatabase(t))
}

func TestPostgresRepairDoesNotOverwriteAFreshDeferral(t *testing.T) {
	assertRepairDoesNotOverwriteAFreshDeferral(t, openPostgresTestDatabase(t))
}

// assertRepairDoesNotOverwriteAFreshDeferral interleaves an automatic repair
// with a run that defers the asset: the repair reads an ordinary failure
// (source_unavailable, due at once), then, before it records anything, the
// operator's bulk retry reopens the asset and its run is deferred, with a
// fresh 6 hour wait. The repair must then record and queue nothing: the
// asset stays deferred, is not reopened, and is not a recovery target before
// the deferral's wait.
func assertRepairDoesNotOverwriteAFreshDeferral(t *testing.T, database *storage.Database) {
	ctx := context.Background()
	library, blobs := seedBackfillBlobs(t, database, []string{"interleaved"})
	blob := blobs["interleaved"]
	asset := requestPHash(t, database, library.ID, blob.video, currentPHashRecipe)
	failBackfill(t, database, library, asset.ID, "source_unavailable", true)
	deferredAt := time.Now().UTC()
	reset := storage.SetRepairFingerprintAfterReadForTest(func() {
		retried, _, created, err := database.RetryFailedFingerprintAsset(ctx, library.ID, asset.ID, "bulk-retry", time.Now().UTC(), "")
		if err != nil || !created {
			t.Errorf("concurrent bulk retry: created %t, %v", created, err)
			return
		}
		if _, err := database.ClaimGeneratedAsset(ctx, asset.ID, retried.JobID); err != nil {
			t.Error(err)
			return
		}
		deferredAt = time.Now().UTC()
		if err := database.FailGeneratedAsset(ctx, asset.ID, retried.JobID, storage.FingerprintDeferredSlowSeek,
			"deferred"); err != nil {
			t.Error(err)
		}
	})
	_, _, created, err := database.RepairFingerprintAsset(ctx, library.ID, asset.ID, time.Now().UTC())
	reset()
	if err != nil || created {
		t.Fatalf("interleaved repair: created %t, %v; want nothing queued", created, err)
	}
	current, err := database.GetGeneratedAsset(ctx, library.ID, asset.ID)
	if err != nil || current.Status != string(storage.GeneratedAssetFailed) ||
		current.Error.Code != storage.FingerprintDeferredSlowSeek {
		t.Fatalf("asset after the interleaved repair = %#v, %v; want it still deferred", current, err)
	}
	if targetsAt(t, database, library.ID, deferredAt.Add(time.Hour))[blob.video.blobID] {
		t.Fatal("the stale repair replaced the fresh deferral's 6 hour wait")
	}
	if !targetsAt(t, database, library.ID, deferredAt.Add(storage.FingerprintDeferredRepairDelay(1)+time.Minute))[blob.video.blobID] {
		t.Fatal("the deferred pHash was not retried after its wait")
	}
}

// TestDeferredThenCancelledPHashStillSaysItIsDeferred defers a first pHash,
// lets its repair come due and cancels that run: the cancel replaces the
// code, but the scene's processing status still says the pHash is deferred
// and when it is next tried.
func TestDeferredThenCancelledPHashStillSaysItIsDeferred(t *testing.T) {
	ctx := context.Background()
	database := openReconciliationDatabase(t)
	library, blobs := seedPHashBlobs(t, database, []string{"cancelled"}, false)
	blob := blobs["cancelled"]
	asset := requestPHash(t, database, library.ID, blob.video, currentPHashRecipe)
	failedAt := time.Now().UTC()
	failBackfill(t, database, library, asset.ID, storage.FingerprintDeferredSlowSeek, true)
	due := failedAt.Add(storage.FingerprintDeferredRepairDelay(1) + time.Minute)
	if _, _, created, err := database.RepairFingerprintAsset(ctx, library.ID, asset.ID, due); err != nil || !created {
		t.Fatalf("repair: created %t, %v", created, err)
	}
	failBackfill(t, database, library, asset.ID, "cancelled", true)
	processing, err := database.GetSceneProcessingStatus(ctx, library.ID, blob.video.sceneID)
	if err != nil {
		t.Fatal(err)
	}
	next := "Next try after " + due.Add(storage.FingerprintDeferredRepairDelay(2)).Format("2006-01-02T15")
	if processing.Fingerprint.State != "failed" ||
		!strings.HasPrefix(processing.Fingerprint.Message, storage.GeneratedAssetFailureMessage(storage.FingerprintDeferredSlowSeek)) ||
		!strings.Contains(processing.Fingerprint.Message, next) {
		t.Fatalf("processing fingerprint = %#v, want the deferral and %q…", processing.Fingerprint, next)
	}
}

// TestDeferredPHashSaysWhenItIsNextTried checks the asset's message and the
// scene's processing status of a first pHash that was deferred: both name
// the time of its next try.
func TestDeferredPHashSaysWhenItIsNextTried(t *testing.T) {
	ctx := context.Background()
	database := openReconciliationDatabase(t)
	library, blobs := seedPHashBlobs(t, database, []string{"first"}, false)
	blob := blobs["first"]
	asset := requestPHash(t, database, library.ID, blob.video, currentPHashRecipe)
	failedAt := time.Now().UTC()
	failBackfill(t, database, library, asset.ID, storage.FingerprintDeferredSlowSeek, true)
	failed, err := database.GetGeneratedAsset(ctx, library.ID, asset.ID)
	if err != nil {
		t.Fatal(err)
	}
	prefix := "Next try after " + failedAt.Add(storage.FingerprintDeferredRepairDelay(1)).Format("2006-01-02T15")
	if !strings.Contains(failed.Error.Message, prefix) {
		t.Fatalf("asset message %q, want %q…", failed.Error.Message, prefix)
	}
	processing, err := database.GetSceneProcessingStatus(ctx, library.ID, blob.video.sceneID)
	if err != nil {
		t.Fatal(err)
	}
	if processing.Fingerprint.State != "failed" || !strings.Contains(processing.Fingerprint.Message, prefix) {
		t.Fatalf("processing fingerprint = %#v, want the failure and %q…", processing.Fingerprint, prefix)
	}
}

func TestPostgresPacedDiscoveryDispatchIsSerialized(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn := isolatedPostgresDSN(t)
	open := func() *storage.Database {
		database, err := storage.Open(ctx, storage.Config{DSN: dsn})
		if err != nil {
			t.Fatalf("open postgres database: %v", err)
		}
		t.Cleanup(func() { _ = database.Close() })
		database.SetPHashBackfillDiscoveryInterval(30 * time.Second)
		return database
	}
	database := open()
	library := createReconciliationLibrary(t, database, "paced discovery")
	provider, err := database.CreateMetadataProviderWithCredential(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "stashdb", Name: "StashDB", Version: "stash-box-v1",
		Adapter: storage.MetadataProviderAdapterStashBox, ContentProfile: storage.MetadataContentProfileAdult,
		Endpoint: "https://stashdb.org/graphql", AllowedFields: []string{"external_alias", "title"},
		RequestBudget: 25,
	}, "nonce", "ciphertext", "operator", true)
	if err != nil {
		t.Fatalf("connect provider: %v", err)
	}
	now := time.Now().UTC()
	// Sixteen completions dispatch at the same instant on separate
	// connections; exactly one may run.
	var group sync.WaitGroup
	var mutex sync.Mutex
	granted := 0
	for range 16 {
		group.Add(1)
		go func() {
			defer group.Done()
			_, ok, err := database.ClaimPacedDiscoveryDispatch(ctx, provider.ID, now)
			if err != nil {
				t.Errorf("claim: %v", err)
				return
			}
			if ok {
				mutex.Lock()
				granted++
				mutex.Unlock()
			}
		}()
	}
	group.Wait()
	if granted != 1 {
		t.Fatalf("%d concurrent paced dispatches were granted, want 1", granted)
	}
	// After downtime the spacing still holds: one dispatch, then the next a
	// full interval later, from a reopened database.
	reopened := open()
	after := now.Add(10 * time.Hour)
	if _, ok, err := reopened.ClaimPacedDiscoveryDispatch(ctx, provider.ID, after); err != nil || !ok {
		t.Fatalf("first dispatch after downtime: %t, %v", ok, err)
	}
	next, ok, err := reopened.ClaimPacedDiscoveryDispatch(ctx, provider.ID, after.Add(time.Second))
	if err != nil || ok || !next.Equal(after.Add(30*time.Second)) {
		t.Fatalf("second dispatch after downtime: next %s, granted %t, %v; want %s", next, ok, err,
			after.Add(30*time.Second))
	}
}
