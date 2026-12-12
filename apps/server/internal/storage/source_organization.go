package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path"
	"strings"
	"time"
)

type SourceOrganization struct {
	DefaultTagIDs       []string           `json:"defaultTagIds,omitempty"`
	PreferredProviderID string             `json:"preferredProviderId,omitempty"`
	FolderRules         []SourceFolderRule `json:"folderRules,omitempty"`
}

type SourceFolderRule struct {
	Folder      string `json:"folder"`
	ContentType string `json:"contentType"`
}

// Nil preserves previous settings and {} clears them. Only references in this
// library may be saved. Recheck eligibility when scanning in case a referenced
// tag or provider is removed after these settings are saved.
func (db *Database) encodeSourceOrganization(ctx context.Context, tx *sql.Tx, params CreateLibrarySourceParams) (*string, error) {
	o := params.Organization
	if o == nil {
		return nil, nil
	}
	if len(o.DefaultTagIDs) > 32 || len(o.FolderRules) > 64 {
		return nil, ErrInvalidLibrarySource
	}
	seen := map[string]bool{}
	for _, rule := range o.FolderRules {
		folder := rule.Folder
		if seen[folder] || len(folder) > 1024 || folder == "." || folder == ".." || strings.HasPrefix(folder, "../") ||
			strings.TrimSpace(folder) != folder || path.Clean(folder) != folder || path.IsAbs(folder) || strings.ContainsAny(folder, "\\\x00") {
			return nil, ErrInvalidLibrarySource
		}
		switch rule.ContentType {
		case "mixed", "scene", "film", "gallery":
		default:
			return nil, ErrInvalidLibrarySource
		}
		seen[folder] = true
	}
	if len(o.DefaultTagIDs) > 0 {
		var n int
		if err := tx.QueryRowContext(ctx, db.bind(`SELECT COUNT(*) FROM catalog_entities
   WHERE library_id=? AND kind='tag' AND id=ANY(?::varchar[])`), params.LibraryID, o.DefaultTagIDs).Scan(&n); err != nil {
			return nil, err
		}
		if n != len(o.DefaultTagIDs) {
			return nil, ErrInvalidLibrarySource
		}
	}
	if o.PreferredProviderID != "" {
		eligible, args := metadataCapabilitySQL("p", func(c MetadataProviderCapabilities) bool { return c.SceneDiscovery })
		var found bool
		if err := tx.QueryRowContext(ctx, db.bind(`SELECT EXISTS(SELECT 1 FROM metadata_providers p
   WHERE p.library_id=? AND p.id=? AND `+eligible+`)`), append([]any{params.LibraryID, o.PreferredProviderID}, args...)...).Scan(&found); err != nil {
			return nil, err
		}
		if !found {
			return nil, ErrInvalidLibrarySource
		}
	}
	raw, err := json.Marshal(o)
	if err != nil {
		return nil, err
	}
	value := string(raw)
	return &value, nil
}

// Only SQL aliases from this package enter this expression. Bypass JSON work
// entirely for unconfigured locations, including all earlier installations.
func folderTypeSQL(source, location string) string {
	return fmt.Sprintf(`CASE WHEN %[1]s.organization_json <> '{}' THEN (
 SELECT rule->>'contentType' FROM jsonb_array_elements(%[1]s.organization_json::jsonb->'folderRules') rule
 WHERE starts_with(%[2]s.relative_path, (rule->>'folder') || '/')
 ORDER BY length(rule->>'folder') DESC LIMIT 1) END`, source, location)
}

// Defaults seed a new scanner title once. Never re-add removed tags on a
// rescan, or rewrite existing links when changing the location's defaults.
func (db *Database) scannerSourceDefaultsTx(ctx context.Context, tx *sql.Tx, location catalogLocation, sceneID string) (string, error) {
	var raw string
	if err := tx.QueryRowContext(ctx, db.bind(`SELECT s.organization_json FROM library_sources s
 JOIN library_source_memberships m ON m.source_id=s.id WHERE s.id=? AND m.library_id=?`), location.SourceID, location.LibraryID).Scan(&raw); err != nil {
		return "", err
	}
	if raw == "{}" {
		return "", nil
	}
	var organization SourceOrganization
	if err := json.Unmarshal([]byte(raw), &organization); err != nil {
		return "", err
	}
	for i, id := range organization.DefaultTagIDs {
		result, err := tx.ExecContext(ctx, db.bind(`INSERT INTO scene_entity_relationships(scene_id,entity_id,position)
   SELECT ?,id,? FROM catalog_entities WHERE library_id=? AND kind='tag' AND id=? ON CONFLICT DO NOTHING`), sceneID, i, location.LibraryID, id)
		if err != nil {
			return "", err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return "", err
		}
		if n > 0 {
			if err := db.sceneTagsChangedTx(ctx, tx, sceneID, id); err != nil {
				return "", err
			}
		}
	}
	return organization.PreferredProviderID, nil
}

// Resolve only a still-conflicting title. Avoid writing the displayed title
// back as an operator edit or changing any metadata or alias.
func (db *Database) ResolveSourceConflict(ctx context.Context, libraryID, sceneID, kind string) error {
	if kind != "scene" && kind != "film" {
		return ErrInvalidLibrarySource
	}
	result, err := db.sql.ExecContext(ctx, db.bind(`UPDATE scenes scene SET content_type_override=?,updated_at=?
  WHERE scene.library_id=? AND scene.id=? AND `+sceneContentTypeSQL+`='conflict'
  AND NOT EXISTS(SELECT 1 FROM scene_identity_merges im WHERE im.source_scene_id=scene.id)`),
		kind, formatTime(time.Now().UTC()), libraryID, sceneID)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return ErrSourceReviewChanged
	}
	return nil
}
