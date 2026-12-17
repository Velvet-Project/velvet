package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"
)

// retiredFileRemoveTimeout bounds removing one stored file, which holds the
// lock on its row.
const retiredFileRemoveTimeout = 30 * time.Second

// The callback rechecks eligibility under a row lock. It returns true
// only when this transaction owns the file to be unlinked.
type retireAssetRow func(context.Context, *sql.Tx, string, string) (bool, error)

func (database *Database) removeRetiredAssets(ctx context.Context, limit int, remove ManagedFileRemover, predicate string, retire retireAssetRow) (int64, error) {
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT assets.id,COALESCE(assets.storage_key,'')
		FROM generated_assets assets WHERE `+predicate+`
		ORDER BY assets.updated_at,assets.id LIMIT ?`), limit)
	if err != nil {
		return 0, fmt.Errorf("list retired generated assets: %w", err)
	}
	type retiredAsset struct{ id, storageKey string }
	retired := make([]retiredAsset, 0, limit)
	for rows.Next() {
		var asset retiredAsset
		if err := rows.Scan(&asset.id, &asset.storageKey); err != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("scan retired generated asset: %w", err)
		}
		retired = append(retired, asset)
	}
	if err := rows.Close(); err != nil {
		return 0, fmt.Errorf("close retired generated assets: %w", err)
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("iterate retired generated assets: %w", err)
	}
	var deleted int64
	for _, asset := range retired {
		removed, err := database.deleteRetiredAsset(ctx, asset.id, asset.storageKey, remove, retire)
		var fileErr *retiredFileError
		if errors.As(err, &fileErr) {
			slog.Error("generated asset file not removed; its retired row is kept for the next pass",
				"asset_id", asset.id, "storage_key", asset.storageKey, "error", fileErr.err)
			continue
		}
		if err != nil {
			return deleted, err
		}
		if removed {
			deleted++
		}
	}
	return deleted, nil
}

// retiredFileError is a stored file that could not be removed.
type retiredFileError struct{ err error }

func (err *retiredFileError) Error() string { return err.err.Error() }
func (err *retiredFileError) Unwrap() error { return err.err }

// Keep the row locked through file removal so a concurrent regeneration
// cannot publish new bytes under the same key. Roll back on removal failure.
func (database *Database) deleteRetiredAsset(ctx context.Context, id, storageKey string,
	remove ManagedFileRemover, retire retireAssetRow) (bool, error) {
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin retired generated asset delete: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	changed, err := retire(ctx, tx, id, storageKey)
	if err != nil {
		return false, err
	}
	if !changed {
		return false, tx.Commit()
	}
	if storageKey != "" {
		removeContext, cancel := context.WithTimeout(ctx, retiredFileRemoveTimeout)
		err := remove(removeContext, storageKey)
		cancel()
		if err != nil {
			return false, &retiredFileError{err: err}
		}
	}
	if err := tx.Commit(); err != nil {
		// The file is gone and the row is still retired: the next pass
		// finds the file already missing and deletes the row.
		return false, fmt.Errorf("commit retired generated asset delete: %w", err)
	}
	return true, nil
}
