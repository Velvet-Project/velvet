package storage_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestObservedFingerprintsPersistAsTypedVersionedBlobEvidence(t *testing.T) {
	t.Parallel()
	database := openReconciliationDatabase(t)
	ctx := context.Background()
	library := createReconciliationLibrary(t, database, "Fingerprint Catalog")
	source := createReconciliationSource(t, database, library.ID, "Media", filepath.Join(t.TempDir(), "media"))
	observedAt := time.Date(2026, 8, 20, 12, 0, 0, 0, time.UTC)
	err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{
		LibraryID: library.ID, SourceID: source.ID, RelativePath: "movie.mp4",
		SHA256: strings.Repeat("a", 64), Size: 131072, ModifiedAt: observedAt, ObservedAt: observedAt,
		Fingerprints: []storage.MediaFingerprintInput{
			{Algorithm: storage.FingerprintOSHash, AlgorithmVersion: storage.FingerprintOSHashVersion, Value: "0000000000020000"},
			{Algorithm: storage.FingerprintMD5, AlgorithmVersion: storage.FingerprintMD5Version, Value: "0dfbe8aa4c20b52e1b8bf3cb6cbdf193"},
		},
	}})
	if err != nil {
		t.Fatalf("commit observed fingerprints: %v", err)
	}
	locations, err := database.ListFileLocations(ctx, library.ID)
	if err != nil || len(locations) != 1 || !locations[0].CheapFingerprintsCurrent {
		t.Fatalf("fingerprint hydration = %#v, %v", locations, err)
	}
	fingerprints, err := database.ListMediaFingerprints(ctx, locations[0].BlobID)
	if err != nil || len(fingerprints) != 2 {
		t.Fatalf("list fingerprints = %#v, %v", fingerprints, err)
	}
	if fingerprints[0].Algorithm != storage.FingerprintMD5 || fingerprints[1].Algorithm != storage.FingerprintOSHash ||
		fingerprints[1].Value != "0000000000020000" {
		t.Fatalf("typed fingerprints = %#v", fingerprints)
	}
}

func TestFingerprintValuesAreValidatedAndUpsertedByAlgorithmVersion(t *testing.T) {
	t.Parallel()
	database := openReconciliationDatabase(t)
	ctx := context.Background()
	library := createReconciliationLibrary(t, database, "Fingerprint Validation")
	source := createReconciliationSource(t, database, library.ID, "Media", t.TempDir())
	now := time.Now().UTC()
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: library.ID, SourceID: source.ID,
		RelativePath: "movie.mp4", SHA256: strings.Repeat("b", 64), Size: 100, ModifiedAt: now, ObservedAt: now}}); err != nil {
		t.Fatalf("observe fixture: %v", err)
	}
	locations, _ := database.ListFileLocations(ctx, library.ID)
	if err := database.UpsertMediaFingerprints(ctx, locations[0].BlobID, []storage.MediaFingerprintInput{{
		Algorithm: storage.FingerprintStashVideoPHash, AlgorithmVersion: storage.FingerprintPHashVersion, Value: "0123456789abcdef",
		DurationMS: 60_000,
	}}); err != nil {
		t.Fatalf("upsert pHash: %v", err)
	}
	if err := database.UpsertMediaFingerprints(ctx, locations[0].BlobID, []storage.MediaFingerprintInput{{
		Algorithm: storage.FingerprintStashVideoPHash, AlgorithmVersion: storage.FingerprintPHashVersion, Value: "not-hex",
	}}); err == nil {
		t.Fatal("invalid fingerprint was accepted")
	}
	fingerprints, err := database.ListMediaFingerprints(ctx, locations[0].BlobID)
	if err != nil || len(fingerprints) != 1 || fingerprints[0].DurationMS != 60_000 {
		t.Fatalf("persisted pHash = %#v, %v", fingerprints, err)
	}
}

