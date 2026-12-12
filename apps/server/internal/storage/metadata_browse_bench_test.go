package storage_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// Run with -benchtime=100x or more. Use the real refresh bookkeeping paths
// without any network requests or changes to existing provider settings.
func BenchmarkBrowseDuringMetadata(b *testing.B) {
	f := sharedBenchmarkCatalog(b)
	ctx := b.Context()
	db := f.database
	params := storage.ListScenesPageParams{LibraryID: f.library.ID, Limit: benchmarkScenePageSize}
	page, err := db.ListScenesPage(ctx, params)
	if err != nil || len(page.Items) != params.Limit {
		b.Fatalf("warm page: %d, %v", len(page.Items), err)
	}
	provider, err := db.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: f.library.ID, Key: fmt.Sprintf("bench-%d", time.Now().UnixNano()),
		Name: "Benchmark", Version: "1", AllowedFields: []string{"name"},
	})
	if err != nil {
		b.Fatal(err)
	}
	write := func(i int) error {
		id := page.Items[i%len(page.Items)].ID
		if err := db.DeferMetadataProviderRefresh(ctx, storage.MetadataProviderRefreshTarget{
			ProviderID: provider.ID, LibraryID: f.library.ID, EntityID: id,
			Purpose: "recurring", DueAt: time.Now().UTC().Add(time.Hour),
		}); err != nil {
			return err
		}
		return db.RecordMetadataProviderEvent(ctx, storage.MetadataProviderEvent{
			ProviderID: provider.ID, LibraryID: f.library.ID, EntityID: id,
			Action: "refresh", Actor: "benchmark",
		})
	}
	// Repeat in reverse order so cache warm-up does not always favor refresh.
	for _, mode := range []string{"idle", "refresh", "refresh", "idle"} {
		b.Run(mode, func(b *testing.B) {
			stop := make(chan struct{})
			done := make(chan error, 1)
			writes := 0
			if mode == "refresh" {
				go func() {
					ticker := time.NewTicker(75 * time.Millisecond)
					defer ticker.Stop()
					for {
						if err := write(writes); err != nil {
							done <- err
							return
						}
						writes++
						select {
						case <-stop:
							done <- nil
							return
						case <-ticker.C:
						}
					}
				}()
			}
			timings := make([]time.Duration, b.N)
			b.ResetTimer()
			var readErr error
			for i := range timings {
				start := time.Now()
				_, readErr = db.ListScenesPage(ctx, params)
				timings[i] = time.Since(start)
				if readErr != nil {
					break
				}
			}
			b.StopTimer()
			if mode == "refresh" {
				close(stop)
				if err := <-done; err != nil {
					b.Fatal(err)
				}
			}
			if readErr != nil {
				b.Fatal(readErr)
			}
			slices.Sort(timings)
			b.ReportMetric(float64(writes), "refreshes")
			b.ReportMetric(float64(timings[(b.N-1)/2])/1e6, "p50-ms")
			b.ReportMetric(float64(timings[(b.N*95-1)/100])/1e6, "p95-ms")
		})
	}
}
