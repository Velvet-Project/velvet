package storage

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/Velvet-Project/velvet-server/internal/hardwarestall"
)

// The GPU quarantine list: files a GPU failed on with a strong decode error,
// kept off every GPU until an administrator allows them again. The system adds them
// (hardwarestall.Quarantine writes through here); only decisions are made
// by people, and each is audited in the same transaction.

// ErrGPUQuarantineInvalid rejects a decision that names no file, too many,
// or an unknown decision.
var ErrGPUQuarantineInvalid = errors.New("invalid GPU quarantine decision")

// GPUQuarantineDecisionLimit bounds the files one decision names.
const GPUQuarantineDecisionLimit = 100

// GPUQuarantineListLimit bounds the files one page returns, and
// GPUQuarantineDefaultPage is a page's size when none is asked for.
const (
	GPUQuarantineListLimit   = 500
	GPUQuarantineDefaultPage = 100
)

// GPUQuarantinePage asks for one page of the list: Decision, when set,
// keeps only pending, keep_cpu or gpu_failing files; Cursor continues after
// the page that returned it.
type GPUQuarantinePage struct {
	Decision, Cursor string
	Limit            int
}

// gpuQuarantineRankSQL orders the list by decision: awaiting review first,
// then files of a GPU that was failing, then files kept on the CPU.
const gpuQuarantineRankSQL = `(CASE q.decision WHEN 'pending' THEN 0 WHEN 'gpu_failing' THEN 1 ELSE 2 END)`

func gpuQuarantineRank(decision string) int64 {
	switch decision {
	case hardwarestall.DecisionPending:
		return 0
	case hardwarestall.DecisionGPUFailing:
		return 1
	}
	return 2
}

// encodeGPUQuarantineCursor is the opaque position after entry: its rank,
// latest stall and blob, the list's order.
func encodeGPUQuarantineCursor(entry GPUQuarantineEntry) string {
	value := fmt.Sprintf("%d:%d:%s", gpuQuarantineRank(entry.Decision), entry.LastStalledAt.UnixMilli(), entry.BlobID)
	return base64.RawURLEncoding.EncodeToString([]byte(value))
}

func decodeGPUQuarantineCursor(cursor string) (rank, lastMS int64, blob string, err error) {
	raw, decodeErr := base64.RawURLEncoding.DecodeString(cursor)
	parts := strings.SplitN(string(raw), ":", 3)
	if decodeErr != nil || len(parts) != 3 || parts[2] == "" || len(parts[2]) > 36 {
		return 0, 0, "", ErrGPUQuarantineInvalid
	}
	rank, rankErr := strconv.ParseInt(parts[0], 10, 64)
	lastMS, lastErr := strconv.ParseInt(parts[1], 10, 64)
	if rankErr != nil || lastErr != nil || rank < 0 || rank > 2 {
		return 0, 0, "", ErrGPUQuarantineInvalid
	}
	return rank, lastMS, parts[2], nil
}

// GPUQuarantineEntry is one quarantined file, with what an administrator
// needs to recognize it.
type GPUQuarantineEntry struct {
	BlobID string
	// SceneID, SceneTitle and LibraryID name a scene the file belongs to,
	// empty when none does; FileName is the base name of one of its
	// locations, empty when none is known.
	SceneID, SceneTitle, LibraryID, FileName string
	Media                                    hardwarestall.Media
	SourceClass                              string
	// Operation, Device, Trigger and Source are the latest stall's.
	Operation, Device, Trigger, Source string
	FirstStalledAt, LastStalledAt      time.Time
	Stalls                             int64
	Decision                           string
	DecidedAt                          *time.Time
}

