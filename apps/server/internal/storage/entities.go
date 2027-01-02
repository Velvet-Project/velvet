package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/Velvet-Project/velvet-server/internal/contentcategory"
	"github.com/Velvet-Project/velvet-server/internal/langtag"
	"github.com/Velvet-Project/velvet-server/internal/namekey"
)

type CatalogEntityKind string

const (
	CatalogEntityPerformer CatalogEntityKind = "performer"
	CatalogEntityStudio    CatalogEntityKind = "studio"
	CatalogEntityTag       CatalogEntityKind = "tag"
	CatalogEntityGroup     CatalogEntityKind = "group"
	catalogGraphLimit                        = 200
	markerTagLimit                           = 200
)

var (
	ErrCatalogEntityNotFound      = errors.New("catalog entity not found")
	ErrCatalogEntityInvalid       = errors.New("invalid catalog entity")
	ErrCatalogEntityInUse         = errors.New("catalog entity is in use")
	ErrCatalogRelationshipInvalid = errors.New("invalid catalog relationship")
	ErrCatalogHierarchyCycle      = errors.New("catalog hierarchy cycle")
	ErrSceneMarkerInvalid         = errors.New("invalid scene marker")
	ErrSceneMarkerNotFound        = errors.New("scene marker not found")
)

type CatalogEntity struct {
	ID             string `json:"id"`
	LibraryID      string `json:"libraryId"`
	Name           string `json:"name"`
	Description    string `json:"description"`
	SceneCount     int64  `json:"sceneCount"`
	ArtworkState   string `json:"artworkState"`
	ArtworkAssetID string `json:"artworkAssetId"`
	// ArtworkTone is the bound logo's tone when it is a transparent PNG:
	// light, dark or mixed; else empty.
	ArtworkTone string `json:"artworkTone,omitempty"`
	// MarkState, MarkAssetID and MarkTone are a studio's bound square mark,
	// with the same tone rule as its logo; MarkState is
	// "missing" when it has none. Empty for every other kind.
	MarkState     string `json:"markState,omitempty"`
	MarkAssetID   string `json:"markAssetId,omitempty"`
	MarkTone      string `json:"markTone,omitempty"`
	SourceImageID string `json:"sourceImageId,omitempty"`
	// MatchedAlias is, for a directory search that matched an alias and not the name, the alias
	// that matched.
	MatchedAlias string            `json:"matchedAlias,omitempty"`
	Kind         CatalogEntityKind `json:"kind"`
	ParentID     *string           `json:"parentId"`
	CreatedAt    time.Time         `json:"createdAt"`
	UpdatedAt    time.Time         `json:"updatedAt"`
}

type CatalogEntityAlias struct {
	Namespace  string    `json:"namespace"`
	ExternalID string    `json:"externalId"`
	EntityID   string    `json:"entityId"`
	CreatedAt  time.Time `json:"createdAt"`
	// RetiredInto is, for an ID the provider merged into another, that current ID. The
	// alias stays for matching old references; it is not a second identity.
	RetiredInto string `json:"retiredInto,omitempty"`
}

type MetadataClaim struct {
	ID              string          `json:"id"`
	EntityID        string          `json:"entityId"`
	Field           string          `json:"field"`
	Provider        string          `json:"provider"`
	ProviderVersion string          `json:"providerVersion"`
	ValueJSON       json.RawMessage `json:"value"`
	EvidenceJSON    json.RawMessage `json:"evidence"`
	Confidence      float64         `json:"confidence"`
	Authority       int64           `json:"authority"`
	ObservedAt      time.Time       `json:"observedAt"`
	CreatedAt       time.Time       `json:"createdAt"`
	// Status and ExpiredAt are set on listed claims only: whether Claim
	// Resolution may use the claim and, when it is expired, when it expired.
	Status    MetadataClaimStatus `json:"status,omitempty"`
	ExpiredAt *time.Time          `json:"expiredAt,omitempty"`
}

type CatalogEntityGraph struct {
	Entity      CatalogEntity
	Parent      *CatalogEntity
	Children    []CatalogEntity
	Scenes      []Scene
	Markers     []SceneMarker
	ChildCount  int64
	SceneCount  int64
	MarkerCount int64
	AliasCount  int64
	ClaimCount  int64
	Aliases     []CatalogEntityAlias
	Claims      []MetadataClaim
}

func (database *Database) ResolveCatalogEntityAlias(ctx context.Context, libraryID, namespace, externalID string) (string, error) {
	libraryID, namespace, externalID = strings.TrimSpace(libraryID), strings.TrimSpace(namespace), strings.TrimSpace(externalID)
	if libraryID == "" || namespace == "" || externalID == "" {
		return "", ErrCatalogRelationshipInvalid
	}
	var entityID string
	if err := database.sql.QueryRowContext(ctx, database.bind(`SELECT entity_id FROM catalog_entity_aliases
		WHERE library_id = ? AND namespace = ? AND external_id = ?`), libraryID, namespace, externalID).Scan(&entityID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrCatalogEntityNotFound
		}
		return "", fmt.Errorf("resolve catalog entity alias: %w", err)
	}
	return entityID, nil
}

type ListCatalogEntitiesPageParams struct {
	LibraryID      string
	Kind           CatalogEntityKind
	Query          string
	AfterCreatedAt time.Time
	AfterID        string
	Limit          int

	// Organized, when set, keeps entities with (true) or without (false) a
	// claim from one of the library's metadata providers.
	Organized *bool
}

// EntityDirectoryFilters restricts the full directory by resolved performer
// metadata. Values within one field are alternatives; fields combine.
type EntityDirectoryFilters struct {
	Gender, Country, Ethnicity, EyeColor, HairColor []string
	ActiveOnly                                      bool
	Organized                                       *bool
	Sort, Direction                                 string
	// Video keeps entities with a scene matching the Scenes presentation filter.
	Video string
	// Category keeps the performers with a scene the content category lists
	// (rule v2), together with Video when both are set: one scene
	// must pass both. It applies to performers only.
	Category contentcategory.Category
	// studioMemberships is whether studio memberships were complete when the read began
	// (directoryFilters): a studio read under a video choice alone then reads them.
	studioMemberships bool
	// Limit, when above zero, keeps the first Limit entities of the sorted,
	// filtered directory (at most MaxEntityDirectoryLimit). Zero reads all.
	Limit int
	// Query keeps entities whose name contains it, ignoring case (at most
	// MaxEntityDirectoryQueryLength characters).
	Query string
	// After continues the sorted, filtered directory after a previous page's
	// last row; it requires a Limit.
	After *EntityDirectoryCursor
	// Seed orders the random sort reproducibly so its pages can continue: 16 to
	// 64 lowercase hex digits. Without one, random is unseeded and cannot page.
	Seed string
	// Parent keeps studios without a parent ("top") or with one ("subsidiary");
	// empty keeps both.
	Parent string
	// ExcludeIDs are entities to leave out: what a viewer blocked (FollowedCatalogEntityIDs).
	ExcludeIDs []string
}

// DirectoryLetterStart is where a letter begins in a directory read by name:
// After is the cursor of the entity just before its first entity, nil when the
// letter starts the directory.
type DirectoryLetterStart struct {
	Letter string
	After  *EntityDirectoryCursor
}

// MaxEntityDirectoryLimit bounds EntityDirectoryFilters.Limit.
const MaxEntityDirectoryLimit = 500

// MaxEntityDirectoryQueryLength bounds EntityDirectoryFilters.Query.
const MaxEntityDirectoryQueryLength = 200

// EntityDirectoryCursor is a directory row's place in its sort: the sort's
// primary value as text (the name key, creation time, scene count, resolved
// birth date or seeded hash), then the name key and ID that break ties. The
// database compares it, with the same collation as the ORDER BY, so a walk has
// no duplicates or gaps for every sort even while rows are added.
type EntityDirectoryCursor struct {
	SortValue, NameKey, ID string
	// Rank is a search's match rank: 0 for a name match, 1 for an alias match.
	Rank int
}

// CatalogEntityDirectoryPage is one directory read: Items in the requested
// order, Total, the number of entities the filters keep before any limit or
// cursor, and Next, the cursor after the last item when more follow.
type CatalogEntityDirectoryPage struct {
	Items []CatalogEntity
	Total int64
	Next  *EntityDirectoryCursor
	// ContentCategoriesPending is set on a performer page under a category or VR choice while the
	// library still has content category work queued.
	ContentCategoriesPending bool
}

type CatalogEntityPage struct {
	Items   []CatalogEntity
	HasMore bool
	Total   int64
}

type ListSceneMarkersPageParams struct {
	SceneID      string
	AfterStartMS int64
	AfterID      string
	HasCursor    bool
	Limit        int
}

type SceneMarkerPage struct {
	Items   []SceneMarker
	HasMore bool
	Total   int64
}

type CreateCatalogEntityAliasParams struct{ Namespace, ExternalID string }

type CreateMetadataClaimParams struct {
	Field, Provider, ProviderVersion string
	ValueJSON, EvidenceJSON          json.RawMessage
	Confidence                       float64
	Authority                        int64
	ObservedAt                       time.Time
}

type CreateCatalogEntityParams struct {
	LibraryID, Name, Description, ParentID string
	Kind                                   CatalogEntityKind
	Aliases                                []CreateCatalogEntityAliasParams
	Claims                                 []CreateMetadataClaimParams
}

type UpdateCatalogEntityParams struct {
	Name, Description *string
	ParentID          *string
}

type CatalogEntityUpdate struct {
	ID     string
	Params UpdateCatalogEntityParams
}

type SceneMarker struct {
	ID      string `json:"id"`
	SceneID string `json:"sceneId"`
	Title   string `json:"title"`
	// TitleLanguage is the title's BCP 47 language, or empty when
	// undetermined.
	TitleLanguage  string                     `json:"titleLanguage,omitempty"`
	StartMS        int64                      `json:"startMs"`
	EndMS          *int64                     `json:"endMs"`
	Tags           []CatalogEntity            `json:"tags"`
	EditionTimings []SceneMarkerEditionTiming `json:"editionTimings"`
	Artwork        *ImageAssetState           `json:"artwork,omitempty"`
	CreatedAt      time.Time                  `json:"createdAt"`
	UpdatedAt      time.Time                  `json:"updatedAt"`
}

type SceneMarkerEditionTiming struct {
	EditionID string `json:"editionId"`
	StartMS   int64  `json:"startMs"`
	EndMS     *int64 `json:"endMs"`
}

type CreateSceneMarkerParams struct {
	SceneID, Title string
	// TitleLanguage is a BCP 47 tag; empty is undetermined.
	TitleLanguage  string
	StartMS        int64
	EndMS          *int64
	TagIDs         []string
	EditionTimings []SceneMarkerEditionTiming
}

type UpdateSceneMarkerParams struct {
	Title *string
	// TitleLanguage sets the title's language ("" undetermined). A new title
	// without one leaves the language undetermined.
	TitleLanguage  *string
	StartMS        *int64
	EndMS          **int64
	TagIDs         *[]string
	EditionTimings *[]SceneMarkerEditionTiming
}

type SceneMarkerUpdate struct {
	ID     string
	Params UpdateSceneMarkerParams
}

func (database *Database) CreateCatalogEntity(ctx context.Context, params CreateCatalogEntityParams) (CatalogEntity, error) {
	entities, err := database.BulkCreateCatalogEntities(ctx, []CreateCatalogEntityParams{params})
	if err != nil {
		return CatalogEntity{}, err
	}
	return entities[0], nil
}

func (database *Database) BulkCreateCatalogEntities(ctx context.Context, params []CreateCatalogEntityParams) ([]CatalogEntity, error) {
	if len(params) == 0 || len(params) > 500 {
		return nil, fmt.Errorf("%w: bulk size must be 1 to 500", ErrCatalogEntityInvalid)
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin catalog entity creation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	created := make([]CatalogEntity, 0, len(params))
	for _, value := range params {
		if err := database.refuseConfiguredProviderClaimsTx(ctx, tx, value); err != nil {
			return nil, err
		}
		value.Claims = coreObservedManualClaims(value.Claims)
		entity, createErr := database.createCatalogEntityTx(ctx, tx, value)
		if createErr != nil {
			return nil, createErr
		}
		if entity.Kind == CatalogEntityPerformer && len(value.Aliases) > 0 {
			var attached []catalogMergeAlias
			for _, alias := range value.Aliases {
				namespace := strings.TrimSpace(alias.Namespace)
				if !IsStashDBNamespace(namespace) {
					attached = append(attached, catalogMergeAlias{Namespace: namespace, ExternalID: strings.TrimSpace(alias.ExternalID)})
				}
			}
			if len(attached) > 0 {
				if err := database.insertMetadataProviderEvent(ctx, tx, MetadataProviderEvent{
					LibraryID: entity.LibraryID, EntityID: entity.ID, Action: performerAliasesAttachedEvent, Actor: "operator",
					DetailJSON: mustMetadataJSON(attached), OccurredAt: entity.CreatedAt,
				}); err != nil {
					return nil, err
				}
			}
		}
		created = append(created, entity)
	}
	if err := database.enqueueCatalogChangedTx(ctx, tx, "catalog.entities", json.RawMessage(`{"operation":"create"}`)); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit catalog entity creation: %w", err)
	}
	return created, nil
}

// refuseConfiguredProviderClaimsTx keeps claims sent with entity creation
// manual. Claims join providers by key, so a claim naming a provider configured
// in the library would resolve as that provider's; manual values belong in
// overrides.
func (database *Database) refuseConfiguredProviderClaimsTx(ctx context.Context, tx *sql.Tx, params CreateCatalogEntityParams) error {
	for _, claim := range params.Claims {
		var configured int
		if err := tx.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM metadata_providers
			WHERE library_id = ? AND provider_key = ?`), params.LibraryID, strings.TrimSpace(claim.Provider)).
			Scan(&configured); err != nil {
			return fmt.Errorf("check manual claim provider: %w", err)
		}
		if configured > 0 {
			return fmt.Errorf("%w: claim provider %q is configured in the library", ErrCatalogEntityInvalid,
				strings.TrimSpace(claim.Provider))
		}
	}
	return nil
}

// coreObservedManualClaims drops any caller-chosen observation time so the
// insert stamps the creation time, as Core does for every other claim.
func coreObservedManualClaims(claims []CreateMetadataClaimParams) []CreateMetadataClaimParams {
	stamped := make([]CreateMetadataClaimParams, len(claims))
	for index, claim := range claims {
		claim.ObservedAt = time.Time{}
		stamped[index] = claim
	}
	return stamped
}

func (database *Database) createCatalogEntityTx(ctx context.Context, tx *sql.Tx, params CreateCatalogEntityParams) (CatalogEntity, error) {
	if err := validateCatalogEntityParams(params); err != nil {
		return CatalogEntity{}, err
	}
	var libraryID string
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT id FROM libraries WHERE id = ?`), params.LibraryID).Scan(&libraryID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return CatalogEntity{}, ErrLibraryNotFound
		}
		return CatalogEntity{}, fmt.Errorf("find catalog entity library: %w", err)
	}
	if params.ParentID != "" {
		parent, err := database.getCatalogEntityTx(ctx, tx, params.ParentID)
		if err != nil {
			if errors.Is(err, ErrCatalogEntityNotFound) {
				return CatalogEntity{}, ErrCatalogRelationshipInvalid
			}
			return CatalogEntity{}, err
		}
		if parent.LibraryID != params.LibraryID || parent.Kind != params.Kind || !supportsHierarchy(params.Kind) {
			return CatalogEntity{}, ErrCatalogRelationshipInvalid
		}
	}
	id, err := newUUIDv7()
	if err != nil {
		return CatalogEntity{}, fmt.Errorf("create catalog entity identifier: %w", err)
	}
	now := time.Now().UTC()
	var parent any
	if params.ParentID != "" {
		parent = params.ParentID
	}
	if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO catalog_entities
		(id, library_id, kind, name, name_key, match_key, content_category_tags, description, parent_id, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`), id, params.LibraryID, params.Kind, strings.TrimSpace(params.Name),
		strings.ToLower(strings.TrimSpace(params.Name)), namekey.Key(params.Name),
		contentCategoryTags(params.Kind, params.Name), strings.TrimSpace(params.Description), parent,
		formatTime(now), formatTime(now)); err != nil {
		return CatalogEntity{}, fmt.Errorf("create catalog entity: %w", err)
	}
	for _, alias := range params.Aliases {
		if err := database.insertCatalogEntityAlias(ctx, tx, id, alias, now); err != nil {
			return CatalogEntity{}, err
		}
	}
	for _, claim := range params.Claims {
		if err := database.insertMetadataClaim(ctx, tx, id, claim, now); err != nil {
			return CatalogEntity{}, err
		}
	}
	if params.Kind == CatalogEntityPerformer {
		if err := database.enrollNewTMDBPerformerTx(ctx, tx, params.LibraryID, id, now); err != nil {
			return CatalogEntity{}, err
		}
	}
	return CatalogEntity{ID: id, LibraryID: params.LibraryID, Kind: params.Kind, Name: strings.TrimSpace(params.Name),
		Description: strings.TrimSpace(params.Description), ParentID: stringPointerOrNil(params.ParentID), CreatedAt: now, UpdatedAt: now}, nil
}

func (database *Database) GetCatalogEntityGraph(ctx context.Context, id string) (CatalogEntityGraph, error) {
	return database.getCatalogEntityGraphWith(ctx, database.sql, id, true)
}

// GetCatalogEntityGraphWithoutScenes leaves the scenes out but still counts
// them. Finding the oldest of a popular entity's scenes reads every one.
func (database *Database) GetCatalogEntityGraphWithoutScenes(ctx context.Context, id string) (CatalogEntityGraph, error) {
	return database.getCatalogEntityGraphWith(ctx, database.sql, id, false)
}

func (database *Database) getCatalogEntityGraphWith(ctx context.Context, runner catalogQueryRunner, id string, withScenes bool) (CatalogEntityGraph, error) {
	entity, err := database.getCatalogEntityWith(ctx, runner, id)
	if err != nil {
		return CatalogEntityGraph{}, err
	}
	graph := CatalogEntityGraph{Entity: entity, Children: []CatalogEntity{}, Scenes: []Scene{},
		Markers: []SceneMarker{}, Aliases: []CatalogEntityAlias{}, Claims: []MetadataClaim{}}
	if entity.ParentID != nil {
		parent, parentErr := database.getCatalogEntityWith(ctx, runner, *entity.ParentID)
		if parentErr != nil {
			return CatalogEntityGraph{}, parentErr
		}
		graph.Parent = &parent
	}
	if err := runner.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM catalog_entities WHERE parent_id = ?`), id).
		Scan(&graph.ChildCount); err != nil {
		return CatalogEntityGraph{}, fmt.Errorf("count catalog entity children: %w", err)
	}
	graph.Children, err = database.listCatalogEntitiesQueryWith(ctx, runner, `SELECT id, library_id, kind, name, description,
		parent_id, created_at, updated_at FROM catalog_entities WHERE parent_id = ? ORDER BY name_key, id LIMIT ?`, id, catalogGraphLimit)
	if err != nil {
		return CatalogEntityGraph{}, err
	}
	if err := database.hydrateCatalogEntitySceneCountsWith(ctx, runner, graph.Children); err != nil {
		return CatalogEntityGraph{}, err
	}
	if err := database.hydrateCatalogEntityArtworkWith(ctx, runner, graph.Children); err != nil {
		return CatalogEntityGraph{}, err
	}
	scenes := func(query string, args ...any) ([]Scene, error) {
		if !withScenes {
			return []Scene{}, nil
		}
		return database.listScenesQuery(ctx, runner, query, args...)
	}
	if entity.Kind == CatalogEntityGroup {
		err = runner.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM group_scene_memberships WHERE group_id = ?`), id).
			Scan(&graph.SceneCount)
		if err != nil {
			return CatalogEntityGraph{}, fmt.Errorf("count grouped scenes: %w", err)
		}
		graph.Scenes, err = scenes(`SELECT s.id, s.library_id, s.title, s.created_at, s.updated_at
			FROM group_scene_memberships membership JOIN scenes s ON s.id = membership.scene_id
			WHERE membership.group_id = ? ORDER BY membership.position LIMIT ?`, id, catalogGraphLimit)
	} else if entity.Kind == CatalogEntityTag {
		// Every link and marker belongs to an existing scene, so the scenes need not be read.
		err = runner.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM (
			SELECT relationship.scene_id FROM scene_entity_relationships relationship WHERE relationship.entity_id = ?
			UNION SELECT marker.scene_id FROM scene_markers marker JOIN marker_tags marker_tag
			ON marker_tag.marker_id = marker.id WHERE marker_tag.tag_id = ?) tagged`), id, id).Scan(&graph.SceneCount)
		if err != nil {
			return CatalogEntityGraph{}, fmt.Errorf("count tagged scenes: %w", err)
		}
		graph.Scenes, err = scenes(`SELECT s.id, s.library_id, s.title, s.created_at, s.updated_at
			FROM scenes s WHERE s.id IN (
				SELECT relationship.scene_id FROM scene_entity_relationships relationship WHERE relationship.entity_id = ?
				UNION SELECT marker.scene_id FROM scene_markers marker
				JOIN marker_tags marker_tag ON marker_tag.marker_id = marker.id WHERE marker_tag.tag_id = ?
			) ORDER BY s.created_at, s.id LIMIT ?`, id, id, catalogGraphLimit)
		if err == nil {
			graph.Markers, graph.MarkerCount, err = database.listTagMarkers(ctx, runner, id, catalogGraphLimit)
		}
	} else {
		err = runner.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM scene_entity_relationships
			WHERE entity_id = ?`), id).Scan(&graph.SceneCount)
		if err != nil {
			return CatalogEntityGraph{}, fmt.Errorf("count related scenes: %w", err)
		}
		graph.Scenes, err = scenes(`SELECT s.id, s.library_id, s.title, s.created_at, s.updated_at
			FROM scene_entity_relationships relationship JOIN scenes s ON s.id = relationship.scene_id
			WHERE relationship.entity_id = ? ORDER BY s.created_at, s.id LIMIT ?`, id, catalogGraphLimit)
	}
	if err != nil {
		return CatalogEntityGraph{}, err
	}
	graph.Entity.SceneCount = graph.SceneCount
	entityWithArtwork := []CatalogEntity{graph.Entity}
	if err := database.hydrateCatalogEntityArtworkWith(ctx, runner, entityWithArtwork); err != nil {
		return CatalogEntityGraph{}, err
	}
	graph.Entity = entityWithArtwork[0]
	if err := runner.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM catalog_entity_aliases WHERE entity_id = ?`), id).
		Scan(&graph.AliasCount); err != nil {
		return CatalogEntityGraph{}, fmt.Errorf("count catalog entity aliases: %w", err)
	}
	graph.Aliases, err = database.listCatalogEntityAliasesWith(ctx, runner, id)
	if err != nil {
		return CatalogEntityGraph{}, err
	}
	if err := runner.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM relational_metadata_claims WHERE entity_id = ?`), id).
		Scan(&graph.ClaimCount); err != nil {
		return CatalogEntityGraph{}, fmt.Errorf("count catalog entity claims: %w", err)
	}
	graph.Claims, err = database.listMetadataClaims(ctx, runner, id)
	return graph, err
}

// CatalogEntityLibrary resolves the owning library of a current or merged identity.
// Merge events retain source ownership after the source row is removed.
func (database *Database) CatalogEntityLibrary(ctx context.Context, entityID string) (string, error) {
	return database.catalogEntityLibraryWith(ctx, database.sql, entityID)
}

func (database *Database) catalogEntityLibraryWith(ctx context.Context, runner catalogQueryRunner, entityID string) (string, error) {
	var libraryID string
	err := runner.QueryRowContext(ctx, database.bind(`SELECT library_id FROM catalog_entities WHERE id = ?
  UNION ALL SELECT library_id FROM catalog_entity_merge_events WHERE source_id = ? AND reversed_at = '' LIMIT 1`), entityID, entityID).Scan(&libraryID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrCatalogEntityNotFound
	}
	if err != nil {
		return "", fmt.Errorf("resolve catalog entity library: %w", err)
	}
	return libraryID, nil
}

// ResolveMergedCatalogEntity returns the surviving identity for a merged URL.
// Merge events are retained after the source row is removed, so this also
// follows chains of subsequent merges without reviving a deleted identity.
func (database *Database) ResolveMergedCatalogEntity(ctx context.Context, libraryID, id string) (string, error) {
	return database.resolveMergedCatalogEntityWith(ctx, database.sql, libraryID, id)
}

func (database *Database) resolveMergedCatalogEntityWith(ctx context.Context, runner catalogQueryRunner, libraryID, id string) (string, error) {
	seen := map[string]bool{}
	for !seen[id] {
		seen[id] = true
		var next string
		err := runner.QueryRowContext(ctx, database.bind(`SELECT destination_id FROM catalog_entity_merge_events
			WHERE library_id = ? AND source_id = ? AND reversed_at = '' ORDER BY occurred_at DESC, id DESC LIMIT 1`), libraryID, id).Scan(&next)
		if errors.Is(err, sql.ErrNoRows) {
			if len(seen) == 1 {
				return "", ErrCatalogEntityNotFound
			}
			entity, entityErr := database.getCatalogEntityWith(ctx, runner, id)
			if entityErr != nil || entity.LibraryID != libraryID {
				return "", ErrCatalogEntityNotFound
			}
			return id, nil
		}
		if err != nil {
			return "", fmt.Errorf("resolve merged catalog entity: %w", err)
		}
		id = next
	}
	return "", ErrCatalogEntityNotFound
}

func (database *Database) ListSceneCatalogEntities(ctx context.Context, sceneID string, kind CatalogEntityKind) ([]CatalogEntity, error) {
	if !validCatalogEntityKind(kind) {
		return nil, ErrCatalogRelationshipInvalid
	}
	var exists int
	if err := database.sql.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM scenes WHERE id = ?`), sceneID).Scan(&exists); err != nil {
		return nil, fmt.Errorf("find scene catalog relationships: %w", err)
	}
	if exists == 0 {
		return nil, ErrCatalogRelationshipInvalid
	}
	if kind == CatalogEntityGroup {
		entities, err := database.listCatalogEntitiesQuery(ctx, `SELECT entity.id, entity.library_id, entity.kind,
			entity.name, entity.description, entity.parent_id, entity.created_at, entity.updated_at
			FROM group_scene_memberships membership JOIN catalog_entities entity ON entity.id = membership.group_id
			WHERE membership.scene_id = ? ORDER BY entity.name_key, entity.id LIMIT 5000`, sceneID)
		if err != nil {
			return nil, err
		}
		return entities, database.hydrateCatalogEntityArtwork(ctx, entities)
	}
	entities, err := database.listCatalogEntitiesQuery(ctx, `SELECT entity.id, entity.library_id, entity.kind,
		entity.name, entity.description, entity.parent_id, entity.created_at, entity.updated_at
		FROM scene_entity_relationships relationship JOIN catalog_entities entity ON entity.id = relationship.entity_id
		WHERE relationship.scene_id = ? AND entity.kind = ? ORDER BY relationship.position, entity.id LIMIT 5000`, sceneID, kind)
	if err != nil {
		return nil, err
	}
	return entities, database.hydrateCatalogEntityArtwork(ctx, entities)
}

