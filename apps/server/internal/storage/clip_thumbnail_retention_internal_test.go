package storage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// readyClipThumbnail makes source's clip thumbnail of startMS and completes
// it with the stored file <asset ID>.jpg.
func readyClipThumbnail(t *testing.T, ctx context.Context, database *Database, source ClipThumbnailSource,
	startMS int64) GeneratedAsset {
	t.Helper()
	asset, job, _, err := database.RequestThumbnail(ctx, source.LibraryID, source.BlobID, "clip-thumbnail-test",
		ClipThumbnailParameters(startMS))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.ClaimGeneratedAsset(ctx, asset.ID, job.ID); err != nil {
		t.Fatal(err)
	}
	if err := database.StartGeneratedAssetAttempt(ctx, asset.ID, job.ID, "software",
		"software:default:thumbnail:unprobed"); err != nil {
		t.Fatal(err)
	}
	ready, err := database.CompleteGeneratedAsset(ctx, asset.ID, job.ID, asset.ID+".jpg", strings.Repeat("a", 64), 10)
	if err != nil {
		t.Fatal(err)
	}
	return ready
}

// removedFiles is a ManagedFileRemover that records what it removed.
type removedFiles struct {
	keys []string
	err  error
}

func (removed *removedFiles) remove(_ context.Context, key string) error {
	removed.keys = append(removed.keys, key)
	return removed.err
}

// replaceSceneFile points the scene's rendition of source at a new file, as a
// scan that finds the file at its path replaced does.
func replaceSceneFile(t *testing.T, ctx context.Context, database *Database, source ClipThumbnailSource) string {
	t.Helper()
	var sourceID string
	if err := database.sql.QueryRowContext(ctx, database.bind(`SELECT source_id FROM file_locations
		WHERE blob_id=? LIMIT 1`), source.BlobID).Scan(&sourceID); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte("replacement scene file"))
	if err := database.CommitObservedFiles(ctx, []ObservedFile{{LibraryID: source.LibraryID, SourceID: sourceID,
		RelativePath: "replacement.mp4", SHA256: hex.EncodeToString(digest[:]), Size: 12,
		ModifiedAt: time.Now().UTC(), ObservedAt: time.Now().UTC()}}); err != nil {
		t.Fatal(err)
	}
	var replacement string
	if err := database.sql.QueryRowContext(ctx, database.bind(`SELECT id FROM media_blobs WHERE sha256=?`),
		hex.EncodeToString(digest[:])).Scan(&replacement); err != nil {
		t.Fatal(err)
	}
	if _, err := database.sql.ExecContext(ctx, database.bind(`UPDATE renditions SET blob_id=? WHERE id=?`),
		replacement, source.RenditionID); err != nil {
		t.Fatal(err)
	}
	return replacement
}

// When a scene's file is replaced, the old file's clip
// thumbnails are no longer any scene's, so the retention pass stales them and
// deletes their rows and stored files; one still queued is left to finish,
// and nothing is retired while the file is still the scene's.
func TestClipThumbnailsOfAReplacedFileAreRemoved(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ranking := newRankingFixture(t, ctx)
	database := ranking.database
	sceneID := createCoverFixtureScene(t, ctx, database, ranking.library.ID)
	source, err := database.ResolveClipThumbnailSource(ctx, sceneID)
	if err != nil {
		t.Fatal(err)
	}
	ready := readyClipThumbnail(t, ctx, database, source, 5_000)
	queued, _, _, err := database.RequestThumbnail(ctx, source.LibraryID, source.BlobID, "clip-thumbnail-queued",
		ClipThumbnailParameters(6_000))
	if err != nil {
		t.Fatal(err)
	}
	removed := &removedFiles{}
	if deleted, err := database.PruneClipThumbnails(ctx, time.Now(), 100, removed.remove); err != nil || deleted != 0 ||
		len(removed.keys) != 0 {
		t.Fatalf("prune of the scene's own file = %d, %v, removed %v", deleted, err, removed.keys)
	}
	if current, err := database.GetGeneratedAsset(ctx, source.LibraryID, ready.ID); err != nil ||
		current.Status != string(GeneratedAssetReady) {
		t.Fatalf("clip thumbnail of the scene's file = %#v, %v", current, err)
	}

	replacement := replaceSceneFile(t, ctx, database, source)
	if next, err := database.ResolveClipThumbnailSource(ctx, sceneID); err != nil || next.BlobID != replacement {
		t.Fatalf("source after the replacement = %#v, %v", next, err)
	}
	deleted, err := database.PruneClipThumbnails(ctx, time.Now(), 100, removed.remove)
	if err != nil || deleted != 1 || !slices.Equal(removed.keys, []string{ready.ID + ".jpg"}) {
		t.Fatalf("prune after the replacement = %d, %v, removed %v", deleted, err, removed.keys)
	}
	if _, err := database.GetGeneratedAsset(ctx, source.LibraryID, ready.ID); !errors.Is(err, ErrGeneratedAssetNotFound) {
		t.Fatalf("the replaced file's clip thumbnail is still stored: %v", err)
	}
	if current, err := database.GetGeneratedAsset(ctx, source.LibraryID, queued.ID); err != nil ||
		current.Status != string(GeneratedAssetPending) {
		t.Fatalf("a queued clip thumbnail was retired: %#v, %v", current, err)
	}
}

