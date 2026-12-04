package storage_test

import (
	"context"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// The full reopen of a source disabled for its
// locator resets attempts only for the failures it is for (source_unavailable,
// software_generation_failed). A wait (no_readable_copy, source_disabled)
// spent no attempt by waiting, so it is resumed with its counters as they
// were, whether the source is enabled with an absolute locator or converted.
func TestAReopenResumesWaitsWithTheirAttempts(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"enable", "conversion"} {
		t.Run(path, func(t *testing.T) {
			ctx := context.Background()
			fixture := newSeekVideoFixture(t)
			raw, bind := rawSQL(t, fixture)
			legacy := newLegacySource(t, fixture, "1")
			waits := map[string]int{"no_readable_copy": 2, "source_disabled": 3}
			assets := map[string]string{}
			for code, attempts := range waits {
				clip, _, _, err := fixture.database.RequestClip(ctx, fixture.library.ID, legacy.blob, "wait-"+code,
					storage.ClipParameters{Width: 640, Height: 360 - int64(attempts)*2, DurationMS: 2000})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := raw.ExecContext(ctx, bind(`UPDATE generated_assets SET status = 'failed',
					error_code = ?, attempt_count = ? WHERE id = ?`), code, attempts, clip.ID); err != nil {
					t.Fatal(err)
				}
				assets[code] = clip.ID
			}
			if _, err := fixture.database.DisableUnresolvedSources(ctx); err != nil {
				t.Fatal(err)
			}
			if path == "enable" {
				if _, err := fixture.database.UpdateLibrarySource(ctx, legacy.source.ID,
					storage.CreateLibrarySourceParams{Name: legacy.source.Name,
						Kind: storage.LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true}); err != nil {
					t.Fatal(err)
				}
			} else if _, err := fixture.database.AbsolutizeRelativeSourceLocators(ctx, t.TempDir()); err != nil {
				t.Fatal(err)
			}
			for code, asset := range assets {
				queued, attempts := assetQueued(t, fixture, asset)
				resumed, err := fixture.database.GetGeneratedAsset(ctx, fixture.library.ID, asset)
				if err != nil {
					t.Fatal(err)
				}
				if !queued || attempts != waits[code] || resumed.ReopenCount != 0 {
					t.Errorf("%s wait after the %s: queued %v, %d attempts, reopen count %d; want it queued with "+
						"%d attempts, reopen count 0", code, path, queued, attempts, resumed.ReopenCount, waits[code])
				}
			}
		})
	}
}
