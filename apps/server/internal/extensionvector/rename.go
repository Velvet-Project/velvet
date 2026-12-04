package extensionvector

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// RenameExtensionData moves a plugin's vectors from one plugin ID to another.
func (broker *Broker) RenameExtensionData(ctx context.Context, from, to string) error {
	if broker == nil || broker.store == nil {
		return ErrInvalid
	}
	renamer, ok := broker.store.(interface {
		RenameNamespace(context.Context, string, string) error
	})
	if !ok {
		return ErrInvalid
	}
	return renamer.RenameNamespace(ctx, from, to)
}

// RenameNamespace moves a namespace's database file. The source is
// checkpointed first so its write-ahead log never stays behind. A missing
// source with the target present is a finished move.
func (store *SQLiteStore) RenameNamespace(ctx context.Context, from, to string) error {
	if store == nil || !validNamespace(from) || !validNamespace(to) || from == to {
		return ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	for _, namespace := range []string{from, to} {
		if database := store.dbs[namespace]; database != nil {
			if err := database.Close(); err != nil {
				return fmt.Errorf("close extension vector namespace: %w", err)
			}
			delete(store.dbs, namespace)
		}
	}
	directory := filepath.Join(store.root, "namespaces")
	source := filepath.Join(directory, namespaceDigest(from)+".sqlite3")
	target := filepath.Join(directory, namespaceDigest(to)+".sqlite3")
	if _, err := os.Stat(source); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if _, err := os.Stat(target); err == nil {
		return fmt.Errorf("extension vector namespace %s already exists", to)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := checkpointSQLite(ctx, source); err != nil {
		return err
	}
	if err := os.Rename(source, target); err != nil {
		return fmt.Errorf("move extension vector namespace: %w", err)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if err := os.Remove(source + suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove moved extension vector journal: %w", err)
		}
	}
	return syncDir(directory)
}

func checkpointSQLite(ctx context.Context, path string) error {
	database, err := sql.Open("sqlite3", (&url.URL{Scheme: "file", Path: path}).String()+"?_pragma=busy_timeout(5000)")
	if err != nil {
		return fmt.Errorf("open extension vector namespace: %w", err)
	}
	defer database.Close()
	database.SetMaxOpenConns(1)
	if _, err := database.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		return fmt.Errorf("checkpoint extension vector namespace: %w", err)
	}
	if _, err := database.ExecContext(ctx, "PRAGMA journal_mode=DELETE"); err != nil {
		return fmt.Errorf("checkpoint extension vector namespace: %w", err)
	}
	return database.Close()
}

func syncDir(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}

// RenameNamespace moves a namespace's rows in one transaction. Its model
// indexes are dropped and rebuilt on next use under the new namespace.
func (store *PostgresStore) RenameNamespace(ctx context.Context, from, to string) error {
	if store == nil || store.db == nil || !validNamespace(from) || !validNamespace(to) || from == to {
		return ErrInvalid
	}
	var modelsExist bool
	if err := store.db.QueryRowContext(ctx, `SELECT to_regclass('`+postgresVectorSchema+`.models') IS NOT NULL`).Scan(&modelsExist); err != nil {
		return fmt.Errorf("inspect extension vector registry: %w", err)
	}
	if !modelsExist {
		return nil
	}
	rows, err := store.db.QueryContext(ctx, `SELECT dimension,model_key FROM `+postgresVectorSchema+`.models
		WHERE extension_id=$1`, from)
	if err != nil {
		return fmt.Errorf("list extension vector dimensions: %w", err)
	}
	type registeredModel struct {
		dimension int
		key       string
	}
	models := []registeredModel{}
	for rows.Next() {
		var model registeredModel
		if err := rows.Scan(&model.dimension, &model.key); err != nil || model.dimension < 1 || model.dimension > 1024 ||
			strings.TrimSpace(model.key) == "" || len(model.key) > 512 {
			_ = rows.Close()
			return ErrInvalid
		}
		models = append(models, model)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	transaction, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer transaction.Rollback()
	dimensions := map[int]struct{}{}
	for _, model := range models {
		dimensions[model.dimension] = struct{}{}
	}
	for dimension := range dimensions {
		// A model whose first vector was never written has no table yet.
		var exists bool
		if err := transaction.QueryRowContext(ctx, `SELECT to_regclass($1) IS NOT NULL`,
			postgresDimensionTable(dimension)).Scan(&exists); err != nil {
			return fmt.Errorf("inspect extension vectors: %w", err)
		}
		if !exists {
			continue
		}
		if _, err := transaction.ExecContext(ctx, `UPDATE `+postgresDimensionTable(dimension)+
			` SET extension_id=$1 WHERE extension_id=$2`, to, from); err != nil {
			return fmt.Errorf("move extension vectors: %w", err)
		}
	}
	for _, table := range []string{"models", "operations"} {
		if _, err := transaction.ExecContext(ctx, `UPDATE `+postgresVectorSchema+`.`+table+
			` SET extension_id=$1 WHERE extension_id=$2`, to, from); err != nil {
			return fmt.Errorf("move extension vector %s: %w", table, err)
		}
	}
	if err := transaction.Commit(); err != nil {
		return err
	}
	for _, model := range models {
		// Quoted, since a model key may hold characters an index name cannot.
		name := `"` + strings.ReplaceAll(postgresModelIndexName(from, model.key), `"`, `""`) + `"`
		if _, err := store.db.ExecContext(ctx, `DROP INDEX IF EXISTS `+postgresVectorSchema+`.`+name); err != nil {
			return fmt.Errorf("drop moved extension model vector index: %w", err)
		}
	}
	store.mu.Lock()
	delete(store.prepared, from)
	for _, model := range models {
		delete(store.indexes, from+"\x00"+model.key)
	}
	store.mu.Unlock()
	return nil
}
