package storage_test

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// currentPHashRecipe is the shipped, preferred recipe and stashV0311PHashRecipe
// the superseded one whose rows stand in during the backfill;
// nextPHashRecipe is a test-only stand-in for a future Stash recipe. It is
// never shipped.
var (
	currentPHashRecipe = storage.PHashRecipe{AlgorithmVersion: storage.FingerprintPHashVersion,
		GeneratorVersion: "stash-video-phash-v2"}
	stashV0311PHashRecipe = storage.PHashRecipe{AlgorithmVersion: storage.FingerprintPHashVersionStashV0311,
		GeneratorVersion: "stash-video-phash-v1"}
	shippedPHashRecipes = []storage.PHashRecipe{currentPHashRecipe, stashV0311PHashRecipe}
	nextPHashRecipe     = storage.PHashRecipe{AlgorithmVersion: "stash-v9.99.0-transition-test-v2",
		GeneratorVersion: "stash-video-phash-transition-test-v2"}
)

func TestShippedPHashRecipesPreferStashV0320(t *testing.T) {
	t.Parallel()
	if currentPHashRecipe.AlgorithmVersion != "stash-v0.32.0-exact-v1" ||
		stashV0311PHashRecipe.AlgorithmVersion != "stash-v0.31.1-exact-v1" {
		t.Fatalf("shipped versions = %q, %q", currentPHashRecipe.AlgorithmVersion, stashV0311PHashRecipe.AlgorithmVersion)
	}
	if got := storage.SupportedPHashRecipes(); !slices.Equal(got, shippedPHashRecipes) {
		t.Fatalf("supported pHash recipes = %#v, want %#v", got, shippedPHashRecipes)
	}
	if storage.PreferredPHashRecipe() != currentPHashRecipe {
		t.Fatalf("preferred pHash recipe = %#v", storage.PreferredPHashRecipe())
	}
}

func TestPHashRecipeOverrideRejectsReusedVersionStrings(t *testing.T) {
	for name, recipes := range map[string][]storage.PHashRecipe{
		"no recipes":               nil,
		"reused algorithm version": {nextPHashRecipe, {AlgorithmVersion: nextPHashRecipe.AlgorithmVersion, GeneratorVersion: "other"}},
		"reused generator version": {nextPHashRecipe, {AlgorithmVersion: "other", GeneratorVersion: nextPHashRecipe.GeneratorVersion}},
		"empty generator version":  {{AlgorithmVersion: "other"}},
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("an invalid recipe list was accepted")
				}
				if got := storage.SupportedPHashRecipes(); !slices.Equal(got, shippedPHashRecipes) {
					t.Fatalf("a rejected override changed the recipes: %#v", got)
				}
			}()
			storage.OverridePHashRecipesForTest(t, recipes...)
		})
	}
}

func TestPHashVersionTransition(t *testing.T) {
	dsn := storagetest.DSN(t)
	assertPHashVersionTransition(t, func(t *testing.T) *storage.Database {
		database, err := storage.Open(context.Background(), storage.Config{DSN: dsn})
		if err != nil {
			t.Fatalf("open database: %v", err)
		}
		t.Cleanup(func() { _ = database.Close() })
		return database
	})
}

type phashTransitionVideo struct {
	name, blobID, renditionID, sceneID string
}

