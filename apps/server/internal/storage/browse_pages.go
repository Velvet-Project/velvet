package storage

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

type browseReader interface {
	queryer
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// Store only membership and ordering keys. Every response still hydrates
// metadata, permissions, covers and playback state from the normal tables.
// Change records are append-only for writers: a refresh never locks a scan's
// keys. A repeatable-read drain sees exactly the mutations it acknowledges.
// The durability migration logs all three tables together for crash recovery.
func browsePageMigration() []string {
	statements := []string{
		`CREATE UNLOGGED TABLE IF NOT EXISTS browse_page_members (kind text NOT NULL, id varchar(36) NOT NULL, library_id varchar(36) NOT NULL, created_at varchar(35) NOT NULL, PRIMARY KEY(kind,id))`,
		`CREATE INDEX IF NOT EXISTS browse_page_order_idx ON browse_page_members(kind,library_id,created_at,id)`,
		`CREATE UNLOGGED TABLE IF NOT EXISTS browse_page_ready (kind text PRIMARY KEY)`,
		`CREATE UNLOGGED TABLE IF NOT EXISTS browse_page_changes (kind text NOT NULL, dependency text NOT NULL, key_id varchar(36) NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS browse_page_change_idx ON browse_page_changes(kind)`,
	}
	// No triggers on provider event, job or asset writes. Skip timestamp-only
	// file observations and metadata-only edits even on a full scan.
	for _, spec := range []struct{ table, key, columns, kind, dep string }{
		{"catalog_images", "id", "id,library_id,blob_id,created_at", "image", "id"},
		{"gallery_items", "image_id", "image_id,gallery_id", "image", "id"},
		{"catalog_galleries", "id", "library_id,provider_content_role", "image", "gallery"},
		{"archive_image_locations", "member_blob_id", "member_blob_id,library_id,source_id", "image", "blob"},
		{"file_locations", "blob_id", "blob_id,library_id,source_id", "image", "blob"},
		{"file_locations", "blob_id", "blob_id,library_id,source_id,available,relative_path", "scene", "blob"},
		{"scenes", "id", "id,library_id,created_at,content_type_override", "scene", "id"},
		{"editions", "scene_id", "scene_id", "scene", "id"},
		{"presentations", "edition_id", "edition_id", "scene", "edition"},
		{"renditions", "presentation_id", "presentation_id,blob_id", "scene", "presentation"},
		{"scene_identity_merges", "source_scene_id", "source_scene_id", "scene", "id"},
		{"library_sources", "id", "system_managed", "image", "reset"},
		{"library_sources", "id", "system_managed,enabled,content_type,organization_json", "scene", "reset"},
	} {
		name := "browse_page_" + spec.kind + "_" + spec.table
		cols := strings.Split(spec.columns, ",")
		diff := make([]string, 0, len(cols))
		for _, c := range cols {
			diff = append(diff, "OLD."+c+" IS DISTINCT FROM NEW."+c)
		}
		record := func(row string) string {
			return fmt.Sprintf("INSERT INTO browse_page_changes VALUES ('%s','%s',%s.%s);", spec.kind, spec.dep, row, spec.key)
		}
		statements = append(statements, fmt.Sprintf(`CREATE OR REPLACE FUNCTION %[1]s() RETURNS trigger AS $$
 BEGIN
 IF TG_OP='TRUNCATE' THEN INSERT INTO browse_page_changes VALUES ('%[2]s','reset','');
 ELSIF TG_OP='INSERT' THEN IF NEW.%[3]s IS NOT NULL THEN %[4]s END IF;
 ELSIF TG_OP='DELETE' THEN IF OLD.%[3]s IS NOT NULL THEN %[5]s END IF;
 ELSIF %[6]s THEN
 IF NEW.%[3]s IS NOT NULL THEN %[4]s END IF;
 IF OLD.%[3]s IS NOT NULL AND OLD.%[3]s IS DISTINCT FROM NEW.%[3]s THEN %[5]s END IF;
 END IF;
 RETURN NULL; END; $$ LANGUAGE plpgsql`, name, spec.kind, spec.key, record("NEW"), record("OLD"), strings.Join(diff, " OR ")),
			fmt.Sprintf("CREATE OR REPLACE TRIGGER %s_update AFTER UPDATE ON %s FOR EACH ROW EXECUTE FUNCTION %s()", name, spec.table, name),
			fmt.Sprintf("CREATE OR REPLACE TRIGGER %s_truncate AFTER TRUNCATE ON %s FOR EACH STATEMENT EXECUTE FUNCTION %s()", name, spec.table, name))
		// New sources have no copies yet. Removing a source or gallery
		// invalidates its copies via the dependent tables' delete triggers.
		if spec.table != "library_sources" && spec.table != "catalog_galleries" {
			statements = append(statements, fmt.Sprintf("CREATE OR REPLACE TRIGGER %s_write AFTER INSERT OR DELETE ON %s FOR EACH ROW EXECUTE FUNCTION %s()", name, spec.table, name))
		}
	}
	return append(statements, "DELETE FROM browse_page_ready")
}

const changedImages = `SELECT key_id FROM changes WHERE dependency='id'
 UNION SELECT ci.id FROM changes c JOIN catalog_images ci ON ci.blob_id=c.key_id WHERE c.dependency='blob'
 UNION SELECT gi.image_id FROM changes c JOIN gallery_items gi ON gi.gallery_id=c.key_id WHERE c.dependency='gallery'`
const changedScenes = `SELECT key_id FROM changes WHERE dependency='id'
 UNION SELECT e.scene_id FROM changes c JOIN editions e ON e.id=c.key_id WHERE c.dependency='edition'
 UNION SELECT e.scene_id FROM changes c JOIN presentations p ON p.id=c.key_id JOIN editions e ON e.id=p.edition_id WHERE c.dependency='presentation'
 UNION SELECT e.scene_id FROM changes c JOIN renditions r ON r.blob_id=c.key_id JOIN presentations p ON p.id=r.presentation_id JOIN editions e ON e.id=p.edition_id WHERE c.dependency='blob'`

// A competing refresh can take seconds on a cold library. Release the
// connection before waiting, then take a fresh snapshot to see the commit.
// Bound retries so constant contention can still use the base query.
func (db *Database) browseSnapshot(ctx context.Context, kind string) (*sql.Tx, error) {
	return awaitBrowseSnapshot(ctx, func() (*sql.Tx, error) { return db.tryBrowseSnapshot(ctx, kind) })
}

const browseRetryLimit = 250 * time.Millisecond

func awaitBrowseSnapshot(ctx context.Context, try func() (*sql.Tx, error)) (*sql.Tx, error) {
	deadline := time.Now().Add(15 * time.Second)
	for delay := 10 * time.Millisecond; ; delay = min(2*delay, browseRetryLimit) {
		tx, err := try()
		if tx != nil || err != nil || time.Now().After(deadline) {
			return tx, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(delay):
		}
	}
}

// sceneLengthMigration also records a length change. Creating the trigger
// again waits for open rendition writes, which the earlier function did not
// record, so the backfill sees them. It runs after the column's transaction:
// a long read of the browse rows must not hold up rendition writes too.
func sceneLengthMigration() []string {
	return []string{
		`CREATE OR REPLACE FUNCTION browse_page_scene_renditions() RETURNS trigger AS $$
 BEGIN
 IF TG_OP='TRUNCATE' THEN INSERT INTO browse_page_changes VALUES ('scene','reset','');
 ELSIF TG_OP='INSERT' THEN INSERT INTO browse_page_changes VALUES ('scene','presentation',NEW.presentation_id);
 ELSIF TG_OP='DELETE' THEN INSERT INTO browse_page_changes VALUES ('scene','presentation',OLD.presentation_id);
 ELSIF (OLD.presentation_id,OLD.blob_id,OLD.duration_ms) IS DISTINCT FROM (NEW.presentation_id,NEW.blob_id,NEW.duration_ms) THEN
 INSERT INTO browse_page_changes VALUES ('scene','presentation',NEW.presentation_id);
 IF OLD.presentation_id IS DISTINCT FROM NEW.presentation_id THEN INSERT INTO browse_page_changes VALUES ('scene','presentation',OLD.presentation_id); END IF;
 END IF;
 RETURN NULL; END; $$ LANGUAGE plpgsql`,
		`CREATE OR REPLACE TRIGGER browse_page_scene_renditions_update AFTER UPDATE ON renditions
 FOR EACH ROW EXECUTE FUNCTION browse_page_scene_renditions()`,
	}
}

// A browse row holds its scene's longest file. NULL is a length not stored
// yet; a scene without files has 0.
const sceneLengthMissingSQL = `kind IN ('scene','film') AND duration_ms IS NULL`

// sceneLengthSQL is the longest file of the scene sceneID names.
func sceneLengthSQL(sceneID string) string {
	return `(SELECT COALESCE(MAX(r.duration_ms),0) FROM editions e JOIN presentations p ON p.edition_id=e.id
			JOIN renditions r ON r.presentation_id=p.id WHERE e.scene_id=` + sceneID + `)`
}

const (
	sceneLengthBackfillBatch = 5000
	// Longer than a waiting reader's retry, so each gets a turn between batches.
	sceneLengthBackfillPause = browseRetryLimit + 50*time.Millisecond
	// Consecutive refreshes to wait out before leaving the rest to the next pass.
	sceneLengthBackfillRetries = 20
)

// fillSceneLengths runs batches until none is missing.
func fillSceneLengths(ctx context.Context, batch func() (filled int64, busy bool, err error)) error {
	for retries := 0; retries < sceneLengthBackfillRetries; {
		filled, busy, err := batch()
		if err != nil || !busy && filled < sceneLengthBackfillBatch {
			return err
		}
		if retries++; !busy {
			retries = 0
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(sceneLengthBackfillPause):
		}
	}
	return nil
}

// backfillSceneLengths stores up to limit missing lengths and returns how many.
// It shares the refresh lock, and reports busy when a refresh holds it.
func (db *Database) backfillSceneLengths(ctx context.Context, limit int) (int64, bool, error) {
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback()
	var acquired bool
	if err := tx.QueryRowContext(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended('browse_page_scene',0))`).Scan(&acquired); err != nil || !acquired {
		return 0, err == nil, err
	}
	result, err := tx.ExecContext(ctx, `UPDATE browse_page_members m SET duration_ms=`+sceneLengthSQL("m.id")+`
 WHERE (m.kind,m.id) IN (SELECT kind,id FROM browse_page_members WHERE `+sceneLengthMissingSQL+` LIMIT $1)`, limit)
	if err != nil {
		return 0, false, fmt.Errorf("store scene lengths: %w", err)
	}
	filled, err := result.RowsAffected()
	if err != nil {
		return 0, false, err
	}
	return filled, false, tx.Commit()
}

// MaintainBrowsePages starts a missing index after an upgrade or restore,
// and drains pending work even when no one is browsing. Skip a busy kind
// rather than competing with the foreground reader that is refreshing it.
func (db *Database) MaintainBrowsePages(ctx context.Context) error {
	for _, kind := range []string{"scene", "image"} {
		tx, err := db.tryBrowseSnapshot(ctx, kind)
		if err != nil {
			return err
		}
		if tx != nil {
			if err := tx.Commit(); err != nil {
				return err
			}
		}
	}
	return fillSceneLengths(ctx, func() (int64, bool, error) { return db.backfillSceneLengths(ctx, sceneLengthBackfillBatch) })
}

func (db *Database) tryBrowseSnapshot(ctx context.Context, kind string) (*sql.Tx, error) {
	tx, err := db.sql.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	keep := false
	defer func() {
		if !keep {
			_ = tx.Rollback()
		}
	}()
	var ready, dirty bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM browse_page_ready WHERE kind=$1),EXISTS(SELECT 1 FROM browse_page_changes WHERE kind=$1)`, kind).Scan(&ready, &dirty)
	if err != nil {
		return nil, err
	}
	if !ready || dirty {
		var acquired bool
		if err = tx.QueryRowContext(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended('browse_page_'||$1,0))`, kind).Scan(&acquired); err != nil || !acquired {
			return nil, err
		}
		if err = db.refreshBrowseKeys(ctx, tx, kind, ready); err != nil {
			// A previous refresh can commit between the first snapshot and
			// lock acquisition. Retry on a snapshot conflict.
			if contentCategoryRetryable(err) || isUniqueConstraintError(err) {
				return nil, nil
			}
			return nil, fmt.Errorf("refresh %s membership: %w", kind, err)
		}
	}
	keep = true
	return tx, nil
}

func (db *Database) refreshBrowseKeys(ctx context.Context, tx *sql.Tx, kind string, ready bool) error {
	var ids []string
	if ready {
		// Timestamp edits do not affect visibility. Drain them in one pass so a
		// bulk metadata update cannot trigger a full membership rebuild. A title
		// change already queues a complete refresh of the affected image.
		if kind == "image" {
			if _, err := tx.ExecContext(ctx, `WITH changed AS (
      DELETE FROM browse_page_changes WHERE kind='image' AND dependency='timestamp' RETURNING key_id
    ) UPDATE browse_page_members m SET image_updated_at=ci.updated_at
      FROM (SELECT key_id FROM changed EXCEPT
            SELECT key_id FROM browse_page_changes WHERE kind='image' AND dependency='id') ids JOIN catalog_images ci ON ci.id=ids.key_id
      WHERE m.kind='image' AND m.id=ci.id AND m.image_updated_at IS DISTINCT FROM ci.updated_at`); err != nil {
				return err
			}
		}
		var reset bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM browse_page_changes WHERE kind=$1 AND dependency='reset') OR EXISTS(SELECT 1 FROM browse_page_changes WHERE kind=$1 OFFSET 4096)`, kind).Scan(&reset); err != nil {
			return err
		}
		if !reset {
			changes := changedImages
			if kind == "scene" {
				changes = changedScenes
			}
			rows, err := tx.QueryContext(ctx, `WITH changes AS MATERIALIZED (SELECT dependency,key_id FROM browse_page_changes WHERE kind=$1) SELECT * FROM (`+changes+`) affected LIMIT 4097`, kind)
			if err != nil {
				return err
			}
			ids = make([]string, 0)
			for rows.Next() {
				var id string
				if err = rows.Scan(&id); err != nil {
					rows.Close()
					return err
				}
				ids = append(ids, id)
			}
			if err = rows.Err(); err != nil {
				return err
			}
			if len(ids) > 4096 {
				ids = nil
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM browse_page_changes WHERE kind=$1`, kind); err != nil {
		return err
	}
	if ids != nil && len(ids) == 0 {
		return nil
	}
	kinds := []string{kind}
	if kind == "scene" {
		kinds = append(kinds, "film")
	}
	deletion := "DELETE FROM browse_page_members WHERE kind=ANY($1::text[])"
	args := []any{kinds}
	if ids != nil {
		deletion += " AND id=ANY($2::varchar[])"
		args = append(args, ids)
	}
	if _, err := tx.ExecContext(ctx, deletion, args...); err != nil {
		return err
	}
	var err error
	if kind == "image" {
		filter := "TRUE"
		var args []any
		if ids != nil {
			filter = "ci.id=ANY($1::varchar[])"
			args = append(args, ids)
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO browse_page_members(kind,id,library_id,created_at,image_name,image_updated_at)
 SELECT 'image',ci.id,ci.library_id,ci.created_at,lower(ci.title),ci.updated_at FROM catalog_images ci WHERE `+filter+` AND `+imageVisibilitySQL, args...)
	} else {
		// Resolve each eligible title once. An edit can move it between
		// kinds or remove it from both (conflict or unclassified).
		from := " FROM scenes scene "
		class := sceneContentTypeSQL
		filter := "TRUE"
		length := sceneLengthSQL("classified.id")
		lengths := ""
		var params []any
		if ids != nil {
			filter = "scene.id=ANY($1::varchar[])"
			params = append(params, ids)
		} else {
			if _, err = tx.ExecContext(ctx, serialClassificationSQL); err != nil {
				return err
			}
			from += copyClassificationSQL("scene", "JOIN scenes owner ON owner.id=ce.scene_id", "owner.library_id")
			class = "COALESCE(scene.content_type_override,copies.kind)"
			// A full pass reads every rendition once.
			length = "COALESCE(lengths.duration_ms,0)"
			lengths = ` LEFT JOIN (SELECT e.scene_id,MAX(r.duration_ms) duration_ms FROM editions e JOIN presentations p ON p.edition_id=e.id
                JOIN renditions r ON r.presentation_id=p.id GROUP BY e.scene_id) lengths ON lengths.scene_id=classified.id`
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO browse_page_members(kind,id,library_id,created_at,duration_ms)
            SELECT kind,id,library_id,created_at,`+length+` FROM (
            SELECT `+class+` AS kind,scene.id,scene.library_id,scene.created_at`+from+`
            WHERE `+filter+` AND NOT EXISTS (SELECT 1 FROM scene_identity_merges m WHERE m.source_scene_id=scene.id)
            OFFSET 0) classified`+lengths+` WHERE kind IN ('scene','film')`, params...)
	}
	if err != nil {
		return err
	}
	if !ready {
		_, err = tx.ExecContext(ctx, `INSERT INTO browse_page_ready(kind) VALUES ($1)`, kind)
	}
	return err
}

// CatalogVisibility reports which navigation links the library can show.
type CatalogVisibility struct {
	Scanning bool `json:"scanning,omitempty"`
	Scenes   bool `json:"scenes"`
	Films    bool `json:"films"`
	Pending  bool `json:"pending,omitempty"`
}

// CatalogVisibility checks both kinds in one browse snapshot. Never hide a
// destination or wait behind a concurrent rebuild for a navigation hint.
func (db *Database) CatalogVisibility(ctx context.Context, libraryID string) (CatalogVisibility, error) {
	tx, err := db.tryBrowseSnapshot(ctx, "scene")
	if err != nil {
		return CatalogVisibility{}, err
	}
	if tx == nil {
		return CatalogVisibility{Scenes: true, Films: true, Pending: true}, nil
	}
	defer tx.Rollback()
	var result CatalogVisibility
	err = tx.QueryRowContext(ctx, `SELECT
 EXISTS(SELECT 1 FROM browse_page_members WHERE kind='scene' AND library_id=$1),
 EXISTS(SELECT 1 FROM browse_page_members WHERE kind='film' AND library_id=$1)`, libraryID).Scan(&result.Scenes, &result.Films)
	if err != nil {
		return CatalogVisibility{}, err
	}
	return result, tx.Commit()
}