func (database *Database) ListCatalogEntities(ctx context.Context, libraryID string, kind CatalogEntityKind) ([]CatalogEntity, error) {
	if !validCatalogEntityKind(kind) {
		return nil, ErrCatalogEntityInvalid
	}
	return database.listCatalogEntitiesQuery(ctx, `SELECT id, library_id, kind, name, description, parent_id,
		created_at, updated_at FROM catalog_entities WHERE library_id = ? AND kind = ? ORDER BY name_key, id`, libraryID, kind)
}

func (database *Database) ListCatalogEntityDirectory(ctx context.Context, libraryID string, kind CatalogEntityKind) ([]CatalogEntity, error) {
	if (kind != CatalogEntityPerformer && kind != CatalogEntityStudio && kind != CatalogEntityTag) || strings.TrimSpace(libraryID) == "" {
		return nil, ErrCatalogEntityInvalid
	}
	entities, err := database.ListCatalogEntities(ctx, libraryID, kind)
	if err != nil {
		return nil, err
	}
	const directoryBatch = 400
	for start := 0; start < len(entities); start += directoryBatch {
		end := start + directoryBatch
		if end > len(entities) {
			end = len(entities)
		}
		batch := entities[start:end]
		if err := database.hydrateCatalogEntitySceneCounts(ctx, batch); err != nil {
			return nil, err
		}
		if err := database.hydrateCatalogEntityArtwork(ctx, batch); err != nil {
			return nil, err
		}
	}
	return entities, nil
}

func (database *Database) ListCatalogEntityDirectoryFiltered(ctx context.Context, libraryID string,
	kind CatalogEntityKind, filters EntityDirectoryFilters) ([]CatalogEntity, error) {
	page, err := database.ListCatalogEntityDirectoryPage(ctx, libraryID, kind, filters)
	return page.Items, err
}

// ListCatalogEntityDirectoryPage reads the filtered directory in the requested
// order. With a limit, the database stops after Limit+1 rows, only the Limit kept
// rows are hydrated, Next is the cursor after the last of them when more follow,
// and Total comes from a COUNT(*) with the same filters (and no cursor) unless the
// rows read are already all of them. The video filter is a join in the same SQL.
func (database *Database) ListCatalogEntityDirectoryPage(ctx context.Context, libraryID string,
	kind CatalogEntityKind, filters EntityDirectoryFilters) (CatalogEntityDirectoryPage, error) {
	filters = database.directoryFilters(filters)
	query, countQuery, arguments, countArguments, err := database.entityDirectorySQL(libraryID, kind, filters)
	if err != nil {
		return CatalogEntityDirectoryPage{}, err
	}
	rows, err := database.listDirectoryRows(ctx, query, arguments...)
	if err != nil {
		return CatalogEntityDirectoryPage{}, err
	}
	total := int64(len(rows))
	countNeeded := filters.After != nil || (filters.Limit > 0 && len(rows) > filters.Limit)
	if len(rows) > 0 && rows[0].total >= 0 && filters.After == nil {
		total, countNeeded = rows[0].total, false
	}
	var next *EntityDirectoryCursor
	if filters.Limit > 0 && len(rows) > filters.Limit {
		rows = rows[:filters.Limit]
		last := rows[len(rows)-1]
		next = &EntityDirectoryCursor{SortValue: last.sortValue, NameKey: last.nameKey, ID: last.entity.ID, Rank: last.rank}
	}
	if countNeeded {
		if err := database.directoryRead(ctx, func(tx *sql.Tx) error {
			return tx.QueryRowContext(ctx, database.bind(countQuery), countArguments...).Scan(&total)
		}); err != nil {
			return CatalogEntityDirectoryPage{}, fmt.Errorf("count catalog entity directory: %w", err)
		}
	}
	entities := make([]CatalogEntity, len(rows))
	aliasMatched := []int{}
	for index, row := range rows {
		entities[index] = row.entity
		if row.rank == 1 {
			aliasMatched = append(aliasMatched, index)
		}
	}
	if err := database.fillMatchedAliases(ctx, entities, aliasMatched, filters.Query); err != nil {
		return CatalogEntityDirectoryPage{}, err
	}
	if choiceCountsAfter(kind, filters) {
		membership, _ := contentMembershipOf(kind)
		if err := database.hydrateEntityChoiceCounts(ctx, membership, entities, filters.Category, filters.Video); err != nil {
			return CatalogEntityDirectoryPage{}, err
		}
	}
	if err := database.hydrateDirectoryEntities(ctx, entities, directoryCountsChoice(kind, filters)); err != nil {
		return CatalogEntityDirectoryPage{}, err
	}
	page := CatalogEntityDirectoryPage{Items: entities, Total: total, Next: next}
	if page.ContentCategoriesPending, err = database.DirectoryChoicePending(ctx, libraryID, kind, filters); err != nil {
		return CatalogEntityDirectoryPage{}, err
	}
	return page, nil
}

// DirectoryChoicePending reports whether a directory read by its content memberships
// (entityChoiceFilter) can still lack entities not yet sorted into the choice: the library has
// content category work queued, or, for studios, their memberships are still being counted.
// Any other read is never pending.
func (database *Database) DirectoryChoicePending(ctx context.Context, libraryID string, kind CatalogEntityKind,
	filters EntityDirectoryFilters) (bool, error) {
	filters.studioMemberships = database.studioMembershipsReady.Load()
	if !entityChoiceFilter(kind, filters) {
		return false, nil
	}
	pending, err := database.ContentCategoriesPending(ctx, libraryID)
	if err != nil || pending || kind != CatalogEntityStudio {
		return pending, err
	}
	return database.studioMembershipsPending(ctx, libraryID)
}

// directoryCountsChoice is whether the directory counts each entity's scenes under the choice: the
// video filter, or a category, whose counts replace the plain scene counts.
func directoryCountsChoice(kind CatalogEntityKind, filters EntityDirectoryFilters) bool {
	return filters.Video != "" || entityChoiceFilter(kind, filters)
}

// entityChoiceFilter is a directory read by its stored content memberships: a performer under a
// category or video choice, or a studio under a category, with or without a video
// choice. A studio under a video choice alone reads its memberships too once they are
// complete (studioMembershipsReady); until then it counts the scenes it joins directly, as it did
// before, which at 163k scenes takes about 130 ms a page against about 5 ms.
func entityChoiceFilter(kind CatalogEntityKind, filters EntityDirectoryFilters) bool {
	switch kind {
	case CatalogEntityPerformer:
		return filters.Category != contentcategory.All || filters.Video != ""
	case CatalogEntityStudio:
		return filters.Category != contentcategory.All || (filters.Video != "" && filters.studioMemberships)
	}
	return false
}

// choiceCountsAfter is a membership choice whose statement does not count (any sort but the scene
// count): its counts are read from the memberships after the order.
func choiceCountsAfter(kind CatalogEntityKind, filters EntityDirectoryFilters) bool {
	return entityChoiceFilter(kind, filters) && filters.Sort != "sceneCount"
}

// hydrateDirectoryEntities fills scene counts (unless the video filter already counted its
// matching scenes) and artwork, 400 rows at a time.
func (database *Database) hydrateDirectoryEntities(ctx context.Context, entities []CatalogEntity, counted bool) error {
	const batchSize = 400
	for start := 0; start < len(entities); start += batchSize {
		end := min(start+batchSize, len(entities))
		if !counted {
			if err := database.hydrateCatalogEntitySceneCounts(ctx, entities[start:end]); err != nil {
				return err
			}
		}
		if err := database.hydrateCatalogEntityArtwork(ctx, entities[start:end]); err != nil {
			return err
		}
	}
	return nil
}

// DirectoryOrder is the whole sorted, filtered directory as entity IDs: the snapshot
// cursor pages walk, so a page never repeats or skips an entity while the catalog changes.
type DirectoryOrder struct {
	IDs []string
	// SceneCounts are the video filter's (or a performer category's) matching scene counts per ID;
	// nil without either.
	SceneCounts map[string]int64
	// LetterStarts, for the name sort, is where each letter's first entity sits in IDs.
	LetterStarts []DirectoryLetterIndex
}

// DirectoryLetterIndex is where a letter starts in a DirectoryOrder.
type DirectoryLetterIndex struct {
	Letter string
	Index  int
}

// ListCatalogEntityDirectoryOrder reads the whole sorted, filtered directory's IDs (no
// hydration): what a snapshot holds. Limit and After are ignored.
func (database *Database) ListCatalogEntityDirectoryOrder(ctx context.Context, libraryID string,
	kind CatalogEntityKind, filters EntityDirectoryFilters) (DirectoryOrder, error) {
	filters.Limit, filters.After = 0, nil
	filters = database.directoryFilters(filters)
	query, arguments, err := database.directoryOrderQuery(libraryID, kind, filters)
	if err != nil {
		return DirectoryOrder{}, err
	}
	order := DirectoryOrder{IDs: []string{}}
	if directoryCountsChoice(kind, filters) {
		order.SceneCounts = map[string]int64{}
	}
	buckets := make(map[string][]string, 27)
	err = database.directoryRead(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, database.bind(query), arguments...)
		if err != nil {
			return fmt.Errorf("list catalog entity directory order: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var id, name string
			var sceneCount int64
			if err := rows.Scan(&id, &name, &sceneCount); err != nil {
				return fmt.Errorf("scan catalog entity directory order: %w", err)
			}
			// Quoted and accented names can sort far from their index letter.
			// Keep the database order within each contiguous letter group.
			if filters.Sort == "name" {
				letter := DirectoryLetter(name)
				buckets[letter] = append(buckets[letter], id)
			} else {
				order.IDs = append(order.IDs, id)
			}
			if order.SceneCounts != nil {
				order.SceneCounts[id] = sceneCount
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if len(buckets) > 0 {
			letters := "#ABCDEFGHIJKLMNOPQRSTUVWXYZ"
			if filters.Direction == "desc" {
				letters = "ZYXWVUTSRQPONMLKJIHGFEDCBA#"
			}
			for _, r := range letters {
				letter := string(r)
				if ids := buckets[letter]; len(ids) > 0 {
					order.LetterStarts = append(order.LetterStarts, DirectoryLetterIndex{Letter: letter, Index: len(order.IDs)})
					order.IDs = append(order.IDs, ids...)
				}
			}
		}
		if choiceCountsAfter(kind, filters) {
			// The counts of the order's performers or studios, from the choice's index.
			membership, _ := contentMembershipOf(kind)
			counts, err := database.entityChoiceCountsTx(ctx, tx, membership, libraryID, filters.Category, filters.Video)
			if err != nil {
				return err
			}
			for _, id := range order.IDs {
				order.SceneCounts[id] = counts[id]
			}
		}
		return nil
	})
	return order, err
}

// CatalogEntityDirectoryRows reads and hydrates the entities of one snapshot page in the given
// order. An entity deleted since the snapshot is left out; one that changed reads as it is now.
// sceneCounts, from a video-filtered snapshot, replaces the plain scene counts.
func (database *Database) CatalogEntityDirectoryRows(ctx context.Context, libraryID string, ids []string,
	sceneCounts map[string]int64) ([]CatalogEntity, error) {
	if len(ids) == 0 {
		return []CatalogEntity{}, nil
	}
	if len(ids) > MaxEntityDirectoryLimit {
		return nil, ErrCatalogEntityInvalid
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	arguments := []any{libraryID}
	for _, id := range ids {
		arguments = append(arguments, id)
	}
	found, err := database.listCatalogEntitiesQuery(ctx, `SELECT id, library_id, kind, name, description, parent_id,
		created_at, updated_at FROM catalog_entities WHERE library_id = ? AND id IN (`+placeholders+`)`, arguments...)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]CatalogEntity, len(found))
	for _, entity := range found {
		byID[entity.ID] = entity
	}
	entities := make([]CatalogEntity, 0, len(ids))
	for _, id := range ids {
		if entity, ok := byID[id]; ok {
			if sceneCounts != nil {
				entity.SceneCount = sceneCounts[id]
			}
			entities = append(entities, entity)
		}
	}
	return entities, database.hydrateDirectoryEntities(ctx, entities, sceneCounts != nil)
}

// ListCatalogEntityDirectoryLetters reads the filtered directory by name in the
// requested direction and returns, for each letter present, where it starts, so
// an A-Z index can jump with a cursor instead of holding the whole directory.
// Only names and sort keys are read; nothing is hydrated.
func (database *Database) ListCatalogEntityDirectoryLetters(ctx context.Context, libraryID string,
	kind CatalogEntityKind, filters EntityDirectoryFilters) ([]DirectoryLetterStart, error) {
	filters.Sort, filters.Limit, filters.After, filters.Seed = "name", 0, nil, ""
	filters = database.directoryFilters(filters)
	query, _, arguments, _, err := database.entityDirectorySQL(libraryID, kind, filters)
	if err != nil {
		return nil, err
	}
	rows, err := database.listDirectoryRows(ctx, query, arguments...)
	if err != nil {
		return nil, err
	}
	starts := []DirectoryLetterStart{}
	seen := map[string]bool{}
	for index, row := range rows {
		letter := DirectoryLetter(row.entity.Name)
		if seen[letter] {
			continue
		}
		seen[letter] = true
		start := DirectoryLetterStart{Letter: letter}
		if index > 0 {
			previous := rows[index-1]
			start.After = &EntityDirectoryCursor{SortValue: previous.sortValue, NameKey: previous.nameKey, ID: previous.entity.ID}
		}
		starts = append(starts, start)
	}
	return starts, nil
}

// DirectoryLetter is the index letter of a name: its first letter or digit
// with accents removed, A-Z, or "#" for a digit or anything else.
func DirectoryLetter(name string) string {
	for _, character := range strings.TrimSpace(name) {
		if !unicode.IsLetter(character) && !unicode.IsNumber(character) {
			continue
		}
		folded := []rune(norm.NFD.String(string(character)))
		if len(folded) == 0 {
			return "#"
		}
		upper := unicode.ToUpper(folded[0])
		if upper >= 'A' && upper <= 'Z' {
			return string(upper)
		}
		return "#"
	}
	return "#"
}

// directoryRow is a directory entity with its place in the sort: the sort value as
// text and the name key, which a cursor after it carries.
type directoryRow struct {
	entity             CatalogEntity
	sortValue, nameKey string
	// rank is a search's match rank (0 a name, 1 an alias).
	rank int
	// total is the filtered count before any limit when the statement computed it, else -1.
	total int64
}

func (database *Database) listDirectoryRows(ctx context.Context, query string, arguments ...any) ([]directoryRow, error) {
	var result []directoryRow
	err := database.directoryRead(ctx, func(tx *sql.Tx) (err error) {
		result, err = scanDirectoryRows(ctx, tx, database.bind(query), arguments...)
		return err
	})
	return result, err
}

