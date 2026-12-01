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

	"github.com/Velvet-Project/velvet-server/internal/langtag"
)

const (
	ProviderMarkerPending = "pending"
	ProviderMarkerApplied = "applied"
	ProviderMarkerSkipped = "skipped"
	ProviderMarkerRemoved = "removed"

	ProviderMarkerPolicySkip            = "skip"
	ProviderMarkerPolicyFill            = "fill"
	ProviderMarkerPolicyMerge           = "merge"
	ProviderMarkerPolicyExplicitReplace = "explicit_replace"
)

type ProviderMarkerItem struct {
	ID         string  `json:"id"`
	ProviderID string  `json:"providerId"`
	SceneID    string  `json:"sceneId"`
	ExternalID string  `json:"externalId"`
	ClaimID    string  `json:"claimId"`
	MarkerID   *string `json:"markerId"`
	Title      string  `json:"title"`
	// TitleLanguage is the provider's declared title language, or empty.
	TitleLanguage string          `json:"titleLanguage,omitempty"`
	Status        string          `json:"status"`
	Policy        string          `json:"policy"`
	StartMS       int64           `json:"startMs"`
	EndMS         int64           `json:"endMs"`
	EvidenceJSON  json.RawMessage `json:"evidence"`
	ObservedAt    time.Time       `json:"observedAt"`
	ReviewedAt    *time.Time      `json:"reviewedAt"`
	RemovedAt     *time.Time      `json:"removedAt"`
	ReviewedBy    string          `json:"reviewedBy"`
}

type ReviewProviderMarkersParams struct {
	ProviderID, SceneID, Policy, Actor string
	ExternalIDs                        []string
}

type markerSetClaimValue struct {
	Namespace, SceneExternalID, Cursor, Policy string
	Complete                                   bool
	Markers                                    []struct {
		ExternalID, Title string
		StartMS, EndMS    int64
	} `json:"markers"`
}