const gpuQuarantineTableSQL = `CREATE TABLE IF NOT EXISTS gpu_file_quarantine (
	blob_id VARCHAR(36) PRIMARY KEY REFERENCES media_blobs(id) ON DELETE CASCADE,
	codec VARCHAR(32) NOT NULL DEFAULT '',
	width BIGINT NOT NULL DEFAULT 0,
	height BIGINT NOT NULL DEFAULT 0,
	bit_depth INTEGER NOT NULL DEFAULT 0,
	vr BOOLEAN NOT NULL DEFAULT FALSE,
	operation VARCHAR(64) NOT NULL,
	device VARCHAR(256) NOT NULL,
	stall_trigger VARCHAR(64) NOT NULL DEFAULT '',
	stall_source VARCHAR(32) NOT NULL DEFAULT '',
	first_stalled_at_ms BIGINT NOT NULL,
	last_stalled_at_ms BIGINT NOT NULL,
	stall_count BIGINT NOT NULL DEFAULT 1,
	decision VARCHAR(16) NOT NULL DEFAULT 'pending'
		CONSTRAINT gpu_file_quarantine_decision_check ` + gpuQuarantineDecisionCheckSQL + `,
	decided_at_ms BIGINT,
	-- A gpu_failing file gets one automatic retry once its device recovers.
	auto_retried BOOLEAN NOT NULL DEFAULT FALSE,
	auto_retried_at_ms BIGINT,
	-- revision orders a file's stalls and decisions (hardwarestall.Quarantine):
	-- a change older than it never overrides it.
	revision BIGINT NOT NULL DEFAULT 0,
	updated_at_ms BIGINT NOT NULL
)`

// The table's auto_retried and auto_retried_at_ms columns belonged to an
// automatic retry of "GPU was failing" files that was removed before release
// (every file waits for an administrator). They stay, unused:
// nothing reads or writes them, and dropping them is not worth a migration.

// The list reads the files kept off the GPU by decision, newest stall
// first, a page at a time (the decision filter and the keyset cursor).
const gpuQuarantineListIndexSQL = `CREATE INDEX IF NOT EXISTS gpu_file_quarantine_paging_idx
	ON gpu_file_quarantine (decision, last_stalled_at_ms DESC, blob_id) WHERE decision <> 'allow_gpu'`

// gpuQuarantineDecisionCheckSQL is the decision constraint the table was
// created with since its first release.
const gpuQuarantineDecisionCheckSQL = `CHECK (decision IN ('pending', 'keep_cpu', 'gpu_failing', 'allow_gpu'))`

// repairGPUFileQuarantine brings a development database that applied
// migrationGPUFileQuarantine before it changed (never
// released) to the table that migration now creates: the revision and
// auto-retry columns, the gpu_failing decision, and the paging index in
// place of the first list index. Each step checks first, so on a database
// the current migration created it changes nothing.
func repairGPUFileQuarantine(ctx context.Context, database *Database, transaction *sql.Tx) error {
	for _, column := range []struct{ name, definition string }{
		{"revision", "BIGINT NOT NULL DEFAULT 0"},
		{"auto_retried", "BOOLEAN NOT NULL DEFAULT FALSE"},
		{"auto_retried_at_ms", "BIGINT"},
	} {
		if err := database.addColumnIfMissing(ctx, transaction, "gpu_file_quarantine", column.name,
			column.definition); err != nil {
			return err
		}
	}
	var definition string
	err := transaction.QueryRowContext(ctx, `SELECT pg_get_constraintdef(oid) FROM pg_constraint
		WHERE conrelid = 'gpu_file_quarantine'::regclass AND conname = 'gpu_file_quarantine_decision_check'`).
		Scan(&definition)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("read the GPU quarantine decision constraint: %w", err)
	}
	if !strings.Contains(definition, "gpu_failing") {
		if _, err := transaction.ExecContext(ctx, `ALTER TABLE gpu_file_quarantine
			DROP CONSTRAINT IF EXISTS gpu_file_quarantine_decision_check,
			ADD CONSTRAINT gpu_file_quarantine_decision_check `+gpuQuarantineDecisionCheckSQL); err != nil {
			return fmt.Errorf("allow the gpu_failing decision: %w", err)
		}
	}
	for _, statement := range []string{`DROP INDEX IF EXISTS gpu_file_quarantine_listed_idx`,
		gpuQuarantineListIndexSQL} {
		if _, err := transaction.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("repair the GPU quarantine list index: %w", err)
		}
	}
	return nil
}

func trimTo(value string, limit int) string {
	value = strings.TrimSpace(value)
	if len(value) > limit {
		return value[:limit]
	}
	return value
}

// gpuQuarantineNewer is true in RecordGPUFileStall's upsert when the stall
// is newer than the row's revision.
const gpuQuarantineNewer = `EXCLUDED.revision > gpu_file_quarantine.revision`

