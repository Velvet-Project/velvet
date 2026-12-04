package storage_test

import (
	"context"
	"sync"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"
)

func TestServerSettingsAreClaimedOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	config := storagetest.Config(t)
	database, err := storage.Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if _, found, err := database.ServerSetting(ctx, "first_run.plugins"); err != nil || found {
		t.Fatalf("unset setting: found=%v %v", found, err)
	}
	var wg sync.WaitGroup
	claims := make(chan string, 8)
	for _, value := range []string{"completed", "skipped", "completed", "skipped", "completed", "skipped", "completed", "skipped"} {
		wg.Add(1)
		go func(value string) {
			defer wg.Done()
			claimed, err := database.ClaimServerSetting(ctx, "first_run.plugins", value)
			if err != nil {
				t.Error(err)
			}
			if claimed {
				claims <- value
			}
		}(value)
	}
	wg.Wait()
	close(claims)
	var won []string
	for value := range claims {
		won = append(won, value)
	}
	if len(won) != 1 {
		t.Fatalf("concurrent claims recorded %d values: %v", len(won), won)
	}
	reopened, err := storage.Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if value, found, err := reopened.ServerSetting(ctx, "first_run.plugins"); err != nil || !found || value != won[0] {
		t.Fatalf("persisted setting: %q found=%v %v, want %q", value, found, err, won[0])
	}
}