func (database *Database) accumulateProviderMarkerSetTx(ctx context.Context, tx *sql.Tx, provider MetadataProvider,
	sceneID, claimID string, valueJSON, evidenceJSON json.RawMessage, titleLanguage string, observedAt, now time.Time) error {
	var value markerSetClaimValue
	language, languageOK := langtag.Normalize(titleLanguage)
	if err := json.Unmarshal(valueJSON, &value); err != nil || value.Namespace != provider.Key || !languageOK ||
		strings.TrimSpace(value.SceneExternalID) == "" || len(value.Cursor) > 1024 || len(value.Markers) > 500 ||
		(value.Complete && value.Cursor != "") {
		return ErrMetadataClaimInvalid
	}
	active := make(map[string]struct{}, len(value.Markers))
	for _, marker := range value.Markers {
		marker.ExternalID, marker.Title = strings.TrimSpace(marker.ExternalID), strings.TrimSpace(marker.Title)
		if marker.ExternalID == "" || len(marker.ExternalID) > 191 || marker.Title == "" || len(marker.Title) > 240 ||
			marker.StartMS < 0 || marker.EndMS < marker.StartMS {
			return ErrMetadataClaimInvalid
		}
		if _, duplicate := active[marker.ExternalID]; duplicate {
			return ErrMetadataClaimInvalid
		}
		active[marker.ExternalID] = struct{}{}
		var id, existingTitle, status string
		var existingStart, existingEnd int64
		err := tx.QueryRowContext(ctx, database.bind(`SELECT id,title,start_ms,end_ms,status
			FROM metadata_provider_marker_items WHERE provider_id=? AND scene_id=? AND external_id=?`),
			provider.ID, sceneID, marker.ExternalID).Scan(&id, &existingTitle, &existingStart, &existingEnd, &status)
		if errors.Is(err, sql.ErrNoRows) {
			id, err = newUUIDv7()
			if err != nil {
				return err
			}
			_, err = tx.ExecContext(ctx, database.bind(`INSERT INTO metadata_provider_marker_items
				(id,provider_id,scene_id,external_id,marker_id,claim_id,title,title_language,start_ms,end_ms,status,policy,
				evidence_json,observed_at,reviewed_at,reviewed_by,removed_at)
				VALUES (?,?,?,?,NULL,?,?,?,?,?,?,'review',?,?,NULL,'',NULL)`), id, provider.ID, sceneID,
				marker.ExternalID, claimID, marker.Title, nullableString(language), marker.StartMS, marker.EndMS,
				ProviderMarkerPending, string(evidenceJSON), formatTime(observedAt))
		} else if err == nil {
			if existingTitle != marker.Title || existingStart != marker.StartMS || existingEnd != marker.EndMS {
				status = ProviderMarkerPending
			}
			_, err = tx.ExecContext(ctx, database.bind(`UPDATE metadata_provider_marker_items SET claim_id=?,title=?,
				title_language=?,start_ms=?,end_ms=?,status=?,evidence_json=?,observed_at=?,removed_at=NULL WHERE id=?`), claimID,
				marker.Title, nullableString(language), marker.StartMS, marker.EndMS, status, string(evidenceJSON),
				formatTime(observedAt), id)
		}
		if err != nil {
			return fmt.Errorf("upsert provider marker item: %w", err)
		}
	}
	if !value.Complete {
		for externalID := range active {
			// A marker seen on an earlier page is already remembered. ON CONFLICT
			// rather than an ignored error: a failed statement aborts a
			// PostgreSQL transaction.
			if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO metadata_provider_sync_seen
				(provider_id,entity_id,capability,external_id,observed_at) VALUES (?,?,?,?,?)
				ON CONFLICT DO NOTHING`), provider.ID, sceneID, "markers", externalID,
				formatTime(observedAt)); err != nil {
				return fmt.Errorf("remember paged provider marker: %w", err)
			}
		}
		return database.replaceMetadataProviderSyncCursorTx(ctx, tx, provider.ID, sceneID, "markers", value.Cursor, now)
	}
	seenRows, err := tx.QueryContext(ctx, database.bind(`SELECT external_id FROM metadata_provider_sync_seen
		WHERE provider_id=? AND entity_id=? AND capability=?`), provider.ID, sceneID, "markers")
	if err != nil {
		return fmt.Errorf("list paged provider markers: %w", err)
	}
	for seenRows.Next() {
		var externalID string
		if err := seenRows.Scan(&externalID); err != nil {
			_ = seenRows.Close()
			return fmt.Errorf("scan paged provider marker: %w", err)
		}
		active[externalID] = struct{}{}
	}
	if err := seenRows.Err(); err != nil {
		_ = seenRows.Close()
		return fmt.Errorf("iterate paged provider markers: %w", err)
	}
	if err := seenRows.Close(); err != nil {
		return fmt.Errorf("close paged provider markers: %w", err)
	}
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT id,external_id FROM metadata_provider_marker_items
		WHERE provider_id=? AND scene_id=? AND removed_at IS NULL`), provider.ID, sceneID)
	if err != nil {
		return fmt.Errorf("list provider markers for removal reconciliation: %w", err)
	}
	type removedCandidate struct{ id, externalID string }
	removed := []removedCandidate{}
	for rows.Next() {
		var item removedCandidate
		if err := rows.Scan(&item.id, &item.externalID); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan provider marker removal candidate: %w", err)
		}
		if _, ok := active[item.externalID]; !ok {
			removed = append(removed, item)
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate provider marker removal candidates: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close provider marker removal candidates: %w", err)
	}
	for _, item := range removed {
		if _, err := tx.ExecContext(ctx, database.bind(`UPDATE metadata_provider_marker_items
			SET status=?,removed_at=? WHERE id=?`), ProviderMarkerRemoved, formatTime(now), item.id); err != nil {
			return fmt.Errorf("reconcile removed provider marker: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM metadata_provider_sync_seen
		WHERE provider_id=? AND entity_id=? AND capability=?`), provider.ID, sceneID, "markers"); err != nil {
		return fmt.Errorf("clear paged provider markers: %w", err)
	}
	return database.replaceMetadataProviderSyncCursorTx(ctx, tx, provider.ID, sceneID, "markers", value.Cursor, now)
}

func (database *Database) GetMetadataProviderSyncCursor(ctx context.Context, providerID, entityID,
	capability string) (string, error) {
	if providerID == "" || entityID == "" || capability == "" {
		return "", ErrMetadataClaimInvalid
	}
	var cursor string
	err := database.sql.QueryRowContext(ctx, database.bind(`SELECT cursor_value FROM metadata_provider_sync_state
		WHERE provider_id=? AND entity_id=? AND capability=?`), providerID, entityID, capability).Scan(&cursor)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("get metadata provider cursor: %w", err)
	}
	return cursor, nil
}

func (database *Database) replaceMetadataProviderSyncCursorTx(ctx context.Context, tx *sql.Tx, providerID, entityID,
	capability, cursor string, now time.Time) error {
	result, err := tx.ExecContext(ctx, database.bind(`UPDATE metadata_provider_sync_state SET cursor_value=?,updated_at=?
		WHERE provider_id=? AND entity_id=? AND capability=?`), cursor, formatTime(now), providerID, entityID, capability)
	if err != nil {
		return fmt.Errorf("update metadata provider cursor: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("inspect metadata provider cursor update: %w", err)
	}
	if affected == 0 {
		if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO metadata_provider_sync_state
			(provider_id,entity_id,capability,cursor_value,updated_at) VALUES (?,?,?,?,?)`), providerID, entityID,
			capability, cursor, formatTime(now)); err != nil {
			return fmt.Errorf("create metadata provider cursor: %w", err)
		}
	}
	return nil
}

