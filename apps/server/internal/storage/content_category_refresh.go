package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/Velvet-Project/velvet-server/internal/contentcategory"
)

// The rule v2 refresh: it drains the three queues the triggers fill, genders, then
// scenes, then memberships, a batch per transaction, and the batch's rows leave their queue only
// when it commits.
//
// Round 2:
//   - The scene refresh is the only writer of a scene's stored values, video formats included. It
//     locks the scene rows before it reads their presentations, links and tags; a writer that
//     changes them meanwhile either holds the queued row (the claim skips it) or waits on the
//     claimed one, and queues the scene again once the refresh commits. Before it commits, the
//     refresh reads the formats once more and requeues any scene whose presentations moved.
//   - A batch that fails is retried one row at a time. A row that still fails with an error of its
//     own (a value PostgreSQL refuses) is parked with the error and logged, so one row never holds
//     up the queue; a write to the row queues it again, and each reconciliation retries the parked.
//   - A reconciliation walks every scene in bounded steps, compares its stored categories and
//     formats with a fresh computation and requeues the scenes that differ. It runs when the
//     queues first drain, then every contentCategoryReconcileInterval, one step per idle pass, and
//     records its cost.
//   - A batch that changes scenes' categories advances the library's content category revision,
//     which the featured categories read to know they are due, and the drain that follows reports
//     the library so the server queues one featured recalculation at once.

// ContentCategoryRefresh is what one refresh pass did.
type ContentCategoryRefresh struct {
	Genders, Scenes, Performers int
	// Studios is the studios whose memberships this pass counted.
	Studios int
	// Parked is the rows this pass set aside because they could not be refreshed.
	Parked int
	// Reconciled is the scenes the reconciliation compared in this pass.
	Reconciled int
	// Pending is true while any queue still holds work.
	Pending bool
	// Drained lists, on the pass that finds the queues empty, the libraries whose scenes'
	// categories changed since they were last empty: their featured categories are due now.
	Drained []string
}

// contentCategoryBatch bounds one refresh transaction.
const contentCategoryBatch = 1000

// contentCategoryAnalyzeChurn is how many stored rows a drain writes before the refresh analyzes
// the tables the reads filter on, once the queues are empty: the migration's backfill writes every
// scene and fills the membership table at once, faster than autovacuum's next look, and until
// then the performer directory plans a sequential scan. A variable for tests.
var contentCategoryAnalyzeChurn int64 = 20_000

// The reconciliation's step and schedule.
const (
	contentCategoryReconcileChunk    = 2000
	contentCategoryReconcileInterval = 6 * time.Hour
)

// Test seams: contentCategoryBeforeSceneWrite runs between a scene batch's reads and its write;
// contentCategoryRowCheck, when set, fails a queued row (queue, id) as an unsupported value would.
var (
	contentCategoryBeforeSceneWrite func()
	contentCategoryRowCheck         func(queue, id string) error
)

// errContentCategoryRow marks an error of one queued row's own (not of the database or the
// connection): the row is parked when it fails alone.
var errContentCategoryRow = errors.New("content category row cannot be refreshed")

// contentCategoryQueue is one queue: its name (as parking records it), table and key column.
type contentCategoryQueue struct{ name, table, column string }

var (
	contentGenderQueue    = contentCategoryQueue{"genders", "content_category_dirty_genders", "entity_id"}
	contentSceneQueue     = contentCategoryQueue{"scenes", "content_category_dirty_scenes", "scene_id"}
	contentPerformerQueue = contentCategoryQueue{"performers", "content_category_dirty_performers", "performer_id"}
	contentStudioQueue    = contentCategoryQueue{"studios", "content_category_dirty_studios", "studio_id"}
	contentCategoryQueues = []contentCategoryQueue{contentGenderQueue, contentSceneQueue, contentPerformerQueue,
		contentStudioQueue}
	contentGenderStoredSize = 64
)

// enqueueSQL queues the ids a query selects (one column) on queue, in key order and locking a
// row that is already queued, as the triggers do.
func (queue contentCategoryQueue) enqueueSQL(selectSQL string) string {
	return `INSERT INTO ` + queue.table + ` (` + queue.column + `) SELECT DISTINCT queued.id FROM (` + selectSQL +
		`) queued(id) ORDER BY 1 ON CONFLICT (` + queue.column + `) DO UPDATE SET ` + queue.column + ` = EXCLUDED.` +
		queue.column
}

// contentCategoryBatchFunc refreshes the claimed ids in tx. afterCommit, when not nil, runs once
// tx has committed.
type contentCategoryBatchFunc func(ctx context.Context, tx *sql.Tx, ids []string) (afterCommit func(), err error)

// contentCategoryDrain is the libraries whose scenes' categories changed since the queues were
// last empty.
type contentCategoryDrain struct {
	mutex     sync.Mutex
	libraries map[string]bool
}

func (drain *contentCategoryDrain) add(libraries map[string]bool) {
	drain.mutex.Lock()
	defer drain.mutex.Unlock()
	if drain.libraries == nil {
		drain.libraries = map[string]bool{}
	}
	maps.Copy(drain.libraries, libraries)
}

func (drain *contentCategoryDrain) take() []string {
	drain.mutex.Lock()
	defer drain.mutex.Unlock()
	result := make([]string, 0, len(drain.libraries))
	for library := range drain.libraries {
		result = append(result, library)
	}
	drain.libraries = nil
	sort.Strings(result)
	return result
}

func (database *Database) contentCategoryNow() time.Time {
	if database.contentCategoryClock != nil {
		return database.contentCategoryClock().UTC()
	}
	return time.Now().UTC()
}