func scanDirectoryRows(ctx context.Context, tx *sql.Tx, query string, arguments ...any) ([]directoryRow, error) {
	rows, err := tx.QueryContext(ctx, query, arguments...)
	if err != nil {
		return nil, fmt.Errorf("list catalog entity directory: %w", err)
	}
	defer rows.Close()
	result := []directoryRow{}
	for rows.Next() {
		var row directoryRow
		var parent sql.NullString
		var created, updated string
		if err := rows.Scan(&row.entity.ID, &row.entity.LibraryID, &row.entity.Kind, &row.entity.Name,
			&row.entity.Description, &parent, &created, &updated, &row.sortValue, &row.nameKey,
			&row.entity.SceneCount, &row.total, &row.rank); err != nil {
			return nil, fmt.Errorf("scan catalog entity directory: %w", err)
		}
		if parent.Valid {
			row.entity.ParentID = &parent.String
		}
		if row.entity.CreatedAt, err = parseTime(created); err != nil {
			return nil, fmt.Errorf("parse catalog entity created time: %w", err)
		}
		if row.entity.UpdatedAt, err = parseTime(updated); err != nil {
			return nil, fmt.Errorf("parse catalog entity updated time: %w", err)
		}
		result = append(result, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate catalog entity directory: %w", err)
	}
	return result, nil
}

// directoryFilters is filters with defaults and with whether studio memberships are complete, read
// once, so every statement of one read takes the same path.
func (database *Database) directoryFilters(filters EntityDirectoryFilters) EntityDirectoryFilters {
	filters = filters.withDefaults()
	filters.studioMemberships = database.studioMembershipsReady.Load()
	return filters
}

func (filters EntityDirectoryFilters) withDefaults() EntityDirectoryFilters {
	if filters.Sort == "" {
		filters.Sort = "name"
	}
	if filters.Direction == "" {
		filters.Direction = "asc"
	}
	return filters
}

func validDirectorySeed(seed string) bool {
	if len(seed) < 16 || len(seed) > 64 {
		return false
	}
	for _, character := range seed {
		if (character < '0' || character > '9') && (character < 'a' || character > 'f') {
			return false
		}
	}
	return true
}

// entityDirectorySQL validates filters (with defaults applied) and builds the
// directory statement and the COUNT(*) statement with the same conditions
// (and no cursor). The statement selects each row's sort value and name key
// after the entity columns, so a page can end in a cursor. Without the video
// filter a limit ends it in LIMIT Limit+1 (one more row says whether another
// page follows), so the name and created-at sorts read their index and stop,
// and a cursor is a condition on the same columns. With the video filter there
// is no LIMIT, and the cursor condition is selected as a flag instead.
// directoryPageColumns are what a directory page reads; directoryOrderColumns what a whole-order
// read keeps: the ID, the name for the letter index, and the video filter's count.
const (
	directoryPageColumns = `id, library_id, kind, name, description, parent_id, created_at, updated_at, ` +
		`CAST(directory_sort AS TEXT) AS directory_cursor_sort, name_key, directory_scene_count, directory_total, directory_rank`
	directoryOrderColumns = `id, name, directory_scene_count`
)

func (database *Database) entityDirectorySQL(libraryID string, kind CatalogEntityKind,
	filters EntityDirectoryFilters) (query, countQuery string, arguments, countArguments []any, err error) {
	return database.entityDirectorySQLSelecting(libraryID, kind, filters, directoryPageColumns)
}

func (database *Database) entityDirectorySQLSelecting(libraryID string, kind CatalogEntityKind,
	filters EntityDirectoryFilters, columns string) (query, countQuery string, arguments, countArguments []any, err error) {
	if (kind != CatalogEntityPerformer && kind != CatalogEntityStudio && kind != CatalogEntityTag) ||
		strings.TrimSpace(libraryID) == "" ||
		(filters.Sort != "name" && filters.Sort != "created_at" && filters.Sort != "sceneCount" && filters.Sort != "birth_date" && filters.Sort != "random") ||
		(filters.Direction != "asc" && filters.Direction != "desc") ||
		(filters.Video != "" && filters.Video != "vr" && filters.Video != "flat") ||
		(filters.Sort == "birth_date" && kind != CatalogEntityPerformer) ||
		filters.Limit < 0 || filters.Limit > MaxEntityDirectoryLimit ||
		len([]rune(filters.Query)) > MaxEntityDirectoryQueryLength ||
		(filters.After != nil && (filters.Limit == 0 || filters.After.ID == "")) ||
		(filters.Seed != "" && !validDirectorySeed(filters.Seed)) ||
		(filters.Sort == "random" && filters.After != nil && filters.Seed == "") ||
		(filters.Parent != "" && (kind != CatalogEntityStudio || (filters.Parent != "top" && filters.Parent != "subsidiary"))) ||
		(kind != CatalogEntityPerformer && (len(filters.Gender)+len(filters.Country)+len(filters.Ethnicity)+
			len(filters.EyeColor)+len(filters.HairColor) > 0 || filters.ActiveOnly)) ||
		(kind == CatalogEntityTag && filters.Category != contentcategory.All) {
		return "", "", nil, nil, ErrCatalogEntityInvalid
	}
	if _, ok := contentcategory.Parse(string(filters.Category)); !ok {
		return "", "", nil, nil, ErrCatalogEntityInvalid
	}
	// The video filter joins each entity's distinct matching scenes, counted in the database, so
	// the filter, its scene-count sort, the cursor and the limit all run in SQL. A performer under a
	// category or video choice, or a studio under a category, is kept by its stored
	// choices instead, a filter on its own row, so a name or created-at order walks its
	// index; only the scene-count sort joins the stored membership row, whose count it orders by.
	// The other sorts read the counts after.
	where := ` FROM catalog_entities`
	arguments = []any{}
	sceneCountColumn := `0`
	choice := entityChoiceFilter(kind, filters)
	membership, _ := contentMembershipOf(kind)
	if choice && filters.Sort == "sceneCount" {
		categoryBit, format := membershipChoice(filters.Category, filters.Video)
		where += ` JOIN ` + membership.table + ` membership ON membership.` + membership.column + `=catalog_entities.id
			AND membership.category=? AND membership.video=?`
		arguments = append(arguments, categoryBit, format)
		sceneCountColumn = `membership.scenes`
	} else if filters.Video != "" && !choice {
		videoQuery, videoArgs := database.directoryVideoSceneCountsSQL(libraryID, kind, filters)
		where += ` JOIN (` + videoQuery + `) video_counts(entity_id, scene_count) ON video_counts.entity_id=catalog_entities.id`
		arguments = append(arguments, videoArgs...)
		sceneCountColumn = `video_counts.scene_count`
	}
	where += ` WHERE catalog_entities.library_id=? AND catalog_entities.kind=?`
	arguments = append(arguments, libraryID, kind)
	if condition, conditionArgs := entityChoiceSQL(filters.Category, filters.Video, "catalog_entities"); choice {
		where += condition
		arguments = append(arguments, conditionArgs...)
	}
	onlyChoice := choice && strings.TrimSpace(filters.Query) == "" && filters.Parent == "" &&
		len(filters.Gender)+len(filters.Country)+len(filters.Ethnicity)+len(filters.EyeColor)+len(filters.HairColor) == 0 &&
		!filters.ActiveOnly && filters.Organized == nil && len(filters.ExcludeIDs) == 0
	for _, filter := range []struct {
		field  string
		values []string
	}{{"gender", filters.Gender}, {"country", filters.Country}, {"ethnicity", filters.Ethnicity},
		{"eye_color", filters.EyeColor}, {"hair_color", filters.HairColor}} {
		if len(filter.values) == 0 {
			continue
		}
		if len(filter.values) > 10 {
			return "", "", nil, nil, ErrCatalogEntityInvalid
		}
		resolved, resolvedArgs := database.directoryResolvedFieldSQL(filter.field)
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(filter.values)), ",")
		where += ` AND LOWER(` + resolved + `) IN (` + placeholders + `)`
		arguments = append(arguments, resolvedArgs...)
		for _, value := range filter.values {
			value = strings.TrimSpace(value)
			if value == "" || len(value) > 120 {
				return "", "", nil, nil, ErrCatalogEntityInvalid
			}
			encoded, _ := json.Marshal(value)
			arguments = append(arguments, strings.ToLower(string(encoded)))
		}
	}
	switch filters.Parent {
	case "top":
		where += ` AND parent_id IS NULL`
	case "subsidiary":
		where += ` AND parent_id IS NOT NULL`
	}
	rankColumn, rankArgs := `0`, []any{}
	if query := strings.TrimSpace(filters.Query); query != "" {
		// A name match, or an alias match: aliases are found through their match keys,
		// which follow their claims and overrides through merges, unmerges and splits. Names rank
		// first.
		condition, conditionArgs, namePattern := directorySearchSQL("catalog_entities.id", query)
		where += ` AND ` + condition
		arguments = append(arguments, conditionArgs...)
		rankColumn, rankArgs = `CASE WHEN LOWER(name) LIKE ? ESCAPE '!' THEN 0 ELSE 1 END`, []any{namePattern}
	}
	if filters.ActiveOnly {
		resolved, resolvedArgs := database.directoryResolvedFieldSQL("death_date")
		where += ` AND ` + resolved + ` IN ('null','""')`
		arguments = append(arguments, resolvedArgs...)
	}
	if filters.Organized != nil {
		condition := `EXISTS (SELECT 1 FROM relational_metadata_claims provider_claim
			JOIN metadata_providers provider ON provider.provider_key=provider_claim.provider
			WHERE provider_claim.entity_id=catalog_entities.id AND provider.library_id=catalog_entities.library_id)`
		if !*filters.Organized {
			condition = `NOT ` + condition
		}
		where += ` AND ` + condition
	}
	if len(filters.ExcludeIDs) > 0 {
		where += ` AND NOT catalog_entities.id=ANY(?::varchar[])`
		arguments = append(arguments, filters.ExcludeIDs)
	}
	countQuery = `SELECT COUNT(*)` + where
	countArguments = append([]any(nil), arguments...)
	if onlyChoice {
		// With nothing but the choice, the count is the choice's membership rows, read from their
		// index.
		categoryBit, format := membershipChoice(filters.Category, filters.Video)
		countQuery = `SELECT COUNT(*) FROM ` + membership.table + ` WHERE library_id=? AND category=? AND video=?`
		countArguments = []any{libraryID, categoryBit, format}
	}

	// The sort's primary value, its order, and how a cursor value is compared to it.
	var sortValue string
	var sortArgs []any
	direction := filters.Direction
	cursorValue := `?`
	tieBreak := true // name key then ID, ascending, after the primary value
	switch filters.Sort {
	case "name":
		sortValue, tieBreak = `name_key`, false
	case "created_at":
		sortValue, tieBreak = `created_at`, false
	case "sceneCount":
		sortValue = `(SELECT COUNT(*) FROM scene_entity_relationships rel WHERE rel.entity_id=catalog_entities.id)`
		cursorValue = `CAST(? AS BIGINT)`
		if choice {
			sortValue = `membership.scenes`
		} else if filters.Video != "" {
			sortValue = `video_counts.scene_count`
		}
	case "birth_date":
		sortValue, sortArgs = database.directoryResolvedFieldSQL("birth_date")
	case "random":
		direction = "asc"
		if filters.Seed != "" {
			sortValue, sortArgs = `md5(? || id)`, []any{filters.Seed}
		} else {
			sortValue = `md5(CAST(RANDOM() AS TEXT) || id)`
		}
	}
	// The video filter's aggregate reads every matching entity anyway, so its total comes from the
	// same statement; other reads keep their separate count, which an index-ordered limit avoids.
	totalColumn := `-1`
	if filters.Video != "" && !choice {
		totalColumn = `COUNT(*) OVER ()`
	}
	inner := `SELECT catalog_entities.id, catalog_entities.library_id, kind, name, description, parent_id, created_at, updated_at, name_key, ` +
		rankColumn + ` AS directory_rank, ` + sortValue + ` AS directory_sort, ` + sceneCountColumn + ` AS directory_scene_count, ` +
		totalColumn + ` AS directory_total` + where
	innerArgs := append(append(append([]any(nil), rankArgs...), sortArgs...), arguments...)

	var order string
	switch {
	case !tieBreak:
		order = `directory_sort ` + direction + `,id ` + direction
	default:
		order = `directory_sort ` + direction + `,name_key,id`
	}
	searching := strings.TrimSpace(filters.Query) != ""
	if searching {
		order = `directory_rank,` + order
	}

	var cursorCondition string
	var cursorArgs []any
	if after := filters.After; after != nil {
		comparison := `>`
		if direction == "desc" {
			comparison = `<`
		}
		switch {
		case !tieBreak:
			cursorCondition = `(directory_sort,id) ` + comparison + ` (?,?)`
			cursorArgs = []any{after.SortValue, after.ID}
		default:
			cursorCondition = `(directory_sort ` + comparison + ` ` + cursorValue + ` OR (directory_sort = ` + cursorValue +
				` AND (name_key,id) > (?,?)))`
			cursorArgs = []any{after.SortValue, after.SortValue, after.NameKey, after.ID}
		}
		if searching {
			cursorCondition = `(directory_rank > ? OR (directory_rank = ? AND ` + cursorCondition + `))`
			cursorArgs = append([]any{after.Rank, after.Rank}, cursorArgs...)
		}
	}

	// The text form of the sort value is the cursor's; it is named apart so ORDER BY directory_sort
	// binds to the typed value (an output column of the same name would win, and scene counts
	// would order as text: 11 before 2).
	arguments = innerArgs
	query = `SELECT ` + columns + ` FROM (` + inner + `) directory`
	if cursorCondition != "" {
		query += ` WHERE ` + cursorCondition
		arguments = append(arguments, cursorArgs...)
	}
	query += ` ORDER BY ` + order
	if filters.Limit > 0 {
		query += ` LIMIT ?`
		arguments = append(arguments, filters.Limit+1)
	}
	return query, countQuery, arguments, countArguments, nil
}

// Count scenes once, regardless of the number of matching editions or presentations.
// Like Scenes browse, this tests catalog classification, not file availability or tags.
func (database *Database) directoryVideoSceneCounts(ctx context.Context, libraryID string,
	kind CatalogEntityKind, filters EntityDirectoryFilters) (map[string]int64, error) {
	query, arguments := database.directoryVideoSceneCountsSQL(libraryID, kind, filters)
	rows, err := database.sql.QueryContext(ctx, database.bind(query), arguments...)
	if err != nil {
		return nil, fmt.Errorf("count directory video scenes: %w", err)
	}
	defer rows.Close()
	counts := make(map[string]int64)
	for rows.Next() {
		var id string
		var count int64
		if err := rows.Scan(&id, &count); err != nil {
			return nil, fmt.Errorf("scan directory video scene count: %w", err)
		}
		counts[id] = count
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate directory video scene counts: %w", err)
	}
	return counts, nil
}

func (database *Database) directoryVideoSceneCountsSQL(libraryID string,
	kind CatalogEntityKind, filters EntityDirectoryFilters) (string, []any) {
	// The scenes' stored video formats decide the choice; performers read their
	// counts from their memberships instead.
	query := `SELECT rel.entity_id,COUNT(DISTINCT scene.id)
		FROM scenes scene JOIN scene_entity_relationships rel ON rel.scene_id=scene.id
		JOIN catalog_entities entity ON entity.id=rel.entity_id AND entity.library_id=scene.library_id
		WHERE scene.library_id=? AND entity.kind=?
		AND NOT EXISTS (SELECT 1 FROM scene_identity_merges m WHERE m.source_scene_id=scene.id)` +
		sceneVideoFormatSQL(filters.Video, "scene") + ` GROUP BY rel.entity_id`
	return query, []any{libraryID, kind}
}

// The same active-override and eligible-provider rank as ResolveMetadataField,
// expressed as a scalar so directory filters can run before returning all rows.
func (database *Database) directoryResolvedFieldSQL(field string) (string, []any) {
	return database.resolvedEntityFieldSQL("catalog_entities", field)
}

// resolvedEntityFieldSQL is directoryResolvedFieldSQL for the entity table
// reference entity (a table name or alias).
func (database *Database) resolvedEntityFieldSQL(entity, field string) (string, []any) {
	unexpired, expiryArgs := unexpiredClaimSQL(entityClaimExpiry, "p", "c", database.claimResolutionNow())
	return `COALESCE((SELECT o.value_json FROM metadata_overrides o
		WHERE o.entity_id=` + entity + `.id AND o.field_name=? AND o.active_key='active' LIMIT 1),
		(SELECT c.value_json FROM relational_metadata_claims c
		JOIN metadata_providers p ON p.library_id=` + entity + `.library_id AND p.provider_key=c.provider
		WHERE c.entity_id=` + entity + `.id AND c.field_name=? AND ` + unexpired + `
		ORDER BY ` + entityClaimRankOrder + ` LIMIT 1),'null')`,
		append([]any{field, field}, expiryArgs...)
}

