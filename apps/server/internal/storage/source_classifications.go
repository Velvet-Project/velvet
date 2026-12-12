package storage

import (
	"context"
	"errors"
	"path"
	"sort"
	"strings"
	"time"
)

var ErrSourceReviewChanged = errors.New("location changed since review")

type SourceSuggestion struct {
	SourceID    string `json:"sourceId"`
	Name        string `json:"name"`
	Locator     string `json:"locator"`
	Revision    string `json:"revision"`
	ContentType string `json:"contentType"`
	TitleCount  int    `json:"titleCount"`
	SuggestVR   bool   `json:"suggestVR"`
}

type SourceChoice struct {
	SourceID    string `json:"sourceId"`
	Revision    string `json:"revision"`
	ContentType string `json:"contentType"`
	EnableVR    bool   `json:"enableVR"`
}

// The standard media mount uses one category per root. Child directories
// describe collections or versions and do not override that category.
func suggestSourceType(locator string) (string, bool) {
	normalized := path.Clean(strings.ReplaceAll(strings.ToLower(locator), `\`, "/"))
	if relative, ok := strings.CutPrefix(normalized, "/media/"); ok {
		root, _, _ := strings.Cut(relative, "/")
		switch root {
		case "vr":
			return "scene", true
		case "scenes":
			return "scene", false
		case "movies":
			return "film", false
		}
	}
	// Other layouts may still have recognizable, unambiguous folder names.
	kind := ""
	vr := false
	for _, part := range strings.Split(normalized, "/") {
		var next string
		switch part {
		case "movies", "movie", "films", "film":
			next = "film"
		case "scenes", "scene":
			next = "scene"
		case "galleries", "gallery":
			next = "gallery"
		case "vr":
			vr = true
			continue
		default:
			continue
		}
		if kind != "" && kind != next {
			kind = "mixed"
		} else {
			kind = next
		}
	}
	if kind == "" {
		kind = "mixed"
	}
	return kind, vr && kind != "gallery"
}

func (db *Database) ReviewSourceTypes(ctx context.Context, libraryID string) ([]SourceSuggestion, error) {
	if _, err := db.GetLibrary(ctx, libraryID); err != nil {
		return nil, err
	}
	rows, err := db.sql.QueryContext(ctx, db.bind(`SELECT s.id,s.name,s.locator,s.updated_at,s.vr_library,
		COUNT(DISTINCT sc.id) FILTER (WHERE `+folderTypeSQL("s", "f")+` IS NULL)
		FROM library_sources s JOIN library_source_memberships m ON m.source_id=s.id
		LEFT JOIN file_locations f ON f.source_id=s.id AND f.library_id=m.library_id AND f.available
		LEFT JOIN renditions r ON r.blob_id=f.blob_id
		LEFT JOIN presentations p ON p.id=r.presentation_id
		LEFT JOIN editions e ON e.id=p.edition_id
		LEFT JOIN scenes sc ON sc.id=e.scene_id AND sc.library_id=m.library_id
			AND sc.content_type_override IS NULL
			AND NOT EXISTS (SELECT 1 FROM scene_identity_merges im WHERE im.source_scene_id=sc.id)
		WHERE m.library_id=? AND s.enabled AND NOT s.system_managed AND s.content_type='mixed'
			AND s.kind='filesystem'
		GROUP BY s.id ORDER BY s.name,s.id`), libraryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []SourceSuggestion{}
	for rows.Next() {
		var item SourceSuggestion
		var vr bool
		if err := rows.Scan(&item.SourceID, &item.Name, &item.Locator, &item.Revision, &vr, &item.TitleCount); err != nil {
			return nil, err
		}
		item.ContentType, item.SuggestVR = suggestSourceType(item.Locator)
		item.SuggestVR = item.SuggestVR && !vr
		items = append(items, item)
	}
	return items, rows.Err()
}

func (db *Database) ApplySourceTypes(ctx context.Context, libraryID string, choices []SourceChoice) error {
	if len(choices) == 0 || len(choices) > 500 {
		return ErrInvalidLibrarySource
	}
	// Take row locks in a stable order across overlapping reviews.
	sort.Slice(choices, func(i, j int) bool { return choices[i].SourceID < choices[j].SourceID })
	for i, c := range choices {
		if c.SourceID == "" || c.Revision == "" || (i > 0 && choices[i-1].SourceID == c.SourceID) ||
			(c.ContentType != "scene" && c.ContentType != "film" && c.ContentType != "gallery" && !(c.ContentType == "mixed" && c.EnableVR)) {
			return ErrInvalidLibrarySource
		}
	}
	if _, err := db.GetLibrary(ctx, libraryID); err != nil {
		return err
	}
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, c := range choices {
		result, err := tx.ExecContext(ctx, db.bind(`UPDATE library_sources s SET content_type=?,vr_library=s.vr_library OR ?,updated_at=?
			FROM library_source_memberships m WHERE m.source_id=s.id AND m.library_id=?
			AND s.id=? AND s.updated_at=? AND s.content_type='mixed'
			AND s.enabled AND NOT s.system_managed AND s.kind='filesystem'`),
			c.ContentType, c.EnableVR, formatTime(time.Now().UTC()), libraryID, c.SourceID, c.Revision)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrSourceReviewChanged
		}
	}
	return tx.Commit()
}
