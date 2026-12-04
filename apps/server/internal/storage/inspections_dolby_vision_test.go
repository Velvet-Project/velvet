package storage_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestPostgresUnprobedDolbyVisionProfilesAreListedAndStoredOnce(t *testing.T) {
	t.Parallel()
	database := openPostgresTestDatabase(t)
	ctx := context.Background()
	library := createReconciliationLibrary(t, database, "Dolby Vision")
	root := t.TempDir()
	source := createReconciliationSource(t, database, library.ID, "Media", root)
	now := time.Now().UTC()
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: library.ID, SourceID: source.ID,
		RelativePath: "dv.mp4", SHA256: strings.Repeat("d", 64), Size: 100, ModifiedAt: now, ObservedAt: now}}); err != nil {
		t.Fatal(err)
	}
	work, err := database.ClaimPendingInspection(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// An inspection from before profiles were stored.
	if err := database.CompleteInspection(ctx, storage.InspectionResult{BlobID: work.BlobID, Container: "mov,mp4",
		VideoCodec: "hevc", Width: 3840, Height: 2160, DurationMS: 60_000, HDRFormat: "dolby_vision",
		DolbyVisionProfile: -1, DolbyVisionLevel: -1, DolbyVisionCompatibility: -1}); err != nil {
		t.Fatal(err)
	}
	targets, err := database.ListUnprobedDolbyVision(ctx, "", 10)
	if err != nil || len(targets) != 1 || targets[0].BlobID != work.BlobID || targets[0].RelativePath != "dv.mp4" ||
		targets[0].SizeBytes != 100 || !targets[0].ModifiedAt.Equal(now.Truncate(time.Microsecond)) &&
		targets[0].ModifiedAt.Sub(now).Abs() > time.Millisecond {
		t.Fatalf("targets = %#v %v", targets, err)
	}
	if after, err := database.ListUnprobedDolbyVision(ctx, work.BlobID, 10); err != nil || len(after) != 0 {
		t.Fatalf("the cursor did not page past the listed file: %#v %v", after, err)
	}
	if err := database.SetInspectionDolbyVision(ctx, work.BlobID,
		storage.DolbyVisionConfiguration{Profile: 7, Level: 6, Compatibility: 6}); err != nil {
		t.Fatal(err)
	}
	// A known profile is never replaced, and the file is not listed again.
	if err := database.SetInspectionDolbyVision(ctx, work.BlobID,
		storage.DolbyVisionConfiguration{Profile: storage.DolbyVisionProbeFailed}); err != nil {
		t.Fatal(err)
	}
	if targets, err := database.ListUnprobedDolbyVision(ctx, "", 10); err != nil || len(targets) != 0 {
		t.Fatalf("a read file was listed again: %#v %v", targets, err)
	}
	scenes, err := database.ListScenes(ctx, library.ID)
	if err != nil || len(scenes) == 0 {
		t.Fatalf("scenes = %#v %v", scenes, err)
	}
	graph, err := database.GetCanonicalSceneGraph(ctx, scenes[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	rendition := graph.Editions[0].Presentations[0].Renditions[0].Rendition
	if rendition.DolbyVisionProfile != 7 || rendition.DolbyVisionLevel != 6 || rendition.DolbyVisionCompatibility != 6 {
		t.Fatalf("rendition profile %d level %d compatibility %d", rendition.DolbyVisionProfile,
			rendition.DolbyVisionLevel, rendition.DolbyVisionCompatibility)
	}
	if err := database.SetInspectionDolbyVision(ctx, work.BlobID, storage.DolbyVisionConfiguration{Profile: 99}); err == nil {
		t.Fatal("an impossible profile was accepted")
	}
}
