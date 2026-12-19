package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

type ProvisionalTitleQuery struct {
	Kind   string
	Search string
	After  string
	Limit  int
}

// ProvisionalTitle is a browse hint only. Its inventory ID is never a scene,
// rendition or blob ID. Only the scanner receives the source-relative path.
type ProvisionalTitle struct {
	ID             string   `json:"id"`
	Title          string   `json:"title"`
	StudioName     string   `json:"studioName,omitempty"`
	ReleaseDate    string   `json:"releaseDate,omitempty"`
	ReleaseYear    int      `json:"releaseYear,omitempty"`
	PerformerNames []string `json:"performerNames,omitempty"`
	Resolution     string   `json:"resolution,omitempty"`
	SizeBytes      int64    `json:"sizeBytes"`
	SourceID       string   `json:"-"`
	RelativePath   string   `json:"-"`
	ModifiedAt     string   `json:"-"`
	ScanID         string   `json:"-"`
	SceneID        string   `json:"-"`
	Status         string   `json:"-"`
}

const provisionalSource = ` FROM scan_inventory_entries i JOIN library_sources s ON s.id=i.source_id
 WHERE i.library_id=? AND i.available AND s.enabled AND NOT s.system_managed
 AND s.content_type <> 'gallery' AND i.size_bytes>0
 AND lower(i.relative_path) ~ '\.(mp4|mkv|webm|mov|m4v|avi|wmv|flv|mpg|mpeg|ts|m2ts|mts|vob|3gp|ogv|asf|divx|rm|rmvb)$'`

// Never advertise a replaced file as a new title, including locations that
// were deliberately excluded from the catalog.
const newVideo = `i.blob_id IS NULL AND i.verified_at IS NULL AND NOT EXISTS (
 SELECT 1 FROM file_locations f WHERE f.source_id=i.source_id AND f.path_hash=i.path_hash)`

func (t ProvisionalTitle) reference() string {
	version := sha256.Sum256([]byte(fmt.Sprintf("%s/%d/%s", t.ID, t.SizeBytes, t.ModifiedAt)))
	return fmt.Sprintf("%s.%x", t.ID, version[:12])
}

func (db *Database) ListProvisionalTitles(ctx context.Context, libraryID string, scanIDs []string, q ProvisionalTitleQuery) ([]ProvisionalTitle, error) {
	items := []ProvisionalTitle{}
	if len(scanIDs) == 0 {
		return items, nil
	}
	args := append([]any{libraryID}, appendStringArguments(scanIDs)...)
	// Only match the basename. Directory names may be private, and release
	// names commonly separate words with dots or underscores.
	filter := ""
	if q.Search != "" {
		filter = ` AND strpos(translate(lower(regexp_replace(i.relative_path, '^.*/', '')), '._-', '   '), translate(lower(?), '._-', '   '))>0`
		args = append(args, q.Search)
	}
	args = append(args, q.Kind, q.After, q.Limit)
	rows, err := db.sql.QueryContext(ctx, db.bind(`SELECT i.id,i.relative_path,i.size_bytes,i.modified_at`+provisionalSource+" AND "+newVideo+
		` AND i.last_scan_id IN (`+strings.TrimSuffix(strings.Repeat("?,", len(scanIDs)), ",")+`)`+filter+`
 AND (CASE WHEN s.content_type='film' THEN 'film' ELSE 'scene' END)=?
 AND i.id>? ORDER BY i.id LIMIT ?`), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var t ProvisionalTitle
		var path string
		if err := rows.Scan(&t.ID, &path, &t.SizeBytes, &t.ModifiedAt); err != nil {
			return nil, err
		}
		t.ID = t.reference()
		// Reuse the canonical grammar without creating any metadata claims.
		name := scannerName(path, InspectionResult{})
		t.Title = name.Title
		t.StudioName, t.PerformerNames = name.Studio, name.Performers
		t.ReleaseDate, t.ReleaseYear = name.Date, name.Year
		t.Resolution = name.Technical.Resolution
		items = append(items, t)
	}
	return items, rows.Err()
}

// A play intent is bound to the observed file version. A replacement at
// the same path must never silently satisfy an earlier viewer's request.
func (db *Database) ProvisionalTitle(ctx context.Context, libraryID, id string) (ProvisionalTitle, error) {
	var t ProvisionalTitle
	raw, _, _ := strings.Cut(id, ".")
	var blob string
	err := db.sql.QueryRowContext(ctx, db.bind(`SELECT i.id,i.last_scan_id,i.source_id,i.relative_path,i.size_bytes,i.modified_at,COALESCE(i.blob_id,'')`+provisionalSource+`
 AND i.id=? AND (i.verified_at IS NOT NULL OR (`+newVideo+`))`), libraryID, raw).Scan(&t.ID, &t.ScanID, &t.SourceID, &t.RelativePath, &t.SizeBytes, &t.ModifiedAt, &blob)
	if errors.Is(err, sql.ErrNoRows) {
		return t, ErrScanJobNotFound
	}
	if err != nil {
		return t, err
	}
	if t.reference() != id {
		return t, ErrScanJobNotFound
	}
	t.ID = id
	t.Status = "queued"
	if blob != "" {
		var inspection string
		err = db.sql.QueryRowContext(ctx, db.bind(`SELECT COALESCE(sr.scene_id,''),mi.status
   FROM media_inspections mi LEFT JOIN scanner_renditions sr ON sr.blob_id=mi.blob_id AND sr.library_id=?
   WHERE mi.blob_id=? AND EXISTS (SELECT 1 FROM file_locations f WHERE f.library_id=?
       AND f.source_id=? AND f.path_hash=? AND f.blob_id=mi.blob_id AND f.available AND NOT f.catalog_excluded)`),
			libraryID, blob, libraryID, t.SourceID, hashLocator(t.RelativePath)).Scan(&t.SceneID, &inspection)
		if errors.Is(err, sql.ErrNoRows) {
			return t, ErrScanJobNotFound
		}
		if err != nil {
			return t, err
		}
		t.Status = "inspecting"
		if t.SceneID != "" {
			t.Status = "ready"
		} else if inspection == string(InspectionFailed) || inspection == string(InspectionCompleted) {
			t.Status = "unavailable"
		}
	}
	return t, nil
}