// RefreshContentCategories runs one pass of the rule v2 drainer: the expiry sweep, then a batch of
// genders, else of scenes, else of memberships (a membership is counted only once no gender or
// scene before it is pending). Once the queues are empty it analyzes after a large drain, reports
// the drained libraries and takes one reconciliation step.
func (database *Database) RefreshContentCategories(ctx context.Context) (ContentCategoryRefresh, error) {
	if err := database.sweepExpiredContentGenders(ctx); err != nil {
		return ContentCategoryRefresh{}, err
	}
	var result ContentCategoryRefresh
	parked, err := 0, error(nil)
	if result.Genders, parked, err = database.drainContentCategoryQueue(ctx, contentGenderQueue,
		database.refreshContentGendersTx); err != nil {
		return result, err
	}
	result.Parked += parked
	if result.Genders == 0 {
		if result.Scenes, parked, err = database.drainContentCategoryQueue(ctx, contentSceneQueue,
			database.refreshSceneContentCategoriesTx); err != nil {
			return result, err
		}
		result.Parked += parked
	}
	if result.Genders == 0 && result.Scenes == 0 {
		if result.Performers, parked, err = database.drainContentCategoryQueue(ctx, contentPerformerQueue,
			database.refreshPerformerMembershipsTx); err != nil {
			return result, err
		}
		result.Parked += parked
		if result.Studios, parked, err = database.drainContentCategoryQueue(ctx, contentStudioQueue,
			database.refreshStudioMembershipsTx); err != nil {
			return result, err
		}
		result.Parked += parked
	}
	if result.Pending, err = database.contentCategoryQueued(ctx); err != nil {
		return result, err
	}
	if result.Pending {
		return result, nil
	}
	if err := database.analyzeContentCategories(ctx); err != nil {
		return result, fmt.Errorf("analyze the stored content categories: %w", err)
	}
	result.Drained = database.contentCategoryDrained.take()
	checked, requeued, err := database.reconcileContentCategoriesStep(ctx)
	if err != nil {
		return result, err
	}
	result.Reconciled, result.Pending = checked, requeued > 0
	return result, nil
}

// contentCategoryTables are the tables the reads filter on.
var contentCategoryTables = []string{"scenes", "performer_content_memberships", "studio_content_memberships"}

// contentCategoryAnalyzePause is how long a table that something else held is left alone: PostgreSQL logs every try that
// finds it held as an error, and an index build can hold it for hours.
const contentCategoryAnalyzePause = 30 * time.Second

// contentCategoryAnalyze is what is still to be analyzed after a large drain, and from when each table may be tried.
type contentCategoryAnalyze struct {
	mutex sync.Mutex
	due   map[string]time.Time
	clock func() time.Time // time.Now unless a test sets it
}

// analyzeContentCategories analyzes the tables the reads filter on after a large drain. One that something else holds,
// an index build or an autovacuum, stays due for a later pass.
func (database *Database) analyzeContentCategories(ctx context.Context) error {
	analyze := &database.contentCategoryAnalyze
	analyze.mutex.Lock()
	defer analyze.mutex.Unlock()
	if churn := database.contentCategoryChurn.Load(); churn >= contentCategoryAnalyzeChurn {
		database.contentCategoryChurn.Add(-churn)
		if analyze.due == nil {
			analyze.due = map[string]time.Time{}
		}
		for _, table := range contentCategoryTables {
			if _, waits := analyze.due[table]; !waits {
				analyze.due[table] = time.Time{}
			}
		}
	}
	now := time.Now()
	if analyze.clock != nil {
		now = analyze.clock()
	}
	for _, table := range contentCategoryTables {
		if from, due := analyze.due[table]; !due || now.Before(from) {
			continue
		}
		analyzed, err := database.analyzeUnlessHeld(ctx, table)
		if err != nil {
			return err
		}
		if analyzed {
			delete(analyze.due, table)
		} else {
			analyze.due[table] = now.Add(contentCategoryAnalyzePause)
		}
	}
	return nil
}

// analyzeUnlessHeld analyzes a table unless something else holds it, and reports whether it did. It never waits for the
// table: CREATE INDEX CONCURRENTLY holds it and waits for every older snapshot, and an ANALYZE that waits has one, so
// both would wait for each other.
func (database *Database) analyzeUnlessHeld(ctx context.Context, table string) (bool, error) {
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `LOCK TABLE `+table+` IN SHARE UPDATE EXCLUSIVE MODE NOWAIT`); err != nil {
		if lockNotAvailable(err) {
			return false, nil
		}
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `ANALYZE `+table); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// RefreshContentCategoriesNow drains every queue. A pass that finds only rows a writer still holds
// waits briefly for it.
func (database *Database) RefreshContentCategoriesNow(ctx context.Context) error {
	for {
		pass, err := database.RefreshContentCategories(ctx)
		if err != nil || !pass.Pending {
			return err
		}
		if pass.Genders+pass.Scenes+pass.Performers+pass.Studios+pass.Parked+pass.Reconciled == 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(20 * time.Millisecond):
			}
		}
	}
}

