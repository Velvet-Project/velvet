package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

type GalleryKind string

const (
	GalleryFolder         GalleryKind = "folder"
	GalleryZIP            GalleryKind = "zip"
	GalleryManual         GalleryKind = "manual"
	imageGalleryPageLimit             = 200
)

var (
	ErrImageNotFound         = errors.New("image not found")
	ErrImageInvalid          = errors.New("invalid image")
	ErrImageInUse            = errors.New("image is in use")
	ErrGalleryNotFound       = errors.New("gallery not found")
	ErrGalleryInvalid        = errors.New("invalid gallery")
	ErrCatalogImportInvalid  = errors.New("invalid image gallery import")
	ErrImageOriginalNotFound = errors.New("image original not found")
)

type ImageAssetState struct {
	ID, LibraryID, Status string
	// Tone is a transparent PNG still's tone, else empty.
	Tone string
}

type CatalogImage struct {
	ID, LibraryID, BlobID, BlobSHA256                  string
	IdentityNamespace, IdentityKey, Title, Description string
	CapturedAt                                         *time.Time
	Width, Height                                      int64
	OriginalAvailable                                  bool
	Thumbnail, Clip, Artwork                           *ImageAssetState
	Relationships                                      []CatalogEntity
	Evidence                                           []RelationshipEvidence
	CreatedAt, UpdatedAt                               time.Time
}

type RelationshipEvidence struct {
	ID               string          `json:"id,omitempty"`
	Namespace        string          `json:"namespace"`
	ExternalID       string          `json:"externalId"`
	EvidenceJSON     json.RawMessage `json:"evidence"`
	ResolvedEntityID string          `json:"resolvedEntityId,omitempty"`
	CreatedAt        time.Time       `json:"createdAt,omitempty"`
}

type GalleryChapter struct {
	Index int64  `json:"index"`
	Title string `json:"title"`
}

type GalleryItem struct {
	Image        CatalogImage
	Position     int64
	ChapterIndex *int64
}

type CatalogGallery struct {
	ID, LibraryID, IdentityNamespace, IdentityKey string
	Name, Description, OriginDigest               string
	Kind                                          GalleryKind
	CoverImageID                                  string
	ItemCount, ChapterCount                       int64
	Chapters                                      []GalleryChapter
	Items                                         []GalleryItem
	Relationships                                 []CatalogEntity
	Scenes                                        []RelatedScene
	Evidence                                      []RelationshipEvidence
	Artwork                                       *ImageAssetState
	CreatedAt, UpdatedAt                          time.Time
}

type RelatedScene struct {
	ID, Title string
}

type CatalogImagePage struct {
	Items   []CatalogImage
	HasMore bool
	Total   int64
}

type CatalogGalleryPage struct {
	Items   []CatalogGallery
	HasMore bool
	Total   int64
}

type CreateCatalogImageParams struct {
	LibraryID, BlobID, IdentityNamespace, IdentityKey string
	Title, Description                                string
	CapturedAt                                        *time.Time
	RelationshipIDs                                   []string
	Evidence                                          []RelationshipEvidence
}

type UpdateCatalogImageParams struct {
	Title, Description *string
	CapturedAt         **time.Time
	RelationshipIDs    *[]string
}

type CatalogImageUpdate struct {
	ID     string
	Params UpdateCatalogImageParams
}

type GalleryItemInput struct {
	ImageID      string `json:"imageId"`
	Position     int64  `json:"position"`
	ChapterIndex *int64 `json:"chapterIndex"`
}

type CreateCatalogGalleryParams struct {
	LibraryID, IdentityNamespace, IdentityKey string
	Name, Description, OriginDigest           string
	Kind                                      GalleryKind
	CoverImageID                              string
	Chapters                                  []GalleryChapter
	Items                                     []GalleryItemInput
	RelationshipIDs                           []string
	Evidence                                  []RelationshipEvidence
}

type UpdateCatalogGalleryParams struct {
	Name, Description *string
	CoverImageID      *string
	Chapters          *[]GalleryChapter
	Items             *[]GalleryItemInput
	RelationshipIDs   *[]string
}

type CatalogGalleryUpdate struct {
	ID     string
	Params UpdateCatalogGalleryParams
}

type OriginalImageLocation struct {
	SourceRoot, RelativePath, ArchiveMemberPath, BlobSHA256 string
}

type PortableImage struct {
	IdentityNamespace    string                 `json:"identityNamespace"`
	IdentityKey          string                 `json:"identityKey"`
	BlobSHA256           string                 `json:"blobSha256"`
	Title                string                 `json:"title"`
	Description          string                 `json:"description"`
	CapturedAt           *time.Time             `json:"capturedAt"`
	RelationshipEvidence []RelationshipEvidence `json:"relationshipEvidence"`
}

type PortableGalleryItem struct {
	ImageNamespace string `json:"imageNamespace"`
	ImageKey       string `json:"imageKey"`
	Position       int64  `json:"position"`
	ChapterIndex   *int64 `json:"chapterIndex"`
}

type PortableGallery struct {
	IdentityNamespace    string                 `json:"identityNamespace"`
	IdentityKey          string                 `json:"identityKey"`
	Name                 string                 `json:"name"`
	Description          string                 `json:"description"`
	OriginDigest         string                 `json:"originDigest"`
	Kind                 GalleryKind            `json:"kind"`
	CoverImageNamespace  string                 `json:"coverImageNamespace"`
	CoverImageKey        string                 `json:"coverImageKey"`
	Chapters             []GalleryChapter       `json:"chapters"`
	Items                []PortableGalleryItem  `json:"items"`
	RelationshipEvidence []RelationshipEvidence `json:"relationshipEvidence"`
	ImportPolicy         *GalleryImportPolicy   `json:"importPolicy,omitempty"`
}

// GalleryImportPolicy travels with portable catalog data so restoring a photo
// collection does not turn artwork into media or discard manual authority.
type GalleryImportPolicy struct {
	ProviderContentRole string `json:"providerContentRole,omitempty"`
	ManualOrder         bool   `json:"manualOrder"`
	ManualCover         bool   `json:"manualCover"`
}

type ImageGallerySnapshot struct {
	Version   int               `json:"version"`
	Images    []PortableImage   `json:"images"`
	Galleries []PortableGallery `json:"galleries"`
}