func TestStashPHashAcceptsCanonicalValuesWithoutLeadingZeroes(t *testing.T) {
	t.Parallel()
	database := openReconciliationDatabase(t)
	ctx := context.Background()
	library := createReconciliationLibrary(t, database, "Canonical Stash pHash")
	source := createReconciliationSource(t, database, library.ID, "Media", t.TempDir())
	now := time.Now().UTC()
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: library.ID, SourceID: source.ID,
		RelativePath: "movie.mp4", SHA256: strings.Repeat("d", 64), Size: 100, ModifiedAt: now, ObservedAt: now}}); err != nil {
		t.Fatalf("observe fixture: %v", err)
	}
	locations, _ := database.ListFileLocations(ctx, library.ID)
	if err := database.UpsertMediaFingerprints(ctx, locations[0].BlobID, []storage.MediaFingerprintInput{{
		Algorithm: storage.FingerprintStashVideoPHash, AlgorithmVersion: storage.FingerprintPHashVersion,
		Value: "abc", DurationMS: 60_000,
	}}); err != nil {
		t.Fatalf("canonical short Stash pHash was rejected: %v", err)
	}
	fingerprints, err := database.ListMediaFingerprints(ctx, locations[0].BlobID)
	if err != nil || len(fingerprints) != 1 || fingerprints[0].Value != "abc" {
		t.Fatalf("canonical short Stash pHash = %#v, %v", fingerprints, err)
	}
}

func TestMissingFingerprintTargetsBackfillLegacyInspectedVideoOnce(t *testing.T) {
	t.Parallel()
	database := openReconciliationDatabase(t)
	ctx := context.Background()
	library := createReconciliationLibrary(t, database, "Fingerprint backfill")
	source := createReconciliationSource(t, database, library.ID, "Media", t.TempDir())
	observeReconciliationFile(t, database, library.ID, source.ID, "Legacy Movie.mp4", strings.Repeat("c", 64), 100)
	work, err := database.ClaimPendingInspection(ctx)
	if err != nil {
		t.Fatalf("claim legacy inspection: %v", err)
	}
	if err := database.CompleteInspection(ctx, storage.InspectionResult{BlobID: work.BlobID,
		Container: "mp4", VideoCodec: "h264", Width: 1920, Height: 1080, DurationMS: 60_000}); err != nil {
		t.Fatalf("complete legacy inspection: %v", err)
	}
	if err := database.UpsertMediaFingerprints(ctx, work.BlobID, []storage.MediaFingerprintInput{{
		Algorithm: storage.FingerprintStashVideoPHash, AlgorithmVersion: "stash-v0.31.1",
		Value: "0123456789abcdef", DurationMS: 60_000,
	}}); err != nil {
		t.Fatalf("seed pre-exact pHash evidence: %v", err)
	}
	targets, err := database.ListMissingFingerprintGenerationTargets(ctx, 10)
	if err != nil || len(targets) != 1 || targets[0].BlobID != work.BlobID || targets[0].DurationMS != 60_000 {
		t.Fatalf("legacy pHash was not scheduled for exact regeneration: %#v, %v", targets, err)
	}
	completeEmptyReconciliationScan(t, database, library.ID, source.ID)
	targets, err = database.ListMissingFingerprintGenerationTargets(ctx, 10)
	if err != nil || len(targets) != 0 {
		t.Fatalf("unavailable legacy media was scheduled: %#v, %v", targets, err)
	}
	observeReconciliationFile(t, database, library.ID, source.ID, "Legacy Movie.mp4", strings.Repeat("c", 64), 100)
	targets, err = database.ListMissingFingerprintGenerationTargets(ctx, 10)
	if err != nil || len(targets) != 1 {
		t.Fatalf("restored legacy media was not rescheduled: %#v, %v", targets, err)
	}
	if err := database.UpsertMediaFingerprints(ctx, work.BlobID, []storage.MediaFingerprintInput{{
		Algorithm: storage.FingerprintStashVideoPHash, AlgorithmVersion: storage.FingerprintPHashVersion,
		Value: "0123456789abcdef", DurationMS: 60_000,
	}}); err != nil {
		t.Fatalf("record legacy pHash: %v", err)
	}
	targets, err = database.ListMissingFingerprintGenerationTargets(ctx, 10)
	if err != nil || len(targets) != 0 {
		t.Fatalf("completed pHash remained in backfill: %#v, %v", targets, err)
	}
}

