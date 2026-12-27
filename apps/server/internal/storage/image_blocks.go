package storage

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// ContentBlocks are the scenes, and the performers, studios and tags, a viewer hides. It is a display filter
// the client sends with each read, not an access rule, and Core does not store it.
//
// A gallery is hidden when it, or a scene it belongs to, is blocked or linked to a blocked performer, studio or
// tag. An image is hidden when it is linked to one, or is in any hidden gallery.
type ContentBlocks struct {
	SceneIDs, EntityIDs []string
}

// Empty reports whether nothing is blocked: the reads then send the statements they send without blocks.
func (blocks ContentBlocks) Empty() bool { return len(blocks.SceneIDs)+len(blocks.EntityIDs) == 0 }

// blocks are the viewer's exclusions of a catalog search.
func (params SearchCatalogParams) blocks() ContentBlocks {
	return ContentBlocks{SceneIDs: params.ExcludeSceneIDs,
		EntityIDs: slices.Concat(params.ExcludePerformerIDs, params.ExcludeStudioIDs, params.ExcludeTagIDs)}
}

// blockTarget is what a read leaves blocked ones out of.
type blockTarget int

const (
	blockedGalleries blockTarget = iota
	blockedImages
	blockedScenes
)

// hiddenRowSQL is the condition that the item whose ID is in column is hidden. It follows the item's own few links:
// best for a page and for few rows.
//
// Every step reads one table by its index. OFFSET 0 keeps the steps in this order, and ORDER BY asks for the index's
// own. PostgreSQL would otherwise be free to look each of up to 200 IDs up for every row, or, with missing statistics,
// to scan a whole link table for each.
func (blocks ContentBlocks) hiddenRowSQL(target blockTarget, column string) (string, []any) {
	among := func(value, table, key, owner string) string {
		return `EXISTS (SELECT 1 FROM (SELECT ` + value + ` AS id FROM ` + table + ` WHERE ` + key + `=` + owner + ` ORDER BY ` + value + ` OFFSET 0) linked
			WHERE linked.id=ANY(?::varchar[]))`
	}
	gallery := func(owner string) (string, []any) {
		conditions, args := []string{}, []any{}
		if len(blocks.EntityIDs) > 0 {
			conditions = append(conditions, among("entity_id", "gallery_catalog_entities", "gallery_id", owner),
				`EXISTS (SELECT 1 FROM (SELECT scene_id FROM catalog_gallery_scenes WHERE gallery_id=`+owner+` ORDER BY scene_id OFFSET 0) scene
			WHERE `+among("entity_id", "scene_entity_relationships", "scene_id", "scene.scene_id")+`)`)
			args = append(args, blocks.EntityIDs, blocks.EntityIDs)
		}
		if len(blocks.SceneIDs) > 0 {
			conditions = append(conditions, among("scene_id", "catalog_gallery_scenes", "gallery_id", owner))
			args = append(args, blocks.SceneIDs)
		}
		return strings.Join(conditions, " OR "), args
	}
	switch target {
	case blockedGalleries:
		condition, args := gallery(column)
		return `(` + condition + `)`, args
	case blockedScenes:
		conditions, args := []string{}, []any{}
		if len(blocks.SceneIDs) > 0 {
			conditions, args = append(conditions, column+`=ANY(?::varchar[])`), append(args, blocks.SceneIDs)
		}
		if len(blocks.EntityIDs) > 0 {
			conditions = append(conditions, among("entity_id", "scene_entity_relationships", "scene_id", column))
			args = append(args, blocks.EntityIDs)
		}
		return `(` + strings.Join(conditions, " OR ") + `)`, args
	}
	condition, args := gallery("item.gallery_id")
	condition = `EXISTS (SELECT 1 FROM (SELECT gallery_id FROM gallery_items WHERE image_id=` + column + ` ORDER BY gallery_id OFFSET 0) item WHERE ` + condition + `)`
	if len(blocks.EntityIDs) > 0 {
		condition = among("entity_id", "image_catalog_entities", "image_id", column) + ` OR ` + condition
		args = append([]any{blocks.EntityIDs}, args...)
	}
	return `(` + condition + `)`, args
}