func (database *Database) CreateCatalogImage(ctx context.Context, params CreateCatalogImageParams) (CatalogImage, error) {
	if err := validateCreateImage(params); err != nil {
		return CatalogImage{}, err
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return CatalogImage{}, fmt.Errorf("begin image creation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	image, err := database.createCatalogImageTx(ctx, tx, params)
	if err != nil {
		return CatalogImage{}, err
	}
	if err := database.enqueueCatalogImageChangedTx(ctx, tx, params.LibraryID, "create", []string{image.ID}); err != nil {
		return CatalogImage{}, err
	}
	if err := tx.Commit(); err != nil {
		return CatalogImage{}, fmt.Errorf("commit image creation: %w", err)
	}
	return database.GetCatalogImage(ctx, params.LibraryID, image.ID)
}

func validateCreateImage(params CreateCatalogImageParams) error {
	if strings.TrimSpace(params.LibraryID) == "" || strings.TrimSpace(params.BlobID) == "" ||
		len(strings.TrimSpace(params.IdentityNamespace)) < 1 || len(params.IdentityNamespace) > 80 ||
		len(strings.TrimSpace(params.IdentityKey)) < 1 || len(params.IdentityKey) > 191 ||
		len(strings.TrimSpace(params.Title)) < 1 || len(params.Title) > 160 || len(params.Description) > 10000 ||
		len(params.RelationshipIDs) > 200 || len(params.Evidence) > 200 {
		return ErrImageInvalid
	}
	return nil
}

// imageBlobTx returns the blob's digest and inspected size when one of its available
// locations in the library is an image path. The same bytes may also sit under other
// paths, such as a provider copy of a scene file, so every location is considered.
func (database *Database) imageBlobTx(ctx context.Context, tx *sql.Tx, libraryID, blobID string) (string, int64, int64, error) {
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT mb.sha256,
		COALESCE(mi.width, 0), COALESCE(mi.height, 0), fl.relative_path FROM media_blobs mb
		JOIN file_locations fl ON fl.blob_id=mb.id AND fl.library_id=? AND fl.available=?
		LEFT JOIN media_inspections mi ON mi.blob_id=mb.id WHERE mb.id=?
		ORDER BY fl.source_id, fl.relative_path, fl.id`), libraryID, true, blobID)
	if err != nil {
		return "", 0, 0, fmt.Errorf("validate image blob: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var sha, relativePath string
		var width, height int64
		if err := rows.Scan(&sha, &width, &height, &relativePath); err != nil {
			return "", 0, 0, fmt.Errorf("validate image blob: %w", err)
		}
		if isImageCatalogPath(relativePath) {
			return sha, width, height, nil
		}
	}
	if err := rows.Err(); err != nil {
		return "", 0, 0, fmt.Errorf("validate image blob: %w", err)
	}
	return "", 0, 0, ErrImageInvalid
}

func (database *Database) createCatalogImageTx(ctx context.Context, tx *sql.Tx, params CreateCatalogImageParams) (CatalogImage, error) {
	sha, width, height, err := database.imageBlobTx(ctx, tx, params.LibraryID, params.BlobID)
	if err != nil {
		return CatalogImage{}, err
	}
	id, err := newUUIDv7()
	if err != nil {
		return CatalogImage{}, fmt.Errorf("create image identity: %w", err)
	}
	now := time.Now().UTC()
	_, err = tx.ExecContext(ctx, database.bind(`INSERT INTO catalog_images
		(id,library_id,blob_id,blob_sha256,identity_namespace,identity_key,title,description,captured_at,width,height,created_at,updated_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`), id, params.LibraryID, params.BlobID, sha,
		strings.TrimSpace(params.IdentityNamespace), strings.TrimSpace(params.IdentityKey), strings.TrimSpace(params.Title),
		strings.TrimSpace(params.Description), nullableTime(params.CapturedAt), width, height, formatTime(now), formatTime(now))
	if err != nil {
		return CatalogImage{}, fmt.Errorf("insert image: %w", err)
	}
	if err := database.replaceTargetRelationshipsTx(ctx, tx, params.LibraryID, "image", id, params.RelationshipIDs); err != nil {
		return CatalogImage{}, err
	}
	if err := database.insertRelationshipEvidenceTx(ctx, tx, params.LibraryID, "image", id, params.Evidence, now); err != nil {
		return CatalogImage{}, err
	}
	return CatalogImage{ID: id}, nil
}

// Artwork stays addressable by ID for entity editing/delivery, but is not library
// media. Genuine imported photo sets and any user-owned copy remain browsable.
// Keep this predicate shared with discovery and statistics so counts agree.
const visibleCatalogImages = ` FROM catalog_images ci WHERE ci.library_id=? AND ` + imageVisibilitySQL

// matchedCatalogImages finds the images a condition matches before it checks their visibility: checked
// together, the visibility subqueries outweigh every scan's own cost, and PostgreSQL may walk the whole
// table in index order. OFFSET 0 keeps the two steps apart.
func matchedCatalogImages(condition string) string {
	return ` FROM (` + catalogImageMatches(condition) + ` OFFSET 0) ci WHERE ` + currentImageVisibilitySQL
}

// catalogImageMatches selects the images a condition matches, with what a search result needs of them.
func catalogImageMatches(condition string) string {
	return `SELECT id,library_id,blob_id,title,description,created_at,updated_at FROM catalog_images
		WHERE library_id=? AND ` + condition
}

// waitingImageLimit is how many image changes, or images they reach, may wait before every image is checked live. A
// refresh takes as many one by one.
const waitingImageLimit = "4096"

// waitingImagesSQL selects the images whose stored membership may be old. A changed date alone cannot make it so: the
// rule reads none (changedImages leaves it out too). The limits keep PostgreSQL from expecting more than it can hash.
const waitingImagesSQL = `WITH changes AS MATERIALIZED (SELECT dependency,key_id FROM browse_page_changes
		WHERE kind='image' AND dependency<>'timestamp' LIMIT ` + waitingImageLimit + `+1)
	SELECT id FROM (` + changedImages + `) waiting(id) LIMIT ` + waitingImageLimit + `+1`

// currentImageVisibilitySQL is imageVisibilitySQL answered from the image browser's stored membership, but for the images
// a change waits for. One statement reads both, so from one snapshot.
const currentImageVisibilitySQL = `CASE WHEN (SELECT EXISTS (SELECT 1 FROM browse_page_ready WHERE kind='image')
		AND NOT EXISTS (SELECT 1 FROM browse_page_changes WHERE kind='image' AND dependency='reset')
		AND NOT EXISTS (SELECT 1 FROM browse_page_changes WHERE kind='image' AND dependency<>'timestamp' OFFSET ` + waitingImageLimit + `))
		AND (SELECT COUNT(*)<=` + waitingImageLimit + ` FROM (` + waitingImagesSQL + `) waiting) AND ci.id NOT IN (` + waitingImagesSQL + `)
	THEN EXISTS (SELECT 1 FROM browse_page_members member WHERE member.kind='image' AND member.id=ci.id)
	ELSE ` + imageVisibilitySQL + ` END`

const imageVisibilitySQL = `(
	(NOT EXISTS (SELECT 1 FROM file_locations fl JOIN library_sources ls ON ls.id=fl.source_id
		WHERE fl.blob_id=ci.blob_id AND fl.library_id=ci.library_id AND ls.system_managed=TRUE)
	AND NOT EXISTS (SELECT 1 FROM gallery_items gi JOIN catalog_galleries g ON g.id=gi.gallery_id
		WHERE gi.image_id=ci.id AND g.library_id=ci.library_id AND g.provider_content_role='` + GalleryContentArtwork + `'))
	OR EXISTS (SELECT 1 FROM file_locations fl JOIN library_sources ls ON ls.id=fl.source_id
		WHERE fl.blob_id=ci.blob_id AND fl.library_id=ci.library_id AND ls.system_managed=FALSE)
	OR EXISTS (SELECT 1 FROM archive_image_locations ail JOIN library_sources ls ON ls.id=ail.source_id
		WHERE ail.member_blob_id=ci.blob_id AND ail.library_id=ci.library_id AND ls.system_managed=FALSE)
	OR EXISTS (SELECT 1 FROM gallery_items gi JOIN catalog_galleries g ON g.id=gi.gallery_id
		WHERE gi.image_id=ci.id AND g.library_id=ci.library_id AND g.provider_content_role='` + GalleryContentPhotoSet + `'))`

func (database *Database) ListCatalogImages(ctx context.Context, libraryID string, after time.Time, afterID string, limit int) (CatalogImagePage, error) {
	if limit < 1 || limit > imageGalleryPageLimit {
		return CatalogImagePage{}, ErrImageInvalid
	}
	var reader browseReader = database.sql
	from := visibleCatalogImages
	tx, err := database.browseSnapshot(ctx, "image")
	if err != nil {
		return CatalogImagePage{}, err
	}
	if tx != nil {
		defer tx.Rollback()
		reader = tx
		from = ` FROM browse_page_members WHERE kind='image' AND library_id=?`
	}
	var total int64
	if err := reader.QueryRowContext(ctx, database.bind(`SELECT COUNT(*)`+from), libraryID).Scan(&total); err != nil {
		return CatalogImagePage{}, fmt.Errorf("count catalog images: %w", err)
	}
	query := `SELECT id` + from
	arguments := []any{libraryID}
	if !after.IsZero() {
		query += ` AND (created_at,id)>(?,?)`
		arguments = append(arguments, formatTime(after), afterID)
	}
	query += ` ORDER BY created_at,id LIMIT ?`
	arguments = append(arguments, limit+1)
	rows, err := reader.QueryContext(ctx, database.bind(query), arguments...)
	if err != nil {
		return CatalogImagePage{}, fmt.Errorf("list image identities: %w", err)
	}
	ids := make([]string, 0, limit+1)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return CatalogImagePage{}, fmt.Errorf("scan image identity: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return CatalogImagePage{}, fmt.Errorf("iterate image identities: %w", err)
	}
	if err := rows.Close(); err != nil {
		return CatalogImagePage{}, fmt.Errorf("close image identities: %w", err)
	}
	hasMore := len(ids) > limit
	if hasMore {
		ids = ids[:limit]
	}
	if tx != nil {
		if err := tx.Commit(); err != nil {
			return CatalogImagePage{}, err
		}
	}
	items, err := database.loadCatalogImages(ctx, libraryID, ids)
	if err != nil {
		return CatalogImagePage{}, err
	}
	return CatalogImagePage{Items: items, HasMore: hasMore, Total: total}, nil
}

func (database *Database) GetCatalogImage(ctx context.Context, libraryID, imageID string) (CatalogImage, error) {
	images, err := database.loadCatalogImages(ctx, libraryID, []string{imageID})
	if err != nil {
		return CatalogImage{}, err
	}
	if len(images) == 0 {
		return CatalogImage{}, ErrImageNotFound
	}
	return images[0], nil
}

const imageHydrationBatchSize = 200

func (database *Database) loadCatalogImages(ctx context.Context, libraryID string, ids []string) ([]CatalogImage, error) {
	if len(ids) == 0 {
		return []CatalogImage{}, nil
	}
	byID := make(map[string]*CatalogImage, len(ids))
	for start := 0; start < len(ids); start += imageHydrationBatchSize {
		end := min(start+imageHydrationBatchSize, len(ids))
		batch := ids[start:end]
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		arguments := make([]any, 0, len(batch)+1)
		arguments = append(arguments, libraryID)
		for _, id := range batch {
			arguments = append(arguments, id)
		}
		rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT id,library_id,blob_id,blob_sha256,
			identity_namespace,identity_key,title,description,captured_at,width,height,created_at,updated_at
			FROM catalog_images WHERE library_id=? AND id IN (`+placeholders+`)`), arguments...)
		if err != nil {
			return nil, fmt.Errorf("load image identities: %w", err)
		}
		for rows.Next() {
			var image CatalogImage
			var blobID, capturedAt sql.NullString
			var createdAt, updatedAt string
			if err := rows.Scan(&image.ID, &image.LibraryID, &blobID, &image.BlobSHA256, &image.IdentityNamespace,
				&image.IdentityKey, &image.Title, &image.Description, &capturedAt, &image.Width, &image.Height,
				&createdAt, &updatedAt); err != nil {
				_ = rows.Close()
				return nil, fmt.Errorf("scan image identity: %w", err)
			}
			image.BlobID = blobID.String
			if capturedAt.Valid {
				value, err := parseTime(capturedAt.String)
				if err != nil {
					_ = rows.Close()
					return nil, err
				}
				image.CapturedAt = &value
			}
			image.CreatedAt, err = parseTime(createdAt)
			if err != nil {
				_ = rows.Close()
				return nil, err
			}
			image.UpdatedAt, err = parseTime(updatedAt)
			if err != nil {
				_ = rows.Close()
				return nil, err
			}
			byID[image.ID] = &image
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("iterate image identities: %w", err)
		}
		if err := rows.Close(); err != nil {
			return nil, fmt.Errorf("close image identities: %w", err)
		}
		if err := database.hydrateCatalogImageBatch(ctx, libraryID, batch, byID); err != nil {
			return nil, err
		}
	}
	items := make([]CatalogImage, 0, len(ids))
	for _, id := range ids {
		image := byID[id]
		if image == nil {
			continue
		}
		items = append(items, *image)
	}
	return items, nil
}

func (database *Database) hydrateCatalogImageBatch(ctx context.Context, libraryID string, ids []string, byID map[string]*CatalogImage) error {
	imagePlaceholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	imageArguments := make([]any, 0, len(ids))
	blobIDs := make([]string, 0, len(ids))
	blobImages := make(map[string][]*CatalogImage)
	for _, id := range ids {
		imageArguments = append(imageArguments, id)
		if image := byID[id]; image != nil && image.BlobID != "" {
			if _, found := blobImages[image.BlobID]; !found {
				blobIDs = append(blobIDs, image.BlobID)
			}
			blobImages[image.BlobID] = append(blobImages[image.BlobID], image)
		}
	}
	artwork, err := database.loadArtworkStatesWith(ctx, database.sql, ArtworkTargetImage, ids)
	if err != nil {
		return err
	}
	for id, state := range artwork {
		if image := byID[id]; image != nil {
			image.Artwork = state
		}
	}
	if len(blobIDs) > 0 {
		blobPlaceholders := strings.TrimSuffix(strings.Repeat("?,", len(blobIDs)), ",")
		availabilityArguments := []any{true, libraryID, true}
		for _, blobID := range blobIDs {
			availabilityArguments = append(availabilityArguments, blobID)
		}
		availabilityArguments = append(availabilityArguments, true, true, libraryID, true)
		for _, blobID := range blobIDs {
			availabilityArguments = append(availabilityArguments, blobID)
		}
		rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT fl.blob_id FROM file_locations fl
			JOIN library_sources ls ON ls.id=fl.source_id AND ls.enabled=?
			WHERE fl.library_id=? AND fl.available=? AND fl.blob_id IN (`+blobPlaceholders+`) GROUP BY fl.blob_id
			UNION SELECT ail.member_blob_id FROM archive_image_locations ail
			JOIN file_locations fl ON fl.id=ail.archive_location_id AND fl.available=?
			JOIN library_sources ls ON ls.id=ail.source_id AND ls.enabled=?
			WHERE ail.library_id=? AND ail.available=? AND ail.member_blob_id IN (`+blobPlaceholders+`)
			GROUP BY ail.member_blob_id`), availabilityArguments...)
		if err != nil {
			return fmt.Errorf("load image availability: %w", err)
		}
		for rows.Next() {
			var blobID string
			if err := rows.Scan(&blobID); err != nil {
				_ = rows.Close()
				return fmt.Errorf("scan image availability: %w", err)
			}
			for _, image := range blobImages[blobID] {
				image.OriginalAvailable = true
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return fmt.Errorf("iterate image availability: %w", err)
		}
		if err := rows.Close(); err != nil {
			return fmt.Errorf("close image availability: %w", err)
		}

		assetArguments := []any{libraryID}
		for _, blobID := range blobIDs {
			assetArguments = append(assetArguments, blobID)
		}
		rows, err = database.sql.QueryContext(ctx, database.bind(`SELECT id,blob_id,asset_type,status FROM generated_assets
			WHERE library_id=? AND blob_id IN (`+blobPlaceholders+`) AND asset_type IN ('thumbnail','clip')
			ORDER BY blob_id,created_at DESC,id DESC`), assetArguments...)
		if err != nil {
			return fmt.Errorf("load image assets: %w", err)
		}
		for rows.Next() {
			var item ImageAssetState
			var blobID, kind string
			if err := rows.Scan(&item.ID, &blobID, &kind, &item.Status); err != nil {
				_ = rows.Close()
				return fmt.Errorf("scan image asset: %w", err)
			}
			for _, image := range blobImages[blobID] {
				if kind == "thumbnail" && image.Thumbnail == nil {
					copy := item
					image.Thumbnail = &copy
				} else if kind == "clip" && image.Clip == nil {
					copy := item
					image.Clip = &copy
				}
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return fmt.Errorf("iterate image assets: %w", err)
		}
		if err := rows.Close(); err != nil {
			return fmt.Errorf("close image assets: %w", err)
		}
	}

	relationshipArguments := append(append([]any(nil), imageArguments...), true)
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT r.image_id,e.id,e.library_id,e.kind,e.name,
		e.description,e.parent_id,e.created_at,e.updated_at FROM image_catalog_entities r
		JOIN catalog_entities e ON e.id=r.entity_id WHERE r.image_id IN (`+imagePlaceholders+`)
		AND (NOT EXISTS (SELECT 1 FROM metadata_provider_relationship_ownership o WHERE o.target_kind='image'
		AND o.target_id=r.image_id AND o.entity_id=r.entity_id) OR EXISTS (SELECT 1 FROM metadata_provider_relationship_ownership o
		WHERE o.target_kind='image' AND o.target_id=r.image_id AND o.entity_id=r.entity_id AND o.active=?)
		OR EXISTS (SELECT 1 FROM catalog_manual_relationship_authority m WHERE m.target_kind='image'
		AND m.target_id=r.image_id AND m.entity_id=r.entity_id)) ORDER BY r.image_id,e.kind,e.name,e.id`), relationshipArguments...)
	if err != nil {
		return fmt.Errorf("load image relationships: %w", err)
	}
	for rows.Next() {
		var imageID string
		var item CatalogEntity
		var parent sql.NullString
		var createdAt, updatedAt string
		if err := rows.Scan(&imageID, &item.ID, &item.LibraryID, &item.Kind, &item.Name, &item.Description,
			&parent, &createdAt, &updatedAt); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan image relationship: %w", err)
		}
		if parent.Valid {
			item.ParentID = &parent.String
		}
		item.CreatedAt, err = parseTime(createdAt)
		if err != nil {
			_ = rows.Close()
			return err
		}
		item.UpdatedAt, err = parseTime(updatedAt)
		if err != nil {
			_ = rows.Close()
			return err
		}
		if image := byID[imageID]; image != nil {
			image.Relationships = append(image.Relationships, item)
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate image relationships: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close image relationships: %w", err)
	}

	rows, err = database.sql.QueryContext(ctx, database.bind(`SELECT target_id,id,namespace,external_id,evidence_json,
		resolved_entity_id,created_at FROM catalog_relationship_evidence WHERE target_kind='image'
		AND target_id IN (`+imagePlaceholders+`) ORDER BY target_id,created_at,id`), imageArguments...)
	if err != nil {
		return fmt.Errorf("load image relationship evidence: %w", err)
	}
	for rows.Next() {
		var imageID, evidence, createdAt string
		var item RelationshipEvidence
		var resolved sql.NullString
		if err := rows.Scan(&imageID, &item.ID, &item.Namespace, &item.ExternalID, &evidence, &resolved, &createdAt); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan image relationship evidence: %w", err)
		}
		item.EvidenceJSON, item.ResolvedEntityID = json.RawMessage(evidence), resolved.String
		item.CreatedAt, err = parseTime(createdAt)
		if err != nil {
			_ = rows.Close()
			return err
		}
		if image := byID[imageID]; image != nil {
			image.Evidence = append(image.Evidence, item)
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate image relationship evidence: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close image relationship evidence: %w", err)
	}
	return nil
}

