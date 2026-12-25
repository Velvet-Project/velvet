package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Velvet-Project/velvet-server/internal/contentcategory"
	"github.com/Velvet-Project/velvet-server/internal/featured"
)

// Featured categories. The Categories page's
// featured tiles are calculated, not a most-used list: duplicate tags merge
// into families, only genre-type families qualify, families are scored by
// scenes and distinct studios, and a family that mostly repeats an earlier
// pick is skipped (internal/featured holds those rules).
//
// The calculation reads the whole library, so a background run computes it
// per library and stores each content type's result in
// featured_category_snapshots, together with the families of the curation's
// pins. The featured read is one stored read plus the curation: pins first,
// families holding a hidden tag dropped (a hide wins over a pin), the tile
// cap. A legacy snapshot validates its stored artwork until the next publication.
// Nothing reads viewing history: Core holds none, so the set is the same with
// personalization on or off.
//
// Coordination is durable (featured_category_runs): one server at a time
// holds a library's lease, a snapshot is only replaced by one computed from
// the same or newer catalog generation, and the last run's outcome is kept for
// administrators. A per-library link change counter (featured_category_changes),
// bumped by every scene link write, tells a large retagging apart from a
// catalog whose net counts did not move.

const (
	DefaultFeaturedCategoryLimit      = 60
	MaxFeaturedCategoryLimit          = featured.MaxPicks
	MaxFeaturedCategoryHidden         = 1000
	featuredCategoryCurationKeyPrefix = "featured-categories.v1:"

	// FeaturedCategoryRefreshInterval is the nightly recalculation.
	FeaturedCategoryRefreshInterval = 24 * time.Hour
	// A large catalog change recalculates early: scene link writes since the
	// snapshot, or a move in the scene count, of at least this share of the
	// stored count and at least featuredLargeChangeMinimum.
	featuredLargeChangeShare   = 0.05
	featuredLargeChangeMinimum = 500
	maxFeaturedRunError        = 500
	featuredArtworkVersion     = 3
)

var (
	ErrFeaturedCategoryCurationInvalid  = errors.New("invalid featured category curation")
	ErrFeaturedCategoryCurationConflict = errors.New("a pinned and a hidden tag are in one featured family")
)

// FeaturedCategoryConflictError names the pinned and hidden tags that share a
// family; it wraps ErrFeaturedCategoryCurationConflict.
type FeaturedCategoryConflictError struct {
	Pairs [][2]string // {pinned name, hidden name}
}

func (err *FeaturedCategoryConflictError) Error() string {
	parts := make([]string, 0, len(err.Pairs))
	for _, pair := range err.Pairs {
		parts = append(parts, fmt.Sprintf("%q (pinned) and %q (hidden)", pair[0], pair[1]))
	}
	return "pinned and hidden tags share a family: " + strings.Join(parts, "; ")
}

func (err *FeaturedCategoryConflictError) Unwrap() error { return ErrFeaturedCategoryCurationConflict }

// FeaturedCategoryCuration is the administrator's choice for one library: the
// tile cap, the diversity rule's overlap share, pinned tags in tile order and
// tags never featured.
type FeaturedCategoryCuration struct {
	Limit            int      `json:"limit"`
	OverlapThreshold float64  `json:"overlapThreshold"`
	Pinned           []string `json:"pinned"`
	Hidden           []string `json:"hidden"`
	// Revision orders saves: every save stores a larger one, and a snapshot
	// computed from an older curation never replaces one from a newer.
	Revision int64 `json:"revision,omitempty"`
}

// DefaultFeaturedCategoryCuration is the curation of a library nobody curated.
func DefaultFeaturedCategoryCuration() FeaturedCategoryCuration {
	return FeaturedCategoryCuration{Limit: DefaultFeaturedCategoryLimit, OverlapThreshold: featured.DefaultOverlapThreshold,
		Pinned: []string{}, Hidden: []string{}}
}