// assertPHashVersionTransition walks one library from the shipped recipe to a
// second recipe and back. open opens the same database each time it is called,
// so a second call stands in for a server restart. It starts from the
// preferred shipped recipe alone, so the walk is the same for every future
// recipe.
func assertPHashVersionTransition(t *testing.T, open func(*testing.T) *storage.Database) {
	ctx := context.Background()
	storage.OverridePHashRecipesForTest(t, currentPHashRecipe)
	database := open(t)
	library := createReconciliationLibrary(t, database, "pHash transition")
	source := createReconciliationSource(t, database, library.ID, "Media", t.TempDir())
	names := []string{"both", "retry", "terminal", "queued", "new-only"}
	videos := map[string]*phashTransitionVideo{}
	for index, name := range names {
		now := time.Now().UTC()
		if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: library.ID, SourceID: source.ID,
			RelativePath: name + ".mp4", SHA256: strings.Repeat(string(rune('a'+index)), 64), Size: 100,
			ModifiedAt: now, ObservedAt: now}}); err != nil {
			t.Fatalf("observe %s: %v", name, err)
		}
		work, err := database.ClaimPendingInspection(ctx)
		if err != nil {
			t.Fatalf("claim inspection: %v", err)
		}
		if err := database.CompleteInspection(ctx, storage.InspectionResult{BlobID: work.BlobID, Container: "mp4",
			VideoCodec: "h264", Width: 1280, Height: 720, DurationMS: 60_000}); err != nil {
			t.Fatalf("complete inspection: %v", err)
		}
		videos[name] = &phashTransitionVideo{name: name, blobID: work.BlobID}
	}
	signatures, err := database.ListDedupeSceneSignatures(ctx, library.ID, 10)
	if err != nil || len(signatures) != len(names) {
		t.Fatalf("scene signatures = %#v, %v", signatures, err)
	}
	for _, signature := range signatures {
		for _, video := range videos {
			if signature.Renditions[0].BlobID == video.blobID {
				video.sceneID = signature.SceneID
			}
		}
	}
	studio, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{LibraryID: library.ID,
		Kind: storage.CatalogEntityStudio, Name: "Studio"})
	if err != nil {
		t.Fatalf("create studio: %v", err)
	}
	for _, video := range videos {
		if err := database.SetSceneCatalogEntities(ctx, video.sceneID, storage.CatalogEntityStudio,
			[]string{studio.ID}); err != nil {
			t.Fatalf("link studio: %v", err)
		}
	}
	targets := phashTargets(t, database, library.ID)
	for _, video := range videos {
		video.renditionID = targets[video.blobID]
		if video.renditionID == "" || video.sceneID == "" {
			t.Fatalf("video %s has no fingerprint target or scene", video.name)
		}
	}
	// Each phase checks that recovery, the missing filter, scene fingerprint
	// selection and dedupe agree about which blobs have which version.
	type expectation struct {
		targets      []string
		missing      []string
		usable       map[string]string
		sceneVersion map[string][]string
		// studio defaults to missing.
		studio []string
	}
	check := func(t *testing.T, database *storage.Database, phase string, want expectation) {
		t.Helper()
		gotTargets := []string{}
		for blobID := range phashTargets(t, database, library.ID) {
			gotTargets = append(gotTargets, videoName(videos, blobID))
		}
		slices.Sort(gotTargets)
		slices.Sort(want.targets)
		if !slices.Equal(gotTargets, want.targets) {
			t.Fatalf("%s: recovery targets = %v, want %v", phase, gotTargets, want.targets)
		}
		page, err := database.ListScenesPage(ctx, storage.ListScenesPageParams{LibraryID: library.ID, Limit: 50,
			FingerprintMissing: true})
		if err != nil {
			t.Fatalf("%s: list missing: %v", phase, err)
		}
		gotMissing := []string{}
		for _, item := range page.Items {
			gotMissing = append(gotMissing, videoNameByScene(videos, item.ID))
		}
		slices.Sort(gotMissing)
		slices.Sort(want.missing)
		if !slices.Equal(gotMissing, want.missing) || page.Total != int64(len(want.missing)) {
			t.Fatalf("%s: missing-fingerprint scenes = %v (total %d), want %v", phase, gotMissing, page.Total, want.missing)
		}
		signatures, err := database.ListDedupeSceneSignatures(ctx, library.ID, 10)
		if err != nil {
			t.Fatalf("%s: dedupe signatures: %v", phase, err)
		}
		for _, signature := range signatures {
			name := videoNameByScene(videos, signature.SceneID)
			gotVersions := []string{}
			for _, phash := range signature.Renditions[0].PHashes {
				gotVersions = append(gotVersions, phash.Version)
			}
			wantVersions := want.sceneVersion[name]
			if wantVersions == nil {
				wantVersions = []string{}
			}
			if !slices.Equal(gotVersions, wantVersions) {
				t.Fatalf("%s: dedupe pHash versions of %s = %v, want %v (preferred first)", phase, name,
					gotVersions, wantVersions)
			}
		}
		// A studio refresh fingerprints exactly the scenes with nothing usable
		// whose preferred work has not concluded.
		studioTargets, err := database.ListStudioMissingFingerprintTargets(ctx, library.ID, studio.ID)
		if err != nil {
			t.Fatalf("%s: studio targets: %v", phase, err)
		}
		gotStudio := []string{}
		for _, target := range studioTargets.Targets {
			gotStudio = append(gotStudio, videoName(videos, target.BlobID))
		}
		slices.Sort(gotStudio)
		wantStudio := want.studio
		if wantStudio == nil {
			wantStudio = want.missing
		}
		if !slices.Equal(gotStudio, wantStudio) {
			t.Fatalf("%s: studio refresh targets = %v, want %v", phase, gotStudio, wantStudio)
		}
		for _, video := range videos {
			rows, err := database.ListSceneMediaFingerprints(ctx, video.sceneID, 64)
			if err != nil {
				t.Fatalf("%s: scene fingerprints: %v", phase, err)
			}
			_, usable := want.usable[video.name]
			if usable != (len(rows) > 0) {
				t.Fatalf("%s: scene %s fingerprint rows = %#v, usable %t", phase, video.name, rows, usable)
			}
			processing, err := database.GetSceneProcessingStatus(ctx, library.ID, video.sceneID)
			if err != nil {
				t.Fatalf("%s: processing status: %v", phase, err)
			}
			if usable != (processing.Fingerprint.State == "ready") {
				t.Fatalf("%s: scene %s fingerprint processing = %#v, usable %t", phase, video.name,
					processing.Fingerprint, usable)
			}
		}
	}

	// The shipped recipe alone: four blobs get the current pHash through the
	// ordinary asset lifecycle, one never does.
	oldValues := map[string]string{"both": "1111111111111111", "retry": "2222222222222222",
		"terminal": "3333333333333333", "queued": "4444444444444444"}
	for name, value := range oldValues {
		asset := requestPHash(t, database, library.ID, videos[name], currentPHashRecipe)
		completePHash(t, database, asset, videos[name].blobID, currentPHashRecipe, value)
	}
	baseline := oldPHashRows(t, database, videos)
	if len(baseline) != 4 {
		t.Fatalf("stored current pHashes = %#v", baseline)
	}
	allButNewOnly := map[string]string{"both": "", "retry": "", "terminal": "", "queued": ""}
	oldOnly := []string{storage.FingerprintPHashVersion}
	check(t, database, "old only", expectation{targets: []string{"new-only"}, missing: []string{"new-only"},
		usable: allButNewOnly, sceneVersion: map[string][]string{"both": oldOnly, "retry": oldOnly,
			"terminal": oldOnly, "queued": oldOnly}})

	// A second recipe arrives. Recovery queues every blob without it, even
	// those whose old asset is ready, while matching keeps using old values.
	storage.OverridePHashRecipesForTest(t, nextPHashRecipe, currentPHashRecipe)
	check(t, database, "transition start", expectation{targets: names, missing: []string{"new-only"},
		usable: allButNewOnly, sceneVersion: map[string][]string{"both": oldOnly, "retry": oldOnly,
			"terminal": oldOnly, "queued": oldOnly}})

	both := requestPHash(t, database, library.ID, videos["both"], nextPHashRecipe)
	if both.GeneratorVersion != nextPHashRecipe.GeneratorVersion {
		t.Fatalf("recovery requested generator %q, want %q", both.GeneratorVersion, nextPHashRecipe.GeneratorVersion)
	}
	completePHash(t, database, both, videos["both"].blobID, nextPHashRecipe, "aaaaaaaaaaaaaaaa")
	newOnly := requestPHash(t, database, library.ID, videos["new-only"], nextPHashRecipe)
	completePHash(t, database, newOnly, videos["new-only"].blobID, nextPHashRecipe, "eeeeeeeeeeeeeeee")
	failPHash(t, database, requestPHash(t, database, library.ID, videos["retry"], nextPHashRecipe),
		"software_generation_failed")
	terminal := requestPHash(t, database, library.ID, videos["terminal"], nextPHashRecipe)
	failPHash(t, database, terminal, "media_damaged")
	queued := requestPHash(t, database, library.ID, videos["queued"], nextPHashRecipe)

	transition := expectation{
		// A repairable failure is repaired; a content-invalid failure, queued
		// work and completed blobs are left alone. The damaged source proved
		// the older value wrong, so it no longer stands in: the blob is
		// missing, but a studio refresh does not queue it again.
		targets: []string{"retry"},
		missing: []string{"terminal"},
		studio:  []string{},
		usable:  map[string]string{"both": "", "retry": "", "queued": "", "new-only": ""},
		sceneVersion: map[string][]string{
			"both": {nextPHashRecipe.AlgorithmVersion, storage.FingerprintPHashVersion}, "retry": oldOnly,
			"queued": oldOnly, "new-only": {nextPHashRecipe.AlgorithmVersion}},
	}
	check(t, database, "transition", transition)
	assertOldPHashRowsUnchanged(t, database, videos, baseline)
	status, err := database.GetLibraryFingerprintStatus(ctx, library.ID, time.Now().UTC())
	if err != nil || status.Videos != 5 || status.WithFingerprint != 2 || status.Missing != 3 ||
		status.Queueable != 1 || status.Queued != 1 || status.Failed != 2 || status.CompletedLast24Hours != 2 {
		t.Fatalf("transition status = %#v, %v", status, err)
	}

	// A restart resumes the same backfill: nothing completed or queued is
	// requested again.
	restarted := open(t)
	check(t, restarted, "restarted transition", transition)
	again := requestPHash(t, restarted, library.ID, videos["queued"], nextPHashRecipe)
	if again.ID != queued.ID {
		t.Fatalf("restarted recovery created a second queued asset %s, want %s", again.ID, queued.ID)
	}
	repaired, _, _, err := restarted.RegenerateThumbnail(ctx, library.ID, terminal.ID, "retry-terminal", false)
	if err != nil {
		t.Fatalf("retry terminal failure: %v", err)
	}
	// Retrying reopens the fallback until the retried work concludes.
	reopened := transition
	reopened.missing, reopened.studio = []string{}, nil
	reopened.usable = map[string]string{"both": "", "retry": "", "terminal": "", "queued": "", "new-only": ""}
	reopened.sceneVersion = maps.Clone(transition.sceneVersion)
	reopened.sceneVersion["terminal"] = oldOnly
	check(t, restarted, "terminal retry queued", reopened)
	completePHash(t, restarted, repaired, videos["terminal"].blobID, nextPHashRecipe, "cccccccccccccccc")
	reopened.sceneVersion["terminal"] = []string{nextPHashRecipe.AlgorithmVersion, storage.FingerprintPHashVersion}
	check(t, restarted, "transition after retry", reopened)
	assertOldPHashRowsUnchanged(t, restarted, videos, baseline)

	// Rolling back to the shipped recipe ignores the second recipe's rows,
	// which stay stored, and gives the new-only blob the old recipe again.
	storage.OverridePHashRecipesForTest(t, currentPHashRecipe)
	check(t, restarted, "rollback", expectation{targets: []string{"new-only"}, missing: []string{"new-only"},
		usable: allButNewOnly, sceneVersion: map[string][]string{"both": oldOnly, "retry": oldOnly,
			"terminal": oldOnly, "queued": oldOnly}})
	if _, err := restarted.PruneSupersededGeneratedAssets(ctx, time.Now().UTC(), 100); err != nil {
		t.Fatalf("prune superseded assets: %v", err)
	}
	for _, kept := range []storage.GeneratedAsset{both, newOnly} {
		asset, err := restarted.GetGeneratedAsset(ctx, library.ID, kept.ID)
		if err != nil || asset.Status != string(storage.GeneratedAssetReady) {
			t.Fatalf("a ready second-recipe asset was not kept: %#v, %v", asset, err)
		}
	}
	if asset, err := restarted.GetGeneratedAsset(ctx, library.ID, queued.ID); err == nil &&
		asset.Status == string(storage.GeneratedAssetPending) {
		t.Fatalf("queued second-recipe work survived the rollback: %#v", asset)
	}
	rows, err := restarted.ListMediaFingerprints(ctx, videos["new-only"].blobID)
	if err != nil || len(rows) != 1 || rows[0].AlgorithmVersion != nextPHashRecipe.AlgorithmVersion ||
		rows[0].Value != "eeeeeeeeeeeeeeee" {
		t.Fatalf("rollback changed the second recipe's stored rows: %#v, %v", rows, err)
	}
	rollbackAsset := requestPHash(t, restarted, library.ID, videos["new-only"], currentPHashRecipe)
	completePHash(t, restarted, rollbackAsset, videos["new-only"].blobID, currentPHashRecipe, "5555555555555555")
	check(t, restarted, "rollback backfilled", expectation{targets: []string{}, missing: []string{},
		usable: map[string]string{"both": "", "retry": "", "terminal": "", "queued": "", "new-only": ""},
		sceneVersion: map[string][]string{"both": oldOnly, "retry": oldOnly, "terminal": oldOnly,
			"queued": oldOnly, "new-only": oldOnly}})
	assertOldPHashRowsUnchanged(t, restarted, videos, baseline)
}

