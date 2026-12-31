package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/contentcategory"
)

type DiscoveryKind string

const (
	DiscoveryScene     DiscoveryKind = "scene"
	DiscoveryImage     DiscoveryKind = "image"
	DiscoveryGallery   DiscoveryKind = "gallery"
	DiscoveryPerformer DiscoveryKind = "performer"
	DiscoveryStudio    DiscoveryKind = "studio"
	DiscoveryTag       DiscoveryKind = "tag"
	DiscoveryGroup     DiscoveryKind = "group"
	DiscoveryMarker    DiscoveryKind = "marker"
	DiscoveryFile      DiscoveryKind = "file"
	DiscoveryFolder    DiscoveryKind = "folder"
)

var ErrDiscoveryInvalid = errors.New("invalid catalog discovery request")

var allDiscoveryKinds = []DiscoveryKind{
	DiscoveryScene, DiscoveryImage, DiscoveryGallery, DiscoveryPerformer, DiscoveryStudio,
	DiscoveryTag, DiscoveryGroup, DiscoveryMarker, DiscoveryFile, DiscoveryFolder,
}

type SearchCatalogParams struct {
	ResultMode         string // Blank browse can request items or counts independently.
	LibraryID          string
	TargetID           string
	Query              string
	QueryMode          string
	DescriptionState   string
	ParentID           string
	IncludeDescendants bool
	Kinds              []DiscoveryKind
	Sort               string
	Direction          string
	AfterValue         string
	AfterKind          DiscoveryKind
	AfterID            string
	// AfterScore is a relevance cursor's score.
	AfterScore int64
	HasCursor  bool
	Limit      int
	// PerKindLimit, under relevance, keeps at most that many results of each kind.
	PerKindLimit int
	// Category keeps the scenes it lists and the performers and studios with such a scene.
	Category contentcategory.Category
	// The excluded scenes, and the entities whose scenes are excluded with them.
	ExcludeSceneIDs, ExcludePerformerIDs, ExcludeStudioIDs, ExcludeTagIDs []string
	// Corrections are a cursor's: the corrections its first page used, by query word.
	Corrections map[string][]DiscoveryCorrection
}

// DiscoverySortRelevance orders best match first; it is the default when a query is given.
const DiscoverySortRelevance = "relevance"

// discoveryMaxWords bounds the words of a query each result must match.
const discoveryMaxWords = 8

type DiscoveryResult struct {
	Kind                           DiscoveryKind
	ID, Title, Subtitle, SortValue string
	CreatedAt, UpdatedAt           time.Time
	// MatchedAlias is, for a performer, studio, tag or group the query matched by an alias and
	// not its name or description, the alias that matched.
	MatchedAlias string
	// Score is the relevance score, under the relevance sort.
	Score int64
}

type DiscoveryCount struct {
	Kind  DiscoveryKind
	Total int64
}

type DiscoveryPage struct {
	Items   []DiscoveryResult
	Counts  []DiscoveryCount
	HasMore bool
	// Corrections are those the page used, for its cursor to carry.
	Corrections map[string][]DiscoveryCorrection
}

type CatalogStatistics struct {
	Scenes             int64 `json:"scenes"`
	Editions           int64 `json:"editions"`
	Presentations      int64 `json:"presentations"`
	Renditions         int64 `json:"renditions"`
	Blobs              int64 `json:"blobs"`
	Locations          int64 `json:"locations"`
	AvailableLocations int64 `json:"availableLocations"`
	AvailableBytes     int64 `json:"availableBytes"`
	Images             int64 `json:"images"`
	Galleries          int64 `json:"galleries"`
	Performers         int64 `json:"performers"`
	Studios            int64 `json:"studios"`
	Tags               int64 `json:"tags"`
	Groups             int64 `json:"groups"`
	Markers            int64 `json:"markers"`
}

