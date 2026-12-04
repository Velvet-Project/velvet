package storage

import (
	"context"
	"testing"
	"time"
)

func openPerformanceFixture(t *testing.T) *Database {
	t.Helper()
	database, err := Open(context.Background(), Config{DSN: testDSN(t)})
	if err != nil {
		t.Fatalf("open storage: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	return database
}

func TestJourneyTimingSummaryUsesNearestRankAndHidesSmallGroups(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openPerformanceFixture(t)
	now := time.Now()
	samples := make([]JourneyTimingSample, 0, 24)
	// 20 web browse_page samples: 1..20 ms, inserted out of order.
	for _, value := range []float64{20, 3, 17, 1, 9, 12, 5, 14, 2, 19, 8, 11, 4, 16, 7, 13, 6, 18, 10, 15} {
		server := value / 2
		samples = append(samples, JourneyTimingSample{Journey: "browse_page", Platform: "web", Build: "1.0.0",
			DurationMS: value, ServerMS: &server})
	}
	// Four iOS samples: count only.
	for _, value := range []float64{100, 200, 300, 400} {
		samples = append(samples, JourneyTimingSample{Journey: "app_ready", Platform: "ios", Build: "2.0+3",
			DurationMS: value})
	}
	if err := database.RecordJourneyTimingSamples(ctx, samples[:20], now); err != nil {
		t.Fatalf("record web samples: %v", err)
	}
	if err := database.RecordJourneyTimingSamples(ctx, samples[20:], now); err != nil {
		t.Fatalf("record ios samples: %v", err)
	}
	summary, err := database.SummarizeJourneyTimings(ctx, now.Add(-24*time.Hour))
	if err != nil {
		t.Fatalf("summarize: %v", err)
	}
	if len(summary) != 2 || summary[0].Journey != "app_ready" || summary[1].Journey != "browse_page" {
		t.Fatalf("summary order = %#v", summary)
	}
	small := summary[0]
	if small.Count != 4 || small.P50MS != nil || small.P75MS != nil || small.P95MS != nil || small.ServerP75MS != nil {
		t.Fatalf("small group exposed percentiles: %#v", small)
	}
	web := summary[1]
	// Nearest rank over 1..20: p50 = 10th, p75 = 15th, p95 = 19th value.
	if web.Count != 20 || web.P50MS == nil || *web.P50MS != 10 || *web.P75MS != 15 || *web.P95MS != 19 {
		t.Fatalf("web percentiles = %#v", web)
	}
	if web.ServerP75MS == nil || *web.ServerP75MS != 7.5 {
		t.Fatalf("web server p75 = %v", web.ServerP75MS)
	}
}

func TestJourneyTimingSamplesStoreMinutePrecisionAndPrune(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openPerformanceFixture(t)
	recorded := time.Date(2026, 10, 5, 12, 34, 56, 789, time.UTC)
	sample := []JourneyTimingSample{{Journey: "scene_open", Platform: "web", Build: "b", DurationMS: 42}}
	if err := database.RecordJourneyTimingSamples(ctx, sample, recorded); err != nil {
		t.Fatalf("record: %v", err)
	}
	var stored string
	if err := database.sql.QueryRowContext(ctx, `SELECT recorded_at FROM performance_journey_samples`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != "2026-10-05T12:34:00Z" {
		t.Fatalf("recorded_at = %q, want minute precision", stored)
	}
	if err := database.RecordJourneyTimingSamples(ctx, sample, recorded.Add(48*time.Hour)); err != nil {
		t.Fatalf("record recent: %v", err)
	}
	deleted, err := database.PruneJourneyTimingSamples(ctx, recorded.Add(24*time.Hour))
	if err != nil || deleted != 1 {
		t.Fatalf("prune = %d, %v; want 1", deleted, err)
	}
	summary, err := database.SummarizeJourneyTimings(ctx, recorded)
	if err != nil || len(summary) != 1 || summary[0].Count != 1 {
		t.Fatalf("remaining = %#v, %v", summary, err)
	}
}

func TestJourneyTimingSamplesRejectOutOfRangeValues(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openPerformanceFixture(t)
	negative := -1.0
	for _, sample := range []JourneyTimingSample{
		{Journey: "scene_open", Platform: "web", Build: "b", DurationMS: 600_001},
		{Journey: "scene_open", Platform: "web", Build: "b", DurationMS: 1, ServerMS: &negative},
		{Journey: "", Platform: "web", Build: "b", DurationMS: 1},
	} {
		if err := database.RecordJourneyTimingSamples(ctx, []JourneyTimingSample{sample}, time.Now()); err == nil {
			t.Fatalf("invalid sample accepted: %#v", sample)
		}
	}
	if err := database.RecordJourneyTimingSamples(ctx, nil, time.Now()); err == nil {
		t.Fatal("empty batch accepted")
	}
}

func TestNearestRank(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ percentile, count, want int }{
		{50, 1, 1}, {95, 1, 1}, {50, 5, 3}, {75, 5, 4}, {95, 5, 5}, {50, 20, 10}, {95, 20, 19}, {75, 0, 0},
	} {
		if got := nearestRank(test.percentile, test.count); got != test.want {
			t.Fatalf("nearestRank(%d, %d) = %d, want %d", test.percentile, test.count, got, test.want)
		}
	}
}
