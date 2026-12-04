package storage

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/csv"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/stdlib"
)

// libraryExtractTables are the tables a read-only library extract holds, in load order: the
// performers, studios and scenes the identity check and the split read, with their claims, links
// and earlier decisions (VELVET_PERFORMER_BACKFILL_EXTRACT names its directory of <table>.csv files,
// each a COPY ... TO STDOUT WITH (FORMAT csv, HEADER true) of the library's rows).
var libraryExtractTables = []string{"libraries", "metadata_providers", "catalog_entities", "catalog_entity_aliases",
	"relational_metadata_claims", "metadata_claim_match_keys", "scenes", "scene_entity_relationships",
	"scene_provider_metadata_claims", "metadata_provider_relationship_ownership", "catalog_manual_relationship_authority",
	"catalog_entity_merge_events", "metadata_provider_match_candidates", "metadata_overrides"}

// TestPerformerIdentityBackfillOverALibraryExtract runs the corrected backfill over a read-only
// library extract: the extract loads into a database at its
// schema, the branch's migrations upgrade it as they would a server, then the dry
// run and the apply run on that copy, and their counts must agree. Evidence, not a contract: it
// runs only with VELVET_PERFORMER_BACKFILL_EXTRACT set.
func TestPerformerIdentityBackfillOverALibraryExtract(t *testing.T) {
	t.Parallel()
	dir := os.Getenv("VELVET_PERFORMER_BACKFILL_EXTRACT")
	if dir == "" {
		t.Skip("set VELVET_PERFORMER_BACKFILL_EXTRACT to run the backfill over a library extract")
	}
	ctx := context.Background()
	// With VELVET_PERFORMER_BACKFILL_TARGET_DSN the extract loads into that database, at its schema, and
	// stops there: the maintenance tool then runs against it as against a server.
	target := os.Getenv("VELVET_PERFORMER_BACKFILL_TARGET_DSN")
	dsn := target
	if dsn == "" {
		dsn = emptyTestDSN(t)
	}
	// Production runs main's migrations: the extract loads at the newest one that is not this
	// line's, and this line's upgrade it.
	ours, shipped := map[int64]bool{}, int64(0)
	for _, version := range performerIdentityMigrations {
		ours[version] = true
	}
	for _, item := range migrations {
		if !ours[item.version] {
			shipped = max(shipped, item.version)
		}
	}
	applyMigrationsThrough(t, ctx, dsn, shipped)
	t.Logf("loading at schema %d", shipped)
	loadProductionExtract(t, ctx, dsn, dir)
	if target != "" {
		t.Logf("loaded the extract at schema %d; run velvet-performer-identity against it", shipped)
		return
	}
	started := time.Now()
	database, err := Open(ctx, Config{DSN: dsn})
	if err != nil {
		t.Fatalf("upgrade the extract: %v", err)
	}
	defer database.Close()
	t.Logf("upgraded to %d in %s", currentSchemaVersion, time.Since(started).Round(time.Second))
	var retired int
	if err := database.sql.QueryRowContext(ctx, `SELECT COUNT(*) FROM catalog_entity_aliases WHERE retired_into <> ''`).Scan(&retired); err != nil {
		t.Fatal(err)
	}
	t.Logf("provider IDs marked retired by the migration: %d", retired)
	rows, err := database.sql.QueryContext(ctx, `SELECT library_id, COUNT(*) FROM catalog_entities WHERE kind = 'performer'
		GROUP BY library_id ORDER BY 2 DESC`)
	if err != nil {
		t.Fatal(err)
	}
	libraries := map[string]int{}
	for rows.Next() {
		var id string
		var count int
		if err := rows.Scan(&id, &count); err != nil {
			t.Fatal(err)
		}
		libraries[id] = count
	}
	_ = rows.Close()
	for library, performers := range libraries {
		run := func(apply bool) (PerformerIdentityBackfillProgress, []string) {
			key := fmt.Sprintf("production-%s-%v", library, apply)
			job := identityBackfillJob(t, ctx, database, library, key)
			started := time.Now()
			progress := runIdentityBackfill(t, ctx, database, job, library, apply, 100)
			t.Logf("library %s (%d performers) %s in %s: %s", library, performers, map[bool]string{false: "dry run", true: "apply"}[apply],
				time.Since(started).Round(time.Second), backfillCounts(progress))
			actions := []string{}
			for after := int64(0); ; {
				page, err := database.PerformerIdentityBackfillActions(ctx, job, after, 1000)
				if err != nil {
					t.Fatal(err)
				}
				for _, action := range page {
					actions = append(actions, action.Action)
					after = action.Seq
				}
				if len(page) < 1000 {
					break
				}
			}
			return progress, actions
		}
		dry, dryActions := run(false)
		applied, appliedActions := run(true)
		if backfillCounts(dry) != backfillCounts(applied) {
			t.Errorf("library %s: the dry run and the apply disagree", library)
		}
		kinds := map[string]int{}
		for _, action := range appliedActions {
			kind, _, _ := strings.Cut(action, " ")
			kinds[kind]++
		}
		differ := 0
		for index := 0; index < max(len(dryActions), len(appliedActions)); index++ {
			var dryAction, appliedAction string
			if index < len(dryActions) {
				dryAction = dryActions[index]
			}
			if index < len(appliedActions) {
				appliedAction = appliedActions[index]
			}
			if dryAction != appliedAction {
				if differ < 10 {
					t.Logf("action %d differs: dry run %q, apply %q", index+1, dryAction, appliedAction)
				}
				differ++
			}
		}
		t.Logf("library %s actions: dry run %d, apply %d (%v), differing %d", library, len(dryActions), len(appliedActions), kinds, differ)
		if differ > 0 {
			t.Errorf("library %s: %d actions differ", library, differ)
		}
		count, err := database.CountPerformerIdentityProposals(ctx, library)
		if err != nil {
			t.Fatal(err)
		}
		byReason := []string{}
		for _, reason := range []string{PerformerProposalReasonStashDB, PerformerProposalReasonContradicted, PerformerProposalReasonNameOnly,
			PerformerProposalReasonCorroborated, PerformerProposalReasonSplit, PerformerProposalReasonTie} {
			page, err := database.ListPerformerIdentityProposals(ctx, PerformerProposalParams{LibraryID: library, Reason: reason, Limit: 1})
			if err != nil {
				t.Fatal(err)
			}
			byReason = append(byReason, fmt.Sprintf("%s %d", reason, page.Total))
		}
		t.Logf("library %s possible same performers after the apply: %d (%s)", library, count, strings.Join(byReason, ", "))
	}
	for _, name := range strings.Split(os.Getenv("VELVET_PERFORMER_BACKFILL_SHOW"), ",") {
		if name = strings.TrimSpace(name); name != "" {
			logProductionPerformer(t, ctx, database, name)
		}
	}
}