// contentCategoryQueued reports whether any queue holds a row.
func (database *Database) contentCategoryQueued(ctx context.Context) (bool, error) {
	var queued bool
	if err := database.sql.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM content_category_dirty_genders)
		OR EXISTS (SELECT 1 FROM content_category_dirty_scenes)
		OR EXISTS (SELECT 1 FROM content_category_dirty_performers)
		OR EXISTS (SELECT 1 FROM content_category_dirty_studios)`).Scan(&queued); err != nil {
		return false, fmt.Errorf("read the content category queues: %w", err)
	}
	return queued, nil
}

// drainContentCategoryQueue refreshes one batch of queue. When the batch fails, its rows are
// retried one at a time, and a row that fails alone with an error of its own is parked: processed
// counts the rows refreshed or parked.
func (database *Database) drainContentCategoryQueue(ctx context.Context, queue contentCategoryQueue,
	refresh contentCategoryBatchFunc) (processed, parked int, err error) {
	ids, err := database.runContentCategoryBatch(ctx, queue, contentCategoryBatch, refresh)
	// A batch that lost a deadlock or a serialization conflict to an identity write rolled back
	// whole; its rows are still queued, and it runs again.
	for attempt := 0; attempt < contentCategoryRetries && contentCategoryRetryable(err) && ctx.Err() == nil; attempt++ {
		ids, err = database.runContentCategoryBatch(ctx, queue, contentCategoryBatch, refresh)
	}
	if err == nil || ctx.Err() != nil {
		return len(ids), 0, err
	}
	slog.Warn("content category batch failed; refreshing its rows one at a time", "queue", queue.name,
		"rows", len(ids), "error", err)
	for range contentCategoryBatch {
		ids, rowErr := database.runContentCategoryBatch(ctx, queue, 1, refresh)
		if ctx.Err() != nil {
			return processed, parked, ctx.Err()
		}
		if len(ids) == 0 {
			break
		}
		// A retry may take another row (SKIP LOCKED passes one a writer holds): the row an error is
		// about is the one its own attempt took (the first attempt's was parked).
		for attempt := 0; attempt < contentCategoryRetries && contentCategoryRetryable(rowErr) && ctx.Err() == nil; attempt++ {
			if contentCategoryRowRetrying != nil {
				contentCategoryRowRetrying(ctx)
			}
			var retried []string
			if retried, rowErr = database.runContentCategoryBatch(ctx, queue, 1, refresh); len(retried) > 0 {
				ids = retried
			}
		}
		processed++
		if rowErr == nil {
			continue
		}
		if !contentCategoryRowError(rowErr) {
			return processed, parked, rowErr
		}
		if err := database.parkContentCategoryRow(ctx, queue, ids[0], rowErr); err != nil {
			return processed, parked, err
		}
		parked++
	}
	return processed, parked, nil
}

// contentCategoryRowRetrying, when set by a test, runs before a row's attempt runs again, so the
// test can let a competing writer take the row first. Tests that set it must not run in parallel.
var contentCategoryRowRetrying func(ctx context.Context)

// contentCategoryRetries is how many times a batch that lost a deadlock runs again.
const contentCategoryRetries = 3

// contentCategoryRetryable is a deadlock (40P01) or serialization failure (40001): the batch's
// transaction rolled back whole and may run again.
func contentCategoryRetryable(err error) bool {
	var pgError *pgconn.PgError
	return errors.As(err, &pgError) && (pgError.Code == "40P01" || pgError.Code == "40001")
}

// contentCategoryRowError is an error a row causes by its value: a PostgreSQL data exception or
// integrity violation (SQLSTATE classes 22 and 23), or one a row check reports.
func contentCategoryRowError(err error) bool {
	if errors.Is(err, errContentCategoryRow) {
		return true
	}
	var pgError *pgconn.PgError
	return errors.As(err, &pgError) && (strings.HasPrefix(pgError.Code, "22") || strings.HasPrefix(pgError.Code, "23"))
}

// runContentCategoryBatch claims up to limit rows of queue and refreshes them in one transaction.
// It returns the claimed ids, also when the refresh failed and the claim rolled back.
func (database *Database) runContentCategoryBatch(ctx context.Context, queue contentCategoryQueue, limit int,
	refresh contentCategoryBatchFunc) ([]string, error) {
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin content category %s refresh: %w", queue.name, err)
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.QueryContext(ctx, `DELETE FROM `+queue.table+` WHERE `+queue.column+` IN (SELECT `+queue.column+
		` FROM `+queue.table+` ORDER BY `+queue.column+` LIMIT `+fmt.Sprint(limit)+` FOR UPDATE SKIP LOCKED) RETURNING `+
		queue.column)
	ids, err := scanStrings(rows, err)
	if err != nil {
		return nil, fmt.Errorf("take a content category batch from %s: %w", queue.table, err)
	}
	if len(ids) == 0 {
		return nil, nil
	}
	sort.Strings(ids)
	afterCommit, err := refresh(ctx, tx, ids)
	if err != nil {
		return ids, err
	}
	// A parked row that refreshed is parked no longer.
	placeholders, arguments := idPlaceholders(ids)
	if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM content_category_parked WHERE queue=? AND row_id IN (`+
		placeholders+`)`), append([]any{queue.name}, arguments...)...); err != nil {
		return ids, fmt.Errorf("release parked content category rows: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return ids, fmt.Errorf("commit content category %s refresh: %w", queue.name, err)
	}
	if afterCommit != nil {
		afterCommit()
	}
	return ids, nil
}

// parkContentCategoryRow takes a row that cannot be refreshed off its queue and records why.
func (database *Database) parkContentCategoryRow(ctx context.Context, queue contentCategoryQueue, id string,
	cause error) error {
	slog.Error("content category row parked: it cannot be refreshed", "queue", queue.name, "id", id, "error", cause)
	message := cause.Error()
	if len(message) > 1000 {
		message = boundUTF8(message, 1000)
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin parking a content category row: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM `+queue.table+` WHERE `+queue.column+`=?`), id); err != nil {
		return fmt.Errorf("take a parked content category row off its queue: %w", err)
	}
	if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO content_category_parked (queue,row_id,error,parked_at)
		VALUES (?,?,?,?) ON CONFLICT (queue,row_id) DO UPDATE SET error=EXCLUDED.error,parked_at=EXCLUDED.parked_at`),
		queue.name, id, message, formatTime(database.contentCategoryNow())); err != nil {
		return fmt.Errorf("park a content category row: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit parking a content category row: %w", err)
	}
	return nil
}

