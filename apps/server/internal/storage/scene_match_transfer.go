package storage

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

var (
	ErrSceneMatchTransferLibraries = errors.New("two different library IDs are required")
	ErrSceneMatchTransferStale     = errors.New("scene match transfer inputs changed; run a new preview")
	ErrSceneMatchTransferEvent     = errors.New("scene match transfer event was not found")
	ErrSceneMatchTransferUndo      = errors.New("scene identities or their refresh targets changed after apply")
)

type SceneMatchTransferResult struct {
	EventID     string `json:"eventId,omitempty"`
	Attachments int    `json:"attachments"`
}

type sceneMatchTransferChange struct {
	Action           SceneMatchTransferAction
	RefreshBefore    *sceneMatchTransferRefresh
	IdentityRevision int64
	TitleBefore      string
	LinksBefore      []string
}

type sceneMatchTransferRefresh struct {
	NextRefreshAt, UpdatedAt, Purpose, TransferEventID string
	CoverRepull, Paced                                 bool
}

// PreviewSceneMatchTransfer takes a consistent snapshot without writing to the
// catalog. The edited or stale preview is rejected by ApplySceneMatchTransfer.
func (database *Database) PreviewSceneMatchTransfer(ctx context.Context, source, target string) (SceneMatchTransferPreview, error) {
	source, target = strings.TrimSpace(source), strings.TrimSpace(target)
	if !validSceneMatchTransferLibraries(source, target) {
		return SceneMatchTransferPreview{}, ErrSceneMatchTransferLibraries
	}
	tx, err := database.sql.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return SceneMatchTransferPreview{}, fmt.Errorf("begin scene match transfer preview: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	preview, _, err := database.planSceneMatchTransferTx(ctx, tx, source, target)
	return preview, err
}

// ApplySceneMatchTransfer rechecks the reviewed plan in the write transaction.
// Aliases, refresh enrollment, and the undo event commit together.
func (database *Database) ApplySceneMatchTransfer(ctx context.Context, reviewed SceneMatchTransferPreview) (SceneMatchTransferResult, error) {
	source, target := reviewed.SourceLibraryID, reviewed.TargetLibraryID
	if !validSceneMatchTransferLibraries(source, target) {
		return SceneMatchTransferResult{}, ErrSceneMatchTransferLibraries
	}
	if reviewed.Version != sceneMatchTransferVersion || len(reviewed.Fingerprint) != 64 {
		return SceneMatchTransferResult{}, ErrSceneMatchTransferStale
	}
	tx, err := database.sql.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return SceneMatchTransferResult{}, fmt.Errorf("begin scene match transfer: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	libraries := []string{source, target}
	slices.Sort(libraries)
	for _, library := range libraries {
		if err := database.lockLibraryIdentitiesTx(ctx, tx, library); err != nil {
			return SceneMatchTransferResult{}, err
		}
	}
	current, providers, err := database.planSceneMatchTransferTx(ctx, tx, source, target)
	if errors.Is(err, ErrLibraryNotFound) {
		return SceneMatchTransferResult{}, ErrSceneMatchTransferStale
	}
	if err != nil {
		return SceneMatchTransferResult{}, err
	}
	currentJSON, err := json.Marshal(current)
	if err != nil {
		return SceneMatchTransferResult{}, fmt.Errorf("encode current scene match transfer: %w", err)
	}
	reviewedJSON, err := json.Marshal(reviewed)
	if err != nil {
		return SceneMatchTransferResult{}, fmt.Errorf("encode reviewed scene match transfer: %w", err)
	}
	if !bytes.Equal(currentJSON, reviewedJSON) {
		return SceneMatchTransferResult{}, ErrSceneMatchTransferStale
	}
	if len(current.Attachments) == 0 {
		return SceneMatchTransferResult{}, nil
	}
	eventID, err := newUUIDv7()
	if err != nil {
		return SceneMatchTransferResult{}, err
	}
	now := time.Now().UTC()
	changes := make([]sceneMatchTransferChange, 0, len(current.Attachments))
	for _, action := range current.Attachments {
		change := sceneMatchTransferChange{Action: action}
		if err := tx.QueryRowContext(ctx, database.bind(`SELECT manual_identity_revision,title FROM scenes WHERE id=?`),
			action.TargetSceneID).Scan(&change.IdentityRevision, &change.TitleBefore); err != nil {
			return SceneMatchTransferResult{}, fmt.Errorf("read target scene identity before transfer: %w", err)
		}
		if action.ProviderID != "" {
			change.LinksBefore, err = database.sceneIDsTx(ctx, tx,
				`SELECT entity_id FROM scene_entity_relationships WHERE scene_id=? ORDER BY entity_id`, action.TargetSceneID)
			if err != nil {
				return SceneMatchTransferResult{}, fmt.Errorf("read target scene links before transfer: %w", err)
			}
		}
		change.RefreshBefore, err = database.sceneMatchTransferRefreshTx(ctx, tx, action)
		if err != nil {
			return SceneMatchTransferResult{}, err
		}
		item := MetadataMatchCandidate{ProviderID: action.ProviderID, LibraryID: target,
			EntityID: action.TargetSceneID, EntityKind: "scene", ExternalID: action.ExternalID}
		if err := database.acceptSceneMetadataMatchTx(ctx, tx, action.Namespace, item,
			providers[action.ProviderID].RefreshPolicy, now, true); err != nil {
			return SceneMatchTransferResult{}, err
		}
		if action.ProviderID != "" {
			if _, err := tx.ExecContext(ctx, database.bind(`UPDATE metadata_provider_refresh_targets SET scene_match_transfer_id=?
				WHERE provider_id=? AND entity_id=?`), eventID, action.ProviderID, action.TargetSceneID); err != nil {
				return SceneMatchTransferResult{}, fmt.Errorf("associate target refresh with scene match transfer: %w", err)
			}
		}
		changes = append(changes, change)
	}
	encoded, err := json.Marshal(changes)
	if err != nil {
		return SceneMatchTransferResult{}, fmt.Errorf("encode scene match transfer event: %w", err)
	}
	if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO scene_match_transfer_events
		(id,source_library_id,target_library_id,fingerprint,changes_json,applied_at) VALUES (?,?,?,?,?,?)`),
		eventID, source, target, current.Fingerprint, string(encoded), formatTime(now)); err != nil {
		return SceneMatchTransferResult{}, fmt.Errorf("record scene match transfer event: %w", err)
	}
	if err := database.enqueueCatalogChangedTx(ctx, tx, "catalog.metadata",
		json.RawMessage(`{"operation":"scene_match_transfer_applied"}`)); err != nil {
		return SceneMatchTransferResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return SceneMatchTransferResult{}, fmt.Errorf("commit scene match transfer: %w", err)
	}
	return SceneMatchTransferResult{EventID: eventID, Attachments: len(changes)}, nil
}

// UndoSceneMatchTransfer retracts the transferred identities and their
// provider claims, and restores the prior refresh enrollment. Scheduler
// progression keeps the transfer's ownership until an operator edits the match.
func (database *Database) UndoSceneMatchTransfer(ctx context.Context, eventID string) (SceneMatchTransferResult, error) {
	eventID = strings.TrimSpace(eventID)
	if eventID == "" || len(eventID) > 36 {
		return SceneMatchTransferResult{}, ErrSceneMatchTransferEvent
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return SceneMatchTransferResult{}, fmt.Errorf("begin scene match transfer undo: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var target, encoded, appliedAt string
	var undoneAt sql.NullString
	err = tx.QueryRowContext(ctx, database.bind(`SELECT target_library_id,changes_json,applied_at,undone_at
		FROM scene_match_transfer_events WHERE id=? FOR UPDATE`), eventID).Scan(&target, &encoded, &appliedAt, &undoneAt)
	if errors.Is(err, sql.ErrNoRows) {
		return SceneMatchTransferResult{}, ErrSceneMatchTransferEvent
	}
	if err != nil {
		return SceneMatchTransferResult{}, fmt.Errorf("read scene match transfer event: %w", err)
	}
	if undoneAt.Valid {
		return SceneMatchTransferResult{EventID: eventID}, nil
	}
	if err := database.lockLibraryIdentitiesTx(ctx, tx, target); err != nil {
		return SceneMatchTransferResult{}, err
	}
	var changes []sceneMatchTransferChange
	if err := json.Unmarshal([]byte(encoded), &changes); err != nil {
		return SceneMatchTransferResult{}, fmt.Errorf("decode scene match transfer event: %w", err)
	}
	for _, change := range changes {
		if err := database.undoSceneMatchTransferChangeTx(ctx, tx, target, eventID, appliedAt, change); err != nil {
			return SceneMatchTransferResult{}, err
		}
	}
	if _, err := tx.ExecContext(ctx, database.bind(`UPDATE scene_match_transfer_events SET undone_at=? WHERE id=?`),
		formatTime(time.Now().UTC()), eventID); err != nil {
		return SceneMatchTransferResult{}, fmt.Errorf("record scene match transfer undo: %w", err)
	}
	if err := database.enqueueCatalogChangedTx(ctx, tx, "catalog.metadata",
		json.RawMessage(`{"operation":"scene_match_transfer_undone"}`)); err != nil {
		return SceneMatchTransferResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return SceneMatchTransferResult{}, fmt.Errorf("commit scene match transfer undo: %w", err)
	}
	return SceneMatchTransferResult{EventID: eventID, Attachments: len(changes)}, nil
}

func (database *Database) undoSceneMatchTransferChangeTx(ctx context.Context, tx *sql.Tx, target, eventID, appliedAt string,
	change sceneMatchTransferChange) error {
	action := change.Action
	var revision int64
	// Not FOR UPDATE: a search would skip the scene and miss an edit committed before the undo. The
	// undo changes no key, and provider writes wait for the library identity lock its caller holds.
	err := tx.QueryRowContext(ctx, database.bind(`SELECT manual_identity_revision FROM scenes WHERE id=? AND library_id=? FOR NO KEY UPDATE`),
		action.TargetSceneID, target).Scan(&revision)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && revision != change.IdentityRevision) {
		return ErrSceneMatchTransferUndo
	}
	if err != nil {
		return fmt.Errorf("read target scene identity for transfer undo: %w", err)
	}
	current, err := database.sceneMatchTransferRefreshTx(ctx, tx, action)
	if err != nil {
		return err
	}
	if current != nil && current.TransferEventID != eventID {
		return ErrSceneMatchTransferUndo
	}
	if err := database.lockSceneAliasTx(ctx, tx, action.Namespace, action.ExternalID); err != nil {
		return err
	}
	at, err := parseTime(appliedAt)
	if err != nil {
		return fmt.Errorf("read scene match transfer time: %w", err)
	}
	item := MetadataMatchCandidate{ProviderID: action.ProviderID, LibraryID: target,
		EntityID: action.TargetSceneID, EntityKind: "scene", ExternalID: action.ExternalID}
	removed, err := database.detachSceneMetadataMatchTx(ctx, tx, action.Namespace, item,
		sceneMatchRetraction{since: appliedAt, sinceKey: observedOrderKey(at), titleBefore: change.TitleBefore, linksBefore: change.LinksBefore})
	if err != nil {
		return err
	}
	if !removed {
		return ErrSceneMatchTransferUndo
	}
	if action.ProviderID == "" {
		return nil
	}
	before := change.RefreshBefore
	if before == nil {
		return deleteMetadataRefreshTargetTx(ctx, tx, database, action.ProviderID, action.TargetSceneID)
	}
	if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO metadata_provider_refresh_targets
		(provider_id,library_id,entity_id,next_refresh_at,updated_at,purpose,cover_repull,paced,scene_match_transfer_id)
		VALUES (?,?,?,?,?,?,?,?,?) ON CONFLICT (provider_id,entity_id) DO UPDATE SET
		next_refresh_at=excluded.next_refresh_at,updated_at=excluded.updated_at,purpose=excluded.purpose,
		cover_repull=excluded.cover_repull,paced=excluded.paced,scene_match_transfer_id=excluded.scene_match_transfer_id`),
		action.ProviderID, target, action.TargetSceneID, before.NextRefreshAt, before.UpdatedAt,
		before.Purpose, before.CoverRepull, before.Paced, before.TransferEventID); err != nil {
		return fmt.Errorf("restore scene match transfer refresh target: %w", err)
	}
	return nil
}