func (database *Database) CatalogEntityIDsBelongToLibrary(ctx context.Context, libraryID string, ids []string) (bool, error) {
	if len(ids) == 0 || len(ids) > 500 || hasDuplicateStrings(ids) {
		return false, ErrCatalogEntityInvalid
	}
	arguments := make([]any, 0, len(ids)+1)
	arguments = append(arguments, libraryID)
	for _, id := range ids {
		arguments = append(arguments, id)
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	var count int
	if err := database.sql.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM catalog_entities
		WHERE library_id = ? AND id IN (`+placeholders+`)`), arguments...).Scan(&count); err != nil {
		return false, fmt.Errorf("check catalog entity ownership: %w", err)
	}
	return count == len(ids), nil
}

func (database *Database) ListCatalogEntitiesPage(ctx context.Context, params ListCatalogEntitiesPageParams) (CatalogEntityPage, error) {
	params.Query = strings.TrimSpace(params.Query)
	if !validCatalogEntityKind(params.Kind) || strings.TrimSpace(params.LibraryID) == "" || params.Limit < 1 || params.Limit > 200 ||
		len(params.Query) > 200 || (params.AfterID == "") != params.AfterCreatedAt.IsZero() {
		return CatalogEntityPage{}, ErrCatalogEntityInvalid
	}
	query := `SELECT id, library_id, kind, name, description, parent_id, created_at, updated_at
		FROM catalog_entities WHERE library_id = ? AND kind = ?`
	arguments := []any{params.LibraryID, params.Kind}
	countQuery := `SELECT COUNT(*) FROM catalog_entities WHERE library_id = ? AND kind = ?`
	countArguments := []any{params.LibraryID, params.Kind}
	if params.Query != "" {
		// A name or an alias.
		condition, conditionArgs, _ := directorySearchSQL("id", params.Query)
		query += ` AND ` + condition
		countQuery += ` AND ` + condition
		arguments = append(arguments, conditionArgs...)
		countArguments = append(countArguments, conditionArgs...)
	}
	if params.Organized != nil {
		providerClaim := `EXISTS (SELECT 1 FROM relational_metadata_claims provider_claim
			JOIN metadata_providers provider ON provider.provider_key=provider_claim.provider
			WHERE provider_claim.entity_id=catalog_entities.id AND provider.library_id=catalog_entities.library_id)`
		condition := ` AND ` + providerClaim
		if !*params.Organized {
			condition = ` AND NOT ` + providerClaim
		}
		query += condition
		countQuery += condition
	}
	if params.AfterID != "" {
		query += ` AND (created_at > ? OR (created_at = ? AND id > ?))`
		formatted := formatTime(params.AfterCreatedAt)
		arguments = append(arguments, formatted, formatted, params.AfterID)
	}
	query += ` ORDER BY created_at, id LIMIT ?`
	arguments = append(arguments, params.Limit+1)
	items, err := database.listCatalogEntitiesQuery(ctx, query, arguments...)
	if err != nil {
		return CatalogEntityPage{}, err
	}
	var total int64
	if err := database.sql.QueryRowContext(ctx, database.bind(countQuery), countArguments...).Scan(&total); err != nil {
		return CatalogEntityPage{}, fmt.Errorf("count catalog entity page: %w", err)
	}
	page := CatalogEntityPage{Items: items, Total: total}
	if len(page.Items) > params.Limit {
		page.HasMore = true
		page.Items = page.Items[:params.Limit]
	}
	if err := database.hydrateCatalogEntitySceneCounts(ctx, page.Items); err != nil {
		return CatalogEntityPage{}, err
	}
	if err := database.hydrateCatalogEntityArtwork(ctx, page.Items); err != nil {
		return CatalogEntityPage{}, err
	}
	// A result that matched an alias and not its name says which alias.
	if query := strings.ToLower(strings.TrimSpace(params.Query)); query != "" {
		aliasMatched := []int{}
		for index, item := range page.Items {
			if !strings.Contains(strings.ToLower(item.Name), query) {
				aliasMatched = append(aliasMatched, index)
			}
		}
		if err := database.fillMatchedAliases(ctx, page.Items, aliasMatched, params.Query); err != nil {
			return CatalogEntityPage{}, err
		}
	}
	return page, nil
}

func (database *Database) hydrateCatalogEntityArtwork(ctx context.Context, entities []CatalogEntity) error {
	return database.hydrateCatalogEntityArtworkWith(ctx, database.sql, entities)
}

func (database *Database) hydrateCatalogEntityArtworkWith(ctx context.Context, runner queryContextRunner, entities []CatalogEntity) error {
	for _, definition := range []struct {
		kind   CatalogEntityKind
		target ArtworkTargetKind
	}{{CatalogEntityPerformer, ArtworkTargetPerformer}, {CatalogEntityStudio, ArtworkTargetStudio}} {
		ids := make([]string, 0, len(entities))
		for index := range entities {
			if entities[index].Kind == definition.kind {
				ids = append(ids, entities[index].ID)
			}
		}
		states, err := database.loadArtworkStatesWith(ctx, runner, definition.target, ids)
		if err != nil {
			return err
		}
		for index := range entities {
			if entities[index].Kind != definition.kind {
				continue
			}
			if state := states[entities[index].ID]; state != nil {
				entities[index].ArtworkState, entities[index].ArtworkAssetID = state.Status, state.ID
				entities[index].ArtworkTone = state.Tone
			} else {
				entities[index].ArtworkState = "missing"
			}
		}
	}
	if err := database.hydrateStudioMarks(ctx, runner, entities); err != nil {
		return err
	}
	return database.fillCatalogEntitySourceImages(ctx, runner, entities)
}

// hydrateStudioMarks fills each studio's bound square mark.
func (database *Database) hydrateStudioMarks(ctx context.Context, runner queryContextRunner, entities []CatalogEntity) error {
	ids := make([]string, 0, len(entities))
	for index := range entities {
		if entities[index].Kind == CatalogEntityStudio {
			ids = append(ids, entities[index].ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	states, err := database.loadArtworkRoleStatesWith(ctx, runner, ArtworkTargetStudio, ArtworkRoleMark, ids)
	if err != nil {
		return err
	}
	for index := range entities {
		if entities[index].Kind != CatalogEntityStudio {
			continue
		}
		if state := states[entities[index].ID]; state != nil {
			entities[index].MarkState, entities[index].MarkAssetID = state.Status, state.ID
			entities[index].MarkTone = state.Tone
		} else {
			entities[index].MarkState = "missing"
		}
	}
	return nil
}

func (database *Database) fillCatalogEntitySourceImages(ctx context.Context, runner queryContextRunner, entities []CatalogEntity) error {
	ids := make([]string, 0, len(entities))
	for index := range entities {
		if entities[index].ArtworkState != string(GeneratedAssetReady) {
			ids = append(ids, entities[index].ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	arguments := make([]any, len(ids))
	for index, id := range ids {
		arguments[index] = id
	}
	// The winner is the entity's lowest (position, image_id) item across all of
	// its galleries. Positions are unique within a gallery, so only each
	// gallery's first item can win; reading those instead of every item keeps
	// the result identical.
	rows, err := runner.QueryContext(ctx, database.bind(`SELECT gce.entity_id, gi.image_id
		FROM gallery_catalog_entities gce
		JOIN gallery_items gi ON gi.gallery_id=gce.gallery_id AND gi.image_id<>''
			AND gi.position=(SELECT MIN(head_item.position) FROM gallery_items head_item
				WHERE head_item.gallery_id=gce.gallery_id AND head_item.image_id<>'')
		WHERE gce.entity_id IN (`+placeholders+`)
		ORDER BY gi.position, gi.image_id`), arguments...)
	if err != nil {
		return fmt.Errorf("list catalog entity source images: %w", err)
	}
	defer rows.Close()
	images := map[string]string{}
	for rows.Next() {
		var entityID, imageID string
		if err := rows.Scan(&entityID, &imageID); err != nil {
			return fmt.Errorf("scan catalog entity source image: %w", err)
		}
		if _, exists := images[entityID]; !exists && imageID != "" {
			images[entityID] = imageID
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate catalog entity source images: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close catalog entity source images: %w", err)
	}
	for index := range entities {
		entities[index].SourceImageID = images[entities[index].ID]
	}
	return database.fillArtworkSourceImages(ctx, runner, entities)
}

// artworkSourceFallback reports a studio or performer whose artwork is bound
// but not ready. A studio's provider logos are artwork, never a gallery,
// and so are a stash-box performer's portraits.
func artworkSourceFallback(entity CatalogEntity) bool {
	return (entity.Kind == CatalogEntityStudio || entity.Kind == CatalogEntityPerformer) &&
		entity.ArtworkAssetID != "" && entity.ArtworkState != string(GeneratedAssetReady)
}

// fillArtworkSourceImages gives such an entity the image its artwork is being
// made from, so it shows that image until the artwork is ready, ahead of any
// gallery's first image: the portrait or logo it will show, not a photo from
// another set. An entity whose artwork source has no image keeps the gallery
// fallback.
func (database *Database) fillArtworkSourceImages(ctx context.Context, runner queryContextRunner, entities []CatalogEntity) error {
	assetIDs := make([]any, 0)
	for index := range entities {
		entity := &entities[index]
		if artworkSourceFallback(*entity) {
			assetIDs = append(assetIDs, entity.ArtworkAssetID)
		}
	}
	if len(assetIDs) == 0 {
		return nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(assetIDs)), ",")
	rows, err := runner.QueryContext(ctx, database.bind(`SELECT asset.id,image.id FROM generated_assets asset
		JOIN catalog_images image ON image.blob_id=asset.blob_id AND image.library_id=asset.library_id
		WHERE asset.id IN (`+placeholders+`) ORDER BY image.created_at,image.id`), assetIDs...)
	if err != nil {
		return fmt.Errorf("list artwork source images: %w", err)
	}
	defer rows.Close()
	images := map[string]string{}
	for rows.Next() {
		var assetID, imageID string
		if err := rows.Scan(&assetID, &imageID); err != nil {
			return fmt.Errorf("scan artwork source image: %w", err)
		}
		if _, exists := images[assetID]; !exists {
			images[assetID] = imageID
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate artwork source images: %w", err)
	}
	for index := range entities {
		entity := &entities[index]
		if image := images[entity.ArtworkAssetID]; image != "" && artworkSourceFallback(*entity) {
			entity.SourceImageID = image
		}
	}
	return nil
}

func (database *Database) hydrateCatalogEntitySceneCounts(ctx context.Context, entities []CatalogEntity) error {
	return database.hydrateCatalogEntitySceneCountsWith(ctx, database.sql, entities)
}

func (database *Database) hydrateCatalogEntitySceneCountsWith(ctx context.Context, runner queryContextRunner, entities []CatalogEntity) error {
	if len(entities) == 0 {
		return nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(entities)), ",")
	arguments := make([]any, len(entities))
	byID := make(map[string]*CatalogEntity, len(entities))
	for index := range entities {
		arguments[index] = entities[index].ID
		byID[entities[index].ID] = &entities[index]
	}
	queries := []string{
		`SELECT entity_id,COUNT(*) FROM scene_entity_relationships WHERE entity_id IN (` + placeholders + `) GROUP BY entity_id`,
		`SELECT group_id,COUNT(*) FROM group_scene_memberships WHERE group_id IN (` + placeholders + `) GROUP BY group_id`,
	}
	for _, query := range queries {
		rows, err := runner.QueryContext(ctx, database.bind(query), arguments...)
		if err != nil {
			return fmt.Errorf("count catalog entity scenes: %w", err)
		}
		for rows.Next() {
			var id string
			var count int64
			if err := rows.Scan(&id, &count); err != nil {
				_ = rows.Close()
				return fmt.Errorf("scan catalog entity scene count: %w", err)
			}
			if entity := byID[id]; entity != nil {
				entity.SceneCount = count
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return fmt.Errorf("iterate catalog entity scene counts: %w", err)
		}
		if err := rows.Close(); err != nil {
			return fmt.Errorf("close catalog entity scene counts: %w", err)
		}
	}
	return nil
}

func (database *Database) UpdateCatalogEntity(ctx context.Context, id string, params UpdateCatalogEntityParams) (CatalogEntity, error) {
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return CatalogEntity{}, fmt.Errorf("begin catalog entity update: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	entity, err := database.updateCatalogEntityTx(ctx, tx, id, params)
	if err != nil {
		return CatalogEntity{}, err
	}
	if err := database.enqueueCatalogChangedTx(ctx, tx, "catalog.entities", json.RawMessage(`{"operation":"update"}`)); err != nil {
		return CatalogEntity{}, err
	}
	if err := tx.Commit(); err != nil {
		return CatalogEntity{}, fmt.Errorf("commit catalog entity update: %w", err)
	}
	return entity, nil
}

func (database *Database) BulkUpdateCatalogEntities(ctx context.Context, updates []CatalogEntityUpdate) ([]CatalogEntity, error) {
	if len(updates) == 0 || len(updates) > 500 {
		return nil, ErrCatalogEntityInvalid
	}
	ids := make([]string, len(updates))
	for index := range updates {
		ids[index] = updates[index].ID
	}
	if hasDuplicateStrings(ids) {
		return nil, ErrCatalogEntityInvalid
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin bulk catalog entity update: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	entities := make([]CatalogEntity, len(updates))
	for index, update := range updates {
		entity, updateErr := database.updateCatalogEntityTx(ctx, tx, update.ID, update.Params)
		if updateErr != nil {
			return nil, updateErr
		}
		entities[index] = entity
	}
	if err := database.enqueueCatalogChangedTx(ctx, tx, "catalog.entities", json.RawMessage(`{"operation":"bulk_update"}`)); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit bulk catalog entity update: %w", err)
	}
	return entities, nil
}

func (database *Database) updateCatalogEntityTx(ctx context.Context, tx *sql.Tx, id string, params UpdateCatalogEntityParams) (CatalogEntity, error) {
	if params.Name == nil && params.Description == nil && params.ParentID == nil {
		return CatalogEntity{}, ErrCatalogEntityInvalid
	}
	entity, err := database.getCatalogEntityTx(ctx, tx, id)
	if err != nil {
		return CatalogEntity{}, err
	}
	if params.Name != nil {
		entity.Name = strings.TrimSpace(*params.Name)
		if entity.Name == "" || len(entity.Name) > 240 {
			return CatalogEntity{}, ErrCatalogEntityInvalid
		}
	}
	if params.Description != nil {
		entity.Description = strings.TrimSpace(*params.Description)
		if len(entity.Description) > 16_384 {
			return CatalogEntity{}, ErrCatalogEntityInvalid
		}
	}
	if params.ParentID != nil {
		parentID := strings.TrimSpace(*params.ParentID)
		if parentID != "" {
			if !supportsHierarchy(entity.Kind) {
				return CatalogEntity{}, ErrCatalogRelationshipInvalid
			}
			parent, parentErr := database.getCatalogEntityTx(ctx, tx, parentID)
			if parentErr != nil {
				if errors.Is(parentErr, ErrCatalogEntityNotFound) {
					return CatalogEntity{}, ErrCatalogRelationshipInvalid
				}
				return CatalogEntity{}, parentErr
			}
			if parent.LibraryID != entity.LibraryID || parent.Kind != entity.Kind {
				return CatalogEntity{}, ErrCatalogRelationshipInvalid
			}
			if err := database.rejectHierarchyCycle(ctx, tx, entity.ID, parentID); err != nil {
				return CatalogEntity{}, err
			}
		}
		entity.ParentID = stringPointerOrNil(parentID)
	}
	now := time.Now().UTC()
	var parent any
	if entity.ParentID != nil {
		parent = *entity.ParentID
	}
	if params.ParentID != nil && entity.Kind == CatalogEntityStudio {
		// An explicit clear is a manual choice too. Provider refreshes must not
		// silently recreate a hierarchy the operator removed.
		value, _ := json.Marshal(entity.ParentID)
		if err := database.insertMetadataClaim(ctx, tx, entity.ID, CreateMetadataClaimParams{
			Field: "parent_studio", ValueJSON: value, Provider: "manual", ProviderVersion: "manual-v1",
			EvidenceJSON: json.RawMessage(`{"origin":"catalog-editor"}`), Confidence: 1, Authority: 100, ObservedAt: now,
		}, now); err != nil {
			return CatalogEntity{}, err
		}
	}
	if _, err := tx.ExecContext(ctx, database.bind(`UPDATE catalog_entities SET name = ?, name_key = ?, match_key = ?,
		content_category_tags = ?, description = ?, parent_id = ?, updated_at = ? WHERE id = ?`), entity.Name,
		strings.ToLower(entity.Name), namekey.Key(entity.Name), contentCategoryTags(entity.Kind, entity.Name),
		entity.Description, parent, formatTime(now), id); err != nil {
		return CatalogEntity{}, fmt.Errorf("update catalog entity: %w", err)
	}
	entity.UpdatedAt = now
	return entity, nil
}

func (database *Database) SetSceneCatalogEntities(ctx context.Context, sceneID string, kind CatalogEntityKind, entityIDs []string) error {
	if !validCatalogEntityKind(kind) || len(entityIDs) > 5_000 || hasDuplicateStrings(entityIDs) {
		return ErrCatalogRelationshipInvalid
	}
	if kind == CatalogEntityGroup {
		return database.setSceneGroups(ctx, sceneID, entityIDs)
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin scene relationship update: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var libraryID string
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT library_id FROM scenes WHERE id = ?`), sceneID).Scan(&libraryID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrCatalogRelationshipInvalid
		}
		return fmt.Errorf("find scene relationship library: %w", err)
	}
	if err := database.lockLibraryIdentitiesTx(ctx, tx, libraryID); err != nil {
		return err
	}
	before, err := database.sceneRelationshipIDsTx(ctx, tx, sceneID, kind)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM scene_entity_relationships WHERE scene_id = ?
		AND entity_id IN (SELECT id FROM catalog_entities WHERE kind = ?)`), sceneID, kind); err != nil {
		return fmt.Errorf("clear scene entity relationships: %w", err)
	}
	seen := make(map[string]struct{}, len(entityIDs))
	for position, entityID := range entityIDs {
		if _, duplicate := seen[entityID]; duplicate {
			continue
		}
		seen[entityID] = struct{}{}
		entity, getErr := database.getCatalogEntityTx(ctx, tx, entityID)
		if getErr != nil {
			if errors.Is(getErr, ErrCatalogEntityNotFound) {
				return ErrCatalogRelationshipInvalid
			}
			return getErr
		}
		if entity.LibraryID != libraryID || entity.Kind != kind {
			return ErrCatalogRelationshipInvalid
		}
		if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO scene_entity_relationships
			(scene_id, entity_id, position) VALUES (?, ?, ?)`), sceneID, entityID, position); err != nil {
			return fmt.Errorf("set scene entity relationship: %w", err)
		}
	}
	// An operator's edit is the manual source of what it adds, and a removal
	// it makes is remembered so no provider adds the entity back.
	if err := database.replaceSceneLinksTx(ctx, tx, sceneID, before, entityIDs, time.Now().UTC()); err != nil {
		return err
	}
	if kind == CatalogEntityPerformer {
		if err := database.revalidatePerformerSuppressionsTx(ctx, tx, libraryID, `scene_id = ?`, sceneID); err != nil {
			return err
		}
	}
	if kind == CatalogEntityTag {
		if err := database.sceneTagsChangedTx(ctx, tx, sceneID, changedRelationshipIDs(before, entityIDs)...); err != nil {
			return err
		}
	}
	if err := database.enqueueCatalogChangedTx(ctx, tx, "catalog.relationships", json.RawMessage(`{"operation":"replace"}`)); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit scene relationship update: %w", err)
	}
	return nil
}

func (database *Database) setSceneGroups(ctx context.Context, sceneID string, groupIDs []string) error {
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin scene group update: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var libraryID string
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT library_id FROM scenes WHERE id=?`), sceneID).Scan(&libraryID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrCatalogRelationshipInvalid
		}
		return fmt.Errorf("find scene group library: %w", err)
	}
	targets := make(map[string]struct{}, len(groupIDs))
	for _, groupID := range groupIDs {
		group, getErr := database.getCatalogEntityTx(ctx, tx, groupID)
		if errors.Is(getErr, ErrCatalogEntityNotFound) {
			return ErrCatalogRelationshipInvalid
		}
		if getErr != nil {
			return getErr
		}
		if group.LibraryID != libraryID || group.Kind != CatalogEntityGroup {
			return ErrCatalogRelationshipInvalid
		}
		targets[groupID] = struct{}{}
	}
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT group_id FROM group_scene_memberships WHERE scene_id=?`), sceneID)
	if err != nil {
		return fmt.Errorf("list scene groups: %w", err)
	}
	current := make(map[string]struct{})
	for rows.Next() {
		var groupID string
		if err := rows.Scan(&groupID); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan scene group: %w", err)
		}
		current[groupID] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate scene groups: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close scene groups: %w", err)
	}
	for groupID := range current {
		if _, retained := targets[groupID]; retained {
			continue
		}
		if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM group_scene_memberships WHERE group_id=? AND scene_id=?`), groupID, sceneID); err != nil {
			return fmt.Errorf("remove scene group: %w", err)
		}
	}
	for _, groupID := range groupIDs {
		if _, retained := current[groupID]; retained {
			continue
		}
		var position int64
		if err := tx.QueryRowContext(ctx, database.bind(`SELECT COALESCE(MAX(position),-1)+1 FROM group_scene_memberships WHERE group_id=?`), groupID).Scan(&position); err != nil {
			return fmt.Errorf("resolve scene group position: %w", err)
		}
		if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO group_scene_memberships (group_id,scene_id,position) VALUES (?,?,?)`), groupID, sceneID, position); err != nil {
			return fmt.Errorf("add scene group: %w", err)
		}
	}
	if err := database.enqueueCatalogChangedTx(ctx, tx, "catalog.groups", json.RawMessage(`{"operation":"scene_membership"}`)); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit scene group update: %w", err)
	}
	return nil
}

func (database *Database) ReplaceGroupScenes(ctx context.Context, groupID string, sceneIDs []string) error {
	if len(sceneIDs) > 5_000 || hasDuplicateStrings(sceneIDs) {
		return ErrCatalogRelationshipInvalid
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin group membership update: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	group, err := database.getCatalogEntityTx(ctx, tx, groupID)
	if err != nil {
		if errors.Is(err, ErrCatalogEntityNotFound) {
			return ErrCatalogRelationshipInvalid
		}
		return err
	}
	if group.Kind != CatalogEntityGroup {
		return ErrCatalogRelationshipInvalid
	}
	if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM group_scene_memberships WHERE group_id = ?`), groupID); err != nil {
		return fmt.Errorf("clear group membership: %w", err)
	}
	seen := map[string]struct{}{}
	for position, sceneID := range sceneIDs {
		if _, duplicate := seen[sceneID]; duplicate {
			continue
		}
		seen[sceneID] = struct{}{}
		var libraryID string
		if err := tx.QueryRowContext(ctx, database.bind(`SELECT library_id FROM scenes WHERE id = ?`), sceneID).Scan(&libraryID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrCatalogRelationshipInvalid
			}
			return fmt.Errorf("find group scene library: %w", err)
		}
		if libraryID != group.LibraryID {
			return ErrCatalogRelationshipInvalid
		}
		if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO group_scene_memberships
			(group_id, scene_id, position) VALUES (?, ?, ?)`), groupID, sceneID, position); err != nil {
			return fmt.Errorf("set group membership: %w", err)
		}
	}
	if err := database.enqueueCatalogChangedTx(ctx, tx, "catalog.groups", json.RawMessage(`{"operation":"replace"}`)); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit group membership update: %w", err)
	}
	return nil
}

