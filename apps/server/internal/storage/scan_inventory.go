package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

type DiscoveredFile struct {
	ScanID       string
	LibraryID    string
	SourceID     string
	RelativePath string
	Size         int64
	ModifiedAt   time.Time
	ObservedAt   time.Time
	// Unchanged marks a file whose stored location and inventory rows already
	// match it (FileLocation.ScanRecordCurrent). Its rows are not rewritten; the
	// scan records it as present instead.
	Unchanged bool
}

type MigrationFileInventory struct {
	ID           string
	LibraryID    string
	SourceID     string
	RelativePath string
	BlobID       string
	Size         int64
	ModifiedAt   time.Time
	ObservedAt   time.Time
	Available    bool
	Verified     bool
	Inspection   MediaInspection
}

type ScanInventoryPage struct {
	Items   []MigrationFileInventory
	HasMore bool
}

// ScanResume is a canceled scan whose walk already finished. Verified files are
// claimed by the new scan. Unverified files stay on their previous scan until they
// are hashed. UnverifiedScanIDs includes earlier canceled scans so a resumed scan
// that is canceled again does not leave those files behind.
type ScanResume struct {
	PriorScanID       string
	VerifiedFiles     int64
	UnverifiedScanIDs []string
}

func (database *Database) CommitDiscoveredFiles(ctx context.Context, files []DiscoveredFile) error {
	if len(files) == 0 {
		return nil
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin discovered file batch: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	changed := make([]DiscoveredFile, 0, len(files))
	unchanged := make([]DiscoveredFile, 0)
	for _, file := range files {
		if file.Unchanged {
			unchanged = append(unchanged, file)
		} else {
			changed = append(changed, file)
		}
	}
	if len(changed) > 0 {
		statement, err := tx.PrepareContext(ctx, database.bind(database.discoveredFileUpsertStatement()))
		if err != nil {
			return fmt.Errorf("prepare discovered file batch: %w", err)
		}
		defer statement.Close()
		for _, file := range changed {
			arguments, argumentErr := discoveredFileArguments(file)
			if argumentErr != nil {
				return argumentErr
			}
			if _, execErr := statement.ExecContext(ctx, arguments...); execErr != nil {
				return fmt.Errorf("upsert discovered file: %w", execErr)
			}
		}
	}
	if err := database.recordScanPresenceTx(ctx, tx, unchanged); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit discovered file batch: %w", err)
	}
	return nil
}

func (database *Database) upsertDiscoveredFileTx(ctx context.Context, tx *sql.Tx, file DiscoveredFile) error {
	arguments, err := discoveredFileArguments(file)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, database.bind(database.discoveredFileUpsertStatement()), arguments...); err != nil {
		return fmt.Errorf("upsert discovered file: %w", err)
	}
	return nil
}

func discoveredFileArguments(file DiscoveredFile) ([]any, error) {
	id, err := newUUID()
	if err != nil {
		return nil, fmt.Errorf("create discovered file identifier: %w", err)
	}
	now := file.ObservedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}
	return []any{id, file.LibraryID, file.SourceID, file.RelativePath, hashLocator(file.RelativePath), file.Size,
		formatTime(file.ModifiedAt), formatTime(now), file.ScanID, formatTime(now), formatTime(now)}, nil
}

func (database *Database) discoveredFileUpsertStatement() string {
	statement := `INSERT INTO scan_inventory_entries
		(id,library_id,source_id,relative_path,path_hash,size_bytes,modified_at,observed_at,last_scan_id,
		available,missing_at,blob_id,verified_at,created_at,updated_at)
		VALUES (?,?,?,?,?,?,?,?,?,TRUE,NULL,NULL,NULL,?,?)
		ON CONFLICT (source_id,path_hash) DO UPDATE SET
		relative_path=excluded.relative_path,size_bytes=excluded.size_bytes,modified_at=excluded.modified_at,
		observed_at=excluded.observed_at,last_scan_id=excluded.last_scan_id,available=TRUE,missing_at=NULL,
		blob_id=CASE WHEN scan_inventory_entries.size_bytes=excluded.size_bytes AND
			scan_inventory_entries.modified_at=excluded.modified_at THEN scan_inventory_entries.blob_id ELSE NULL END,
		verified_at=CASE WHEN scan_inventory_entries.size_bytes=excluded.size_bytes AND
			scan_inventory_entries.modified_at=excluded.modified_at THEN scan_inventory_entries.verified_at ELSE NULL END,
		updated_at=excluded.updated_at`
	return statement
}