func TestMissingFingerprintTargetsRetryTransientGenerationFailure(t *testing.T) {
	t.Parallel()
	database := openReconciliationDatabase(t)
	ctx := context.Background()
	library := createReconciliationLibrary(t, database, "Fingerprint repair")
	source := createReconciliationSource(t, database, library.ID, "Media", t.TempDir())
	observeReconciliationFile(t, database, library.ID, source.ID, "Retry Movie.mp4", strings.Repeat("e", 64), 100)
	work, err := database.ClaimPendingInspection(ctx)
	if err != nil {
		t.Fatalf("claim inspection: %v", err)
	}
	if err := database.CompleteInspection(ctx, storage.InspectionResult{BlobID: work.BlobID,
		Container: "mp4", VideoCodec: "h264", Width: 1280, Height: 720, DurationMS: 30_000}); err != nil {
		t.Fatalf("complete inspection: %v", err)
	}
	targets, err := database.ListMissingFingerprintGenerationTargets(ctx, 10)
	if err != nil || len(targets) != 1 {
		t.Fatalf("initial fingerprint target = %#v, %v", targets, err)
	}
	asset, job, created, err := database.RequestSeekAsset(ctx, library.ID, work.BlobID, "repair-phash",
		storage.SeekAssetParameters{Kind: storage.SeekAssetFingerprint, RenditionID: targets[0].RenditionID,
			IntervalMS: 10_000})
	if err != nil || !created {
		t.Fatalf("request fingerprint asset: %#v %#v created=%t err=%v", asset, job, created, err)
	}
	if _, err := database.ClaimGeneratedAsset(ctx, asset.ID, job.ID); err != nil {
		t.Fatalf("claim fingerprint asset: %v", err)
	}
	if err := database.StartGeneratedAssetAttempt(ctx, asset.ID, job.ID, "software", "software:default"); err != nil {
		t.Fatalf("start fingerprint attempt: %v", err)
	}
	if err := database.FailGeneratedAsset(ctx, asset.ID, job.ID, "source_unavailable", "The media file was unavailable."); err != nil {
		t.Fatalf("fail fingerprint asset: %v", err)
	}

	targets, err = database.ListMissingFingerprintGenerationTargets(ctx, 10)
	if err != nil || len(targets) != 1 || targets[0].BlobID != work.BlobID {
		t.Fatalf("transient failure was not eligible for repair: %#v, %v", targets, err)
	}
}