func (database *Database) sceneMatchTransferRefreshTx(ctx context.Context, tx *sql.Tx,
	action SceneMatchTransferAction) (*sceneMatchTransferRefresh, error) {
	if action.ProviderID == "" {
		return nil, nil
	}
	var row sceneMatchTransferRefresh
	err := tx.QueryRowContext(ctx, database.bind(`SELECT next_refresh_at,updated_at,purpose,cover_repull,paced,scene_match_transfer_id
		FROM metadata_provider_refresh_targets WHERE provider_id=? AND entity_id=? FOR UPDATE`),
		action.ProviderID, action.TargetSceneID).Scan(&row.NextRefreshAt, &row.UpdatedAt, &row.Purpose, &row.CoverRepull, &row.Paced, &row.TransferEventID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read scene match transfer refresh target: %w", err)
	}
	return &row, nil
}

func validSceneMatchTransferLibraries(source, target string) bool {
	return source != "" && target != "" && len(source) <= 36 && len(target) <= 36 && source != target
}

type sceneMatchTransferRefreshContextKey struct{}

// WithSceneMatchTransferRefresh binds a provider result to the scheduled
// enrollment that requested it, including when undo races an in-flight fetch.
func WithSceneMatchTransferRefresh(ctx context.Context, eventID string) context.Context {
	return context.WithValue(ctx, sceneMatchTransferRefreshContextKey{}, eventID)
}

