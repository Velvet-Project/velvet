package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// The backlog reads use metadata_provider_refresh_provider_due_idx
// (provider_id, next_refresh_at): the oldest due time is one index probe and
// the hold's deferred count an equality range, whatever the table's size.
// The two counts read only the provider's (overdue) entries, from the index
// or the table as the planner finds cheaper.
const (
	backlogTargetsQuery = `SELECT COUNT(*) FROM metadata_provider_refresh_targets WHERE provider_id=?`
	backlogOverdueQuery = `SELECT COUNT(*) FROM metadata_provider_refresh_targets
		WHERE provider_id=? AND next_refresh_at<=?`
	backlogOldestQuery = `SELECT next_refresh_at FROM metadata_provider_refresh_targets
		WHERE provider_id=? AND next_refresh_at<=? ORDER BY next_refresh_at LIMIT 1`
	backlogHeldDeferredQuery = `SELECT COUNT(*) FROM metadata_provider_refresh_targets
		WHERE provider_id=? AND next_refresh_at=?`
)

// MetadataProviderBacklog is one provider's lookup backlog for the admin
// read: how many refresh targets it has and how far behind it is.
type MetadataProviderBacklog struct {
	ProviderID, Key, Name    string
	Enabled, OutboundEnabled bool
	// Targets counts every refresh target; Overdue those due at the read.
	Targets, Overdue int64
	// OldestDueAt is the earliest due time of an overdue target, or zero.
	OldestDueAt time.Time
	// Fetched24h and Fetched7d count distinct entities the provider looked
	// up successfully in the last 24 hours and 7 days.
	Fetched24h, Fetched7d int64
	// LastSuccessAt is the newest completed run; LastErrorAt and
	// LastErrorCode the newest failed run.
	LastSuccessAt, LastErrorAt time.Time
	LastErrorCode              string
	// HoldUntil is the stored Provider Hold end, or zero when never held.
	// Held reports whether it is still in force at the read.
	HoldUntil time.Time
	Held      bool
	// HoldReason is why the hold in force was set (retry_after or
	// rate_limited) and HoldReasonAt when; for a hold set before reasons were
	// stored, the newest throttled run's code and time. HoldDeferred counts
	// the targets the hold moved to its end.
	HoldReason   string
	HoldReasonAt time.Time
	HoldDeferred int64
}

// MetadataLookupBacklog is the per-provider lookup backlog of a library and
// whether background lookups are paused.
type MetadataLookupBacklog struct {
	ObservedAt            time.Time
	MetadataLookupsPaused bool
	Providers             []MetadataProviderBacklog
}

// GetMetadataLookupBacklog reads every provider's backlog in the library at
// now. Counts come from the refresh targets and the per-run history events,
// which retention prunes after their window.
func (database *Database) GetMetadataLookupBacklog(ctx context.Context, libraryID string,
	now time.Time) (MetadataLookupBacklog, error) {
	if libraryID == "" || now.IsZero() {
		return MetadataLookupBacklog{}, ErrMetadataProviderInvalid
	}
	now = now.UTC()
	policy, err := database.GetProcessingPolicy(ctx)
	if err != nil {
		return MetadataLookupBacklog{}, fmt.Errorf("read processing policy: %w", err)
	}
	// Every provider of the library (up to 200), disabled ones included, so
	// the page shows why a backlog is not moving.
	providers, err := database.ListMetadataProviders(ctx, libraryID)
	if err != nil {
		return MetadataLookupBacklog{}, err
	}
	result := MetadataLookupBacklog{ObservedAt: now, MetadataLookupsPaused: policy.MetadataLookupsPaused,
		Providers: make([]MetadataProviderBacklog, 0, len(providers))}
	for _, provider := range providers {
		backlog, err := database.metadataProviderBacklog(ctx, provider, now)
		if err != nil {
			return MetadataLookupBacklog{}, err
		}
		result.Providers = append(result.Providers, backlog)
	}
	return result, nil
}