func TestTerminalFingerprintFailureReleasesMetadataDiscoveryFallback(t *testing.T) {
	t.Parallel()
	database := openReconciliationDatabase(t)
	ctx := context.Background()
	library := createReconciliationLibrary(t, database, "Fingerprint metadata fallback")
	source := createReconciliationSource(t, database, library.ID, "Media", t.TempDir())
	provider, err := database.CreateMetadataProviderWithCredential(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "stashdb", Name: "StashDB", Version: "stash-box-v1",
		Adapter: storage.MetadataProviderAdapterStashBox, ContentProfile: storage.MetadataContentProfileAdult,
		Endpoint: "https://stashdb.org/graphql", AllowedFields: []string{"external_alias", "title"},
		RequestBudget: 25,
	}, "nonce", "ciphertext", "operator", true)
	if err != nil {
		t.Fatalf("connect fingerprint provider: %v", err)
	}
	if _, err := database.UpdateMetadataProviderPolicy(ctx, provider.ID, storage.UpdateMetadataProviderPolicyParams{
		OutboundEnabled: true, IncludeFingerprints: true, RefreshIntervalHours: 24,
		ContentProfile: storage.MetadataContentProfileAdult,
	}, "operator"); err != nil {
		t.Fatalf("enable provider fingerprints: %v", err)
	}
	observeReconciliationFile(t, database, library.ID, source.ID, "Studio - Unmatched Scene.mp4", strings.Repeat("f", 64), 100)
	work, err := database.ClaimPendingInspection(ctx)
	if err != nil {
		t.Fatalf("claim inspection: %v", err)
	}
	if err := database.CompleteInspection(ctx, storage.InspectionResult{BlobID: work.BlobID,
		Container: "mp4", VideoCodec: "h264", Width: 1920, Height: 1080, DurationMS: 60_000}); err != nil {
		t.Fatalf("complete inspection: %v", err)
	}
	now := time.Now().UTC().Add(time.Second)
	// Discovery tries oshash at once instead of waiting for the pHash.
	early, err := database.ListDueMetadataProviderRefreshTargets(ctx, now, 100)
	if err != nil || len(early) != 1 || early[0].Purpose != "discovery" || early[0].EntityKind != "scene" {
		t.Fatalf("discovery must not wait for the fingerprint: %#v, %v", early, err)
	}
	fingerprintTargets, err := database.ListMissingFingerprintGenerationTargets(ctx, 10)
	if err != nil || len(fingerprintTargets) != 1 {
		t.Fatalf("fingerprint target = %#v, %v", fingerprintTargets, err)
	}
	asset, job, created, err := database.RequestSeekAsset(ctx, library.ID, work.BlobID, "terminal-phash",
		storage.SeekAssetParameters{Kind: storage.SeekAssetFingerprint, RenditionID: fingerprintTargets[0].RenditionID,
			IntervalMS: 10_000})
	if err != nil || !created {
		t.Fatalf("request fingerprint asset: %#v %#v created=%t err=%v", asset, job, created, err)
	}
	if _, err := database.ClaimGeneratedAsset(ctx, asset.ID, job.ID); err != nil {
		t.Fatalf("claim fingerprint asset: %v", err)
	}
	if err := database.StartGeneratedAssetAttempt(ctx, asset.ID, job.ID, "software", "software:default"); err != nil {
		t.Fatalf("start fingerprint attempt: %v", err)
	}
	if err := database.FailGeneratedAsset(ctx, asset.ID, job.ID, "media_decode_failed", "The media could not be decoded."); err != nil {
		t.Fatalf("fail fingerprint asset: %v", err)
	}
	targets, err := database.ListDueMetadataProviderRefreshTargets(ctx, now.Add(time.Second), 100)
	if err != nil || len(targets) != 1 || targets[0].EntityID == "" || targets[0].ProviderID != provider.ID {
		t.Fatalf("terminal fingerprint failure did not release metadata fallback: %#v, %v", targets, err)
	}
	regenerated, interactiveJob, created, err := database.RegenerateThumbnail(ctx, library.ID, asset.ID,
		"force-scene-fingerprint:scene-1:retry", true)
	if err != nil || !created || regenerated.JobID != interactiveJob.ID ||
		!strings.Contains(string(interactiveJob.RequestJSON), `"interactive":true`) {
		t.Fatalf("forced terminal fingerprint did not enter interactive lane: %#v %#v %v %v",
			regenerated, interactiveJob, created, err)
	}
	interactive, err := database.ListRunnableGeneratedAssetJobs(ctx, storage.GeneratedAssetJobLaneInteractive, 10)
	if err != nil || len(interactive) != 1 || interactive[0].ID != interactiveJob.ID {
		t.Fatalf("forced terminal fingerprint was not interactively runnable: %#v, %v", interactive, err)
	}
}

