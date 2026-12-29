package backup_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/backup"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// A backup made before the plugins got their current IDs brings the old ones back. They move with the restore
// itself, in a database whose own start found none.
func TestRestoreMovesOldPluginIDsInJobs(t *testing.T) {
	ctx := context.Background()
	const legacy, current = "app.velvet.people-identification", "app.velvetproject.people-identification"
	root := t.TempDir()
	source := openRestoreFixture(t)
	job, _, err := source.CreateJob(ctx, storage.CreateJobParams{LibraryID: libraryID, Type: storage.JobTypeExtensionTask,
		OwnerExtensionID: legacy, MaxAttempts: 1, ProgressTotal: 1, ProgressUnit: "task", RequestJSON: json.RawMessage(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	creator, err := backup.New(source, backup.Config{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	created, err := creator.Create(ctx, libraryID, backup.CreateRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if kept, err := source.GetJob(ctx, libraryID, job.ID); err != nil || kept.OwnerExtensionID != legacy {
		t.Fatalf("the backup holds no old ID: %+v, %v", kept, err)
	}
	target := openRestoreFixture(t)
	restorer, err := backup.New(target, backup.Config{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := restorer.PlanRestore(ctx, libraryID, created.ID, backup.RestoreRequest{})
	if err != nil || len(plan.Conflicts) != 0 {
		t.Fatalf("plan = %+v, %v", plan, err)
	}
	if _, err := restorer.ApplyRestore(ctx, libraryID, plan.RestoreID, plan.Confirmation); err != nil {
		t.Fatal(err)
	}
	restored, err := target.GetJob(ctx, libraryID, job.ID)
	if err != nil || restored.OwnerExtensionID != current {
		t.Fatalf("restored job: %+v, %v", restored, err)
	}
}