func phashTargets(t *testing.T, database *storage.Database, libraryID string) map[string]string {
	t.Helper()
	targets, _, err := database.ListFingerprintGenerationTargetPage(context.Background(),
		storage.FingerprintTargetPage{LibraryID: libraryID, Limit: 50})
	if err != nil {
		t.Fatalf("list fingerprint targets: %v", err)
	}
	result := map[string]string{}
	for _, target := range targets {
		result[target.BlobID] = target.RenditionID
	}
	return result
}

func videoName(videos map[string]*phashTransitionVideo, blobID string) string {
	for _, video := range videos {
		if video.blobID == blobID {
			return video.name
		}
	}
	return blobID
}

func videoNameByScene(videos map[string]*phashTransitionVideo, sceneID string) string {
	for _, video := range videos {
		if video.sceneID == sceneID {
			return video.name
		}
	}
	return sceneID
}

// requestPHash requests the background fingerprint asset exactly as recovery
// does, and checks it was requested with the recipe's generator.
func requestPHash(t *testing.T, database *storage.Database, libraryID string, video *phashTransitionVideo,
	recipe storage.PHashRecipe) storage.GeneratedAsset {
	t.Helper()
	asset, _, _, err := database.RequestSeekAsset(context.Background(), libraryID, video.blobID,
		"stash-compatible-video-phash-"+video.blobID, storage.SeekAssetParameters{RenditionID: video.renditionID,
			Kind: storage.SeekAssetFingerprint, IntervalMS: 10_000})
	if err != nil {
		t.Fatalf("request %s pHash: %v", video.name, err)
	}
	if asset.GeneratorVersion != recipe.GeneratorVersion {
		t.Fatalf("%s pHash asset generator = %q, want %q", video.name, asset.GeneratorVersion, recipe.GeneratorVersion)
	}
	return asset
}