func (curation FeaturedCategoryCuration) digest() string {
	curation.Revision = 0
	encoded, _ := json.Marshal(curation)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

// FeaturedCategory is one tile: a tag family named by its most-used member.
type FeaturedCategory struct {
	TagID, Name  string
	TagIDs       []string
	SceneCount   int64
	StudioCount  int64
	Pinned       bool
	CoverSceneID string
	CoverAssetID string
}

// FeaturedCategoryList is the featured set, the curation that shaped it, and
// when the stored calculation ran (nil before the first one).
type FeaturedCategoryList struct {
	Items            []FeaturedCategory
	Limit            int
	OverlapThreshold float64
	ComputedAt       *time.Time
}

// FeaturedCategoryStatus is what administrators see of the recalculation.
type FeaturedCategoryStatus struct {
	ComputedAt     *time.Time
	Running        bool
	LastStartedAt  *time.Time
	LastFinishedAt *time.Time
	// LastOutcome is "succeeded", "failed", or empty before the first run.
	LastOutcome string
	LastError   string
}

// featuredContentCategories are the content types a calculation stores.
var featuredContentCategories = []contentcategory.Category{contentcategory.All, contentcategory.Straight,
	contentcategory.Gay, contentcategory.Trans}

func featuredSnapshotCategory(category contentcategory.Category) string {
	if category == contentcategory.All {
		return "all"
	}
	return string(category)
}

func featuredCategoryCurationKey(libraryID string) string {
	return featuredCategoryCurationKeyPrefix + libraryID
}

func validFeaturedCategoryCuration(curation FeaturedCategoryCuration) bool {
	if curation.Limit < 1 || curation.Limit > MaxFeaturedCategoryLimit || math.IsNaN(curation.OverlapThreshold) ||
		curation.OverlapThreshold < featured.MinOverlapThreshold || curation.OverlapThreshold > featured.MaxOverlapThreshold ||
		len(curation.Pinned) > curation.Limit || len(curation.Hidden) > MaxFeaturedCategoryHidden {
		return false
	}
	seen := make(map[string]bool, len(curation.Pinned)+len(curation.Hidden))
	for _, id := range append(append([]string{}, curation.Pinned...), curation.Hidden...) {
		if strings.TrimSpace(id) == "" || len(id) > 36 || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

// GetFeaturedCategoryCuration reads a library's curation, or the default.
// Pinned and hidden IDs that no longer name one of the library's tags (a tag
// deleted or merged away) are left out.
func (database *Database) GetFeaturedCategoryCuration(ctx context.Context, libraryID string) (FeaturedCategoryCuration, error) {
	if _, err := database.GetLibrary(ctx, libraryID); err != nil {
		return FeaturedCategoryCuration{}, err
	}
	curation := DefaultFeaturedCategoryCuration()
	raw, found, err := database.ServerSetting(ctx, featuredCategoryCurationKey(libraryID))
	if err != nil {
		return FeaturedCategoryCuration{}, fmt.Errorf("read featured category curation: %w", err)
	}
	if !found {
		return curation, nil
	}
	if json.Unmarshal([]byte(raw), &curation) != nil || !validFeaturedCategoryCuration(curation) {
		// A setting this server cannot read falls back to the default rule
		// rather than taking the Categories page down.
		return DefaultFeaturedCategoryCuration(), nil
	}
	tags, err := database.libraryTagIDs(ctx, libraryID, append(append([]string{}, curation.Pinned...), curation.Hidden...))
	if err != nil {
		return FeaturedCategoryCuration{}, err
	}
	keep := func(ids []string) []string {
		kept := []string{}
		for _, id := range ids {
			if tags[id] {
				kept = append(kept, id)
			}
		}
		return kept
	}
	curation.Pinned, curation.Hidden = keep(curation.Pinned), keep(curation.Hidden)
	return curation, nil
}

// SetFeaturedCategoryCuration replaces a library's curation. Every pinned and
// hidden ID must be one of the library's tags, a tag cannot be both, and no
// pinned tag may share a family with a hidden one (a hide would win, so the
// pin could never show): that answers a FeaturedCategoryConflictError.
func (database *Database) SetFeaturedCategoryCuration(ctx context.Context, libraryID string,
	curation FeaturedCategoryCuration) (FeaturedCategoryCuration, error) {
	if _, err := database.GetLibrary(ctx, libraryID); err != nil {
		return FeaturedCategoryCuration{}, err
	}
	if curation.Pinned == nil {
		curation.Pinned = []string{}
	}
	if curation.Hidden == nil {
		curation.Hidden = []string{}
	}
	if !validFeaturedCategoryCuration(curation) {
		return FeaturedCategoryCuration{}, ErrFeaturedCategoryCurationInvalid
	}
	ids := append(append([]string{}, curation.Pinned...), curation.Hidden...)
	tags, err := database.libraryTagIDs(ctx, libraryID, ids)
	if err != nil {
		return FeaturedCategoryCuration{}, err
	}
	if len(tags) != len(ids) {
		return FeaturedCategoryCuration{}, ErrFeaturedCategoryCurationInvalid
	}
	if len(curation.Pinned) > 0 && len(curation.Hidden) > 0 {
		if err := database.checkFeaturedCurationFamilies(ctx, libraryID, curation); err != nil {
			return FeaturedCategoryCuration{}, err
		}
	}
	curation.Revision = 0
	raw, err := json.Marshal(curation)
	if err != nil {
		return FeaturedCategoryCuration{}, err
	}
	// The revision is allocated by the database in the same statement as the
	// write: the stored one plus one, so concurrent saves each get their own
	// and the stored revision never goes down.
	var stored string
	if err := database.sql.QueryRowContext(ctx, database.bind(database.featuredCurationWriteSQL()),
		featuredCategoryCurationKey(libraryID), string(raw), formatTime(time.Now())).Scan(&stored); err != nil {
		return FeaturedCategoryCuration{}, fmt.Errorf("write featured category curation: %w", err)
	}
	var written FeaturedCategoryCuration
	if err := json.Unmarshal([]byte(stored), &written); err != nil {
		return FeaturedCategoryCuration{}, fmt.Errorf("read written featured category curation: %w", err)
	}
	curation.Revision = written.Revision
	return curation, nil
}

// featuredCurationWriteSQL upserts a curation setting with the stored
// revision plus one (1 for the first) and returns the written value.
func (database *Database) featuredCurationWriteSQL() string {
	return `INSERT INTO server_settings (key,value,updated_at)
		VALUES (?, CAST(jsonb_set(CAST(? AS jsonb), '{revision}', '1') AS TEXT), ?)
		ON CONFLICT (key) DO UPDATE SET value=CAST(jsonb_set(CAST(excluded.value AS jsonb), '{revision}',
			to_jsonb(COALESCE(CAST(CAST(server_settings.value AS jsonb)->>'revision' AS BIGINT), 0) + 1)) AS TEXT),
		updated_at=excluded.updated_at
		RETURNING value`
}

func (database *Database) checkFeaturedCurationFamilies(ctx context.Context, libraryID string,
	curation FeaturedCategoryCuration) error {
	tags, _, err := database.featuredTags(ctx, libraryID, nil)
	if err != nil {
		return err
	}
	group, names := map[string]int{}, map[string]string{}
	for index, members := range featured.Groups(tags) {
		for _, id := range members {
			group[id] = index
		}
	}
	for _, tag := range tags {
		names[tag.ID] = tag.Name
	}
	conflict := &FeaturedCategoryConflictError{}
	for _, pinned := range curation.Pinned {
		for _, hidden := range curation.Hidden {
			if group[pinned] == group[hidden] && len(conflict.Pairs) < 5 {
				conflict.Pairs = append(conflict.Pairs, [2]string{names[pinned], names[hidden]})
			}
		}
	}
	if len(conflict.Pairs) > 0 {
		return conflict
	}
	return nil
}

// libraryTagIDs reports which of ids are tags of the library.
func (database *Database) libraryTagIDs(ctx context.Context, libraryID string, ids []string) (map[string]bool, error) {
	result := map[string]bool{}
	for start := 0; start < len(ids); start += 400 {
		end := min(start+400, len(ids))
		arguments := []any{libraryID}
		for _, id := range ids[start:end] {
			arguments = append(arguments, id)
		}
		placeholders := strings.TrimSuffix(strings.Repeat("?,", end-start), ",")
		found, err := scanStrings(database.sql.QueryContext(ctx, database.bind(`SELECT id FROM catalog_entities
			WHERE library_id=? AND kind='tag' AND id IN (`+placeholders+`)`), arguments...))
		if err != nil {
			return nil, fmt.Errorf("check featured category tags: %w", err)
		}
		for _, id := range found {
			result[id] = true
		}
	}
	return result, nil
}

// Link change tracking. Every scene link row inserted, updated or deleted
// (tags, studios and the rest, by any write path, foreign-key cascades
// included) adds one to its library's count in the same transaction, so a
// retagging that leaves the net counts where they were still makes the
// library due. Triggers on scene_entity_relationships keep the count, so no
// write path can forget it. A row's library is its entity's, else its
// scene's (one of the two may already be gone in a cascade); a library being
// deleted is skipped, its counter rows go with it.
//
// On PostgreSQL the triggers are statement-level with transition tables: one
// counter update per library per statement, however many rows it changed. A
// library's count is spread over shard rows: a statement adds to the first
// shard no other transaction holds (FOR UPDATE SKIP LOCKED), or opens a new
// shard when every one is held, so concurrent metadata writers never queue on
// one row for the rest of their transactions. Shards grow only to the peak
// number of concurrent writers. The count is their sum. An installation
// restore pauses counting for its transaction (pauseFeaturedLinkCountingTx).

// featuredLinkCountingSetting is the transaction-local PostgreSQL setting
// that pauses link counting.
const featuredLinkCountingSetting = "velvet.featured_link_counting"

func (database *Database) createFeaturedLinkTriggersTx(ctx context.Context, tx *sql.Tx) error {
	statements := []string{`CREATE OR REPLACE FUNCTION featured_category_count_link_changes() RETURNS trigger AS $$
DECLARE
	counted RECORD;
	slot BIGINT;
BEGIN
	IF current_setting('` + featuredLinkCountingSetting + `', true) = 'off' THEN
		RETURN NULL;
	END IF;
	FOR counted IN
		SELECT library.id AS library_id, COUNT(*) AS changes FROM changed_links link
		LEFT JOIN catalog_entities entity ON entity.id = link.entity_id
		LEFT JOIN scenes scene ON scene.id = link.scene_id
		JOIN libraries library ON library.id = COALESCE(entity.library_id, scene.library_id)
		GROUP BY library.id ORDER BY library.id
	LOOP
		SELECT shard INTO slot FROM featured_category_changes WHERE library_id = counted.library_id
			ORDER BY shard LIMIT 1 FOR UPDATE SKIP LOCKED;
		IF FOUND THEN
			UPDATE featured_category_changes SET changes = changes + counted.changes
				WHERE library_id = counted.library_id AND shard = slot;
		ELSE
			INSERT INTO featured_category_changes (library_id, shard, changes)
				VALUES (counted.library_id, txid_current(), counted.changes);
		END IF;
	END LOOP;
	RETURN NULL;
END
$$ LANGUAGE plpgsql`}
	for _, trigger := range []struct{ name, event, table string }{
		{"featured_category_links_inserted", "INSERT", "NEW"},
		{"featured_category_links_updated", "UPDATE", "NEW"},
		{"featured_category_links_deleted", "DELETE", "OLD"},
	} {
		statements = append(statements,
			`DROP TRIGGER IF EXISTS `+trigger.name+` ON scene_entity_relationships`,
			`CREATE TRIGGER `+trigger.name+` AFTER `+trigger.event+` ON scene_entity_relationships
				REFERENCING `+trigger.table+` TABLE AS changed_links
				FOR EACH STATEMENT EXECUTE FUNCTION featured_category_count_link_changes()`)
	}
	for _, statement := range statements {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("create featured category link trigger: %w", err)
		}
	}
	return nil
}

// pauseFeaturedLinkCountingTx stops link counting for the rest of tx: an
// installation restore rewrites every link and then clears the counts
// anyway. The setting is transaction-local, so it ends with tx.
func (database *Database) pauseFeaturedLinkCountingTx(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, `SELECT set_config('`+featuredLinkCountingSetting+`', 'off', true)`); err != nil {
		return fmt.Errorf("pause featured category link counting: %w", err)
	}
	return nil
}

func (database *Database) featuredLinkChanges(ctx context.Context, libraryID string) (int64, error) {
	var changes int64
	if err := database.sql.QueryRowContext(ctx, database.bind(`SELECT CAST(COALESCE(SUM(changes), 0) AS BIGINT)
		FROM featured_category_changes WHERE library_id=?`), libraryID).Scan(&changes); err != nil {
		return 0, fmt.Errorf("read featured category link changes: %w", err)
	}
	return changes, nil
}

// featuredSnapshot is one stored calculation.
type featuredSnapshot struct {
	ComputedAt       time.Time
	InputStamp       int64
	SceneCount       int64
	TagLinkCount     int64
	LinkChanges      int64
	OverlapThreshold float64
	CurationDigest   string
	CurationRevision int64
	// ContentCategoryRevision is the library's content category revision the run read:
	// the per-category lists follow the scenes' stored categories, which change with no link or
	// scene count moving.
	ContentCategoryRevision int64
	Picks                   []featured.Pick
	Pinned                  map[string]featured.Pick
	Families                [][]string
	ArtworkVersion          int
}

type featuredSnapshotPayload struct {
	ArtworkVersion int                      `json:"artworkVersion,omitempty"`
	Picks          []featured.Pick          `json:"picks"`
	Pinned         map[string]featured.Pick `json:"pinned"`
	// Families lists every family of more than one tag, so a featured link
	// resolves through membership whichever member it names.
	Families [][]string `json:"families,omitempty"`
}

func (database *Database) readFeaturedSnapshot(ctx context.Context, libraryID, category string) (*featuredSnapshot, error) {
	var computedAt, payload string
	var snapshot featuredSnapshot
	err := database.sql.QueryRowContext(ctx, database.bind(`SELECT computed_at, input_stamp, scene_count, tag_link_count,
		link_changes, overlap_threshold, curation_digest, curation_revision, content_category_revision, picks_json
		FROM featured_category_snapshots WHERE library_id=? AND content_category=?`), libraryID, category).Scan(&computedAt,
		&snapshot.InputStamp, &snapshot.SceneCount, &snapshot.TagLinkCount, &snapshot.LinkChanges,
		&snapshot.OverlapThreshold, &snapshot.CurationDigest, &snapshot.CurationRevision,
		&snapshot.ContentCategoryRevision, &payload)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read featured category snapshot: %w", err)
	}
	if snapshot.ComputedAt, err = parseTime(computedAt); err != nil {
		return nil, err
	}
	var decoded featuredSnapshotPayload
	if err := json.Unmarshal([]byte(payload), &decoded); err != nil {
		return nil, fmt.Errorf("decode featured category snapshot: %w", err)
	}
	snapshot.Picks, snapshot.Pinned, snapshot.Families = decoded.Picks, decoded.Pinned, decoded.Families
	snapshot.ArtworkVersion = decoded.ArtworkVersion
	return &snapshot, nil
}