func (database *Database) UpdateCatalogImage(ctx context.Context, libraryID, imageID string, params UpdateCatalogImageParams) (CatalogImage, error) {
	if params.Title != nil && (len(strings.TrimSpace(*params.Title)) < 1 || len(*params.Title) > 160) ||
		params.Description != nil && len(*params.Description) > 10000 ||
		params.RelationshipIDs != nil && len(*params.RelationshipIDs) > 200 {
		return CatalogImage{}, ErrImageInvalid
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return CatalogImage{}, fmt.Errorf("begin image update: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var exists int
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT 1 FROM catalog_images WHERE library_id=? AND id=?`), libraryID, imageID).Scan(&exists); errors.Is(err, sql.ErrNoRows) {
		return CatalogImage{}, ErrImageNotFound
	} else if err != nil {
		return CatalogImage{}, fmt.Errorf("validate image update: %w", err)
	}
	if params.Title != nil {
		_, err = tx.ExecContext(ctx, database.bind(`UPDATE catalog_images SET title=?,updated_at=? WHERE id=?`), strings.TrimSpace(*params.Title), formatTime(time.Now().UTC()), imageID)
	}
	if err == nil && params.Description != nil {
		_, err = tx.ExecContext(ctx, database.bind(`UPDATE catalog_images SET description=?,updated_at=? WHERE id=?`), strings.TrimSpace(*params.Description), formatTime(time.Now().UTC()), imageID)
	}
	if err == nil && params.CapturedAt != nil {
		_, err = tx.ExecContext(ctx, database.bind(`UPDATE catalog_images SET captured_at=?,updated_at=? WHERE id=?`), nullableTime(*params.CapturedAt), formatTime(time.Now().UTC()), imageID)
	}
	if err != nil {
		return CatalogImage{}, fmt.Errorf("update image: %w", err)
	}
	if params.RelationshipIDs != nil {
		if err := database.recordManualRelationshipRejectionsTx(ctx, tx, "image", imageID, *params.RelationshipIDs); err != nil {
			return CatalogImage{}, err
		}
		if err := database.replaceTargetRelationshipsTx(ctx, tx, libraryID, "image", imageID, *params.RelationshipIDs); err != nil {
			return CatalogImage{}, err
		}
		if err := database.recordManualRelationshipAuthorityTx(ctx, tx, "image", imageID, *params.RelationshipIDs); err != nil {
			return CatalogImage{}, err
		}
	}
	if err := database.enqueueCatalogImageChangedTx(ctx, tx, libraryID, "update", []string{imageID}); err != nil {
		return CatalogImage{}, err
	}
	if err := tx.Commit(); err != nil {
		return CatalogImage{}, fmt.Errorf("commit image update: %w", err)
	}
	return database.GetCatalogImage(ctx, libraryID, imageID)
}

func (database *Database) DeleteCatalogImage(ctx context.Context, libraryID, imageID string, force bool) error {
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin image deletion: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var references int64
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM gallery_items gi JOIN catalog_images i ON i.id=gi.image_id
		WHERE i.library_id=? AND i.id=?`), libraryID, imageID).Scan(&references); err != nil {
		return fmt.Errorf("count image gallery references: %w", err)
	}
	if references > 0 && !force {
		return ErrImageInUse
	}
	if _, err := tx.ExecContext(ctx, database.bind(automaticArtworkOnly(`DELETE FROM catalog_artwork_bindings
		WHERE library_id=? AND target_kind=? AND target_id IN (
			SELECT gallery_id FROM gallery_items WHERE image_id=?
			UNION SELECT id FROM catalog_galleries WHERE cover_image_id=?)`)), libraryID,
		ArtworkTargetGallery, imageID, imageID, manualArtworkRecipeVersion); err != nil {
		return fmt.Errorf("reset affected gallery artwork: %w", err)
	}
	if force {
		if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM gallery_items WHERE image_id=?`), imageID); err != nil {
			return fmt.Errorf("remove image gallery references: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM catalog_relationship_evidence WHERE target_kind='image' AND target_id=?`), imageID); err != nil {
		return fmt.Errorf("delete image relationship evidence: %w", err)
	}
	if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM catalog_artwork_bindings
		WHERE library_id=? AND target_kind=? AND target_id=?`), libraryID, ArtworkTargetImage, imageID); err != nil {
		return fmt.Errorf("delete image artwork: %w", err)
	}
	result, err := tx.ExecContext(ctx, database.bind(`DELETE FROM catalog_images WHERE library_id=? AND id=?`), libraryID, imageID)
	if err != nil {
		return fmt.Errorf("delete image: %w", err)
	}
	if count, _ := result.RowsAffected(); count == 0 {
		return ErrImageNotFound
	}
	if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM extension_relationship_proposals
		WHERE library_id=? AND target_kind='image' AND target_id=?`), libraryID, imageID); err != nil {
		return fmt.Errorf("delete image extension proposals: %w", err)
	}
	if err := database.enqueueCatalogImageChangedTx(ctx, tx, libraryID, "delete", []string{imageID}); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit image deletion: %w", err)
	}
	return nil
}

func (database *Database) BulkUpdateCatalogImages(ctx context.Context, libraryID string, updates []CatalogImageUpdate) error {
	if len(updates) < 1 || len(updates) > 100 {
		return ErrImageInvalid
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin bulk image update: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	seen := make(map[string]bool, len(updates))
	for _, update := range updates {
		if seen[update.ID] || strings.TrimSpace(update.ID) == "" ||
			update.Params.Title != nil && (len(strings.TrimSpace(*update.Params.Title)) < 1 || len(*update.Params.Title) > 160) ||
			update.Params.Description != nil && len(*update.Params.Description) > 10000 ||
			update.Params.RelationshipIDs != nil && len(*update.Params.RelationshipIDs) > 200 {
			return ErrImageInvalid
		}
		seen[update.ID] = true
		var found int
		if err := tx.QueryRowContext(ctx, database.bind(`SELECT 1 FROM catalog_images WHERE library_id=? AND id=?`), libraryID, update.ID).Scan(&found); errors.Is(err, sql.ErrNoRows) {
			return ErrImageNotFound
		} else if err != nil {
			return fmt.Errorf("validate bulk image update: %w", err)
		}
		if update.Params.Title != nil {
			_, err = tx.ExecContext(ctx, database.bind(`UPDATE catalog_images SET title=?,updated_at=? WHERE id=?`), strings.TrimSpace(*update.Params.Title), formatTime(time.Now().UTC()), update.ID)
		}
		if err == nil && update.Params.Description != nil {
			_, err = tx.ExecContext(ctx, database.bind(`UPDATE catalog_images SET description=?,updated_at=? WHERE id=?`), strings.TrimSpace(*update.Params.Description), formatTime(time.Now().UTC()), update.ID)
		}
		if err == nil && update.Params.CapturedAt != nil {
			_, err = tx.ExecContext(ctx, database.bind(`UPDATE catalog_images SET captured_at=?,updated_at=? WHERE id=?`), nullableTime(*update.Params.CapturedAt), formatTime(time.Now().UTC()), update.ID)
		}
		if err != nil {
			return fmt.Errorf("bulk update image: %w", err)
		}
		if update.Params.RelationshipIDs != nil {
			if err := database.recordManualRelationshipRejectionsTx(ctx, tx, "image", update.ID, *update.Params.RelationshipIDs); err != nil {
				return err
			}
			if err := database.replaceTargetRelationshipsTx(ctx, tx, libraryID, "image", update.ID, *update.Params.RelationshipIDs); err != nil {
				return err
			}
			if err := database.recordManualRelationshipAuthorityTx(ctx, tx, "image", update.ID, *update.Params.RelationshipIDs); err != nil {
				return err
			}
		}
	}
	imageIDs := make([]string, 0, len(updates))
	for _, update := range updates {
		imageIDs = append(imageIDs, update.ID)
	}
	if err := database.enqueueCatalogImageChangedTx(ctx, tx, libraryID, "bulk_update", imageIDs); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit bulk image update: %w", err)
	}
	return nil
}