func completePHash(t *testing.T, database *storage.Database, asset storage.GeneratedAsset, blobID string,
	recipe storage.PHashRecipe, value string) {
	t.Helper()
	ctx := context.Background()
	if _, err := database.ClaimGeneratedAsset(ctx, asset.ID, asset.JobID); err != nil {
		t.Fatalf("claim pHash asset: %v", err)
	}
	if _, err := database.CompleteGeneratedAssetWithFingerprints(ctx, asset.ID, asset.JobID, asset.ID+".json",
		strings.Repeat("f", 64), 10, blobID, []storage.MediaFingerprintInput{{Algorithm: storage.FingerprintStashVideoPHash,
			AlgorithmVersion: recipe.AlgorithmVersion, Value: value, DurationMS: 60_000}}); err != nil {
		t.Fatalf("complete pHash asset: %v", err)
	}
}

func failPHash(t *testing.T, database *storage.Database, asset storage.GeneratedAsset, code string) {
	t.Helper()
	ctx := context.Background()
	if _, err := database.ClaimGeneratedAsset(ctx, asset.ID, asset.JobID); err != nil {
		t.Fatalf("claim pHash asset: %v", err)
	}
	if err := database.StartGeneratedAssetAttempt(ctx, asset.ID, asset.JobID, "software", "software:default"); err != nil {
		t.Fatalf("start pHash attempt: %v", err)
	}
	if err := database.FailGeneratedAsset(ctx, asset.ID, asset.JobID, code, "The pHash failed."); err != nil {
		t.Fatalf("fail pHash asset: %v", err)
	}
}