// hiddenSetSQL selects the ID of everything that is hidden, some more than once.
//
// It finds the links of the blocked items first and follows their scenes by an index. Left to join the tables as it
// likes, PostgreSQL can compare them row by row when statistics are missing or old.
func (blocks ContentBlocks) hiddenSetSQL(target blockTarget) (string, []any) {
	if target == blockedScenes {
		return `SELECT unnest(?::varchar[]) AS id UNION ALL SELECT scene_id FROM scene_entity_relationships WHERE entity_id=ANY(?::varchar[])`,
			[]any{blocks.SceneIDs, blocks.EntityIDs}
	}
	galleries, args := []string{}, []any{}
	if len(blocks.EntityIDs) > 0 {
		galleries = append(galleries, `SELECT gallery_id AS id FROM gallery_catalog_entities WHERE entity_id=ANY(?::varchar[])`,
			`SELECT link.gallery_id FROM (SELECT scene_id FROM scene_entity_relationships WHERE entity_id=ANY(?::varchar[]) OFFSET 0) related
			CROSS JOIN LATERAL (SELECT gallery_id FROM catalog_gallery_scenes WHERE scene_id=related.scene_id ORDER BY gallery_id OFFSET 0) link`)
		args = append(args, blocks.EntityIDs, blocks.EntityIDs)
	}
	if len(blocks.SceneIDs) > 0 {
		galleries = append(galleries, `SELECT gallery_id FROM catalog_gallery_scenes WHERE scene_id=ANY(?::varchar[])`)
		args = append(args, blocks.SceneIDs)
	}
	hidden := `SELECT id FROM (` + strings.Join(galleries, " UNION ALL ") + `) gallery(id)`
	if target == blockedGalleries {
		return hidden, args
	}
	// Up to followedGalleries lead to their images one by one. For more, one pass over all gallery items is cheaper, as a
	// full join too: COALESCE keeps it one, as a plain comparison would not.
	hidden = `SELECT id FROM (WITH gallery AS MATERIALIZED (` + hidden + `),
			most AS MATERIALIZED (SELECT COUNT(*)>` + strconv.Itoa(followedGalleries) + ` AS yes FROM gallery)
		SELECT item.image_id AS id FROM (SELECT id FROM gallery WHERE NOT (SELECT yes FROM most) OFFSET 0) followed
			CROSS JOIN LATERAL (SELECT image_id FROM gallery_items WHERE gallery_id=followed.id ORDER BY position OFFSET 0) item
		UNION ALL SELECT item.image_id FROM (SELECT gallery_id,image_id FROM gallery_items WHERE (SELECT yes FROM most)) item
			FULL JOIN (SELECT id FROM gallery WHERE (SELECT yes FROM most)) joined ON joined.id=item.gallery_id
			WHERE COALESCE(joined.id,'')<>'' AND COALESCE(item.image_id,'')<>'') in_gallery`
	if len(blocks.EntityIDs) > 0 {
		hidden = `SELECT image_id AS id FROM image_catalog_entities WHERE entity_id=ANY(?::varchar[]) UNION ALL ` + hidden
		args = append([]any{blocks.EntityIDs}, args...)
	}
	return hidden, args
}

// allowedSetSQL joins the rows with everything the links hide and keeps the rest: best for many rows. When, unless
// empty, is a condition without columns that decides whether any of it runs.
//
// A full join can only be a hash or a merge join. The shorter NOT IN and NOT EXISTS can become a search of the whole
// set for each row: the one when the set outgrows work_mem, the other when statistics are missing or old. It stays a
// full join only while no condition from outside reaches it: one on a column of the rows makes it an anti join, which
// can be that search again. A caller that filters the result needs a LIMIT or OFFSET 0 in between.
func (blocks ContentBlocks) allowedSetSQL(target blockTarget, rows string, rowArgs []any, when string) (string, []any) {
	hidden, hiddenArgs := blocks.hiddenSetSQL(target)
	if when != "" {
		rows = `SELECT * FROM (` + rows + `) candidate WHERE ` + when
		hidden = `SELECT id FROM (` + hidden + `) link WHERE ` + when
	}
	return `SELECT allowed.* FROM (` + rows + `) allowed FULL JOIN (` + hidden + `) hidden ON hidden.id=allowed.id WHERE hidden.id IS NULL`,
		slices.Concat(rowArgs, hiddenArgs)
}

const (
	// blockedWindow is how many rows a page looks through one by one before it collects what is hidden: a whole
	// import can be hidden, and it is stored in one run.
	blockedWindow = 2000
	// blockedMatches is how many matches of a search are looked at one by one.
	blockedMatches = 10000
	// followedGalleries is how many hidden galleries are followed to their images one by one.
	followedGalleries = 50000
)

