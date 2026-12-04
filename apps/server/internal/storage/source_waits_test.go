package storage_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// enabledLegacySource is newLegacySource given an absolute locator and enabled:
// an ordinary enabled source with a video, its rendition, and an archive member.
func enabledLegacySource(t *testing.T, fixture seekVideoFixture, digit string) legacyFixture {
	t.Helper()
	ctx := context.Background()
	legacy := newLegacySource(t, fixture, digit)
	if _, err := fixture.database.DisableUnresolvedSources(ctx); err != nil {
		t.Fatal(err)
	}
	enabled, err := fixture.database.UpdateLibrarySource(ctx, legacy.source.ID, storage.CreateLibrarySourceParams{
		Name: legacy.source.Name, Kind: storage.LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	legacy.source = enabled
	claimAll(t, fixture)
	return legacy
}

// setSourceEnabled enables or disables a source the way an administrator
// does, keeping everything else.
func setSourceEnabled(t *testing.T, fixture seekVideoFixture, source storage.LibrarySource, enabled bool) {
	t.Helper()
	current, err := fixture.database.GetLibrarySource(context.Background(), source.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.database.UpdateLibrarySource(context.Background(), source.ID, storage.CreateLibrarySourceParams{
		Name: current.Name, Kind: current.Kind, Locator: current.Locator, Enabled: enabled,
		Writable: current.Writable}); err != nil {
		t.Fatal(err)
	}
}

// recordSourceDisabled is what the job layer does with the generator's
// source_disabled: it records the failure against the job it ran.
func recordSourceDisabled(t *testing.T, fixture seekVideoFixture, asset, job string) {
	t.Helper()
	err := fixture.database.FailGeneratedAsset(context.Background(), asset, job, "source_disabled",
		storage.GeneratedAssetFailureMessage("source_disabled"))
	if err != nil && !errors.Is(err, storage.ErrGeneratedAssetInvalid) {
		t.Fatalf("record source_disabled: %v", err)
	}
}

// An asset that waited for a source an
// administrator disabled (no reason recorded) resumes when the source is
// enabled again: a clip, which no repair walk revisits, is queued again.
func TestAManuallyDisabledSourceResumesItsWaitingAssets(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newSeekVideoFixture(t)
	legacy := enabledLegacySource(t, fixture, "1")
	clip, job, _, err := fixture.database.RequestClip(ctx, fixture.library.ID, legacy.blob, "waits",
		storage.ClipParameters{Width: 640, Height: 360, DurationMS: 2000})
	if err != nil {
		t.Fatal(err)
	}
	setSourceEnabled(t, fixture, legacy.source, false)
	if _, err := fixture.database.ClaimGeneratedAsset(ctx, clip.ID, job.ID); !errors.Is(err,
		storage.ErrGeneratedAssetSourceDisabled) {
		t.Fatalf("claim on a manually disabled source = %v; want ErrGeneratedAssetSourceDisabled", err)
	}
	recordSourceDisabled(t, fixture, clip.ID, job.ID)
	setSourceEnabled(t, fixture, legacy.source, true)
	if queued, _ := assetQueued(t, fixture, clip.ID); !queued {
		t.Fatal("a clip that waited for a manually disabled source was not queued when it was enabled")
	}
	if resumed, err := fixture.database.GetGeneratedAsset(ctx, fixture.library.ID, clip.ID); err != nil ||
		resumed.ReopenCount != 0 {
		t.Fatalf("resumed clip reopen count = %d, %v; want 0 (no attempts were reset)", resumed.ReopenCount, err)
	}
}

// The source is enabled after a claim was refused
// for it but before the refusal is recorded. The asset must not be left
// failed as source_disabled on an enabled source with no job.
func TestAnEnableBetweenARefusalAndItsRecordLosesNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newSeekVideoFixture(t)
	legacy := newLegacySource(t, fixture, "2")
	clip, job, _, err := fixture.database.RequestClip(ctx, fixture.library.ID, legacy.blob, "racing",
		storage.ClipParameters{Width: 640, Height: 360, DurationMS: 2000})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.database.DisableUnresolvedSources(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.database.ClaimGeneratedAsset(ctx, clip.ID, job.ID); !errors.Is(err,
		storage.ErrGeneratedAssetSourceDisabled) {
		t.Fatalf("claim = %v; want ErrGeneratedAssetSourceDisabled", err)
	}
	if _, err := fixture.database.UpdateLibrarySource(ctx, legacy.source.ID, storage.CreateLibrarySourceParams{
		Name: legacy.source.Name, Kind: storage.LibrarySourceKindFilesystem, Locator: t.TempDir(),
		Enabled: true}); err != nil {
		t.Fatal(err)
	}
	recordSourceDisabled(t, fixture, clip.ID, job.ID) // the job layer, late
	if queued, _ := assetQueued(t, fixture, clip.ID); !queued {
		t.Fatal("an enable between the refusal and its record left the clip failed with no job")
	}
}

// An enable that starts while a claim
// that found nothing readable is deciding whether it waits is serialized
// with it: the claim holds the source (FOR SHARE), records the wait and
// commits, and the enable, which waited
// for it, then queues the asset again. No asset is left failed on an enabled
// source with no job.
func TestAnEnableDuringARefusalIsSerializedWithIt(t *testing.T) {
	ctx := context.Background()
	fixture := newSeekVideoFixture(t)
	legacy := newLegacySource(t, fixture, "3")
	clip, job, _, err := fixture.database.RequestClip(ctx, fixture.library.ID, legacy.blob, "serialized",
		storage.ClipParameters{Width: 640, Height: 360, DurationMS: 2000})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.database.DisableUnresolvedSources(ctx); err != nil {
		t.Fatal(err)
	}
	locator := t.TempDir()
	enabled := make(chan error, 1)
	committedFirst := false
	reset := storage.SetClaimAfterLocationsForTest(func() {
		go func() {
			_, err := fixture.database.UpdateLibrarySource(context.Background(), legacy.source.ID,
				storage.CreateLibrarySourceParams{Name: legacy.source.Name,
					Kind: storage.LibrarySourceKindFilesystem, Locator: locator, Enabled: true})
			enabled <- err
		}()
		select {
		case err := <-enabled:
			committedFirst = true
			enabled <- err
		case <-time.After(500 * time.Millisecond): // it waits for the claim
		}
	})
	work, claimErr := fixture.database.ClaimGeneratedAsset(ctx, clip.ID, job.ID)
	reset()
	if err := <-enabled; err != nil {
		t.Fatalf("enable: %v", err)
	}
	if committedFirst {
		t.Fatal("the enable committed while the claim held the source")
	}
	switch {
	case committedFirst:
		if claimErr != nil || len(work.Locations) == 0 {
			t.Fatalf("claim after the enable committed = %d locations, %v; want it retried and readable",
				len(work.Locations), claimErr)
		}
	case errors.Is(claimErr, storage.ErrGeneratedAssetSourceDisabled):
		recordSourceDisabled(t, fixture, clip.ID, job.ID)
		if queued, _ := assetQueued(t, fixture, clip.ID); !queued {
			t.Fatal("the wait recorded before the enable was not queued again by it")
		}
	default:
		t.Fatalf("claim = %v; want the wait recorded before the enable", claimErr)
	}
}

// On PostgreSQL, a claim that starts while
// an enable has updated the source but not committed waits for it: it locks
// the asset's sources before it reads the asset or its locations, so it then
// finds the source enabled and reads the file. A claim that did not wait would
// read the source as disabled and record a wait the enable never sees.
func TestAClaimWaitsForAnEnableInFlight(t *testing.T) {
	ctx := context.Background()
	fixture := newSeekVideoFixture(t)
	raw, bind := rawSQL(t, fixture)
	legacy := newLegacySource(t, fixture, "6")
	clip, job, _, err := fixture.database.RequestClip(ctx, fixture.library.ID, legacy.blob, "in-flight",
		storage.ClipParameters{Width: 640, Height: 360, DurationMS: 2000})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.database.DisableUnresolvedSources(ctx); err != nil {
		t.Fatal(err)
	}
	enable, err := raw.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := enable.ExecContext(ctx, bind(`UPDATE library_sources SET enabled = TRUE, disabled_reason = NULL,
		locator = ?, locator_hash = ? WHERE id = ?`), t.TempDir(), "in-flight", legacy.source.ID); err != nil {
		_ = enable.Rollback()
		t.Fatal(err)
	}
	committed := make(chan error, 1)
	go func() {
		time.Sleep(300 * time.Millisecond)
		committed <- enable.Commit()
	}()
	work, claimErr := fixture.database.ClaimGeneratedAsset(ctx, clip.ID, job.ID)
	if err := <-committed; err != nil {
		t.Fatalf("enable in flight: %v", err)
	}
	if claimErr != nil || len(work.Locations) == 0 {
		t.Fatalf("claim during an enable in flight = %d locations, %v; want it to wait and read the file",
			len(work.Locations), claimErr)
	}
}