func (database *Database) CreateSceneMarker(ctx context.Context, params CreateSceneMarkerParams) (SceneMarker, error) {
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return SceneMarker{}, fmt.Errorf("begin marker creation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	id, err := database.createSceneMarkerTx(ctx, tx, params)
	if err != nil {
		return SceneMarker{}, err
	}
	markers, err := database.loadSceneMarkersTx(ctx, tx, []string{id})
	if err != nil {
		return SceneMarker{}, err
	}
	if err := database.enqueueCatalogChangedTx(ctx, tx, "catalog.markers", json.RawMessage(`{"operation":"create"}`)); err != nil {
		return SceneMarker{}, err
	}
	if err := tx.Commit(); err != nil {
		return SceneMarker{}, fmt.Errorf("commit scene marker: %w", err)
	}
	return markers[0], nil
}

func (database *Database) BulkCreateSceneMarkers(ctx context.Context, params []CreateSceneMarkerParams) ([]SceneMarker, error) {
	if len(params) == 0 || len(params) > 500 {
		return nil, ErrSceneMarkerInvalid
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin bulk marker creation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	ids := make([]string, len(params))
	for index, value := range params {
		id, createErr := database.createSceneMarkerTx(ctx, tx, value)
		if createErr != nil {
			return nil, createErr
		}
		ids[index] = id
	}
	markers, err := database.loadSceneMarkersTx(ctx, tx, ids)
	if err != nil {
		return nil, err
	}
	if err := database.enqueueCatalogChangedTx(ctx, tx, "catalog.markers", json.RawMessage(`{"operation":"bulk_create"}`)); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit bulk marker creation: %w", err)
	}
	return markers, nil
}

func (database *Database) createSceneMarkerTx(ctx context.Context, tx *sql.Tx, params CreateSceneMarkerParams) (string, error) {
	language, languageOK := langtag.Normalize(params.TitleLanguage)
	if strings.TrimSpace(params.Title) == "" || len(params.Title) > 240 || params.StartMS < 0 || len(params.TagIDs) > markerTagLimit ||
		(params.EndMS != nil && *params.EndMS <= params.StartMS) || hasDuplicateStrings(params.TagIDs) || !languageOK {
		return "", ErrSceneMarkerInvalid
	}
	var libraryID string
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT library_id FROM scenes WHERE id = ?`), params.SceneID).Scan(&libraryID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrSceneMarkerInvalid
		}
		return "", fmt.Errorf("find scene marker library: %w", err)
	}
	id, err := newUUIDv7()
	if err != nil {
		return "", err
	}
	now := time.Now().UTC()
	if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO scene_markers
		(id, scene_id, title, title_language, start_ms, end_ms, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`),
		id, params.SceneID, strings.TrimSpace(params.Title), nullableString(language), params.StartMS, params.EndMS,
		formatTime(now), formatTime(now)); err != nil {
		return "", fmt.Errorf("create scene marker: %w", err)
	}
	for _, tagID := range params.TagIDs {
		tag, getErr := database.getCatalogEntityTx(ctx, tx, tagID)
		if getErr != nil {
			if errors.Is(getErr, ErrCatalogEntityNotFound) {
				return "", ErrCatalogRelationshipInvalid
			}
			return "", getErr
		}
		if tag.Kind != CatalogEntityTag || tag.LibraryID != libraryID {
			return "", ErrCatalogRelationshipInvalid
		}
		if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO marker_tags (marker_id, tag_id) VALUES (?, ?)`), id, tagID); err != nil {
			return "", fmt.Errorf("tag scene marker: %w", err)
		}
	}
	if err := database.replaceSceneMarkerEditionTimingsTx(ctx, tx, id, params.SceneID, params.EditionTimings); err != nil {
		return "", err
	}
	return id, nil
}

func (database *Database) ListSceneMarkers(ctx context.Context, sceneID string) ([]SceneMarker, error) {
	page, err := database.ListSceneMarkersPage(ctx, ListSceneMarkersPageParams{SceneID: sceneID, Limit: 200})
	if err != nil {
		return nil, err
	}
	markers := page.Items
	for page.HasMore {
		last := markers[len(markers)-1]
		page, err = database.ListSceneMarkersPage(ctx, ListSceneMarkersPageParams{
			SceneID: sceneID, AfterStartMS: last.StartMS, AfterID: last.ID, HasCursor: true, Limit: 200,
		})
		if err != nil {
			return nil, err
		}
		markers = append(markers, page.Items...)
	}
	return markers, nil
}

func (database *Database) SceneMarkerIDsBelongToScene(ctx context.Context, sceneID string, ids []string) (bool, error) {
	if len(ids) == 0 || len(ids) > 500 || hasDuplicateStrings(ids) {
		return false, ErrSceneMarkerInvalid
	}
	arguments := make([]any, 0, len(ids)+1)
	arguments = append(arguments, sceneID)
	for _, id := range ids {
		arguments = append(arguments, id)
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	var count int
	if err := database.sql.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM scene_markers
		WHERE scene_id = ? AND id IN (`+placeholders+`)`), arguments...).Scan(&count); err != nil {
		return false, fmt.Errorf("check scene marker ownership: %w", err)
	}
	return count == len(ids), nil
}

func (database *Database) ListSceneMarkersPage(ctx context.Context, params ListSceneMarkersPageParams) (SceneMarkerPage, error) {
	if strings.TrimSpace(params.SceneID) == "" || params.Limit < 1 || params.Limit > 200 ||
		(params.HasCursor && params.AfterID == "") || (!params.HasCursor && params.AfterID != "") {
		return SceneMarkerPage{}, ErrSceneMarkerInvalid
	}
	query := `SELECT id, scene_id, title, title_language, start_ms, end_ms, created_at, updated_at
		FROM scene_markers WHERE scene_id = ?`
	arguments := []any{params.SceneID}
	if params.HasCursor {
		query += ` AND (start_ms > ? OR (start_ms = ? AND id > ?))`
		arguments = append(arguments, params.AfterStartMS, params.AfterStartMS, params.AfterID)
	}
	query += ` ORDER BY start_ms, id LIMIT ?`
	arguments = append(arguments, params.Limit+1)
	rows, err := database.sql.QueryContext(ctx, database.bind(query), arguments...)
	if err != nil {
		return SceneMarkerPage{}, fmt.Errorf("list scene markers: %w", err)
	}
	markers := make([]SceneMarker, 0, params.Limit+1)
	for rows.Next() {
		marker, scanErr := scanSceneMarker(rows)
		if scanErr != nil {
			_ = rows.Close()
			return SceneMarkerPage{}, scanErr
		}
		markers = append(markers, marker)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return SceneMarkerPage{}, fmt.Errorf("iterate scene markers: %w", err)
	}
	if err := rows.Close(); err != nil {
		return SceneMarkerPage{}, fmt.Errorf("close scene marker rows: %w", err)
	}
	var total int64
	if err := database.sql.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM scene_markers WHERE scene_id=?`), params.SceneID).Scan(&total); err != nil {
		return SceneMarkerPage{}, fmt.Errorf("count scene marker page: %w", err)
	}
	page := SceneMarkerPage{Items: markers, Total: total}
	if len(page.Items) > params.Limit {
		page.HasMore = true
		page.Items = page.Items[:params.Limit]
	}
	if err := database.hydrateSceneMarkerTags(ctx, page.Items); err != nil {
		return SceneMarkerPage{}, err
	}
	if err := database.hydrateSceneMarkerArtworkWith(ctx, database.sql, page.Items); err != nil {
		return SceneMarkerPage{}, err
	}
	if err := database.hydrateSceneMarkerEditionTimingsWith(ctx, database.sql, page.Items); err != nil {
		return SceneMarkerPage{}, err
	}
	return page, nil
}

func (database *Database) listTagMarkers(ctx context.Context, runner catalogQueryRunner, tagID string, limit int) ([]SceneMarker, int64, error) {
	var count int64
	if err := runner.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM marker_tags WHERE tag_id = ?`), tagID).
		Scan(&count); err != nil {
		return nil, 0, fmt.Errorf("count tagged scene markers: %w", err)
	}
	rows, err := runner.QueryContext(ctx, database.bind(`SELECT marker.id, marker.scene_id, marker.title,
		marker.title_language, marker.start_ms, marker.end_ms, marker.created_at, marker.updated_at FROM marker_tags marker_tag
		JOIN scene_markers marker ON marker.id = marker_tag.marker_id WHERE marker_tag.tag_id = ?
		ORDER BY marker.scene_id, marker.start_ms, marker.id LIMIT ?`), tagID, limit)
	if err != nil {
		return nil, 0, fmt.Errorf("list tagged scene markers: %w", err)
	}
	markers := make([]SceneMarker, 0, min(limit, int(count)))
	for rows.Next() {
		marker, scanErr := scanSceneMarker(rows)
		if scanErr != nil {
			_ = rows.Close()
			return nil, 0, scanErr
		}
		markers = append(markers, marker)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, 0, fmt.Errorf("iterate tagged scene markers: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, 0, fmt.Errorf("close tagged scene marker rows: %w", err)
	}
	if err := database.hydrateSceneMarkerTagsWith(ctx, runner, markers); err != nil {
		return nil, 0, err
	}
	if err := database.hydrateSceneMarkerArtworkWith(ctx, runner, markers); err != nil {
		return nil, 0, err
	}
	if err := database.hydrateSceneMarkerEditionTimingsWith(ctx, runner, markers); err != nil {
		return nil, 0, err
	}
	return markers, count, nil
}

func (database *Database) UpdateSceneMarker(ctx context.Context, id string, params UpdateSceneMarkerParams) (SceneMarker, error) {
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return SceneMarker{}, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := database.updateSceneMarkerTx(ctx, tx, id, params); err != nil {
		return SceneMarker{}, err
	}
	markers, err := database.loadSceneMarkersTx(ctx, tx, []string{id})
	if err != nil {
		return SceneMarker{}, err
	}
	if err := database.enqueueCatalogChangedTx(ctx, tx, "catalog.markers", json.RawMessage(`{"operation":"update"}`)); err != nil {
		return SceneMarker{}, err
	}
	if err := tx.Commit(); err != nil {
		return SceneMarker{}, fmt.Errorf("commit scene marker update: %w", err)
	}
	return markers[0], nil
}

func (database *Database) BulkUpdateSceneMarkers(ctx context.Context, updates []SceneMarkerUpdate) ([]SceneMarker, error) {
	if len(updates) == 0 || len(updates) > 500 {
		return nil, ErrSceneMarkerInvalid
	}
	ids := make([]string, len(updates))
	for index := range updates {
		ids[index] = updates[index].ID
	}
	if hasDuplicateStrings(ids) {
		return nil, ErrSceneMarkerInvalid
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin bulk marker update: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, update := range updates {
		if err := database.updateSceneMarkerTx(ctx, tx, update.ID, update.Params); err != nil {
			return nil, err
		}
	}
	markers, err := database.loadSceneMarkersTx(ctx, tx, ids)
	if err != nil {
		return nil, err
	}
	if err := database.enqueueCatalogChangedTx(ctx, tx, "catalog.markers", json.RawMessage(`{"operation":"bulk_update"}`)); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit bulk marker update: %w", err)
	}
	return markers, nil
}

func (database *Database) updateSceneMarkerTx(ctx context.Context, tx *sql.Tx, id string, params UpdateSceneMarkerParams) error {
	if params.Title == nil && params.TitleLanguage == nil && params.StartMS == nil && params.EndMS == nil &&
		params.TagIDs == nil && params.EditionTimings == nil {
		return ErrSceneMarkerInvalid
	}
	current, err := scanSceneMarker(tx.QueryRowContext(ctx, database.bind(`SELECT id, scene_id, title, title_language,
		start_ms, end_ms, created_at, updated_at FROM scene_markers WHERE id = ?`), id))
	if err != nil {
		return err
	}
	if params.Title != nil {
		if title := strings.TrimSpace(*params.Title); title != current.Title {
			current.Title, current.TitleLanguage = title, ""
		}
	}
	if params.TitleLanguage != nil {
		language, ok := langtag.Normalize(*params.TitleLanguage)
		if !ok {
			return ErrSceneMarkerInvalid
		}
		current.TitleLanguage = language
	}
	if params.StartMS != nil {
		current.StartMS = *params.StartMS
	}
	if params.EndMS != nil {
		current.EndMS = *params.EndMS
	}
	if current.Title == "" || len(current.Title) > 240 || current.StartMS < 0 ||
		(current.EndMS != nil && *current.EndMS <= current.StartMS) ||
		(params.TagIDs != nil && (len(*params.TagIDs) > markerTagLimit || hasDuplicateStrings(*params.TagIDs))) {
		return ErrSceneMarkerInvalid
	}
	if _, err := tx.ExecContext(ctx, database.bind(`UPDATE scene_markers SET title = ?, title_language = ?,
		start_ms = ?, end_ms = ?, updated_at = ? WHERE id = ?`), current.Title, nullableString(current.TitleLanguage),
		current.StartMS, current.EndMS, formatTime(time.Now().UTC()), id); err != nil {
		return fmt.Errorf("update scene marker: %w", err)
	}
	if params.StartMS != nil || params.EditionTimings != nil {
		if _, err := tx.ExecContext(ctx, database.bind(automaticArtworkOnly(`DELETE FROM catalog_artwork_bindings
			WHERE target_kind=? AND target_id=? AND role=?`)), ArtworkTargetMarker, id, "marker",
			manualArtworkRecipeVersion); err != nil {
			return fmt.Errorf("reset changed marker artwork: %w", err)
		}
	}
	if params.EditionTimings != nil {
		if err := database.replaceSceneMarkerEditionTimingsTx(ctx, tx, id, current.SceneID, *params.EditionTimings); err != nil {
			return err
		}
	}
	if params.TagIDs == nil {
		return nil
	}
	var libraryID string
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT library_id FROM scenes WHERE id = ?`), current.SceneID).Scan(&libraryID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSceneMarkerInvalid
		}
		return fmt.Errorf("find updated marker library: %w", err)
	}
	if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM marker_tags WHERE marker_id = ?`), id); err != nil {
		return fmt.Errorf("clear marker tags: %w", err)
	}
	for _, tagID := range *params.TagIDs {
		tag, getErr := database.getCatalogEntityTx(ctx, tx, tagID)
		if getErr != nil {
			if errors.Is(getErr, ErrCatalogEntityNotFound) {
				return ErrCatalogRelationshipInvalid
			}
			return getErr
		}
		if tag.Kind != CatalogEntityTag || tag.LibraryID != libraryID {
			return ErrCatalogRelationshipInvalid
		}
		if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO marker_tags (marker_id, tag_id) VALUES (?, ?)`), id, tagID); err != nil {
			return fmt.Errorf("set marker tag: %w", err)
		}
	}
	return nil
}

func (database *Database) DeleteSceneMarker(ctx context.Context, id string) error {
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin marker deletion: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := database.deleteSceneMarkerTx(ctx, tx, id); err != nil {
		return err
	}
	if err := database.enqueueCatalogChangedTx(ctx, tx, "catalog.markers", json.RawMessage(`{"operation":"delete"}`)); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit marker deletion: %w", err)
	}
	return nil
}

func (database *Database) deleteSceneMarkerTx(ctx context.Context, tx *sql.Tx, id string) error {
	if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM catalog_artwork_bindings
		WHERE target_kind=? AND target_id=?`), ArtworkTargetMarker, id); err != nil {
		return fmt.Errorf("delete scene marker artwork: %w", err)
	}
	result, err := tx.ExecContext(ctx, database.bind(`DELETE FROM scene_markers WHERE id = ?`), id)
	if err != nil {
		return fmt.Errorf("delete scene marker: %w", err)
	}
	affected, _ := result.RowsAffected()
	if affected == 0 {
		return ErrSceneMarkerNotFound
	}
	return nil
}

func (database *Database) BulkDeleteSceneMarkers(ctx context.Context, ids []string) error {
	if len(ids) == 0 || len(ids) > 500 || hasDuplicateStrings(ids) {
		return ErrSceneMarkerInvalid
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin bulk marker deletion: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, id := range ids {
		if err := database.deleteSceneMarkerTx(ctx, tx, id); err != nil {
			return err
		}
	}
	if err := database.enqueueCatalogChangedTx(ctx, tx, "catalog.markers", json.RawMessage(`{"operation":"bulk_delete"}`)); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit bulk marker deletion: %w", err)
	}
	return nil
}

func (database *Database) DeleteCatalogEntity(ctx context.Context, id string) error {
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin catalog entity deletion: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := database.deleteCatalogEntityTx(ctx, tx, id); err != nil {
		return err
	}
	if err := database.enqueueCatalogChangedTx(ctx, tx, "catalog.entities", json.RawMessage(`{"operation":"delete"}`)); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit catalog entity deletion: %w", err)
	}
	return nil
}

