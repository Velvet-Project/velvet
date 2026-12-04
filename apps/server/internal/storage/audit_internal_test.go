package storage

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestPruneAuthorizationAuditEventsRetainsRecentEvents(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := Open(ctx, Config{DSN: testDSN(t)})
	if err != nil {
		t.Fatalf("open storage: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	record := func(requestID string) AuthorizationAuditEvent {
		event, err := database.RecordAuthorizationAuditEvent(ctx, RecordAuthorizationAuditEventParams{
			ActorKind: "system", ActorSubjectDigest: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			ActorRole: "system", Action: "test.audit", Outcome: "completed", RequestID: requestID,
		})
		if err != nil {
			t.Fatalf("record audit event: %v", err)
		}
		return event
	}
	old := record("old")
	recent := record("recent")
	if _, err := database.sql.ExecContext(ctx, database.bind(`UPDATE authorization_audit_events SET created_at = ? WHERE id = ?`),
		formatTime(time.Now().Add(-48*time.Hour)), old.ID); err != nil {
		t.Fatalf("age audit event: %v", err)
	}
	deleted, err := database.PruneAuthorizationAuditEvents(ctx, time.Now().Add(-24*time.Hour))
	if err != nil || deleted != 1 {
		t.Fatalf("prune audit events = %d, %v; want 1, nil", deleted, err)
	}
	events, err := database.ListAuthorizationAuditEvents(ctx, 10)
	if err != nil || len(events) != 1 || events[0].ID != recent.ID {
		t.Fatalf("retained audit events = %#v, %v", events, err)
	}
}

// Audit events list newest first by when they were created. Stored creation times drop the fraction's
// trailing zeros, so as text "…:05.123Z" sorts after "…:05.1234Z" though it
// is 0.4 ms earlier: a request's "attempted" event then listed before its
// "succeeded" one.
func TestAuthorizationAuditEventsOrderAsTime(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	config := upgradeTestConfig(t)
	database, err := Open(ctx, config)
	if err != nil {
		t.Fatalf("open storage: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	second := time.Date(2026, 11, 12, 10, 0, 5, 0, time.UTC)
	// Rows are inserted as every server version inserts them, so a
	// server not yet upgraded keys its rows the same way.
	insert := func(requestID string, at time.Time) {
		t.Helper()
		if _, err := database.sql.ExecContext(ctx, database.bind(`INSERT INTO authorization_audit_events
			(id, actor_kind, actor_subject_digest, actor_role, action, outcome, request_id, target, created_at)
			VALUES (?, 'system', ?, 'system', 'test.audit', 'completed', ?, '', ?)`),
			requestID, strings.Repeat("0", 64), requestID, formatTime(at)); err != nil {
			t.Fatalf("insert audit event %s: %v", requestID, err)
		}
	}
	// Each pair is recorded earlier first, and the earlier one's text
	// is a prefix of the later one's. The first pair is there when the
	// migration runs again over its own index.
	insert("whole-second", second)
	insert("whole-second-later", second.Add(400*time.Microsecond))
	if _, err := database.sql.ExecContext(ctx, database.bind(`DELETE FROM schema_migrations WHERE version>=?`),
		migrationAuthorizationAuditOrder); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	if database, err = Open(ctx, config); err != nil {
		t.Fatalf("reopen storage: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	millisecond := second.Add(123 * time.Millisecond)
	insert("millisecond", millisecond)
	insert("millisecond-later", millisecond.Add(400*time.Microsecond))
	listed := func() string {
		t.Helper()
		events, err := database.ListAuthorizationAuditEvents(ctx, 10)
		if err != nil {
			t.Fatalf("list audit events: %v", err)
		}
		ids := make([]string, 0, len(events))
		for _, event := range events {
			ids = append(ids, event.RequestID)
		}
		return strings.Join(ids, ",")
	}
	if got, want := listed(), "millisecond-later,millisecond,whole-second-later,whole-second"; got != want {
		t.Fatalf("audit events listed %s, want newest first %s", got, want)
	}

	// Pruning compares as time too: the whole second is before 0.2 ms
	// past it, though "…:05Z" sorts after "…:05.0002Z" as text.
	deleted, err := database.PruneAuthorizationAuditEvents(ctx, second.Add(200*time.Microsecond))
	if err != nil || deleted != 1 {
		t.Fatalf("prune before 0.2 ms past the second = %d, %v; want 1", deleted, err)
	}
	if got, want := listed(), "millisecond-later,millisecond,whole-second-later"; got != want {
		t.Fatalf("after pruning, audit events listed %s, want %s", got, want)
	}
}

// Events one server records keep the order it recorded them in when the wall
// clock repeats a reading or steps back a little; after a step longer than
// auditClockMaxLead the wall clock wins and a warning says so. The
// clock's readings carry monotonic readings, as time.Now's do.
func TestAuthorizationAuditEventsKeepTheirRecordedOrder(t *testing.T) {
	ctx := context.Background()
	database, err := Open(ctx, Config{DSN: testDSN(t)})
	if err != nil {
		t.Fatalf("open storage: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	warnings := &bytes.Buffer{}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(warnings, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(previous) })

	base := time.Now()
	if !strings.Contains(base.String(), " m=") {
		t.Fatalf("clock reading %s has no monotonic reading", base)
	}
	var reading time.Time
	database.auditClock = func() time.Time { return reading }
	record := func(requestID string, at time.Time) AuthorizationAuditEvent {
		t.Helper()
		reading = at
		event, err := database.RecordAuthorizationAuditEvent(ctx, RecordAuthorizationAuditEventParams{
			ActorKind: "system", ActorSubjectDigest: strings.Repeat("0", 64),
			ActorRole: "system", Action: "test.audit", Outcome: "completed", RequestID: requestID,
		})
		if err != nil {
			t.Fatalf("record audit event: %v", err)
		}
		return event
	}
	first := record("first", base)
	repeated := record("repeated", base)
	back := record("stepped-back-2s", base.Add(-2*time.Second))
	caughtUp := record("caught-up", base.Add(time.Second))
	if !repeated.CreatedAt.Equal(first.CreatedAt.Add(time.Nanosecond)) ||
		!back.CreatedAt.Equal(repeated.CreatedAt.Add(time.Nanosecond)) ||
		!caughtUp.CreatedAt.Equal(base.Add(time.Second).Round(0)) {
		t.Fatalf("recorded at %s, %s, %s, %s; want each repeated or stepped-back reading 1 ns after the last, "+
			"then the wall clock", first.CreatedAt, repeated.CreatedAt, back.CreatedAt, caughtUp.CreatedAt)
	}
	if warnings.Len() != 0 {
		t.Fatalf("a step back within %s warned:\n%s", auditClockMaxLead, warnings)
	}
	// A step longer than the cap is taken as it is: the event is stored at
	// the wall clock, sorts before the ones just recorded, and is warned of.
	stepped := base.Add(-10 * time.Minute)
	far := record("stepped-back-10m", stepped)
	afterFar := record("after-10m", stepped.Add(time.Millisecond))
	if !far.CreatedAt.Equal(stepped.Round(0)) || !afterFar.CreatedAt.Equal(stepped.Add(time.Millisecond).Round(0)) {
		t.Fatalf("after a 10 min step back, recorded at %s and %s; want the wall clock", far.CreatedAt, afterFar.CreatedAt)
	}
	if count := strings.Count(warnings.String(), "the wall clock stepped back"); count != 1 {
		t.Fatalf("%d step-back warnings, want 1:\n%s", count, warnings)
	}
	events, err := database.ListAuthorizationAuditEvents(ctx, 10)
	if err != nil {
		t.Fatalf("list audit events: %v", err)
	}
	listed := make([]string, 0, len(events))
	for _, event := range events {
		listed = append(listed, event.RequestID)
	}
	if got, want := strings.Join(listed, ","),
		"caught-up,stepped-back-2s,repeated,first,after-10m,stepped-back-10m"; got != want {
		t.Fatalf("audit events listed %s, want %s", got, want)
	}
}

// insertAuditEvents inserts count events, one every 10 s from start, as every
// server version inserts them (no column but created_at holds the time).
func insertAuditEvents(t *testing.T, ctx context.Context, database *Database, start time.Time, count int) {
	t.Helper()
	transaction, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = transaction.Rollback() }()
	statement, err := transaction.PrepareContext(ctx, database.bind(`INSERT INTO authorization_audit_events
		(id, actor_kind, actor_subject_digest, actor_role, action, outcome, request_id, target, created_at)
		VALUES (?, 'system', ?, 'system', 'test.audit', 'completed', ?, '', ?)`))
	if err != nil {
		t.Fatal(err)
	}
	defer statement.Close()
	for index := range count {
		at := start.Add(time.Duration(index) * 10 * time.Second)
		if _, err := statement.ExecContext(ctx, fmt.Sprintf("event-%07d", index), strings.Repeat("0", 64),
			fmt.Sprintf("request-%07d", index), formatTime(at)); err != nil {
			t.Fatal(err)
		}
	}
	if err := transaction.Commit(); err != nil {
		t.Fatal(err)
	}
}

// The audit list and the retention prune read the order index: listing a page is not a sort of the whole table, and pruning the
// oldest events is not a scan of it. The plans are those of the
// statements ListAuthorizationAuditEvents and PruneAuthorizationAuditEvents
// run, with their arguments.
func TestAuthorizationAuditListAndPruneUseTheOrderIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := Open(ctx, upgradeTestConfig(t))
	if err != nil {
		t.Fatalf("open storage: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	// Two days of events, one every 10 s, so that the planner has a
	// table worth an index.
	const events = 20_000
	start := time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)
	insertAuditEvents(t, ctx, database, start, events)
	if _, err := database.sql.ExecContext(ctx, `ANALYZE authorization_audit_events`); err != nil {
		t.Fatal(err)
	}

	// The prune's cutoff keeps all but the oldest 100 events.
	cutoff := start.Add(1000 * time.Second)
	for _, check := range []struct {
		name  string
		query string
		arg   any
	}{
		{"list", authorizationAuditListSQL, 50},
		{"prune", authorizationAuditPruneSQL, observedOrderKey(cutoff)},
	} {
		plan := explainAuditPlan(t, ctx, database, check.query, check.arg)
		t.Logf("%s plan:\n%s", check.name, plan)
		if !strings.Contains(plan, "authorization_audit_events_order_idx") ||
			strings.Contains(plan, "Seq Scan") ||
			strings.Contains(plan, "Sort") {
			t.Fatalf("%s does not read the order index:\n%s", check.name, plan)
		}
	}
	if deleted, err := database.PruneAuthorizationAuditEvents(ctx, cutoff); err != nil || deleted != 100 {
		t.Fatalf("prune = %d, %v; want the oldest 100", deleted, err)
	}
	listed, err := database.ListAuthorizationAuditEvents(ctx, 50)
	if err != nil || len(listed) != 50 || listed[0].ID != fmt.Sprintf("event-%07d", events-1) {
		t.Fatalf("listed %d events, %v; want the newest 50", len(listed), err)
	}
}

// The order index is built on exactly the expression the list orders by and
// the prune compares, as PostgreSQL stored it. PostgreSQL uses an
// expression index only for the expression it was built on, so a query that
// drifted from it would scan again.
func TestAuthorizationAuditOrderIndexMatchesTheQueries(t *testing.T) {
	t.Parallel()
	if !strings.Contains(authorizationAuditListSQL, "ORDER BY "+auditCreatedOrderSQL+" DESC, id DESC") ||
		!strings.Contains(authorizationAuditPruneSQL, "WHERE "+auditCreatedOrderSQL+" < ?") ||
		!strings.Contains(authorizationAuditOrderIndexSQL, "("+auditCreatedOrderSQL+", id)") {
		t.Fatal("the audit list, prune and order index do not share auditCreatedOrderSQL")
	}
	ctx := context.Background()
	database, err := Open(ctx, upgradeTestConfig(t))
	if err != nil {
		t.Fatalf("open storage: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	var stored, query string
	// PostgreSQL keeps parsed expressions: compare the index's first
	// column with the query expression parsed the same way, in a
	// view over the table.
	if err := database.sql.QueryRowContext(ctx, `SELECT pg_get_indexdef(c.oid, 1, true)
		FROM pg_class c WHERE c.relname='authorization_audit_events_order_idx'`).Scan(&stored); err != nil {
		t.Fatalf("read the order index: %v", err)
	}
	if _, err := database.sql.ExecContext(ctx, `CREATE TEMP VIEW audit_order_key AS SELECT `+
		auditCreatedOrderSQL+` AS key FROM authorization_audit_events`); err != nil {
		t.Fatal(err)
	}
	if err := database.sql.QueryRowContext(ctx, `SELECT pg_get_viewdef('audit_order_key'::regclass, true)`).
		Scan(&query); err != nil {
		t.Fatal(err)
	}
	var second string
	if err := database.sql.QueryRowContext(ctx, `SELECT pg_get_indexdef(c.oid, 2, true)
		FROM pg_class c WHERE c.relname='authorization_audit_events_order_idx'`).Scan(&second); err != nil {
		t.Fatal(err)
	}
	// The view reads "SELECT <expression> AS key FROM …".
	expression := strings.TrimSpace(query)
	expression = strings.TrimPrefix(expression, "SELECT")
	expression = strings.TrimSpace(expression[:strings.Index(expression, " AS key")])
	if strings.Trim(stored, "()") != strings.Trim(expression, "()") || second != "id" {
		t.Fatalf("order index columns %q, %q; the queries use %q", stored, second, expression)
	}
	t.Logf("order index: %s", stored)
}

// TestAuthorizationAuditOrderIndexBuildEvidence measures how long the
// migration's index build takes on a large audit table, and prints the list
// and prune plans there. Like TestQueryPlanEvidence it is evidence tooling,
// not a regression gate: it runs only when VELVET_PERF_PLANS=1, and
// VELVET_PERF_AUDIT_EVENTS sets the row count (1,000,000 by default).
func TestAuthorizationAuditOrderIndexBuildEvidence(t *testing.T) {
	t.Parallel()
	if os.Getenv("VELVET_PERF_PLANS") != "1" {
		t.Skip("set VELVET_PERF_PLANS=1 to measure the audit order index build")
	}
	events := 1_000_000
	if value := os.Getenv("VELVET_PERF_AUDIT_EVENTS"); value != "" {
		parsed, err := strconv.Atoi(value)
		if err != nil || parsed < 1 {
			t.Fatalf("VELVET_PERF_AUDIT_EVENTS=%q", value)
		}
		events = parsed
	}
	ctx := context.Background()
	database, err := Open(ctx, upgradeTestConfig(t))
	if err != nil {
		t.Fatalf("open storage: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if _, err := database.sql.ExecContext(ctx, `DROP INDEX authorization_audit_events_order_idx`); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	loading := time.Now()
	insertAuditEvents(t, ctx, database, start, events)
	t.Logf("inserted %d events in %s", events, time.Since(loading).Round(time.Millisecond))
	building := time.Now()
	if _, err := database.sql.ExecContext(ctx, authorizationAuditOrderIndexSQL); err != nil {
		t.Fatal(err)
	}
	t.Logf("built the order index over %d events in %s", events,
		time.Since(building).Round(time.Millisecond))
	if _, err := database.sql.ExecContext(ctx, `ANALYZE authorization_audit_events`); err != nil {
		t.Fatal(err)
	}
	cutoff := observedOrderKey(start.Add(time.Duration(events/100) * 10 * time.Second))
	for name, check := range map[string]struct {
		query string
		arg   any
	}{"list": {authorizationAuditListSQL, 50}, "prune": {authorizationAuditPruneSQL, cutoff}} {
		t.Logf("%s plan:\n%s", name, explainAuditPlan(t, ctx, database, check.query, check.arg))
	}
	listing := time.Now()
	if _, err := database.ListAuthorizationAuditEvents(ctx, 50); err != nil {
		t.Fatal(err)
	}
	t.Logf("listed 50 events in %s", time.Since(listing).Round(time.Microsecond))
}

// explainAuditPlan is the plan PostgreSQL chooses for query with args, one
// line of EXPLAIN text each.
func explainAuditPlan(t *testing.T, ctx context.Context, database *Database, query string, args ...any) string {
	t.Helper()
	explain := "EXPLAIN " + query
	rows, err := database.sql.QueryContext(ctx, database.bind(explain), args...)
	if err != nil {
		t.Fatalf("explain: %v", err)
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for rows.Next() {
		values := make([]any, len(columns))
		pointers := make([]any, len(columns))
		for index := range values {
			pointers[index] = &values[index]
		}
		if err := rows.Scan(pointers...); err != nil {
			t.Fatal(err)
		}
		detail := values[0]
		if raw, ok := detail.([]byte); ok {
			detail = string(raw)
		}
		lines = append(lines, fmt.Sprint(detail))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return strings.Join(lines, "\n")
}