func oldPHashRows(t *testing.T, database *storage.Database, videos map[string]*phashTransitionVideo) map[string]storage.MediaFingerprint {
	t.Helper()
	result := map[string]storage.MediaFingerprint{}
	for _, video := range videos {
		rows, err := database.ListMediaFingerprints(context.Background(), video.blobID)
		if err != nil {
			t.Fatalf("list fingerprints: %v", err)
		}
		for _, row := range rows {
			if row.Algorithm == storage.FingerprintStashVideoPHash && row.AlgorithmVersion == storage.FingerprintPHashVersion {
				result[video.name] = row
			}
		}
	}
	return result
}

// assertOldPHashRowsUnchanged proves no stash-v0.31.1-exact-v1 row was
// rewritten: value, duration and observation time are exactly as first stored.
func assertOldPHashRowsUnchanged(t *testing.T, database *storage.Database, videos map[string]*phashTransitionVideo,
	baseline map[string]storage.MediaFingerprint) {
	t.Helper()
	current := oldPHashRows(t, database, videos)
	for name, row := range baseline {
		got, found := current[name]
		if !found || got.Value != row.Value || got.DurationMS != row.DurationMS || !got.ObservedAt.Equal(row.ObservedAt) {
			t.Fatalf("stored %s pHash of %s changed: %#v, was %#v", storage.FingerprintPHashVersion, name, got, row)
		}
	}
}