func TestGeneratedFingerprintAndAssetCompletionAreAtomic(t *testing.T) {
	t.Parallel()
	database := openReconciliationDatabase(t)
	ctx := context.Background()
	library := createReconciliationLibrary(t, database, "Atomic fingerprints")
	source := createReconciliationSource(t, database, library.ID, "Media", t.TempDir())
	observeReconciliationFile(t, database, library.ID, source.ID, "Atomic Movie.mp4", strings.Repeat("d", 64), 100)
	work, err := database.ClaimPendingInspection(ctx)
	if err != nil {
		t.Fatalf("claim inspection: %v", err)
	}
	if err := database.CompleteInspection(ctx, storage.InspectionResult{BlobID: work.BlobID,
		Container: "mp4", VideoCodec: "h264", Width: 1280, Height: 720, DurationMS: 30_000}); err != nil {
		t.Fatalf("complete inspection: %v", err)
	}
	targets, err := database.ListMissingFingerprintGenerationTargets(ctx, 10)
	if err != nil || len(targets) != 1 {
		t.Fatalf("fingerprint target = %#v, %v", targets, err)
	}
	asset, job, created, err := database.RequestSeekAsset(ctx, library.ID, work.BlobID, "atomic-phash",
		storage.SeekAssetParameters{Kind: storage.SeekAssetFingerprint, RenditionID: targets[0].RenditionID,
			IntervalMS: 10_000})
	if err != nil || !created {
		t.Fatalf("request fingerprint asset: %#v %#v created=%t err=%v", asset, job, created, err)
	}
	if _, err := database.ClaimGeneratedAsset(ctx, asset.ID, job.ID); err != nil {
		t.Fatalf("claim fingerprint asset: %v", err)
	}
	if err := database.StartGeneratedAssetAttempt(ctx, asset.ID, job.ID, "software",
		"software:default:perceptual_fingerprint:ffmpeg"); err != nil {
		t.Fatalf("start fingerprint attempt: %v", err)
	}
	_, err = database.CompleteGeneratedAssetWithFingerprints(ctx, asset.ID, job.ID, asset.ID+".json",
		strings.Repeat("a", 64), 100, work.BlobID, []storage.MediaFingerprintInput{{
			Algorithm: storage.FingerprintStashVideoPHash, AlgorithmVersion: storage.FingerprintPHashVersion,
			Value: "invalid", DurationMS: 30_000,
		}})
	if !errors.Is(err, storage.ErrMediaFingerprintInvalid) {
		t.Fatalf("invalid atomic completion error = %v", err)
	}
	stored, err := database.GetGeneratedAsset(ctx, library.ID, asset.ID)
	if err != nil || stored.Status != string(storage.GeneratedAssetRunning) {
		t.Fatalf("failed fingerprint partially completed asset: %#v, %v", stored, err)
	}
	fingerprints, err := database.ListMediaFingerprints(ctx, work.BlobID)
	if err != nil || len(fingerprints) != 0 {
		t.Fatalf("failed completion published fingerprint: %#v, %v", fingerprints, err)
	}
	stored, err = database.CompleteGeneratedAssetWithFingerprints(ctx, asset.ID, job.ID, asset.ID+".json",
		strings.Repeat("b", 64), 100, work.BlobID, []storage.MediaFingerprintInput{{
			Algorithm: storage.FingerprintStashVideoPHash, AlgorithmVersion: storage.FingerprintPHashVersion,
			Value: "0123456789abcdef", DurationMS: 30_000,
		}})
	if err != nil || stored.Status != string(storage.GeneratedAssetReady) {
		t.Fatalf("complete fingerprint atomically: %#v, %v", stored, err)
	}
	fingerprints, err = database.ListMediaFingerprints(ctx, work.BlobID)
	if err != nil || len(fingerprints) != 1 || fingerprints[0].Value != "0123456789abcdef" {
		t.Fatalf("atomic fingerprint = %#v, %v", fingerprints, err)
	}
}