func (database *Database) BulkDeleteCatalogEntities(ctx context.Context, ids []string) error {
	if len(ids) == 0 || len(ids) > 500 || hasDuplicateStrings(ids) {
		return ErrCatalogEntityInvalid
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin bulk catalog entity deletion: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	arguments := make([]any, len(ids))
	for index, id := range ids {
		arguments[index] = id
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	performerLibraries, err := tx.QueryContext(ctx, database.bind(`SELECT DISTINCT library_id FROM catalog_entities
		WHERE kind = 'performer' AND id IN (`+placeholders+`) ORDER BY library_id`), arguments...)
	if err != nil {
		return err
	}
	var libraries []string
	for performerLibraries.Next() {
		var library string
		if err := performerLibraries.Scan(&library); err != nil {
			_ = performerLibraries.Close()
			return err
		}
		libraries = append(libraries, library)
	}
	if err := performerLibraries.Err(); err != nil {
		_ = performerLibraries.Close()
		return err
	}
	if err := performerLibraries.Close(); err != nil {
		return err
	}
	for _, library := range libraries {
		if err := database.lockLibraryIdentitiesTx(ctx, tx, library); err != nil {
			return err
		}
	}
	var found int
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM catalog_entities WHERE id IN (`+placeholders+`)`), arguments...).Scan(&found); err != nil {
		return fmt.Errorf("find bulk catalog entities: %w", err)
	}
	if found != len(ids) {
		return ErrCatalogEntityNotFound
	}
	referenceQueries := []string{
		`SELECT COUNT(*) FROM scene_entity_relationships WHERE entity_id IN (` + placeholders + `)`,
		`SELECT COUNT(*) FROM catalog_entities WHERE parent_id IN (` + placeholders + `) AND id NOT IN (` + placeholders + `)`,
		`SELECT COUNT(*) FROM marker_tags WHERE tag_id IN (` + placeholders + `)`,
		`SELECT COUNT(*) FROM group_scene_memberships WHERE group_id IN (` + placeholders + `)`,
	}
	for index, query := range referenceQueries {
		queryArguments := arguments
		if index == 1 {
			queryArguments = append(append([]any{}, arguments...), arguments...)
		}
		var count int
		if err := tx.QueryRowContext(ctx, database.bind(query), queryArguments...).Scan(&count); err != nil {
			return fmt.Errorf("count bulk catalog entity references: %w", err)
		}
		if count > 0 {
			return ErrCatalogEntityInUse
		}
	}
	internalArguments := append(append([]any{}, arguments...), arguments...)
	if _, err := tx.ExecContext(ctx, database.bind(`UPDATE catalog_entities SET parent_id = NULL
		WHERE parent_id IN (`+placeholders+`) AND id IN (`+placeholders+`)`), internalArguments...); err != nil {
		return fmt.Errorf("detach bulk catalog hierarchy: %w", err)
	}
	result, err := tx.ExecContext(ctx, database.bind(`DELETE FROM catalog_entities WHERE id IN (`+placeholders+`)`), arguments...)
	if err != nil {
		return fmt.Errorf("delete bulk catalog entities: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("count deleted bulk catalog entities: %w", err)
	}
	if affected != int64(len(ids)) {
		return ErrCatalogEntityNotFound
	}
	for _, library := range libraries {
		if err := database.revalidatePerformerSuppressionsTx(ctx, tx, library,
			`(entity_id IN (`+placeholders+`) OR retained_entity_id IN (`+placeholders+`))`, internalArguments...); err != nil {
			return err
		}
	}
	if err := database.enqueueCatalogChangedTx(ctx, tx, "catalog.entities", json.RawMessage(`{"operation":"bulk_delete"}`)); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit bulk catalog entity deletion: %w", err)
	}
	return nil
}

func (database *Database) deleteCatalogEntityTx(ctx context.Context, tx *sql.Tx, id string) error {
	if err := database.lockEntityLibraryIdentitiesTx(ctx, tx, id); err != nil {
		return err
	}
	entity, err := database.getCatalogEntityTx(ctx, tx, id)
	if err != nil {
		return err
	}
	queries := []string{
		`SELECT COUNT(*) FROM scene_entity_relationships WHERE entity_id = ?`,
		`SELECT COUNT(*) FROM catalog_entities WHERE parent_id = ?`,
		`SELECT COUNT(*) FROM marker_tags WHERE tag_id = ?`,
	}
	if entity.Kind == CatalogEntityGroup {
		queries = append(queries, `SELECT COUNT(*) FROM group_scene_memberships WHERE group_id = ?`)
	}
	for _, query := range queries {
		var count int
		if err := tx.QueryRowContext(ctx, database.bind(query), id).Scan(&count); err != nil {
			return fmt.Errorf("count catalog entity references: %w", err)
		}
		if count > 0 {
			return ErrCatalogEntityInUse
		}
	}
	result, err := tx.ExecContext(ctx, database.bind(`DELETE FROM catalog_entities WHERE id = ?`), id)
	if err != nil {
		return fmt.Errorf("delete catalog entity: %w", err)
	}
	affected, _ := result.RowsAffected()
	if affected == 0 {
		return ErrCatalogEntityNotFound
	}
	if entity.Kind == CatalogEntityPerformer {
		return database.revalidatePerformerSuppressionsTx(ctx, tx, entity.LibraryID,
			`(entity_id = ? OR retained_entity_id = ?)`, id, id)
	}
	return nil
}

func (database *Database) MergeCatalogEntities(ctx context.Context, destinationID, sourceID, reason string) (CatalogEntityGraph, error) {
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return CatalogEntityGraph{}, fmt.Errorf("begin catalog entity merge: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := database.mergeCatalogEntitiesTx(ctx, tx, destinationID, sourceID, reason); err != nil {
		return CatalogEntityGraph{}, err
	}
	if err := tx.Commit(); err != nil {
		return CatalogEntityGraph{}, fmt.Errorf("commit catalog entity merge: %w", err)
	}
	return database.GetCatalogEntityGraph(ctx, destinationID)
}

// CheckCatalogEntityMerge runs the merge and rolls it back: an error says why the merge would be
// refused, and nil returns the destination's graph unchanged.
func (database *Database) CheckCatalogEntityMerge(ctx context.Context, destinationID, sourceID, reason string) (CatalogEntityGraph, error) {
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return CatalogEntityGraph{}, fmt.Errorf("begin catalog entity merge check: %w", err)
	}
	err = database.mergeCatalogEntitiesTx(ctx, tx, destinationID, sourceID, reason)
	_ = tx.Rollback()
	if err != nil {
		return CatalogEntityGraph{}, err
	}
	return database.GetCatalogEntityGraph(ctx, destinationID)
}

// mergeCatalogEntitiesTx merges source into destination inside tx: the local
// merge an operator runs from the entity editor, and the merge an entity_merge
// Match Review decision performs.
func (database *Database) mergeCatalogEntitiesTx(ctx context.Context, tx *sql.Tx, destinationID, sourceID,
	reason string) error {
	return database.mergeCatalogEntitiesWithEvidenceTx(ctx, tx, destinationID, sourceID, reason, "")
}

// mergeCatalogEntitiesWithEvidenceTx is mergeCatalogEntitiesTx that also records, in the merge
// event, the evidence an automatic merge was decided on.
func (database *Database) mergeCatalogEntitiesWithEvidenceTx(ctx context.Context, tx *sql.Tx, destinationID, sourceID,
	reason, evidence string) error {
	return database.mergeCatalogEntitiesCheckedTx(ctx, tx, destinationID, sourceID, reason, evidence, true)
}

// mergeCatalogEntitiesCheckedTx checks competing StashDB namesakes before moving any credits.
// Only an unsplit passes false for keepProviderIDsApart: it puts back the IDs a recorded split
// took apart, on an operator's explicit request.
func (database *Database) mergeCatalogEntitiesCheckedTx(ctx context.Context, tx *sql.Tx, destinationID, sourceID,
	reason, evidence string, keepProviderIDsApart bool) error {
	if destinationID == sourceID || strings.TrimSpace(reason) == "" || len(reason) > 120 {
		return ErrCatalogRelationshipInvalid
	}
	// The library's identity lock comes first, before either entity is read or validated, so a
	// provider apply giving one of them an ID waits for the merge (or the merge for it) and the
	// StashDB guard reads the IDs that will be merged.
	if err := database.lockEntityLibraryIdentitiesTx(ctx, tx, destinationID); err != nil {
		return err
	}
	destination, err := database.getCatalogEntityTx(ctx, tx, destinationID)
	if err != nil {
		return err
	}
	source, err := database.getCatalogEntityTx(ctx, tx, sourceID)
	if err != nil {
		if errors.Is(err, ErrCatalogEntityNotFound) {
			return ErrCatalogRelationshipInvalid
		}
		return err
	}
	if source.LibraryID != destination.LibraryID || source.Kind != destination.Kind {
		return ErrCatalogRelationshipInvalid
	}
	// Two people's StashDB IDs never end up on one performer, whoever merges: only
	// StashDB's own word joins two of its IDs. Check active TMDB person IDs
	// when reading both profiles for the namesake check below.
	if destination.Kind == CatalogEntityPerformer {
		if keepProviderIDsApart {
			if err := database.checkPerformerProviderIDsTx(ctx, tx, destination.LibraryID,
				[]string{destinationID, sourceID}, nil, nil); err != nil {
				return err
			}
		}
		if err := database.checkPerformerNamesakeMergeTx(ctx, tx, destinationID, sourceID, keepProviderIDsApart); err != nil {
			return err
		}
	}
	// The content category queue keys of both, before any write: see
	// lockContentCategoryKeysTx.
	if err := database.lockContentCategoryKeysTx(ctx, tx, []string{destinationID, sourceID}); err != nil {
		return err
	}
	var nameOnlySuggestions []catalogMergeNameOnlySuggestion
	if destination.Kind == CatalogEntityPerformer {
		if nameOnlySuggestions, err = database.remapPerformerIdentityItemsTx(ctx, tx, destinationID, sourceID, time.Now().UTC()); err != nil {
			return err
		}
	}
	sourceContainsDestination, err := database.isCatalogAncestor(ctx, tx, sourceID, destinationID)
	if err != nil {
		return err
	}
	// Moving an ancestor into one of its descendants would retain the path from
	// that descendant back to the source while the source's children are moved,
	// creating a cycle. The inverse is safe: merging a descendant into an
	// ancestor removes the descendant after its children are reparented.
	if sourceContainsDestination {
		return ErrCatalogHierarchyCycle
	}
	snapshot, err := database.catalogMergeSnapshot(ctx, tx, destinationID, source, nameOnlySuggestions)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, database.bind(`UPDATE catalog_entities SET parent_id = ? WHERE parent_id = ? AND id <> ?`),
		destinationID, sourceID, destinationID); err != nil {
		return fmt.Errorf("move merged hierarchy children: %w", err)
	}
	if err := database.mergeSceneLinkProvenanceTx(ctx, tx, destinationID, sourceID); err != nil {
		return err
	}
	if err := database.mergeSceneEntityRelationships(ctx, tx, destinationID, sourceID); err != nil {
		return err
	}
	if destination.Kind == CatalogEntityGroup {
		if err := database.mergeGroupScenes(ctx, tx, destinationID, sourceID); err != nil {
			return err
		}
	}
	if destination.Kind == CatalogEntityTag {
		if err := database.mergeMarkerTags(ctx, tx, destinationID, sourceID); err != nil {
			return err
		}
	}
	if err := database.mergeMetadataOverrides(ctx, tx, destinationID, sourceID, reason); err != nil {
		return err
	}
	// Keep artwork and gallery links that would otherwise be removed by the
	// source entity's cascading foreign keys. A shared image is linked once.
	for _, link := range []struct{ table, item string }{
		{"image_catalog_entities", "image_id"}, {"gallery_catalog_entities", "gallery_id"},
	} {
		query := `INSERT INTO ` + link.table + ` (` + link.item + `, entity_id)
			SELECT source.` + link.item + `, ? FROM ` + link.table + ` source
			WHERE source.entity_id = ? AND NOT EXISTS (SELECT 1 FROM ` + link.table + ` destination
			WHERE destination.` + link.item + ` = source.` + link.item + ` AND destination.entity_id = ?)`
		if _, err := tx.ExecContext(ctx, database.bind(query), destinationID, sourceID, destinationID); err != nil {
			return fmt.Errorf("move merged %s: %w", link.table, err)
		}
	}
	if _, err := tx.ExecContext(ctx, database.bind(`UPDATE catalog_relationship_evidence
		SET resolved_entity_id = ? WHERE resolved_entity_id = ?`), destinationID, sourceID); err != nil {
		return fmt.Errorf("move merged relationship evidence: %w", err)
	}
	if err := database.mergeCatalogArtwork(ctx, tx, destination, source); err != nil {
		return err
	}
	if err := database.mergeCatalogRefreshTargets(ctx, tx, destinationID, sourceID); err != nil {
		return err
	}
	if err := database.mergeCatalogRelationshipAuthority(ctx, tx, destinationID, sourceID); err != nil {
		return err
	}
	for _, table := range []string{"catalog_entity_aliases", "relational_metadata_claims"} {
		if _, err := tx.ExecContext(ctx, database.bind(`UPDATE `+table+` SET entity_id = ? WHERE entity_id = ?`), destinationID, sourceID); err != nil {
			return fmt.Errorf("move merged %s: %w", table, err)
		}
	}
	if source.Kind == CatalogEntityPerformer {
		if err := database.mergePerformerSceneSuppressionsTx(ctx, tx, source.LibraryID, sourceID, destinationID); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM catalog_entities WHERE id = ?`), sourceID); err != nil {
		return fmt.Errorf("delete merged catalog entity: %w", err)
	}
	eventID, err := newUUID()
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO catalog_entity_merge_events
		(id, library_id, kind, destination_id, source_id, reason, occurred_at, snapshot_json, reversed_at, evidence_json)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, '', ?)`),
		eventID, destination.LibraryID, destination.Kind, destinationID, sourceID, strings.TrimSpace(reason),
		formatTime(time.Now().UTC()), snapshot, evidence); err != nil {
		return fmt.Errorf("record catalog entity merge: %w", err)
	}
	// After the links, aliases, and overrides moved, the destination's scenes
	// are queued for the tag rule; they are re-evaluated after the
	// merge commits, in their own bounded transactions.
	if err := database.queueVRReevaluationForEntitiesTx(ctx, tx, destinationID); err != nil {
		return err
	}
	// The merged record's provider evidence may retire one of the survivor's IDs.
	if err := database.markRetiredProviderIDsTx(ctx, tx, destinationID); err != nil {
		return err
	}
	// A provider ID move naming the survivor was proposed on records the merge changed: the
	// record holding the moving ID is checked again.
	if destination.Kind == CatalogEntityPerformer {
		if err := database.queuePerformerRehomeHoldersTx(ctx, tx, destination.LibraryID, []string{destinationID},
			time.Now().UTC()); err != nil {
			return err
		}
	}
	// The event names both entities, so a consumer that stores derived per-entity values (gender,
	// category membership) recomputes them.
	if err := database.enqueueCatalogChangedTx(ctx, tx, "catalog.entities", entityIdentityEvent("merge",
		destinationID, sourceID)); err != nil {
		return err
	}
	return nil
}

type CatalogEntityMerge struct {
	ID         string
	SourceID   string
	SourceName string
	Reason     string
	// Evidence is what an automatic merge was decided on; empty for an operator's.
	Evidence   json.RawMessage
	OccurredAt time.Time
}

type catalogMergeScene struct {
	ID       string `json:"id"`
	Shared   bool   `json:"shared"`
	Position *int   `json:"position,omitempty"`
}

type catalogMergeAlias struct {
	Namespace  string `json:"namespace"`
	ExternalID string `json:"externalId"`
}

type catalogMergeSnapshot struct {
	SceneSuppressions []storedPerformerSceneSuppression `json:"sceneSuppressions,omitempty"`
	SourceName        string                            `json:"sourceName"`
	SourceDescription string                            `json:"sourceDescription"`
	Scenes            []catalogMergeScene               `json:"scenes"`
	Aliases           []catalogMergeAlias               `json:"aliases"`

	// Scene link provenance, so an unmerge restores it: the source's
	// links' sources and removals, and the destination's removals the merge
	// may drop. Older snapshots lack them.
	SceneLinkSources         []sceneLinkProvenance `json:"sceneLinkSources,omitempty"`
	SceneRemovals            []string              `json:"sceneRemovals,omitempty"`
	DestinationSceneRemovals []string              `json:"destinationSceneRemovals,omitempty"`

	// Claims are the source's metadata claims, so an unmerge returns them with the
	// source's identity and an automatic merge is fully reversible. Older snapshots lack them.
	Claims []string `json:"claims,omitempty"`

	// Overrides are the source's metadata overrides, and ClearedOverrides those of them the merge
	// deactivated because the destination had an active override for the field:
	// an unmerge returns them all and reactivates those, unless a later edit took
	// the field. Older snapshots lack them.
	Overrides        []string `json:"overrides,omitempty"`
	ClearedOverrides []string `json:"clearedOverrides,omitempty"`

	// NameOnlySuggestions are the source performer's pending name-only suggestions as the merge
	// found them, before it moved them onto the destination (restoreNameOnlySuggestionsTx).
	NameOnlySuggestions []catalogMergeNameOnlySuggestion `json:"nameOnlySuggestions,omitempty"`
}

// catalogMergeNameOnlySuggestion is one pending name-only suggestion between a merge's source and
// another performer.
type catalogMergeNameOnlySuggestion struct {
	ProviderID    string   `json:"providerId"`
	OtherID       string   `json:"otherId"`
	SplitEventIDs []string `json:"splitEventIds"`
	Evidence      string   `json:"evidence"`
}

// entityIdentityEvent is a catalog.entities event payload naming a merge's or unmerge's entities.
func entityIdentityEvent(operation, destinationID, sourceID string) json.RawMessage {
	encoded, _ := json.Marshal(map[string]string{"operation": operation, "destinationId": destinationID,
		"sourceId": sourceID})
	return encoded
}

func (database *Database) catalogMergeSnapshot(ctx context.Context, tx *sql.Tx, destinationID string, source CatalogEntity,
	nameOnlySuggestions []catalogMergeNameOnlySuggestion) (string, error) {
	// One statement: Postgres cannot run another query on this transaction while scene rows are open.
	sceneRows, err := tx.QueryContext(ctx, database.bind(`SELECT source.scene_id, source.position,
		EXISTS (SELECT 1 FROM scene_entity_relationships destination
			WHERE destination.scene_id = source.scene_id AND destination.entity_id = ?)
		FROM scene_entity_relationships source WHERE source.entity_id = ?`), destinationID, source.ID)
	if err != nil {
		return "", fmt.Errorf("list merge snapshot scenes: %w", err)
	}
	scenes := []catalogMergeScene{}
	for sceneRows.Next() {
		var scene catalogMergeScene
		if err := sceneRows.Scan(&scene.ID, &scene.Position, &scene.Shared); err != nil {
			_ = sceneRows.Close()
			return "", err
		}
		scenes = append(scenes, scene)
	}
	if err := sceneRows.Close(); err != nil {
		return "", err
	}
	if err := sceneRows.Err(); err != nil {
		return "", err
	}
	aliasRows, err := tx.QueryContext(ctx, database.bind(`SELECT namespace, external_id FROM catalog_entity_aliases WHERE entity_id = ?`), source.ID)
	if err != nil {
		return "", fmt.Errorf("list merge snapshot aliases: %w", err)
	}
	aliases := []catalogMergeAlias{}
	for aliasRows.Next() {
		var alias catalogMergeAlias
		if err := aliasRows.Scan(&alias.Namespace, &alias.ExternalID); err != nil {
			_ = aliasRows.Close()
			return "", err
		}
		aliases = append(aliases, alias)
	}
	if err := aliasRows.Close(); err != nil {
		return "", err
	}
	linkSources, err := database.entitySceneLinkProvenanceTx(ctx, tx, source.ID)
	if err != nil {
		return "", err
	}
	sourceRemovals, err := database.sceneLinkRemovalScenesTx(ctx, tx, source.ID)
	if err != nil {
		return "", err
	}
	destinationRemovals, err := database.sceneLinkRemovalScenesTx(ctx, tx, destinationID)
	if err != nil {
		return "", err
	}
	claims, err := entityClaimIDsTx(ctx, tx, database, source.ID)
	if err != nil {
		return "", err
	}
	overrides, cleared := []string{}, []string{}
	overrideRows, err := tx.QueryContext(ctx, database.bind(`SELECT source.id, source.active_key = 'active' AND EXISTS (
			SELECT 1 FROM metadata_overrides destination WHERE destination.entity_id = ?
			AND destination.field_name = source.field_name AND destination.active_key = 'active')
		FROM metadata_overrides source WHERE source.entity_id = ? ORDER BY source.id`), destinationID, source.ID)
	if err != nil {
		return "", fmt.Errorf("list merge snapshot overrides: %w", err)
	}
	for overrideRows.Next() {
		var id string
		var clears sql.NullBool
		if err := overrideRows.Scan(&id, &clears); err != nil {
			_ = overrideRows.Close()
			return "", err
		}
		overrides = append(overrides, id)
		if clears.Valid && clears.Bool {
			cleared = append(cleared, id)
		}
	}
	if err := overrideRows.Close(); err != nil {
		return "", err
	}
	var suppressions []storedPerformerSceneSuppression
	if source.Kind == CatalogEntityPerformer {
		suppressions, err = database.performerSceneSuppressionsTx(ctx, tx, source.LibraryID,
			`(entity_id = ? OR retained_entity_id = ?)`, source.ID, source.ID)
		if err != nil {
			return "", err
		}
	}
	encoded, err := json.Marshal(catalogMergeSnapshot{
		SceneSuppressions: suppressions,
		SourceName:        source.Name, SourceDescription: source.Description, Scenes: scenes, Aliases: aliases,
		SceneLinkSources: linkSources, SceneRemovals: sourceRemovals, DestinationSceneRemovals: destinationRemovals,
		Claims:    claims,
		Overrides: overrides, ClearedOverrides: cleared,
		NameOnlySuggestions: nameOnlySuggestions,
	})
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

func (database *Database) ListCatalogEntityMerges(ctx context.Context, destinationID string) ([]CatalogEntityMerge, error) {
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT id, source_id, snapshot_json, occurred_at,
		reason, evidence_json FROM catalog_entity_merge_events WHERE destination_id = ? AND reversed_at = ''
		ORDER BY occurred_at DESC, id DESC LIMIT 20`), destinationID)
	if err != nil {
		return nil, fmt.Errorf("list catalog entity merges: %w", err)
	}
	defer rows.Close()
	result := []CatalogEntityMerge{}
	for rows.Next() {
		var item CatalogEntityMerge
		var snapshotJSON, occurredAt, evidence string
		if err := rows.Scan(&item.ID, &item.SourceID, &snapshotJSON, &occurredAt, &item.Reason, &evidence); err != nil {
			return nil, err
		}
		if evidence != "" {
			item.Evidence = json.RawMessage(evidence)
		}
		var snapshot catalogMergeSnapshot
		_ = json.Unmarshal([]byte(snapshotJSON), &snapshot)
		item.SourceName = snapshot.SourceName
		item.OccurredAt, _ = parseTime(occurredAt)
		result = append(result, item)
	}
	return result, rows.Err()
}

func (database *Database) UnmergeCatalogEntity(ctx context.Context, destinationID string) (CatalogEntityGraph, error) {
	return database.unmergeCatalogEntity(ctx, destinationID, "")
}

// CatalogUnmergeOrderError names the surviving identity whose merge must be undone first.
type CatalogUnmergeOrderError struct {
	DestinationID string
	SurvivorID    string
}

func (err *CatalogUnmergeOrderError) Error() string {
	return fmt.Sprintf("unmerge %s first to restore %s", err.SurvivorID, err.DestinationID)
}