func (database *Database) SceneMatchTransferRefreshActive(ctx context.Context, providerID, sceneID, eventID string) (bool, error) {
	return database.sceneMatchTransferRefreshActive(ctx, database.sql, providerID, sceneID, eventID)
}

func (database *Database) sceneMatchTransferRefreshActive(ctx context.Context, reader sqlWriter, providerID, sceneID, eventID string) (bool, error) {
	var active bool
	err := reader.QueryRowContext(ctx, database.bind(`SELECT EXISTS (SELECT 1 FROM metadata_provider_refresh_targets
		WHERE provider_id=? AND entity_id=? AND scene_match_transfer_id=?)`), providerID, sceneID, eventID).Scan(&active)
	if err != nil {
		return false, fmt.Errorf("check scene match transfer refresh ownership: %w", err)
	}
	return active, nil
}

// releaseRemovedSceneMatchTransfersTx drops the refresh enrollment a scene
// match transfer still owns on sceneID once an operator edit has removed the
// alias that transfer attached, as Match Review's unmatch does. Otherwise the
// queued refresh keeps its transfer ownership, searches without the alias and
// can attach the removed identity again. An enrollment whose transferred alias
// the edit kept is left alone.
func (database *Database) releaseRemovedSceneMatchTransfersTx(ctx context.Context, tx *sql.Tx, sceneID string) error {
	type owned struct{ providerID, eventID string }
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT provider_id,scene_match_transfer_id
		FROM metadata_provider_refresh_targets WHERE entity_id=? AND scene_match_transfer_id<>''`), sceneID)
	if err != nil {
		return fmt.Errorf("find scene match transfer refreshes: %w", err)
	}
	var enrolments []owned
	for rows.Next() {
		var item owned
		if err := rows.Scan(&item.providerID, &item.eventID); err != nil {
			_ = rows.Close()
			return fmt.Errorf("read scene match transfer refresh: %w", err)
		}
		enrolments = append(enrolments, item)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("find scene match transfer refreshes: %w", err)
	}
	for _, item := range enrolments {
		var encoded string
		if err := tx.QueryRowContext(ctx, database.bind(`SELECT changes_json FROM scene_match_transfer_events WHERE id=?`),
			item.eventID).Scan(&encoded); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			return fmt.Errorf("read scene match transfer event: %w", err)
		}
		var changes []sceneMatchTransferChange
		if err := json.Unmarshal([]byte(encoded), &changes); err != nil {
			return fmt.Errorf("decode scene match transfer event: %w", err)
		}
		for _, change := range changes {
			action := change.Action
			if action.TargetSceneID != sceneID || action.ProviderID != item.providerID {
				continue
			}
			var kept bool
			if err := tx.QueryRowContext(ctx, database.bind(`SELECT EXISTS (SELECT 1 FROM scene_external_aliases
				WHERE scene_id=? AND namespace=? AND external_id=?)`), sceneID, action.Namespace, action.ExternalID).Scan(&kept); err != nil {
				return fmt.Errorf("check transferred scene alias: %w", err)
			}
			if !kept {
				if err := deleteMetadataRefreshTargetTx(ctx, tx, database, item.providerID, sceneID); err != nil {
					return err
				}
			}
			break
		}
	}
	return nil
}