func TestPHashTransitionEnrollsDiscoveryOnlyWhenTheSentPHashChanges(t *testing.T) {
	assertPHashTransitionDiscoveryEnrollment(t, storagetest.Open(t))
}

// assertPHashTransitionDiscoveryEnrollment walks the shipped transition from
// Stash v0.31.1 values to v0.32.0 values. Only a backfilled value that differs
// from the old one re-queues discovery, and dispatch runs those discoveries
// one backfill interval apart per provider so stash-box is never flooded.
func assertPHashTransitionDiscoveryEnrollment(t *testing.T, database *storage.Database) {
	ctx := context.Background()
	storage.OverridePHashRecipesForTest(t, stashV0311PHashRecipe)
	database.SetPHashBackfillDiscoveryInterval(10 * time.Second)
	library := createReconciliationLibrary(t, database, "pHash transition discovery")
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
	blobs := map[string]string{}
	for index, name := range []string{"same", "changed", "also-changed"} {
		observeReconciliationFile(t, database, library.ID, source.ID, "Studio - "+name+".mp4",
			strings.Repeat(string(rune('c'+index)), 64), 100)
		work, err := database.ClaimPendingInspection(ctx)
		if err != nil {
			t.Fatalf("claim inspection: %v", err)
		}
		if err := database.CompleteInspection(ctx, storage.InspectionResult{BlobID: work.BlobID,
			Container: "mp4", VideoCodec: "h264", Width: 1920, Height: 1080, DurationMS: 60_000}); err != nil {
			t.Fatalf("complete inspection: %v", err)
		}
		blobs[name] = work.BlobID
	}
	// settle dispatches every discovery due by at as the job scheduler does:
	// a paced discovery waits for its provider's next paced slot, and the
	// rest run, as unmatched provider attempts would.
	settle := func(phase string, at time.Time) int {
		t.Helper()
		due, err := database.ListDueMetadataProviderRefreshTargets(ctx, at, 100)
		if err != nil {
			t.Fatalf("%s: list due refreshes: %v", phase, err)
		}
		dispatched := 0
		for _, target := range due {
			if target.Paced && target.Purpose == "discovery" {
				next, ok, err := database.ClaimPacedDiscoveryDispatch(ctx, target.ProviderID, at)
				if err != nil {
					t.Fatalf("%s: claim paced discovery: %v", phase, err)
				}
				if !ok {
					if err := database.DeferPacedDiscovery(ctx, target, next); err != nil {
						t.Fatalf("%s: defer paced discovery: %v", phase, err)
					}
					continue
				}
			}
			if err := database.MarkMetadataProviderRefreshScheduled(ctx, target, at.Add(time.Second)); err != nil {
				t.Fatalf("%s: schedule refresh: %v", phase, err)
			}
			dispatched++
		}
		return dispatched
	}
	upsert := func(name, version, value string) {
		t.Helper()
		if err := database.UpsertMediaFingerprints(ctx, blobs[name], []storage.MediaFingerprintInput{{
			Algorithm: storage.FingerprintStashVideoPHash, AlgorithmVersion: version, Value: value,
			DurationMS: 60_000}}); err != nil {
			t.Fatalf("store %s %s pHash: %v", name, version, err)
		}
	}
	now := func() time.Time { return time.Now().UTC().Add(time.Second) }
	settle("oshash discovery", now())
	upsert("same", stashV0311PHashRecipe.AlgorithmVersion, "1111111111111111")
	upsert("changed", stashV0311PHashRecipe.AlgorithmVersion, "2222222222222222")
	upsert("also-changed", stashV0311PHashRecipe.AlgorithmVersion, "3333333333333333")
	if due := settle("first pHashes", now()); due != 3 {
		t.Fatalf("first pHashes enrolled %d discoveries, want 3", due)
	}

	storage.OverridePHashRecipesForTest(t, shippedPHashRecipes...)
	started := time.Now().UTC()
	// The same 64-bit value, written without leading zeros elsewhere, is no change.
	upsert("same", currentPHashRecipe.AlgorithmVersion, "1111111111111111")
	upsert("changed", currentPHashRecipe.AlgorithmVersion, "2222222222222223")
	upsert("also-changed", currentPHashRecipe.AlgorithmVersion, "3333333333333334")
	// Two changed values enroll two paced discoveries; the provider runs one
	// now and the next one backfill interval later, however many are due.
	if due := settle("backfill, first paced slot", started.Add(time.Second)); due != 1 {
		t.Fatalf("backfilled pHashes dispatched %d discoveries at once, want 1", due)
	}
	if due := settle("backfill, within the interval", started.Add(5*time.Second)); due != 0 {
		t.Fatalf("%d paced discoveries ran within one interval, want 0", due)
	}
	if due := settle("second paced slot", started.Add(12*time.Second)); due != 1 {
		t.Fatalf("one backfill interval later %d discoveries ran, want 1", due)
	}
	if due := settle("after the backfill", started.Add(time.Minute)); due != 0 {
		t.Fatalf("%d discoveries ran after the backfill's two, want 0", due)
	}
	// An older recipe's value arriving after the newer one changes nothing a
	// provider receives.
	upsert("changed", stashV0311PHashRecipe.AlgorithmVersion, "2222222222222222")
	if due := settle("late old pHash", started.Add(time.Hour)); due != 0 {
		t.Fatalf("a superseded pHash enrolled %d discoveries, want 0", due)
	}
	// An unsupported version never enrolls.
	upsert("changed", "stash-v0.30.0-exact-v1", "4444444444444444")
	if due := settle("unsupported pHash", started.Add(2*time.Hour)); due != 0 {
		t.Fatalf("an unsupported pHash enrolled %d discoveries, want 0", due)
	}
}

