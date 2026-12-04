package storage_test

import (
	"context"
	"errors"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// A deletion takes a clip's only copy, a claim
// finds no usable copy anywhere and records a wait (no_readable_copy, no
// attempt spent) instead of failing; when the deletion fails and puts the
// copy back the clip is queued again, at once (the lifecycle's own resume)
// or, for a copy restored any other way, by one sweep run.
func TestATransientlyMissingCopyWaitsAndResumes(t *testing.T) {
	t.Parallel()
	for _, restore := range []string{"the failed deletion", "a sweep"} {
		t.Run(restore, func(t *testing.T) {
			ctx := context.Background()
			fixture := newSeekVideoFixture(t)
			raw, bind := rawSQL(t, fixture)
			legacy := enabledLegacySource(t, fixture, "1")
			clip, job, _, err := fixture.database.RequestClip(ctx, fixture.library.ID, legacy.blob, "deleted",
				storage.ClipParameters{Width: 640, Height: 360, DurationMS: 2000})
			if err != nil {
				t.Fatal(err)
			}
			var location string
			if err := raw.QueryRowContext(ctx, bind(`SELECT id FROM file_locations WHERE source_id = ?
				AND relative_path = 'legacy.mp4'`), legacy.source.ID).Scan(&location); err != nil {
				t.Fatal(err)
			}
			target, err := fixture.database.GetFileLifecycleTarget(ctx, fixture.library.ID, location)
			if err != nil {
				t.Fatal(err)
			}
			deletion, err := fixture.database.BeginFileLifecycleOperation(ctx, target, "delete", "", "actor")
			if err != nil {
				t.Fatal(err)
			}
			if err := fixture.database.PrepareFileLifecycleDelete(ctx, deletion.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := fixture.database.ClaimGeneratedAsset(ctx, clip.ID, job.ID); !errors.Is(err,
				storage.ErrGeneratedAssetNoReadableCopy) {
				t.Fatalf("claim with the copy deleted = %v; want ErrGeneratedAssetNoReadableCopy", err)
			}
			status, code, _ := assetState(t, fixture, clip.ID)
			var attempts int
			if err := raw.QueryRowContext(ctx, bind(`SELECT attempt_count FROM generated_assets WHERE id = ?`),
				clip.ID).Scan(&attempts); err != nil {
				t.Fatal(err)
			}
			if status != "failed" || code != "no_readable_copy" || attempts != 0 {
				t.Fatalf("after the claim the clip is %s (%s) with %d attempts; want a recorded wait", status,
					code, attempts)
			}
			recordSourceDisabled(t, fixture, clip.ID, job.ID) // the job layer, late: changes nothing
			if restore == "the failed deletion" {
				if err := fixture.database.FailFileLifecycleOperation(ctx, deletion.ID, "delete_failed",
					true); err != nil {
					t.Fatal(err)
				}
			} else {
				if _, err := raw.ExecContext(ctx, bind(`UPDATE file_locations SET available = TRUE WHERE id = ?`),
					location); err != nil {
					t.Fatal(err)
				}
				if _, err := fixture.database.ReconcileSourceWaits(ctx, 100); err != nil {
					t.Fatal(err)
				}
			}
			if queued, attempts := assetQueued(t, fixture, clip.ID); !queued || attempts != 0 {
				status, code, _ := assetState(t, fixture, clip.ID)
				t.Fatalf("with its copy back the clip is %s (%s); want it queued again, attempts kept", status,
					code)
			}
		})
	}
}