// RecordGPUFileStall adds a file a GPU stalled on, or counts one more stall
// of it, and returns its row after the write. A stall newer than the row's
// revision makes a released file pending again and becomes the latest stall;
// an older one (a write that arrives after a decision made later) only
// counts, so it never reopens the file. A file kept on the CPU stays kept.
// What a stall knows of the media fills what was unknown and never erases
// what was known.
func (database *Database) RecordGPUFileStall(ctx context.Context, stall hardwarestall.FileStall) (hardwarestall.QuarantineEntry, error) {
	var row hardwarestall.QuarantineEntry
	if strings.TrimSpace(stall.BlobID) == "" {
		return row, ErrGPUQuarantineInvalid
	}
	at := stall.At
	if at.IsZero() {
		at = time.Now()
	}
	atMS, firstMS := at.UTC().UnixMilli(), at.UTC().UnixMilli()
	if !stall.FirstAt.IsZero() && stall.FirstAt.Before(at) {
		firstMS = stall.FirstAt.UTC().UnixMilli()
	}
	// A write may carry several stalls the writer coalesced (FileStall.Count).
	count := max(stall.Count, 1)
	media := stall.Media
	err := database.sql.QueryRowContext(ctx, database.bind(`INSERT INTO gpu_file_quarantine
		(blob_id, codec, width, height, bit_depth, vr, operation, device, stall_trigger, stall_source,
		 first_stalled_at_ms, last_stalled_at_ms, stall_count, decision, revision, updated_at_ms)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'pending', ?, ?)
		ON CONFLICT (blob_id) DO UPDATE SET
			codec = CASE WHEN EXCLUDED.codec <> '' THEN EXCLUDED.codec ELSE gpu_file_quarantine.codec END,
			width = CASE WHEN EXCLUDED.width > 0 THEN EXCLUDED.width ELSE gpu_file_quarantine.width END,
			height = CASE WHEN EXCLUDED.height > 0 THEN EXCLUDED.height ELSE gpu_file_quarantine.height END,
			bit_depth = CASE WHEN EXCLUDED.bit_depth > 0 THEN EXCLUDED.bit_depth ELSE gpu_file_quarantine.bit_depth END,
			vr = gpu_file_quarantine.vr OR EXCLUDED.vr,
			operation = CASE WHEN `+gpuQuarantineNewer+` THEN EXCLUDED.operation ELSE gpu_file_quarantine.operation END,
			device = CASE WHEN `+gpuQuarantineNewer+` THEN EXCLUDED.device ELSE gpu_file_quarantine.device END,
			stall_trigger = CASE WHEN `+gpuQuarantineNewer+` THEN EXCLUDED.stall_trigger
				ELSE gpu_file_quarantine.stall_trigger END,
			stall_source = CASE WHEN `+gpuQuarantineNewer+` THEN EXCLUDED.stall_source
				ELSE gpu_file_quarantine.stall_source END,
			first_stalled_at_ms = LEAST(gpu_file_quarantine.first_stalled_at_ms, EXCLUDED.first_stalled_at_ms),
			last_stalled_at_ms = GREATEST(gpu_file_quarantine.last_stalled_at_ms, EXCLUDED.last_stalled_at_ms),
			stall_count = gpu_file_quarantine.stall_count + EXCLUDED.stall_count,
			decision = CASE WHEN gpu_file_quarantine.decision = 'keep_cpu' THEN 'keep_cpu'
				WHEN `+gpuQuarantineNewer+` THEN 'pending' ELSE gpu_file_quarantine.decision END,
			revision = GREATEST(gpu_file_quarantine.revision, EXCLUDED.revision),
			updated_at_ms = EXCLUDED.updated_at_ms
		RETURNING decision, revision, device`),
		trimTo(stall.BlobID, 36), trimTo(media.Codec, 32), max(media.Width, 0), max(media.Height, 0),
		max(media.BitDepth, 0), media.VR, trimTo(stall.Operation, 64), trimTo(stall.Device, 256),
		trimTo(stall.Trigger, 64), trimTo(stall.Source, 32), firstMS, atMS, count, stall.Revision, time.Now().UTC().UnixMilli()).
		Scan(&row.Decision, &row.Revision, &row.Device)
	var pgError *pgconn.PgError
	if errors.As(err, &pgError) && pgError.Code == "23503" {
		// The blob is gone (foreign key): this stall can never be saved.
		return hardwarestall.QuarantineEntry{}, fmt.Errorf("record GPU file stall: %w", hardwarestall.ErrFileGone)
	}
	if errors.As(err, &pgError) && (strings.HasPrefix(pgError.Code, "22") || strings.HasPrefix(pgError.Code, "23")) {
		// A data exception or another constraint: retrying cannot change it.
		return hardwarestall.QuarantineEntry{}, fmt.Errorf("record GPU file stall: %w: %w", hardwarestall.ErrPermanent, err)
	}
	if err != nil {
		return hardwarestall.QuarantineEntry{}, fmt.Errorf("record GPU file stall: %w", err)
	}
	return row, nil
}

