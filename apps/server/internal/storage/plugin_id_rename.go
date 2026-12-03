package storage

import (
	"context"
	"fmt"
	"log/slog"
	"sort"

	"github.com/Velvet-Project/velvet-server/internal/pluginid"
)

// pluginIDColumns are the columns that hold a plugin ID as a key. Audit rows
// keep the ID they were recorded under.
var pluginIDColumns = []struct{ table, column string }{
	{"metadata_providers", "plugin_id"},
	{"operational_jobs", "owner_extension_id"},
	{"extension_relationship_proposals", "extension_id"},
	{"catalog_manual_relationship_rejections", "extension_id"},
}

// RenameExtensionData moves every row keyed by plugin ID from to to, in one
// transaction. Provider credentials follow their provider rows. Running it
// again changes nothing.
func (database *Database) RenameExtensionData(ctx context.Context, from, to string) error {
	_, err := database.renamePluginID(ctx, from, to)
	return err
}

func (database *Database) renamePluginID(ctx context.Context, from, to string) (map[string]int64, error) {
	if !metadataPluginIDPattern.MatchString(from) || !metadataPluginIDPattern.MatchString(to) || from == to {
		return nil, ErrMetadataProviderInvalid
	}
	transaction, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin plugin ID rename: %w", err)
	}
	defer func() { _ = transaction.Rollback() }()
	moved := map[string]int64{}
	for _, target := range pluginIDColumns {
		result, err := transaction.ExecContext(ctx, database.bind(`UPDATE `+target.table+` SET `+target.column+`=?
			WHERE `+target.column+`=?`), to, from)
		if err != nil {
			return nil, fmt.Errorf("move %s to plugin %s: %w", target.table, to, err)
		}
		if count, _ := result.RowsAffected(); count > 0 {
			moved[target.table] = count
		}
	}
	if err := transaction.Commit(); err != nil {
		return nil, fmt.Errorf("commit plugin ID rename: %w", err)
	}
	return moved, nil
}

// MigrateLegacyPluginIDs moves every row keyed by a legacy official plugin ID
// to the plugin's current ID, whether or not the plugin is installed, and
// logs what moved. A failed ID is logged and left for the next run.
func (database *Database) MigrateLegacyPluginIDs(ctx context.Context) error {
	legacy := map[string]bool{}
	for _, target := range pluginIDColumns {
		rows, err := database.sql.QueryContext(ctx, `SELECT DISTINCT `+target.column+` FROM `+target.table+
			` WHERE `+target.column+` LIKE '`+pluginid.LegacyPrefix+`%'`)
		if err != nil {
			return fmt.Errorf("list legacy plugin IDs in %s: %w", target.table, err)
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				_ = rows.Close()
				return fmt.Errorf("scan legacy plugin ID: %w", err)
			}
			legacy[id] = true
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if err := rows.Err(); err != nil {
			return err
		}
	}
	ids := make([]string, 0, len(legacy))
	for id := range legacy {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, from := range ids {
		to, ok := pluginid.Canonical(from)
		if !ok {
			continue
		}
		moved, err := database.renamePluginID(ctx, from, to)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			slog.Error("move plugin records to the plugin's new ID", "from", from, "to", to, "error", err)
			continue
		}
		slog.Info("moved plugin records to the plugin's new ID", "from", from, "to", to, "rows", moved)
	}
	return nil
}