func (database *Database) featuredSceneCount(ctx context.Context, libraryID string) (int64, error) {
	var scenes int64
	if err := database.sql.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM scenes scene WHERE scene.library_id=?
		AND NOT EXISTS (SELECT 1 FROM scene_identity_merges merged WHERE merged.source_scene_id=scene.id)`),
		libraryID).Scan(&scenes); err != nil {
		return 0, fmt.Errorf("count featured category scenes: %w", err)
	}
	return scenes, nil
}

func largeChange(stored, difference int64) bool {
	value := math.Abs(float64(difference))
	return value >= featuredLargeChangeMinimum && value >= featuredLargeChangeShare*float64(max(stored, 1))
}

// FeaturedCategoryRefreshDue reports whether the library's featured
// categories should be recalculated: never calculated, older than a day,
// calculated under another curation (pins, hides, cap or overlap share), the
// scenes' content categories changed since, or the catalog changed
// a lot since: scene link writes since the snapshot, or a move in the scene
// count.
func (database *Database) FeaturedCategoryRefreshDue(ctx context.Context, libraryID string, now time.Time) (bool, error) {
	snapshot, err := database.readFeaturedSnapshot(ctx, libraryID, featuredSnapshotCategory(contentcategory.All))
	if err != nil || snapshot == nil {
		return snapshot == nil && err == nil, err
	}
	if snapshot.ArtworkVersion < featuredArtworkVersion || now.Sub(snapshot.ComputedAt) >= FeaturedCategoryRefreshInterval {
		return true, nil
	}
	curation, err := database.GetFeaturedCategoryCuration(ctx, libraryID)
	if err != nil {
		return false, err
	}
	if curation.digest() != snapshot.CurationDigest {
		return true, nil
	}
	revision, err := database.contentCategoryRevision(ctx, libraryID)
	if err != nil {
		return false, err
	}
	if revision != snapshot.ContentCategoryRevision {
		return true, nil
	}
	changes, err := database.featuredLinkChanges(ctx, libraryID)
	if err != nil {
		return false, err
	}
	if largeChange(snapshot.TagLinkCount, changes-snapshot.LinkChanges) {
		return true, nil
	}
	scenes, err := database.featuredSceneCount(ctx, libraryID)
	if err != nil {
		return false, err
	}
	return largeChange(snapshot.SceneCount, scenes-snapshot.SceneCount), nil
}

// ErrFeaturedCategoryRerunNeeded is a run whose snapshot write was refused
// because the stored snapshot came from a newer catalog generation or a newer
// curation revision than the run read: its result is stale, nothing was
// written, and the library needs another run.
var ErrFeaturedCategoryRerunNeeded = errors.New("featured category result is stale; another run is needed")

// ErrFeaturedCategoryLeaseLost is a run whose lease another server took (it
// expired) or that was released: it may not publish.
var ErrFeaturedCategoryLeaseLost = errors.New("featured category run lease was lost")

// FeaturedCategoryLease is one claim of a library's recalculation: the owner
// and the epoch, which every claim advances, so a run fenced by an older
// epoch cannot renew, publish or finish.
type FeaturedCategoryLease struct {
	Owner string
	Epoch int64
}

// featuredNowSQL is the database's clock in Unix nanoseconds: lease expiry is
// decided by the one clock every server shares, not each caller's.
func (database *Database) featuredNowSQL() string {
	return `CAST(EXTRACT(EPOCH FROM clock_timestamp()) * 1000000000 AS BIGINT)`
}

// ClaimFeaturedCategoryRun takes the library's recalculation lease for owner
// for lease (by the database's clock) and advances its epoch. It reports false
// while another owner holds an unexpired lease.
func (database *Database) ClaimFeaturedCategoryRun(ctx context.Context, libraryID, owner string,
	lease time.Duration) (FeaturedCategoryLease, bool, error) {
	if strings.TrimSpace(owner) == "" || lease <= 0 {
		return FeaturedCategoryLease{}, false, errors.New("featured category run lease is invalid")
	}
	now := database.featuredNowSQL()
	result, err := database.sql.ExecContext(ctx, database.bind(`INSERT INTO featured_category_runs
		(library_id, lease_owner, lease_epoch, lease_expires_unix, started_at, last_finished_at, last_outcome, last_error)
		VALUES (?,?,1,`+now+`+?,?,'','','')
		ON CONFLICT (library_id) DO UPDATE SET lease_owner=excluded.lease_owner,
		lease_epoch=featured_category_runs.lease_epoch+1,
		lease_expires_unix=excluded.lease_expires_unix, started_at=excluded.started_at
		WHERE featured_category_runs.lease_expires_unix < `+now+` OR featured_category_runs.lease_owner=''`),
		libraryID, owner, int64(lease), formatTime(time.Now()))
	if err != nil {
		return FeaturedCategoryLease{}, false, fmt.Errorf("claim featured category run: %w", err)
	}
	if affected, err := result.RowsAffected(); err != nil || affected != 1 {
		return FeaturedCategoryLease{}, false, err
	}
	claim := FeaturedCategoryLease{Owner: owner}
	if err := database.sql.QueryRowContext(ctx, database.bind(`SELECT lease_epoch FROM featured_category_runs
		WHERE library_id=? AND lease_owner=?`), libraryID, owner).Scan(&claim.Epoch); err != nil {
		return FeaturedCategoryLease{}, false, fmt.Errorf("read featured category run epoch: %w", err)
	}
	return claim, true, nil
}

// RenewFeaturedCategoryRun extends a held, unexpired lease by lease from the
// database's clock. It answers ErrFeaturedCategoryLeaseLost when the lease
// expired or another claim replaced it.
func (database *Database) RenewFeaturedCategoryRun(ctx context.Context, libraryID string, claim FeaturedCategoryLease,
	lease time.Duration) error {
	now := database.featuredNowSQL()
	result, err := database.sql.ExecContext(ctx, database.bind(`UPDATE featured_category_runs SET lease_expires_unix=`+now+`+?
		WHERE library_id=? AND lease_owner=? AND lease_epoch=? AND lease_expires_unix>=`+now),
		int64(lease), libraryID, claim.Owner, claim.Epoch)
	if err != nil {
		return fmt.Errorf("renew featured category run: %w", err)
	}
	if affected, err := result.RowsAffected(); err != nil || affected != 1 {
		return ErrFeaturedCategoryLeaseLost
	}
	return nil
}

// FinishFeaturedCategoryRun releases the lease and records the outcome;
// runError is empty for a success. A fenced (older) claim changes nothing.
func (database *Database) FinishFeaturedCategoryRun(ctx context.Context, libraryID string, claim FeaturedCategoryLease,
	now time.Time, runError string) error {
	outcome := "succeeded"
	if runError != "" {
		outcome = "failed"
		if len(runError) > maxFeaturedRunError {
			runError = runError[:maxFeaturedRunError]
		}
	}
	if _, err := database.sql.ExecContext(ctx, database.bind(`UPDATE featured_category_runs SET lease_owner='',
		lease_expires_unix=0, last_finished_at=?, last_outcome=?, last_error=?
		WHERE library_id=? AND lease_owner=? AND lease_epoch=?`),
		formatTime(now), outcome, runError, libraryID, claim.Owner, claim.Epoch); err != nil {
		return fmt.Errorf("finish featured category run: %w", err)
	}
	return nil
}

// GetFeaturedCategoryStatus reads when the stored calculation ran, whether a
// recalculation holds the lease now, and the last run's outcome.
func (database *Database) GetFeaturedCategoryStatus(ctx context.Context, libraryID string) (FeaturedCategoryStatus, error) {
	if _, err := database.GetLibrary(ctx, libraryID); err != nil {
		return FeaturedCategoryStatus{}, err
	}
	status := FeaturedCategoryStatus{}
	snapshot, err := database.readFeaturedSnapshot(ctx, libraryID, featuredSnapshotCategory(contentcategory.All))
	if err != nil {
		return FeaturedCategoryStatus{}, err
	}
	if snapshot != nil {
		computedAt := snapshot.ComputedAt
		status.ComputedAt = &computedAt
	}
	var started, finished string
	var running int64
	err = database.sql.QueryRowContext(ctx, database.bind(`SELECT CASE WHEN lease_owner<>'' AND lease_expires_unix>`+
		database.featuredNowSQL()+` THEN 1 ELSE 0 END, started_at,
		last_finished_at, last_outcome, last_error FROM featured_category_runs WHERE library_id=?`), libraryID).Scan(
		&running, &started, &finished, &status.LastOutcome, &status.LastError)
	if errors.Is(err, sql.ErrNoRows) {
		return status, nil
	}
	if err != nil {
		return FeaturedCategoryStatus{}, fmt.Errorf("read featured category run: %w", err)
	}
	status.Running = running == 1
	parse := func(value string) *time.Time {
		if parsed, err := parseTime(value); err == nil && value != "" {
			return &parsed
		}
		return nil
	}
	status.LastStartedAt, status.LastFinishedAt = parse(started), parse(finished)
	return status, nil
}

// featuredReadPage is how many rows one page of the recalculation's reads
// takes. Between pages no connection or transaction is held.
var featuredReadPage = 5000

// FeaturedCategoryPace runs between the recalculation's read pages, with no
// connection or transaction held, so a background caller can yield: re-check
// playback and resource pressure and slow down. Its error stops the run. Nil
// does not yield.
type FeaturedCategoryPace func(context.Context) error

// featuredPagedRead reads query in keyset pages. query ends in its WHERE
// clause (no ORDER BY); keys are the selected columns that order and identify
// a row, and scan reads one row and returns its key values. arguments are the
// query's own; the page bounds follow them.
func (database *Database) featuredPagedRead(ctx context.Context, pace FeaturedCategoryPace, query string,
	keys []string, arguments []any, scan func(*sql.Rows) ([]string, error)) error {
	after := make([]any, len(keys))
	for index := range after {
		after[index] = ""
	}
	statement := database.bind(query + ` AND (` + strings.Join(keys, ",") + `) > (` +
		strings.TrimSuffix(strings.Repeat("?,", len(keys)), ",") + `) ORDER BY ` + strings.Join(keys, ",") + ` LIMIT ?`)
	for {
		page := append(append(append([]any{}, arguments...), after...), featuredReadPage)
		rows, err := database.sql.QueryContext(ctx, statement, page...)
		if err != nil {
			return err
		}
		count := 0
		for rows.Next() {
			last, err := scan(rows)
			if err != nil {
				_ = rows.Close()
				return err
			}
			for index, value := range last {
				after[index] = value
			}
			count++
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		_ = rows.Close()
		if count < featuredReadPage {
			return nil
		}
		if pace != nil {
			if err := pace(ctx); err != nil {
				return err
			}
		}
	}
}

// RefreshFeaturedCategories recalculates and stores every content type's
// featured families, and the families of the curation's pins, for one
// library, under claim. It reads the library's tags (with their resolved
// StashDB category and aliases), its scenes with covers and studios, and its
// tag links once, in bounded pages with pace between them, then selects per
// content type in memory. It publishes only
// while claim still holds the lease (ErrFeaturedCategoryLeaseLost otherwise),
// and a snapshot computed from an older catalog generation or an older
// curation never replaces a newer one.
func (database *Database) RefreshFeaturedCategories(ctx context.Context, libraryID string, claim FeaturedCategoryLease,
	pace FeaturedCategoryPace) error {
	if _, err := database.GetLibrary(ctx, libraryID); err != nil {
		return err
	}
	stamp, err := database.CatalogChangeGeneration(ctx)
	if err != nil {
		return err
	}
	linkChanges, err := database.featuredLinkChanges(ctx, libraryID)
	if err != nil {
		return err
	}
	categoryRevision, err := database.contentCategoryRevision(ctx, libraryID)
	if err != nil {
		return err
	}
	curation, err := database.GetFeaturedCategoryCuration(ctx, libraryID)
	if err != nil {
		return err
	}
	tags, tagIDs, err := database.featuredTags(ctx, libraryID, pace)
	if err != nil {
		return err
	}
	scenes, sceneIndex, err := database.featuredScenes(ctx, libraryID, pace)
	if err != nil {
		return err
	}
	tagScenes, tagLinks, err := database.featuredTagScenes(ctx, tagIDs, sceneIndex, pace)
	if err != nil {
		return err
	}
	for _, indexes := range tagScenes {
		for _, index := range indexes {
			scenes[index].TagCount++
		}
	}
	markerCovers, err := database.featuredMarkerCovers(ctx, libraryID, sceneIndex, pace)
	if err != nil {
		return err
	}
	groups := featured.Groups(tags)
	families := [][]string{}
	for _, group := range groups {
		if len(group) > 1 {
			families = append(families, group)
		}
	}
	results := map[string]featuredSnapshotPayload{}
	for index, category := range featuredContentCategories {
		if err := ctx.Err(); err != nil {
			return err
		}
		if index > 0 && pace != nil {
			if err := pace(ctx); err != nil {
				return err
			}
		}
		visible, err := database.featuredVisibleScenes(ctx, libraryID, category, sceneIndex, len(scenes), pace)
		if err != nil {
			return err
		}
		filtered := make(map[string][]int32, len(tagScenes))
		for tagID, indexes := range tagScenes {
			kept := make([]int32, 0, len(indexes))
			for _, index := range indexes {
				if visible == nil || visible[index] {
					kept = append(kept, index)
				}
			}
			filtered[tagID] = kept
		}
		input := (featured.Input{Tags: tags, Groups: groups, Scenes: scenes, TagScenes: filtered,
			MarkerCovers: markerCovers, VisibleScenes: visible, OverlapThreshold: curation.OverlapThreshold}).WithCoverTagRanks()
		payload := featuredSnapshotPayload{Picks: featured.Select(input), Pinned: map[string]featured.Pick{},
			Families: families, ArtworkVersion: featuredArtworkVersion}
		for _, pinnedID := range curation.Pinned {
			if pick, ok := featured.FamilyOf(input, pinnedID); ok {
				payload.Pinned[pinnedID] = pick
			}
		}
		results[featuredSnapshotCategory(category)] = payload
	}
	return database.writeFeaturedSnapshots(ctx, libraryID, claim, results, featuredSnapshot{InputStamp: stamp,
		SceneCount: int64(len(scenes)), TagLinkCount: tagLinks, LinkChanges: linkChanges,
		OverlapThreshold: curation.OverlapThreshold, CurationDigest: curation.digest(),
		CurationRevision: curation.Revision, ContentCategoryRevision: categoryRevision})
}

func (database *Database) writeFeaturedSnapshots(ctx context.Context, libraryID string, claim FeaturedCategoryLease,
	results map[string]featuredSnapshotPayload, meta featuredSnapshot) error {
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin featured category snapshot: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	now := time.Now()
	// Fence the publication: the claim must still hold an unexpired lease by
	// the database's clock. The update locks the run row until commit, so a
	// new claim waits for this publication and cannot interleave with it.
	fence, err := tx.ExecContext(ctx, database.bind(`UPDATE featured_category_runs SET lease_owner=lease_owner
		WHERE library_id=? AND lease_owner=? AND lease_epoch=? AND lease_expires_unix>`+database.featuredNowSQL()),
		libraryID, claim.Owner, claim.Epoch)
	if err != nil {
		return fmt.Errorf("fence featured category snapshot: %w", err)
	}
	if affected, err := fence.RowsAffected(); err != nil || affected != 1 {
		return ErrFeaturedCategoryLeaseLost
	}
	computedAt := formatTime(now)
	for _, category := range featuredContentCategories {
		key := featuredSnapshotCategory(category)
		encoded, err := json.Marshal(results[key])
		if err != nil {
			return err
		}
		written, err := tx.ExecContext(ctx, database.bind(`INSERT INTO featured_category_snapshots
			(library_id, content_category, computed_at, input_stamp, scene_count, tag_link_count, link_changes,
			overlap_threshold, curation_digest, curation_revision, content_category_revision, picks_json)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT (library_id, content_category) DO UPDATE SET computed_at=excluded.computed_at,
			input_stamp=excluded.input_stamp, scene_count=excluded.scene_count, tag_link_count=excluded.tag_link_count,
			link_changes=excluded.link_changes, overlap_threshold=excluded.overlap_threshold,
			curation_digest=excluded.curation_digest, curation_revision=excluded.curation_revision,
			content_category_revision=excluded.content_category_revision, picks_json=excluded.picks_json
			WHERE featured_category_snapshots.input_stamp <= excluded.input_stamp
			AND featured_category_snapshots.curation_revision <= excluded.curation_revision`),
			libraryID, key, computedAt, meta.InputStamp, meta.SceneCount, meta.TagLinkCount, meta.LinkChanges,
			meta.OverlapThreshold, meta.CurationDigest, meta.CurationRevision, meta.ContentCategoryRevision, string(encoded))
		if err != nil {
			return fmt.Errorf("write featured category snapshot: %w", err)
		}
		// The guard refused the row: a newer result is stored. Write nothing
		// and say another run is needed, rather than reporting success.
		if affected, err := written.RowsAffected(); err != nil || affected == 0 {
			return ErrFeaturedCategoryRerunNeeded
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit featured category snapshot: %w", err)
	}
	return nil
}

// featuredTags reads the library's tags with their resolved StashDB category
// and aliases (an active override, else the best unexpired provider claim),
// ordered by name key and ID, and their IDs in database order.
func (database *Database) featuredTags(ctx context.Context, libraryID string,
	pace FeaturedCategoryPace) ([]featured.Tag, []string, error) {
	category, categoryArguments := database.resolvedEntityFieldSQL("catalog_entities", "category")
	aliases, aliasArguments := database.resolvedEntityFieldSQL("catalog_entities", "aliases")
	arguments := append(append(append([]any{}, categoryArguments...), aliasArguments...), libraryID)
	type keyedTag struct {
		key string
		tag featured.Tag
	}
	keyed, ids := []keyedTag{}, []string{}
	err := database.featuredPagedRead(ctx, pace, `SELECT id, name, name_key, `+category+`, `+aliases+`
		FROM catalog_entities WHERE library_id=? AND kind='tag'`, []string{"id"}, arguments,
		func(rows *sql.Rows) ([]string, error) {
			var item keyedTag
			var categoryJSON, aliasesJSON string
			if err := rows.Scan(&item.tag.ID, &item.tag.Name, &item.key, &categoryJSON, &aliasesJSON); err != nil {
				return nil, fmt.Errorf("scan featured category tag: %w", err)
			}
			var value ProviderTagCategory
			if json.Unmarshal([]byte(categoryJSON), &value) == nil {
				item.tag.Category, item.tag.CategoryGroup = value.Name, value.Group
			}
			_ = json.Unmarshal([]byte(aliasesJSON), &item.tag.Aliases)
			keyed = append(keyed, item)
			ids = append(ids, item.tag.ID)
			return []string{item.tag.ID}, nil
		})
	if err != nil {
		return nil, nil, fmt.Errorf("list featured category tags: %w", err)
	}
	slices.SortFunc(keyed, func(a, b keyedTag) int {
		if order := strings.Compare(a.key, b.key); order != 0 {
			return order
		}
		return strings.Compare(a.tag.ID, b.tag.ID)
	})
	tags := make([]featured.Tag, len(keyed))
	for index, item := range keyed {
		tags[index] = item.tag
	}
	return tags, ids, nil
}

// featuredScenes reads the library's counted scenes (merged-away ones left
// out) with their added time, ready cover and studios.
func (database *Database) featuredScenes(ctx context.Context, libraryID string,
	pace FeaturedCategoryPace) ([]featured.Scene, map[string]int32, error) {
	scenes := []featured.Scene{}
	index := map[string]int32{}
	err := database.featuredPagedRead(ctx, pace, `SELECT scene.id, scene.created_at FROM scenes scene
		WHERE scene.library_id=? AND NOT EXISTS (SELECT 1 FROM scene_identity_merges merged WHERE merged.source_scene_id=scene.id)`,
		[]string{"scene.id"}, []any{libraryID}, func(rows *sql.Rows) ([]string, error) {
			var id, createdAt string
			if err := rows.Scan(&id, &createdAt); err != nil {
				return nil, fmt.Errorf("scan featured category scene: %w", err)
			}
			added, _ := parseTime(createdAt)
			index[id] = int32(len(scenes))
			scenes = append(scenes, featured.Scene{ID: id, AddedUnixNano: added.UnixNano()})
			return []string{id}, nil
		})
	if err != nil {
		return nil, nil, fmt.Errorf("list featured category scenes: %w", err)
	}
	// A scene has at most one cover binding, so its ID alone is the page key.
	if err := database.featuredPagedRead(ctx, pace, `SELECT binding.target_id, asset.id,
		COALESCE(asset.checksum,''), binding.recipe_version
		FROM catalog_artwork_bindings binding JOIN generated_assets asset ON asset.id=binding.asset_id AND asset.status='ready'
		WHERE binding.library_id=? AND binding.target_kind='scene' AND binding.role='cover'`,
		[]string{"binding.target_id"}, []any{libraryID}, func(rows *sql.Rows) ([]string, error) {
			var sceneID, assetID, checksum, recipe string
			if err := rows.Scan(&sceneID, &assetID, &checksum, &recipe); err != nil {
				return nil, err
			}
			if position, ok := index[sceneID]; ok {
				scene := &scenes[position]
				scene.CoverAssetID, scene.CoverIdentity = assetID, checksum
				scene.CoverIsFrame = recipe == sceneFrameCoverRecipe
			}
			return []string{sceneID}, nil
		}); err != nil {
		return nil, nil, fmt.Errorf("read featured category covers: %w", err)
	}
	studioIDs := []string{}
	if err := database.featuredPagedRead(ctx, pace, `SELECT id FROM catalog_entities WHERE library_id=? AND kind='studio'`,
		[]string{"id"}, []any{libraryID}, func(rows *sql.Rows) ([]string, error) {
			var id string
			if err := rows.Scan(&id); err != nil {
				return nil, err
			}
			studioIDs = append(studioIDs, id)
			return []string{id}, nil
		}); err != nil {
		return nil, nil, fmt.Errorf("list featured category studios: %w", err)
	}
	if err := database.featuredLinks(ctx, pace, studioIDs, func(studioID, sceneID string) {
		if position, ok := index[sceneID]; ok {
			scenes[position].Studios = append(scenes[position].Studios, studioID)
		}
	}); err != nil {
		return nil, nil, fmt.Errorf("read featured category studios: %w", err)
	}
	return scenes, index, nil
}

// featuredMarkerCovers reads ready marker frames without requesting new artwork.
func (database *Database) featuredMarkerCovers(ctx context.Context, libraryID string,
	sceneIndex map[string]int32, pace FeaturedCategoryPace) (map[string][]featured.MarkerCover, error) {
	result := map[string][]featured.MarkerCover{}
	err := database.featuredPagedRead(ctx, pace, `SELECT tags.tag_id, marker.id, marker.scene_id,
		asset.id, COALESCE(asset.checksum,'')
		FROM catalog_artwork_bindings binding JOIN generated_assets asset ON asset.id=binding.asset_id AND asset.status='ready'
		JOIN scene_markers marker ON marker.id=binding.target_id
		JOIN marker_tags tags ON tags.marker_id=marker.id
		WHERE binding.library_id=? AND binding.target_kind='marker' AND binding.role='marker'`,
		[]string{"tags.tag_id", "marker.id"}, []any{libraryID}, func(rows *sql.Rows) ([]string, error) {
			var tagID, markerID, sceneID string
			var item featured.MarkerCover
			if err := rows.Scan(&tagID, &markerID, &sceneID, &item.AssetID, &item.Identity); err != nil {
				return nil, err
			}
			if position, ok := sceneIndex[sceneID]; ok {
				item.SceneIndex = position
				result[tagID] = append(result[tagID], item)
			}
			return []string{tagID, markerID}, nil
		})
	if err != nil {
		return nil, fmt.Errorf("read featured category marker covers: %w", err)
	}
	return result, nil
}

// featuredEntityBatch is how many entities one link statement names.
const featuredEntityBatch = 1000

// The link pages read the (entity_id, scene_id) index in order. Neither joins
// catalog_entities, which made every page reread and sort a popular tag.
const (
	// featuredTagRestSQL continues one entity after a scene.
	featuredTagRestSQL = `SELECT entity_id, scene_id FROM scene_entity_relationships
		WHERE entity_id=? AND scene_id>? ORDER BY scene_id LIMIT ?`
	// featuredTagLinksSQL starts at the first of several entities.
	featuredTagLinksSQL = `SELECT entity_id, scene_id FROM scene_entity_relationships
		WHERE entity_id=ANY(CAST(? AS text[])) ORDER BY entity_id, scene_id LIMIT ?`
)

// featuredLinks passes every scene link of the entities to apply, by entity
// and scene. ids must be in database order. It paces like featuredPagedRead.
func (database *Database) featuredLinks(ctx context.Context, pace FeaturedCategoryPace, ids []string,
	apply func(entityID, sceneID string)) error {
	positions := make(map[string]int, len(ids))
	for position, id := range ids {
		positions[id] = position
	}
	var entityID, sceneID string
	read := func(statement string, arguments ...any) (int, error) {
		// A cached generic plan would assume average entities and sort popular ones.
		rows, err := database.sql.QueryContext(ctx, database.bind(statement), append([]any{pgx.QueryExecModeExec}, arguments...)...)
		if err != nil {
			return 0, err
		}
		defer func() { _ = rows.Close() }()
		count := 0
		for rows.Next() {
			if err := rows.Scan(&entityID, &sceneID); err != nil {
				return 0, err
			}
			apply(entityID, sceneID)
			count++
		}
		return count, rows.Err()
	}
	// inside: the last page ended within ids[next]. work counts rows and
	// looked-up entities since the last pause.
	next, inside, work := 0, false, 0
	for next < len(ids) {
		if work >= featuredReadPage {
			work = 0
			if pace != nil {
				if err := pace(ctx); err != nil {
					return err
				}
			}
		}
		if inside {
			count, err := read(featuredTagRestSQL, ids[next], sceneID, featuredReadPage)
			if err != nil {
				return err
			}
			work += count
			if count < featuredReadPage {
				next, inside = next+1, false
			}
			continue
		}
		batch := ids[next:min(next+featuredEntityBatch, len(ids))]
		count, err := read(featuredTagLinksSQL, batch, featuredReadPage)
		if err != nil {
			return err
		}
		work += count
		if count == featuredReadPage {
			next, inside = positions[entityID], true
		} else {
			next += len(batch)
			work += len(batch)
		}
	}
	return nil
}

// featuredTagScenes reads every link of the library's tags as scene indexes.
func (database *Database) featuredTagScenes(ctx context.Context, tagIDs []string,
	sceneIndex map[string]int32, pace FeaturedCategoryPace) (map[string][]int32, int64, error) {
	result := map[string][]int32{}
	var links int64
	if err := database.featuredLinks(ctx, pace, tagIDs, func(tagID, sceneID string) {
		links++
		if position, ok := sceneIndex[sceneID]; ok {
			result[tagID] = append(result[tagID], position)
		}
	}); err != nil {
		return nil, 0, fmt.Errorf("list featured category tag links: %w", err)
	}
	return result, links, nil
}

// featuredVisibleScenes marks the scenes the content type keeps; nil for All.
func (database *Database) featuredVisibleScenes(ctx context.Context, libraryID string, category contentcategory.Category,
	sceneIndex map[string]int32, count int, pace FeaturedCategoryPace) ([]bool, error) {
	condition := sceneContentCategorySQL(category, "scene")
	if condition == "" {
		return nil, nil
	}
	visible := make([]bool, count)
	err := database.featuredPagedRead(ctx, pace, `SELECT scene.id FROM scenes scene WHERE scene.library_id=?`+condition,
		[]string{"scene.id"}, []any{libraryID}, func(rows *sql.Rows) ([]string, error) {
			var id string
			if err := rows.Scan(&id); err != nil {
				return nil, err
			}
			if position, ok := sceneIndex[id]; ok {
				visible[position] = true
			}
			return []string{id}, nil
		})
	if err != nil {
		return nil, fmt.Errorf("list featured category visible scenes: %w", err)
	}
	return visible, nil
}

func pickHolds(pick featured.Pick, set map[string]bool) bool {
	if set[pick.TagID] {
		return true
	}
	for _, id := range pick.Members {
		if set[id] {
			return true
		}
	}
	for _, id := range pick.TagIDs {
		if set[id] {
			return true
		}
	}
	return false
}

// ListFeaturedCategories reads the stored calculation for one content type
// and applies the curation: pinned families first in their order (computed
// with the calculation), then the calculated families in order, without any
// family holding a hidden tag (a hide wins over a pin), up to the cap. It
// reads one snapshot row and the curation. Old snapshots also validate their
// saved artwork. A new pin appears after the recalculation its save starts.
func (database *Database) ListFeaturedCategories(ctx context.Context, libraryID string,
	category contentcategory.Category) (FeaturedCategoryList, error) {
	if _, ok := contentcategory.Parse(string(category)); !ok {
		return FeaturedCategoryList{}, fmt.Errorf("%w: featured category content category %q", ErrCatalogEntityInvalid, category)
	}
	curation, err := database.GetFeaturedCategoryCuration(ctx, libraryID)
	if err != nil {
		return FeaturedCategoryList{}, err
	}
	result := FeaturedCategoryList{Items: []FeaturedCategory{}, Limit: curation.Limit,
		OverlapThreshold: curation.OverlapThreshold}
	snapshot, err := database.readFeaturedSnapshot(ctx, libraryID, featuredSnapshotCategory(category))
	if err != nil || snapshot == nil {
		return result, err
	}
	computedAt := snapshot.ComputedAt
	result.ComputedAt = &computedAt
	hidden := map[string]bool{}
	for _, id := range curation.Hidden {
		hidden[id] = true
	}
	used := map[string]bool{}
	var picks []featured.Pick
	add := func(pick featured.Pick, pinned bool) {
		ids := pick.TagIDs
		if len(ids) > featured.MaxPublishedFamilyTags {
			ids = ids[:featured.MaxPublishedFamilyTags]
		}
		result.Items = append(result.Items, FeaturedCategory{TagID: pick.TagID, Name: pick.Name, TagIDs: ids,
			SceneCount: int64(pick.SceneCount), StudioCount: int64(pick.StudioCount), Pinned: pinned})
		picks = append(picks, pick)
		for _, id := range append(slices.Clone(pick.Members), pick.TagIDs...) {
			used[id] = true
		}
		used[pick.TagID] = true
	}
	for _, pinnedID := range curation.Pinned {
		if used[pinnedID] || len(result.Items) == curation.Limit {
			continue
		}
		if pick, ok := snapshot.Pinned[pinnedID]; ok && !pickHolds(pick, hidden) {
			add(pick, true)
		}
	}
	for _, pick := range snapshot.Picks {
		if len(result.Items) == curation.Limit {
			break
		}
		if pickHolds(pick, hidden) || pickHolds(pick, used) {
			continue
		}
		add(pick, false)
	}
	if snapshot.ArtworkVersion < featuredArtworkVersion {
		if err := database.validateLegacyFeaturedCovers(ctx, libraryID, category, picks); err != nil {
			return result, err
		}
	}
	assignFeaturedCovers(result.Items, picks)
	return result, nil
}

// validateLegacyFeaturedCovers checks only the artwork choices already in the
// snapshot. A marker match uses the current tagged frame's checksum; other
// covers need a rare scene tag from the same family.
func (database *Database) validateLegacyFeaturedCovers(ctx context.Context, libraryID string,
	category contentcategory.Category, picks []featured.Pick) error {
	type candidate struct{ scene, asset string }
	var scenes, assets []string
	seen := map[candidate]bool{}
	for index := range picks {
		pick := &picks[index]
		if len(pick.Covers) == 0 && pick.CoverScene != "" && pick.CoverAsset != "" {
			pick.Covers = []featured.Cover{{SceneID: pick.CoverScene, AssetID: pick.CoverAsset}}
		}
		for _, cover := range pick.Covers {
			key := candidate{cover.SceneID, cover.AssetID}
			if !seen[key] {
				scenes, assets = append(scenes, key.scene), append(assets, key.asset)
				seen[key] = true
			}
		}
	}
	if len(scenes) == 0 {
		return nil
	}
	visible := sceneContentCategorySQL(category, "scene") + ` AND NOT EXISTS
		(SELECT 1 FROM scene_identity_merges merged WHERE merged.source_scene_id=scene.id)`
	rows, err := database.sql.QueryContext(ctx, database.bind(`WITH candidates AS (
		SELECT scene.id AS scene_id, asset.id AS asset_id, asset.library_id,
			COALESCE(asset.checksum,'') AS checksum, asset.parameters_json
		FROM unnest(?::varchar[],?::varchar[]) saved(scene_id,asset_id)
		JOIN scenes scene ON scene.id=saved.scene_id
		JOIN generated_assets asset ON asset.id=saved.asset_id AND asset.library_id=scene.library_id
		WHERE scene.library_id=? AND asset.status='ready'`+visible+`
	), candidate_tags AS (
		SELECT DISTINCT candidate.scene_id, link.entity_id AS tag_id FROM candidates candidate
		JOIN scene_entity_relationships link ON link.scene_id=candidate.scene_id
		JOIN catalog_entities tag ON tag.id=link.entity_id AND tag.kind='tag' AND tag.library_id=candidate.library_id
	), tag_counts AS (
		SELECT link.entity_id AS tag_id, COUNT(*) AS scene_count
		FROM (SELECT DISTINCT tag_id FROM candidate_tags) wanted
		JOIN scene_entity_relationships link ON link.entity_id=wanted.tag_id
		JOIN scenes scene ON scene.id=link.scene_id
		WHERE scene.library_id=?`+visible+`
		GROUP BY link.entity_id
	), ranked_tags AS (
		SELECT candidate.scene_id, candidate.tag_id, ROW_NUMBER() OVER (
			PARTITION BY candidate.scene_id ORDER BY counts.scene_count, candidate.tag_id COLLATE "C"
		) AS rank
		FROM candidate_tags candidate JOIN tag_counts counts ON counts.tag_id=candidate.tag_id
	), rare_tags AS (
		SELECT scene_id, string_agg(tag_id, ',') AS tags FROM ranked_tags WHERE rank<=? GROUP BY scene_id
	)
	SELECT candidate.scene_id, candidate.asset_id, candidate.checksum,
		COALESCE(rare.tags,''), COALESCE(markers.tags,''),
		COALESCE(cover.recipe_version, candidate.parameters_json::jsonb->>'recipeVersion','')=?
	FROM candidates candidate
	LEFT JOIN rare_tags rare ON rare.scene_id=candidate.scene_id
	LEFT JOIN catalog_artwork_bindings cover ON cover.library_id=candidate.library_id AND cover.target_id=candidate.scene_id
		AND cover.target_kind='scene' AND cover.role='cover' AND cover.asset_id=candidate.asset_id
	LEFT JOIN LATERAL (
		SELECT string_agg(DISTINCT tag.tag_id, ',') AS tags FROM scene_markers marker
		JOIN marker_tags tag ON tag.marker_id=marker.id
		JOIN catalog_artwork_bindings binding ON binding.library_id=candidate.library_id AND binding.target_id=marker.id
			AND binding.target_kind='marker' AND binding.role='marker'
		JOIN generated_assets frame ON frame.id=binding.asset_id AND frame.status='ready'
		WHERE marker.scene_id=candidate.scene_id AND (frame.id=candidate.asset_id OR
			(candidate.checksum<>'' AND frame.checksum=candidate.checksum))
	) markers ON TRUE`), scenes, assets, libraryID, libraryID, featured.SceneCoverTagLimit, sceneFrameCoverRecipe)
	if err != nil {
		return fmt.Errorf("validate saved featured artwork: %w", err)
	}
	defer rows.Close()
	type artwork struct {
		checksum      string
		rare, markers []string
		frame         bool
	}
	valid := make(map[candidate]artwork, len(assets))
	for rows.Next() {
		var key candidate
		var image artwork
		var rare, markers string
		if err := rows.Scan(&key.scene, &key.asset, &image.checksum, &rare, &markers, &image.frame); err != nil {
			return fmt.Errorf("read saved featured artwork: %w", err)
		}
		image.rare, image.markers = strings.Split(rare, ","), strings.Split(markers, ",")
		valid[key] = image
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate saved featured artwork: %w", err)
	}
	for index := range picks {
		pick := &picks[index]
		matches := func(tags []string) bool {
			return slices.ContainsFunc(tags, func(tag string) bool {
				return tag != "" && (tag == pick.TagID || slices.Contains(pick.TagIDs, tag) || slices.Contains(pick.Members, tag))
			})
		}
		kept := pick.Covers[:0]
		for _, cover := range pick.Covers {
			image, ok := valid[candidate{cover.SceneID, cover.AssetID}]
			if !ok {
				continue
			}
			cover.Identity = image.checksum
			cover.Marker = matches(image.markers)
			cover.Frame = !cover.Marker && image.frame
			if cover.Marker || matches(image.rare) {
				kept = append(kept, cover)
			}
		}
		pick.Covers = kept
	}
	return nil
}

// assignFeaturedCovers reserves tagged marker images first, then selected
// scene covers, then automatic frames, in tile order within each pass. Repeated images yield to the
// next cached choice, or the tile keeps its artwork-free presentation.
func assignFeaturedCovers(items []FeaturedCategory, picks []featured.Pick) {
	used := map[string]bool{}
	for _, kind := range []struct{ marker, frame bool }{{marker: true}, {}, {frame: true}} {
		for index, pick := range picks {
			tile := &items[index]
			if tile.CoverAssetID != "" {
				continue
			}
			for _, cover := range pick.Covers {
				if cover.Marker != kind.marker || cover.Frame != kind.frame || used[cover.Key()] {
					continue
				}
				used[cover.Key()] = true
				tile.CoverSceneID, tile.CoverAssetID = cover.SceneID, cover.AssetID
				break
			}
		}
	}
}

// FeaturedCategoryTagIDs resolves a featured link to its family's member
// tags, for the scene list's featuredCategory filter. A link names any member
// (a content type's snapshot can pick another member to name the tile, and a
// recalculation can change it), so it resolves through membership: the
// stored families (the same for every content type), then every content
// type's picks and pins. A tag in no stored family is its own family.
func (database *Database) FeaturedCategoryTagIDs(ctx context.Context, libraryID, tagID string) ([]string, error) {
	for _, category := range featuredContentCategories {
		snapshot, err := database.readFeaturedSnapshot(ctx, libraryID, featuredSnapshotCategory(category))
		if err != nil {
			return nil, err
		}
		if snapshot == nil {
			continue
		}
		for _, family := range snapshot.Families {
			if slices.Contains(family, tagID) {
				return slices.Clone(family), nil
			}
		}
		candidates := append([]featured.Pick{}, snapshot.Picks...)
		for _, pick := range snapshot.Pinned {
			candidates = append(candidates, pick)
		}
		for _, pick := range candidates {
			if pick.TagID == tagID || slices.Contains(pick.Members, tagID) {
				return slices.Clone(pick.Members), nil
			}
		}
	}
	return []string{tagID}, nil
}

// clearFeaturedCategoryStateTx drops every library's derived featured state,
// so each library is due again: an installation restore replaces the catalog
// the snapshots were computed from.
func clearFeaturedCategoryStateTx(ctx context.Context, tx *sql.Tx) error {
	for _, table := range []string{"featured_category_snapshots", "featured_category_runs", "featured_category_changes"} {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+table); err != nil {
			return fmt.Errorf("clear %s: %w", table, err)
		}
	}
	return nil
}

// ListFeaturedCategoryLibraries lists the libraries the scheduler checks.
func (database *Database) ListFeaturedCategoryLibraries(ctx context.Context) ([]string, error) {
	return scanStrings(database.sql.QueryContext(ctx, `SELECT id FROM libraries ORDER BY id`))
}