func (database *Database) ListProviderMarkers(ctx context.Context, providerID, sceneID, status string, limit int) ([]ProviderMarkerItem, error) {
	if providerID == "" || sceneID == "" || limit < 1 || limit > 500 ||
		(status != "" && status != ProviderMarkerPending && status != ProviderMarkerApplied && status != ProviderMarkerSkipped && status != ProviderMarkerRemoved) {
		return nil, ErrMetadataClaimInvalid
	}
	query := `SELECT id,provider_id,scene_id,external_id,marker_id,claim_id,title,title_language,start_ms,end_ms,
		status,policy,evidence_json,observed_at,reviewed_at,reviewed_by,removed_at FROM metadata_provider_marker_items
		WHERE provider_id=? AND scene_id=?`
	arguments := []any{providerID, sceneID}
	if status != "" {
		query += ` AND status=?`
		arguments = append(arguments, status)
	}
	query += ` ORDER BY start_ms,id LIMIT ?`
	arguments = append(arguments, limit)
	rows, err := database.sql.QueryContext(ctx, database.bind(query), arguments...)
	if err != nil {
		return nil, fmt.Errorf("list provider markers: %w", err)
	}
	defer rows.Close()
	items := []ProviderMarkerItem{}
	for rows.Next() {
		item, scanErr := scanProviderMarkerItem(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate provider markers: %w", err)
	}
	return items, nil
}

func (database *Database) ReviewProviderMarkers(ctx context.Context, params ReviewProviderMarkersParams) ([]ProviderMarkerItem, error) {
	params.Actor, params.Policy = strings.TrimSpace(params.Actor), strings.TrimSpace(params.Policy)
	if params.ProviderID == "" || params.SceneID == "" || params.Actor == "" || len(params.Actor) > 191 ||
		!validProviderMarkerPolicy(params.Policy) || len(params.ExternalIDs) > 200 || hasDuplicateStrings(params.ExternalIDs) {
		return nil, ErrMetadataClaimInvalid
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin provider marker review: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var providerLibrary, sceneLibrary string
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT library_id FROM metadata_providers WHERE id=?`), params.ProviderID).Scan(&providerLibrary); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrMetadataProviderNotFound
		}
		return nil, fmt.Errorf("find marker provider: %w", err)
	}
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT library_id FROM scenes WHERE id=?`), params.SceneID).Scan(&sceneLibrary); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrSceneNotFound
		}
		return nil, fmt.Errorf("find marker scene: %w", err)
	}
	if providerLibrary != sceneLibrary {
		return nil, ErrMetadataClaimInvalid
	}
	items, err := database.listProviderMarkersTx(ctx, tx, params.ProviderID, params.SceneID, params.ExternalIDs)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 || len(items) > 500 {
		return nil, ErrMetadataClaimInvalid
	}
	now := time.Now().UTC()
	for index := range items {
		item := &items[index]
		if item.Status == ProviderMarkerRemoved {
			return nil, ErrMetadataClaimInvalid
		}
		if params.Policy == ProviderMarkerPolicySkip {
			item.Status, item.Policy, item.ReviewedBy = ProviderMarkerSkipped, params.Policy, params.Actor
			item.ReviewedAt = &now
		} else {
			markerID, applyErr := database.applyProviderMarkerTx(ctx, tx, *item, params.Policy)
			if applyErr != nil {
				return nil, applyErr
			}
			item.MarkerID, item.Status, item.Policy, item.ReviewedBy = &markerID, ProviderMarkerApplied, params.Policy, params.Actor
			item.ReviewedAt = &now
		}
		if _, err := tx.ExecContext(ctx, database.bind(`UPDATE metadata_provider_marker_items SET marker_id=?,status=?,
			policy=?,reviewed_at=?,reviewed_by=? WHERE id=?`), item.MarkerID, item.Status, item.Policy,
			formatTime(now), item.ReviewedBy, item.ID); err != nil {
			return nil, fmt.Errorf("record provider marker review: %w", err)
		}
	}
	if err := database.insertMetadataProviderEvent(ctx, tx, MetadataProviderEvent{ProviderID: params.ProviderID,
		LibraryID: providerLibrary, Action: "markers_reviewed", Actor: params.Actor, EntityID: params.SceneID,
		DetailJSON: mustMetadataJSON(map[string]any{"policy": params.Policy, "count": len(items)}), OccurredAt: now}); err != nil {
		return nil, err
	}
	if err := database.enqueueCatalogChangedTx(ctx, tx, "catalog.markers", json.RawMessage(`{"operation":"provider_review"}`)); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit provider marker review: %w", err)
	}
	return items, nil
}