func (database *Database) FindMigrationFileInventory(ctx context.Context, libraryID string,
	lookups []FileLocationLookup) ([]MigrationFileInventory, error) {
	const batchSize = 2000
	result := make([]MigrationFileInventory, 0, len(lookups))
	for start := 0; start < len(lookups); start += batchSize {
		end := min(start+batchSize, len(lookups))
		found, err := database.findMigrationFileInventoryBatch(ctx, libraryID, lookups[start:end])
		if err != nil {
			return nil, err
		}
		result = append(result, found...)
	}
	sort.Slice(result, func(left, right int) bool {
		if result[left].SourceID != result[right].SourceID {
			return result[left].SourceID < result[right].SourceID
		}
		if result[left].RelativePath != result[right].RelativePath {
			return result[left].RelativePath < result[right].RelativePath
		}
		return result[left].ID < result[right].ID
	})
	return result, nil
}

func (database *Database) findMigrationFileInventoryBatch(ctx context.Context, libraryID string,
	lookups []FileLocationLookup) ([]MigrationFileInventory, error) {
	if len(lookups) == 0 {
		return []MigrationFileInventory{}, nil
	}
	inventoryClauses := make([]string, 0, len(lookups))
	locationClauses := make([]string, 0, len(lookups))
	arguments := make([]any, 0, len(lookups)*4+2)
	arguments = append(arguments, libraryID)
	for _, lookup := range lookups {
		inventoryClauses = append(inventoryClauses, "(si.source_id=? AND si.path_hash=?)")
		arguments = append(arguments, lookup.SourceID, hashLocator(lookup.RelativePath))
	}
	arguments = append(arguments, libraryID)
	for _, lookup := range lookups {
		locationClauses = append(locationClauses, "(fl.source_id=? AND fl.path_hash=?)")
		arguments = append(arguments, lookup.SourceID, hashLocator(lookup.RelativePath))
	}
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT si.id,si.library_id,si.source_id,
		si.relative_path,COALESCE(si.blob_id,''),si.size_bytes,si.modified_at,si.observed_at,si.available,
		(si.blob_id IS NOT NULL),si.path_hash,
		fl.id,fl.blob_id,fl.size_bytes,fl.modified_at,fl.observed_at,fl.available,
		mi.container,mi.duration_ms,mi.video_codec,mi.width,mi.height,mi.audio_streams_json
		FROM scan_inventory_entries si
		LEFT JOIN file_locations fl ON fl.library_id=si.library_id AND fl.source_id=si.source_id
			AND fl.path_hash=si.path_hash
		LEFT JOIN media_inspections mi ON mi.blob_id=fl.blob_id
		WHERE si.library_id=? AND (`+strings.Join(inventoryClauses, " OR ")+`)
		UNION ALL
		SELECT fl.id,fl.library_id,fl.source_id,fl.relative_path,COALESCE(fl.blob_id,''),fl.size_bytes,
		fl.modified_at,fl.observed_at,fl.available,(fl.blob_id IS NOT NULL),fl.path_hash,
		fl.id,fl.blob_id,fl.size_bytes,fl.modified_at,fl.observed_at,fl.available,
		mi.container,mi.duration_ms,mi.video_codec,mi.width,mi.height,mi.audio_streams_json
		FROM file_locations fl
		LEFT JOIN scan_inventory_entries si ON si.library_id=fl.library_id AND si.source_id=fl.source_id
			AND si.path_hash=fl.path_hash
		LEFT JOIN media_inspections mi ON mi.blob_id=fl.blob_id
		WHERE fl.library_id=? AND (`+strings.Join(locationClauses, " OR ")+`) AND si.id IS NULL`), arguments...)
	if err != nil {
		return nil, fmt.Errorf("find discovered migration file inventory: %w", err)
	}
	defer rows.Close()
	result := make([]MigrationFileInventory, 0, len(lookups))
	for rows.Next() {
		var item MigrationFileInventory
		var modifiedAt, observedAt, pathHash string
		var locationID, locationBlobID, locationModifiedAt, locationObservedAt sql.NullString
		var locationSize sql.NullInt64
		var locationAvailable sql.NullBool
		var container, videoCodec, audioJSON sql.NullString
		var durationMS, width, height sql.NullInt64
		if err := rows.Scan(&item.ID, &item.LibraryID, &item.SourceID, &item.RelativePath, &item.BlobID,
			&item.Size, &modifiedAt, &observedAt, &item.Available, &item.Verified, &pathHash,
			&locationID, &locationBlobID, &locationSize, &locationModifiedAt, &locationObservedAt,
			&locationAvailable, &container, &durationMS, &videoCodec, &width, &height, &audioJSON); err != nil {
			return nil, fmt.Errorf("scan discovered migration file inventory: %w", err)
		}
		item.ModifiedAt, err = parseTime(modifiedAt)
		if err != nil {
			return nil, fmt.Errorf("parse migration inventory modified time: %w", err)
		}
		item.ObservedAt, err = parseTime(observedAt)
		if err != nil {
			return nil, fmt.Errorf("parse migration inventory observed time: %w", err)
		}
		locationTime, locationTimeErr := parseOptionalTime(locationModifiedAt)
		if locationTimeErr != nil {
			return nil, fmt.Errorf("parse verified migration inventory modified time: %w", locationTimeErr)
		}
		currentVerified := locationID.Valid && locationBlobID.Valid && locationAvailable.Bool && item.Available &&
			locationSize.Int64 == item.Size && locationTime != nil && locationTime.Equal(item.ModifiedAt)
		if currentVerified {
			item.ID = locationID.String
			item.BlobID = locationBlobID.String
			item.Verified = true
			if parsed, parseErr := parseOptionalTime(locationObservedAt); parseErr != nil {
				return nil, fmt.Errorf("parse verified migration inventory observed time: %w", parseErr)
			} else if parsed != nil {
				item.ObservedAt = *parsed
			}
			item.Inspection = MediaInspection{Container: container.String, DurationMS: durationMS.Int64,
				VideoCodec: videoCodec.String, Width: width.Int64, Height: height.Int64, Audio: []AudioStream{}}
			if audioJSON.Valid && audioJSON.String != "" {
				if err := json.Unmarshal([]byte(audioJSON.String), &item.Inspection.Audio); err != nil {
					return nil, fmt.Errorf("decode migration inventory audio streams: %w", err)
				}
			}
		} else {
			item.BlobID = ""
			item.Verified = false
		}
		result = append(result, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate discovered migration file inventory: %w", err)
	}
	return result, nil
}

func (database *Database) PrepareCancelledScanResume(ctx context.Context, libraryID, sourceID, newScanID string) (ScanResume, error) {
	// Skipped paths have no verification backlog. Walk again to pick up
	// placeholders that acquired content since the cancelled scan.
	var priorScanID string
	var phase ScanPhase
	var skippedEmpty bool
	err := database.sql.QueryRowContext(ctx, database.bind(`SELECT id, phase,
		EXISTS (SELECT 1 FROM scan_source_errors WHERE scan_id=scan_jobs.id AND code=?)
		FROM scan_jobs WHERE library_id=? AND status=? AND source_id=? AND id<>?
		ORDER BY completed_at DESC LIMIT 1`), emptyFileWarningKey, libraryID, ScanJobCancelled, sourceID, newScanID).
		Scan(&priorScanID, &phase, &skippedEmpty)
	if errors.Is(err, sql.ErrNoRows) {
		return ScanResume{}, nil
	}
	if err != nil {
		return ScanResume{}, fmt.Errorf("find canceled scan to resume: %w", err)
	}
	if skippedEmpty || (phase != ScanPhaseVerifying && phase != ScanPhaseReconciling) {
		return ScanResume{}, nil
	}
	var inventoryCount int64
	if err := database.sql.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM scan_inventory_entries WHERE last_scan_id=?`),
		priorScanID).Scan(&inventoryCount); err != nil {
		return ScanResume{}, fmt.Errorf("count canceled scan inventory: %w", err)
	}
	if inventoryCount == 0 {
		// A canceled scan of an unchanged library may have recorded its whole
		// inventory as presence rather than stamping rows.
		if inventoryCount, err = database.scanPresenceCount(ctx, priorScanID); err != nil {
			return ScanResume{}, err
		}
	}
	if inventoryCount == 0 {
		return ScanResume{}, nil
	}
	unverifiedScanIDs, err := database.cancelledVerificationScanIDs(ctx, libraryID, sourceID)
	if err != nil {
		return ScanResume{}, err
	}
	if len(unverifiedScanIDs) == 0 {
		unverifiedScanIDs = []string{priorScanID}
	}
	transaction, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return ScanResume{}, fmt.Errorf("begin canceled scan resume: %w", err)
	}
	defer func() { _ = transaction.Rollback() }()
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(unverifiedScanIDs)), ",")
	var verified int64
	if err := transaction.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM scan_inventory_entries
		WHERE last_scan_id IN (`+placeholders+`) AND blob_id IS NOT NULL AND verified_at IS NOT NULL`),
		appendStringArguments(unverifiedScanIDs)...).Scan(&verified); err != nil {
		return ScanResume{}, fmt.Errorf("count verified canceled scan inventory: %w", err)
	}
	now := formatTime(time.Now().UTC())
	if _, err := transaction.ExecContext(ctx, database.bind(`UPDATE scan_inventory_entries SET last_scan_id=?,updated_at=?
		WHERE last_scan_id IN (`+placeholders+`) AND blob_id IS NOT NULL AND verified_at IS NOT NULL`),
		append([]any{newScanID, now}, appendStringArguments(unverifiedScanIDs)...)...); err != nil {
		return ScanResume{}, fmt.Errorf("claim verified scan inventory: %w", err)
	}
	if _, err := transaction.ExecContext(ctx, database.bind(`UPDATE file_locations SET last_scan_id=?
		WHERE library_id=? AND last_scan_id IN (`+placeholders+`) AND EXISTS (
			SELECT 1 FROM scan_inventory_entries si WHERE si.library_id=file_locations.library_id
			AND si.source_id=file_locations.source_id AND si.path_hash=file_locations.path_hash
			AND si.last_scan_id=? AND si.blob_id IS NOT NULL AND si.verified_at IS NOT NULL)`),
		append([]any{newScanID, libraryID}, append(appendStringArguments(unverifiedScanIDs), newScanID)...)...); err != nil {
		return ScanResume{}, fmt.Errorf("claim verified file locations: %w", err)
	}
	if _, err := transaction.ExecContext(ctx, database.bind(`UPDATE timed_action_locations SET last_scan_id=?,updated_at=?
		WHERE library_id=? AND last_scan_id IN (`+placeholders+`) AND EXISTS (
			SELECT 1 FROM scan_inventory_entries si WHERE si.library_id=timed_action_locations.library_id
			AND si.source_id=timed_action_locations.source_id AND si.path_hash=timed_action_locations.path_hash
			AND si.last_scan_id=? AND si.blob_id IS NOT NULL AND si.verified_at IS NOT NULL)`),
		append([]any{newScanID, now, libraryID}, append(appendStringArguments(unverifiedScanIDs), newScanID)...)...); err != nil {
		return ScanResume{}, fmt.Errorf("claim verified timed-action locations: %w", err)
	}
	carried, err := database.carryScanPresenceTx(ctx, transaction, newScanID, unverifiedScanIDs)
	if err != nil {
		return ScanResume{}, err
	}
	verified += carried
	if err := transaction.Commit(); err != nil {
		return ScanResume{}, fmt.Errorf("commit canceled scan resume: %w", err)
	}
	return ScanResume{PriorScanID: priorScanID, VerifiedFiles: verified, UnverifiedScanIDs: unverifiedScanIDs}, nil
}

func (database *Database) cancelledVerificationScanIDs(ctx context.Context, libraryID, sourceID string) ([]string, error) {
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT id FROM scan_jobs
		WHERE library_id=? AND status=? AND source_id=? AND phase IN (?, ?)
		ORDER BY completed_at ASC, id ASC`), libraryID, ScanJobCancelled, sourceID,
		ScanPhaseVerifying, ScanPhaseReconciling)
	if err != nil {
		return nil, fmt.Errorf("list canceled scans to resume: %w", err)
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan canceled scan to resume: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate canceled scans to resume: %w", err)
	}
	return ids, nil
}

