package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strconv"
	"time"
)

// migrationAdvisoryLockKey is the PostgreSQL advisory lock key that
// serializes schema migrations across server replicas ("velvetmg").
const migrationAdvisoryLockKey int64 = 0x76656c7665746d67

// The session lock spans concurrent index changes. Keep it separate from the
// transaction lock earlier server versions take while reading schema history.
const migrationSessionLockKey = migrationAdvisoryLockKey + 1

func migrate(ctx context.Context, database *Database) error {
	if err := validateMigrationRegistry(migrations); err != nil {
		return err
	}
	conn, err := database.sql.Conn(ctx)
	if err != nil {
		return fmt.Errorf("open migration connection: %w", err)
	}
	defer conn.Close()

	// Serialize with other schema migrators across transaction boundaries.
	if err := acquireMigrationSessionLock(ctx, conn); err != nil {
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		return fmt.Errorf("acquire migration lock: %w", err)
	}
	defer func() {
		unlockCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		if _, err := conn.ExecContext(unlockCtx, "SELECT pg_advisory_unlock($1)", migrationSessionLockKey); err != nil {
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		}
	}()

	transaction, err := beginMigrationTransaction(ctx, conn)
	if err != nil {
		return fmt.Errorf("begin migration transaction: %w", err)
	}
	defer func() {
		if transaction != nil {
			_ = transaction.Rollback()
		}
	}()

	if _, err := transaction.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version BIGINT PRIMARY KEY,
		name VARCHAR(255) NOT NULL,
		applied_at VARCHAR(35) NOT NULL
	)`); err != nil {
		return fmt.Errorf("create migration history: %w", err)
	}

	var currentVersion int64
	if err := transaction.QueryRowContext(ctx, "SELECT COALESCE(MAX(version), 0) FROM schema_migrations").Scan(&currentVersion); err != nil {
		return fmt.Errorf("read migration history: %w", err)
	}
	if currentVersion > currentSchemaVersion {
		return fmt.Errorf("database schema version %d is newer than server version %d", currentVersion, currentSchemaVersion)
	}
	if err := validateAppliedMigrationPrefix(ctx, transaction, currentVersion); err != nil {
		return err
	}

	for _, migration := range migrations {
		if migration.version <= currentVersion {
			continue
		}
		indexes := migration.concurrentIndexes()
		if len(indexes) > 0 {
			// Record the migration only after its idempotent index changes succeed.
			if err := transaction.Commit(); err != nil {
				return fmt.Errorf("commit migrations before concurrent indexes: %w", err)
			}
			for _, index := range indexes {
				if err := retryIndexBuild(ctx, index.name, func() error { return index.build(ctx, conn) }); err != nil {
					return fmt.Errorf("apply migration %d (%s), index %s: %w", migration.version, migration.name, index.name, err)
				}
			}
			transaction, err = beginMigrationTransaction(ctx, conn)
			if err != nil {
				return fmt.Errorf("resume migration transaction: %w", err)
			}
		}
		for _, statement := range migration.statements {
			if _, err := transaction.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("apply migration %d (%s): %w", migration.version, migration.name, err)
			}
		}
		if migration.repair != nil {
			if err := migration.repair(ctx, database, transaction); err != nil {
				return fmt.Errorf("apply migration %d (%s): %w", migration.version, migration.name, err)
			}
		}
		if _, err := transaction.ExecContext(
			ctx,
			database.bind("INSERT INTO schema_migrations (version, name, applied_at) VALUES (?, ?, ?)"),
			migration.version,
			migration.name,
			time.Now().UTC().Format(time.RFC3339Nano),
		); err != nil {
			return fmt.Errorf("record migration %d: %w", migration.version, err)
		}
	}

	if err := transaction.Commit(); err != nil {
		return fmt.Errorf("commit migrations: %w", err)
	}
	return nil
}

func acquireMigrationSessionLock(ctx context.Context, conn *sql.Conn) error {
	for {
		var acquired bool
		if err := conn.QueryRowContext(ctx, "SELECT pg_try_advisory_lock($1)", migrationSessionLockKey).Scan(&acquired); err != nil {
			return err
		}
		if acquired {
			return nil
		}
		// A blocked advisory-lock SELECT would hold a snapshot the index
		// builder needs to drain, while waiting for that builder's lock.
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func beginMigrationTransaction(ctx context.Context, conn *sql.Conn) (*sql.Tx, error) {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock($1)", migrationAdvisoryLockKey); err != nil {
		_ = tx.Rollback()
		return nil, fmt.Errorf("acquire migration transaction lock: %w", err)
	}
	return tx, nil
}

type concurrentMigrationIndex struct {
	name  string
	table string
	// The part of pg_get_indexdef after the schema-qualified table name.
	definition string
	drop       bool
}

func (index concurrentMigrationIndex) statement() string {
	if index.drop {
		return "DROP INDEX CONCURRENTLY IF EXISTS " + index.name
	}
	return "CREATE INDEX CONCURRENTLY " + index.name + " ON " + index.table + " " + index.definition
}

func (index concurrentMigrationIndex) build(ctx context.Context, conn *sql.Conn) error {
	if index.drop {
		_, err := conn.ExecContext(ctx, index.statement())
		return err
	}
	var matches bool
	err := conn.QueryRowContext(ctx, `SELECT i.indisvalid AND i.indrelid=to_regclass($2)
		AND pg_get_indexdef(i.indexrelid)=format('CREATE INDEX %I ON %I.%I %s', $1::text, n.nspname, t.relname, $3::text)
		FROM pg_index i JOIN pg_class t ON t.oid=i.indrelid JOIN pg_namespace n ON n.oid=t.relnamespace
		WHERE i.indexrelid=to_regclass($1)`, index.name, index.table, index.definition).Scan(&matches)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return fmt.Errorf("inspect concurrent migration index: %w", err)
	case matches:
		return nil
	default:
		// A failed concurrent build can leave its catalog entry behind.
		if _, err := conn.ExecContext(ctx, `DROP INDEX CONCURRENTLY IF EXISTS `+index.name); err != nil {
			return fmt.Errorf("remove mismatched or invalid migration index: %w", err)
		}
	}
	return runIndexBuild(ctx, conn, index.name, index.statement())
}

// MigrationDigest identifies the migration registry: every migration's
// version, name and SQL, including concurrent index changes, and the trigram
// indexes a prepared database holds. Test harnesses
// key template databases on it so edited SQL gets a new template.
// Repairs are code and are not part of the digest.
func MigrationDigest() string {
	hash := sha256.New()
	for _, item := range migrations {
		fmt.Fprintf(hash, "%d\x00%s\x00%d\x00", item.version, item.name, len(item.statements))
		for _, statement := range item.statements {
			_, _ = io.WriteString(hash, statement)
			_, _ = hash.Write([]byte{0})
		}
		for _, index := range item.concurrentIndexes() {
			fmt.Fprintf(hash, "%s\x00%s\x00", index.name, index.statement())
		}
	}
	for _, index := range searchTrigramIndexes {
		fmt.Fprintf(hash, "%s\x00", index.statement)
	}
	for _, index := range catalogTrigramIndexes {
		fmt.Fprintf(hash, "%s\x00", index.statement)
	}
	return hex.EncodeToString(hash.Sum(nil))
}

func validateMigrationRegistry(registry []migration) error {
	var previous int64
	for index, item := range registry {
		encoded := strconv.FormatInt(item.version, 10)
		if len(encoded) != 14 {
			return fmt.Errorf("migration %d (%s) must use a 14-digit UTC timestamp ID", item.version, item.name)
		}
		if _, err := time.Parse("20060102150405", encoded); err != nil {
			return fmt.Errorf("migration %d (%s) has an invalid UTC timestamp ID: %w", item.version, item.name, err)
		}
		if index > 0 && item.version <= previous {
			return fmt.Errorf("migration %d (%s) is not ordered after %d", item.version, item.name, previous)
		}
		if item.name == "" {
			return fmt.Errorf("migration %d must have a name", item.version)
		}
		if len(item.statements) == 0 && item.repair == nil && len(item.concurrentIndexes()) == 0 {
			return fmt.Errorf("migration %d (%s) must define a schema change", item.version, item.name)
		}
		previous = item.version
	}
	if len(registry) == 0 || previous != currentSchemaVersion {
		return fmt.Errorf("migration registry does not end at current schema version %d", currentSchemaVersion)
	}
	return nil
}

type migrationHistoryReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func validateAppliedMigrationPrefix(ctx context.Context, history migrationHistoryReader, through int64) error {
	rows, err := history.QueryContext(ctx, "SELECT version FROM schema_migrations")
	if err != nil {
		return fmt.Errorf("read applied migrations: %w", err)
	}
	defer rows.Close()
	applied := make(map[int64]bool, len(migrations))
	for rows.Next() {
		var version int64
		if err := rows.Scan(&version); err != nil {
			return fmt.Errorf("read applied migration: %w", err)
		}
		applied[version] = true
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read applied migration history: %w", err)
	}
	// MAX(version) alone is insufficient when an additive deployment branch
	// advanced its version without the complete shared core schema. Never mark
	// that database ready or attempt to replay unknown partially applied SQL.
	for _, migration := range migrations {
		if migration.version <= through && !applied[migration.version] {
			return fmt.Errorf("database is missing required migration %d (%s)", migration.version, migration.name)
		}
	}
	return nil
}
