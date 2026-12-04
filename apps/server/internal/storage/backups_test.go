package storage_test

import (
	"context"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

const backupTestLibraryID = "00000000-0000-4000-8000-000000000001"

func TestInterruptedInstallationOperationsBecomeDurableFailures(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	item, err := database.StartInstallationBackup(ctx, backupTestLibraryID, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if err = database.RecoverInterruptedInstallationOperations(ctx); err != nil {
		t.Fatal(err)
	}
	failed, err := database.GetInstallationBackup(ctx, backupTestLibraryID, item.ID)
	if err != nil {
		t.Fatal(err)
	}
	if failed.Status != "failed" || failed.ErrorCode != "interrupted" || failed.CompletedAt == nil {
		t.Fatalf("interrupted backup was not durable: %#v", failed)
	}
}