// allowedPageSQL reads the first limit rows, by order, that the links leave of a select with an id column. The caller
// sorts them.
func (blocks ContentBlocks) allowedPageSQL(target blockTarget, rows string, rowArgs []any, order string, limit int) (string, []any) {
	hidden, hiddenArgs := blocks.hiddenRowSQL(target, "candidate.id")
	set, setArgs := blocks.allowedSetSQL(target, rows, rowArgs, `(SELECT yes FROM hidden_run)`)
	window := strconv.Itoa(blockedWindow)
	if target == blockedScenes {
		// A filter makes each scene cost more to find, so only a few pages' worth are looked through.
		window = strconv.Itoa(3 * limit)
	}
	return `WITH looked AS MATERIALIZED (` + rows + ` ORDER BY ` + order + ` LIMIT ` + window + `),
		passed AS MATERIALIZED (SELECT * FROM looked candidate WHERE NOT ` + hidden + ` ORDER BY ` + order + ` LIMIT ?),
		hidden_run AS MATERIALIZED (SELECT (SELECT COUNT(*) FROM looked)=` + window + ` AND (SELECT COUNT(*) FROM passed)<? AS yes)
		SELECT * FROM passed WHERE NOT (SELECT yes FROM hidden_run)
		UNION ALL (SELECT * FROM (` + set + `) rest ORDER BY ` + order + ` LIMIT ?)`,
		slices.Concat(rowArgs, hiddenArgs, []any{limit, limit}, setArgs, []any{limit})
}

// allowedMatchesSQL reads the rows of a search that the links leave. It matches once and counts: up to
// blockedMatches are looked at one by one, more are joined. OFFSET 0 keeps a search's cursor and filters out of the join.
func (blocks ContentBlocks) allowedMatchesSQL(target blockTarget, matches string, matchArgs []any) (string, []any) {
	hidden, hiddenArgs := blocks.hiddenRowSQL(target, "candidate.id")
	set, setArgs := blocks.allowedSetSQL(target, `SELECT * FROM matched`, nil, `(SELECT yes FROM many)`)
	return `WITH matched AS MATERIALIZED (` + matches + `),
		many AS MATERIALIZED (SELECT COUNT(*)>` + strconv.Itoa(blockedMatches) + ` AS yes
			FROM (SELECT 1 FROM matched LIMIT ` + strconv.Itoa(blockedMatches+1) + `) probe)
		SELECT * FROM matched candidate WHERE NOT (SELECT yes FROM many) AND NOT ` + hidden + ` UNION ALL (` + set + ` OFFSET 0)`,
		slices.Concat(matchArgs, hiddenArgs, setArgs)
}

// allowedCountSQL counts the rows the links leave.
func (blocks ContentBlocks) allowedCountSQL(target blockTarget, rows string, rowArgs []any) (string, []any) {
	set, args := blocks.allowedSetSQL(target, rows, rowArgs, "")
	return `SELECT COUNT(*) FROM (` + set + `) counted`, args
}

// ListAllowedCatalogImages is ListCatalogImages without what blocks hide, in its pages and in its total.
func (database *Database) ListAllowedCatalogImages(ctx context.Context, libraryID string, after time.Time, afterID string,
	limit int, blocks ContentBlocks) (CatalogImagePage, error) {
	if blocks.Empty() {
		return database.ListCatalogImages(ctx, libraryID, after, afterID, limit)
	}
	if limit < 1 || limit > imageGalleryPageLimit {
		return CatalogImagePage{}, ErrImageInvalid
	}
	blocks, err := blocks.followed(ctx, database)
	if err != nil {
		return CatalogImagePage{}, err
	}
	tx, err := database.browseSnapshot(ctx, "image")
	if err != nil {
		return CatalogImagePage{}, err
	}
	var reader browseReader = database.sql
	if tx != nil {
		defer tx.Rollback()
		reader = tx
	}
	page := CatalogImagePage{}
	query, args := allowedImageTotalSQL(tx != nil, blocks, libraryID)
	if err := reader.QueryRowContext(ctx, database.bind(query), args...).Scan(&page.Total); err != nil {
		return CatalogImagePage{}, fmt.Errorf("count allowed images: %w", err)
	}
	query, args = allowedImagePageSQL(tx != nil, blocks, libraryID, after, afterID, limit+1)
	ids, err := database.readIDs(ctx, reader, query, args)
	if err != nil {
		return CatalogImagePage{}, err
	}
	if tx != nil {
		if err := tx.Commit(); err != nil {
			return CatalogImagePage{}, err
		}
	}
	if page.HasMore = len(ids) > limit; page.HasMore {
		ids = ids[:limit]
	}
	page.Items, err = database.loadCatalogImages(ctx, libraryID, ids)
	return page, err
}