func (database *Database) SearchCatalog(ctx context.Context, params SearchCatalogParams) (DiscoveryPage, error) {
	params.LibraryID = strings.TrimSpace(params.LibraryID)
	params.TargetID = strings.TrimSpace(params.TargetID)
	params.Query = strings.TrimSpace(params.Query)
	params.QueryMode = strings.ToLower(strings.TrimSpace(params.QueryMode))
	params.DescriptionState = strings.ToLower(strings.TrimSpace(params.DescriptionState))
	params.ParentID = strings.TrimSpace(params.ParentID)
	params.Sort = strings.TrimSpace(params.Sort)
	params.Direction = strings.ToLower(strings.TrimSpace(params.Direction))
	if len(params.Kinds) == 0 {
		params.Kinds = append([]DiscoveryKind(nil), allDiscoveryKinds...)
	}
	if params.Sort == "" && params.Query != "" {
		params.Sort = DiscoverySortRelevance
	} else if params.Sort == "" {
		params.Sort = "name"
	}
	relevance := params.Sort == DiscoverySortRelevance
	if params.Direction == "" {
		params.Direction = "asc"
	}
	if params.QueryMode == "" {
		params.QueryMode = "contains"
	}
	if params.DescriptionState == "" {
		params.DescriptionState = "any"
	}
	_, categoryValid := contentcategory.Parse(string(params.Category))
	browse := params.Query == "" && params.TargetID == ""
	if (params.ResultMode != "" && params.ResultMode != "both" && (!browse || (params.ResultMode != "items" && params.ResultMode != "counts"))) ||
		params.LibraryID == "" || len(params.Query) > 500 || params.Limit < 1 || params.Limit > 200 ||
		(params.TargetID != "" && !isUUID(params.TargetID)) ||
		(params.Sort != "name" && params.Sort != "created_at" && params.Sort != "updated_at" && !relevance) ||
		(relevance && params.Query == "") || params.PerKindLimit < 0 || params.PerKindLimit > 50 ||
		(params.PerKindLimit > 0 && (!relevance || params.HasCursor)) || !categoryValid ||
		len(params.ExcludeSceneIDs) > 200 || len(params.ExcludePerformerIDs) > 50 ||
		len(params.ExcludeStudioIDs) > 50 || len(params.ExcludeTagIDs) > 50 ||
		(params.QueryMode != "contains" && params.QueryMode != "prefix" && params.QueryMode != "equals") ||
		(params.DescriptionState != "any" && params.DescriptionState != "present" && params.DescriptionState != "missing") ||
		(params.Direction != "asc" && params.Direction != "desc") || !validDiscoveryKinds(params.Kinds) ||
		(params.IncludeDescendants && params.ParentID == "") ||
		(params.ParentID != "" && !onlyEntityDiscoveryKinds(params.Kinds)) ||
		(params.HasCursor && ((!relevance && params.AfterValue == "") || !validDiscoveryKind(params.AfterKind) ||
			strings.TrimSpace(params.AfterID) == "")) {
		return DiscoveryPage{}, ErrDiscoveryInvalid
	}
	if _, err := database.GetLibrary(ctx, params.LibraryID); err != nil {
		return DiscoveryPage{}, err
	}
	if err := database.followMerges(ctx, &params.ExcludeSceneIDs, &params.ExcludePerformerIDs, &params.ExcludeStudioIDs, &params.ExcludeTagIDs); err != nil {
		return DiscoveryPage{}, err
	}
	if params.ParentID != "" {
		var parentID string
		if err := database.sql.QueryRowContext(ctx, database.bind(`SELECT id FROM catalog_entities
			WHERE library_id=? AND id=?`), params.LibraryID, params.ParentID).Scan(&parentID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return DiscoveryPage{}, ErrCatalogEntityNotFound
			}
			return DiscoveryPage{}, fmt.Errorf("validate catalog discovery hierarchy root: %w", err)
		}
	}
	// The scene description filter reads the search documents; a contains query drains as it folds.
	if params.DescriptionState != "any" && (params.QueryMode != "contains" || params.Query == "") &&
		slices.Contains(params.Kinds, DiscoveryScene) {
		if err := database.refreshSearchDocumentsForRead(ctx); err != nil {
			return DiscoveryPage{}, err
		}
	}
	match, err := database.discoveryMatchFor(ctx, params, relevance)
	if err != nil {
		return DiscoveryPage{}, err
	}

	// Blank browse counts and sorts the same images. Evaluate gallery and source
	// visibility once, without spooling the much larger union of files and markers.
	shareImages := browse && slices.Contains(params.Kinds, DiscoveryImage)

	var reader queryer = database.sql
	var tx *sql.Tx
	if shareImages {
		// Read the same refreshed membership as the image browser and statistics.
		// Keep the live predicate as the fallback on refresh contention.
		tx, err = database.browseSnapshot(ctx, "image")
		if err != nil {
			return DiscoveryPage{}, err
		}
		if tx != nil {
			defer tx.Rollback()
			reader = tx
		}
	}
	branches := discoveryBranches(params, match, tx != nil)
	var query string
	var pageArgs []any
	if browse {
		query, pageArgs = discoveryBrowsePage(branches, params, tx != nil)
	} else {
		base, baseArgs := discoveryUnion(branches, params.Query == "")
		conditions := make([]string, 0, 2)
		args := append([]any(nil), baseArgs...)
		if params.TargetID != "" {
			conditions = append(conditions, "id=?")
			args = append(args, params.TargetID)
		}
		if params.DescriptionState != "any" {
			conditions = append(conditions, "description_present=?")
			args = append(args, params.DescriptionState == "present")
		}
		where := ""
		if len(conditions) != 0 {
			where = " WHERE " + strings.Join(conditions, " AND ")
		}
		if relevance {
			query, pageArgs = discoveryRelevancePage(params, base, where, args)
		} else {
			query, pageArgs = discoverySortedPage(params, base, where, args)
		}
	}
	text := params.Query != ""
	page, err := readSearchPage(ctx, text, func(serial bool) (DiscoveryPage, error) {
		pageTx, pageReader := tx, reader
		if text {
			var err error
			pageTx, err = database.searchPageTx(ctx, nil, serial)
			if err != nil {
				return DiscoveryPage{}, err
			}
			defer pageTx.Rollback()
			pageReader = pageTx
		}
		page, err := database.readDiscoveryPage(ctx, pageReader, params, match, query, pageArgs)
		if err != nil {
			return DiscoveryPage{}, err
		}
		if pageTx != nil {
			if err := pageTx.Commit(); err != nil {
				return DiscoveryPage{}, fmt.Errorf("commit catalog search: %w", err)
			}
		}
		return page, nil
	})
	if err != nil {
		return DiscoveryPage{}, err
	}
	// Alias lookup borrows a connection. Release the page's connection first,
	// including when the pool has only one connection.
	if err := database.fillDiscoveryMatchedAliases(ctx, page.Items, params, match); err != nil {
		return DiscoveryPage{}, err
	}
	return page, nil
}