func TestStashV0320BackfillDropsDamagedBlobsOldPHash(t *testing.T) {
	assertDamagedBlobLosesOldPHash(t, storagetest.Open(t))
}

// assertDamagedBlobLosesOldPHash backfills a blob whose Stash v0.31.1 value
// is stored and whose v0.32.0 pHash finds it damaged. The old row stays
// stored unchanged, but matching, dedupe, provider requests and the missing
// filter stop using it; Retry failed reopens the fallback.
func assertDamagedBlobLosesOldPHash(t *testing.T, database *storage.Database) {
	ctx := context.Background()
	storage.OverridePHashRecipesForTest(t, stashV0311PHashRecipe)
	library := createReconciliationLibrary(t, database, "pHash damage")
	source := createReconciliationSource(t, database, library.ID, "Media", t.TempDir())
	videos := map[string]*phashTransitionVideo{}
	for index, name := range []string{"intact", "damaged"} {
		now := time.Now().UTC()
		if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: library.ID, SourceID: source.ID,
			RelativePath: name + ".mp4", SHA256: strings.Repeat(string(rune('a'+index)), 64), Size: 100,
			ModifiedAt: now, ObservedAt: now}}); err != nil {
			t.Fatalf("observe %s: %v", name, err)
		}
		work, err := database.ClaimPendingInspection(ctx)
		if err != nil {
			t.Fatalf("claim inspection: %v", err)
		}
		if err := database.CompleteInspection(ctx, storage.InspectionResult{BlobID: work.BlobID,
			Container: "mp4", VideoCodec: "hevc", Width: 5760, Height: 2880, DurationMS: 60_000}); err != nil {
			t.Fatalf("complete inspection: %v", err)
		}
		videos[name] = &phashTransitionVideo{name: name, blobID: work.BlobID}
	}
	targets := phashTargets(t, database, library.ID)
	signatures, err := database.ListDedupeSceneSignatures(ctx, library.ID, 10)
	if err != nil {
		t.Fatalf("scene signatures: %v", err)
	}
	for _, video := range videos {
		video.renditionID = targets[video.blobID]
		for _, signature := range signatures {
			if signature.Renditions[0].BlobID == video.blobID {
				video.sceneID = signature.SceneID
			}
		}
	}
	for name, value := range map[string]string{"intact": "0123456789abcdef", "damaged": "fedcba9876543210"} {
		completePHash(t, database, requestPHash(t, database, library.ID, videos[name], stashV0311PHashRecipe),
			videos[name].blobID, stashV0311PHashRecipe, value)
	}
	storedOld := func(name string) storage.MediaFingerprint {
		t.Helper()
		rows, err := database.ListMediaFingerprints(ctx, videos[name].blobID)
		if err != nil {
			t.Fatalf("list %s fingerprints: %v", name, err)
		}
		for _, row := range rows {
			if row.AlgorithmVersion == stashV0311PHashRecipe.AlgorithmVersion {
				return row
			}
		}
		t.Fatalf("%s lost its stored v0.31.1 row: %#v", name, rows)
		return storage.MediaFingerprint{}
	}
	before := storedOld("damaged")

	storage.OverridePHashRecipesForTest(t, shippedPHashRecipes...)
	if got := phashTargets(t, database, library.ID); len(got) != 2 {
		t.Fatalf("backfill targets = %v, want both blobs", got)
	}
	completePHash(t, database, requestPHash(t, database, library.ID, videos["intact"], currentPHashRecipe),
		videos["intact"].blobID, currentPHashRecipe, "0123456789abcdef")
	damaged := requestPHash(t, database, library.ID, videos["damaged"], currentPHashRecipe)
	assertUsable := func(phase string, wantDamagedUsable bool) {
		t.Helper()
		page, err := database.ListScenesPage(ctx, storage.ListScenesPageParams{LibraryID: library.ID, Limit: 10,
			FingerprintMissing: true})
		if err != nil {
			t.Fatalf("%s: list missing: %v", phase, err)
		}
		missing := len(page.Items) == 1 && page.Items[0].ID == videos["damaged"].sceneID
		if missing == wantDamagedUsable || (!missing && len(page.Items) != 0) {
			t.Fatalf("%s: missing-fingerprint scenes = %#v, damaged usable %t", phase, page.Items, wantDamagedUsable)
		}
		rows, err := database.ListSceneMediaFingerprints(ctx, videos["damaged"].sceneID, 64)
		if err != nil {
			t.Fatalf("%s: scene fingerprints: %v", phase, err)
		}
		if (len(rows) == 1 && rows[0].Value == before.Value) != wantDamagedUsable || len(rows) > 1 {
			t.Fatalf("%s: damaged scene fingerprints = %#v, usable %t", phase, rows, wantDamagedUsable)
		}
		signatures, err := database.ListDedupeSceneSignatures(ctx, library.ID, 10)
		if err != nil {
			t.Fatalf("%s: dedupe signatures: %v", phase, err)
		}
		for _, signature := range signatures {
			if signature.SceneID == videos["damaged"].sceneID &&
				(len(signature.Renditions[0].PHashes) == 1) != wantDamagedUsable {
				t.Fatalf("%s: damaged dedupe pHashes = %#v, usable %t", phase, signature.Renditions[0].PHashes,
					wantDamagedUsable)
			}
			if signature.SceneID == videos["intact"].sceneID && (len(signature.Renditions[0].PHashes) != 2 ||
				signature.Renditions[0].PHashes[0].Version != currentPHashRecipe.AlgorithmVersion) {
				t.Fatalf("%s: intact dedupe pHashes = %#v, want v0.32.0 first", phase, signature.Renditions[0].PHashes)
			}
		}
		processing, err := database.GetSceneProcessingStatus(ctx, library.ID, videos["damaged"].sceneID)
		if err != nil {
			t.Fatalf("%s: processing status: %v", phase, err)
		}
		if (processing.Fingerprint.State == "ready") != wantDamagedUsable {
			t.Fatalf("%s: damaged processing = %#v, usable %t", phase, processing.Fingerprint, wantDamagedUsable)
		}
		if !wantDamagedUsable && (processing.Fingerprint.State != "failed" ||
			processing.Fingerprint.Message != storage.GeneratedAssetFailureMessage("media_damaged")) {
			t.Fatalf("%s: damaged processing = %#v, want the recorded media_damaged failure", phase, processing.Fingerprint)
		}
	}
	// While its v0.32.0 work is queued, the old value still stands in.
	assertUsable("backfill queued", true)
	failPHash(t, database, damaged, "media_damaged")
	assertUsable("found damaged", false)
	if got := phashTargets(t, database, library.ID); len(got) != 0 {
		t.Fatalf("a damaged blob is queued again automatically: %v", got)
	}
	status, err := database.GetLibraryFingerprintStatus(ctx, library.ID, time.Now().UTC())
	if err != nil || status.Failed != 1 || len(status.FailedByReason) != 1 ||
		status.FailedByReason[0] != (storage.FingerprintFailureCount{Reason: "media_damaged", Count: 1}) {
		t.Fatalf("library fingerprint status = %#v, %v; want the damaged blob recorded", status, err)
	}
	if after := storedOld("damaged"); after.Value != before.Value || !after.ObservedAt.Equal(before.ObservedAt) {
		t.Fatalf("the damaged blob's old row was rewritten: %#v, was %#v", after, before)
	}
	// Retry failed reopens the fallback until the retried work concludes.
	if _, _, _, err := database.RegenerateThumbnail(ctx, library.ID, damaged.ID, "retry-damaged", false); err != nil {
		t.Fatalf("retry damaged: %v", err)
	}
	assertUsable("retried", true)
}
