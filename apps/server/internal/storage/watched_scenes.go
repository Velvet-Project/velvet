package storage

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// watchedScenes are the marks an account's plugin gave for one read. Nothing keeps them after it.
type watchedScenes []string

// condition leaves the marked scenes out of a list whose scenes are aliased scene; empty without marks.
// The marks travel as one value. The subquery is hashed whatever plan the statement gets, as long as
// they fit the working memory that settings asks for. Without FROM they never reach a temporary file.
func (marks watchedScenes) condition(scene string) (string, []any) {
	if len(marks) == 0 {
		return "", nil
	}
	return ` AND ` + scene + `.id NOT IN (SELECT unnest(?::varchar[]))`, []any{[]string(marks)}
}

// watchedSettingsSQL holds until the end of the transaction. Without a hash every scene is compared
// with every mark: minutes on a large library.
const watchedSettingsSQL = `SET LOCAL plan_cache_mode = force_custom_plan;
	SELECT set_config('work_mem','16MB',TRUE) WHERE pg_size_bytes(current_setting('work_mem'))<16*1024*1024`

// settings prepares tx for statements that carry the condition, and does nothing without marks.
func (marks watchedScenes) settings(ctx context.Context, tx *sql.Tx) error {
	if len(marks) == 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, watchedSettingsSQL); err != nil {
		return fmt.Errorf("configure a list without watched scenes: %w", err)
	}
	return nil
}

// mergedMarksSQL needs the settings too: the array is hashed only in a plan made for it.
const mergedMarksSQL = `SELECT canonical_scene_id FROM scene_identity_merges WHERE source_scene_id=ANY($1::varchar[])`

// canonicalWatched adds the scene that remained for every mark made before a merge. Merges are stored
// flat, so one read finds them all.
func (database *Database) canonicalWatched(ctx context.Context, ids []string) (watchedScenes, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	tx, err := database.sql.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("find merged watched scenes: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	marks := watchedScenes(ids)
	if err := marks.settings(ctx, tx); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, mergedMarksSQL, ids)
	if err != nil {
		return nil, fmt.Errorf("find merged watched scenes: %w", err)
	}
	defer rows.Close()
	// The given IDs may be shared with another request, so the first addition copies them.
	marks = slices.Clip(marks)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		marks = append(marks, id)
	}
	return marks, rows.Err()
}

// SceneIDsOf lists every ID a scene has had, itself included; for an unknown scene only the one given.
func (database *Database) SceneIDsOf(ctx context.Context, id string) ([]string, error) {
	rows, err := database.sql.QueryContext(ctx, `WITH owner AS (
			SELECT COALESCE((SELECT canonical_scene_id FROM scene_identity_merges WHERE source_scene_id=$1),$1) AS id)
		SELECT id FROM owner UNION SELECT source_scene_id FROM scene_identity_merges JOIN owner ON canonical_scene_id=owner.id
		ORDER BY id`, id)
	if err != nil {
		return nil, fmt.Errorf("find merged scene IDs: %w", err)
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var found string
		if err := rows.Scan(&found); err != nil {
			return nil, err
		}
		ids = append(ids, found)
	}
	return ids, rows.Err()
}

// SceneLength is how long a scene is: its longest file, as lists sort it. 0 is unknown. The ID may be one from before
// a merge.
func (database *Database) SceneLength(ctx context.Context, id string) (time.Duration, error) {
	var milliseconds int64
	err := database.sql.QueryRowContext(ctx, `WITH owner AS (
			SELECT COALESCE((SELECT canonical_scene_id FROM scene_identity_merges WHERE source_scene_id=$1),$1) AS id)
		SELECT `+sceneLengthSQL("owner.id")+` FROM owner`, id).Scan(&milliseconds)
	if err != nil {
		return 0, fmt.Errorf("read scene length: %w", err)
	}
	return time.Duration(max(0, milliseconds)) * time.Millisecond, nil
}

// KeepsValuesOutOfStatements reports whether this connection sends values beside a statement. The simple
// protocol, which some connection poolers need, writes them into its text, where activity views and
// logs show them. Personal values are not sent that way.
func (database *Database) KeepsValuesOutOfStatements() bool { return database.separateValues }

func separatesValues(config *pgx.ConnConfig) bool {
	return config.DefaultQueryExecMode != pgx.QueryExecModeSimpleProtocol
}