// browsableImagesSQL selects the image browser's images: from its stored membership when that is ready.
func browsableImagesSQL(ready bool) string {
	if ready {
		return `SELECT id,created_at FROM browse_page_members WHERE kind='image' AND library_id=?`
	}
	return `SELECT ci.id,ci.created_at` + visibleCatalogImages
}

func allowedImageTotalSQL(ready bool, blocks ContentBlocks, libraryID string) (string, []any) {
	return blocks.allowedCountSQL(blockedImages, browsableImagesSQL(ready), []any{libraryID})
}

func allowedImagePageSQL(ready bool, blocks ContentBlocks, libraryID string, after time.Time, afterID string, limit int) (string, []any) {
	rows, args := browsableImagesSQL(ready), []any{libraryID}
	if !after.IsZero() {
		rows += ` AND (created_at,id)>(?,?)`
		args = append(args, formatTime(after), afterID)
	}
	query, args := blocks.allowedPageSQL(blockedImages, rows, args, "created_at,id", limit)
	return `SELECT id FROM (` + query + `) page ORDER BY created_at,id`, args
}

// GetAllowedCatalogImage is GetCatalogImage for a viewer with blocks: a hidden image is not found.
func (database *Database) GetAllowedCatalogImage(ctx context.Context, libraryID, imageID string, blocks ContentBlocks) (CatalogImage, error) {
	blocks, err := blocks.followed(ctx, database)
	if err != nil {
		return CatalogImage{}, err
	}
	if hidden, err := database.hides(ctx, blocks, blockedImages, imageID); err != nil {
		return CatalogImage{}, err
	} else if hidden {
		return CatalogImage{}, ErrImageNotFound
	}
	return database.GetCatalogImage(ctx, libraryID, imageID)
}

// hides reports whether the item is hidden.
func (database *Database) hides(ctx context.Context, blocks ContentBlocks, target blockTarget, id string) (bool, error) {
	if blocks.Empty() {
		return false, nil
	}
	condition, args := blocks.hiddenRowSQL(target, "candidate.id")
	var hidden bool
	if err := database.sql.QueryRowContext(ctx, database.bind(`SELECT `+condition+` FROM (SELECT ?::varchar AS id) candidate`),
		append(args, id)...).Scan(&hidden); err != nil {
		return false, fmt.Errorf("check blocked links: %w", err)
	}
	return hidden, nil
}

// GetAllowedCatalogGallery is GetCatalogGallery for a viewer with blocks. A hidden gallery is not found. The images,
// performers, studios, tags and scenes that are blocked are left out of another one, and so is a cover made of one.
func (database *Database) GetAllowedCatalogGallery(ctx context.Context, libraryID, galleryID string, blocks ContentBlocks) (CatalogGallery, error) {
	blocks, err := blocks.followed(ctx, database)
	if err != nil {
		return CatalogGallery{}, err
	}
	if hidden, err := database.hides(ctx, blocks, blockedGalleries, galleryID); err != nil {
		return CatalogGallery{}, err
	} else if hidden {
		return CatalogGallery{}, ErrGalleryNotFound
	}
	gallery, err := database.GetCatalogGallery(ctx, libraryID, galleryID)
	if err != nil || blocks.Empty() {
		return gallery, err
	}
	hidden, args := blocks.hiddenRowSQL(blockedImages, "candidate.id")
	ids, err := database.readIDs(ctx, database.sql, `SELECT id FROM (SELECT image_id AS id FROM gallery_items WHERE gallery_id=?
		UNION SELECT cover_image_id FROM catalog_galleries WHERE id=? AND cover_image_id IS NOT NULL) candidate WHERE NOT `+hidden,
		append([]any{galleryID, galleryID}, args...))
	if err != nil {
		return CatalogGallery{}, err
	}
	allowed := make(map[string]bool, len(ids))
	for _, id := range ids {
		allowed[id] = true
	}
	shown := gallery.CoverImageID
	if shown == "" && len(gallery.Items) > 0 {
		shown = gallery.Items[0].Image.ID
	}
	if shown != "" && !allowed[shown] {
		// The made cover shows this image.
		gallery.CoverImageID, gallery.Artwork = "", nil
	}
	gallery.Items = slices.DeleteFunc(gallery.Items, func(item GalleryItem) bool { return !allowed[item.Image.ID] })
	gallery.ItemCount = int64(len(gallery.Items))
	return gallery, nil
}