func (database *Database) metadataProviderBacklog(ctx context.Context, provider MetadataProvider,
	now time.Time) (MetadataProviderBacklog, error) {
	backlog := MetadataProviderBacklog{ProviderID: provider.ID, Key: provider.Key, Name: provider.Name,
		Enabled: provider.Enabled, OutboundEnabled: provider.OutboundEnabled}
	stamp := formatTime(now)
	var oldest sql.NullString
	if err := database.sql.QueryRowContext(ctx, database.bind(backlogTargetsQuery), provider.ID).Scan(
		&backlog.Targets); err != nil {
		return backlog, fmt.Errorf("count metadata provider targets: %w", err)
	}
	if err := database.sql.QueryRowContext(ctx, database.bind(backlogOverdueQuery), provider.ID, stamp).Scan(
		&backlog.Overdue); err != nil {
		return backlog, fmt.Errorf("count metadata provider backlog: %w", err)
	}
	if err := database.sql.QueryRowContext(ctx, database.bind(backlogOldestQuery), provider.ID, stamp).Scan(
		&oldest); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return backlog, fmt.Errorf("read oldest metadata provider backlog: %w", err)
	}
	if oldest.Valid && oldest.String != "" {
		parsed, err := parseTime(oldest.String)
		if err != nil {
			return backlog, err
		}
		backlog.OldestDueAt = parsed
	}
	if err := database.lookupWindowCounts(ctx, provider.ID, now, &backlog); err != nil {
		return backlog, err
	}
	var err error
	if backlog.LastSuccessAt, _, err = database.latestProviderRunEvent(ctx, provider.ID,
		MetadataProviderRunCompleted, ""); err != nil {
		return backlog, err
	}
	if backlog.LastErrorAt, backlog.LastErrorCode, err = database.latestProviderRunEvent(ctx, provider.ID,
		MetadataProviderRunFailed, ""); err != nil {
		return backlog, err
	}
	if provider.HoldUntil != nil && !provider.HoldUntil.IsZero() {
		backlog.HoldUntil = provider.HoldUntil.UTC()
		backlog.Held = backlog.HoldUntil.After(now)
		if backlog.Held {
			if backlog.HoldReason, backlog.HoldReasonAt, err = database.MetadataProviderHoldReason(ctx,
				provider.ID); err != nil {
				return backlog, err
			}
			if backlog.HoldReason == "" {
				// A hold set before reasons were stored: the newest
				// throttled run explains it.
				if backlog.HoldReasonAt, backlog.HoldReason, err = database.latestProviderRunEvent(ctx, provider.ID,
					MetadataProviderRunFailed, "rate_limited"); err != nil {
					return backlog, err
				}
			}
			if err := database.sql.QueryRowContext(ctx, database.bind(backlogHeldDeferredQuery),
				provider.ID, formatTime(backlog.HoldUntil)).Scan(&backlog.HoldDeferred); err != nil {
				return backlog, fmt.Errorf("count held metadata refreshes: %w", err)
			}
		}
	}
	return backlog, nil
}

// latestProviderRunEvent returns the newest run event of action for the
// provider and its failure code, optionally only events with code. It reads
// the newest events by the provider index and checks the code in Go, so the
// read stays bounded.
func (database *Database) latestProviderRunEvent(ctx context.Context, providerID, action,
	code string) (time.Time, string, error) {
	limit := 1
	if code != "" {
		limit = 50
	}
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT occurred_at,detail_json
		FROM metadata_provider_events WHERE provider_id=? AND action=?
		ORDER BY occurred_at DESC,id DESC LIMIT ?`), providerID, action, limit)
	if err != nil {
		return time.Time{}, "", fmt.Errorf("read metadata provider run events: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var occurred, detail string
		if err := rows.Scan(&occurred, &detail); err != nil {
			return time.Time{}, "", fmt.Errorf("scan metadata provider run event: %w", err)
		}
		var decoded struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal([]byte(detail), &decoded)
		if code != "" && decoded.Code != code {
			continue
		}
		at, err := parseTime(occurred)
		if err != nil {
			return time.Time{}, "", err
		}
		return at, decoded.Code, nil
	}
	if err := rows.Err(); err != nil {
		return time.Time{}, "", fmt.Errorf("iterate metadata provider run events: %w", err)
	}
	return time.Time{}, "", nil
}

// One indexed pass supplies both windows. The local setting only applies to
// this admin read. A large catalog can still spill without blocking writes.
func (database *Database) lookupWindowCounts(ctx context.Context, providerID string, now time.Time, backlog *MetadataProviderBacklog) error {
	tx, err := database.sql.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "SET LOCAL work_mem='32MB'"); err != nil {
		return err
	}
	// A literal predicate lets generic plans use the partial covering index.
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FILTER (WHERE latest>=?), COUNT(*)
 FROM (SELECT entity_id COLLATE "C",MAX(occurred_at) AS latest FROM metadata_provider_events
 WHERE provider_id=? AND action='run_completed' AND occurred_at>=? AND occurred_at<=? GROUP BY 1) successes`),
		formatTime(now.Add(-24*time.Hour)), providerID, formatTime(now.Add(-7*24*time.Hour)), formatTime(now)).Scan(&backlog.Fetched24h, &backlog.Fetched7d); err != nil {
		return fmt.Errorf("count metadata provider fetches: %w", err)
	}
	return tx.Commit()
}