func (database *Database) ListUnverifiedScanInventory(ctx context.Context, scanID, afterID string, limit int) (ScanInventoryPage, error) {
	if limit < 1 || limit > 1000 {
		return ScanInventoryPage{}, fmt.Errorf("list unverified scan inventory: invalid limit")
	}
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT id,library_id,source_id,relative_path,
		COALESCE(blob_id,''),size_bytes,modified_at,observed_at,available,(blob_id IS NOT NULL)
		FROM scan_inventory_entries WHERE last_scan_id=? AND available=? AND (blob_id IS NULL OR verified_at IS NULL) AND id>?
		ORDER BY id LIMIT ?`), scanID, true, afterID, limit+1)
	if err != nil {
		return ScanInventoryPage{}, fmt.Errorf("list unverified scan inventory: %w", err)
	}
	defer rows.Close()
	return readScanInventoryPage(rows, limit)
}

func (database *Database) ListScanInventoryFiles(ctx context.Context, scanID, afterID string, limit int) (ScanInventoryPage, error) {
	if limit < 1 || limit > 1000 {
		return ScanInventoryPage{}, fmt.Errorf("list scan inventory: invalid limit")
	}
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT id,library_id,source_id,relative_path,
		COALESCE(blob_id,''),size_bytes,modified_at,observed_at,available,(blob_id IS NOT NULL)
		FROM scan_inventory_entries WHERE last_scan_id=? AND id>? ORDER BY id LIMIT ?`), scanID, afterID, limit+1)
	if err != nil {
		return ScanInventoryPage{}, fmt.Errorf("list scan inventory: %w", err)
	}
	defer rows.Close()
	return readScanInventoryPage(rows, limit)
}

