package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const InstallationDatabaseFormat = "velvet-installation-database"
const InstallationDatabaseVersion = 1

var createTableName = regexp.MustCompile(`(?i)^\s*CREATE\s+TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?([a-z][a-z0-9_]*)`)

type InstallationDatabaseSnapshot struct {
	Format        string                      `json:"format"`
	Version       int                         `json:"version"`
	SchemaVersion int64                       `json:"schemaVersion"`
	Tables        []InstallationDatabaseTable `json:"tables"`
	Checksum      string                      `json:"checksum"`
}

type InstallationDatabaseTable struct {
	Name    string                        `json:"name"`
	Columns []string                      `json:"columns"`
	Rows    [][]InstallationDatabaseValue `json:"rows"`
}

type InstallationDatabaseValue struct {
	Kind  string `json:"kind"`
	Value string `json:"value,omitempty"`
}

type InstallationDatabasePlan struct {
	InsertRows int      `json:"insertRows"`
	UpdateRows int      `json:"updateRows"`
	Conflicts  []string `json:"conflicts"`
}

func installationSnapshotTableNames() []string {
	seen := map[string]bool{}
	names := []string{}
	for _, item := range migrations {
		for _, statement := range item.statements {
			match := createTableName.FindStringSubmatch(statement)
			if len(match) != 2 {
				continue
			}
			name := strings.ToLower(match[1])
			if name == "installation_backups" || name == "installation_restore_runs" ||
				name == "home_rail_resume" || name == "home_rail_favorites" ||
				// Derived: the next featured recalculation rebuilds them.
				strings.HasPrefix(name, "featured_category_") || strings.HasPrefix(name, "browse_page_") ||
				// Short-lived diagnostics a sender may delete: a restore must never bring one back.
				InstallationSnapshotExcludesTable(name) || seen[name] {
				continue
			}
			seen[name] = true
			names = append(names, name)
		}
	}
	return names
}

func (database *Database) ExportInstallationDatabase(ctx context.Context) (InstallationDatabaseSnapshot, error) {
	version, err := database.SchemaVersion(ctx)
	if err != nil {
		return InstallationDatabaseSnapshot{}, err
	}
	snapshot := InstallationDatabaseSnapshot{Format: InstallationDatabaseFormat, Version: InstallationDatabaseVersion, SchemaVersion: version, Tables: []InstallationDatabaseTable{}}
	tx, err := database.sql.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return InstallationDatabaseSnapshot{}, fmt.Errorf("begin installation snapshot: %w", err)
	}
	defer tx.Rollback()
	for _, name := range installationSnapshotTableNames() {
		table, err := database.readInstallationTable(ctx, tx, name)
		if err != nil {
			return InstallationDatabaseSnapshot{}, err
		}
		snapshot.Tables = append(snapshot.Tables, table)
	}
	if err = tx.Commit(); err != nil {
		return InstallationDatabaseSnapshot{}, fmt.Errorf("complete installation snapshot: %w", err)
	}
	return FinalizeInstallationDatabase(snapshot)
}

type queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func (database *Database) readInstallationTable(ctx context.Context, query queryer, name string) (InstallationDatabaseTable, error) {
	if !validSnapshotIdentifier(name) {
		return InstallationDatabaseTable{}, ErrPortableCatalogConflict
	}
	rows, err := query.QueryContext(ctx, "SELECT * FROM "+name)
	if err != nil {
		return InstallationDatabaseTable{}, fmt.Errorf("export installation table %s: %w", name, err)
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		return InstallationDatabaseTable{}, err
	}
	types, err := rows.ColumnTypes()
	if err != nil {
		return InstallationDatabaseTable{}, err
	}
	table := InstallationDatabaseTable{Name: name, Columns: append([]string(nil), columns...), Rows: [][]InstallationDatabaseValue{}}
	for rows.Next() {
		raw := make([]any, len(columns))
		dest := make([]any, len(columns))
		for i := range raw {
			dest[i] = &raw[i]
		}
		if err := rows.Scan(dest...); err != nil {
			return table, err
		}
		row := make([]InstallationDatabaseValue, len(raw))
		for i, value := range raw {
			row[i] = normalizeDatabaseValue(value, types[i].DatabaseTypeName(), columns[i])
		}
		table.Rows = append(table.Rows, row)
	}
	if err := rows.Err(); err != nil {
		return table, err
	}
	sort.Slice(table.Rows, func(i, j int) bool {
		left, _ := json.Marshal(table.Rows[i])
		right, _ := json.Marshal(table.Rows[j])
		return string(left) < string(right)
	})
	return table, nil
}