func discoverySortedPage(params SearchCatalogParams, base, where string, args []any) (string, []any) {
	sortColumn := map[string]string{"name": "sort_name", "created_at": "created_at", "updated_at": "updated_at"}[params.Sort]
	pageWhere := ""
	pageArgs := append([]any(nil), args...)
	if params.HasCursor {
		operator := ">"
		if params.Direction == "desc" {
			operator = "<"
		}
		pageWhere = " WHERE " + fmt.Sprintf(`(%s %s ? OR (%s = ? AND (kind %s ? OR (kind = ? AND id %s ?))))`,
			sortColumn, operator, sortColumn, operator, operator)
		pageArgs = append(pageArgs, params.AfterValue, params.AfterValue, params.AfterKind,
			params.AfterKind, params.AfterID)
	}
	direction := strings.ToUpper(params.Direction)
	order := sortColumn + " " + direction + ",kind " + direction + ",id " + direction
	// The counts and the page both read the matches. What blocks hide is collected with them, so with blocks that is
	// done once and kept.
	stored := "NOT MATERIALIZED"
	if !params.blocks().Empty() && slices.ContainsFunc(params.Kinds, func(kind DiscoveryKind) bool {
		return kind == DiscoveryImage || kind == DiscoveryGallery || kind == DiscoveryFolder
	}) {
		stored = "MATERIALIZED"
	}
	query := `WITH discovery AS ` + stored + ` (SELECT * FROM (` + base + `) union_results` + where + `),
 counted AS (SELECT kind,COUNT(*) AS total FROM discovery GROUP BY kind)
 SELECT counts.value,page.kind,page.id,page.title,page.subtitle,page.created_at,page.updated_at,page.` + sortColumn + `,page.score
 FROM (SELECT COALESCE(json_object_agg(kind,total),'{}')::text AS value FROM counted) counts
 LEFT JOIN LATERAL (SELECT * FROM discovery` + pageWhere + ` ORDER BY ` + order + ` LIMIT ?) page ON TRUE
 ORDER BY ` + order
	pageArgs = append(pageArgs, params.Limit+1)
	return query, pageArgs
}