// A file keeps its ClipThumbnailsKeptPerFile newest ready clip thumbnails;
// the retention pass removes the oldest beyond them.
func TestClipThumbnailsPastAFilesBoundAreRemovedOldestFirst(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	ranking := newRankingFixture(t, ctx)
	database := ranking.database
	sceneID := createCoverFixtureScene(t, ctx, database, ranking.library.ID)
	source, err := database.ResolveClipThumbnailSource(ctx, sceneID)
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	ids := make([]string, 0, ClipThumbnailsKeptPerFile+2)
	for index := range ClipThumbnailsKeptPerFile + 2 {
		asset := readyClipThumbnail(t, ctx, database, source, int64(index*100))
		// Made in this order, the first earliest, except that the first four
		// were made and first requested at the same moment: of those, the
		// lowest IDs are kept.
		at := formatTime(base.Add(time.Duration(max(index, 3)) * time.Minute))
		if _, err := database.sql.ExecContext(ctx, database.bind(`UPDATE generated_assets SET completed_at=?,
			created_at=? WHERE id=?`), at, at, asset.ID); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, asset.ID)
	}
	tied := slices.Clone(ids[:4])
	slices.Sort(tied)
	want := []string{tied[2] + ".jpg", tied[3] + ".jpg"}
	removed := &removedFiles{}
	deleted, err := database.PruneClipThumbnails(ctx, time.Now(), 1_000, removed.remove)
	slices.Sort(removed.keys)
	if err != nil || deleted != 2 || !slices.Equal(removed.keys, want) {
		t.Fatalf("prune past the bound = %d, %v, removed %v; want %v", deleted, err, removed.keys, want)
	}
	for _, id := range ids {
		_, err := database.GetGeneratedAsset(ctx, source.LibraryID, id)
		if gone := errors.Is(err, ErrGeneratedAssetNotFound); gone != (id == tied[2] || id == tied[3]) {
			t.Fatalf("clip thumbnail %s: gone %t, %v", id, gone, err)
		}
	}
	if deleted, err := database.PruneClipThumbnails(ctx, time.Now(), 1_000, removed.remove); err != nil || deleted != 0 {
		t.Fatalf("second prune = %d, %v", deleted, err)
	}
}

// storedKey is asset id's storage key.
func storedKey(t *testing.T, ctx context.Context, database *Database, id string) string {
	t.Helper()
	var key string
	if err := database.sql.QueryRowContext(ctx, database.bind(`SELECT COALESCE(storage_key,'') FROM generated_assets
		WHERE id=?`), id).Scan(&key); err != nil {
		t.Fatal(err)
	}
	return key
}

// sceneFileLocation is the stored location of source's file.
func sceneFileLocation(t *testing.T, ctx context.Context, database *Database, source ClipThumbnailSource) FileLocation {
	t.Helper()
	locations, err := database.ListFileLocations(ctx, source.LibraryID)
	if err != nil {
		t.Fatal(err)
	}
	for _, location := range locations {
		if location.BlobID == source.BlobID {
			return location
		}
	}
	t.Fatalf("no location of file %s", source.BlobID)
	return FileLocation{}
}

