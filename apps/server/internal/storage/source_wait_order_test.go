package storage_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// sharedBlob is one video whose bytes are available on two enabled sources, A
// and B, with its rendition.
type sharedBlob struct {
	a, b            storage.LibrarySource
	blob, rendition string
}

func newSharedBlob(t *testing.T, fixture seekVideoFixture, digit string) sharedBlob {
	t.Helper()
	ctx := context.Background()
	raw, bind := rawSQL(t, fixture)
	shared := sharedBlob{}
	for index, name := range []string{"A", "B"} {
		source, err := fixture.database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{
			LibraryID: fixture.library.ID, Name: "Shared " + name + digit, Kind: storage.LibrarySourceKindFilesystem,
			Locator: t.TempDir(), Enabled: true})
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC()
		if err := fixture.database.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: fixture.library.ID,
			SourceID: source.ID, RelativePath: "shared.mp4", SHA256: strings.Repeat("5"+digit, 32), Size: 10,
			ModifiedAt: now, ObservedAt: now}}); err != nil {
			t.Fatal(err)
		}
		if index == 0 {
			shared.a = source
		} else {
			shared.b = source
		}
	}
	if err := raw.QueryRowContext(ctx, bind(`SELECT blob_id FROM file_locations WHERE source_id = ?`),
		shared.a.ID).Scan(&shared.blob); err != nil {
		t.Fatal(err)
	}
	graph, err := fixture.database.CreateCanonicalSceneGraph(ctx, storage.CreateCanonicalSceneGraphParams{
		LibraryID: fixture.library.ID, Title: "Shared " + digit, Editions: []storage.CreateEditionParams{{Name: "Original",
			Presentations: []storage.CreatePresentationParams{{Kind: "flat", Projection: "rectilinear",
				StereoLayout: "mono", EyeOrder: "not_applicable", FlatViewMode: "native",
				Renditions: []storage.CreateRenditionParams{{BlobID: shared.blob, Label: "Original", Container: "mp4",
					VideoCodec: "h264", AudioCodec: "aac", Width: 640, Height: 360, Bitrate: 1_000_000,
					DurationMS: 60_000}}}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	shared.rendition = graph.Editions[0].Presentations[0].Renditions[0].Rendition.ID
	claimAll(t, fixture)
	return shared
}

// assetState reads an asset's status, error code and job.
func assetState(t *testing.T, fixture seekVideoFixture, asset string) (string, string, string) {
	t.Helper()
	raw, bind := rawSQL(t, fixture)
	var status, code, job string
	if err := raw.QueryRowContext(context.Background(), bind(`SELECT status, COALESCE(error_code, ''),
		COALESCE(job_id, '') FROM generated_assets WHERE id = ?`), asset).Scan(&status, &code, &job); err != nil {
		t.Fatal(err)
	}
	return status, code, job
}

// claimDuring claims asset under job while change runs from inside the claim,
// at the point it has found nothing readable; change gets wait to finish
// first, and is otherwise left to finish once the claim ends.
func claimDuring(t *testing.T, fixture seekVideoFixture, asset, job string, wait time.Duration,
	change func() error) (storage.GeneratedAssetWork, error, error) {
	t.Helper()
	done := make(chan error, 1)
	reset := storage.SetClaimAfterLocationsForTest(func() {
		go func() { done <- change() }()
		select {
		case err := <-done:
			done <- err
		case <-time.After(wait):
		}
	})
	work, claimErr := fixture.database.ClaimGeneratedAsset(context.Background(), asset, job)
	reset()
	return work, claimErr, <-done
}

func deadlocked(err error) bool {
	return err != nil && (strings.Contains(err.Error(), "40P01") || strings.Contains(err.Error(), "deadlock"))
}

// A claim and an enable or conversion take their
// locks in one order (the sources, then the asset), so a claim of an asset
// already failed for its source (a recovered job claiming it again) never
// deadlocks with the enable or conversion that queues that asset again.
func TestAClaimAndAnEnableNeverDeadlock(t *testing.T) {
	cases := map[string]func(t *testing.T, fixture seekVideoFixture) (asset, job string, change func() error){
		"a manual enable, the asset waiting as source_disabled": func(t *testing.T, fixture seekVideoFixture) (
			string, string, func() error) {
			legacy := enabledLegacySource(t, fixture, "1")
			clip, job, _, err := fixture.database.RequestClip(context.Background(), fixture.library.ID, legacy.blob,
				"deadlock-manual", storage.ClipParameters{Width: 640, Height: 360, DurationMS: 2000})
			if err != nil {
				t.Fatal(err)
			}
			setSourceEnabled(t, fixture, legacy.source, false)
			if _, err := fixture.database.ClaimGeneratedAsset(context.Background(), clip.ID, job.ID); !errors.Is(err,
				storage.ErrGeneratedAssetSourceDisabled) {
				t.Fatalf("first claim = %v", err)
			}
			return clip.ID, job.ID, func() error {
				current, err := fixture.database.GetLibrarySource(context.Background(), legacy.source.ID)
				if err != nil {
					return err
				}
				_, err = fixture.database.UpdateLibrarySource(context.Background(), legacy.source.ID,
					storage.CreateLibrarySourceParams{Name: current.Name, Kind: current.Kind, Locator: current.Locator,
						Enabled: true})
				return err
			}
		},
		"an unresolved source enabled, the asset failed as source_unavailable": func(t *testing.T,
			fixture seekVideoFixture) (string, string, func() error) {
			raw, bind := rawSQL(t, fixture)
			legacy := newLegacySource(t, fixture, "2")
			clip, job, _, err := fixture.database.RequestClip(context.Background(), fixture.library.ID, legacy.blob,
				"deadlock-unresolved", storage.ClipParameters{Width: 640, Height: 360, DurationMS: 2000})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := raw.ExecContext(context.Background(), bind(`UPDATE generated_assets SET status = 'failed',
				error_code = 'source_unavailable' WHERE id = ?`), clip.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := fixture.database.DisableUnresolvedSources(context.Background()); err != nil {
				t.Fatal(err)
			}
			locator := t.TempDir()
			return clip.ID, job.ID, func() error {
				_, err := fixture.database.UpdateLibrarySource(context.Background(), legacy.source.ID,
					storage.CreateLibrarySourceParams{Name: legacy.source.Name, Kind: storage.LibrarySourceKindFilesystem,
						Locator: locator, Enabled: true})
				return err
			}
		},
		"a conversion, the asset waiting as source_disabled": func(t *testing.T, fixture seekVideoFixture) (
			string, string, func() error) {
			legacy := newLegacySource(t, fixture, "3")
			clip, job, _, err := fixture.database.RequestClip(context.Background(), fixture.library.ID, legacy.blob,
				"deadlock-conversion", storage.ClipParameters{Width: 640, Height: 360, DurationMS: 2000})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := fixture.database.DisableUnresolvedSources(context.Background()); err != nil {
				t.Fatal(err)
			}
			if _, err := fixture.database.ClaimGeneratedAsset(context.Background(), clip.ID, job.ID); !errors.Is(err,
				storage.ErrGeneratedAssetSourceDisabled) {
				t.Fatalf("first claim = %v", err)
			}
			base := t.TempDir()
			return clip.ID, job.ID, func() error {
				changes, err := fixture.database.AbsolutizeRelativeSourceLocators(context.Background(), base)
				for _, change := range changes {
					if change.SourceID == legacy.source.ID && change.Err != nil {
						return change.Err
					}
				}
				return err
			}
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			fixture := newSeekVideoFixture(t)
			asset, job, change := setup(t, fixture)
			_, claimErr, changeErr := claimDuring(t, fixture, asset, job, 1500*time.Millisecond, change)
			if deadlocked(claimErr) || deadlocked(changeErr) {
				t.Fatalf("deadlock: claim %v, enable %v", claimErr, changeErr)
			}
			if changeErr != nil {
				t.Fatalf("the enable failed: %v", changeErr)
			}
			if claimErr != nil && !errors.Is(claimErr, storage.ErrGeneratedAssetSourceDisabled) &&
				!errors.Is(claimErr, storage.ErrGeneratedAssetInvalid) {
				t.Fatalf("claim = %v", claimErr)
			}
			if queued, _ := assetQueued(t, fixture, asset); !queued {
				status, code, _ := assetState(t, fixture, asset)
				t.Fatalf("after the enable the asset is %s (%s); want it queued again", status, code)
			}
		})
	}
}

// A blob available on disabled sources A and B.
// A is enabled while a claim that found nothing readable is deciding whether
// it waits; the claim must not record a wait because B is still disabled: it
// reads A's copy, or the enable of A queues it again.
func TestAnotherDisabledCopyDoesNotHideAnEnabledOne(t *testing.T) {
	ctx := context.Background()
	fixture := newSeekVideoFixture(t)
	shared := newSharedBlob(t, fixture, "1")
	clip, job, _, err := fixture.database.RequestClip(ctx, fixture.library.ID, shared.blob, "two-copies",
		storage.ClipParameters{Width: 640, Height: 360, DurationMS: 2000})
	if err != nil {
		t.Fatal(err)
	}
	setSourceEnabled(t, fixture, shared.a, false)
	setSourceEnabled(t, fixture, shared.b, false)
	work, claimErr, enableErr := claimDuring(t, fixture, clip.ID, job.ID, time.Second, func() error {
		current, err := fixture.database.GetLibrarySource(context.Background(), shared.a.ID)
		if err != nil {
			return err
		}
		_, err = fixture.database.UpdateLibrarySource(context.Background(), shared.a.ID,
			storage.CreateLibrarySourceParams{Name: current.Name, Kind: current.Kind, Locator: current.Locator,
				Enabled: true})
		return err
	})
	if enableErr != nil {
		t.Fatalf("enable A: %v", enableErr)
	}
	switch {
	case claimErr == nil:
		if len(work.Locations) == 0 {
			t.Fatal("the claim succeeded with nothing to read")
		}
	case errors.Is(claimErr, storage.ErrGeneratedAssetSourceDisabled):
		recordSourceDisabled(t, fixture, clip.ID, job.ID)
		if queued, _ := assetQueued(t, fixture, clip.ID); !queued {
			t.Fatal("the clip waits for B although A, holding a copy, is enabled")
		}
	default:
		t.Fatalf("claim = %v", claimErr)
	}
}

// A repair walk that sets a listed asset pending
// before the enable queues it is not an error: the enable skips that asset,
// queues the rest and commits.
func TestARepairThatWinsTheRaceDoesNotAbortTheEnable(t *testing.T) {
	ctx := context.Background()
	fixture := newSeekVideoFixture(t)
	raw, bind := rawSQL(t, fixture)
	legacy := newLegacySource(t, fixture, "4")
	var assets []string
	for _, width := range []int64{640, 320} {
		clip, job, _, err := fixture.database.RequestClip(ctx, fixture.library.ID, legacy.blob,
			"race-"+string(rune('a'+width%7)), storage.ClipParameters{Width: width, Height: width * 9 / 16,
				DurationMS: 2000})
		if err != nil {
			t.Fatal(err)
		}
		assets = append(assets, clip.ID)
		_ = job
	}
	// Its source is disabled for its locator; enabling it with an absolute one
	// reopens its work in the enable's transaction (a
	// resume of source_disabled waits runs after the commit instead).
	if _, err := fixture.database.DisableUnresolvedSources(ctx); err != nil {
		t.Fatal(err)
	}
	for _, asset := range assets {
		if _, err := raw.ExecContext(ctx, bind(`UPDATE generated_assets SET status = 'failed',
			error_code = 'source_unavailable' WHERE id = ?`), asset); err != nil {
			t.Fatal(err)
		}
	}
	raced := ""
	reset := storage.SetRequeueAfterListForTest(func(ids []string) {
		if len(ids) == 0 || raced != "" {
			return
		}
		raced = ids[0]
		// A repair walk sets it pending on its own job first.
		if _, err := raw.ExecContext(context.Background(), bind(`UPDATE generated_assets SET status = 'pending'
			WHERE id = ?`), raced); err != nil {
			t.Error(err)
		}
	})
	_, enableErr := fixture.database.UpdateLibrarySource(ctx, legacy.source.ID, storage.CreateLibrarySourceParams{
		Name: legacy.source.Name, Kind: storage.LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	reset()
	if enableErr != nil {
		t.Fatalf("a repair that won the race aborted the enable: %v", enableErr)
	}
	if raced == "" {
		t.Fatal("the enable listed nothing")
	}
	for _, asset := range assets {
		if asset == raced {
			continue
		}
		if queued, _ := assetQueued(t, fixture, asset); !queued {
			t.Fatal("the rest of the batch was not queued")
		}
	}
	enabled, err := fixture.database.GetLibrarySource(ctx, legacy.source.ID)
	if err != nil || !enabled.Enabled {
		t.Fatalf("source = %+v, %v; want it enabled", enabled, err)
	}
}

// Saving a source that was already enabled (a
// rename) resumes nothing, and a resume looks only at the source's available
// copies: a blob whose copy on B is gone and whose only available copy is on
// disabled A keeps waiting.
func TestSavingAnEnabledSourceResumesNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newSeekVideoFixture(t)
	raw, bind := rawSQL(t, fixture)
	shared := newSharedBlob(t, fixture, "2")
	if _, err := raw.ExecContext(ctx, bind(`UPDATE file_locations SET available = FALSE WHERE source_id = ?`),
		shared.b.ID); err != nil {
		t.Fatal(err)
	}
	clip, job, _, err := fixture.database.RequestClip(ctx, fixture.library.ID, shared.blob, "rename",
		storage.ClipParameters{Width: 640, Height: 360, DurationMS: 2000})
	if err != nil {
		t.Fatal(err)
	}
	setSourceEnabled(t, fixture, shared.a, false)
	if _, err := fixture.database.ClaimGeneratedAsset(ctx, clip.ID, job.ID); !errors.Is(err,
		storage.ErrGeneratedAssetSourceDisabled) {
		t.Fatalf("claim = %v", err)
	}
	if _, err := fixture.database.UpdateLibrarySource(ctx, shared.b.ID, storage.CreateLibrarySourceParams{
		Name: "Renamed B", Kind: shared.b.Kind, Locator: shared.b.Locator, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if status, code, current := assetState(t, fixture, clip.ID); status != "failed" ||
		code != "source_disabled" || current != job.ID {
		t.Fatalf("after renaming B the clip is %s (%s) on job %s; want it still waiting for A", status, code,
			current)
	}
}

// A seek manifest that waited for its source and
// whose sprite is not ready when the source is enabled is left stale, so the
// sprite's completion (spriteReady) and the walk repair it, as they repair any
// stale manifest, even when its attempts are already at the automatic limit.
func TestAWaitingManifestWithoutItsSpriteIsLeftStale(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newSeekVideoFixture(t)
	raw, bind := rawSQL(t, fixture)
	legacy := enabledLegacySource(t, fixture, "5")
	sprite, spriteJob, _, err := fixture.database.RequestSeekAsset(ctx, fixture.library.ID, legacy.blob,
		"manifest-sprite", storage.SeekAssetParameters{Kind: storage.SeekAssetSprite,
			RenditionID: legacy.rendition, Width: 160, Height: 90, IntervalMS: 10_000, Columns: 3, Rows: 2})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.database.ClaimGeneratedAsset(ctx, sprite.ID, spriteJob.ID); err != nil {
		t.Fatal(err)
	}
	if err := fixture.database.StartGeneratedAssetAttempt(ctx, sprite.ID, spriteJob.ID, "software",
		"software:sprite"); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.database.CompleteGeneratedAsset(ctx, sprite.ID, spriteJob.ID, sprite.ID+".jpg",
		strings.Repeat("b", 64), 10); err != nil {
		t.Fatal(err)
	}
	vtt, _, _, err := fixture.database.RequestSeekAsset(ctx, fixture.library.ID, legacy.blob, "manifest-vtt",
		storage.SeekAssetParameters{Kind: storage.SeekAssetVTT, RenditionID: legacy.rendition,
			SpriteAssetID: sprite.ID})
	if err != nil {
		t.Fatal(err)
	}
	setSourceEnabled(t, fixture, legacy.source, false)
	// The manifest waited for the source with its attempts spent; its
	// sprite is being made again.
	if _, err := raw.ExecContext(ctx, bind(`UPDATE generated_assets SET status = 'failed',
		error_code = 'source_disabled', attempt_count = ? WHERE id = ?`),
		storage.AutomaticPresentationAssetAttemptLimit, vtt.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, bind(`UPDATE generated_assets SET status = 'pending' WHERE id = ?`),
		sprite.ID); err != nil {
		t.Fatal(err)
	}
	setSourceEnabled(t, fixture, legacy.source, true)
	if status, code, _ := assetState(t, fixture, vtt.ID); status != "stale" {
		t.Fatalf("the manifest is %s (%s); want it stale, for its sprite to repair", status, code)
	}
}

// Enabling a source resumes only what it has an
// available copy of. A's copy of the blob is gone and its only available copy
// is on disabled B: enabling A leaves the clip waiting for B.
func TestEnablingASourceResumesOnlyItsAvailableCopies(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newSeekVideoFixture(t)
	raw, bind := rawSQL(t, fixture)
	shared := newSharedBlob(t, fixture, "3")
	if _, err := raw.ExecContext(ctx, bind(`UPDATE file_locations SET available = FALSE WHERE source_id = ?`),
		shared.a.ID); err != nil {
		t.Fatal(err)
	}
	clip, job, _, err := fixture.database.RequestClip(ctx, fixture.library.ID, shared.blob, "gone-on-a",
		storage.ClipParameters{Width: 640, Height: 360, DurationMS: 2000})
	if err != nil {
		t.Fatal(err)
	}
	setSourceEnabled(t, fixture, shared.a, false)
	setSourceEnabled(t, fixture, shared.b, false)
	if _, err := fixture.database.ClaimGeneratedAsset(ctx, clip.ID, job.ID); !errors.Is(err,
		storage.ErrGeneratedAssetSourceDisabled) {
		t.Fatalf("claim = %v", err)
	}
	setSourceEnabled(t, fixture, shared.a, true)
	if status, code, current := assetState(t, fixture, clip.ID); status != "failed" ||
		code != "source_disabled" || current != job.ID {
		t.Fatalf("after enabling A the clip is %s (%s) on job %s; want it still waiting for B", status, code,
			current)
	}
}