func normalizeDatabaseValue(value any, databaseType, column string) InstallationDatabaseValue {
	if value == nil {
		return InstallationDatabaseValue{Kind: "null"}
	}
	typeName := strings.ToUpper(databaseType)
	if strings.Contains(typeName, "INT") {
		switch v := value.(type) {
		case []byte:
			if parsed, err := strconv.ParseInt(string(v), 10, 64); err == nil {
				return InstallationDatabaseValue{Kind: "integer", Value: strconv.FormatInt(parsed, 10)}
			}
		case string:
			if parsed, err := strconv.ParseInt(v, 10, 64); err == nil {
				return InstallationDatabaseValue{Kind: "integer", Value: strconv.FormatInt(parsed, 10)}
			}
		}
	}
	if strings.Contains(typeName, "REAL") || strings.Contains(typeName, "DOUBLE") || strings.Contains(typeName, "FLOAT") || strings.Contains(typeName, "DECIMAL") {
		switch v := value.(type) {
		case []byte:
			if parsed, err := strconv.ParseFloat(string(v), 64); err == nil {
				return InstallationDatabaseValue{Kind: "number", Value: strconv.FormatFloat(parsed, 'g', -1, 64)}
			}
		case string:
			if parsed, err := strconv.ParseFloat(v, 64); err == nil {
				return InstallationDatabaseValue{Kind: "number", Value: strconv.FormatFloat(parsed, 'g', -1, 64)}
			}
		}
	}
	if strings.Contains(typeName, "BOOL") || installationBooleanColumns[column] {
		switch v := value.(type) {
		case bool:
			return InstallationDatabaseValue{Kind: "bool", Value: strconv.FormatBool(v)}
		case int64:
			return InstallationDatabaseValue{Kind: "bool", Value: strconv.FormatBool(v != 0)}
		case []byte:
			return InstallationDatabaseValue{Kind: "bool", Value: strconv.FormatBool(string(v) == "1" || strings.EqualFold(string(v), "true"))}
		case string:
			return InstallationDatabaseValue{Kind: "bool", Value: strconv.FormatBool(v == "1" || strings.EqualFold(v, "true"))}
		}
	}
	switch v := value.(type) {
	case bool:
		return InstallationDatabaseValue{Kind: "bool", Value: strconv.FormatBool(v)}
	case int64:
		return InstallationDatabaseValue{Kind: "integer", Value: strconv.FormatInt(v, 10)}
	case float64:
		return InstallationDatabaseValue{Kind: "number", Value: strconv.FormatFloat(v, 'g', -1, 64)}
	case []byte:
		return InstallationDatabaseValue{Kind: "string", Value: string(v)}
	case string:
		return InstallationDatabaseValue{Kind: "string", Value: v}
	case time.Time:
		return InstallationDatabaseValue{Kind: "string", Value: v.UTC().Format(time.RFC3339Nano)}
	default:
		return InstallationDatabaseValue{Kind: "string", Value: fmt.Sprint(v)}
	}
}

var installationBooleanColumns = map[string]bool{
	"active": true, "auto_gallery_pull": true, "available": true, "catalog_excluded": true,
	"conflict": true, "done": true, "enabled": true, "evidence_library": true, "encrypted": true, "hardware_acceleration_used": true,
	"include_drafts": true, "include_fingerprints": true, "include_managed_media": true,
	"managed": true, "outbound_enabled": true, "relationship_created": true,
	"relationship_present": true, "vr_library": true, "writable": true,
}