// checkContentCategoryRows runs the test seam's row check over a batch.
func checkContentCategoryRows(queue string, ids []string) error {
	if contentCategoryRowCheck == nil {
		return nil
	}
	for _, id := range ids {
		if err := contentCategoryRowCheck(queue, id); err != nil {
			return fmt.Errorf("%w: %s %s: %v", errContentCategoryRow, queue, id, err)
		}
	}
	return nil
}

// boundUTF8 cuts value to at most limit bytes at a character boundary.
func boundUTF8(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(value[cut]) {
		cut--
	}
	return value[:cut]
}

// storedContentGender is a resolved gender as it is stored: normalized, valid UTF-8, and at most
// contentGenderStoredSize bytes, cut at a character (a byte cut split a
// character, PostgreSQL refused the batch, and the same row failed on every tick).
func storedContentGender(value string) string {
	var gender string
	if json.Unmarshal([]byte(value), &gender) != nil {
		return ""
	}
	gender = contentcategory.NormalizeGender(strings.TrimSpace(strings.ToValidUTF8(gender, "")))
	return boundUTF8(gender, contentGenderStoredSize)
}

// refreshContentGendersTx resolves the claimed performers' genders, and queues the scenes of those
// whose gender group changed.
func (database *Database) refreshContentGendersTx(ctx context.Context, tx *sql.Tx, ids []string) (func(), error) {
	if err := checkContentCategoryRows(contentGenderQueue.name, ids); err != nil {
		return nil, err
	}
	placeholders, arguments := idPlaceholders(ids)
	resolved, resolvedArguments := database.resolvedEntityFieldSQL("entity", "gender")
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT entity.id,`+resolved+`,entity.content_gender,
		entity.content_gender_group FROM catalog_entities entity WHERE entity.kind='performer'
		AND entity.id IN (`+placeholders+`)`), append(resolvedArguments, arguments...)...)
	if err != nil {
		return nil, fmt.Errorf("resolve content genders: %w", err)
	}
	type change struct {
		id, gender string
		group      int64
		regrouped  bool
	}
	changes := []change{}
	for rows.Next() {
		var id, value, current string
		var currentGroup int64
		if err := rows.Scan(&id, &value, &current, &currentGroup); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("scan content gender: %w", err)
		}
		gender := storedContentGender(value)
		group := contentGenderGroupCode(contentcategory.GroupOf(gender))
		if gender != current || group != currentGroup {
			changes = append(changes, change{id, gender, group, group != currentGroup})
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("iterate content genders: %w", err)
	}
	_ = rows.Close()
	if len(changes) == 0 {
		return nil, nil
	}
	values := make([]string, 0, len(changes))
	updates := make([]any, 0, 3*len(changes))
	regrouped := []string{}
	for _, item := range changes {
		values = append(values, `(?,?,CAST(? AS SMALLINT))`)
		updates = append(updates, item.id, item.gender, item.group)
		if item.regrouped {
			regrouped = append(regrouped, item.id)
		}
	}
	if _, err := tx.ExecContext(ctx, database.bind(`UPDATE catalog_entities SET content_gender=changed.gender,
		content_gender_group=changed.gender_group FROM (VALUES `+strings.Join(values, ",")+`)
		AS changed(id,gender,gender_group) WHERE catalog_entities.id=changed.id`), updates...); err != nil {
		return nil, fmt.Errorf("write content genders: %w", err)
	}
	if err := database.MarkDirectoryDerivedFieldsChangedTx(ctx, tx, "content genders"); err != nil {
		return nil, err
	}
	if len(regrouped) > 0 {
		placeholders, arguments := idPlaceholders(regrouped)
		if _, err := tx.ExecContext(ctx, database.bind(contentSceneQueue.enqueueSQL(`SELECT scene_id
			FROM scene_entity_relationships WHERE entity_id IN (`+placeholders+`)`)), arguments...); err != nil {
			return nil, fmt.Errorf("queue the scenes of changed genders: %w", err)
		}
	}
	return nil, nil
}

// sceneFacts is what decides a scene's stored values: its performers by gender group, the
// categories its tags name and its presentations' formats.
type sceneFacts struct {
	groups        [4]int
	tags, formats int64
}

// decide is the stored values sceneFacts decide: categories, flags and formats.
func (facts *sceneFacts) decide() (categories, flags, formats int64) {
	decision := contentcategory.DecideCounts(facts.groups[contentGenderWoman], facts.groups[contentGenderMan],
		facts.groups[contentGenderTrans], facts.groups[contentGenderUnknown], contentcategory.Mask(facts.tags))
	if decision.Mixed {
		flags |= contentCategoryMixed
	}
	if decision.Fallback {
		flags |= contentCategoryFallback
	}
	return int64(decision.Categories), flags, facts.formats
}

// readSceneFacts reads the facts of the scenes ids (every id gets an entry).
func (database *Database) readSceneFacts(ctx context.Context, tx *sql.Tx, ids []string) (map[string]*sceneFacts, error) {
	placeholders, arguments := idPlaceholders(ids)
	facts := make(map[string]*sceneFacts, len(ids))
	for _, id := range ids {
		facts[id] = &sceneFacts{}
	}
	if err := scanSceneFacts(ctx, tx, database.bind(`SELECT link.scene_id,performer.content_gender_group,COUNT(*)
		FROM scene_entity_relationships link JOIN catalog_entities performer ON performer.id=link.entity_id
		AND performer.kind='performer' WHERE link.scene_id IN (`+placeholders+`)
		GROUP BY link.scene_id,performer.content_gender_group`), arguments, func(id string, a, b int64) {
		if item := facts[id]; item != nil && a >= 0 && a < 4 {
			item.groups[a] += int(b)
		}
	}); err != nil {
		return nil, err
	}
	if err := scanSceneFacts(ctx, tx, database.bind(`SELECT link.scene_id,BIT_OR(tag.content_category_tags),0
		FROM scene_entity_relationships link JOIN catalog_entities tag ON tag.id=link.entity_id AND tag.kind='tag'
		AND tag.content_category_tags<>0 WHERE link.scene_id IN (`+placeholders+`) GROUP BY link.scene_id`), arguments,
		func(id string, a, _ int64) {
			if item := facts[id]; item != nil {
				item.tags = a
			}
		}); err != nil {
		return nil, err
	}
	formats, err := database.readSceneFormats(ctx, tx, ids)
	if err != nil {
		return nil, err
	}
	for id, value := range formats {
		facts[id].formats = value
	}
	return facts, nil
}

// readSceneFormats reads the video formats the scenes' presentations have now (a scene with no
// presentation has none and no entry).
func (database *Database) readSceneFormats(ctx context.Context, tx *sql.Tx, ids []string) (map[string]int64, error) {
	placeholders, arguments := idPlaceholders(ids)
	formats := map[string]int64{}
	err := scanSceneFacts(ctx, tx, database.bind(`SELECT video_edition.scene_id,
			MAX(CASE WHEN `+presentationIsVRSQL+` THEN 0 ELSE 1 END),MAX(CASE WHEN `+presentationIsVRSQL+` THEN 1 ELSE 0 END)
		FROM editions video_edition JOIN presentations video_presentation ON video_presentation.edition_id=video_edition.id
		WHERE video_edition.scene_id IN (`+placeholders+`) GROUP BY video_edition.scene_id`), arguments,
		func(id string, flat, vr int64) {
			formats[id] = flat*videoFormatFlat + vr*videoFormatVR
		})
	return formats, err
}

// storedScene is a scene's stored values, as its row holds them.
type storedScene struct {
	library                    string
	categories, flags, formats int64
}

// readStoredScenes reads and, with lock, locks the scenes ids' rows: FOR NO KEY UPDATE, so the
// refresh never blocks a write that references a scene, nor a search refreshing its document.
func (database *Database) readStoredScenes(ctx context.Context, tx *sql.Tx, ids []string, lock bool) (map[string]storedScene, error) {
	placeholders, arguments := idPlaceholders(ids)
	query := `SELECT id,library_id,content_categories,content_category_flags,video_formats FROM scenes
		WHERE id IN (` + placeholders + `) ORDER BY id`
	if lock {
		query += ` FOR NO KEY UPDATE`
	}
	rows, err := tx.QueryContext(ctx, database.bind(query), arguments...)
	if err != nil {
		return nil, fmt.Errorf("read scenes for content categories: %w", err)
	}
	defer rows.Close()
	stored := make(map[string]storedScene, len(ids))
	for rows.Next() {
		var id string
		var item storedScene
		if err := rows.Scan(&id, &item.library, &item.categories, &item.flags, &item.formats); err != nil {
			return nil, fmt.Errorf("scan scene content categories: %w", err)
		}
		stored[id] = item
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate scene content categories: %w", err)
	}
	return stored, nil
}

// refreshSceneContentCategoriesTx decides the claimed scenes' categories and video formats under
// their row locks, the only writer of either, and queues the performers and studios of those that
// changed.
func (database *Database) refreshSceneContentCategoriesTx(ctx context.Context, tx *sql.Tx, ids []string) (func(), error) {
	if err := checkContentCategoryRows(contentSceneQueue.name, ids); err != nil {
		return nil, err
	}
	stored, err := database.readStoredScenes(ctx, tx, ids, true)
	if err != nil {
		return nil, err
	}
	present := make([]string, 0, len(stored))
	for _, id := range ids {
		if _, ok := stored[id]; ok {
			present = append(present, id)
		}
	}
	if len(present) == 0 {
		return nil, nil
	}
	facts, err := database.readSceneFacts(ctx, tx, present)
	if err != nil {
		return nil, err
	}
	if contentCategoryBeforeSceneWrite != nil {
		contentCategoryBeforeSceneWrite()
	}
	changed := []string{}
	categorized := map[string]bool{}
	written := map[string]int64{}
	values := []string{}
	updates := []any{}
	for _, id := range present {
		item, current := facts[id], stored[id]
		categories, flags, formats := item.decide()
		if categories == current.categories && flags == current.flags && formats == current.formats {
			continue
		}
		values = append(values, `(?,CAST(? AS SMALLINT),CAST(? AS SMALLINT),CAST(? AS SMALLINT))`)
		updates = append(updates, id, categories, flags, formats)
		written[id] = formats
		if categories != current.categories || formats != current.formats {
			changed = append(changed, id)
		}
		if categories != current.categories {
			categorized[current.library] = true
		}
	}
	database.contentCategoryChurn.Add(int64(len(values)))
	if len(values) > 0 {
		if _, err := tx.ExecContext(ctx, database.bind(`UPDATE scenes SET content_categories=changed.categories,
			content_category_flags=changed.flags,video_formats=changed.formats FROM (VALUES `+strings.Join(values, ",")+`)
			AS changed(id,categories,flags,formats) WHERE scenes.id=changed.id`), updates...); err != nil {
			return nil, fmt.Errorf("write scene content categories: %w", err)
		}
		// The formats once more, read after the write: a scene whose presentations a committed
		// write moved since the batch read them is queued again.
		rewritten := sortedKeys(written)
		now, err := database.readSceneFormats(ctx, tx, rewritten)
		if err != nil {
			return nil, err
		}
		moved := []string{}
		for _, id := range rewritten {
			if now[id] != facts[id].formats {
				moved = append(moved, id)
			}
		}
		if len(moved) > 0 {
			placeholders, arguments := idPlaceholders(moved)
			if _, err := tx.ExecContext(ctx, database.bind(contentSceneQueue.enqueueSQL(`SELECT id FROM scenes
				WHERE id IN (`+placeholders+`)`)), arguments...); err != nil {
				return nil, fmt.Errorf("queue scenes whose presentations moved: %w", err)
			}
		}
	}
	if len(categorized) > 0 {
		for _, library := range sortedKeys(categorized) {
			if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO content_category_revisions (library_id,revision)
				VALUES (?,1) ON CONFLICT (library_id) DO UPDATE SET revision=content_category_revisions.revision+1`),
				library); err != nil {
				return nil, fmt.Errorf("advance the content category revision: %w", err)
			}
		}
	}
	if len(changed) == 0 {
		return nil, nil
	}
	// Featured categories and the studio and tag directories read the scenes' stored values.
	if err := database.MarkDirectoryDerivedFieldsChangedTx(ctx, tx, "scene content categories"); err != nil {
		return nil, err
	}
	placeholders, arguments := idPlaceholders(changed)
	if _, err := tx.ExecContext(ctx, database.bind(contentPerformerQueue.enqueueSQL(`SELECT link.entity_id
		FROM scene_entity_relationships link
		JOIN catalog_entities performer ON performer.id=link.entity_id AND performer.kind='performer'
		WHERE link.scene_id IN (`+placeholders+`)`)), arguments...); err != nil {
		return nil, fmt.Errorf("queue the performers of changed scenes: %w", err)
	}
	if _, err := tx.ExecContext(ctx, database.bind(contentStudioQueue.enqueueSQL(`SELECT link.entity_id
		FROM scene_entity_relationships link
		JOIN catalog_entities studio ON studio.id=link.entity_id AND studio.kind='studio'
		WHERE link.scene_id IN (`+placeholders+`)`)), arguments...); err != nil {
		return nil, fmt.Errorf("queue the studios of changed scenes: %w", err)
	}
	if len(categorized) == 0 {
		return nil, nil
	}
	return func() { database.contentCategoryDrained.add(categorized) }, nil
}

