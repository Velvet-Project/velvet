package storage

import (
	"context"
	"database/sql"
	"slices"
	"strings"

	"github.com/Velvet-Project/velvet-server/internal/pluginsources"
)

// Migrations seed these rows before the restore command can run. A running
// server advances the maintenance cursors and corrects the official source URL.
// Only the exact factory state can be advanced, never a local edit or progress.
func canAdvanceInstallationSeed(table string, before, after []InstallationDatabaseValue) bool {
	if len(before) != len(after) || len(before) == 0 || before[0] != after[0] || slices.Equal(before, after) {
		return false
	}
	for i, v := range before {
		if v.Kind != after[i].Kind {
			return false
		}
	}
	id := before[0].Value
	switch table {
	case "catalog_data_repairs":
		if id != performerPortraitGalleryRepair && id != mainImageRankingRepair && id != studioContentMembershipRepair {
			return false
		}
	case "scene_link_source_inference":
		if id != "scene_links" && id != sceneLinkInferenceID {
			return false
		}
	case "content_category_reconcile":
		if id != "1" || len(before) != 12 {
			return false
		}
		for _, v := range before[1:] {
			if v != (InstallationDatabaseValue{Kind: "string"}) && v != (InstallationDatabaseValue{Kind: "integer", Value: "0"}) {
				return false
			}
		}
		return true
	case "plugin_sources":
		const legacyURL = "https://github.com/Velvet-Project/velvet-plugins/releases/latest/download/index.json"
		return len(before) == 5 && id == pluginsources.OfficialID && before[1].Value == "Velvet Project" &&
			before[2].Value == legacyURL && after[2].Value == pluginsources.DefaultOfficialURL &&
			before[3].Value == "true" && before[4].Value == "true" && before[1] == after[1] && slices.Equal(before[3:], after[3:])
	default:
		return false
	}
	return len(before) == 4 && before[1].Value == "" && before[2].Value == "" && before[3].Value == "1970-01-01T00:00:00Z"
}

// Plan and apply compare the same post-update view. current is a fresh read
// from PostgreSQL. Only its rows are changed in memory, never the archive.
func (database *Database) advanceInstallationSeeds(ctx context.Context, tx *sql.Tx, wanted, current InstallationDatabaseTable) (int, error) {
	switch current.Name {
	case "catalog_data_repairs", "scene_link_source_inference", "content_category_reconcile", "plugin_sources":
	default:
		return 0, nil
	}
	if !slices.Equal(current.Columns, wanted.Columns) || len(current.Columns) == 0 || current.Columns[0] != "id" {
		return 0, nil
	}
	byID := make(map[InstallationDatabaseValue][]InstallationDatabaseValue, len(wanted.Rows))
	for _, row := range wanted.Rows {
		if len(row) != len(current.Columns) || byID[row[0]] != nil {
			return 0, ErrPortableCatalogConflict
		}
		byID[row[0]] = row
	}
	n := 0
	for i, before := range current.Rows {
		after := byID[before[0]]
		if !canAdvanceInstallationSeed(current.Name, before, after) {
			continue
		}
		if tx != nil {
			if err := database.updateInstallationSeed(ctx, tx, current, before, after); err != nil {
				return 0, err
			}
		}
		current.Rows[i] = after
		n++
	}
	return n, nil
}

// Match every original column in case another process started work after
// the read. Table and column names come from the target, not from the backup.
func (database *Database) updateInstallationSeed(ctx context.Context, tx *sql.Tx, t InstallationDatabaseTable, before, after []InstallationDatabaseValue) error {
	var fields, where []string
	var args []any
	for i, column := range t.Columns {
		if !validSnapshotIdentifier(column) {
			return ErrPortableCatalogConflict
		}
		where = append(where, column+"=?")
		if after[i] == before[i] {
			continue
		}
		fields = append(fields, column+"=?")
		v, err := databaseArgument(after[i])
		if err != nil {
			return err
		}
		args = append(args, v)
	}
	for _, v := range before {
		arg, err := databaseArgument(v)
		if err != nil {
			return err
		}
		args = append(args, arg)
	}
	result, err := tx.ExecContext(ctx, database.bind("UPDATE "+t.Name+" SET "+strings.Join(fields, ",")+" WHERE "+strings.Join(where, " AND ")), args...)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return ErrPortableCatalogConflict
	}
	return nil
}
