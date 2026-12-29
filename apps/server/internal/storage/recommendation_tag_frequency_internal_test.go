package storage

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"
)

// A common tag's links are spread over the whole table of a large library, so ranking must not read them.
func TestRelatedTagFrequencyReadsNoLinksOfALargeLibrary(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, err := Open(ctx, upgradeTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	// Links without their scenes: 40,000 of a common tag, then five each of many others.
	for _, statement := range []string{
		`SET LOCAL session_replication_role = replica`,
		`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) SELECT lpad(n::text,36,'0'),rpad('common',36,'x'),0 FROM generate_series(1,40000) n`,
		`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) SELECT lpad(n::text,36,'0'),rpad('rare'||n/5||'-',36,'x'),1 FROM generate_series(5,` + strconv.Itoa(exactTagCountLinks) + `) n`,
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	// IDs as long as real ones, so that the table has its real size.
	commonTag, rareTag := "common"+strings.Repeat("x", 30), "rare1-"+strings.Repeat("x", 30)
	tags := []SceneEntitySummary{{ID: commonTag}, {ID: rareTag}}
	read := func() map[string]int {
		t.Helper()
		bounded, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		frequency := map[string]int{}
		if err := db.relatedTagFrequency(bounded, tags, frequency); err != nil {
			t.Fatal(err)
		}
		return frequency
	}
	if frequency := read(); len(frequency) != 0 {
		t.Fatalf("a large table without statistics was counted: %v", frequency)
	}
	if _, err := db.sql.ExecContext(ctx, `ANALYZE scene_entity_relationships`); err != nil {
		t.Fatal(err)
	}
	// A schema with the role's name comes first in the search path; the tables stay where they are.
	var current string
	if _, err := db.sql.ExecContext(ctx, `CREATE SCHEMA AUTHORIZATION CURRENT_USER`); err != nil {
		t.Fatal(err)
	}
	if err := db.sql.QueryRowContext(ctx, `SELECT current_schema()`).Scan(&current); err != nil || current == "public" {
		t.Fatalf("the current schema is %q, %v", current, err)
	}
	// Any read of the links would wait for this lock.
	lock, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Rollback() }()
	if _, err := lock.ExecContext(ctx, `LOCK TABLE scene_entity_relationships IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	frequency := read()
	if common, rare := frequency[commonTag], frequency[rareTag]; common < 35000 || common > 45000 || rare < 1 || rare > 1000 {
		t.Fatalf("estimated tag frequency = %v", frequency)
	}
}