func TestFingerprintTargetPagesWalkEveryBlobAndSkipVideosTooLongToFingerprint(t *testing.T) {
	t.Parallel()
	assertFingerprintTargetPages(t, openReconciliationDatabase(t))
}

func TestPostgresFingerprintTargetPages(t *testing.T) {
	t.Parallel()
	assertFingerprintTargetPages(t, openPostgresTestDatabase(t))
}

func openPostgresTestDatabase(t *testing.T) *storage.Database {
	t.Helper()
	dsn := isolatedPostgresDSN(t)
	database, err := storage.Open(context.Background(), storage.Config{DSN: dsn})
	if err != nil {
		t.Fatalf("open postgres database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	return database
}

func assertFingerprintTargetPages(t *testing.T, database *storage.Database) {
	t.Helper()
	ctx := context.Background()
	library := createReconciliationLibrary(t, database, "Fingerprint pages")
	source := createReconciliationSource(t, database, library.ID, "Media", t.TempDir())
	durations := []int64{60_000, storage.MaxFingerprintableDurationMS + 1, 30_000, storage.MaxFingerprintableDurationMS}
	expected := map[string]bool{}
	for index, durationMS := range durations {
		now := time.Now().UTC()
		if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: library.ID,
			SourceID: source.ID, RelativePath: "Movie " + string(rune('A'+index)) + ".mp4",
			SHA256: strings.Repeat(string(rune('a'+index)), 64), Size: 100, ModifiedAt: now, ObservedAt: now}}); err != nil {
			t.Fatalf("observe fixture: %v", err)
		}
		work, err := database.ClaimPendingInspection(ctx)
		if err != nil {
			t.Fatalf("claim inspection: %v", err)
		}
		if err := database.CompleteInspection(ctx, storage.InspectionResult{BlobID: work.BlobID,
			Container: "mp4", VideoCodec: "h264", Width: 1280, Height: 720, DurationMS: durationMS}); err != nil {
			t.Fatalf("complete inspection: %v", err)
		}
		if durationMS <= storage.MaxFingerprintableDurationMS {
			expected[work.BlobID] = true
		}
	}
	seen := map[string]bool{}
	cursor := ""
	for pages := 0; ; pages++ {
		if pages > len(durations) {
			t.Fatal("fingerprint target pages did not reach the end")
		}
		targets, next, err := database.ListFingerprintGenerationTargetPage(ctx, storage.FingerprintTargetPage{
			LibraryID: library.ID, AfterBlobID: cursor, Limit: 1})
		if err != nil {
			t.Fatalf("list page: %v", err)
		}
		for _, target := range targets {
			if seen[target.BlobID] {
				t.Fatalf("blob %s was listed twice", target.BlobID)
			}
			seen[target.BlobID] = true
		}
		if next == "" {
			break
		}
		cursor = next
	}
	if len(seen) != len(expected) {
		t.Fatalf("paged targets = %v, want %v", seen, expected)
	}
	for blobID := range expected {
		if !seen[blobID] {
			t.Fatalf("fingerprintable blob %s was never listed", blobID)
		}
	}
	other, _, err := database.ListFingerprintGenerationTargetPage(ctx, storage.FingerprintTargetPage{
		LibraryID: "00000000-0000-0000-0000-000000000000", Limit: 10})
	if err != nil || len(other) != 0 {
		t.Fatalf("another library listed targets: %#v, %v", other, err)
	}
}