func FinalizeInstallationDatabase(snapshot InstallationDatabaseSnapshot) (InstallationDatabaseSnapshot, error) {
	snapshot.Format = InstallationDatabaseFormat
	snapshot.Version = InstallationDatabaseVersion
	snapshot.Checksum = ""
	payload, err := json.Marshal(snapshot)
	if err != nil {
		return snapshot, err
	}
	sum := sha256.Sum256(payload)
	snapshot.Checksum = hex.EncodeToString(sum[:])
	return snapshot, nil
}
func VerifyInstallationDatabase(snapshot InstallationDatabaseSnapshot) error {
	if snapshot.Format != InstallationDatabaseFormat || snapshot.Version != InstallationDatabaseVersion {
		return ErrPortableCatalogVersion
	}
	expected := snapshot.Checksum
	finalized, err := FinalizeInstallationDatabase(snapshot)
	if err != nil {
		return err
	}
	if !strings.EqualFold(expected, finalized.Checksum) {
		return ErrPortableCatalogChecksum
	}
	return nil
}

func (database *Database) PlanInstallationDatabase(ctx context.Context, snapshot InstallationDatabaseSnapshot) (InstallationDatabasePlan, error) {
	if err := VerifyInstallationDatabase(snapshot); err != nil {
		return InstallationDatabasePlan{}, err
	}
	if err := refuseProblemReportTables(snapshot); err != nil {
		return InstallationDatabasePlan{}, err
	}
	version, err := database.SchemaVersion(ctx)
	if err != nil {
		return InstallationDatabasePlan{}, err
	}
	if version != snapshot.SchemaVersion {
		return InstallationDatabasePlan{}, fmt.Errorf("schema version %d does not match backup %d", version, snapshot.SchemaVersion)
	}
	plan := InstallationDatabasePlan{Conflicts: []string{}}
	seen := make(map[string]bool, len(snapshot.Tables))
	for _, wanted := range snapshot.Tables {
		if seen[wanted.Name] {
			return plan, ErrPortableCatalogConflict
		}
		seen[wanted.Name] = true
		current, err := database.readInstallationTable(ctx, database.sql, wanted.Name)
		if err != nil {
			return plan, err
		}
		// Problem-report settings rows are never a conflict (see
		// installation_problem_reports.go).
		wanted, wantedReports := splitProblemReportSettings(wanted)
		current, currentReports := splitProblemReportSettings(current)
		if wantedReports != nil {
			settings, err := database.planProblemReportSettings(ctx, database.sql, wantedReports, currentReports)
			if err != nil {
				return plan, err
			}
			plan.InsertRows += len(settings.insert)
			if settings.adopt != nil {
				plan.UpdateRows++
			}
		}
		advanced, err := database.advanceInstallationSeeds(ctx, nil, wanted, current)
		if err != nil {
			return plan, err
		}
		plan.UpdateRows += advanced
		missing, conflict := compareInstallationRows(wanted, current)
		plan.InsertRows += len(missing)
		if conflict && catalogSequenceCanAdvance(wanted, current) {
			conflict = false
			plan.UpdateRows++
		}
		if conflict {
			plan.Conflicts = append(plan.Conflicts, wanted.Name)
		}
	}
	sort.Strings(plan.Conflicts)
	return plan, nil
}

// Inserting catalog rows fires triggers even when the source had already
// processed their search and category updates. Lock and recheck each archived
// queue before inserting anything, then replay its original contents last.
// A queue omitted from the archive keeps its normal trigger behavior.
func (database *Database) restoreTableOrder(ctx context.Context, tx *sql.Tx, tables []InstallationDatabaseTable) ([]InstallationDatabaseTable, error) {
	ordered := make([]InstallationDatabaseTable, 0, len(tables))
	var queues []InstallationDatabaseTable
	for _, table := range tables {
		if !isRestoreQueue(table.Name) {
			ordered = append(ordered, table)
			continue
		}
		if _, err := tx.ExecContext(ctx, "LOCK TABLE "+table.Name+" IN SHARE ROW EXCLUSIVE MODE"); err != nil {
			return nil, err
		}
		current, err := database.readInstallationTable(ctx, tx, table.Name)
		if err != nil {
			return nil, err
		}
		if _, conflict := compareInstallationRows(table, current); conflict {
			return nil, fmt.Errorf("%w: %s", ErrPortableCatalogConflict, table.Name)
		}
		queues = append(queues, table)
	}
	return append(ordered, queues...), nil
}