func (database *Database) CreateCatalogGallery(ctx context.Context, params CreateCatalogGalleryParams) (CatalogGallery, error) {
	if err := validateGallery(params); err != nil {
		return CatalogGallery{}, err
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return CatalogGallery{}, fmt.Errorf("begin gallery creation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	id, err := newUUIDv7()
	if err != nil {
		return CatalogGallery{}, fmt.Errorf("create gallery identity: %w", err)
	}
	now := time.Now().UTC()
	_, err = tx.ExecContext(ctx, database.bind(`INSERT INTO catalog_galleries
		(id,library_id,identity_namespace,identity_key,name,description,gallery_kind,origin_digest,cover_image_id,created_at,updated_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?)`), id, params.LibraryID, strings.TrimSpace(params.IdentityNamespace),
		strings.TrimSpace(params.IdentityKey), strings.TrimSpace(params.Name), strings.TrimSpace(params.Description), params.Kind,
		strings.ToLower(params.OriginDigest), nullableString(params.CoverImageID), formatTime(now), formatTime(now))
	if err != nil {
		return CatalogGallery{}, fmt.Errorf("insert gallery: %w", err)
	}
	if err := database.replaceGalleryContentsTx(ctx, tx, params.LibraryID, id, params.CoverImageID, params.Chapters, params.Items); err != nil {
		return CatalogGallery{}, err
	}
	if err := database.replaceTargetRelationshipsTx(ctx, tx, params.LibraryID, "gallery", id, params.RelationshipIDs); err != nil {
		return CatalogGallery{}, err
	}
	if err := database.insertRelationshipEvidenceTx(ctx, tx, params.LibraryID, "gallery", id, params.Evidence, now); err != nil {
		return CatalogGallery{}, err
	}
	if err := database.enqueueCatalogChangedTx(ctx, tx, "catalog.galleries", json.RawMessage(`{"operation":"create"}`)); err != nil {
		return CatalogGallery{}, err
	}
	if err := tx.Commit(); err != nil {
		return CatalogGallery{}, fmt.Errorf("commit gallery creation: %w", err)
	}
	return database.GetCatalogGallery(ctx, params.LibraryID, id)
}

func validateGallery(params CreateCatalogGalleryParams) error {
	if strings.TrimSpace(params.LibraryID) == "" || len(strings.TrimSpace(params.IdentityNamespace)) < 1 || len(params.IdentityNamespace) > 80 ||
		len(strings.TrimSpace(params.IdentityKey)) < 1 || len(params.IdentityKey) > 191 || len(strings.TrimSpace(params.Name)) < 1 ||
		len(params.Name) > 160 || len(params.Description) > 10000 || (params.Kind != GalleryFolder && params.Kind != GalleryZIP && params.Kind != GalleryManual) ||
		len(params.OriginDigest) != 64 || len(params.Chapters) > 200 || len(params.Items) > 5000 || len(params.RelationshipIDs) > 200 {
		return ErrGalleryInvalid
	}
	return nil
}

func (database *Database) replaceGalleryContentsTx(ctx context.Context, tx *sql.Tx, libraryID, galleryID, coverImageID string,
	chapters []GalleryChapter, items []GalleryItemInput) error {
	chapterSet := make(map[int64]bool, len(chapters))
	for _, chapter := range chapters {
		if chapter.Index < 0 || len(strings.TrimSpace(chapter.Title)) < 1 || len(chapter.Title) > 160 || chapterSet[chapter.Index] {
			return ErrGalleryInvalid
		}
		chapterSet[chapter.Index] = true
	}
	positions := make(map[int64]bool, len(items))
	imageIDs := make(map[string]bool, len(items)+1)
	if coverImageID != "" {
		imageIDs[coverImageID] = true
	}
	for _, item := range items {
		if item.Position < 0 || strings.TrimSpace(item.ImageID) == "" || positions[item.Position] ||
			item.ChapterIndex != nil && !chapterSet[*item.ChapterIndex] {
			return ErrGalleryInvalid
		}
		positions[item.Position], imageIDs[item.ImageID] = true, true
	}
	for imageID := range imageIDs {
		var found int
		if err := tx.QueryRowContext(ctx, database.bind(`SELECT 1 FROM catalog_images WHERE library_id=? AND id=?`), libraryID, imageID).Scan(&found); errors.Is(err, sql.ErrNoRows) {
			return ErrGalleryInvalid
		} else if err != nil {
			return fmt.Errorf("validate gallery image: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM gallery_items WHERE gallery_id=?`), galleryID); err != nil {
		return fmt.Errorf("clear gallery items: %w", err)
	}
	if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM gallery_chapters WHERE gallery_id=?`), galleryID); err != nil {
		return fmt.Errorf("clear gallery chapters: %w", err)
	}
	sort.Slice(chapters, func(i, j int) bool { return chapters[i].Index < chapters[j].Index })
	for _, chapter := range chapters {
		if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO gallery_chapters (gallery_id,chapter_index,title) VALUES (?,?,?)`), galleryID, chapter.Index, strings.TrimSpace(chapter.Title)); err != nil {
			return fmt.Errorf("insert gallery chapter: %w", err)
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Position < items[j].Position })
	for _, item := range items {
		var chapter any
		if item.ChapterIndex != nil {
			chapter = *item.ChapterIndex
		}
		if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO gallery_items (gallery_id,image_id,position,chapter_index) VALUES (?,?,?,?)`), galleryID, item.ImageID, item.Position, chapter); err != nil {
			return fmt.Errorf("insert gallery item: %w", err)
		}
	}
	return nil
}

func (database *Database) ListCatalogGalleries(ctx context.Context, libraryID string, after time.Time, afterID string, limit int, entityID string) (CatalogGalleryPage, error) {
	return database.listCatalogGalleries(ctx, libraryID, after, afterID, limit, entityID, ContentBlocks{})
}

// Both gallery listing paths page newest first. Break timestamp ties with
// the ID so the cursor can resume in the middle of an import batch.
const galleryOrder = "g.created_at DESC,g.id DESC"

func galleryAfter(after time.Time, afterID string, args *[]any) string {
	if after.IsZero() {
		return ""
	}
	*args = append(*args, formatTime(after), afterID)
	return " AND (g.created_at,g.id)<(?,?)"
}

func (database *Database) listCatalogGalleries(ctx context.Context, libraryID string, after time.Time, afterID string, limit int, entityID string,
	blocks ContentBlocks) (CatalogGalleryPage, error) {
	if limit < 1 || limit > imageGalleryPageLimit {
		return CatalogGalleryPage{}, ErrGalleryInvalid
	}
	entityID = strings.TrimSpace(entityID)
	entityFilter := ""
	visibility := ` AND g.` + BrowsableProviderGallerySQL
	countArguments := []any{libraryID}
	if entityID != "" {
		entityFilter = ` AND EXISTS (SELECT 1 FROM gallery_catalog_entities gce WHERE gce.gallery_id=g.id AND gce.entity_id=?)`
		countArguments = append(countArguments, entityID)
		// Entity galleries include their provider portraits and artwork. The
		// general library feed still lists only browsable photo sets.
		visibility = ""
	}
	count, countValues := `SELECT COUNT(*) FROM catalog_galleries g WHERE g.library_id=?`+visibility+entityFilter, countArguments
	if !blocks.Empty() {
		count, countValues = blocks.allowedCountSQL(blockedGalleries, `SELECT g.id FROM catalog_galleries g WHERE g.library_id=?`+visibility+entityFilter,
			countArguments)
	}
	var total int64
	if err := database.sql.QueryRowContext(ctx, database.bind(count), countValues...).Scan(&total); err != nil {
		return CatalogGalleryPage{}, fmt.Errorf("count catalog galleries: %w", err)
	}
	query := `SELECT g.id,g.library_id,g.identity_namespace,g.identity_key,g.name,g.description,g.gallery_kind,
		g.origin_digest,COALESCE(g.cover_image_id,
			(SELECT gi.image_id FROM gallery_items gi WHERE gi.gallery_id=g.id ORDER BY gi.position LIMIT 1)),
		g.created_at,g.updated_at,
		(SELECT COUNT(*) FROM gallery_items gi WHERE gi.gallery_id=g.id),
		(SELECT COUNT(*) FROM gallery_chapters gc WHERE gc.gallery_id=g.id)
		FROM catalog_galleries g WHERE g.library_id=?` + visibility + entityFilter
	arguments := append([]any{}, countArguments...)
	query += galleryAfter(after, afterID, &arguments)
	query += " ORDER BY " + galleryOrder + " LIMIT ?"
	arguments = append(arguments, limit+1)
	if !blocks.Empty() {
		query, arguments = allowedGalleryPageSQL(blocks, visibility+entityFilter, countArguments, after, afterID, limit+1)
	}
	rows, err := database.sql.QueryContext(ctx, database.bind(query), arguments...)
	if err != nil {
		return CatalogGalleryPage{}, fmt.Errorf("list gallery identities: %w", err)
	}
	items := make([]CatalogGallery, 0, limit+1)
	coverIDs := make([]string, 0, limit+1)
	for rows.Next() {
		var gallery CatalogGallery
		var cover sql.NullString
		var createdAt, updatedAt string
		if err := rows.Scan(&gallery.ID, &gallery.LibraryID, &gallery.IdentityNamespace, &gallery.IdentityKey,
			&gallery.Name, &gallery.Description, &gallery.Kind, &gallery.OriginDigest, &cover, &createdAt,
			&updatedAt, &gallery.ItemCount, &gallery.ChapterCount); err != nil {
			return CatalogGalleryPage{}, fmt.Errorf("scan gallery identity: %w", err)
		}
		gallery.CoverImageID = cover.String
		gallery.CreatedAt, err = parseTime(createdAt)
		if err != nil {
			return CatalogGalleryPage{}, err
		}
		gallery.UpdatedAt, err = parseTime(updatedAt)
		if err != nil {
			return CatalogGalleryPage{}, err
		}
		items = append(items, gallery)
		if len(items) <= limit && gallery.CoverImageID != "" {
			coverIDs = append(coverIDs, gallery.CoverImageID)
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return CatalogGalleryPage{}, fmt.Errorf("iterate gallery identities: %w", err)
	}
	if err := rows.Close(); err != nil {
		return CatalogGalleryPage{}, fmt.Errorf("close gallery identities: %w", err)
	}
	hasMore := len(items) > limit
	if hasMore {
		items = items[:limit]
	}
	coverImages, err := database.loadCatalogImages(ctx, libraryID, coverIDs)
	if err != nil {
		return CatalogGalleryPage{}, err
	}
	covers := make(map[string]CatalogImage, len(coverImages))
	for _, image := range coverImages {
		covers[image.ID] = image
	}
	for index := range items {
		if cover, found := covers[items[index].CoverImageID]; found {
			items[index].Items = []GalleryItem{{Image: cover}}
		}
	}
	galleryIDs := make([]string, len(items))
	for index := range items {
		galleryIDs[index] = items[index].ID
	}
	artwork, err := database.loadArtworkStatesWith(ctx, database.sql, ArtworkTargetGallery, galleryIDs)
	if err != nil {
		return CatalogGalleryPage{}, err
	}
	for index := range items {
		items[index].Artwork = artwork[items[index].ID]
	}
	if err := database.dropBlockedArtwork(ctx, blocks, items); err != nil {
		return CatalogGalleryPage{}, err
	}
	return CatalogGalleryPage{Items: items, HasMore: hasMore, Total: total}, nil
}

func (database *Database) GetCatalogGallery(ctx context.Context, libraryID, galleryID string) (CatalogGallery, error) {
	var gallery CatalogGallery
	var cover sql.NullString
	var createdAt, updatedAt string
	err := database.sql.QueryRowContext(ctx, database.bind(`SELECT id,library_id,identity_namespace,identity_key,
		name,description,gallery_kind,origin_digest,cover_image_id,created_at,updated_at
		FROM catalog_galleries WHERE library_id=? AND id=?`), libraryID, galleryID).Scan(&gallery.ID,
		&gallery.LibraryID, &gallery.IdentityNamespace, &gallery.IdentityKey, &gallery.Name, &gallery.Description,
		&gallery.Kind, &gallery.OriginDigest, &cover, &createdAt, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return CatalogGallery{}, ErrGalleryNotFound
	}
	if err != nil {
		return CatalogGallery{}, fmt.Errorf("get gallery: %w", err)
	}
	gallery.CoverImageID = cover.String
	if err := database.sql.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM gallery_items WHERE gallery_id=?`), gallery.ID).Scan(&gallery.ItemCount); err != nil {
		return CatalogGallery{}, fmt.Errorf("count gallery items: %w", err)
	}
	gallery.CreatedAt, err = parseTime(createdAt)
	if err != nil {
		return CatalogGallery{}, err
	}
	gallery.UpdatedAt, err = parseTime(updatedAt)
	if err != nil {
		return CatalogGallery{}, err
	}
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT chapter_index,title FROM gallery_chapters WHERE gallery_id=? ORDER BY chapter_index`), gallery.ID)
	if err != nil {
		return CatalogGallery{}, fmt.Errorf("list gallery chapters: %w", err)
	}
	for rows.Next() {
		var chapter GalleryChapter
		if err := rows.Scan(&chapter.Index, &chapter.Title); err != nil {
			_ = rows.Close()
			return CatalogGallery{}, fmt.Errorf("scan gallery chapter: %w", err)
		}
		gallery.Chapters = append(gallery.Chapters, chapter)
	}
	if err := rows.Close(); err != nil {
		return CatalogGallery{}, fmt.Errorf("close gallery chapters: %w", err)
	}
	gallery.ChapterCount = int64(len(gallery.Chapters))
	rows, err = database.sql.QueryContext(ctx, database.bind(`SELECT image_id,position,chapter_index FROM gallery_items WHERE gallery_id=? ORDER BY position`), gallery.ID)
	if err != nil {
		return CatalogGallery{}, fmt.Errorf("list gallery items: %w", err)
	}
	type galleryItemReference struct {
		imageID      string
		position     int64
		chapterIndex *int64
	}
	references := make([]galleryItemReference, 0)
	for rows.Next() {
		var imageID string
		var position int64
		var chapter sql.NullInt64
		if err := rows.Scan(&imageID, &position, &chapter); err != nil {
			_ = rows.Close()
			return CatalogGallery{}, fmt.Errorf("scan gallery item: %w", err)
		}
		var chapterIndex *int64
		if chapter.Valid {
			value := chapter.Int64
			chapterIndex = &value
		}
		references = append(references, galleryItemReference{imageID: imageID, position: position, chapterIndex: chapterIndex})
	}
	if err := rows.Close(); err != nil {
		return CatalogGallery{}, fmt.Errorf("close gallery items: %w", err)
	}
	imageIDs := make([]string, 0, len(references))
	for _, reference := range references {
		imageIDs = append(imageIDs, reference.imageID)
	}
	images, err := database.loadCatalogImages(ctx, libraryID, imageIDs)
	if err != nil {
		return CatalogGallery{}, err
	}
	imagesByID := make(map[string]CatalogImage, len(images))
	for _, image := range images {
		imagesByID[image.ID] = image
	}
	for _, reference := range references {
		item := GalleryItem{Position: reference.position, ChapterIndex: reference.chapterIndex}
		var found bool
		item.Image, found = imagesByID[reference.imageID]
		if !found {
			return CatalogGallery{}, ErrGalleryInvalid
		}
		gallery.Items = append(gallery.Items, item)
	}
	gallery.Relationships, err = database.listTargetRelationships(ctx, "gallery", gallery.ID)
	if err != nil {
		return CatalogGallery{}, err
	}
	sceneRows, err := database.sql.QueryContext(ctx, database.bind(`SELECT s.id,s.title FROM catalog_gallery_scenes gs
		JOIN scenes s ON s.id=gs.scene_id WHERE gs.gallery_id=? ORDER BY s.title,s.id LIMIT 200`), gallery.ID)
	if err != nil {
		return CatalogGallery{}, fmt.Errorf("list gallery scenes: %w", err)
	}
	for sceneRows.Next() {
		var scene RelatedScene
		if err := sceneRows.Scan(&scene.ID, &scene.Title); err != nil {
			_ = sceneRows.Close()
			return CatalogGallery{}, fmt.Errorf("scan gallery scene: %w", err)
		}
		gallery.Scenes = append(gallery.Scenes, scene)
	}
	if err := sceneRows.Err(); err != nil {
		_ = sceneRows.Close()
		return CatalogGallery{}, fmt.Errorf("iterate gallery scenes: %w", err)
	}
	if err := sceneRows.Close(); err != nil {
		return CatalogGallery{}, fmt.Errorf("close gallery scenes: %w", err)
	}
	gallery.Evidence, err = database.listRelationshipEvidence(ctx, "gallery", gallery.ID)
	if err != nil {
		return CatalogGallery{}, err
	}
	artwork, err := database.loadArtworkStatesWith(ctx, database.sql, ArtworkTargetGallery, []string{gallery.ID})
	gallery.Artwork = artwork[gallery.ID]
	return gallery, err
}

func (database *Database) UpdateCatalogGallery(ctx context.Context, libraryID, galleryID string, params UpdateCatalogGalleryParams) (CatalogGallery, error) {
	current, err := database.GetCatalogGallery(ctx, libraryID, galleryID)
	if err != nil {
		return CatalogGallery{}, err
	}
	name, description, cover := current.Name, current.Description, current.CoverImageID
	chapters := current.Chapters
	items := make([]GalleryItemInput, len(current.Items))
	for index, item := range current.Items {
		items[index] = GalleryItemInput{ImageID: item.Image.ID, Position: item.Position, ChapterIndex: item.ChapterIndex}
	}
	if params.Name != nil {
		name = *params.Name
	}
	if params.Description != nil {
		description = *params.Description
	}
	if params.CoverImageID != nil {
		cover = *params.CoverImageID
	}
	if params.Chapters != nil {
		chapters = *params.Chapters
	}
	if params.Items != nil {
		items = *params.Items
	}
	validation := CreateCatalogGalleryParams{LibraryID: libraryID, IdentityNamespace: current.IdentityNamespace,
		IdentityKey: current.IdentityKey, Name: name, Description: description, OriginDigest: current.OriginDigest,
		Kind: current.Kind, CoverImageID: cover, Chapters: chapters, Items: items}
	if err := validateGallery(validation); err != nil {
		return CatalogGallery{}, err
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return CatalogGallery{}, fmt.Errorf("begin gallery update: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, database.bind(`UPDATE catalog_galleries SET name=?,description=?,cover_image_id=?,updated_at=? WHERE library_id=? AND id=?`),
		strings.TrimSpace(name), strings.TrimSpace(description), nullableString(cover), formatTime(time.Now().UTC()), libraryID, galleryID); err != nil {
		return CatalogGallery{}, fmt.Errorf("update gallery: %w", err)
	}
	if params.CoverImageID != nil || params.Items != nil && current.CoverImageID == "" {
		if _, err := tx.ExecContext(ctx, database.bind(automaticArtworkOnly(`DELETE FROM catalog_artwork_bindings
			WHERE library_id=? AND target_kind=? AND target_id=? AND role=?`)), libraryID, ArtworkTargetGallery,
			galleryID, "cover", manualArtworkRecipeVersion); err != nil {
			return CatalogGallery{}, fmt.Errorf("reset changed gallery artwork: %w", err)
		}
	}
	if err := database.replaceGalleryContentsTx(ctx, tx, libraryID, galleryID, cover, chapters, items); err != nil {
		return CatalogGallery{}, err
	}
	if _, err := tx.ExecContext(ctx, database.bind(`UPDATE catalog_galleries SET
		manual_order=CASE WHEN ? THEN TRUE ELSE manual_order END,
		manual_cover=CASE WHEN ? THEN TRUE ELSE manual_cover END WHERE library_id=? AND id=?`),
		params.Items != nil || params.Chapters != nil, params.CoverImageID != nil, libraryID, galleryID); err != nil {
		return CatalogGallery{}, fmt.Errorf("retain manual gallery choices: %w", err)
	}
	if params.RelationshipIDs != nil {
		if err := database.recordManualRelationshipRejectionsTx(ctx, tx, "gallery", galleryID, *params.RelationshipIDs); err != nil {
			return CatalogGallery{}, err
		}
		if err := database.replaceTargetRelationshipsTx(ctx, tx, libraryID, "gallery", galleryID, *params.RelationshipIDs); err != nil {
			return CatalogGallery{}, err
		}
		if err := database.recordManualRelationshipAuthorityTx(ctx, tx, "gallery", galleryID, *params.RelationshipIDs); err != nil {
			return CatalogGallery{}, err
		}
	}
	if err := database.enqueueCatalogChangedTx(ctx, tx, "catalog.galleries", json.RawMessage(`{"operation":"update"}`)); err != nil {
		return CatalogGallery{}, err
	}
	if err := tx.Commit(); err != nil {
		return CatalogGallery{}, fmt.Errorf("commit gallery update: %w", err)
	}
	return database.GetCatalogGallery(ctx, libraryID, galleryID)
}

func (database *Database) DeleteCatalogGallery(ctx context.Context, libraryID, galleryID string) error {
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin gallery deletion: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM catalog_relationship_evidence WHERE target_kind='gallery' AND target_id=?`), galleryID); err != nil {
		return fmt.Errorf("delete gallery relationship evidence: %w", err)
	}
	if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM catalog_artwork_bindings
		WHERE library_id=? AND target_kind=? AND target_id=?`), libraryID, ArtworkTargetGallery, galleryID); err != nil {
		return fmt.Errorf("delete gallery artwork: %w", err)
	}
	result, err := tx.ExecContext(ctx, database.bind(`DELETE FROM catalog_galleries WHERE library_id=? AND id=?`), libraryID, galleryID)
	if err != nil {
		return fmt.Errorf("delete gallery: %w", err)
	}
	if count, _ := result.RowsAffected(); count == 0 {
		return ErrGalleryNotFound
	}
	if err := database.enqueueCatalogChangedTx(ctx, tx, "catalog.galleries", json.RawMessage(`{"operation":"delete"}`)); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit gallery deletion: %w", err)
	}
	return nil
}

func (database *Database) BulkUpdateCatalogGalleries(ctx context.Context, libraryID string, updates []CatalogGalleryUpdate) error {
	if len(updates) < 1 || len(updates) > 100 {
		return ErrGalleryInvalid
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin bulk gallery update: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	seen := make(map[string]bool, len(updates))
	for _, update := range updates {
		if seen[update.ID] || strings.TrimSpace(update.ID) == "" ||
			update.Params.Name != nil && (len(strings.TrimSpace(*update.Params.Name)) < 1 || len(*update.Params.Name) > 160) ||
			update.Params.Description != nil && len(*update.Params.Description) > 10000 ||
			update.Params.RelationshipIDs != nil && len(*update.Params.RelationshipIDs) > 200 ||
			update.Params.Chapters != nil || update.Params.Items != nil || update.Params.CoverImageID != nil {
			return ErrGalleryInvalid
		}
		seen[update.ID] = true
		var found int
		if err := tx.QueryRowContext(ctx, database.bind(`SELECT 1 FROM catalog_galleries WHERE library_id=? AND id=?`), libraryID, update.ID).Scan(&found); errors.Is(err, sql.ErrNoRows) {
			return ErrGalleryNotFound
		} else if err != nil {
			return fmt.Errorf("validate bulk gallery update: %w", err)
		}
		if update.Params.Name != nil {
			_, err = tx.ExecContext(ctx, database.bind(`UPDATE catalog_galleries SET name=?,updated_at=? WHERE id=?`), strings.TrimSpace(*update.Params.Name), formatTime(time.Now().UTC()), update.ID)
		}
		if err == nil && update.Params.Description != nil {
			_, err = tx.ExecContext(ctx, database.bind(`UPDATE catalog_galleries SET description=?,updated_at=? WHERE id=?`), strings.TrimSpace(*update.Params.Description), formatTime(time.Now().UTC()), update.ID)
		}
		if err != nil {
			return fmt.Errorf("bulk update gallery: %w", err)
		}
		if update.Params.RelationshipIDs != nil {
			if err := database.recordManualRelationshipRejectionsTx(ctx, tx, "gallery", update.ID, *update.Params.RelationshipIDs); err != nil {
				return err
			}
			if err := database.replaceTargetRelationshipsTx(ctx, tx, libraryID, "gallery", update.ID, *update.Params.RelationshipIDs); err != nil {
				return err
			}
			if err := database.recordManualRelationshipAuthorityTx(ctx, tx, "gallery", update.ID, *update.Params.RelationshipIDs); err != nil {
				return err
			}
		}
	}
	if err := database.enqueueCatalogChangedTx(ctx, tx, "catalog.galleries", json.RawMessage(`{"operation":"bulk_update"}`)); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit bulk gallery update: %w", err)
	}
	return nil
}

func (database *Database) replaceTargetRelationshipsTx(ctx context.Context, tx *sql.Tx, libraryID, targetKind, targetID string, entityIDs []string) error {
	table, column := "image_catalog_entities", "image_id"
	if targetKind == "gallery" {
		table, column = "gallery_catalog_entities", "gallery_id"
	}
	if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM `+table+` WHERE `+column+`=?`), targetID); err != nil {
		return fmt.Errorf("clear %s relationships: %w", targetKind, err)
	}
	seen := make(map[string]bool, len(entityIDs))
	for _, entityID := range entityIDs {
		if seen[entityID] {
			continue
		}
		seen[entityID] = true
		var found int
		if err := tx.QueryRowContext(ctx, database.bind(`SELECT 1 FROM catalog_entities WHERE library_id=? AND id=?`), libraryID, entityID).Scan(&found); errors.Is(err, sql.ErrNoRows) {
			return ErrCatalogRelationshipInvalid
		} else if err != nil {
			return fmt.Errorf("validate %s relationship: %w", targetKind, err)
		}
		if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO `+table+` (`+column+`,entity_id) VALUES (?,?)`), targetID, entityID); err != nil {
			return fmt.Errorf("insert %s relationship: %w", targetKind, err)
		}
	}
	return nil
}

func (database *Database) recordManualRelationshipAuthorityTx(ctx context.Context, tx *sql.Tx, targetKind,
	targetID string, entityIDs []string) error {
	if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM catalog_manual_relationship_authority
		WHERE target_kind=? AND target_id=?`), targetKind, targetID); err != nil {
		return fmt.Errorf("clear manual %s relationship authority: %w", targetKind, err)
	}
	for _, entityID := range entityIDs {
		// A repeated entity is already recorded. ON CONFLICT rather than an
		// ignored error: a failed statement aborts a PostgreSQL transaction.
		if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO catalog_manual_relationship_authority
			(target_kind,target_id,entity_id,updated_at) VALUES (?,?,?,?) ON CONFLICT DO NOTHING`), targetKind,
			targetID, entityID, formatTime(time.Now().UTC())); err != nil {
			return fmt.Errorf("record manual %s relationship authority: %w", targetKind, err)
		}
	}
	return nil
}

func (database *Database) recordManualRelationshipRejectionsTx(ctx context.Context, tx *sql.Tx, targetKind,
	targetID string, retainedEntityIDs []string) error {
	table, column := "image_catalog_entities", "image_id"
	if targetKind == "gallery" {
		table, column = "gallery_catalog_entities", "gallery_id"
	}
	retained := make(map[string]struct{}, len(retainedEntityIDs))
	for _, entityID := range retainedEntityIDs {
		retained[entityID] = struct{}{}
		if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM catalog_manual_relationship_rejections
			WHERE target_kind=? AND target_id=? AND entity_id=?`), targetKind, targetID,
			entityID); err != nil {
			return fmt.Errorf("clear manual %s relationship rejection: %w", targetKind, err)
		}
	}
	// The previous relationships are read in full before any rejection is
	// written: a PostgreSQL connection runs one statement at a time, so the
	// transaction cannot write while it still streams rows.
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT entity_id FROM `+table+` WHERE `+column+`=?`), targetID)
	if err != nil {
		return fmt.Errorf("list previous manual %s relationships: %w", targetKind, err)
	}
	rejected := []string{}
	for rows.Next() {
		var entityID string
		if err := rows.Scan(&entityID); err != nil {
			_ = rows.Close()
			return err
		}
		if _, keep := retained[entityID]; !keep {
			rejected = append(rejected, entityID)
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("list previous manual %s relationships: %w", targetKind, err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("list previous manual %s relationships: %w", targetKind, err)
	}
	for _, entityID := range rejected {
		query := `INSERT INTO catalog_manual_relationship_rejections
			(extension_id,target_kind,target_id,entity_id,created_at) VALUES ('*',?,?,?,?)
			ON CONFLICT(extension_id,target_kind,target_id,entity_id) DO UPDATE SET created_at=excluded.created_at`
		if _, err := tx.ExecContext(ctx, database.bind(query), targetKind, targetID, entityID,
			formatTime(time.Now().UTC())); err != nil {
			return fmt.Errorf("record manual %s relationship rejection: %w", targetKind, err)
		}
	}
	return nil
}

func (database *Database) listTargetRelationships(ctx context.Context, targetKind, targetID string) ([]CatalogEntity, error) {
	table, column := "image_catalog_entities", "image_id"
	if targetKind == "gallery" {
		table, column = "gallery_catalog_entities", "gallery_id"
	}
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT e.id,e.library_id,e.kind,e.name,e.description,e.parent_id,e.created_at,e.updated_at
		FROM catalog_entities e JOIN `+table+` r ON r.entity_id=e.id WHERE r.`+column+`=?
		AND (NOT EXISTS (SELECT 1 FROM metadata_provider_relationship_ownership o WHERE o.target_kind=?
		AND o.target_id=? AND o.entity_id=e.id) OR EXISTS (SELECT 1 FROM metadata_provider_relationship_ownership o
		WHERE o.target_kind=? AND o.target_id=? AND o.entity_id=e.id AND o.active=?)
		OR EXISTS (SELECT 1 FROM catalog_manual_relationship_authority m WHERE m.target_kind=? AND m.target_id=?
		AND m.entity_id=e.id)) ORDER BY e.kind,e.name,e.id`), targetID, targetKind, targetID, targetKind, targetID,
		true, targetKind, targetID)
	if err != nil {
		return nil, fmt.Errorf("list %s relationships: %w", targetKind, err)
	}
	defer rows.Close()
	items := make([]CatalogEntity, 0)
	for rows.Next() {
		var item CatalogEntity
		var parent sql.NullString
		var createdAt, updatedAt string
		if err := rows.Scan(&item.ID, &item.LibraryID, &item.Kind, &item.Name, &item.Description, &parent, &createdAt, &updatedAt); err != nil {
			return nil, fmt.Errorf("scan %s relationship: %w", targetKind, err)
		}
		if parent.Valid {
			item.ParentID = &parent.String
		}
		item.CreatedAt, err = parseTime(createdAt)
		if err != nil {
			return nil, err
		}
		item.UpdatedAt, err = parseTime(updatedAt)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (database *Database) insertRelationshipEvidenceTx(ctx context.Context, tx *sql.Tx, libraryID, targetKind, targetID string,
	evidence []RelationshipEvidence, now time.Time) error {
	for _, item := range evidence {
		if len(strings.TrimSpace(item.Namespace)) < 1 || len(item.Namespace) > 80 || len(strings.TrimSpace(item.ExternalID)) < 1 ||
			len(item.ExternalID) > 191 || len(item.EvidenceJSON) > 10000 || !json.Valid(item.EvidenceJSON) {
			return ErrCatalogImportInvalid
		}
		if item.ResolvedEntityID != "" {
			var found int
			err := tx.QueryRowContext(ctx, database.bind(`SELECT 1 FROM catalog_entities WHERE library_id=? AND id=?`),
				libraryID, item.ResolvedEntityID).Scan(&found)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrCatalogRelationshipInvalid
			}
			if err != nil {
				return fmt.Errorf("validate relationship evidence entity: %w", err)
			}
		}
		id, err := newUUID()
		if err != nil {
			return fmt.Errorf("create relationship evidence identity: %w", err)
		}
		_, err = tx.ExecContext(ctx, database.bind(`INSERT INTO catalog_relationship_evidence
			(id,library_id,target_kind,target_id,namespace,external_id,evidence_json,resolved_entity_id,created_at)
			VALUES (?,?,?,?,?,?,?,?,?)`), id, libraryID, targetKind, targetID, strings.TrimSpace(item.Namespace),
			strings.TrimSpace(item.ExternalID), string(item.EvidenceJSON), nullableString(item.ResolvedEntityID), formatTime(now))
		if err != nil {
			return fmt.Errorf("insert relationship evidence: %w", err)
		}
	}
	return nil
}