func (database *Database) listProviderMarkersTx(ctx context.Context, tx *sql.Tx, providerID, sceneID string,
	externalIDs []string) ([]ProviderMarkerItem, error) {
	query := `SELECT id,provider_id,scene_id,external_id,marker_id,claim_id,title,title_language,start_ms,end_ms,
		status,policy,evidence_json,observed_at,reviewed_at,reviewed_by,removed_at FROM metadata_provider_marker_items
		WHERE provider_id=? AND scene_id=?`
	arguments := []any{providerID, sceneID}
	if len(externalIDs) > 0 {
		query += ` AND external_id IN (` + strings.TrimSuffix(strings.Repeat("?,", len(externalIDs)), ",") + `)`
		for _, value := range externalIDs {
			arguments = append(arguments, value)
		}
	} else {
		query += ` AND status='pending'`
	}
	query += ` ORDER BY start_ms,id LIMIT 501`
	rows, err := tx.QueryContext(ctx, database.bind(query), arguments...)
	if err != nil {
		return nil, fmt.Errorf("load provider markers for review: %w", err)
	}
	defer rows.Close()
	items := []ProviderMarkerItem{}
	for rows.Next() {
		item, scanErr := scanProviderMarkerItem(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate provider marker review rows: %w", err)
	}
	return items, nil
}

func (database *Database) applyProviderMarkerTx(ctx context.Context, tx *sql.Tx, item ProviderMarkerItem, policy string) (string, error) {
	var markerID string
	if item.MarkerID != nil {
		err := tx.QueryRowContext(ctx, database.bind(`SELECT id FROM scene_markers WHERE id=? AND scene_id=?`), *item.MarkerID, item.SceneID).Scan(&markerID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", fmt.Errorf("find bound provider marker: %w", err)
		}
	}
	if markerID == "" {
		lower, upper := item.StartMS-500, item.StartMS+500
		if lower < 0 {
			lower = 0
		}
		if upper < item.StartMS {
			upper = item.StartMS
		}
		err := tx.QueryRowContext(ctx, database.bind(`SELECT id FROM scene_markers WHERE scene_id=?
			AND LOWER(title)=? AND start_ms BETWEEN ? AND ? ORDER BY start_ms,id LIMIT 1`), item.SceneID,
			strings.ToLower(item.Title), lower, upper).Scan(&markerID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", fmt.Errorf("find tolerant marker match: %w", err)
		}
	}
	if markerID == "" {
		var end *int64
		if item.EndMS > item.StartMS {
			value := item.EndMS
			end = &value
		}
		return database.createSceneMarkerTx(ctx, tx, CreateSceneMarkerParams{SceneID: item.SceneID, Title: item.Title,
			TitleLanguage: item.TitleLanguage, StartMS: item.StartMS, EndMS: end})
	}
	if policy == ProviderMarkerPolicyExplicitReplace || (policy == ProviderMarkerPolicyMerge && item.MarkerID != nil && *item.MarkerID == markerID) {
		title, language, start := item.Title, item.TitleLanguage, item.StartMS
		var end *int64
		if item.EndMS > item.StartMS {
			value := item.EndMS
			end = &value
		}
		if err := database.updateSceneMarkerTx(ctx, tx, markerID, UpdateSceneMarkerParams{Title: &title,
			TitleLanguage: &language, StartMS: &start, EndMS: &end}); err != nil {
			return "", err
		}
	}
	return markerID, nil
}

// fillTimestampTradeMarkersIfSceneEmptyTx matches the plugin Sync default:
// create markers when the scene has none, and leave an existing set alone.
func (database *Database) fillTimestampTradeMarkersIfSceneEmptyTx(ctx context.Context, tx *sql.Tx, provider MetadataProvider,
	sceneID string, now time.Time) error {
	if provider.claimAdapter() != metadataClaimsTimestampTrade {
		return nil
	}
	var existing int
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM scene_markers WHERE scene_id=?`), sceneID).Scan(&existing); err != nil {
		return fmt.Errorf("count scene markers before timestamp trade fill: %w", err)
	}
	if existing > 0 {
		return nil
	}
	items, err := database.listProviderMarkersTx(ctx, tx, provider.ID, sceneID, nil)
	if err != nil {
		return err
	}
	for index := range items {
		item := &items[index]
		markerID, applyErr := database.applyProviderMarkerTx(ctx, tx, *item, ProviderMarkerPolicyFill)
		if applyErr != nil {
			return applyErr
		}
		if _, err := tx.ExecContext(ctx, database.bind(`UPDATE metadata_provider_marker_items SET marker_id=?,status=?,
			policy=?,reviewed_at=?,reviewed_by=? WHERE id=?`), markerID, ProviderMarkerApplied, ProviderMarkerPolicyFill,
			formatTime(now), "system:timestamp-trade", item.ID); err != nil {
			return fmt.Errorf("record timestamp trade marker fill: %w", err)
		}
	}
	return nil
}

// BackfillMarkerTitleLanguages fills undetermined title languages from
// provenance. languages maps a plugin ID to its manifest's title language.
// Provider items take their plugin's language; a marker takes it from an
// applied item of that plugin whose title it still has. A language already
// set never changes. It returns the markers filled.
func (database *Database) BackfillMarkerTitleLanguages(ctx context.Context, languages map[string]string) (int64, error) {
	pluginIDs := make([]string, 0, len(languages))
	for pluginID := range languages {
		pluginIDs = append(pluginIDs, pluginID)
	}
	sort.Strings(pluginIDs)
	var filled int64
	for _, pluginID := range pluginIDs {
		language, ok := langtag.Normalize(languages[pluginID])
		if !ok || language == "" || pluginID == "" {
			continue
		}
		count, err := database.backfillPluginMarkerTitleLanguage(ctx, pluginID, language)
		if err != nil {
			return filled, err
		}
		filled += count
	}
	return filled, nil
}

func (database *Database) backfillPluginMarkerTitleLanguage(ctx context.Context, pluginID, language string) (int64, error) {
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin marker title language backfill: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, database.bind(`UPDATE metadata_provider_marker_items SET title_language=?
		WHERE title_language IS NULL AND provider_id IN
		(SELECT id FROM metadata_providers WHERE adapter_kind=? AND plugin_id=?)`),
		language, MetadataProviderAdapterPlugin, pluginID); err != nil {
		return 0, fmt.Errorf("backfill provider marker title languages: %w", err)
	}
	result, err := tx.ExecContext(ctx, database.bind(`UPDATE scene_markers SET title_language=?
		WHERE title_language IS NULL AND EXISTS (SELECT 1 FROM metadata_provider_marker_items item
		JOIN metadata_providers provider ON provider.id=item.provider_id
		WHERE item.marker_id=scene_markers.id AND item.status=? AND provider.adapter_kind=?
		AND provider.plugin_id=? AND LOWER(item.title)=LOWER(scene_markers.title))`),
		language, ProviderMarkerApplied, MetadataProviderAdapterPlugin, pluginID)
	if err != nil {
		return 0, fmt.Errorf("backfill marker title languages: %w", err)
	}
	filled, _ := result.RowsAffected()
	if filled > 0 {
		if err := database.enqueueCatalogChangedTx(ctx, tx, "catalog.markers",
			json.RawMessage(`{"operation":"title_languages"}`)); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit marker title language backfill: %w", err)
	}
	return filled, nil
}

func validProviderMarkerPolicy(value string) bool {
	return value == ProviderMarkerPolicySkip || value == ProviderMarkerPolicyFill || value == ProviderMarkerPolicyMerge ||
		value == ProviderMarkerPolicyExplicitReplace
}

func scanProviderMarkerItem(row rowScanner) (ProviderMarkerItem, error) {
	var item ProviderMarkerItem
	var markerID, language, reviewedAt, removedAt sql.NullString
	var evidence, observed string
	if err := row.Scan(&item.ID, &item.ProviderID, &item.SceneID, &item.ExternalID, &markerID, &item.ClaimID,
		&item.Title, &language, &item.StartMS, &item.EndMS, &item.Status, &item.Policy, &evidence, &observed, &reviewedAt,
		&item.ReviewedBy, &removedAt); err != nil {
		return ProviderMarkerItem{}, fmt.Errorf("scan provider marker item: %w", err)
	}
	item.EvidenceJSON = json.RawMessage(evidence)
	item.TitleLanguage = language.String
	if markerID.Valid {
		item.MarkerID = &markerID.String
	}
	var err error
	if item.ObservedAt, err = parseTime(observed); err != nil {
		return ProviderMarkerItem{}, fmt.Errorf("parse provider marker observed time: %w", err)
	}
	if reviewedAt.Valid {
		value, parseErr := parseTime(reviewedAt.String)
		if parseErr != nil {
			return ProviderMarkerItem{}, fmt.Errorf("parse provider marker reviewed time: %w", parseErr)
		}
		item.ReviewedAt = &value
	}
	if removedAt.Valid {
		value, parseErr := parseTime(removedAt.String)
		if parseErr != nil {
			return ProviderMarkerItem{}, fmt.Errorf("parse provider marker removed time: %w", parseErr)
		}
		item.RemovedAt = &value
	}
	return item, nil
}