func isRestoreQueue(name string) bool {
	switch name {
	case "content_category_dirty_scenes", "content_category_dirty_performers",
		"content_category_dirty_genders", "content_category_dirty_studios",
		"scene_search_dirty", "entity_search_dirty":
		return true
	}
	return false
}

func (database *Database) ApplyInstallationDatabase(ctx context.Context, snapshot InstallationDatabaseSnapshot) (InstallationDatabasePlan, error) {
	plan, err := database.PlanInstallationDatabase(ctx, snapshot)
	if err != nil {
		return plan, err
	}
	if len(plan.Conflicts) > 0 {
		return plan, ErrPortableCatalogConflict
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return plan, err
	}
	defer tx.Rollback()
	// Rewriting every link would count each one, and the counts are cleared
	// below anyway.
	if err = database.pauseFeaturedLinkCountingTx(ctx, tx); err != nil {
		return plan, err
	}
	tables, err := database.restoreTableOrder(ctx, tx, snapshot.Tables)
	if err != nil {
		return plan, err
	}
	for _, wanted := range tables {
		current, err := database.readInstallationTable(ctx, tx, wanted.Name)
		if err != nil {
			return plan, err
		}
		wanted, wantedReports := splitProblemReportSettings(wanted)
		current, currentReports := splitProblemReportSettings(current)
		if wantedReports != nil {
			if err = database.applyProblemReportSettings(ctx, tx, wanted.Columns, wantedReports, currentReports); err != nil {
				return plan, err
			}
		}
		if _, err = database.advanceInstallationSeeds(ctx, tx, wanted, current); err != nil {
			return plan, err
		}
		// No other writer can have added rows since the preflight above.
		// Only discard extra trigger work. Preserve archived pending rows,
		// including duplicate notifications on the search queues.
		missing, conflict := compareInstallationRows(wanted, current)
		if conflict && isRestoreQueue(wanted.Name) && reflect.DeepEqual(current.Columns, wanted.Columns) {
			if _, err := tx.ExecContext(ctx, "DELETE FROM "+wanted.Name); err != nil {
				return plan, err
			}
			missing, conflict = wanted.Rows, false
		}
		if conflict && catalogSequenceCanAdvance(wanted, current) {
			value, parseErr := databaseArgument(wanted.Rows[0][1])
			if parseErr != nil {
				return plan, parseErr
			}
			result, updateErr := tx.ExecContext(ctx, database.bind("UPDATE catalog_event_sequence SET value=? WHERE id=1 AND value=0"), value)
			if updateErr != nil {
				return plan, updateErr
			}
			updated, updateErr := result.RowsAffected()
			if updateErr != nil || updated != 1 {
				return plan, ErrPortableCatalogConflict
			}
			continue
		}
		if conflict {
			return plan, ErrPortableCatalogConflict
		}
		if len(missing) == 0 {
			continue
		}
		missing, err = orderSelfReferencingRows(wanted, current, missing)
		if err != nil {
			return plan, err
		}
		columns := strings.Join(wanted.Columns, ",")
		for _, column := range wanted.Columns {
			if !validSnapshotIdentifier(column) {
				return plan, ErrPortableCatalogConflict
			}
		}
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(wanted.Columns)), ",")
		query := database.bind("INSERT INTO " + wanted.Name + " (" + columns + ") VALUES (" + placeholders + ")")
		for _, row := range missing {
			args := make([]any, len(row))
			for i, value := range row {
				args[i], err = databaseArgument(value)
				if err != nil {
					return plan, err
				}
			}
			if _, err = tx.ExecContext(ctx, query, args...); err != nil {
				return plan, fmt.Errorf("restore installation table %s: %w", wanted.Name, err)
			}
		}
	}
	// The restored catalog is not the one this server's featured snapshots
	// came from: drop them so every library is recalculated.
	if err = clearFeaturedCategoryStateTx(ctx, tx); err != nil {
		return plan, err
	}
	if err = tx.Commit(); err != nil {
		return plan, err
	}
	return plan, nil
}

