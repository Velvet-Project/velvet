package storage

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

// At a large scale of refresh targets (about 158,000 for one provider),
// the backlog's oldest due time and the hold's deferred count are probes of
// metadata_provider_refresh_provider_due_idx, never a scan of the table, and
// the counts stay well within an admin read.
func TestMetadataBacklogReadsUseTheProviderDueIndexOnPostgres(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := Open(ctx, upgradeTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, CreateLibraryParams{Name: "Backlog plan"})
	if err != nil {
		t.Fatal(err)
	}
	var providers []string
	for _, key := range []string{"timestamp_trade", "custom"} {
		provider, err := database.CreateMetadataProvider(ctx, CreateMetadataProviderParams{LibraryID: library.ID,
			Key: key, Name: key, Version: "1", Adapter: MetadataProviderAdapterCustomJSON,
			Endpoint: "https://metadata.example/" + key, AllowedFields: []string{"name"}})
		if err != nil {
			t.Fatal(err)
		}
		providers = append(providers, provider.ID)
	}
	// 158,000 targets for the first provider due from 2026-10-23 on, every
	// 20 seconds, and 40,000 for the other.
	for index, count := range []int{158_000, 40_000} {
		if _, err := database.sql.ExecContext(ctx, `INSERT INTO metadata_provider_refresh_targets
			(provider_id,library_id,entity_id,next_refresh_at,updated_at,purpose)
			SELECT $1,$2,$3||g,to_char(timestamp '2026-10-23' + g * interval '20 seconds','YYYY-MM-DD"T"HH24:MI:SS"Z"'),
			'2026-10-23T00:00:00Z','recurring' FROM generate_series(1,$4::int) g`,
			providers[index], library.ID, string(rune('a'+index))+"-", count); err != nil {
			t.Fatal(err)
		}
	}
	// As autovacuum leaves a settled table: statistics and the visibility map.
	if _, err := database.sql.ExecContext(ctx, `VACUUM ANALYZE metadata_provider_refresh_targets`); err != nil {
		t.Fatal(err)
	}
	now := formatTime(time.Date(2026, 11, 13, 9, 0, 0, 0, time.UTC))
	explain := func(name, query string, args ...any) string {
		t.Helper()
		rows, err := database.sql.QueryContext(ctx, "EXPLAIN (ANALYZE, BUFFERS) "+database.bind(query), args...)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var plan []string
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, line)
		}
		text := strings.Join(plan, "\n")
		t.Logf("%s plan:\n%s", name, text)
		return text
	}
	// The oldest due time and the hold's deferred count are index probes.
	for name, query := range map[string]string{"oldest due": backlogOldestQuery,
		"held deferred": backlogHeldDeferredQuery} {
		text := explain(name, query, providers[0], now)
		if strings.Contains(text, "Seq Scan") || !strings.Contains(text, "metadata_provider_refresh_provider_due_idx") {
			t.Fatalf("%s read does not use the provider due index:\n%s", name, text)
		}
	}
	// The counts read the provider's (overdue) entries once, well within an
	// admin page read.
	for name, query := range map[string]struct {
		sql  string
		args []any
	}{"overdue": {backlogOverdueQuery, []any{providers[0], now}}, "targets": {backlogTargetsQuery, []any{providers[0]}}} {
		text := explain(name, query.sql, query.args...)
		var milliseconds float64
		for _, line := range strings.Split(text, "\n") {
			if _, err := fmt.Sscanf(strings.TrimSpace(line), "Execution Time: %f ms", &milliseconds); err == nil {
				break
			}
		}
		if milliseconds <= 0 || milliseconds > 500 {
			t.Fatalf("%s count took %.1f ms:\n%s", name, milliseconds, text)
		}
	}
	backlog, err := database.GetMetadataLookupBacklog(ctx, library.ID, time.Date(2026, 11, 13, 9, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range backlog.Providers {
		// Due every 20 seconds from 2026-10-23T00:00:20Z: 21 days 9 hours
		// to the read is 92,340 due.
		if item.ProviderID == providers[0] && (item.Targets != 158_000 || item.Overdue != 92_340 ||
			!item.OldestDueAt.Equal(time.Date(2026, 10, 23, 0, 0, 20, 0, time.UTC))) {
			t.Fatalf("backlog = %+v", item)
		}
	}
}