func readScanInventoryPage(rows *sql.Rows, limit int) (ScanInventoryPage, error) {
	page := ScanInventoryPage{Items: []MigrationFileInventory{}}
	for rows.Next() {
		var item MigrationFileInventory
		var modifiedAt, observedAt string
		if err := rows.Scan(&item.ID, &item.LibraryID, &item.SourceID, &item.RelativePath, &item.BlobID,
			&item.Size, &modifiedAt, &observedAt, &item.Available, &item.Verified); err != nil {
			return ScanInventoryPage{}, fmt.Errorf("scan scan inventory: %w", err)
		}
		var err error
		item.ModifiedAt, err = parseTime(modifiedAt)
		if err != nil {
			return ScanInventoryPage{}, fmt.Errorf("parse scan inventory modified time: %w", err)
		}
		item.ObservedAt, err = parseTime(observedAt)
		if err != nil {
			return ScanInventoryPage{}, fmt.Errorf("parse scan inventory observed time: %w", err)
		}
		page.Items = append(page.Items, item)
	}
	if err := rows.Err(); err != nil {
		return ScanInventoryPage{}, fmt.Errorf("iterate scan inventory: %w", err)
	}
	if len(page.Items) > limit {
		page.HasMore = true
		page.Items = page.Items[:limit]
	}
	return page, nil
}