func catalogSequenceCanAdvance(wanted, current InstallationDatabaseTable) bool {
	if wanted.Name != "catalog_event_sequence" || !reflect.DeepEqual(wanted.Columns, []string{"id", "value"}) || !reflect.DeepEqual(current.Columns, wanted.Columns) || len(wanted.Rows) != 1 || len(current.Rows) != 1 {
		return false
	}
	return current.Rows[0][0].Kind == "integer" && current.Rows[0][0].Value == "1" && current.Rows[0][1].Kind == "integer" && current.Rows[0][1].Value == "0" && wanted.Rows[0][0].Kind == "integer" && wanted.Rows[0][0].Value == "1" && wanted.Rows[0][1].Kind == "integer"
}

var installationSelfReferenceColumns = map[string]string{
	"catalog_entities": "parent_id",
	"operational_jobs": "parent_job_id",
}

func orderSelfReferencingRows(table, current InstallationDatabaseTable, rows [][]InstallationDatabaseValue) ([][]InstallationDatabaseValue, error) {
	parentColumn, ok := installationSelfReferenceColumns[table.Name]
	if !ok || len(rows) < 2 {
		return rows, nil
	}
	idIndex, parentIndex := -1, -1
	for index, column := range table.Columns {
		switch column {
		case "id":
			idIndex = index
		case parentColumn:
			parentIndex = index
		}
	}
	if idIndex < 0 || parentIndex < 0 {
		return nil, ErrPortableCatalogConflict
	}
	available := map[string]bool{}
	for _, row := range current.Rows {
		available[row[idIndex].Value] = true
	}
	pending := append([][]InstallationDatabaseValue(nil), rows...)
	ordered := make([][]InstallationDatabaseValue, 0, len(rows))
	for len(pending) > 0 {
		remaining := pending[:0]
		progress := false
		for _, row := range pending {
			parent := row[parentIndex]
			if parent.Kind != "null" && parent.Value != "" && !available[parent.Value] {
				remaining = append(remaining, row)
				continue
			}
			ordered = append(ordered, row)
			available[row[idIndex].Value] = true
			progress = true
		}
		if !progress {
			return nil, ErrPortableCatalogConflict
		}
		pending = remaining
	}
	return ordered, nil
}

func compareInstallationRows(wanted, current InstallationDatabaseTable) (missing [][]InstallationDatabaseValue, conflict bool) {
	if !reflect.DeepEqual(wanted.Columns, current.Columns) {
		return nil, true
	}
	// Search queues can contain multiple identical notifications.
	counts := make(map[string]int, len(current.Rows))
	for _, row := range current.Rows {
		payload, _ := json.Marshal(row)
		counts[string(payload)]++
	}
	for _, row := range wanted.Rows {
		payload, _ := json.Marshal(row)
		key := string(payload)
		if counts[key] == 0 {
			missing = append(missing, row)
		} else if counts[key] == 1 {
			delete(counts, key)
		} else {
			counts[key]--
		}
	}
	if len(counts) != 0 {
		return nil, true
	}
	sort.Slice(missing, func(i, j int) bool {
		a, _ := json.Marshal(missing[i])
		b, _ := json.Marshal(missing[j])
		return string(a) < string(b)
	})
	return missing, false
}
func databaseArgument(value InstallationDatabaseValue) (any, error) {
	switch value.Kind {
	case "null":
		return nil, nil
	case "string":
		return value.Value, nil
	case "bool":
		return strconv.ParseBool(value.Value)
	case "integer":
		return strconv.ParseInt(value.Value, 10, 64)
	case "number":
		return strconv.ParseFloat(value.Value, 64)
	default:
		return nil, errors.New("invalid installation database value")
	}
}
func validSnapshotIdentifier(value string) bool {
	if value == "" {
		return false
	}
	for index, r := range value {
		if !(r == '_' || r >= 'a' && r <= 'z' || index > 0 && r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}