func sortedKeys[V any](values map[string]V) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func scanSceneFacts(ctx context.Context, tx *sql.Tx, query string, arguments []any,
	apply func(id string, a, b int64)) error {
	rows, err := tx.QueryContext(ctx, query, arguments...)
	if err != nil {
		return fmt.Errorf("read scene content category facts: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var a, b int64
		if err := rows.Scan(&id, &a, &b); err != nil {
			return fmt.Errorf("scan scene content category facts: %w", err)
		}
		apply(id, a, b)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate scene content category facts: %w", err)
	}
	return nil
}

// refreshPerformerMembershipsTx counts the claimed performers' scenes under each category and
// video choice (refreshQueuedMembershipsTx).
func (database *Database) refreshPerformerMembershipsTx(ctx context.Context, tx *sql.Tx, ids []string) (func(), error) {
	if err := checkContentCategoryRows(contentPerformerQueue.name, ids); err != nil {
		return nil, err
	}
	return database.refreshQueuedMembershipsTx(ctx, tx, performerContentMembership, contentPerformerQueue, ids)
}

// refreshStudioMembershipsTx counts the claimed studios' scenes under each category and video
// choice (refreshQueuedMembershipsTx).
func (database *Database) refreshStudioMembershipsTx(ctx context.Context, tx *sql.Tx, ids []string) (func(), error) {
	if err := checkContentCategoryRows(contentStudioQueue.name, ids); err != nil {
		return nil, err
	}
	return database.refreshQueuedMembershipsTx(ctx, tx, studioContentMembership, contentStudioQueue, ids)
}

// refreshQueuedMembershipsTx counts the claimed performers or studios that no other transaction
// holds, and puts the held ones back on queue, so the refresh never waits for an entity row while
// it holds queue rows (the lock order in studio_content_category.go). A held entity is counted on
// a later pass, once its holder has committed; one that is gone needs no count (its rows went with
// it). Performers follow the same order as studios: a performer's row could be held by a merge or
// an edit that waits, through its links trigger, for a queue row a refresh holds.
func (database *Database) refreshQueuedMembershipsTx(ctx context.Context, tx *sql.Tx, membership contentMembership,
	queue contentCategoryQueue, ids []string) (func(), error) {
	locked, held, err := database.lockContentEntitiesTx(ctx, tx, ids)
	if err != nil {
		return nil, err
	}
	if len(held) > 0 {
		// The claimed rows are this transaction's own, so putting them back waits for no one.
		placeholders, arguments := idPlaceholders(held)
		if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO `+queue.table+` (`+queue.column+`) SELECT id
			FROM catalog_entities WHERE id IN (`+placeholders+`) ORDER BY id ON CONFLICT DO NOTHING`), arguments...); err != nil {
			return nil, fmt.Errorf("queue held %s again: %w", membership.kind, err)
		}
	}
	if len(locked) == 0 {
		return nil, nil
	}
	return database.countContentMembershipsTx(ctx, tx, membership, locked)
}

// countContentMembershipsTx counts the entities' scenes (ids sorted, all of membership's kind and
// locked by this transaction) under each category and video choice and writes their memberships
// and content choices. A scene merged into another counts for nobody.
func (database *Database) countContentMembershipsTx(ctx context.Context, tx *sql.Tx, membership contentMembership,
	ids []string) (func(), error) {
	placeholders, arguments := idPlaceholders(ids)
	before, err := scanMemberships(tx.QueryContext(ctx, database.bind(`DELETE FROM `+membership.table+`
		WHERE `+membership.column+` IN (`+placeholders+`) RETURNING `+membership.column+`,category,video,scenes`), arguments...))
	if err != nil {
		return nil, fmt.Errorf("clear %s memberships: %w", membership.kind, err)
	}
	after, err := scanMemberships(tx.QueryContext(ctx, database.bind(`INSERT INTO `+membership.table+`
			(`+membership.column+`,library_id,category,video,scenes)
		SELECT link.entity_id,entity.library_id,choice_category.bit,choice_video.bit,COUNT(*)
		FROM scene_entity_relationships link
		JOIN catalog_entities entity ON entity.id=link.entity_id AND entity.kind=?
		JOIN scenes scene ON scene.id=link.scene_id AND scene.library_id=entity.library_id
		CROSS JOIN (VALUES (0),(1),(2),(4)) AS choice_category(bit)
		CROSS JOIN (VALUES (0),(1),(2)) AS choice_video(bit)
		WHERE link.entity_id IN (`+placeholders+`)
		AND NOT EXISTS (SELECT 1 FROM scene_identity_merges m WHERE m.source_scene_id=scene.id)
		AND (choice_category.bit=0 OR (scene.content_categories & choice_category.bit)<>0)
		AND (choice_video.bit=0 OR (scene.video_formats & choice_video.bit)<>0)
		GROUP BY link.entity_id,entity.library_id,choice_category.bit,choice_video.bit
		RETURNING `+membership.column+`,category,video,scenes`), append([]any{membership.kind}, arguments...)...))
	if err != nil {
		return nil, fmt.Errorf("count %s memberships: %w", membership.kind, err)
	}
	database.contentCategoryChurn.Add(int64(len(before) + len(after)))
	choices := make(map[string]int64, len(ids))
	for _, id := range ids {
		choices[id] = 0
	}
	for key := range after {
		choices[key.entity] |= contentChoiceBit(key.category, key.video)
	}
	values := make([]string, 0, len(choices))
	updates := make([]any, 0, 2*len(choices))
	for _, id := range sortedKeys(choices) {
		values = append(values, `(?,CAST(? AS INTEGER))`)
		updates = append(updates, id, choices[id])
	}
	if _, err := tx.ExecContext(ctx, database.bind(`UPDATE catalog_entities SET content_choices=changed.bits
		FROM (VALUES `+strings.Join(values, ",")+`) AS changed(id,bits)
		WHERE catalog_entities.id=changed.id AND catalog_entities.content_choices<>changed.bits`), updates...); err != nil {
		return nil, fmt.Errorf("write %s content choices: %w", membership.kind, err)
	}
	if !maps.Equal(before, after) {
		// The directory lists, counts and orders entities under a choice by these rows.
		if err := database.MarkDirectoryDerivedFieldsChangedTx(ctx, tx, string(membership.kind)+" content memberships"); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

// ContentCategoryReconcileSummary is the last finished reconciliation: when it finished, how many
// scenes it compared and requeued, and its cost (the time its steps spent, and from its start to
// its end).
type ContentCategoryReconcileSummary struct {
	FinishedAt string `json:"finishedAt,omitempty"`
	Scenes     int64  `json:"scenes"`
	Requeued   int64  `json:"requeued"`
	WorkMS     int64  `json:"workMs"`
	ElapsedMS  int64  `json:"elapsedMs"`
}

// ContentCategoryReconciliation is the reconciliation's stored state: the sweep in progress (its
// cursor, start and counts so far), when the next one is due, and the last finished one.
type ContentCategoryReconciliation struct {
	Cursor, StartedAt, DueAt   string
	ScenesChecked, Requeued    int64
	WorkMS                     int64
	FinishedAt                 string
	LastScenes, LastRequeued   int64
	LastDurationMS, LastWorkMS int64
}

// contentCategoryReconciliation reads the reconciliation's state.
func (database *Database) contentCategoryReconciliation(ctx context.Context) (ContentCategoryReconciliation, error) {
	var state ContentCategoryReconciliation
	err := database.sql.QueryRowContext(ctx, `SELECT cursor_id,started_at,due_at,checked,requeued,work_ms,finished_at,
		last_checked,last_requeued,last_elapsed_ms,last_work_ms FROM content_category_reconcile WHERE id=1`).Scan(
		&state.Cursor, &state.StartedAt, &state.DueAt, &state.ScenesChecked, &state.Requeued, &state.WorkMS,
		&state.FinishedAt, &state.LastScenes, &state.LastRequeued, &state.LastDurationMS, &state.LastWorkMS)
	if errors.Is(err, sql.ErrNoRows) {
		return state, nil
	}
	if err != nil {
		return state, fmt.Errorf("read the content category reconciliation: %w", err)
	}
	return state, nil
}

// reconcileContentCategoriesStep takes one bounded step of the reconciliation when it is due: the
// next contentCategoryReconcileChunk scenes by ID, each compared with a fresh computation from its
// stored genders and tags and its presentations, and those that differ queued again. A sweep
// starts by queueing the parked rows again, and when it reaches the last scene it records its
// totals and is due again in contentCategoryReconcileInterval. The state row is locked for the
// step, so two servers never step at once.
func (database *Database) reconcileContentCategoriesStep(ctx context.Context) (checked, requeued int, err error) {
	started := time.Now()
	now := database.contentCategoryNow()
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, fmt.Errorf("begin a content category reconciliation step: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `INSERT INTO content_category_reconcile (id) VALUES (1) ON CONFLICT (id) DO NOTHING`); err != nil {
		return 0, 0, fmt.Errorf("start the content category reconciliation: %w", err)
	}
	var state ContentCategoryReconciliation
	if err := tx.QueryRowContext(ctx, `SELECT cursor_id,started_at,due_at,checked,requeued,work_ms
		FROM content_category_reconcile WHERE id=1 FOR UPDATE SKIP LOCKED`).Scan(&state.Cursor, &state.StartedAt,
		&state.DueAt, &state.ScenesChecked, &state.Requeued, &state.WorkMS); errors.Is(err, sql.ErrNoRows) {
		return 0, 0, nil
	} else if err != nil {
		return 0, 0, fmt.Errorf("lock the content category reconciliation: %w", err)
	}
	if state.StartedAt == "" {
		if state.DueAt != "" {
			due, err := parseTime(state.DueAt)
			if err != nil || now.Before(due) {
				return 0, 0, err
			}
		}
		state = ContentCategoryReconciliation{StartedAt: formatTime(now)}
		// The parked rows are tried again once a sweep.
		for _, queue := range contentCategoryQueues {
			if _, err := tx.ExecContext(ctx, database.bind(queue.enqueueSQL(`SELECT row_id FROM content_category_parked
				WHERE queue=?`)), queue.name); err != nil {
				return 0, 0, fmt.Errorf("queue parked content category rows again: %w", err)
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM content_category_parked`); err != nil {
			return 0, 0, fmt.Errorf("release parked content category rows: %w", err)
		}
	}
	// Scenes by ID in the column's own collation, which its primary key orders by: the keyset
	// and the order agree under any collation.
	ids, err := scanStrings(tx.QueryContext(ctx, database.bind(`SELECT id FROM scenes WHERE id > ? ORDER BY id LIMIT ?`),
		state.Cursor, contentCategoryReconcileChunk))
	if err != nil {
		return 0, 0, fmt.Errorf("list scenes to reconcile: %w", err)
	}
	drifted := []string{}
	if len(ids) > 0 {
		stored, err := database.readStoredScenes(ctx, tx, ids, false)
		if err != nil {
			return 0, 0, err
		}
		facts, err := database.readSceneFacts(ctx, tx, ids)
		if err != nil {
			return 0, 0, err
		}
		for _, id := range ids {
			current, ok := stored[id]
			if !ok {
				continue
			}
			categories, flags, formats := facts[id].decide()
			if categories != current.categories || flags != current.flags || formats != current.formats {
				drifted = append(drifted, id)
			}
		}
		if len(drifted) > 0 {
			placeholders, arguments := idPlaceholders(drifted)
			if _, err := tx.ExecContext(ctx, database.bind(contentSceneQueue.enqueueSQL(`SELECT id FROM scenes
				WHERE id IN (`+placeholders+`)`)), arguments...); err != nil {
				return 0, 0, fmt.Errorf("queue drifted scenes: %w", err)
			}
			slog.Warn("content category reconciliation queued scenes whose stored values drifted",
				"scenes", len(drifted))
		}
	}
	state.ScenesChecked += int64(len(ids))
	state.Requeued += int64(len(drifted))
	state.WorkMS += time.Since(started).Milliseconds()
	if len(ids) == contentCategoryReconcileChunk {
		if _, err := tx.ExecContext(ctx, database.bind(`UPDATE content_category_reconcile SET cursor_id=?,started_at=?,
			checked=?,requeued=?,work_ms=? WHERE id=1`), ids[len(ids)-1], state.StartedAt, state.ScenesChecked,
			state.Requeued, state.WorkMS); err != nil {
			return 0, 0, fmt.Errorf("record the content category reconciliation: %w", err)
		}
	} else {
		startedAt, _ := parseTime(state.StartedAt)
		if _, err := tx.ExecContext(ctx, database.bind(`UPDATE content_category_reconcile SET cursor_id='',started_at='',
			due_at=?,checked=0,requeued=0,work_ms=0,finished_at=?,last_checked=?,last_requeued=?,last_elapsed_ms=?,
			last_work_ms=? WHERE id=1`), formatTime(now.Add(contentCategoryReconcileInterval)), formatTime(now),
			state.ScenesChecked, state.Requeued, now.Sub(startedAt).Milliseconds(), state.WorkMS); err != nil {
			return 0, 0, fmt.Errorf("finish the content category reconciliation: %w", err)
		}
		slog.Info("content category reconciliation finished", "scenes", state.ScenesChecked,
			"requeued", state.Requeued, "workMs", state.WorkMS)
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, fmt.Errorf("commit the content category reconciliation step: %w", err)
	}
	return len(ids), len(drifted), nil
}