func (database *Database) listRelationshipEvidence(ctx context.Context, targetKind, targetID string) ([]RelationshipEvidence, error) {
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT id,namespace,external_id,evidence_json,resolved_entity_id,created_at
		FROM catalog_relationship_evidence WHERE target_kind=? AND target_id=? ORDER BY created_at,id`), targetKind, targetID)
	if err != nil {
		return nil, fmt.Errorf("list relationship evidence: %w", err)
	}
	defer rows.Close()
	items := make([]RelationshipEvidence, 0)
	for rows.Next() {
		var item RelationshipEvidence
		var evidence string
		var resolved sql.NullString
		var createdAt string
		if err := rows.Scan(&item.ID, &item.Namespace, &item.ExternalID, &evidence, &resolved, &createdAt); err != nil {
			return nil, fmt.Errorf("scan relationship evidence: %w", err)
		}
		item.EvidenceJSON, item.ResolvedEntityID = json.RawMessage(evidence), resolved.String
		item.CreatedAt, err = parseTime(createdAt)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (database *Database) imageOriginalAvailable(ctx context.Context, libraryID, blobID string) (bool, error) {
	if blobID == "" {
		return false, nil
	}
	var count int64
	if err := database.sql.QueryRowContext(ctx, database.bind(`SELECT
		(SELECT COUNT(*) FROM file_locations fl JOIN library_sources ls ON ls.id=fl.source_id
			WHERE fl.library_id=? AND fl.blob_id=? AND fl.available=? AND ls.enabled=?) +
		(SELECT COUNT(*) FROM archive_image_locations ail
			JOIN file_locations fl ON fl.id=ail.archive_location_id
			JOIN library_sources ls ON ls.id=ail.source_id WHERE ail.library_id=? AND ail.member_blob_id=?
			AND ail.available=? AND fl.available=? AND ls.enabled=?)
	`), libraryID, blobID, true, true, libraryID, blobID, true, true, true).Scan(&count); err != nil {
		return false, fmt.Errorf("read image availability: %w", err)
	}
	return count > 0, nil
}

func (database *Database) latestImageAssets(ctx context.Context, libraryID, blobID string) (*ImageAssetState, *ImageAssetState, error) {
	if blobID == "" {
		return nil, nil, nil
	}
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT id,asset_type,status FROM generated_assets
		WHERE library_id=? AND blob_id=? AND asset_type IN ('thumbnail','clip') ORDER BY created_at DESC,id DESC`), libraryID, blobID)
	if err != nil {
		return nil, nil, fmt.Errorf("list image assets: %w", err)
	}
	defer rows.Close()
	var thumbnail, clip *ImageAssetState
	for rows.Next() {
		var item ImageAssetState
		var kind string
		if err := rows.Scan(&item.ID, &kind, &item.Status); err != nil {
			return nil, nil, fmt.Errorf("scan image asset: %w", err)
		}
		if kind == "thumbnail" && thumbnail == nil {
			copy := item
			thumbnail = &copy
		} else if kind == "clip" && clip == nil {
			copy := item
			clip = &copy
		}
	}
	return thumbnail, clip, rows.Err()
}