// discoveryRelevancePage reads a relevance page and the per-kind totals in one statement: both
// read the matches once, so no second count query runs.
func discoveryRelevancePage(params SearchCatalogParams, base, where string, args []any) (string, []any) {
	rank := ""
	if params.PerKindLimit > 0 {
		rank = `,ROW_NUMBER() OVER (PARTITION BY kind ORDER BY score DESC,sort_name,id) AS kind_rank`
	}
	pageConditions := []string{}
	pageArgs := append([]any(nil), args...)
	if params.HasCursor {
		pageConditions = append(pageConditions, `(score < ? OR (score = ? AND (sort_name > ? OR (sort_name = ?
			AND (kind > ? OR (kind = ? AND id > ?))))))`)
		pageArgs = append(pageArgs, params.AfterScore, params.AfterScore, params.AfterValue, params.AfterValue,
			params.AfterKind, params.AfterKind, params.AfterID)
	}
	if params.PerKindLimit > 0 {
		pageConditions = append(pageConditions, `kind_rank <= ?`)
		pageArgs = append(pageArgs, params.PerKindLimit)
	}
	pageWhere := ""
	if len(pageConditions) != 0 {
		pageWhere = ` WHERE ` + strings.Join(pageConditions, " AND ")
	}
	pageArgs = append(pageArgs, params.Limit+1)
	// The page is a lateral join, so a page past the last match still returns the counts.
	query := `WITH discovery AS (SELECT * FROM (` + base + `) union_results` + where + `),
		counted AS (SELECT kind,COUNT(*) AS total FROM discovery GROUP BY kind),
		ranked AS (SELECT kind,id,title,subtitle,created_at,updated_at,sort_name,score` + rank + ` FROM discovery)
		SELECT counts.value,page.kind,page.id,page.title,page.subtitle,page.created_at,page.updated_at,page.sort_name,page.score
		FROM (SELECT COALESCE(json_object_agg(kind,total),'{}')::text AS value FROM counted) counts
		LEFT JOIN LATERAL (SELECT * FROM ranked` + pageWhere + `
			ORDER BY score DESC,sort_name ASC,kind ASC,id ASC LIMIT ?) page ON TRUE
		ORDER BY page.score DESC,page.sort_name ASC,page.kind ASC,page.id ASC`
	return query, pageArgs
}