// ContentCategoriesPending reports whether a library still has content category work queued: a
// read under a category or VR choice can then lack scenes or performers not yet sorted into it.
// Each check stops at its first queued row.
func (database *Database) ContentCategoriesPending(ctx context.Context, libraryID string) (bool, error) {
	var pending bool
	if err := database.sql.QueryRowContext(ctx, database.bind(`SELECT
		EXISTS (SELECT 1 FROM content_category_dirty_scenes queued JOIN scenes scene ON scene.id=queued.scene_id
			WHERE scene.library_id=?)
		OR EXISTS (SELECT 1 FROM content_category_dirty_genders queued
			JOIN catalog_entities entity ON entity.id=queued.entity_id WHERE entity.library_id=?)
		OR EXISTS (SELECT 1 FROM content_category_dirty_performers queued
			JOIN catalog_entities entity ON entity.id=queued.performer_id WHERE entity.library_id=?)`),
		libraryID, libraryID, libraryID).Scan(&pending); err != nil {
		return false, fmt.Errorf("read pending content categories: %w", err)
	}
	return pending, nil
}

// contentCategoryRevision is a library's content category revision, which advances with every
// batch that changes its scenes' categories.
func (database *Database) contentCategoryRevision(ctx context.Context, libraryID string) (int64, error) {
	var revision int64
	err := database.sql.QueryRowContext(ctx, database.bind(`SELECT revision FROM content_category_revisions
		WHERE library_id=?`), libraryID).Scan(&revision)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read the content category revision: %w", err)
	}
	return revision, nil
}

func idPlaceholders(ids []string) (string, []any) {
	arguments := make([]any, len(ids))
	for index, id := range ids {
		arguments[index] = id
	}
	return strings.TrimSuffix(strings.Repeat("?,", len(ids)), ","), arguments
}