func (database *Database) ResolveImageOriginal(ctx context.Context, libraryID, imageID string) (OriginalImageLocation, error) {
	var location OriginalImageLocation
	err := database.sql.QueryRowContext(ctx, database.bind(`SELECT ls.locator,fl.relative_path,i.blob_sha256 FROM catalog_images i
		JOIN file_locations fl ON fl.blob_id=i.blob_id AND fl.library_id=i.library_id AND fl.available=?
		JOIN library_sources ls ON ls.id=fl.source_id AND ls.enabled=?
		WHERE i.library_id=? AND i.id=? AND (ls.kind=? OR (ls.kind=? AND ls.system_managed=TRUE)) ORDER BY fl.source_id,fl.relative_path LIMIT 1`),
		true, true, libraryID, imageID, LibrarySourceKindFilesystem, LibrarySourceKindObjectStore).Scan(&location.SourceRoot, &location.RelativePath,
		&location.BlobSHA256)
	if err == nil {
		return location, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return OriginalImageLocation{}, fmt.Errorf("resolve image original: %w", err)
	}
	err = database.sql.QueryRowContext(ctx, database.bind(`SELECT ls.locator,fl.relative_path,ail.member_path,i.blob_sha256
		FROM catalog_images i JOIN archive_image_locations ail ON ail.image_id=i.id AND ail.library_id=i.library_id
		AND ail.available=? JOIN file_locations fl ON fl.id=ail.archive_location_id AND fl.available=?
		JOIN library_sources ls ON ls.id=ail.source_id AND ls.enabled=? WHERE i.library_id=? AND i.id=?
		AND ls.kind=? ORDER BY ail.source_id,ail.archive_location_id,ail.position LIMIT 1`), true, true, true,
		libraryID, imageID, LibrarySourceKindFilesystem).Scan(&location.SourceRoot, &location.RelativePath,
		&location.ArchiveMemberPath, &location.BlobSHA256)
	if errors.Is(err, sql.ErrNoRows) {
		return OriginalImageLocation{}, ErrImageOriginalNotFound
	}
	if err != nil {
		return OriginalImageLocation{}, fmt.Errorf("resolve image original: %w", err)
	}
	return location, nil
}