// allowedGalleryPageSQL reads what listCatalogGalleries does of the first limit galleries that blocks leave.
func allowedGalleryPageSQL(blocks ContentBlocks, scope string, scopeArgs []any, after time.Time, afterID string, limit int) (string, []any) {
	rows, args := `SELECT g.id,g.created_at FROM catalog_galleries g WHERE g.library_id=?`+scope, slices.Clone(scopeArgs)
	if !after.IsZero() {
		rows += ` AND (g.created_at,g.id)>(?,?)`
		args = append(args, formatTime(after), afterID)
	}
	page, pageArgs := blocks.allowedPageSQL(blockedGalleries, rows, args, "created_at,id", limit)
	cover, coverArgs := blocks.hiddenRowSQL(blockedImages, "g.cover_image_id")
	item, itemArgs := blocks.hiddenRowSQL(blockedImages, "gi.image_id")
	return `SELECT g.id,g.library_id,g.identity_namespace,g.identity_key,g.name,g.description,g.gallery_kind,
		g.origin_digest,COALESCE((SELECT g.cover_image_id WHERE g.cover_image_id IS NOT NULL AND NOT ` + cover + `),
			(SELECT gi.image_id FROM gallery_items gi WHERE gi.gallery_id=g.id AND NOT ` + item + ` ORDER BY gi.position LIMIT 1)),
		g.created_at,g.updated_at,
		(SELECT COUNT(*) FROM gallery_items gi WHERE gi.gallery_id=g.id AND NOT ` + item + `),
		(SELECT COUNT(*) FROM gallery_chapters gc WHERE gc.gallery_id=g.id)
		FROM (` + page + `) page CROSS JOIN LATERAL (SELECT * FROM catalog_galleries WHERE id=page.id OFFSET 0) g ORDER BY g.created_at,g.id`,
		slices.Concat(coverArgs, itemArgs, itemArgs, pageArgs)
}

// dropBlockedArtwork leaves a gallery's made cover out when it shows an image that is hidden: the one that would be
// its cover without blocks.
func (database *Database) dropBlockedArtwork(ctx context.Context, blocks ContentBlocks, items []CatalogGallery) error {
	if blocks.Empty() || len(items) == 0 {
		return nil
	}
	ids, covers := make([]string, len(items)), make([]string, len(items))
	for index := range items {
		ids[index], covers[index] = items[index].ID, items[index].CoverImageID
	}
	replaced, err := database.readIDs(ctx, database.sql, `SELECT g.id FROM unnest(?::varchar[],?::varchar[]) page(id,cover)
		JOIN catalog_galleries g ON g.id=page.id WHERE page.cover IS DISTINCT FROM COALESCE(g.cover_image_id,
			(SELECT gi.image_id FROM gallery_items gi WHERE gi.gallery_id=g.id ORDER BY gi.position LIMIT 1),'')`, []any{ids, covers})
	if err != nil {
		return err
	}
	for index := range items {
		if slices.Contains(replaced, items[index].ID) {
			items[index].Artwork = nil
		}
	}
	return nil
}

// ListAllowedCatalogGalleries is ListCatalogGalleries without what blocks hide. A gallery's cover is its chosen one or
// else its first image that is allowed, and it counts its allowed images; one without any stays, empty.
func (database *Database) ListAllowedCatalogGalleries(ctx context.Context, libraryID string, after time.Time, afterID string,
	limit int, entityID string, blocks ContentBlocks) (CatalogGalleryPage, error) {
	blocks, err := blocks.followed(ctx, database)
	if err != nil {
		return CatalogGalleryPage{}, err
	}
	return database.listCatalogGalleries(ctx, libraryID, after, afterID, limit, entityID, blocks)
}

func (database *Database) readIDs(ctx context.Context, reader queryer, query string, args []any) ([]string, error) {
	rows, err := reader.QueryContext(ctx, database.bind(query), args...)
	if err != nil {
		return nil, fmt.Errorf("read allowed items: %w", err)
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan allowed item: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
