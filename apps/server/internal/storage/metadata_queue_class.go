package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
)

// MetadataQueueClass is the admission lane a metadata provider job waits in.
// Only metadata provider jobs carry one; every other job type stores NULL.
type MetadataQueueClass string

const (
	// MetadataQueuePeople holds performer and studio work the server queued.
	MetadataQueuePeople MetadataQueueClass = "metadata_people"
	// MetadataQueueBackground holds the rest of the work the server queued:
	// scenes, and scheduled refreshes from before the kind was recorded.
	MetadataQueueBackground MetadataQueueClass = "metadata_background"
	// MetadataQueueOnDemand holds runs a person asked for. Admission never
	// counts them.
	MetadataQueueOnDemand MetadataQueueClass = "metadata_on_demand"
	// MetadataQueueInteractive holds server lookups a person's scene open or
	// play queued on the interactive lane. Background depth never counts
	// them; their own cap does.
	MetadataQueueInteractive MetadataQueueClass = "metadata_interactive"
)

// CountQueuedInteractiveMetadataJobs counts the queued lookups scene opens
// and plays put on the interactive lane.
func (database *Database) CountQueuedInteractiveMetadataJobs(ctx context.Context) (int, error) {
	var count int
	if err := database.sql.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM operational_jobs
		WHERE job_type = ? AND status = ? AND queue_class = ?`), JobTypeMetadataProvider, JobQueued,
		MetadataQueueInteractive).Scan(&count); err != nil {
		return 0, fmt.Errorf("count queued interactive metadata jobs: %w", err)
	}
	return count, nil
}

// metadataQueueBackfillBatch bounds how many jobs one backfill transaction
// classifies, so scans committing progress never wait behind the upgrade.
const metadataQueueBackfillBatch = 200

// metadataQueueClass classifies a job from its type and request. A request
// queued by a "system:" actor is background work, in the people lane when its
// kind is performer or studio; an empty or absent kind keeps the classification
// it always had and stays in the background lane.
func metadataQueueClass(jobType JobType, request json.RawMessage) sql.NullString {
	if jobType != JobTypeMetadataProvider {
		return sql.NullString{}
	}
	var decoded struct {
		Actor       string `json:"actor"`
		Kind        string `json:"kind"`
		Interactive bool   `json:"interactive"`
		Background  bool   `json:"background"`
	}
	class := MetadataQueueOnDemand
	if json.Unmarshal(request, &decoded) == nil && strings.HasPrefix(decoded.Actor, "system:") {
		class = MetadataQueueBackground
		if decoded.Interactive && !decoded.Background {
			// A scene open or play queued it on the interactive lane.
			class = MetadataQueueInteractive
		} else if decoded.Kind == "performer" || decoded.Kind == "studio" {
			class = MetadataQueuePeople
		}
	}
	return sql.NullString{String: string(class), Valid: true}
}

// backfillMetadataQueueClasses classifies every nonterminal metadata provider
// job that has no class yet, in bounded committed batches. Jobs written by a
// server from before the class have none. It is idempotent and resumes where
// an interrupted run stopped, because a classified job is never selected
// again. It returns how many jobs it classified.
func (database *Database) backfillMetadataQueueClasses(ctx context.Context, batch int) (int, error) {
	total := 0
	var after metadataQueueCursor
	for {
		last, classified, err := database.classifyMetadataQueueBatch(ctx, after, batch)
		total += classified
		if err != nil || (last.id == "" && after.id == "") {
			return total, err
		}
		// A concurrent status transition can move a legacy job behind
		// the cursor. After a nonempty walk, check from the start again.
		after = last
	}
}

// Follow operational_jobs_runnable_order_idx. Ordering only by id can walk
// the entire job history when no active metadata jobs need classification.
type metadataQueueCursor struct {
	status        JobStatus
	createdAt, id string
}

func (database *Database) classifyMetadataQueueBatch(ctx context.Context, after metadataQueueCursor, limit int) (metadataQueueCursor, int, error) {
	var last metadataQueueCursor
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT id, request_json, status, created_at FROM operational_jobs
		WHERE job_type = ? AND queue_class IS NULL AND status IN (?, ?, ?)
		AND (status,created_at,id) > (?, ?, ?)
		ORDER BY status,created_at,id LIMIT ?`), JobTypeMetadataProvider, JobQueued, JobRunning, JobCancelling,
		after.status, after.createdAt, after.id, limit)
	if err != nil {
		return metadataQueueCursor{}, 0, fmt.Errorf("list unclassified metadata jobs: %w", err)
	}
	type pending struct {
		id    string
		class sql.NullString
	}
	var jobs []pending
	for rows.Next() {
		var request string
		if err := rows.Scan(&last.id, &request, &last.status, &last.createdAt); err != nil {
			_ = rows.Close()
			return metadataQueueCursor{}, 0, fmt.Errorf("read unclassified metadata job: %w", err)
		}
		jobs = append(jobs, pending{last.id, metadataQueueClass(JobTypeMetadataProvider, json.RawMessage(request))})
	}
	if err := rows.Close(); err != nil {
		return metadataQueueCursor{}, 0, fmt.Errorf("close unclassified metadata jobs: %w", err)
	}
	if err := rows.Err(); err != nil {
		return metadataQueueCursor{}, 0, fmt.Errorf("iterate unclassified metadata jobs: %w", err)
	}
	if len(jobs) == 0 {
		return metadataQueueCursor{}, 0, nil
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return metadataQueueCursor{}, 0, fmt.Errorf("begin metadata queue class batch: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	classified := 0
	for _, job := range jobs {
		// The class depends only on the request, which never changes, so a
		// job a concurrent writer classified first is simply left alone.
		result, err := tx.ExecContext(ctx, database.bind(`UPDATE operational_jobs SET queue_class = ?
			WHERE id = ? AND queue_class IS NULL`), job.class, job.id)
		if err != nil {
			return metadataQueueCursor{}, 0, fmt.Errorf("classify metadata job: %w", err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return metadataQueueCursor{}, 0, fmt.Errorf("read metadata job classification: %w", err)
		}
		classified += int(affected)
	}
	if err := tx.Commit(); err != nil {
		return metadataQueueCursor{}, 0, fmt.Errorf("commit metadata queue class batch: %w", err)
	}
	return last, classified, nil
}

// addMetadataQueueClassColumn adds the class column unless it already exists,
// so the migration replays safely over a schema rebuilt from an older history.
func addMetadataQueueClassColumn(ctx context.Context, transaction *sql.Tx) error {
	rows, err := transaction.QueryContext(ctx, `SELECT * FROM operational_jobs LIMIT 0`)
	if err != nil {
		return fmt.Errorf("inspect operational job columns: %w", err)
	}
	columns, err := rows.Columns()
	closeErr := rows.Close()
	if err != nil {
		return fmt.Errorf("read operational job columns: %w", err)
	}
	if closeErr != nil {
		return fmt.Errorf("close operational job columns: %w", closeErr)
	}
	for _, column := range columns {
		if strings.EqualFold(column, "queue_class") {
			return nil
		}
	}
	if _, err := transaction.ExecContext(ctx, `ALTER TABLE operational_jobs ADD COLUMN queue_class VARCHAR(40)`); err != nil {
		return fmt.Errorf("add operational job queue class: %w", err)
	}
	return nil
}

// addColumnIfMissing adds column name to table unless the table already has
// it, so a migration can replay over a schema rebuilt from older history.
// table, name and definition are constants of the migration, never input.
func (database *Database) addColumnIfMissing(ctx context.Context, transaction *sql.Tx, table, name,
	definition string) error {
	if _, err := transaction.ExecContext(ctx, `ALTER TABLE `+table+` ADD COLUMN IF NOT EXISTS `+name+` `+
		definition); err != nil {
		return fmt.Errorf("add %s.%s: %w", table, name, err)
	}
	return nil
}

// dropColumnIfPresent drops a column when the table has it, so a migration
// that removes it replays.
func (database *Database) dropColumnIfPresent(ctx context.Context, transaction *sql.Tx, table, name string) error {
	if _, err := transaction.ExecContext(ctx, `ALTER TABLE `+table+` DROP COLUMN IF EXISTS `+name); err != nil {
		return fmt.Errorf("drop %s.%s: %w", table, name, err)
	}
	return nil
}