func (database *Database) readDiscoveryPage(ctx context.Context, reader queryer, params SearchCatalogParams, match discoveryMatch, query string, pageArgs []any) (DiscoveryPage, error) {
	rows, err := reader.QueryContext(ctx, database.bind(query), pageArgs...)
	if err != nil {
		return DiscoveryPage{}, fmt.Errorf("search catalog: %w", err)
	}
	defer rows.Close()
	items := make([]DiscoveryResult, 0, params.Limit+1)
	var countsJSON string
	var kind, id, title, subtitle, createdAt, updatedAt, sortName sql.NullString
	var score sql.NullInt64
	for rows.Next() {
		if err := rows.Scan(&countsJSON, &kind, &id, &title, &subtitle, &createdAt, &updatedAt, &sortName,
			&score); err != nil {
			return DiscoveryPage{}, fmt.Errorf("scan catalog search result: %w", err)
		}
		if !id.Valid {
			continue
		}
		item := DiscoveryResult{Kind: DiscoveryKind(kind.String), ID: id.String, Title: title.String,
			Subtitle: subtitle.String, SortValue: sortName.String, Score: score.Int64}
		if item.CreatedAt, err = parseTime(createdAt.String); err != nil {
			return DiscoveryPage{}, fmt.Errorf("parse catalog search creation time: %w", err)
		}
		if item.UpdatedAt, err = parseTime(updatedAt.String); err != nil {
			return DiscoveryPage{}, fmt.Errorf("parse catalog search update time: %w", err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return DiscoveryPage{}, fmt.Errorf("iterate catalog search results: %w", err)
	}
	totals := map[DiscoveryKind]int64{}
	if countsJSON != "" {
		if err := json.Unmarshal([]byte(countsJSON), &totals); err != nil {
			return DiscoveryPage{}, fmt.Errorf("read catalog search counts: %w", err)
		}
	}
	counts := make([]DiscoveryCount, 0, len(totals))
	for _, kind := range allDiscoveryKinds {
		if total, found := totals[kind]; found {
			counts = append(counts, DiscoveryCount{Kind: kind, Total: total})
		}
	}
	hasMore := len(items) > params.Limit
	if hasMore {
		items = items[:params.Limit]
	}
	if params.PerKindLimit > 0 {
		hasMore = false
	}
	return DiscoveryPage{Items: items, Counts: counts, HasMore: hasMore, Corrections: match.corrections()}, nil
}

// fillDiscoveryMatchedAliases sets MatchedAlias on the entity results the query matched by an alias
// and not by their name or description.
func (database *Database) fillDiscoveryMatchedAliases(ctx context.Context, items []DiscoveryResult,
	params SearchCatalogParams, match discoveryMatch) error {
	if match.folded {
		return database.fillFoldedMatchedAliases(ctx, items, match.words)
	}
	query := strings.ToLower(strings.TrimSpace(params.Query))
	if query == "" || !searchesAliases(query) {
		return nil
	}
	textMatches := func(text string) bool {
		text = strings.ToLower(text)
		switch params.QueryMode {
		case "contains":
			return strings.Contains(text, query)
		case "prefix":
			return strings.HasPrefix(text, query)
		default:
			return text == query
		}
	}
	ids, indexes := []string{}, []int{}
	for index, item := range items {
		switch item.Kind {
		case DiscoveryPerformer, DiscoveryStudio, DiscoveryTag, DiscoveryGroup:
			if !textMatches(item.Title) && !textMatches(item.Subtitle) {
				ids, indexes = append(ids, item.ID), append(indexes, index)
			}
		}
	}
	matched, err := database.matchedAliases(ctx, ids, params.Query, params.QueryMode)
	if err != nil {
		return err
	}
	for _, index := range indexes {
		items[index].MatchedAlias = matched[items[index].ID]
	}
	return nil
}

// fillFoldedMatchedAliases sets MatchedAlias on each entity whose name lacks a query word: the alias
// with the most of the words, the first in byte order among equals.
func (database *Database) fillFoldedMatchedAliases(ctx context.Context, items []DiscoveryResult, words []discoveryWord) error {
	ids, indexes := []string{}, []int{}
	for index, item := range items {
		switch item.Kind {
		case DiscoveryPerformer, DiscoveryStudio, DiscoveryTag, DiscoveryGroup:
			// Most names hold the words as typed; only the rest are folded.
			if !titleHoldsWords(item.Title, words) && foldedWordsMatched(searchFold(item.Title), words) < len(words) {
				ids, indexes = append(ids, item.ID), append(indexes, index)
			}
		}
	}
	if len(ids) == 0 {
		return nil
	}
	values := make([]any, 0, len(ids))
	for _, id := range ids {
		values = append(values, id)
	}
	placeholders := placeholderList(len(values))
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT entity_id, value_json FROM metadata_overrides
		WHERE field_name = 'aliases' AND active_key = 'active' AND entity_id IN (`+placeholders+`)
		UNION ALL SELECT entity_id, value_json FROM relational_metadata_claims
		WHERE field_name = 'aliases' AND entity_id IN (`+placeholders+`)`), append(append([]any{}, values...), values...)...)
	if err != nil {
		return fmt.Errorf("read matched aliases: %w", err)
	}
	defer rows.Close()
	type best struct {
		alias string
		words int
	}
	matched := map[string]best{}
	for rows.Next() {
		var entityID, value string
		if err := rows.Scan(&entityID, &value); err != nil {
			return err
		}
		for _, alias := range decodeAKAs(value) {
			alias = strings.TrimSpace(alias)
			count := foldedWordsMatched(searchFold(alias), words)
			if alias == "" || count == 0 {
				continue
			}
			current, found := matched[entityID]
			if !found || count > current.words || (count == current.words && alias < current.alias) {
				matched[entityID] = best{alias, count}
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, index := range indexes {
		items[index].MatchedAlias = matched[items[index].ID].alias
	}
	return nil
}

// titleHoldsWords reports, without allocating, whether a title holds every word ignoring case.
func titleHoldsWords(title string, words []discoveryWord) bool {
	for _, word := range words {
		found := false
		for start := 0; start+len(word.text) <= len(title); start++ {
			if strings.EqualFold(title[start:start+len(word.text)], word.text) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// foldedWordsMatched counts the words a folded text holds, itself or as one of its corrections.
func foldedWordsMatched(folded string, words []discoveryWord) int {
	count := 0
	for _, word := range words {
		matched := strings.Contains(folded, word.text)
		for _, correction := range word.corrections {
			matched = matched || strings.Contains(folded, correction.Word)
		}
		if matched {
			count++
		}
	}
	return count
}

func isUUID(value string) bool {
	if len(value) != 36 {
		return false
	}
	for index, char := range value {
		if index == 8 || index == 13 || index == 18 || index == 23 {
			if char != '-' {
				return false
			}
			continue
		}
		if !((char >= '0' && char <= '9') || (char >= 'a' && char <= 'f') || (char >= 'A' && char <= 'F')) {
			return false
		}
	}
	return true
}

func (database *Database) GetCatalogStatistics(ctx context.Context, libraryID string) (CatalogStatistics, error) {
	libraryID = strings.TrimSpace(libraryID)
	if libraryID == "" {
		return CatalogStatistics{}, ErrDiscoveryInvalid
	}
	if _, err := database.GetLibrary(ctx, libraryID); err != nil {
		return CatalogStatistics{}, err
	}
	var stats CatalogStatistics
	var reader browseReader = database.sql
	images := visibleCatalogImages
	tx, err := database.browseSnapshot(ctx, "image")
	if err != nil {
		return stats, err
	}
	if tx != nil {
		defer tx.Rollback()
		reader = tx
		images = ` FROM browse_page_members WHERE kind='image' AND library_id=?`
	}
	err = reader.QueryRowContext(ctx, database.bind(`SELECT
		(SELECT COUNT(*) FROM scenes s WHERE library_id=? AND NOT EXISTS
			(SELECT 1 FROM scene_identity_merges m WHERE m.source_scene_id=s.id)),
		(SELECT COUNT(*) FROM editions e JOIN scenes s ON s.id=e.scene_id WHERE s.library_id=?),
		(SELECT COUNT(*) FROM presentations p JOIN editions e ON e.id=p.edition_id JOIN scenes s ON s.id=e.scene_id WHERE s.library_id=?),
		(SELECT COUNT(*) FROM renditions r JOIN presentations p ON p.id=r.presentation_id JOIN editions e ON e.id=p.edition_id JOIN scenes s ON s.id=e.scene_id WHERE s.library_id=?),
		(SELECT COUNT(*) FROM (SELECT blob_id FROM file_locations WHERE library_id=? UNION
			SELECT member_blob_id FROM archive_image_locations WHERE library_id=?) discovery_blobs),
		((SELECT COUNT(*) FROM file_locations WHERE library_id=?)+
			(SELECT COUNT(*) FROM archive_image_locations WHERE library_id=?)),
		((SELECT COUNT(*) FROM file_locations WHERE library_id=? AND available=?)+
			(SELECT COUNT(*) FROM archive_image_locations WHERE library_id=? AND available=?)),
		(SELECT COALESCE(SUM(size_bytes),0) FROM file_locations WHERE library_id=? AND available=?),
		(SELECT COUNT(*)`+images+`),
		(SELECT COUNT(*) FROM catalog_galleries WHERE library_id=? AND `+BrowsableGallerySQL+`),
		(SELECT COUNT(*) FROM catalog_entities WHERE library_id=? AND kind='performer'),
		(SELECT COUNT(*) FROM catalog_entities WHERE library_id=? AND kind='studio'),
		(SELECT COUNT(*) FROM catalog_entities WHERE library_id=? AND kind='tag'),
		(SELECT COUNT(*) FROM catalog_entities WHERE library_id=? AND kind='group'),
		(SELECT COUNT(*) FROM scene_markers m JOIN scenes s ON s.id=m.scene_id WHERE s.library_id=?)`),
		libraryID, libraryID, libraryID, libraryID, libraryID, libraryID, libraryID, libraryID, libraryID,
		true, libraryID, true, libraryID, true,
		libraryID, libraryID, libraryID, libraryID, libraryID, libraryID, libraryID).Scan(
		&stats.Scenes, &stats.Editions, &stats.Presentations, &stats.Renditions, &stats.Blobs,
		&stats.Locations, &stats.AvailableLocations, &stats.AvailableBytes, &stats.Images, &stats.Galleries,
		&stats.Performers, &stats.Studios, &stats.Tags, &stats.Groups, &stats.Markers)
	if err != nil {
		return CatalogStatistics{}, fmt.Errorf("get catalog statistics: %w", err)
	}
	if tx != nil {
		if err := tx.Commit(); err != nil {
			return CatalogStatistics{}, err
		}
	}
	return stats, nil
}

func validDiscoveryKinds(kinds []DiscoveryKind) bool {
	if len(kinds) == 0 || len(kinds) > len(allDiscoveryKinds) {
		return false
	}
	seen := map[DiscoveryKind]bool{}
	for _, kind := range kinds {
		if !validDiscoveryKind(kind) || seen[kind] {
			return false
		}
		seen[kind] = true
	}
	return true
}

func onlyEntityDiscoveryKinds(kinds []DiscoveryKind) bool {
	for _, kind := range kinds {
		if kind != DiscoveryPerformer && kind != DiscoveryStudio && kind != DiscoveryTag && kind != DiscoveryGroup {
			return false
		}
	}
	return len(kinds) != 0
}

func validDiscoveryKind(kind DiscoveryKind) bool {
	for _, candidate := range allDiscoveryKinds {
		if kind == candidate {
			return true
		}
	}
	return false
}