// logProductionPerformer logs the performers of one name after the apply, with their IDs.
func logProductionPerformer(t *testing.T, ctx context.Context, database *Database, name string) {
	t.Helper()
	rows, err := database.sql.QueryContext(ctx, `SELECT entity.id, entity.name, alias.namespace, LEFT(alias.external_id, 8), alias.retired_into
		FROM catalog_entities entity JOIN catalog_entity_aliases alias ON alias.entity_id = entity.id
		WHERE entity.kind = 'performer' AND entity.match_key = $1 ORDER BY entity.id, alias.namespace, alias.external_id`,
		strings.ToLower(name))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	held := map[string][]string{}
	order := []string{}
	for rows.Next() {
		var id, entityName, namespace, externalID, retiredInto string
		if err := rows.Scan(&id, &entityName, &namespace, &externalID, &retiredInto); err != nil {
			t.Fatal(err)
		}
		if held[id] == nil {
			order = append(order, id)
		}
		label := namespace + ":" + externalID
		if retiredInto != "" {
			label += " (retired into " + retiredInto[:min(8, len(retiredInto))] + ")"
		}
		held[id] = append(held[id], label)
	}
	t.Logf("%q after the apply: %d performers", name, len(order))
	for _, id := range order {
		t.Logf("  %s: %s", id, strings.Join(held[id], ", "))
	}
}

// loadProductionExtract copies the extract's tables into the database, replacing what the
// migrations seeded, with triggers and foreign keys off (the extract holds a subset of rows).
func loadProductionExtract(t *testing.T, ctx context.Context, dsn, dir string) {
	t.Helper()
	raw, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	conn, err := raw.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `SET session_replication_role = replica`); err != nil {
		t.Fatal(err)
	}
	for _, table := range libraryExtractTables {
		file, err := os.Open(filepath.Join(dir, table+".csv"))
		if err != nil {
			t.Fatal(err)
		}
		reader := bufio.NewReaderSize(file, 1<<20)
		header, err := csv.NewReader(strings.NewReader(firstLine(t, reader))).Read()
		if err != nil {
			t.Fatalf("%s header: %v", table, err)
		}
		if _, err := conn.ExecContext(ctx, `DELETE FROM `+table); err != nil {
			t.Fatalf("clear %s: %v", table, err)
		}
		started := time.Now()
		err = conn.Raw(func(driverConn any) error {
			copied, err := driverConn.(*stdlib.Conn).Conn().PgConn().CopyFrom(ctx, reader,
				`COPY `+table+` (`+strings.Join(header, ",")+`) FROM STDIN WITH (FORMAT csv)`)
			if err == nil {
				t.Logf("loaded %s: %d rows in %s", table, copied.RowsAffected(), time.Since(started).Round(time.Second))
			}
			return err
		})
		_ = file.Close()
		if err != nil {
			t.Fatalf("load %s: %v", table, err)
		}
	}
	if _, err := conn.ExecContext(ctx, `SET session_replication_role = origin`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `ANALYZE`); err != nil {
		t.Fatal(err)
	}
}

// firstLine reads the CSV header line.
func firstLine(t *testing.T, reader *bufio.Reader) string {
	t.Helper()
	line, err := reader.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	return line
}
