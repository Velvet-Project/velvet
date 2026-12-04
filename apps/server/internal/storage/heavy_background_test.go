package storage

import (
	"fmt"
	"slices"
	"testing"
)

func TestHeavyBackgroundQueueSkipsLargeSourcesAndKeepsTheirPosition(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openCanvasRepairDatabase(t)
	library, err := db.CreateLibrary(ctx, CreateLibraryParams{Name: "Heavy processing"})
	if err != nil {
		t.Fatal(err)
	}
	source, err := db.CreateLibrarySource(ctx, CreateLibrarySourceParams{LibraryID: library.ID,
		Name: "Media", Kind: LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	var jobs []string
	for i, dimensions := range []struct{ width, height int }{
		{5760, 2880}, {2000, 5760}, {5759, 5759}, {7680, 3840},
	} {
		path := fmt.Sprintf("video-%d.mp4", i)
		file := stageFlatCanvas(t, db, library.ID, source.ID, path, fmt.Sprintf("%064x", i+1))
		if _, err := db.sql.ExecContext(ctx, "UPDATE media_inspections SET width=$1,height=$2 WHERE blob_id=$3",
			dimensions.width, dimensions.height, file.blobID); err != nil {
			t.Fatal(err)
		}
		interactive := i == 3
		_, job, _, err := db.RequestThumbnail(ctx, library.ID, file.blobID, path,
			ThumbnailParameters{Width: 320, Height: 180, RecipeVersion: "scene-cover-v1", Interactive: interactive})
		if err != nil {
			t.Fatal(err)
		}
		jobs = append(jobs, job.ID)
	}

	held, err := db.CountHeavyBackgroundJobs(ctx)
	if err != nil || held != 2 {
		t.Fatalf("held queue count = %d, error %v", held, err)
	}
	small, err := db.ListRunnableGeneratedAssetJobsWithoutHeavy(ctx, GeneratedAssetJobLaneBackground, 20)
	if err != nil || len(small) != 1 || small[0].ID != jobs[2] {
		t.Fatalf("queue during the hold = %+v, error %v", small, err)
	}
	user, err := db.ListRunnableGeneratedAssetJobsWithoutHeavy(ctx, GeneratedAssetJobLaneInteractive, 20)
	if err != nil || len(user) != 1 || user[0].ID != jobs[3] {
		t.Fatalf("interactive work during the hold = %+v, error %v", user, err)
	}
	all, err := db.ListRunnableGeneratedAssetJobs(ctx, GeneratedAssetJobLaneBackground, 20)
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, len(all))
	for _, job := range all {
		ids = append(ids, job.ID)
		if job.Status != JobQueued || job.Attempt != 0 {
			t.Fatalf("holding changed job state: %+v", job)
		}
	}
	if !slices.Equal(ids, jobs[:3]) {
		t.Fatalf("queue after the hold changed order: got %v want %v", ids, jobs[:3])
	}
}