// GPUQuarantineState is every file's decision and revision, released files
// included, and the highest revision stored.
func (database *Database) GPUQuarantineState(ctx context.Context) (map[string]hardwarestall.QuarantineEntry, int64, error) {
	rows, err := database.sql.QueryContext(ctx,
		`SELECT blob_id, decision, revision, device FROM gpu_file_quarantine`)
	if err != nil {
		return nil, 0, fmt.Errorf("read the GPU quarantine list: %w", err)
	}
	defer rows.Close()
	entries := make(map[string]hardwarestall.QuarantineEntry)
	var highest int64
	for rows.Next() {
		var blob string
		var entry hardwarestall.QuarantineEntry
		if err := rows.Scan(&blob, &entry.Decision, &entry.Revision, &entry.Device); err != nil {
			return nil, 0, fmt.Errorf("read the GPU quarantine list: %w", err)
		}
		entries[blob] = entry
		highest = max(highest, entry.Revision)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("read the GPU quarantine list: %w", err)
	}
	return entries, highest, nil
}

// ListGPUQuarantine is one page of the files kept off the GPU: awaiting
// review first, then files of a GPU that was failing, then files kept on the
// CPU, each by latest stall, newest first, then by blob. The cursor it
// returns, empty after the last page, continues after the page; the order
// is a key, so pages neither skip nor repeat files whose rows are unchanged.
func (database *Database) ListGPUQuarantine(ctx context.Context, page GPUQuarantinePage) ([]GPUQuarantineEntry, string, error) {
	limit := page.Limit
	if limit <= 0 {
		limit = GPUQuarantineDefaultPage
	}
	if limit > GPUQuarantineListLimit {
		return nil, "", ErrGPUQuarantineInvalid
	}
	where, arguments := []string{"q.decision <> 'allow_gpu'"}, []any{}
	switch page.Decision {
	case "":
	case hardwarestall.DecisionPending, hardwarestall.DecisionKeepCPU, hardwarestall.DecisionGPUFailing:
		where, arguments = append(where, "q.decision = ?"), append(arguments, page.Decision)
	default:
		return nil, "", ErrGPUQuarantineInvalid
	}
	if page.Cursor != "" {
		rank, lastMS, blob, err := decodeGPUQuarantineCursor(page.Cursor)
		if err != nil {
			return nil, "", err
		}
		where = append(where, `(`+gpuQuarantineRankSQL+` > ? OR (`+gpuQuarantineRankSQL+` = ? AND
			(q.last_stalled_at_ms < ? OR (q.last_stalled_at_ms = ? AND q.blob_id > ?))))`)
		arguments = append(arguments, rank, rank, lastMS, lastMS, blob)
	}
	arguments = append(arguments, limit+1)
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT q.blob_id,
			COALESCE(scene.id, ''), COALESCE(scene.title, ''), COALESCE(scene.library_id, ''),
			COALESCE(location.relative_path, ''),
			q.codec, q.width, q.height, q.bit_depth, q.vr, q.operation, q.device, q.stall_trigger,
			q.stall_source, q.first_stalled_at_ms, q.last_stalled_at_ms, q.stall_count, q.decision,
			q.decided_at_ms
		FROM gpu_file_quarantine q
		LEFT JOIN LATERAL (
			SELECT s.id, s.title, s.library_id FROM renditions r
			JOIN presentations p ON p.id = r.presentation_id
			JOIN editions e ON e.id = p.edition_id
			JOIN scenes s ON s.id = e.scene_id
			WHERE r.blob_id = q.blob_id
			ORDER BY s.created_at, s.id LIMIT 1) scene ON TRUE
		LEFT JOIN LATERAL (
			SELECT f.relative_path FROM file_locations f
			WHERE f.blob_id = q.blob_id
			ORDER BY f.available DESC, f.id LIMIT 1) location ON TRUE
		WHERE `+strings.Join(where, " AND ")+`
		ORDER BY `+gpuQuarantineRankSQL+`, q.last_stalled_at_ms DESC, q.blob_id
		LIMIT ?`), arguments...)
	if err != nil {
		return nil, "", fmt.Errorf("list the GPU quarantine: %w", err)
	}
	defer rows.Close()
	entries := []GPUQuarantineEntry{}
	for rows.Next() {
		var entry GPUQuarantineEntry
		var relativePath string
		var first, last int64
		var decided sql.NullInt64
		if err := rows.Scan(&entry.BlobID, &entry.SceneID, &entry.SceneTitle, &entry.LibraryID, &relativePath,
			&entry.Media.Codec, &entry.Media.Width, &entry.Media.Height, &entry.Media.BitDepth, &entry.Media.VR,
			&entry.Operation, &entry.Device, &entry.Trigger, &entry.Source, &first, &last, &entry.Stalls,
			&entry.Decision, &decided); err != nil {
			return nil, "", fmt.Errorf("list the GPU quarantine: %w", err)
		}
		if relativePath != "" {
			entry.FileName = path.Base(strings.ReplaceAll(relativePath, "\\", "/"))
		}
		entry.SourceClass = hardwarestall.SourceClass(entry.Media)
		entry.FirstStalledAt, entry.LastStalledAt = time.UnixMilli(first).UTC(), time.UnixMilli(last).UTC()
		if decided.Valid {
			at := time.UnixMilli(decided.Int64).UTC()
			entry.DecidedAt = &at
		}
		entries = append(entries, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, "", fmt.Errorf("list the GPU quarantine: %w", err)
	}
	next := ""
	if len(entries) > limit {
		entries = entries[:limit]
		next = encodeGPUQuarantineCursor(entries[limit-1])
	}
	return entries, next, nil
}

// DecideGPUQuarantine records an administrator's decision on quarantined
// files at revision: hardwarestall.DecisionAllowGPU releases them,
// DecisionKeepCPU keeps them off the GPU for good. A file whose revision is
// already newer (a stall saved since) is left as it is. Every file changed
// gets its own audit event, in the same transaction, targeting the file and
// the decision. It returns the files changed, and every requested file's row
// after the decision, read in the same transaction; a file not on the list
// is skipped and has no row.
func (database *Database) DecideGPUQuarantine(ctx context.Context, blobIDs []string, decision string,
	revision int64, audit RecordAuthorizationAuditEventParams) (hardwarestall.Decided, error) {
	if decision != hardwarestall.DecisionAllowGPU && decision != hardwarestall.DecisionKeepCPU {
		return hardwarestall.Decided{}, ErrGPUQuarantineInvalid
	}
	seen := make(map[string]bool, len(blobIDs))
	unique := make([]string, 0, len(blobIDs))
	for _, blob := range blobIDs {
		blob = strings.TrimSpace(blob)
		if blob == "" || len(blob) > 36 {
			return hardwarestall.Decided{}, ErrGPUQuarantineInvalid
		}
		if !seen[blob] {
			seen[blob] = true
			unique = append(unique, blob)
		}
	}
	if len(unique) == 0 || len(unique) > GPUQuarantineDecisionLimit {
		return hardwarestall.Decided{}, ErrGPUQuarantineInvalid
	}
	transaction, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return hardwarestall.Decided{}, fmt.Errorf("begin GPU quarantine decision: %w", err)
	}
	defer func() { _ = transaction.Rollback() }()
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(unique)), ",")
	// The decision reads its rows first, locked, in blob order, so it decides
	// over exactly what they are now.
	locked := make([]any, 0, len(unique))
	for _, blob := range unique {
		locked = append(locked, blob)
	}
	if _, err := transaction.ExecContext(ctx, database.bind(`SELECT blob_id FROM gpu_file_quarantine
		WHERE blob_id IN (`+placeholders+`) ORDER BY blob_id FOR UPDATE`), locked...); err != nil {
		return hardwarestall.Decided{}, fmt.Errorf("lock GPU quarantine rows: %w", err)
	}
	nowMS := time.Now().UTC().UnixMilli()
	arguments := append([]any{decision, nowMS, revision, nowMS, decision, revision}, locked...)
	changed, err := database.updatedGPUQuarantineBlobs(ctx, transaction, `UPDATE gpu_file_quarantine
		SET decision = ?, decided_at_ms = ?, revision = ?, updated_at_ms = ?
		WHERE decision <> ? AND revision < ? AND blob_id IN (`+placeholders+`) RETURNING blob_id`, arguments)
	if err != nil {
		return hardwarestall.Decided{}, fmt.Errorf("decide GPU quarantine: %w", err)
	}
	for _, blob := range changed {
		event := audit
		event.Target = "gpu_file:" + blob + ":" + decision
		if _, err := database.recordAuthorizationAuditEvent(ctx, transaction, event); err != nil {
			return hardwarestall.Decided{}, err
		}
	}
	rows, err := database.gpuQuarantineRows(ctx, transaction, placeholders, locked)
	if err != nil {
		return hardwarestall.Decided{}, fmt.Errorf("decide GPU quarantine: %w", err)
	}
	if err := transaction.Commit(); err != nil {
		return hardwarestall.Decided{}, fmt.Errorf("commit GPU quarantine decision: %w", err)
	}
	return hardwarestall.Decided{Changed: changed, Rows: rows}, nil
}

// MarkGPUFailing sets blobs to hardwarestall.DecisionGPUFailing for device
// in one transaction that reads the rows first, locked: they stalled on it
// shortly before it was found failing. Files kept on the CPU and files a
// newer revision changed are left as they are; the stall evidence stays. It
// returns every blob's row after the mark, read in the same transaction (a
// blob with no row is absent).
func (database *Database) MarkGPUFailing(ctx context.Context, blobs []string, device string,
	revision int64) (map[string]hardwarestall.QuarantineEntry, error) {
	if len(blobs) == 0 {
		return map[string]hardwarestall.QuarantineEntry{}, nil
	}
	if len(blobs) > GPUQuarantineDecisionLimit {
		return nil, ErrGPUQuarantineInvalid
	}
	transaction, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin GPU quarantine mark: %w", err)
	}
	defer func() { _ = transaction.Rollback() }()
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(blobs)), ",")
	locked := make([]any, 0, len(blobs))
	for _, blob := range blobs {
		locked = append(locked, blob)
	}
	if _, err := transaction.ExecContext(ctx, database.bind(`SELECT blob_id FROM gpu_file_quarantine
		WHERE blob_id IN (`+placeholders+`) ORDER BY blob_id FOR UPDATE`), locked...); err != nil {
		return nil, fmt.Errorf("lock GPU quarantine rows: %w", err)
	}
	arguments := append([]any{trimTo(device, 256), revision, time.Now().UTC().UnixMilli(), revision}, locked...)
	if _, err := database.updatedGPUQuarantineBlobs(ctx, transaction, `UPDATE gpu_file_quarantine
		SET decision = 'gpu_failing', device = ?, revision = ?, updated_at_ms = ?
		WHERE decision <> 'keep_cpu' AND revision < ? AND blob_id IN (`+placeholders+`) RETURNING blob_id`,
		arguments); err != nil {
		return nil, fmt.Errorf("mark GPU quarantine entries failing: %w", err)
	}
	rows, err := database.gpuQuarantineRows(ctx, transaction, placeholders, locked)
	if err != nil {
		return nil, fmt.Errorf("mark GPU quarantine entries failing: %w", err)
	}
	if err := transaction.Commit(); err != nil {
		return nil, fmt.Errorf("commit GPU quarantine mark: %w", err)
	}
	return rows, nil
}

// updatedGPUQuarantineBlobs runs an UPDATE ... RETURNING blob_id in
// transaction and returns the blobs it changed.
func (database *Database) updatedGPUQuarantineBlobs(ctx context.Context, transaction *sql.Tx, statement string,
	arguments []any) ([]string, error) {
	rows, err := transaction.QueryContext(ctx, database.bind(statement), arguments...)
	if err != nil {
		return nil, err
	}
	changed := []string{}
	for rows.Next() {
		var blob string
		if err := rows.Scan(&blob); err != nil {
			rows.Close()
			return nil, err
		}
		changed = append(changed, blob)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	return changed, rows.Err()
}

// gpuQuarantineRows reads blobs' rows (placeholders binds them) in
// transaction, as a change in it left them: what the process's list mirrors.
func (database *Database) gpuQuarantineRows(ctx context.Context, transaction *sql.Tx, placeholders string,
	blobs []any) (map[string]hardwarestall.QuarantineEntry, error) {
	rows, err := transaction.QueryContext(ctx, database.bind(`SELECT blob_id, decision, revision, device
		FROM gpu_file_quarantine WHERE blob_id IN (`+placeholders+`)`), blobs...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	entries := make(map[string]hardwarestall.QuarantineEntry, len(blobs))
	for rows.Next() {
		var blob string
		var entry hardwarestall.QuarantineEntry
		if err := rows.Scan(&blob, &entry.Decision, &entry.Revision, &entry.Device); err != nil {
			return nil, err
		}
		entries[blob] = entry
	}
	return entries, rows.Err()
}