func TestReadyFingerprintReenrollsUnmatchedSceneForDiscovery(t *testing.T) {
	t.Parallel()
	database := openReconciliationDatabase(t)
	ctx := context.Background()
	library := createReconciliationLibrary(t, database, "Fingerprint rediscovery")
	source := createReconciliationSource(t, database, library.ID, "Media", t.TempDir())
	provider, err := database.CreateMetadataProviderWithCredential(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "stashdb", Name: "StashDB", Version: "stash-box-v1",
		Adapter: storage.MetadataProviderAdapterStashBox, ContentProfile: storage.MetadataContentProfileAdult,
		Endpoint: "https://stashdb.org/graphql", AllowedFields: []string{"external_alias", "title"},
		RequestBudget: 25,
	}, "nonce", "ciphertext", "operator", true)
	if err != nil {
		t.Fatalf("connect provider: %v", err)
	}
	if _, err := database.UpdateMetadataProviderPolicy(ctx, provider.ID, storage.UpdateMetadataProviderPolicyParams{
		OutboundEnabled: true, IncludeFingerprints: true, RefreshIntervalHours: 24,
		ContentProfile: storage.MetadataContentProfileAdult,
	}, "operator"); err != nil {
		t.Fatalf("enable provider fingerprints: %v", err)
	}
	observeReconciliationFile(t, database, library.ID, source.ID, "Studio - Unmatched.mp4", strings.Repeat("e", 64), 100)
	work, err := database.ClaimPendingInspection(ctx)
	if err != nil {
		t.Fatalf("claim inspection: %v", err)
	}
	if err := database.CompleteInspection(ctx, storage.InspectionResult{BlobID: work.BlobID,
		Container: "mp4", VideoCodec: "h264", Width: 1920, Height: 1080, DurationMS: 60_000}); err != nil {
		t.Fatalf("complete inspection: %v", err)
	}
	now := time.Now().UTC().Add(time.Second)
	due, err := database.ListDueMetadataProviderRefreshTargets(ctx, now, 100)
	if err != nil || len(due) != 1 {
		t.Fatalf("first discovery target = %#v, %v", due, err)
	}
	// The oshash attempt ran and found nothing.
	if err := database.MarkMetadataProviderRefreshScheduled(ctx, due[0], now); err != nil {
		t.Fatalf("schedule first discovery: %v", err)
	}
	if due, err := database.ListDueMetadataProviderRefreshTargets(ctx, now.Add(time.Second), 100); err != nil || len(due) != 0 {
		t.Fatalf("discovery was due again before the pHash: %#v, %v", due, err)
	}
	targets, err := database.ListMissingFingerprintGenerationTargets(ctx, 10)
	if err != nil || len(targets) != 1 {
		t.Fatalf("fingerprint target = %#v, %v", targets, err)
	}
	asset, job, _, err := database.RequestSeekAsset(ctx, library.ID, work.BlobID, "rediscovery-phash",
		storage.SeekAssetParameters{Kind: storage.SeekAssetFingerprint, RenditionID: targets[0].RenditionID,
			IntervalMS: 10_000})
	if err != nil {
		t.Fatalf("request fingerprint: %v", err)
	}
	if _, err := database.ClaimGeneratedAsset(ctx, asset.ID, job.ID); err != nil {
		t.Fatalf("claim fingerprint: %v", err)
	}
	if err := database.StartGeneratedAssetAttempt(ctx, asset.ID, job.ID, "software",
		"software:default:perceptual_fingerprint:ffmpeg"); err != nil {
		t.Fatalf("start fingerprint: %v", err)
	}
	if _, err := database.CompleteGeneratedAssetWithFingerprints(ctx, asset.ID, job.ID, asset.ID+".json",
		strings.Repeat("a", 64), 100, work.BlobID, []storage.MediaFingerprintInput{{
			Algorithm: storage.FingerprintStashVideoPHash, AlgorithmVersion: storage.FingerprintPHashVersion,
			Value: "0123456789abcdef", DurationMS: 60_000,
		}}); err != nil {
		t.Fatalf("complete fingerprint: %v", err)
	}
	due, err = database.ListDueMetadataProviderRefreshTargets(ctx, time.Now().UTC().Add(time.Second), 100)
	if err != nil || len(due) != 1 || due[0].Purpose != "discovery" || due[0].ProviderID != provider.ID {
		t.Fatalf("a ready pHash must retry discovery for the unmatched scene: %#v, %v", due, err)
	}
}