// completeScan runs a scan of location's source that finds the files in
// found, as a share that comes back empty finds none.
func completeScan(t *testing.T, ctx context.Context, database *Database, location FileLocation, found ...FileLocation) {
	t.Helper()
	scan, _, err := database.StartScanJob(ctx, location.LibraryID)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.MarkScanJobRunning(ctx, scan.ID); err != nil {
		t.Fatal(err)
	}
	for _, file := range found {
		if err := database.CommitObservedFiles(ctx, []ObservedFile{{ScanID: scan.ID, LocationID: file.ID,
			LibraryID: file.LibraryID, SourceID: file.SourceID, RelativePath: file.RelativePath, BlobID: file.BlobID,
			Size: file.Size, ModifiedAt: file.ModifiedAt, ObservedAt: time.Now().UTC()}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := database.CompleteScanJob(ctx, scan.ID, location.LibraryID, []string{location.SourceID},
		ScanCounters{}); err != nil {
		t.Fatal(err)
	}
}

// A share that comes back as an empty mount makes
// a completed scan mark every file missing and stale every ready asset of
// them, clip thumbnails included, while the scenes keep their renditions. The
// prune deletes none of them, row or file; once the file is found again, the
// same clip thumbnail is asked for and made again.
func TestClipThumbnailsOfAMissingFileSurviveThePrune(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ranking := newRankingFixture(t, ctx)
	database := ranking.database
	sceneID := createCoverFixtureScene(t, ctx, database, ranking.library.ID)
	source, err := database.ResolveClipThumbnailSource(ctx, sceneID)
	if err != nil {
		t.Fatal(err)
	}
	location := sceneFileLocation(t, ctx, database, source)
	kept := []GeneratedAsset{readyClipThumbnail(t, ctx, database, source, 1_000),
		readyClipThumbnail(t, ctx, database, source, 2_000)}

	completeScan(t, ctx, database, location)
	for _, asset := range kept {
		current, err := database.GetGeneratedAsset(ctx, source.LibraryID, asset.ID)
		if err != nil || current.Status != string(GeneratedAssetStale) {
			t.Fatalf("clip thumbnail after the empty scan = %#v, %v; want it stale", current, err)
		}
	}
	removed := &removedFiles{}
	for range 2 {
		if deleted, err := database.PruneClipThumbnails(ctx, time.Now(), 100, removed.remove); err != nil ||
			deleted != 0 || len(removed.keys) != 0 {
			t.Fatalf("prune while the file is missing = %d, %v, removed %v", deleted, err, removed.keys)
		}
	}
	for _, asset := range kept {
		current, err := database.GetGeneratedAsset(ctx, source.LibraryID, asset.ID)
		if err != nil || current.Status != string(GeneratedAssetStale) || storedKey(t, ctx, database, asset.ID) != asset.ID+".jpg" {
			t.Fatalf("clip thumbnail of the missing file = %#v, %v; want it stale with its file", current, err)
		}
	}

	completeScan(t, ctx, database, location, location)
	back, err := database.ResolveClipThumbnailSource(ctx, sceneID)
	if err != nil || back.BlobID != source.BlobID {
		t.Fatalf("source once the file is back = %#v, %v", back, err)
	}
	found, ok, err := database.FindClipThumbnail(ctx, back, 1_000)
	if err != nil || !ok || found.ID != kept[0].ID {
		t.Fatalf("clip thumbnail once the file is back = %#v, %t, %v; want %s", found, ok, err, kept[0].ID)
	}
	revived, job, created, err := database.RegenerateClipThumbnail(ctx, back.LibraryID, found.ID, "file-back")
	if err != nil || !created || revived.ID != kept[0].ID || job.Status != JobQueued {
		t.Fatalf("make it again = %#v, %#v, %t, %v", revived, job, created, err)
	}
	if deleted, err := database.PruneClipThumbnails(ctx, time.Now(), 100, removed.remove); err != nil ||
		deleted != 0 || len(removed.keys) != 0 {
		t.Fatalf("prune once the file is back = %d, %v, removed %v", deleted, err, removed.keys)
	}
}

// failingRemover fails to remove the keys in fail and records the rest.
type failingRemover struct {
	fail    map[string]bool
	removed []string
}

func (remover *failingRemover) remove(_ context.Context, key string) error {
	if remover.fail[key] {
		return errors.New("store unavailable")
	}
	remover.removed = append(remover.removed, key)
	return nil
}

// A retired clip thumbnail whose file cannot be removed keeps its retired
// row, while the rest of the batch is still deleted; the next pass removes
// its file and then deletes it.
func TestClipThumbnailPruneKeepsTheRowOfAFileItCouldNotRemove(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ranking := newRankingFixture(t, ctx)
	database := ranking.database
	sceneID := createCoverFixtureScene(t, ctx, database, ranking.library.ID)
	source, err := database.ResolveClipThumbnailSource(ctx, sceneID)
	if err != nil {
		t.Fatal(err)
	}
	left := readyClipThumbnail(t, ctx, database, source, 1_000)
	other := readyClipThumbnail(t, ctx, database, source, 2_000)
	replaceSceneFile(t, ctx, database, source)

	remover := &failingRemover{fail: map[string]bool{left.ID + ".jpg": true}}
	deleted, err := database.PruneClipThumbnails(ctx, time.Now(), 100, remover.remove)
	if err != nil || deleted != 1 || !slices.Equal(remover.removed, []string{other.ID + ".jpg"}) {
		t.Fatalf("prune = %d, %v, removed %v", deleted, err, remover.removed)
	}
	current, err := database.GetGeneratedAsset(ctx, source.LibraryID, left.ID)
	if err != nil || current.Status != string(GeneratedAssetStale) || current.Error.Code != ClipThumbnailRetiredCode ||
		storedKey(t, ctx, database, left.ID) != left.ID+".jpg" {
		t.Fatalf("clip thumbnail whose file was left = %#v, %v; want it retired with its file", current, err)
	}
	if _, err := database.GetGeneratedAsset(ctx, source.LibraryID, other.ID); !errors.Is(err, ErrGeneratedAssetNotFound) {
		t.Fatalf("the removed clip thumbnail kept its row: %v", err)
	}

	remover.fail = nil
	deleted, err = database.PruneClipThumbnails(ctx, time.Now(), 100, remover.remove)
	if err != nil || deleted != 1 || !slices.Equal(remover.removed, []string{other.ID + ".jpg", left.ID + ".jpg"}) {
		t.Fatalf("next prune = %d, %v, removed %v", deleted, err, remover.removed)
	}
	if _, err := database.GetGeneratedAsset(ctx, source.LibraryID, left.ID); !errors.Is(err, ErrGeneratedAssetNotFound) {
		t.Fatalf("the retried clip thumbnail kept its row: %v", err)
	}
}

// A retired clip thumbnail asked for again before the pass deletes it is
// made again, which clears its retirement: the pass keeps its row and file.
func TestClipThumbnailPruneKeepsARevivedRow(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ranking := newRankingFixture(t, ctx)
	database := ranking.database
	sceneID := createCoverFixtureScene(t, ctx, database, ranking.library.ID)
	source, err := database.ResolveClipThumbnailSource(ctx, sceneID)
	if err != nil {
		t.Fatal(err)
	}
	revived := readyClipThumbnail(t, ctx, database, source, 1_000)
	replaceSceneFile(t, ctx, database, source)
	if err := database.retireClipThumbnails(ctx, time.Now(), 100); err != nil {
		t.Fatal(err)
	}
	if _, _, created, err := database.RegenerateClipThumbnail(ctx, source.LibraryID, revived.ID, "revive"); err != nil || !created {
		t.Fatalf("revive = %t, %v", created, err)
	}
	removed := &removedFiles{}
	if deleted, err := database.PruneClipThumbnails(ctx, time.Now(), 100, removed.remove); err != nil || deleted != 0 ||
		len(removed.keys) != 0 {
		t.Fatalf("prune = %d, %v, removed %v", deleted, err, removed.keys)
	}
	if current, err := database.GetGeneratedAsset(ctx, source.LibraryID, revived.ID); err != nil ||
		current.Status != string(GeneratedAssetPending) {
		t.Fatalf("a revived clip thumbnail was deleted: %#v, %v", current, err)
	}
}

// A request that makes a retired clip thumbnail again while the pass removes
// its file waits for the pass: when the file is removed, the row is gone and
// the request makes nothing; when it cannot be, the row stays and the request
// makes it again, and the pass then keeps it. Either way no new file is
// published under the key being removed.
func TestClipThumbnailPruneHoldsARequestWhileItRemovesTheFile(t *testing.T) {
	t.Parallel()
	for _, removeFails := range []bool{false, true} {
		t.Run(map[bool]string{false: "removed", true: "left"}[removeFails], func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			ranking := newRankingFixture(t, ctx)
			database := ranking.database
			sceneID := createCoverFixtureScene(t, ctx, database, ranking.library.ID)
			source, err := database.ResolveClipThumbnailSource(ctx, sceneID)
			if err != nil {
				t.Fatal(err)
			}
			asset := readyClipThumbnail(t, ctx, database, source, 1_000)
			replaceSceneFile(t, ctx, database, source)

			type outcome struct {
				created bool
				err     error
			}
			done := make(chan outcome, 1)
			remove := func(context.Context, string) error {
				go func() {
					_, _, created, err := database.RegenerateClipThumbnail(ctx, source.LibraryID, asset.ID, "during")
					done <- outcome{created, err}
				}()
				select {
				case got := <-done:
					t.Errorf("the request did not wait for the removal: %#v", got)
				case <-time.After(300 * time.Millisecond):
				}
				if removeFails {
					return errors.New("store unavailable")
				}
				return nil
			}
			deleted, err := database.PruneClipThumbnails(ctx, time.Now(), 100, remove)
			if err != nil || deleted != map[bool]int64{false: 1, true: 0}[removeFails] {
				t.Fatalf("prune = %d, %v", deleted, err)
			}
			var got outcome
			select {
			case got = <-done:
			case <-ctx.Done():
				t.Fatal("the request never finished")
			}
			current, readErr := database.GetGeneratedAsset(ctx, source.LibraryID, asset.ID)
			if !removeFails {
				if got.created || !errors.Is(readErr, ErrGeneratedAssetNotFound) {
					t.Fatalf("after the removal: request %#v, asset %#v, %v; want nothing made", got, current, readErr)
				}
				return
			}
			if got.err != nil || !got.created || readErr != nil || current.Status != string(GeneratedAssetPending) {
				t.Fatalf("after the failed removal: request %#v, asset %#v, %v; want it made again", got, current, readErr)
			}
			removed := &removedFiles{}
			if deleted, err := database.PruneClipThumbnails(ctx, time.Now(), 100, removed.remove); err != nil ||
				deleted != 0 || len(removed.keys) != 0 {
				t.Fatalf("prune of the revived one = %d, %v, removed %v", deleted, err, removed.keys)
			}
		})
	}
}

// A clip thumbnail retired because its file was replaced,
// whose stored file could not be removed, is kept when the original file is
// scanned back before the next pass: the delete checks again that it still
// qualifies, and drops its retirement so no later pass (or a scan that
// stales it for a missing file) deletes it.
func TestClipThumbnailPruneKeepsARetiredRowWhoseFileCameBack(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ranking := newRankingFixture(t, ctx)
	database := ranking.database
	sceneID := createCoverFixtureScene(t, ctx, database, ranking.library.ID)
	source, err := database.ResolveClipThumbnailSource(ctx, sceneID)
	if err != nil {
		t.Fatal(err)
	}
	ready := readyClipThumbnail(t, ctx, database, source, 1_000)
	replaceSceneFile(t, ctx, database, source)
	remover := &failingRemover{fail: map[string]bool{ready.ID + ".jpg": true}}
	if deleted, err := database.PruneClipThumbnails(ctx, time.Now(), 100, remover.remove); err != nil || deleted != 0 {
		t.Fatalf("prune with a failing remove = %d, %v", deleted, err)
	}
	if current, err := database.GetGeneratedAsset(ctx, source.LibraryID, ready.ID); err != nil ||
		current.Error.Code != ClipThumbnailRetiredCode {
		t.Fatalf("clip thumbnail after the failed remove = %#v, %v; want it retired", current, err)
	}

	// The original bytes are scanned back: the rendition is the old file again.
	if _, err := database.sql.ExecContext(ctx, database.bind(`UPDATE renditions SET blob_id=? WHERE id=?`),
		source.BlobID, source.RenditionID); err != nil {
		t.Fatal(err)
	}
	remover.fail = nil
	for pass := range 2 {
		if deleted, err := database.PruneClipThumbnails(ctx, time.Now(), 100, remover.remove); err != nil || deleted != 0 ||
			len(remover.removed) != 0 {
			t.Fatalf("pass %d after the file came back = %d, %v, removed %v", pass, deleted, err, remover.removed)
		}
	}
	current, err := database.GetGeneratedAsset(ctx, source.LibraryID, ready.ID)
	if err != nil || current.Error.Code == ClipThumbnailRetiredCode || storedKey(t, ctx, database, ready.ID) != ready.ID+".jpg" {
		t.Fatalf("clip thumbnail whose file came back = %#v, %v; want it kept, no longer retired, with its file", current, err)
	}
}