func (database *Database) unmergeCatalogEntity(ctx context.Context, destinationID, expectedMergeID string) (CatalogEntityGraph, error) {
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return CatalogEntityGraph{}, fmt.Errorf("begin catalog entity unmerge: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	// Even a merged-away destination has a library whose identity lock serializes these checks.
	library, err := database.catalogEntityLibraryWith(ctx, tx, destinationID)
	if err != nil {
		return CatalogEntityGraph{}, err
	}
	if err := database.lockLibraryIdentitiesTx(ctx, tx, library); err != nil {
		return CatalogEntityGraph{}, err
	}
	survivor, err := database.resolveMergedCatalogEntityWith(ctx, tx, library, destinationID)
	if err == nil {
		return CatalogEntityGraph{}, &CatalogUnmergeOrderError{DestinationID: destinationID, SurvivorID: survivor}
	}
	if !errors.Is(err, ErrCatalogEntityNotFound) {
		return CatalogEntityGraph{}, err
	}
	destination, err := database.getCatalogEntityTx(ctx, tx, destinationID)
	if err != nil {
		return CatalogEntityGraph{}, err
	}
	var eventID, libraryID, kind, sourceID, snapshotJSON string
	err = tx.QueryRowContext(ctx, database.bind(`SELECT id, library_id, kind, source_id, snapshot_json
		FROM catalog_entity_merge_events WHERE destination_id = ? AND reversed_at = ''
		ORDER BY occurred_at DESC, id DESC LIMIT 1`), destinationID).Scan(&eventID, &libraryID, &kind, &sourceID, &snapshotJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return CatalogEntityGraph{}, ErrCatalogEntityNotFound
	}
	if err != nil {
		return CatalogEntityGraph{}, fmt.Errorf("find catalog entity merge: %w", err)
	}
	if destination.LibraryID != library || destination.LibraryID != libraryID || string(destination.Kind) != kind {
		return CatalogEntityGraph{}, ErrCatalogRelationshipInvalid
	}
	if expectedMergeID != "" && eventID != expectedMergeID {
		return CatalogEntityGraph{}, errors.New("reverse the performer's newer merges first")
	}
	var snapshot catalogMergeSnapshot
	if json.Unmarshal([]byte(snapshotJSON), &snapshot) != nil || strings.TrimSpace(snapshot.SourceName) == "" {
		return CatalogEntityGraph{}, ErrCatalogRelationshipInvalid
	}
	if err := database.lockContentCategoryKeysTx(ctx, tx, []string{destinationID}); err != nil {
		return CatalogEntityGraph{}, err
	}
	now := time.Now().UTC()
	if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO catalog_entities
		(id, library_id, kind, name, name_key, match_key, content_category_tags, description, parent_id, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, NULL, ?, ?)`), sourceID, libraryID, kind, snapshot.SourceName,
		strings.ToLower(strings.TrimSpace(snapshot.SourceName)), namekey.Key(snapshot.SourceName),
		contentCategoryTags(CatalogEntityKind(kind), snapshot.SourceName), strings.TrimSpace(snapshot.SourceDescription),
		formatTime(now), formatTime(now)); err != nil {
		return CatalogEntityGraph{}, fmt.Errorf("restore merged catalog entity: %w", err)
	}
	for _, alias := range snapshot.Aliases {
		if _, err := tx.ExecContext(ctx, database.bind(`UPDATE catalog_entity_aliases SET entity_id = ?
			WHERE entity_id = ? AND namespace = ? AND external_id = ?`), sourceID, destinationID,
			alias.Namespace, alias.ExternalID); err != nil {
			return CatalogEntityGraph{}, fmt.Errorf("restore merged alias: %w", err)
		}
	}
	for _, scene := range snapshot.Scenes {
		if scene.Shared {
			var count int
			if err := tx.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM scene_entity_relationships
				WHERE scene_id = ? AND entity_id = ?`), scene.ID, sourceID).Scan(&count); err != nil {
				return CatalogEntityGraph{}, err
			}
			if count == 0 {
				if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO scene_entity_relationships
					(scene_id, entity_id, position) VALUES (?, ?, COALESCE(?, 0))`), scene.ID, sourceID, scene.Position); err != nil {
					return CatalogEntityGraph{}, fmt.Errorf("restore shared scene: %w", err)
				}
			}
			continue
		}
		if _, err := tx.ExecContext(ctx, database.bind(`UPDATE scene_entity_relationships SET entity_id = ?, position = COALESCE(?, position)
			WHERE scene_id = ? AND entity_id = ?`), sourceID, scene.Position, scene.ID, destinationID); err != nil {
			return CatalogEntityGraph{}, fmt.Errorf("restore merged scene: %w", err)
		}
	}
	if err := database.restoreSceneLinkProvenanceTx(ctx, tx, destinationID, sourceID, snapshot, now); err != nil {
		return CatalogEntityGraph{}, err
	}
	for start := 0; start < len(snapshot.Claims); start += 500 {
		batch := snapshot.Claims[start:min(start+500, len(snapshot.Claims))]
		args := []any{sourceID, destinationID}
		for _, id := range batch {
			args = append(args, id)
		}
		if _, err := tx.ExecContext(ctx, database.bind(`UPDATE relational_metadata_claims SET entity_id = ?
			WHERE entity_id = ? AND id IN (`+strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")+`)`),
			args...); err != nil {
			return CatalogEntityGraph{}, fmt.Errorf("restore merged claims: %w", err)
		}
	}
	// The source's overrides go back with it; those the merge deactivated are active again unless
	// the field has an active override on the source now.
	for start := 0; start < len(snapshot.Overrides); start += 500 {
		batch := snapshot.Overrides[start:min(start+500, len(snapshot.Overrides))]
		args := []any{sourceID, destinationID}
		for _, id := range batch {
			args = append(args, id)
		}
		if _, err := tx.ExecContext(ctx, database.bind(`UPDATE metadata_overrides SET entity_id = ?
			WHERE entity_id = ? AND id IN (`+strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")+`)`),
			args...); err != nil {
			return CatalogEntityGraph{}, fmt.Errorf("restore merged metadata overrides: %w", err)
		}
	}
	for _, id := range snapshot.ClearedOverrides {
		if _, err := tx.ExecContext(ctx, database.bind(`UPDATE metadata_overrides SET active_key = 'active', cleared_at = NULL,
			cleared_by = '' WHERE id = ? AND entity_id = ? AND active_key IS NULL AND cleared_by LIKE 'merge:%'
			AND NOT EXISTS (SELECT 1 FROM metadata_overrides active WHERE active.entity_id = ?
				AND active.field_name = metadata_overrides.field_name AND active.active_key = 'active')`),
			id, sourceID, sourceID); err != nil {
			return CatalogEntityGraph{}, fmt.Errorf("reactivate merged metadata override: %w", err)
		}
	}
	if err := database.restoreMergedPerformerSceneSuppressionsTx(ctx, tx, libraryID, sourceID, destinationID, snapshot.SceneSuppressions); err != nil {
		return CatalogEntityGraph{}, err
	}
	if err := database.reverseMergedPerformerCorrectionTx(ctx, tx, eventID, now); err != nil {
		return CatalogEntityGraph{}, err
	}
	// The restored scenes carry the source again: the scenes of both tags are
	// queued for the tag rule and re-evaluated after the unmerge
	// commits.
	if err := database.queueVRReevaluationForEntitiesTx(ctx, tx, destinationID, sourceID); err != nil {
		return CatalogEntityGraph{}, err
	}
	if _, err := tx.ExecContext(ctx, database.bind(`UPDATE catalog_entity_merge_events SET reversed_at = ? WHERE id = ?`),
		formatTime(now), eventID); err != nil {
		return CatalogEntityGraph{}, fmt.Errorf("record catalog entity unmerge: %w", err)
	}
	// After the unmerge is recorded, so the pairs it separates are not suggested again.
	if CatalogEntityKind(kind) == CatalogEntityPerformer {
		if err := database.restoreNameOnlySuggestionsTx(ctx, tx, libraryID, sourceID, snapshot.NameOnlySuggestions, now); err != nil {
			return CatalogEntityGraph{}, err
		}
		// The restored record's IDs, names and claims went back with it: a provider ID move naming
		// either record is checked again from the record now holding the moving ID.
		if err := database.queuePerformerRehomeHoldersTx(ctx, tx, libraryID, []string{destinationID, sourceID}, now); err != nil {
			return CatalogEntityGraph{}, err
		}
	}
	if err := database.enqueueCatalogChangedTx(ctx, tx, "catalog.entities", entityIdentityEvent("unmerge",
		destinationID, sourceID)); err != nil {
		return CatalogEntityGraph{}, err
	}
	graph, err := database.getCatalogEntityGraphWith(ctx, tx, destinationID, true)
	if err != nil {
		return CatalogEntityGraph{}, err
	}
	if err := tx.Commit(); err != nil {
		return CatalogEntityGraph{}, fmt.Errorf("commit catalog entity unmerge: %w", err)
	}
	return graph, nil
}

func (database *Database) mergeCatalogArtwork(ctx context.Context, tx *sql.Tx, destination, source CatalogEntity) error {
	for _, table := range []struct {
		name, columns string
	}{
		{"catalog_artwork_candidates", "library_id,target_kind,target_id,role,priority_key,asset_id,recipe_version,selected_by,requested_at"},
		{"catalog_artwork_bindings", "library_id,target_kind,target_id,role,asset_id,recipe_version,selected_by,created_at,updated_at"},
	} {
		selectColumns := strings.Replace(table.columns, "target_id,", "?,", 1)
		query := `INSERT INTO ` + table.name + ` (` + table.columns + `) SELECT ` + selectColumns +
			` FROM ` + table.name + ` source WHERE source.library_id = ? AND source.target_kind = ?
			AND source.target_id = ? AND NOT EXISTS (SELECT 1 FROM ` + table.name + ` destination
			WHERE destination.library_id = source.library_id AND destination.target_kind = source.target_kind
			AND destination.target_id = ? AND destination.role = source.role`
		if table.name == "catalog_artwork_candidates" {
			query += ` AND destination.priority_key = source.priority_key`
		}
		query += `)`
		if _, err := tx.ExecContext(ctx, database.bind(query), destination.ID, source.LibraryID, string(source.Kind),
			source.ID, destination.ID); err != nil {
			return fmt.Errorf("move merged %s: %w", table.name, err)
		}
		if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM `+table.name+
			` WHERE library_id = ? AND target_kind = ? AND target_id = ?`), source.LibraryID,
			string(source.Kind), source.ID); err != nil {
			return fmt.Errorf("remove merged %s source: %w", table.name, err)
		}
	}
	return nil
}

func (database *Database) mergeCatalogRefreshTargets(ctx context.Context, tx *sql.Tx, destinationID, sourceID string) error {
	_, err := tx.ExecContext(ctx, database.bind(`INSERT INTO metadata_provider_refresh_targets
		(provider_id,library_id,entity_id,next_refresh_at,updated_at)
		SELECT source.provider_id,source.library_id,?,source.next_refresh_at,source.updated_at
		FROM metadata_provider_refresh_targets source WHERE source.entity_id = ?
		AND NOT EXISTS (SELECT 1 FROM metadata_provider_refresh_targets destination
		WHERE destination.provider_id = source.provider_id AND destination.entity_id = ?)`),
		destinationID, sourceID, destinationID)
	if err != nil {
		return fmt.Errorf("move merged provider refresh targets: %w", err)
	}
	if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM metadata_provider_refresh_targets
		WHERE entity_id = ?`), sourceID); err != nil {
		return fmt.Errorf("remove merged provider refresh targets: %w", err)
	}
	return nil
}

func (database *Database) mergeCatalogRelationshipAuthority(ctx context.Context, tx *sql.Tx, destinationID, sourceID string) error {
	for _, table := range []struct{ name, columns, key string }{
		{"metadata_provider_relationship_ownership", "provider_id,target_kind,target_id,entity_id,active,created_at",
			"destination.provider_id=source.provider_id AND destination.target_kind=source.target_kind AND destination.target_id=source.target_id"},
		{"catalog_manual_relationship_authority", "target_kind,target_id,entity_id,updated_at",
			"destination.target_kind=source.target_kind AND destination.target_id=source.target_id"},
	} {
		selectColumns := strings.Replace(table.columns, "entity_id,", "?,", 1)
		query := `INSERT INTO ` + table.name + ` (` + table.columns + `) SELECT ` + selectColumns +
			` FROM ` + table.name + ` source WHERE source.entity_id = ? AND NOT EXISTS
			(SELECT 1 FROM ` + table.name + ` destination WHERE destination.entity_id = ? AND ` + table.key + `)`
		if _, err := tx.ExecContext(ctx, database.bind(query), destinationID, sourceID, destinationID); err != nil {
			return fmt.Errorf("move merged %s: %w", table.name, err)
		}
		if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM `+table.name+` WHERE entity_id = ?`), sourceID); err != nil {
			return fmt.Errorf("remove merged %s source: %w", table.name, err)
		}
	}
	return nil
}

func (database *Database) mergeMetadataOverrides(ctx context.Context, tx *sql.Tx, destinationID, sourceID, reason string) error {
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT field_name FROM metadata_overrides
		WHERE entity_id = ? AND active_key = 'active'`), destinationID)
	if err != nil {
		return fmt.Errorf("list destination metadata overrides: %w", err)
	}
	activeFields := []string{}
	for rows.Next() {
		var field string
		if err := rows.Scan(&field); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan destination metadata override: %w", err)
		}
		activeFields = append(activeFields, field)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close destination metadata overrides: %w", err)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate destination metadata overrides: %w", err)
	}
	clearedAt, clearedBy := formatTime(time.Now().UTC()), "merge:"+strings.TrimSpace(reason)
	for _, field := range activeFields {
		if _, err := tx.ExecContext(ctx, database.bind(`UPDATE metadata_overrides SET active_key = NULL,
			cleared_at = ?, cleared_by = ? WHERE entity_id = ? AND field_name = ? AND active_key = 'active'`),
			clearedAt, clearedBy, sourceID, field); err != nil {
			return fmt.Errorf("resolve merged metadata override conflict: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, database.bind(`UPDATE metadata_overrides SET entity_id = ? WHERE entity_id = ?`),
		destinationID, sourceID); err != nil {
		return fmt.Errorf("move merged metadata overrides: %w", err)
	}
	return nil
}

func (database *Database) isCatalogAncestor(ctx context.Context, tx *sql.Tx, ancestorID, descendantID string) (bool, error) {
	current := descendantID
	for depth := 0; current != "" && depth < 10_000; depth++ {
		var parent sql.NullString
		if err := tx.QueryRowContext(ctx, database.bind(`SELECT parent_id FROM catalog_entities WHERE id = ?`), current).Scan(&parent); err != nil {
			return false, fmt.Errorf("inspect catalog merge hierarchy: %w", err)
		}
		if !parent.Valid {
			return false, nil
		}
		if parent.String == ancestorID {
			return true, nil
		}
		current = parent.String
	}
	if current != "" {
		return false, ErrCatalogHierarchyCycle
	}
	return false, nil
}

func (database *Database) mergeSceneEntityRelationships(ctx context.Context, tx *sql.Tx, destinationID, sourceID string) error {
	// One statement, in scene order, so its rows (and the content category queue rows its trigger
	// upserts) are taken in the order every other writer takes them.
	if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO scene_entity_relationships (scene_id, entity_id, position)
		SELECT source.scene_id, ?, 0 FROM scene_entity_relationships source
		WHERE source.entity_id = ? AND NOT EXISTS (SELECT 1 FROM scene_entity_relationships kept
			WHERE kept.scene_id = source.scene_id AND kept.entity_id = ?)
		ORDER BY source.scene_id`), destinationID, sourceID, destinationID); err != nil {
		return fmt.Errorf("move merged scene relationships: %w", err)
	}
	_, err := tx.ExecContext(ctx, database.bind(`DELETE FROM scene_entity_relationships WHERE entity_id = ?`), sourceID)
	return err
}

func (database *Database) mergeGroupScenes(ctx context.Context, tx *sql.Tx, destinationID, sourceID string) error {
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT scene_id FROM group_scene_memberships
		WHERE group_id IN (?, ?) ORDER BY CASE WHEN group_id = ? THEN 0 ELSE 1 END, position`), destinationID, sourceID, destinationID)
	if err != nil {
		return err
	}
	var ordered []string
	seen := map[string]struct{}{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return err
		}
		if _, exists := seen[id]; !exists {
			seen[id] = struct{}{}
			ordered = append(ordered, id)
		}
	}
	_ = rows.Close()
	if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM group_scene_memberships WHERE group_id IN (?, ?)`), destinationID, sourceID); err != nil {
		return err
	}
	for position, sceneID := range ordered {
		if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO group_scene_memberships (group_id, scene_id, position) VALUES (?, ?, ?)`), destinationID, sceneID, position); err != nil {
			return err
		}
	}
	return nil
}

func (database *Database) mergeMarkerTags(ctx context.Context, tx *sql.Tx, destinationID, sourceID string) error {
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT marker_id FROM marker_tags WHERE tag_id = ?`), sourceID)
	if err != nil {
		return err
	}
	var markerIDs []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return err
		}
		markerIDs = append(markerIDs, id)
	}
	_ = rows.Close()
	for _, markerID := range markerIDs {
		var count int
		_ = tx.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM marker_tags WHERE marker_id = ? AND tag_id = ?`), markerID, destinationID).Scan(&count)
		if count == 0 {
			if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO marker_tags (marker_id, tag_id) VALUES (?, ?)`), markerID, destinationID); err != nil {
				return err
			}
		}
	}
	_, err = tx.ExecContext(ctx, database.bind(`DELETE FROM marker_tags WHERE tag_id = ?`), sourceID)
	return err
}

func (database *Database) GetSceneMarker(ctx context.Context, id string) (SceneMarker, error) {
	marker, err := scanSceneMarker(database.sql.QueryRowContext(ctx, database.bind(`SELECT id, scene_id, title,
		title_language, start_ms, end_ms, created_at, updated_at FROM scene_markers WHERE id = ?`), id))
	if err != nil {
		return SceneMarker{}, err
	}
	marker.Tags, err = database.listCatalogEntitiesQuery(ctx, `SELECT entity.id, entity.library_id, entity.kind,
		entity.name, entity.description, entity.parent_id, entity.created_at, entity.updated_at
		FROM marker_tags marker_tag JOIN catalog_entities entity ON entity.id = marker_tag.tag_id
		WHERE marker_tag.marker_id = ? ORDER BY entity.name_key, entity.id LIMIT ?`, id, markerTagLimit)
	if err != nil {
		return SceneMarker{}, fmt.Errorf("list scene marker tags: %w", err)
	}
	artwork, err := database.loadArtworkStatesWith(ctx, database.sql, ArtworkTargetMarker, []string{id})
	if err != nil {
		return SceneMarker{}, err
	}
	marker.Artwork = artwork[id]
	markers := []SceneMarker{marker}
	if err := database.hydrateSceneMarkerEditionTimingsWith(ctx, database.sql, markers); err != nil {
		return SceneMarker{}, err
	}
	marker = markers[0]
	return marker, nil
}

func scanSceneMarker(row rowScanner) (SceneMarker, error) {
	var marker SceneMarker
	var end sql.NullInt64
	var language sql.NullString
	var created, updated string
	if err := row.Scan(&marker.ID, &marker.SceneID, &marker.Title, &language, &marker.StartMS, &end, &created, &updated); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return SceneMarker{}, ErrSceneMarkerNotFound
		}
		return SceneMarker{}, fmt.Errorf("scan scene marker: %w", err)
	}
	if end.Valid {
		marker.EndMS = &end.Int64
	}
	marker.TitleLanguage = language.String
	var err error
	if marker.CreatedAt, err = parseTime(created); err != nil {
		return SceneMarker{}, fmt.Errorf("parse scene marker created time: %w", err)
	}
	if marker.UpdatedAt, err = parseTime(updated); err != nil {
		return SceneMarker{}, fmt.Errorf("parse scene marker updated time: %w", err)
	}
	marker.Tags = []CatalogEntity{}
	return marker, nil
}

type catalogQueryRunner interface {
	queryContextRunner
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

type queryContextRunner interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func (database *Database) loadSceneMarkersTx(ctx context.Context, tx *sql.Tx, ids []string) ([]SceneMarker, error) {
	arguments := make([]any, len(ids))
	for index, id := range ids {
		arguments[index] = id
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT id, scene_id, title, title_language, start_ms, end_ms,
		created_at, updated_at FROM scene_markers WHERE id IN (`+placeholders+`)`), arguments...)
	if err != nil {
		return nil, fmt.Errorf("load bulk scene markers: %w", err)
	}
	byID := make(map[string]SceneMarker, len(ids))
	for rows.Next() {
		marker, scanErr := scanSceneMarker(rows)
		if scanErr != nil {
			_ = rows.Close()
			return nil, scanErr
		}
		byID[marker.ID] = marker
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("iterate bulk scene markers: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close bulk scene markers: %w", err)
	}
	markers := make([]SceneMarker, len(ids))
	for index, id := range ids {
		marker, ok := byID[id]
		if !ok {
			return nil, ErrSceneMarkerNotFound
		}
		markers[index] = marker
	}
	if err := database.hydrateSceneMarkerTagsWith(ctx, tx, markers); err != nil {
		return nil, err
	}
	if err := database.hydrateSceneMarkerArtworkWith(ctx, tx, markers); err != nil {
		return nil, err
	}
	if err := database.hydrateSceneMarkerEditionTimingsWith(ctx, tx, markers); err != nil {
		return nil, err
	}
	return markers, nil
}

func (database *Database) replaceSceneMarkerEditionTimingsTx(ctx context.Context, tx *sql.Tx, markerID,
	sceneID string, timings []SceneMarkerEditionTiming) error {
	if len(timings) > 200 {
		return ErrSceneMarkerInvalid
	}
	seen := make(map[string]bool, len(timings))
	for _, timing := range timings {
		if timing.EditionID == "" || seen[timing.EditionID] || timing.StartMS < 0 ||
			(timing.EndMS != nil && *timing.EndMS <= timing.StartMS) {
			return ErrSceneMarkerInvalid
		}
		seen[timing.EditionID] = true
		var durationMS int64
		err := tx.QueryRowContext(ctx, database.bind(`SELECT COALESCE(MIN(NULLIF(rendition.duration_ms,0)),0)
			FROM editions edition LEFT JOIN presentations presentation ON presentation.edition_id=edition.id
			LEFT JOIN renditions rendition ON rendition.presentation_id=presentation.id
			WHERE edition.id=? AND edition.scene_id=? GROUP BY edition.id`), timing.EditionID, sceneID).
			Scan(&durationMS)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrSceneMarkerInvalid
			}
			return fmt.Errorf("read edition playable duration: %w", err)
		}
		if durationMS < 1 || timing.StartMS >= durationMS || (timing.EndMS != nil && *timing.EndMS > durationMS) {
			return ErrSceneMarkerInvalid
		}
	}
	if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM scene_marker_edition_timings WHERE marker_id=?`), markerID); err != nil {
		return fmt.Errorf("clear scene marker edition timings: %w", err)
	}
	for _, timing := range timings {
		if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO scene_marker_edition_timings
			(marker_id,edition_id,start_ms,end_ms) VALUES (?,?,?,?)`), markerID, timing.EditionID,
			timing.StartMS, timing.EndMS); err != nil {
			return fmt.Errorf("store scene marker edition timing: %w", err)
		}
	}
	return nil
}

func (database *Database) hydrateSceneMarkerEditionTimingsWith(ctx context.Context, runner queryContextRunner,
	markers []SceneMarker) error {
	if len(markers) == 0 {
		return nil
	}
	byID := make(map[string]*SceneMarker, len(markers))
	arguments := make([]any, len(markers))
	for index := range markers {
		markers[index].EditionTimings = []SceneMarkerEditionTiming{}
		byID[markers[index].ID] = &markers[index]
		arguments[index] = markers[index].ID
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(markers)), ",")
	rows, err := runner.QueryContext(ctx, database.bind(`SELECT marker_id,edition_id,start_ms,end_ms
		FROM scene_marker_edition_timings WHERE marker_id IN (`+placeholders+`)
		ORDER BY marker_id,edition_id`), arguments...)
	if err != nil {
		return fmt.Errorf("list scene marker edition timings: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var markerID string
		var timing SceneMarkerEditionTiming
		var end sql.NullInt64
		if err := rows.Scan(&markerID, &timing.EditionID, &timing.StartMS, &end); err != nil {
			return fmt.Errorf("scan scene marker edition timing: %w", err)
		}
		if end.Valid {
			timing.EndMS = &end.Int64
		}
		if marker := byID[markerID]; marker != nil {
			marker.EditionTimings = append(marker.EditionTimings, timing)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate scene marker edition timings: %w", err)
	}
	return nil
}

func (database *Database) hydrateSceneMarkerArtworkWith(ctx context.Context, runner queryContextRunner,
	markers []SceneMarker) error {
	ids := make([]string, len(markers))
	for index := range markers {
		ids[index] = markers[index].ID
	}
	artwork, err := database.loadArtworkStatesWith(ctx, runner, ArtworkTargetMarker, ids)
	if err != nil {
		return err
	}
	for index := range markers {
		markers[index].Artwork = artwork[markers[index].ID]
	}
	return nil
}

func (database *Database) hydrateSceneMarkerTags(ctx context.Context, markers []SceneMarker) error {
	return database.hydrateSceneMarkerTagsWith(ctx, database.sql, markers)
}

func (database *Database) hydrateSceneMarkerTagsWith(ctx context.Context, runner queryContextRunner, markers []SceneMarker) error {
	if len(markers) == 0 {
		return nil
	}
	arguments := make([]any, len(markers))
	markerIndex := make(map[string]int, len(markers))
	for index := range markers {
		arguments[index] = markers[index].ID
		markerIndex[markers[index].ID] = index
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(markers)), ",")
	rows, err := runner.QueryContext(ctx, database.bind(`SELECT marker_tag.marker_id, entity.id,
		entity.library_id, entity.kind, entity.name, entity.description, entity.parent_id, entity.created_at,
		entity.updated_at FROM marker_tags marker_tag JOIN catalog_entities entity ON entity.id = marker_tag.tag_id
		WHERE marker_tag.marker_id IN (`+placeholders+`) ORDER BY marker_tag.marker_id, entity.name_key, entity.id`), arguments...)
	if err != nil {
		return fmt.Errorf("list scene marker tags: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var markerID string
		var entity CatalogEntity
		var parent sql.NullString
		var created, updated string
		if err := rows.Scan(&markerID, &entity.ID, &entity.LibraryID, &entity.Kind, &entity.Name,
			&entity.Description, &parent, &created, &updated); err != nil {
			return fmt.Errorf("scan scene marker tag: %w", err)
		}
		if parent.Valid {
			entity.ParentID = &parent.String
		}
		if entity.CreatedAt, err = parseTime(created); err != nil {
			return fmt.Errorf("parse scene marker tag created time: %w", err)
		}
		if entity.UpdatedAt, err = parseTime(updated); err != nil {
			return fmt.Errorf("parse scene marker tag updated time: %w", err)
		}
		if index, ok := markerIndex[markerID]; ok {
			if len(markers[index].Tags) < markerTagLimit {
				markers[index].Tags = append(markers[index].Tags, entity)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate scene marker tags: %w", err)
	}
	return nil
}

func (database *Database) insertCatalogEntityAlias(ctx context.Context, tx *sql.Tx, entityID string, params CreateCatalogEntityAliasParams, now time.Time) error {
	if strings.TrimSpace(params.Namespace) == "" || len(params.Namespace) > 120 || strings.TrimSpace(params.ExternalID) == "" || len(params.ExternalID) > 191 {
		return ErrCatalogEntityInvalid
	}
	var libraryID string
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT library_id FROM catalog_entities WHERE id = ?`), entityID).Scan(&libraryID); err != nil {
		return fmt.Errorf("find catalog entity alias library: %w", err)
	}
	var existing int
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM catalog_entity_aliases
		WHERE library_id = ? AND namespace = ? AND external_id = ?`), libraryID, strings.TrimSpace(params.Namespace),
		strings.TrimSpace(params.ExternalID)).Scan(&existing); err != nil {
		return fmt.Errorf("check catalog entity alias: %w", err)
	}
	if existing > 0 {
		return ErrCatalogRelationshipInvalid
	}
	if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO catalog_entity_aliases
		(library_id, namespace, external_id, entity_id, created_at) VALUES (?, ?, ?, ?, ?)`), libraryID,
		strings.TrimSpace(params.Namespace), strings.TrimSpace(params.ExternalID), entityID, formatTime(now)); err != nil {
		return fmt.Errorf("create catalog entity alias: %w", err)
	}
	return nil
}