type GeneratedAssetContent struct {
	AssetType        string
	StorageKey       string
	Checksum         string
	Status           string
	RepairGeneration int64
}

func (database *Database) ResolveGeneratedAssetContent(ctx context.Context, libraryID, assetID string) (GeneratedAssetContent, error) {
	var content GeneratedAssetContent
	var parametersJSON, blobID string
	err := database.sql.QueryRowContext(ctx, database.bind(`SELECT COALESCE(storage_key,''),COALESCE(checksum,''),status,attempt_count,asset_type,parameters_json,blob_id FROM generated_assets
		WHERE library_id=? AND id=?`), libraryID, assetID).Scan(&content.StorageKey, &content.Checksum, &content.Status, &content.RepairGeneration,
		&content.AssetType, &parametersJSON, &blobID)
	if errors.Is(err, sql.ErrNoRows) {
		return GeneratedAssetContent{}, ErrGeneratedAssetNotFound
	}
	if err != nil {
		return GeneratedAssetContent{}, fmt.Errorf("resolve generated asset content: %w", err)
	}
	if content.Status == string(GeneratedAssetReady) && content.StorageKey == "" {
		return GeneratedAssetContent{}, ErrGeneratedAssetNotFound
	}
	if content.Status == string(GeneratedAssetReady) && content.AssetType == string(SeekAssetVTT) {
		var parameters seekAssetIdentityParameters
		if err := json.Unmarshal([]byte(parametersJSON), &parameters); err != nil || parameters.SpriteAssetID == "" {
			return GeneratedAssetContent{}, ErrGeneratedAssetNotFound
		}
		var status string
		if err := database.sql.QueryRowContext(ctx, database.bind(`SELECT status FROM generated_assets
			WHERE library_id=? AND id=? AND blob_id=?`), libraryID, parameters.SpriteAssetID,
			blobID).Scan(&status); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return GeneratedAssetContent{}, fmt.Errorf("resolve generated asset sprite: %w", err)
		}
		if status != string(GeneratedAssetReady) {
			return GeneratedAssetContent{}, ErrGeneratedAssetNotFound
		}
	}
	return content, nil
}

func (database *Database) ExportImageGalleryCatalog(ctx context.Context, libraryID string) (ImageGallerySnapshot, error) {
	var imageCount, galleryCount int
	if err := database.sql.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM catalog_images WHERE library_id=?`), libraryID).Scan(&imageCount); err != nil {
		return ImageGallerySnapshot{}, fmt.Errorf("count export images: %w", err)
	}
	if err := database.sql.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM catalog_galleries WHERE library_id=?`), libraryID).Scan(&galleryCount); err != nil {
		return ImageGallerySnapshot{}, fmt.Errorf("count export galleries: %w", err)
	}
	if imageCount > 10000 || galleryCount > 2000 {
		return ImageGallerySnapshot{}, ErrCatalogImportInvalid
	}
	snapshot := ImageGallerySnapshot{Version: 1, Images: make([]PortableImage, 0, imageCount), Galleries: make([]PortableGallery, 0, galleryCount)}
	imageIDs, err := database.listCatalogObjectIDs(ctx, `SELECT id FROM catalog_images WHERE library_id=? ORDER BY created_at,id`, libraryID)
	if err != nil {
		return ImageGallerySnapshot{}, err
	}
	imageIdentity := make(map[string][2]string, len(imageIDs))
	// Hydrate in bounded groups through the shared library-scoped loader: the
	// per-image fields, relationship and evidence order match a single-image
	// read, and an image removed since listing still fails the export.
	for start := 0; start < len(imageIDs); start += imageHydrationBatchSize {
		group := imageIDs[start:min(start+imageHydrationBatchSize, len(imageIDs))]
		images, err := database.loadCatalogImages(ctx, libraryID, group)
		if err != nil {
			return ImageGallerySnapshot{}, err
		}
		if len(images) != len(group) {
			return ImageGallerySnapshot{}, ErrImageNotFound
		}
		for _, image := range images {
			evidence := append([]RelationshipEvidence(nil), image.Evidence...)
			for _, entity := range image.Relationships {
				evidence = append(evidence, RelationshipEvidence{Namespace: "velvet-entity-id", ExternalID: entity.ID,
					ResolvedEntityID: entity.ID, EvidenceJSON: json.RawMessage(`{"origin":"velvet-export"}`)})
			}
			snapshot.Images = append(snapshot.Images, PortableImage{IdentityNamespace: image.IdentityNamespace,
				IdentityKey: image.IdentityKey, BlobSHA256: image.BlobSHA256, Title: image.Title, Description: image.Description,
				CapturedAt: image.CapturedAt, RelationshipEvidence: evidence})
			imageIdentity[image.ID] = [2]string{image.IdentityNamespace, image.IdentityKey}
		}
	}
	galleryIDs, err := database.listCatalogObjectIDs(ctx, `SELECT id FROM catalog_galleries WHERE library_id=? ORDER BY created_at,id`, libraryID)
	if err != nil {
		return ImageGallerySnapshot{}, err
	}
	for _, galleryID := range galleryIDs {
		gallery, err := database.GetCatalogGallery(ctx, libraryID, galleryID)
		if err != nil {
			return ImageGallerySnapshot{}, err
		}
		portable := PortableGallery{IdentityNamespace: gallery.IdentityNamespace, IdentityKey: gallery.IdentityKey,
			Name: gallery.Name, Description: gallery.Description, OriginDigest: gallery.OriginDigest, Kind: gallery.Kind,
			Chapters: append([]GalleryChapter(nil), gallery.Chapters...), RelationshipEvidence: append([]RelationshipEvidence(nil), gallery.Evidence...)}
		portable.ImportPolicy = &GalleryImportPolicy{}
		if err := database.sql.QueryRowContext(ctx, database.bind(`SELECT provider_content_role,manual_order,manual_cover
			FROM catalog_galleries WHERE library_id=? AND id=?`), libraryID, galleryID).Scan(
			&portable.ImportPolicy.ProviderContentRole, &portable.ImportPolicy.ManualOrder, &portable.ImportPolicy.ManualCover); err != nil {
			return ImageGallerySnapshot{}, fmt.Errorf("export gallery import policy: %w", err)
		}
		if cover, found := imageIdentity[gallery.CoverImageID]; found {
			portable.CoverImageNamespace, portable.CoverImageKey = cover[0], cover[1]
		}
		for _, item := range gallery.Items {
			identity := imageIdentity[item.Image.ID]
			portable.Items = append(portable.Items, PortableGalleryItem{ImageNamespace: identity[0], ImageKey: identity[1],
				Position: item.Position, ChapterIndex: item.ChapterIndex})
		}
		for _, entity := range gallery.Relationships {
			portable.RelationshipEvidence = append(portable.RelationshipEvidence, RelationshipEvidence{
				Namespace: "velvet-entity-id", ExternalID: entity.ID, ResolvedEntityID: entity.ID,
				EvidenceJSON: json.RawMessage(`{"origin":"velvet-export"}`),
			})
		}
		snapshot.Galleries = append(snapshot.Galleries, portable)
	}
	return snapshot, nil
}