func (database *Database) upsertVerifiedInventoryTx(ctx context.Context, tx *sql.Tx, file ObservedFile, blobID string) error {
	result, err := tx.ExecContext(ctx, database.bind(`UPDATE scan_inventory_entries SET blob_id=?,verified_at=?,updated_at=?
		WHERE source_id=? AND path_hash=?`), blobID, formatTime(file.ObservedAt), formatTime(file.ObservedAt),
		file.SourceID, hashLocator(file.RelativePath))
	if err != nil {
		return fmt.Errorf("attach verified inventory identity: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("inspect verified inventory update: %w", err)
	}
	if changed != 0 {
		return nil
	}
	discovered := DiscoveredFile{ScanID: file.ScanID, LibraryID: file.LibraryID, SourceID: file.SourceID,
		RelativePath: file.RelativePath, Size: file.Size, ModifiedAt: file.ModifiedAt, ObservedAt: file.ObservedAt}
	if err := database.upsertDiscoveredFileTx(ctx, tx, discovered); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, database.bind(`UPDATE scan_inventory_entries SET blob_id=?,verified_at=?,updated_at=?
		WHERE source_id=? AND path_hash=?`), blobID, formatTime(file.ObservedAt), formatTime(file.ObservedAt),
		file.SourceID, hashLocator(file.RelativePath)); err != nil {
		return fmt.Errorf("attach newly verified inventory identity: %w", err)
	}
	return nil
}

// ScanVerificationTotals returns durable inventory for exactly the roots the
// scanner admitted. Unchanged rows need not have the current scan's ID.
func (database *Database) ScanVerificationTotals(ctx context.Context, libraryID string, sources []string) (ScanVerification, error) {
	var totals ScanVerification
	if len(sources) == 0 {
		return totals, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(sources)), ",")
	err := database.sql.QueryRowContext(ctx, database.bind(`SELECT COUNT(*),
		COUNT(*) FILTER (WHERE verified_at IS NOT NULL AND blob_id IS NOT NULL),
		COALESCE(SUM(size_bytes) FILTER (WHERE verified_at IS NULL OR blob_id IS NULL),0)
		FROM scan_inventory_entries WHERE available AND size_bytes>0 AND library_id=? AND source_id IN (`+placeholders+`)`),
		append([]any{libraryID}, appendStringArguments(sources)...)...).Scan(&totals.KnownFiles, &totals.VerifiedFiles, &totals.RemainingBytes)
	if err != nil {
		return totals, fmt.Errorf("summarize scan inventory: %w", err)
	}
	return totals, nil
}