func (database *Database) insertMetadataClaim(ctx context.Context, tx *sql.Tx, entityID string, params CreateMetadataClaimParams, now time.Time) error {
	if strings.TrimSpace(params.Field) == "" || len(params.Field) > 80 || strings.TrimSpace(params.Provider) == "" ||
		len(params.Provider) > 120 || len(params.ProviderVersion) > 80 || params.Confidence < 0 || params.Confidence > 1 ||
		!json.Valid(params.ValueJSON) || !json.Valid(params.EvidenceJSON) {
		return ErrCatalogEntityInvalid
	}
	id, err := newUUID()
	if err != nil {
		return err
	}
	observed := params.ObservedAt.UTC()
	if observed.IsZero() {
		observed = now
	}
	if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO relational_metadata_claims
		(id, entity_id, field_name, value_json, provider, provider_version, evidence_json, confidence,
		authority, observed_at, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`), id, entityID,
		strings.TrimSpace(params.Field), string(params.ValueJSON), strings.TrimSpace(params.Provider),
		strings.TrimSpace(params.ProviderVersion), string(params.EvidenceJSON), params.Confidence,
		params.Authority, formatTime(observed), formatTime(now)); err != nil {
		return fmt.Errorf("create relational metadata claim: %w", err)
	}
	return database.recordClaimAKAKeysTx(ctx, tx, id, strings.TrimSpace(params.Field), string(params.ValueJSON))
}

// GetCatalogEntity reads an entity's own row, without its artwork, counts or
// relations. A merged identity is not found.
func (database *Database) GetCatalogEntity(ctx context.Context, id string) (CatalogEntity, error) {
	return database.getCatalogEntity(ctx, id)
}

// GetCatalogEntityWithAliases reads what a metadata lookup asks about: an
// entity's own row and its external identities.
func (database *Database) GetCatalogEntityWithAliases(ctx context.Context, id string) (CatalogEntity, []CatalogEntityAlias, error) {
	entity, err := database.getCatalogEntity(ctx, id)
	if err != nil {
		return CatalogEntity{}, nil, err
	}
	aliases, err := database.listCatalogEntityAliases(ctx, id)
	return entity, aliases, err
}

func (database *Database) getCatalogEntity(ctx context.Context, id string) (CatalogEntity, error) {
	return database.getCatalogEntityWith(ctx, database.sql, id)
}

func (database *Database) getCatalogEntityWith(ctx context.Context, runner catalogQueryRunner, id string) (CatalogEntity, error) {
	row := runner.QueryRowContext(ctx, database.bind(`SELECT id, library_id, kind, name, description,
		parent_id, created_at, updated_at FROM catalog_entities WHERE id = ?`), id)
	return scanCatalogEntity(row)
}

func (database *Database) getCatalogEntityTx(ctx context.Context, tx *sql.Tx, id string) (CatalogEntity, error) {
	return database.getCatalogEntityWith(ctx, tx, id)
}

func scanCatalogEntity(row rowScanner) (CatalogEntity, error) {
	var entity CatalogEntity
	var parent sql.NullString
	var created, updated string
	if err := row.Scan(&entity.ID, &entity.LibraryID, &entity.Kind, &entity.Name, &entity.Description,
		&parent, &created, &updated); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return CatalogEntity{}, ErrCatalogEntityNotFound
		}
		return CatalogEntity{}, fmt.Errorf("scan catalog entity: %w", err)
	}
	if parent.Valid {
		entity.ParentID = &parent.String
	}
	var err error
	if entity.CreatedAt, err = parseTime(created); err != nil {
		return CatalogEntity{}, fmt.Errorf("parse catalog entity created time: %w", err)
	}
	if entity.UpdatedAt, err = parseTime(updated); err != nil {
		return CatalogEntity{}, fmt.Errorf("parse catalog entity updated time: %w", err)
	}
	return entity, nil
}

func (database *Database) listCatalogEntitiesQuery(ctx context.Context, query string, args ...any) ([]CatalogEntity, error) {
	return database.listCatalogEntitiesQueryWith(ctx, database.sql, query, args...)
}

func (database *Database) listCatalogEntitiesQueryWith(ctx context.Context, runner queryContextRunner, query string, args ...any) ([]CatalogEntity, error) {
	rows, err := runner.QueryContext(ctx, database.bind(query), args...)
	if err != nil {
		return nil, fmt.Errorf("list catalog entities: %w", err)
	}
	defer rows.Close()
	entities := []CatalogEntity{}
	for rows.Next() {
		entity, scanErr := scanCatalogEntity(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		entities = append(entities, entity)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate catalog entities: %w", err)
	}
	return entities, nil
}

func (database *Database) listScenesQuery(ctx context.Context, runner queryContextRunner, query string, args ...any) ([]Scene, error) {
	rows, err := runner.QueryContext(ctx, database.bind(query), args...)
	if err != nil {
		return nil, fmt.Errorf("list related scenes: %w", err)
	}
	defer rows.Close()
	scenes := []Scene{}
	for rows.Next() {
		var scene Scene
		var created, updated string
		if err := rows.Scan(&scene.ID, &scene.LibraryID, &scene.Title, &created, &updated); err != nil {
			return nil, err
		}
		if scene.CreatedAt, err = parseTime(created); err != nil {
			return nil, fmt.Errorf("parse related scene created time: %w", err)
		}
		if scene.UpdatedAt, err = parseTime(updated); err != nil {
			return nil, fmt.Errorf("parse related scene updated time: %w", err)
		}
		scenes = append(scenes, scene)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate related scenes: %w", err)
	}
	return scenes, nil
}

func (database *Database) listCatalogEntityAliases(ctx context.Context, entityID string) ([]CatalogEntityAlias, error) {
	return database.listCatalogEntityAliasesWith(ctx, database.sql, entityID)
}

func (database *Database) listCatalogEntityAliasesWith(ctx context.Context, runner queryContextRunner, entityID string) ([]CatalogEntityAlias, error) {
	rows, err := runner.QueryContext(ctx, database.bind(`SELECT namespace, external_id, entity_id,
		created_at, retired_into FROM catalog_entity_aliases WHERE entity_id = ? ORDER BY namespace, external_id LIMIT ?`), entityID, catalogGraphLimit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	aliases := []CatalogEntityAlias{}
	for rows.Next() {
		var alias CatalogEntityAlias
		var created string
		if err := rows.Scan(&alias.Namespace, &alias.ExternalID, &alias.EntityID, &created, &alias.RetiredInto); err != nil {
			return nil, err
		}
		if alias.CreatedAt, err = parseTime(created); err != nil {
			return nil, fmt.Errorf("parse catalog entity alias created time: %w", err)
		}
		aliases = append(aliases, alias)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate catalog entity aliases: %w", err)
	}
	return aliases, nil
}

// listMetadataClaims returns the entity graph's claims with their status. Its
// ORDER BY is display ordering for the graph, not claim precedence; Claim
// Resolution (claim_resolution.go) owns precedence, status and the override
// projection.
func (database *Database) listMetadataClaims(ctx context.Context, runner queryContextRunner, entityID string) ([]MetadataClaim, error) {
	claims, err := database.listEntityClaims(ctx, runner, "entity graph", `c.entity_id = ?`, []any{entityID},
		`c.field_name, c.authority DESC, c.observed_at, c.id`, catalogGraphLimit)
	if err != nil {
		return nil, err
	}
	return database.projectActiveEntityOverrides(ctx, runner, entityID, claims, catalogGraphLimit)
}

func (database *Database) rejectHierarchyCycle(ctx context.Context, tx *sql.Tx, entityID, parentID string) error {
	seen := map[string]struct{}{entityID: {}}
	current := parentID
	for depth := 0; current != "" && depth < 10_000; depth++ {
		if _, exists := seen[current]; exists {
			return ErrCatalogHierarchyCycle
		}
		seen[current] = struct{}{}
		var parent sql.NullString
		err := tx.QueryRowContext(ctx, database.bind(`SELECT parent_id FROM catalog_entities WHERE id = ?`), current).Scan(&parent)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrCatalogRelationshipInvalid
			}
			return fmt.Errorf("inspect catalog hierarchy: %w", err)
		}
		current = parent.String
	}
	if current != "" {
		return ErrCatalogHierarchyCycle
	}
	return nil
}

func validateCatalogEntityParams(params CreateCatalogEntityParams) error {
	if strings.TrimSpace(params.LibraryID) == "" || !validCatalogEntityKind(params.Kind) ||
		strings.TrimSpace(params.Name) == "" || len(strings.TrimSpace(params.Name)) > 240 || len(params.Description) > 16_384 {
		return ErrCatalogEntityInvalid
	}
	if params.ParentID != "" && !supportsHierarchy(params.Kind) {
		return ErrCatalogRelationshipInvalid
	}
	return nil
}

func validCatalogEntityKind(kind CatalogEntityKind) bool {
	return kind == CatalogEntityPerformer || kind == CatalogEntityStudio || kind == CatalogEntityTag || kind == CatalogEntityGroup
}

func supportsHierarchy(kind CatalogEntityKind) bool {
	return kind == CatalogEntityStudio || kind == CatalogEntityTag
}

func stringPointerOrNil(value string) *string {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	value = strings.TrimSpace(value)
	return &value
}

func hasDuplicateStrings(values []string) bool {
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		if _, exists := seen[value]; exists {
			return true
		}
		seen[value] = struct{}{}
	}
	return false
}

// changedRelationshipIDs lists the entities in exactly one of before and
// after: the links a replacement added or removed.
func changedRelationshipIDs(before, after []string) []string {
	inBefore := make(map[string]bool, len(before))
	for _, id := range before {
		inBefore[id] = true
	}
	inAfter := make(map[string]bool, len(after))
	changed := []string{}
	for _, id := range after {
		inAfter[id] = true
		if !inBefore[id] {
			changed = append(changed, id)
		}
	}
	for _, id := range before {
		if !inAfter[id] {
			changed = append(changed, id)
		}
	}
	return changed
}

// directoryRead runs a directory read in a read-only transaction without JIT. The video filter
// joins correlated resolved-field checks whose estimated cost, over a large kind, crosses the
// default JIT thresholds although each check is an index probe: PostgreSQL then spent longer
// compiling the query than running it (about 520 ms against 260 ms at 26k performers). Every
// Velvet session already starts with JIT off (postgresconn's startup parameter); the SET LOCAL
// stays for a connection pooler that drops startup parameters, which would leave this read at
// the server's default.
func (database *Database) directoryRead(ctx context.Context, read func(*sql.Tx) error) error {
	tx, err := database.sql.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return fmt.Errorf("begin catalog entity directory read: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SET LOCAL jit = off`); err != nil {
		return fmt.Errorf("configure catalog entity directory read: %w", err)
	}
	// A library's entity rows are read on every Home and browse, so a running server holds them
	// in shared buffers, and a random heap read costs about what a sequential one does. At the
	// default random_page_cost (4) PostgreSQL reads a whole kind's order by a sequential scan and a
	// sort, and a sort of 26k names under a glibc collation took about 50 ms; walking the name or
	// created-at index took about 6 ms, for every category and video choice.
	if _, err := tx.ExecContext(ctx, `SET LOCAL random_page_cost = 1.1`); err != nil {
		return fmt.Errorf("configure catalog entity directory read: %w", err)
	}
	if err := read(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// directoryOrderQuery is the statement a whole-order read runs: the directory's order, selecting
// only directoryOrderColumns.
func (database *Database) directoryOrderQuery(libraryID string, kind CatalogEntityKind, filters EntityDirectoryFilters) (string, []any, error) {
	query, _, arguments, _, err := database.entityDirectorySQLSelecting(libraryID, kind, filters, directoryOrderColumns)
	return query, arguments, err
}

// entityClaimIDsTx lists an entity's metadata claim IDs.
func entityClaimIDsTx(ctx context.Context, tx *sql.Tx, database *Database, entityID string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT id FROM relational_metadata_claims WHERE entity_id = ?
		ORDER BY id`), entityID)
	if err != nil {
		return nil, fmt.Errorf("list merged claims: %w", err)
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// directorySearchSQL is a directory search's condition and its arguments, with the name pattern
// (LOWER(name) LIKE, as before) the rank column reuses. The condition matches a name,
// or, from aliasSearchMinimumLength characters, an entity of idColumn with an alias claim's or an
// active alias override's match key containing the query's match key, so case, quote and dash
// styles fold as the name match key folds them.
func directorySearchSQL(idColumn, query string) (condition string, arguments []any, namePattern string) {
	escape := strings.NewReplacer("!", "!!", "%", "!%", "_", "!_")
	query = strings.TrimSpace(query)
	namePattern = "%" + escape.Replace(strings.ToLower(query)) + "%"
	if !searchesAliases(query) {
		return `LOWER(name) LIKE ? ESCAPE '!'`, []any{namePattern}, namePattern
	}
	aliasPattern := "%" + escape.Replace(searchMatchKey(query)) + "%"
	return `(LOWER(name) LIKE ? ESCAPE '!' OR ` + idColumn + ` IN (` + aliasMatchSQL + `))`,
		[]any{namePattern, aliasPattern, aliasPattern}, namePattern
}

// aliasSearchMinimumLength is the fewest characters of a query's match key that search aliases.
// Each matching alias key costs a claim lookup: on a large library (303,000 alias keys),
// three characters match at most about 1,300 performers in 30 to 55 ms, two match 6,000 in 100 ms
// or more, and one 14,000 in 600 ms, past the directory read's budget. Shorter queries match names
// only, as every search did before aliases were searchable.
const aliasSearchMinimumLength = 3

// searchesAliases reports whether a query is long enough to search aliases.
func searchesAliases(query string) bool {
	return utf8.RuneCountInString(searchMatchKey(query)) >= aliasSearchMinimumLength
}

// fillMatchedAliases sets MatchedAlias on the page's alias matches.
func (database *Database) fillMatchedAliases(ctx context.Context, entities []CatalogEntity, indexes []int, query string) error {
	if len(indexes) == 0 || !searchesAliases(query) {
		return nil
	}
	ids := make([]string, 0, len(indexes))
	for _, index := range indexes {
		ids = append(ids, entities[index].ID)
	}
	matched, err := database.matchedAliases(ctx, ids, query, "contains")
	if err != nil {
		return err
	}
	for _, index := range indexes {
		entities[index].MatchedAlias = matched[entities[index].ID]
	}
	return nil
}

// aliasKeyMatches reports whether an alias's match key matches the query's in a search mode
// (contains, prefix or equals, catalog search's modes).
func aliasKeyMatches(aliasKey, queryKey, mode string) bool {
	switch mode {
	case "prefix":
		return strings.HasPrefix(aliasKey, queryKey)
	case "equals":
		return aliasKey == queryKey
	default:
		return strings.Contains(aliasKey, queryKey)
	}
}

// searchMatchKey is a query's match key, or its lower case when it has none.
func searchMatchKey(query string) string {
	if key := namekey.Key(query); key != "" {
		return key
	}
	return strings.ToLower(strings.TrimSpace(query))
}

// matchedAliases returns, for each entity, the alias that matches the query in mode: of its
// active alias overrides and alias claims whose match key matches, the first in byte order, so the
// answer is the same on every database.
func (database *Database) matchedAliases(ctx context.Context, entityIDs []string, query, mode string) (map[string]string, error) {
	matched := map[string]string{}
	if len(entityIDs) == 0 {
		return matched, nil
	}
	key := searchMatchKey(query)
	ids := make([]any, 0, len(entityIDs))
	for _, id := range entityIDs {
		ids = append(ids, id)
	}
	placeholders := placeholderList(len(ids))
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT entity_id, value_json FROM metadata_overrides
		WHERE field_name = 'aliases' AND active_key = 'active' AND entity_id IN (`+placeholders+`)
		UNION ALL SELECT entity_id, value_json FROM relational_metadata_claims
		WHERE field_name = 'aliases' AND entity_id IN (`+placeholders+`)`), append(append([]any{}, ids...), ids...)...)
	if err != nil {
		return nil, fmt.Errorf("read matched aliases: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var entityID, value string
		if err := rows.Scan(&entityID, &value); err != nil {
			return nil, err
		}
		for _, alias := range decodeAKAs(value) {
			alias = strings.TrimSpace(alias)
			if alias == "" || !aliasKeyMatches(namekey.Key(alias), key, mode) {
				continue
			}
			if current, found := matched[entityID]; !found || alias < current {
				matched[entityID] = alias
			}
		}
	}
	return matched, rows.Err()
}

// aliasMatchSQL selects the entities with an alias claim or active alias override whose match key
// matches pattern (a LIKE pattern over match keys).
const aliasMatchSQL = `SELECT claim.entity_id FROM metadata_claim_match_keys keyed
	JOIN relational_metadata_claims claim ON claim.id = keyed.claim_id WHERE keyed.match_key LIKE ? ESCAPE '!'
	UNION SELECT override.entity_id FROM metadata_override_match_keys keyed
	JOIN metadata_overrides override ON override.id = keyed.override_id
	WHERE override.active_key = 'active' AND keyed.match_key LIKE ? ESCAPE '!'`