func (database *Database) listCatalogObjectIDs(ctx context.Context, query, libraryID string) ([]string, error) {
	rows, err := database.sql.QueryContext(ctx, database.bind(query), libraryID)
	if err != nil {
		return nil, fmt.Errorf("list portable catalog identities: %w", err)
	}
	defer rows.Close()
	ids := make([]string, 0)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan portable catalog identity: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (database *Database) ImportImageGalleryCatalog(ctx context.Context, libraryID string, snapshot ImageGallerySnapshot) error {
	if snapshot.Version != 1 || len(snapshot.Images) > 10000 || len(snapshot.Galleries) > 2000 {
		return ErrCatalogImportInvalid
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin image gallery import: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var libraryExists int
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT 1 FROM libraries WHERE id=?`), libraryID).Scan(&libraryExists); errors.Is(err, sql.ErrNoRows) {
		return ErrLibraryNotFound
	} else if err != nil {
		return fmt.Errorf("validate import library: %w", err)
	}
	now := time.Now().UTC()
	imageIDs := make(map[string]string, len(snapshot.Images))
	for _, portable := range snapshot.Images {
		key := portable.IdentityNamespace + "\x00" + portable.IdentityKey
		normalizedSHA := strings.ToLower(strings.TrimSpace(portable.BlobSHA256))
		decodedSHA, decodeErr := hex.DecodeString(normalizedSHA)
		if _, duplicate := imageIDs[key]; duplicate || decodeErr != nil || len(decodedSHA) != sha256.Size ||
			len(strings.TrimSpace(portable.IdentityNamespace)) < 1 || len(portable.IdentityNamespace) > 80 ||
			len(strings.TrimSpace(portable.IdentityKey)) < 1 || len(portable.IdentityKey) > 191 ||
			len(strings.TrimSpace(portable.Title)) < 1 || len(portable.Title) > 160 || len(portable.Description) > 10000 {
			return ErrCatalogImportInvalid
		}
		var imageID string
		err := tx.QueryRowContext(ctx, database.bind(`SELECT id FROM catalog_images WHERE library_id=? AND identity_namespace=? AND identity_key=?`),
			libraryID, portable.IdentityNamespace, portable.IdentityKey).Scan(&imageID)
		existingImage := err == nil
		if errors.Is(err, sql.ErrNoRows) {
			imageID, err = newUUIDv7()
			if err != nil {
				return fmt.Errorf("create imported image identity: %w", err)
			}
		} else if err != nil {
			return fmt.Errorf("find imported image identity: %w", err)
		}
		var blobID sql.NullString
		err = tx.QueryRowContext(ctx, database.bind(`SELECT mb.id FROM media_blobs mb WHERE mb.sha256=? AND (
			EXISTS (SELECT 1 FROM file_locations fl JOIN library_sources ls ON ls.id=fl.source_id
				WHERE fl.blob_id=mb.id AND fl.library_id=? AND fl.available=? AND ls.enabled=?) OR
			EXISTS (SELECT 1 FROM archive_image_locations ail
				JOIN file_locations fl ON fl.id=ail.archive_location_id
				JOIN library_sources ls ON ls.id=ail.source_id WHERE ail.member_blob_id=mb.id
				AND ail.library_id=? AND ail.available=? AND fl.available=? AND ls.enabled=?))
			ORDER BY mb.id LIMIT 1`), normalizedSHA, libraryID, true, true,
			libraryID, true, true, true).Scan(&blobID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("resolve imported image blob: %w", err)
		}
		var width, height int64
		if blobID.Valid {
			err = tx.QueryRowContext(ctx, database.bind(`SELECT COALESCE(width,0),COALESCE(height,0) FROM media_inspections WHERE blob_id=?`), blobID.String).Scan(&width, &height)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("resolve imported image inspection: %w", err)
			}
		}
		if existingImage {
			_, err = tx.ExecContext(ctx, database.bind(`UPDATE catalog_images SET blob_id=?,blob_sha256=?,title=?,description=?,captured_at=?,
				width=?,height=?,updated_at=? WHERE id=?`), nullableString(blobID.String), normalizedSHA,
				strings.TrimSpace(portable.Title), strings.TrimSpace(portable.Description), nullableTime(portable.CapturedAt),
				width, height, formatTime(now), imageID)
		} else {
			_, err = tx.ExecContext(ctx, database.bind(`INSERT INTO catalog_images
				(id,library_id,blob_id,blob_sha256,identity_namespace,identity_key,title,description,captured_at,width,height,created_at,updated_at)
				VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`), imageID, libraryID, nullableString(blobID.String),
				normalizedSHA, portable.IdentityNamespace, portable.IdentityKey,
				strings.TrimSpace(portable.Title), strings.TrimSpace(portable.Description), nullableTime(portable.CapturedAt),
				width, height, formatTime(now), formatTime(now))
		}
		if err != nil {
			return fmt.Errorf("upsert imported image: %w", err)
		}
		if existingImage {
			if _, err := tx.ExecContext(ctx, database.bind(automaticArtworkOnly(`DELETE FROM catalog_artwork_bindings
				WHERE library_id=? AND target_kind=? AND target_id=?`)), libraryID, ArtworkTargetImage, imageID,
				manualArtworkRecipeVersion); err != nil {
				return fmt.Errorf("reset imported image artwork: %w", err)
			}
		}
		if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM catalog_relationship_evidence WHERE target_kind='image' AND target_id=?`), imageID); err != nil {
			return fmt.Errorf("clear imported image evidence: %w", err)
		}
		relationshipIDs, evidence, err := database.resolvePortableEvidenceTx(ctx, tx, libraryID, portable.RelationshipEvidence)
		if err != nil {
			return err
		}
		if err := database.replaceTargetRelationshipsTx(ctx, tx, libraryID, "image", imageID, relationshipIDs); err != nil {
			return err
		}
		if err := database.insertRelationshipEvidenceTx(ctx, tx, libraryID, "image", imageID, evidence, now); err != nil {
			return err
		}
		imageIDs[key] = imageID
	}
	galleryIdentities := make(map[string]struct{}, len(snapshot.Galleries))
	for _, portable := range snapshot.Galleries {
		if portable.ImportPolicy != nil && portable.ImportPolicy.ProviderContentRole != "" &&
			portable.ImportPolicy.ProviderContentRole != GalleryContentArtwork && portable.ImportPolicy.ProviderContentRole != GalleryContentPhotoSet {
			return ErrCatalogImportInvalid
		}
		galleryKey := portable.IdentityNamespace + "\x00" + portable.IdentityKey
		if _, duplicate := galleryIdentities[galleryKey]; duplicate {
			return ErrCatalogImportInvalid
		}
		galleryIdentities[galleryKey] = struct{}{}
		params := CreateCatalogGalleryParams{LibraryID: libraryID, IdentityNamespace: portable.IdentityNamespace,
			IdentityKey: portable.IdentityKey, Name: portable.Name, Description: portable.Description,
			Kind: portable.Kind, OriginDigest: portable.OriginDigest, Chapters: append([]GalleryChapter(nil), portable.Chapters...)}
		for _, item := range portable.Items {
			imageID, found := imageIDs[item.ImageNamespace+"\x00"+item.ImageKey]
			if !found {
				return ErrCatalogImportInvalid
			}
			params.Items = append(params.Items, GalleryItemInput{ImageID: imageID, Position: item.Position, ChapterIndex: item.ChapterIndex})
		}
		if portable.CoverImageKey != "" {
			var found bool
			params.CoverImageID, found = imageIDs[portable.CoverImageNamespace+"\x00"+portable.CoverImageKey]
			if !found {
				return ErrCatalogImportInvalid
			}
		}
		if err := validateGallery(params); err != nil {
			return ErrCatalogImportInvalid
		}
		var galleryID string
		err := tx.QueryRowContext(ctx, database.bind(`SELECT id FROM catalog_galleries WHERE library_id=? AND identity_namespace=? AND identity_key=?`),
			libraryID, portable.IdentityNamespace, portable.IdentityKey).Scan(&galleryID)
		existingGallery := err == nil
		if errors.Is(err, sql.ErrNoRows) {
			galleryID, err = newUUIDv7()
			if err != nil {
				return fmt.Errorf("create imported gallery identity: %w", err)
			}
		} else if err != nil {
			return fmt.Errorf("find imported gallery identity: %w", err)
		}
		if existingGallery {
			_, err = tx.ExecContext(ctx, database.bind(`UPDATE catalog_galleries SET name=?,description=?,gallery_kind=?,origin_digest=?,
				cover_image_id=?,updated_at=? WHERE id=?`), strings.TrimSpace(portable.Name), strings.TrimSpace(portable.Description),
				portable.Kind, strings.ToLower(portable.OriginDigest), nullableString(params.CoverImageID), formatTime(now), galleryID)
		} else {
			_, err = tx.ExecContext(ctx, database.bind(`INSERT INTO catalog_galleries
				(id,library_id,identity_namespace,identity_key,name,description,gallery_kind,origin_digest,cover_image_id,created_at,updated_at)
				VALUES (?,?,?,?,?,?,?,?,?,?,?)`), galleryID, libraryID, portable.IdentityNamespace, portable.IdentityKey,
				strings.TrimSpace(portable.Name), strings.TrimSpace(portable.Description), portable.Kind,
				strings.ToLower(portable.OriginDigest), nullableString(params.CoverImageID), formatTime(now), formatTime(now))
		}
		if err != nil {
			return fmt.Errorf("upsert imported gallery: %w", err)
		}
		if portable.ImportPolicy != nil {
			policy := portable.ImportPolicy
			if _, err := tx.ExecContext(ctx, database.bind(`UPDATE catalog_galleries SET
				provider_content_role=?,manual_order=?,manual_cover=? WHERE id=?`),
				policy.ProviderContentRole, policy.ManualOrder, policy.ManualCover, galleryID); err != nil {
				return fmt.Errorf("restore gallery import policy: %w", err)
			}
		} else {
			// Legacy snapshots contain an intentional sequence but no authority
			// flags. Preserve it conservatively, just like the schema upgrade.
			if _, err := tx.ExecContext(ctx, database.bind(`UPDATE catalog_galleries SET
				manual_order=TRUE,manual_cover=TRUE WHERE id=?`), galleryID); err != nil {
				return fmt.Errorf("preserve legacy gallery order: %w", err)
			}
		}
		if existingGallery {
			if _, err := tx.ExecContext(ctx, database.bind(automaticArtworkOnly(`DELETE FROM catalog_artwork_bindings
				WHERE library_id=? AND target_kind=? AND target_id=?`)), libraryID, ArtworkTargetGallery, galleryID,
				manualArtworkRecipeVersion); err != nil {
				return fmt.Errorf("reset imported gallery artwork: %w", err)
			}
		}
		if err := database.replaceGalleryContentsTx(ctx, tx, libraryID, galleryID, params.CoverImageID, params.Chapters, params.Items); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM catalog_relationship_evidence WHERE target_kind='gallery' AND target_id=?`), galleryID); err != nil {
			return fmt.Errorf("clear imported gallery evidence: %w", err)
		}
		relationshipIDs, evidence, err := database.resolvePortableEvidenceTx(ctx, tx, libraryID, portable.RelationshipEvidence)
		if err != nil {
			return err
		}
		if err := database.replaceTargetRelationshipsTx(ctx, tx, libraryID, "gallery", galleryID, relationshipIDs); err != nil {
			return err
		}
		if err := database.insertRelationshipEvidenceTx(ctx, tx, libraryID, "gallery", galleryID, evidence, now); err != nil {
			return err
		}
	}
	if err := database.enqueueCatalogChangedTx(ctx, tx, "catalog.image_gallery_import", json.RawMessage(`{"operation":"import"}`)); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit image gallery import: %w", err)
	}
	return nil
}

func (database *Database) resolvePortableEvidenceTx(ctx context.Context, tx *sql.Tx, libraryID string,
	evidence []RelationshipEvidence) ([]string, []RelationshipEvidence, error) {
	if len(evidence) > 200 {
		return nil, nil, ErrCatalogImportInvalid
	}
	relationships := make([]string, 0, len(evidence))
	for index := range evidence {
		item := &evidence[index]
		candidate := item.ResolvedEntityID
		if item.Namespace == "velvet-entity-id" {
			candidate = item.ExternalID
		}
		if candidate != "" {
			var found string
			err := tx.QueryRowContext(ctx, database.bind(`SELECT id FROM catalog_entities WHERE library_id=? AND id=?`), libraryID, candidate).Scan(&found)
			if err == nil {
				item.ResolvedEntityID = found
				relationships = append(relationships, found)
			} else if errors.Is(err, sql.ErrNoRows) {
				item.ResolvedEntityID = ""
			} else {
				return nil, nil, fmt.Errorf("resolve imported relationship evidence: %w", err)
			}
		}
	}
	return relationships, evidence, nil
}
