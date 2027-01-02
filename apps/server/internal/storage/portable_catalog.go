package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/langtag"
	"github.com/Velvet-Project/velvet-server/internal/namekey"
)

const (
	PortableCatalogFormat        = "velvet-portable-catalog"
	PortableCatalogVersion       = 3
	portableCatalogLegacyVersion = 1
	portableCatalogFoldVersion   = 3
)

var (
	ErrPortableCatalogVersion  = errors.New("unsupported portable catalog version")
	ErrPortableCatalogChecksum = errors.New("portable catalog checksum mismatch")
	ErrPortableCatalogConflict = errors.New("portable catalog conflict")
	// ErrPortableCatalogPartlyPresent is an import of which some titles or entries were imported
	// before: it can only repeat an earlier one in full, not add to it. Nothing is written.
	ErrPortableCatalogPartlyPresent = errors.New("portable catalog was partly imported before")
	ErrPortableBlobNotFound         = errors.New("portable catalog blob not found")
)

type PortableCatalogManifest struct {
	Format   string `json:"format"`
	Version  int    `json:"version"`
	Checksum string `json:"checksum"`
}

type PortableCatalogBlob struct {
	ID        string `json:"id"`
	SHA256    string `json:"sha256"`
	SizeBytes int64  `json:"sizeBytes"`
}

func (database *Database) GetPortableBlobReference(ctx context.Context, blobID string) (PortableCatalogBlob, error) {
	var blob PortableCatalogBlob
	if err := database.sql.QueryRowContext(ctx, database.bind(`SELECT id, sha256, size_bytes FROM media_blobs WHERE id = ?`),
		strings.TrimSpace(blobID)).Scan(&blob.ID, &blob.SHA256, &blob.SizeBytes); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return PortableCatalogBlob{}, ErrPortableBlobNotFound
		}
		return PortableCatalogBlob{}, fmt.Errorf("read portable blob reference: %w", err)
	}
	return blob, nil
}

func FinalizePortableCatalog(snapshot PortableCatalogSnapshot) (PortableCatalogSnapshot, error) {
	snapshot.Manifest = PortableCatalogManifest{Format: PortableCatalogFormat, Version: PortableCatalogVersion}
	sortPortableCatalog(&snapshot)
	checksum, err := portableCatalogChecksum(snapshot)
	if err != nil {
		return PortableCatalogSnapshot{}, err
	}
	snapshot.Manifest.Checksum = checksum
	return snapshot, nil
}

type PortableCatalogSource struct {
	ID   string            `json:"id"`
	Name string            `json:"name"`
	Kind LibrarySourceKind `json:"kind"`
}

type PortableCatalogLocation struct {
	BlobSHA256   string `json:"blobSha256"`
	SourceID     string `json:"sourceId"`
	RelativePath string `json:"relativePath"`
}

type PortableCatalogScene struct {
	Scene    Scene           `json:"scene"`
	Editions []EditionGraph  `json:"editions"`
	Aliases  []ExternalAlias `json:"aliases"`
}

type PortableCatalogEntity struct {
	Entity  CatalogEntity        `json:"entity"`
	Aliases []CatalogEntityAlias `json:"aliases"`
	Claims  []MetadataClaim      `json:"claims"`
}

type PortableCatalogRelationship struct {
	SceneID  string `json:"sceneId"`
	EntityID string `json:"entityId"`
	Position int64  `json:"position"`
	// The destination uses the provider with this key when one exists.
	SourceProviderKey string `json:"sourceProviderKey,omitempty"`
	NoLongerReturned  bool   `json:"noLongerReturned,omitempty"`
	Manual            bool   `json:"manual,omitempty"`
}

// PortableRelationshipRemoval is a scene link an operator removed by hand,
// which no provider adds again.
type PortableRelationshipRemoval struct {
	SceneID  string `json:"sceneId"`
	EntityID string `json:"entityId"`
}

type PortableGroupMembership struct {
	GroupID  string `json:"groupId"`
	SceneID  string `json:"sceneId"`
	Position int64  `json:"position"`
}

type PortableCatalogMarker struct {
	Marker SceneMarker `json:"marker"`
}

type PortableDedupeDecision struct {
	Candidate DedupeCandidate       `json:"candidate"`
	Events    []DedupeDecisionEvent `json:"events"`
}

type PortableCatalogUserReference struct {
	Namespace    string          `json:"namespace"`
	SubjectKey   string          `json:"subjectKey"`
	TargetKind   string          `json:"targetKind"`
	TargetID     string          `json:"targetId"`
	Reference    string          `json:"reference"`
	MetadataJSON json.RawMessage `json:"metadata"`
}

type PortableGeneratedAssetReference struct {
	ID               string          `json:"id"`
	BlobSHA256       string          `json:"blobSha256"`
	Type             string          `json:"type"`
	ParametersJSON   json.RawMessage `json:"parameters"`
	GeneratorVersion string          `json:"generatorVersion"`
	Status           string          `json:"status"`
}

type PortableCatalogSnapshot struct {
	Manifest         PortableCatalogManifest           `json:"manifest"`
	Blobs            []PortableCatalogBlob             `json:"blobs"`
	Sources          []PortableCatalogSource           `json:"sources"`
	Locations        []PortableCatalogLocation         `json:"locations"`
	Scenes           []PortableCatalogScene            `json:"scenes"`
	Entities         []PortableCatalogEntity           `json:"entities"`
	Relationships    []PortableCatalogRelationship     `json:"relationships"`
	GroupMemberships []PortableGroupMembership         `json:"groupMemberships"`
	Markers          []PortableCatalogMarker           `json:"markers"`
	DedupeDecisions  []PortableDedupeDecision          `json:"dedupeDecisions"`
	Images           ImageGallerySnapshot              `json:"images"`
	UserReferences   []PortableCatalogUserReference    `json:"userReferences"`
	GeneratedAssets  []PortableGeneratedAssetReference `json:"generatedAssets"`

	// RelationshipRemovals are the scene links an operator removed by hand.
	// It is omitted when empty, so snapshots written before link
	// provenance keep their checksum.
	RelationshipRemovals []PortableRelationshipRemoval `json:"relationshipRemovals,omitempty"`
	PerformerFolds       *portablePerformerFolds       `json:"performerFolds,omitempty"`
}

type PortableCatalogImportOptions struct {
	DryRun      bool              `json:"dryRun"`
	SourceRemap map[string]string `json:"sourceRemap,omitempty"`
	PathRemap   map[string]string `json:"pathRemap,omitempty"`
	// EnrollSceneDiscovery is for Stash imports only. A Stash export has no
	// discovery state to keep, so each imported scene is enrolled for a
	// one-shot discovery search with every enabled, outbound SceneDiscovery
	// provider in the library whose alias it lacks. A Velvet portable import
	// leaves it off and keeps the source's discovery state.
	EnrollSceneDiscovery bool `json:"-"`
}

type PortableCatalogImportConflict struct {
	Kind, ID, Reason string
}

type PortableCatalogImportResult struct {
	Applied             bool                            `json:"applied"`
	Resumed             bool                            `json:"resumed"`
	SceneCount          int                             `json:"sceneCount"`
	EntityCount         int                             `json:"entityCount"`
	ImageCount          int                             `json:"imageCount"`
	GalleryCount        int                             `json:"galleryCount"`
	Conflicts           []PortableCatalogImportConflict `json:"conflicts"`
	MissingBlobSHA256   []string                        `json:"missingBlobSha256"`
	ResolvedLocations   int                             `json:"resolvedLocations"`
	MetadataLookupCount int                             `json:"metadataLookupCount"`
}

func (database *Database) ExportPortableCatalog(ctx context.Context, libraryID string) (PortableCatalogSnapshot, error) {
	if _, err := database.GetLibrary(ctx, strings.TrimSpace(libraryID)); err != nil {
		return PortableCatalogSnapshot{}, err
	}
	snapshot := PortableCatalogSnapshot{
		Manifest:         PortableCatalogManifest{Format: PortableCatalogFormat, Version: PortableCatalogVersion},
		Blobs:            []PortableCatalogBlob{},
		Sources:          []PortableCatalogSource{},
		Locations:        []PortableCatalogLocation{},
		Scenes:           []PortableCatalogScene{},
		Entities:         []PortableCatalogEntity{},
		Relationships:    []PortableCatalogRelationship{},
		GroupMemberships: []PortableGroupMembership{},
		Markers:          []PortableCatalogMarker{},
		DedupeDecisions:  []PortableDedupeDecision{},
		UserReferences:   []PortableCatalogUserReference{},
		GeneratedAssets:  []PortableGeneratedAssetReference{},
	}

	if err := database.exportPortableScenes(ctx, libraryID, &snapshot); err != nil {
		return PortableCatalogSnapshot{}, err
	}
	if err := database.exportPortableLocations(ctx, libraryID, &snapshot); err != nil {
		return PortableCatalogSnapshot{}, err
	}
	if err := database.exportPortableEntities(ctx, libraryID, &snapshot); err != nil {
		return PortableCatalogSnapshot{}, err
	}
	var err error
	snapshot.PerformerFolds, err = database.exportPortablePerformerFolds(ctx, libraryID)
	if err != nil {
		return PortableCatalogSnapshot{}, fmt.Errorf("export performer folds: %w", err)
	}
	if err := database.exportPortableDedupe(ctx, libraryID, &snapshot); err != nil {
		return PortableCatalogSnapshot{}, err
	}
	images, err := database.ExportImageGalleryCatalog(ctx, libraryID)
	if err != nil {
		return PortableCatalogSnapshot{}, err
	}
	snapshot.Images = images
	if err := database.exportPortableGeneratedAssets(ctx, libraryID, &snapshot); err != nil {
		return PortableCatalogSnapshot{}, err
	}
	return FinalizePortableCatalog(snapshot)
}

func VerifyPortableCatalog(snapshot PortableCatalogSnapshot) error {
	manifest := snapshot.Manifest
	if manifest.Format != PortableCatalogFormat ||
		(manifest.Version < portableCatalogLegacyVersion || manifest.Version > PortableCatalogVersion) {
		return fmt.Errorf("%w: %s version %d", ErrPortableCatalogVersion, manifest.Format, manifest.Version)
	}
	if manifest.Version < portableCatalogFoldVersion && snapshot.PerformerFolds != nil {
		return fmt.Errorf("%w: performerFolds requires version %d or later", ErrPortableCatalogVersion, portableCatalogFoldVersion)
	}
	expected, err := portableCatalogChecksum(snapshot)
	if err != nil {
		return err
	}
	if !strings.EqualFold(expected, strings.TrimSpace(snapshot.Manifest.Checksum)) {
		return ErrPortableCatalogChecksum
	}
	return nil
}

func portableCatalogChecksum(snapshot PortableCatalogSnapshot) (string, error) {
	snapshot.Manifest.Checksum = ""
	sortPortableCatalog(&snapshot)
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		return "", fmt.Errorf("encode portable catalog checksum input: %w", err)
	}
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:]), nil
}

func sortPortableCatalog(snapshot *PortableCatalogSnapshot) {
	sort.Slice(snapshot.Blobs, func(i, j int) bool { return snapshot.Blobs[i].ID < snapshot.Blobs[j].ID })
	sort.Slice(snapshot.Sources, func(i, j int) bool { return snapshot.Sources[i].ID < snapshot.Sources[j].ID })
	sort.Slice(snapshot.Locations, func(i, j int) bool {
		left, right := snapshot.Locations[i], snapshot.Locations[j]
		return left.SourceID+"\x00"+left.RelativePath < right.SourceID+"\x00"+right.RelativePath
	})
	sort.Slice(snapshot.Scenes, func(i, j int) bool { return snapshot.Scenes[i].Scene.ID < snapshot.Scenes[j].Scene.ID })
	for index := range snapshot.Scenes {
		sort.Slice(snapshot.Scenes[index].Aliases, func(i, j int) bool {
			left, right := snapshot.Scenes[index].Aliases[i], snapshot.Scenes[index].Aliases[j]
			return left.Namespace+"\x00"+left.ExternalID < right.Namespace+"\x00"+right.ExternalID
		})
	}
	sort.Slice(snapshot.Entities, func(i, j int) bool { return snapshot.Entities[i].Entity.ID < snapshot.Entities[j].Entity.ID })
	for index := range snapshot.Entities {
		sort.Slice(snapshot.Entities[index].Aliases, func(i, j int) bool {
			left, right := snapshot.Entities[index].Aliases[i], snapshot.Entities[index].Aliases[j]
			return left.Namespace+"\x00"+left.ExternalID < right.Namespace+"\x00"+right.ExternalID
		})
		sort.Slice(snapshot.Entities[index].Claims, func(i, j int) bool {
			return snapshot.Entities[index].Claims[i].ID < snapshot.Entities[index].Claims[j].ID
		})
	}
	sort.Slice(snapshot.Relationships, func(i, j int) bool {
		left, right := snapshot.Relationships[i], snapshot.Relationships[j]
		return left.SceneID+"\x00"+left.EntityID < right.SceneID+"\x00"+right.EntityID
	})
	sort.Slice(snapshot.RelationshipRemovals, func(i, j int) bool {
		left, right := snapshot.RelationshipRemovals[i], snapshot.RelationshipRemovals[j]
		return left.SceneID+"\x00"+left.EntityID < right.SceneID+"\x00"+right.EntityID
	})
	sort.Slice(snapshot.GroupMemberships, func(i, j int) bool {
		left, right := snapshot.GroupMemberships[i], snapshot.GroupMemberships[j]
		if left.GroupID == right.GroupID {
			if left.Position == right.Position {
				return left.SceneID < right.SceneID
			}
			return left.Position < right.Position
		}
		return left.GroupID < right.GroupID
	})
	sort.Slice(snapshot.Markers, func(i, j int) bool { return snapshot.Markers[i].Marker.ID < snapshot.Markers[j].Marker.ID })
	sort.Slice(snapshot.DedupeDecisions, func(i, j int) bool {
		return snapshot.DedupeDecisions[i].Candidate.ID < snapshot.DedupeDecisions[j].Candidate.ID
	})
	for index := range snapshot.DedupeDecisions {
		sort.Slice(snapshot.DedupeDecisions[index].Candidate.Evidence, func(i, j int) bool {
			return snapshot.DedupeDecisions[index].Candidate.Evidence[i].ID < snapshot.DedupeDecisions[index].Candidate.Evidence[j].ID
		})
		sort.Slice(snapshot.DedupeDecisions[index].Events, func(i, j int) bool {
			return snapshot.DedupeDecisions[index].Events[i].ID < snapshot.DedupeDecisions[index].Events[j].ID
		})
	}
	sort.Slice(snapshot.GeneratedAssets, func(i, j int) bool { return snapshot.GeneratedAssets[i].ID < snapshot.GeneratedAssets[j].ID })
}

func (database *Database) exportPortableScenes(ctx context.Context, libraryID string, snapshot *PortableCatalogSnapshot) error {
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT id FROM scenes s WHERE library_id = ?
		AND NOT EXISTS (SELECT 1 FROM scene_identity_merges m WHERE m.source_scene_id=s.id)
		ORDER BY id`), libraryID)
	if err != nil {
		return fmt.Errorf("list portable scenes: %w", err)
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan portable scene id: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close portable scene rows: %w", err)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate portable scene ids: %w", err)
	}
	blobs := map[string]PortableCatalogBlob{}
	for _, id := range ids {
		graph, err := database.GetCanonicalSceneGraph(ctx, id)
		if err != nil {
			return err
		}
		portableEditions := graph.Editions
		for editionIndex := range portableEditions {
			for presentationIndex := range portableEditions[editionIndex].Presentations {
				for renditionIndex := range portableEditions[editionIndex].Presentations[presentationIndex].Renditions {
					rendition := &portableEditions[editionIndex].Presentations[presentationIndex].Renditions[renditionIndex]
					blobs[rendition.Rendition.BlobID] = PortableCatalogBlob{ID: rendition.Rendition.BlobID,
						SHA256: rendition.Availability.SHA256, SizeBytes: rendition.Availability.SizeBytes}
					rendition.Availability.AvailableLocations = []AvailableLocation{}
				}
			}
		}
		snapshot.Scenes = append(snapshot.Scenes, PortableCatalogScene{Scene: graph.Scene, Editions: portableEditions, Aliases: graph.Aliases})
	}
	for _, blob := range blobs {
		snapshot.Blobs = append(snapshot.Blobs, blob)
	}
	return nil
}

func (database *Database) exportPortableLocations(ctx context.Context, libraryID string, snapshot *PortableCatalogSnapshot) error {
	sources, err := database.ListLibrarySources(ctx)
	if err != nil {
		return fmt.Errorf("list portable sources: %w", err)
	}
	for _, source := range sources {
		if source.LibraryID != libraryID {
			continue
		}
		snapshot.Sources = append(snapshot.Sources, PortableCatalogSource{ID: source.ID, Name: source.Name, Kind: source.Kind})
	}
	locations, err := database.ListFileLocations(ctx, libraryID)
	if err != nil {
		return fmt.Errorf("list portable file references: %w", err)
	}
	for _, location := range locations {
		var sha string
		if err := database.sql.QueryRowContext(ctx, database.bind(`SELECT sha256 FROM media_blobs WHERE id = ?`),
			location.BlobID).Scan(&sha); err != nil {
			return fmt.Errorf("resolve portable file blob: %w", err)
		}
		snapshot.Locations = append(snapshot.Locations, PortableCatalogLocation{BlobSHA256: sha,
			SourceID: location.SourceID, RelativePath: location.RelativePath})
	}
	return nil
}

func (database *Database) exportPortableEntities(ctx context.Context, libraryID string, snapshot *PortableCatalogSnapshot) error {
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT id FROM catalog_entities WHERE library_id = ? ORDER BY id`), libraryID)
	if err != nil {
		return fmt.Errorf("list portable entities: %w", err)
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan portable entity id: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close portable entity rows: %w", err)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate portable entity ids: %w", err)
	}
	for _, id := range ids {
		graph, err := database.GetCatalogEntityGraph(ctx, id)
		if err != nil {
			return err
		}
		snapshot.Entities = append(snapshot.Entities, PortableCatalogEntity{Entity: graph.Entity, Aliases: graph.Aliases, Claims: graph.Claims})
	}
	relations, err := database.sql.QueryContext(ctx, database.bind(`SELECT relationship.scene_id, relationship.entity_id,
		relationship.position, COALESCE((SELECT provider.provider_key FROM metadata_provider_relationship_ownership owner
			JOIN metadata_providers provider ON provider.id=owner.provider_id WHERE owner.target_kind=?
			AND owner.target_id=relationship.scene_id AND owner.entity_id=relationship.entity_id
			ORDER BY owner.created_at LIMIT 1),''),
		COALESCE((SELECT owner.active FROM metadata_provider_relationship_ownership owner WHERE owner.target_kind=?
			AND owner.target_id=relationship.scene_id AND owner.entity_id=relationship.entity_id
			ORDER BY owner.created_at LIMIT 1),?),
		EXISTS (SELECT 1 FROM catalog_manual_relationship_authority manual WHERE manual.target_kind=?
			AND manual.target_id=relationship.scene_id AND manual.entity_id=relationship.entity_id)
		FROM scene_entity_relationships relationship
		JOIN scenes scene ON scene.id = relationship.scene_id WHERE scene.library_id = ?
		AND NOT EXISTS (SELECT 1 FROM scene_identity_merges m WHERE m.source_scene_id=scene.id)
		ORDER BY relationship.scene_id, relationship.position, relationship.entity_id`), sceneLinkTarget,
		sceneLinkTarget, true, sceneLinkTarget, libraryID)
	if err != nil {
		return fmt.Errorf("list portable relationships: %w", err)
	}
	defer relations.Close()
	for relations.Next() {
		var relation PortableCatalogRelationship
		var active bool
		if err := relations.Scan(&relation.SceneID, &relation.EntityID, &relation.Position, &relation.SourceProviderKey,
			&active, &relation.Manual); err != nil {
			return fmt.Errorf("scan portable relationship: %w", err)
		}
		relation.NoLongerReturned = relation.SourceProviderKey != "" && !active
		snapshot.Relationships = append(snapshot.Relationships, relation)
	}
	if err := relations.Err(); err != nil {
		return fmt.Errorf("iterate portable relationships: %w", err)
	}
	removals, err := database.sql.QueryContext(ctx, database.bind(`SELECT removal.target_id, removal.entity_id
		FROM catalog_manual_relationship_rejections removal JOIN scenes scene ON scene.id=removal.target_id
		JOIN catalog_entities entity ON entity.id=removal.entity_id
		WHERE removal.extension_id=? AND removal.target_kind=? AND scene.library_id=?
		AND NOT EXISTS (SELECT 1 FROM scene_identity_merges m WHERE m.source_scene_id=scene.id)
		ORDER BY removal.target_id, removal.entity_id`), sceneLinkEveryProvider, sceneLinkTarget, libraryID)
	if err != nil {
		return fmt.Errorf("list portable relationship removals: %w", err)
	}
	defer removals.Close()
	for removals.Next() {
		var removal PortableRelationshipRemoval
		if err := removals.Scan(&removal.SceneID, &removal.EntityID); err != nil {
			return fmt.Errorf("scan portable relationship removal: %w", err)
		}
		snapshot.RelationshipRemovals = append(snapshot.RelationshipRemovals, removal)
	}
	if err := removals.Err(); err != nil {
		return fmt.Errorf("iterate portable relationship removals: %w", err)
	}
	groups, err := database.sql.QueryContext(ctx, database.bind(`SELECT membership.group_id, membership.scene_id,
		membership.position FROM group_scene_memberships membership JOIN catalog_entities entity
		ON entity.id = membership.group_id WHERE entity.library_id = ?
		AND NOT EXISTS (SELECT 1 FROM scene_identity_merges m WHERE m.source_scene_id=membership.scene_id)
		ORDER BY membership.group_id,
		membership.position, membership.scene_id`), libraryID)
	if err != nil {
		return fmt.Errorf("list portable group memberships: %w", err)
	}
	defer groups.Close()
	for groups.Next() {
		var membership PortableGroupMembership
		if err := groups.Scan(&membership.GroupID, &membership.SceneID, &membership.Position); err != nil {
			return fmt.Errorf("scan portable group membership: %w", err)
		}
		snapshot.GroupMemberships = append(snapshot.GroupMemberships, membership)
	}
	if err := groups.Err(); err != nil {
		return fmt.Errorf("iterate portable group memberships: %w", err)
	}
	markers, err := database.sql.QueryContext(ctx, database.bind(`SELECT marker.id FROM scene_markers marker
		JOIN scenes scene ON scene.id = marker.scene_id WHERE scene.library_id = ?
		AND NOT EXISTS (SELECT 1 FROM scene_identity_merges m WHERE m.source_scene_id=scene.id)
		ORDER BY marker.id`), libraryID)
	if err != nil {
		return fmt.Errorf("list portable markers: %w", err)
	}
	markerIDs := []string{}
	for markers.Next() {
		var markerID string
		if err := markers.Scan(&markerID); err != nil {
			_ = markers.Close()
			return fmt.Errorf("scan portable marker id: %w", err)
		}
		markerIDs = append(markerIDs, markerID)
	}
	if err := markers.Close(); err != nil {
		return fmt.Errorf("close portable markers: %w", err)
	}
	if err := markers.Err(); err != nil {
		return fmt.Errorf("iterate portable markers: %w", err)
	}
	for _, markerID := range markerIDs {
		marker, err := database.GetSceneMarker(ctx, markerID)
		if err != nil {
			return err
		}
		snapshot.Markers = append(snapshot.Markers, PortableCatalogMarker{Marker: marker})
	}
	return nil
}

func (database *Database) exportPortableDedupe(ctx context.Context, libraryID string, snapshot *PortableCatalogSnapshot) error {
	params := ListDedupeCandidatesParams{LibraryID: libraryID, Limit: 20}
	for {
		page, err := database.ListDedupeCandidatesPage(ctx, params)
		if err != nil {
			return fmt.Errorf("list portable dedupe decisions: %w", err)
		}
		for _, candidate := range page.Items {
			events, err := database.ListDedupeDecisionEvents(ctx, candidate.ID, 200)
			if err != nil {
				return fmt.Errorf("list portable dedupe decision events: %w", err)
			}
			snapshot.DedupeDecisions = append(snapshot.DedupeDecisions, PortableDedupeDecision{Candidate: candidate, Events: events})
		}
		if !page.HasMore {
			break
		}
		last := page.Items[len(page.Items)-1]
		params.HasCursor, params.AfterUpdatedUnixNano, params.AfterID = true, last.UpdatedUnixNano, last.ID
	}
	return nil
}

func (database *Database) exportPortableGeneratedAssets(ctx context.Context, libraryID string, snapshot *PortableCatalogSnapshot) error {
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT asset.id, blob.sha256, asset.asset_type,
		asset.parameters_json, asset.generator_version, asset.status FROM generated_assets asset
		JOIN media_blobs blob ON blob.id = asset.blob_id WHERE asset.library_id = ? ORDER BY asset.id`), libraryID)
	if err != nil {
		return fmt.Errorf("list portable generated asset references: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var reference PortableGeneratedAssetReference
		var parameters string
		if err := rows.Scan(&reference.ID, &reference.BlobSHA256, &reference.Type, &parameters,
			&reference.GeneratorVersion, &reference.Status); err != nil {
			return fmt.Errorf("scan portable generated asset reference: %w", err)
		}
		reference.ParametersJSON = json.RawMessage(parameters)
		snapshot.GeneratedAssets = append(snapshot.GeneratedAssets, reference)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate portable generated asset references: %w", err)
	}
	return nil
}

func (database *Database) ImportPortableCatalog(ctx context.Context, libraryID string, snapshot PortableCatalogSnapshot,
	options PortableCatalogImportOptions) (PortableCatalogImportResult, error) {
	result := PortableCatalogImportResult{SceneCount: len(snapshot.Scenes), EntityCount: len(snapshot.Entities),
		ImageCount: len(snapshot.Images.Images), GalleryCount: len(snapshot.Images.Galleries),
		Conflicts: []PortableCatalogImportConflict{}, MissingBlobSHA256: []string{}}
	if err := VerifyPortableCatalog(snapshot); err != nil {
		return result, err
	}
	if _, err := database.GetLibrary(ctx, strings.TrimSpace(libraryID)); err != nil {
		return result, err
	}
	resolvedLocations, locationConflicts, err := database.previewPortableLocationRemap(ctx, libraryID, snapshot, options)
	if err != nil {
		return result, err
	}
	result.ResolvedLocations = resolvedLocations
	conflicts, existing, err := database.previewPortableCatalogImport(ctx, libraryID, snapshot)
	if err != nil {
		return result, err
	}
	// A restored performer holds at most one StashDB person.
	conflicts = append(conflicts, portablePerformerStashConflicts(snapshot)...)
	conflicts = append(conflicts, portablePerformerFoldConflicts(snapshot)...)
	result.Conflicts = append(locationConflicts, conflicts...)
	result.Resumed = existing > 0 && existing == len(snapshot.Scenes)+len(snapshot.Entities) && len(conflicts) == 0
	if len(conflicts) != 0 && existing > 0 {
		return result, fmt.Errorf("%w: %w: %d conflict(s)", ErrPortableCatalogConflict, ErrPortableCatalogPartlyPresent, len(conflicts))
	}
	if len(conflicts) != 0 {
		return result, fmt.Errorf("%w: %d conflict(s)", ErrPortableCatalogConflict, len(conflicts))
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return result, fmt.Errorf("begin portable catalog import: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if snapshot.PerformerFolds != nil && !options.DryRun && !result.Resumed {
		if err := database.lockLibraryIdentitiesTx(ctx, tx, libraryID); err != nil {
			return result, err
		}
	}
	if err := database.validatePortableHierarchyTx(ctx, tx, libraryID, snapshot.Entities); err != nil {
		return result, err
	}
	if options.DryRun {
		return result, nil
	}
	if result.Resumed {
		// Release the validation transaction before resuming the separately owned image import.
		if err := tx.Rollback(); err != nil {
			return result, fmt.Errorf("close portable hierarchy validation: %w", err)
		}
		if snapshot.Images.Version != 0 {
			if err := database.ImportImageGalleryCatalog(ctx, libraryID, snapshot.Images); err != nil {
				return result, fmt.Errorf("resume portable image catalog: %w", err)
			}
		}
		if options.EnrollSceneDiscovery {
			// A Stash import interrupted before its enrollment finishes it now;
			// scenes already enrolled are not counted again.
			tx, err := database.sql.BeginTx(ctx, nil)
			if err != nil {
				return result, fmt.Errorf("begin resumed import discovery: %w", err)
			}
			defer func() { _ = tx.Rollback() }()
			if result.MetadataLookupCount, err = database.enrollImportedSceneDiscoveryTx(ctx, tx, libraryID,
				snapshot.Scenes); err != nil {
				return result, err
			}
			if err := tx.Commit(); err != nil {
				return result, fmt.Errorf("commit resumed import discovery: %w", err)
			}
		}
		return result, nil
	}
	if existing > 0 {
		// Inserting would fail on the first one that is here.
		return result, fmt.Errorf("%w: %d of %d", ErrPortableCatalogPartlyPresent, existing, len(snapshot.Scenes)+len(snapshot.Entities))
	}
	// A Velvet portable import keeps the source's discovery state: imported
	// scenes carry the provider aliases they were exported with and are
	// enrolled for no discovery search. Only a Stash import, which has no
	// discovery state, enrolls its unidentified scenes.
	if err := database.importPortableCore(ctx, tx, libraryID, snapshot, &result); err != nil {
		return result, err
	}
	if err := database.importPortablePerformerFoldsTx(ctx, tx, libraryID, snapshot); err != nil {
		return result, err
	}
	if options.EnrollSceneDiscovery {
		if result.MetadataLookupCount, err = database.enrollImportedSceneDiscoveryTx(ctx, tx, libraryID,
			snapshot.Scenes); err != nil {
			return result, err
		}
	}
	if err := database.enqueueCatalogChangedTx(ctx, tx, "catalog.portable-import",
		json.RawMessage(`{"operation":"import"}`)); err != nil {
		return result, fmt.Errorf("enqueue portable catalog import event: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return result, fmt.Errorf("commit portable catalog import: %w", err)
	}
	if snapshot.Images.Version != 0 {
		if err := database.ImportImageGalleryCatalog(ctx, libraryID, snapshot.Images); err != nil {
			return result, fmt.Errorf("import portable image catalog: %w", err)
		}
	}
	result.Applied = true
	return result, nil
}

// Validate the complete proposed graph before writing any core rows. Portable identities
// are remapped into the destination library; parents outside the snapshot retain their
// stored library and kind. Cache resolved depths so shared ancestry is checked once.
func (database *Database) validatePortableHierarchyTx(ctx context.Context, tx *sql.Tx, libraryID string,
	entities []PortableCatalogEntity) error {
	type hierarchyNode struct {
		kind     CatalogEntityKind
		parentID string
	}
	nodes := make(map[string]hierarchyNode, len(entities))
	for _, portable := range entities {
		entity := portable.Entity
		if entity.ID == "" || !validCatalogEntityKind(entity.Kind) {
			return ErrCatalogEntityInvalid
		}
		node := hierarchyNode{kind: entity.Kind}
		if entity.ParentID != nil {
			node.parentID = *entity.ParentID
			if node.parentID == "" {
				return ErrCatalogRelationshipInvalid
			}
		}
		nodes[entity.ID] = node
	}
	load := func(id string) (hierarchyNode, error) {
		if node, exists := nodes[id]; exists {
			return node, nil
		}
		var node hierarchyNode
		var foundLibrary string
		err := tx.QueryRowContext(ctx, database.bind(`SELECT library_id, kind, COALESCE(parent_id, '')
			FROM catalog_entities WHERE id = ?`), id).Scan(&foundLibrary, &node.kind, &node.parentID)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && foundLibrary != libraryID) {
			return node, ErrCatalogRelationshipInvalid
		}
		if err != nil {
			return node, fmt.Errorf("inspect portable hierarchy: %w", err)
		}
		nodes[id] = node
		return node, nil
	}
	depths := make(map[string]int, len(entities))
	for _, portable := range entities {
		path := []string{}
		seen := map[string]bool{}
		current := portable.Entity.ID
		depth := -1 // A root has zero ancestors.
		for current != "" {
			if known, exists := depths[current]; exists {
				depth = known
				break
			}
			if seen[current] || len(path) > 10_000 {
				return ErrCatalogHierarchyCycle
			}
			seen[current] = true
			path = append(path, current)
			node, err := load(current)
			if err != nil {
				return err
			}
			if node.parentID != "" {
				if !supportsHierarchy(node.kind) {
					return ErrCatalogRelationshipInvalid
				}
				parent, err := load(node.parentID)
				if err != nil {
					return err
				}
				if parent.kind != node.kind {
					return ErrCatalogRelationshipInvalid
				}
			}
			current = node.parentID
		}
		for index := len(path) - 1; index >= 0; index-- {
			depth++
			if depth > 10_000 {
				return ErrCatalogHierarchyCycle
			}
			depths[path[index]] = depth
		}
	}
	return nil
}

// enrollImportedSceneDiscoveryTx enrolls each imported scene for a one-shot
// discovery search with every enabled, outbound provider in the library that
// declares SceneDiscovery, whatever its key, unless the scene already carries
// that provider's alias: its key's namespaces, or the stash-box namespace of
// its endpoint host that a Stash export's stash_ids import as. The aliases
// are read from storage in the transaction, not from the snapshot, so a
// resumed import skips a scene a finished search has since identified. It
// returns the number of new enrollments; scenes already enrolled are not
// counted.
func (database *Database) enrollImportedSceneDiscoveryTx(ctx context.Context, tx *sql.Tx, libraryID string,
	scenes []PortableCatalogScene) (int, error) {
	discovers, discoveryArguments := metadataCapabilitySQL("p", func(capabilities MetadataProviderCapabilities) bool {
		return capabilities.SceneDiscovery
	})
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT p.id,p.provider_key,p.endpoint,`+filmProviderSQL("p")+` FROM metadata_providers p
		WHERE p.library_id=? AND p.enabled=? AND p.outbound_enabled=? AND `+discovers+` ORDER BY p.provider_key,p.id`),
		append([]any{libraryID, true, true}, discoveryArguments...)...)
	if err != nil {
		return 0, fmt.Errorf("list imported scene discovery providers: %w", err)
	}
	type discoveryProvider struct {
		filmOnly   bool
		id         string
		namespaces []string
	}
	providers := []discoveryProvider{}
	for rows.Next() {
		var id, key, endpoint string
		var filmOnly bool
		if err := rows.Scan(&id, &key, &endpoint, &filmOnly); err != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("scan imported scene discovery provider: %w", err)
		}
		provider := discoveryProvider{filmOnly: filmOnly, id: id, namespaces: metadataDiscoveryAliasNamespaces(key)}
		if namespace := StashBoxEndpointNamespace(endpoint, "scene"); namespace != "" &&
			!slices.Contains(provider.namespaces, namespace) {
			provider.namespaces = append(provider.namespaces, namespace)
		}
		providers = append(providers, provider)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, fmt.Errorf("iterate imported scene discovery providers: %w", err)
	}
	if err := rows.Close(); err != nil {
		return 0, fmt.Errorf("close imported scene discovery providers: %w", err)
	}
	now := formatTime(time.Now().UTC())
	enrolled := 0
	for _, scene := range scenes {
		for _, provider := range providers {
			if provider.filmOnly {
				err := database.requireFilmTx(ctx, tx, scene.Scene.ID)
				if errors.Is(err, ErrMetadataClaimInvalid) {
					continue
				}
				if err != nil {
					return 0, err
				}
			}
			arguments := []any{provider.id, libraryID, scene.Scene.ID, now, now, scene.Scene.ID}
			for _, namespace := range provider.namespaces {
				arguments = append(arguments, namespace)
			}
			result, err := tx.ExecContext(ctx, database.bind(`INSERT INTO metadata_provider_refresh_targets
				(provider_id,library_id,entity_id,next_refresh_at,updated_at,purpose) SELECT ?,?,?,?,?,'discovery'
				WHERE NOT EXISTS (SELECT 1 FROM scene_external_aliases a WHERE a.scene_id=? AND a.namespace IN (`+
				sqlPlaceholders(len(provider.namespaces))+`))
				ON CONFLICT (provider_id,entity_id) DO NOTHING`), arguments...)
			if err != nil {
				return 0, fmt.Errorf("enroll imported scene discovery: %w", err)
			}
			if changed, err := result.RowsAffected(); err == nil && changed == 1 {
				enrolled++
			}
		}
	}
	return enrolled, nil
}

func (database *Database) previewPortableLocationRemap(ctx context.Context, libraryID string,
	snapshot PortableCatalogSnapshot, options PortableCatalogImportOptions) (int, []PortableCatalogImportConflict, error) {
	resolved := 0
	conflicts := []PortableCatalogImportConflict{}
	for _, location := range snapshot.Locations {
		targetSourceID := strings.TrimSpace(options.SourceRemap[location.SourceID])
		if targetSourceID == "" {
			continue
		}
		var sourceLibrary string
		if err := database.sql.QueryRowContext(ctx, database.bind(`SELECT membership.library_id
			FROM library_source_memberships membership WHERE membership.source_id = ?`), targetSourceID).Scan(&sourceLibrary); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				conflicts = append(conflicts, PortableCatalogImportConflict{Kind: "source", ID: location.SourceID,
					Reason: "source remap target does not exist"})
				continue
			}
			return 0, nil, fmt.Errorf("validate portable source remap: %w", err)
		}
		if sourceLibrary != libraryID {
			conflicts = append(conflicts, PortableCatalogImportConflict{Kind: "source", ID: location.SourceID,
				Reason: "source remap target belongs to another library"})
			continue
		}
		mappedPath := remapPortablePath(location.RelativePath, options.PathRemap)
		var count int
		if err := database.sql.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM file_locations location
			JOIN media_blobs blob ON blob.id = location.blob_id WHERE location.source_id = ? AND location.relative_path = ?
			AND blob.sha256 = ? AND location.available = ?`), targetSourceID, mappedPath,
			strings.ToLower(location.BlobSHA256), true).Scan(&count); err != nil {
			return 0, nil, fmt.Errorf("resolve portable source path remap: %w", err)
		}
		if count > 0 {
			resolved++
		}
	}
	return resolved, conflicts, nil
}

func remapPortablePath(relativePath string, mappings map[string]string) string {
	bestSource, bestTarget := "", ""
	for source, target := range mappings {
		source = strings.Trim(strings.ReplaceAll(source, "\\", "/"), "/")
		if source != "" && (relativePath == source || strings.HasPrefix(relativePath, source+"/")) && len(source) > len(bestSource) {
			bestSource, bestTarget = source, strings.Trim(strings.ReplaceAll(target, "\\", "/"), "/")
		}
	}
	if bestSource == "" {
		return relativePath
	}
	suffix := strings.TrimPrefix(relativePath, bestSource)
	return strings.Trim(strings.TrimSuffix(bestTarget, "/")+"/"+strings.TrimPrefix(suffix, "/"), "/")
}

func (database *Database) previewPortableCatalogImport(ctx context.Context, libraryID string,
	snapshot PortableCatalogSnapshot) ([]PortableCatalogImportConflict, int, error) {
	conflicts := []PortableCatalogImportConflict{}
	existing := 0
	for _, portable := range snapshot.Scenes {
		var foundLibrary, title string
		err := database.sql.QueryRowContext(ctx, database.bind(`SELECT library_id, title FROM scenes WHERE id = ?`), portable.Scene.ID).
			Scan(&foundLibrary, &title)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, 0, fmt.Errorf("check portable scene conflict: %w", err)
		}
		existing++
		if foundLibrary != libraryID || title != portable.Scene.Title {
			conflicts = append(conflicts, PortableCatalogImportConflict{Kind: "scene", ID: portable.Scene.ID, Reason: "stable ID already has different content"})
		}
	}
	for _, portable := range snapshot.Entities {
		var foundLibrary, name string
		err := database.sql.QueryRowContext(ctx, database.bind(`SELECT library_id, name FROM catalog_entities WHERE id = ?`), portable.Entity.ID).
			Scan(&foundLibrary, &name)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, 0, fmt.Errorf("check portable entity conflict: %w", err)
		}
		existing++
		if foundLibrary != libraryID || name != portable.Entity.Name {
			conflicts = append(conflicts, PortableCatalogImportConflict{Kind: "entity", ID: portable.Entity.ID, Reason: "stable ID already has different content"})
		}
	}
	return conflicts, existing, nil
}

func (database *Database) importPortableCore(ctx context.Context, tx *sql.Tx, libraryID string,
	snapshot PortableCatalogSnapshot, result *PortableCatalogImportResult) error {
	blobIDs := map[string]string{}
	now := formatTime(time.Now().UTC())
	for _, blob := range snapshot.Blobs {
		var existingID string
		err := tx.QueryRowContext(ctx, database.bind(`SELECT id FROM media_blobs WHERE sha256 = ?`), blob.SHA256).Scan(&existingID)
		if err == nil {
			blobIDs[blob.ID] = existingID
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("resolve portable blob: %w", err)
		}
		if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO media_blobs (id, sha256, size_bytes, created_at)
			VALUES (?, ?, ?, ?)`), blob.ID, strings.ToLower(blob.SHA256), blob.SizeBytes, now); err != nil {
			return fmt.Errorf("import portable blob reference: %w", err)
		}
		blobIDs[blob.ID] = blob.ID
		result.MissingBlobSHA256 = append(result.MissingBlobSHA256, blob.SHA256)
	}
	for _, portable := range snapshot.Scenes {
		if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO scenes (id, library_id, title, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?)`), portable.Scene.ID, libraryID, portable.Scene.Title,
			formatTime(portable.Scene.CreatedAt), formatTime(portable.Scene.UpdatedAt)); err != nil {
			return fmt.Errorf("import portable scene: %w", err)
		}
		for _, edition := range portable.Editions {
			if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO editions (id, scene_id, position, name, created_at)
				VALUES (?, ?, ?, ?, ?)`), edition.Edition.ID, portable.Scene.ID, edition.Edition.Position,
				edition.Edition.Name, formatTime(edition.Edition.CreatedAt)); err != nil {
				return fmt.Errorf("import portable edition: %w", err)
			}
			for _, presentation := range edition.Presentations {
				value := presentation.Presentation
				if strings.EqualFold(strings.TrimSpace(value.LensProfile), "mkx200") {
					value.Projection = "fisheye_200"
					value.HorizontalFOV = 200
					value.VerticalFOV = 200
				}
				renderingJSON, err := encodePresentationRendering(CreatePresentationParams{
					Projection: value.Projection, StereoLayout: value.StereoLayout, EyeOrder: value.EyeOrder,
					HorizontalFOV: value.HorizontalFOV, VerticalFOV: value.VerticalFOV,
					LensProfile: value.LensProfile, Rendering: value.Rendering,
				})
				if err != nil {
					return fmt.Errorf("encode portable presentation rendering metadata: %w", err)
				}
				if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO presentations (id, edition_id, position, kind,
					projection, horizontal_fov, vertical_fov, stereo_layout, eye_order, lens_profile, rendering_metadata_json, flat_view_mode, created_at)
					VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`), value.ID, edition.Edition.ID, value.Position, value.Kind,
					value.Projection, value.HorizontalFOV, value.VerticalFOV, value.StereoLayout, value.EyeOrder,
					value.LensProfile, renderingJSON, value.FlatViewMode, formatTime(value.CreatedAt)); err != nil {
					return fmt.Errorf("import portable presentation: %w", err)
				}
				for _, rendition := range presentation.Renditions {
					value := rendition.Rendition
					blobID := blobIDs[value.BlobID]
					if blobID == "" {
						return fmt.Errorf("import portable rendition: missing blob reference %s", value.BlobID)
					}
					if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO renditions (id, presentation_id, blob_id,
						position, label, container, video_codec, audio_codec, subtitle_codec, hdr_format, bit_depth,
						width, height, bitrate, duration_ms, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
						value.ID, value.PresentationID, blobID, value.Position, value.Label, value.Container, value.VideoCodec,
						value.AudioCodec, value.SubtitleCodec, value.HDRFormat, value.BitDepth, value.Width, value.Height,
						value.Bitrate, value.DurationMS, formatTime(value.CreatedAt)); err != nil {
						return fmt.Errorf("import portable rendition: %w", err)
					}
				}
			}
		}
		for _, alias := range portable.Aliases {
			if err := database.lockSceneAliasTx(ctx, tx, alias.Namespace, alias.ExternalID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO scene_external_aliases
				(library_id, namespace, external_id, scene_id, created_at) VALUES (?, ?, ?, ?, ?)`),
				libraryID, alias.Namespace, alias.ExternalID, portable.Scene.ID, formatTime(alias.CreatedAt)); err != nil {
				return fmt.Errorf("import portable scene alias: %w", err)
			}
		}
	}
	for _, portable := range snapshot.Entities {
		value := portable.Entity
		if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO catalog_entities (id, library_id, kind, name,
			name_key, match_key, content_category_tags, description, parent_id, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, NULL, ?, ?)`), value.ID,
			libraryID, value.Kind, value.Name, strings.ToLower(strings.TrimSpace(value.Name)), namekey.Key(value.Name),
			contentCategoryTags(value.Kind, value.Name), value.Description,
			formatTime(value.CreatedAt), formatTime(value.UpdatedAt)); err != nil {
			return fmt.Errorf("import portable entity: %w", err)
		}
	}
	for _, portable := range snapshot.Entities {
		value := portable.Entity
		if value.ParentID != nil {
			if _, err := tx.ExecContext(ctx, database.bind(`UPDATE catalog_entities SET parent_id = ? WHERE id = ?`),
				*value.ParentID, value.ID); err != nil {
				return fmt.Errorf("import portable entity hierarchy: %w", err)
			}
		}
		for _, alias := range portable.Aliases {
			if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO catalog_entity_aliases
				(library_id, namespace, external_id, entity_id, created_at) VALUES (?, ?, ?, ?, ?)`), libraryID,
				alias.Namespace, alias.ExternalID, value.ID, formatTime(alias.CreatedAt)); err != nil {
				return fmt.Errorf("import portable entity alias: %w", err)
			}
		}
		for _, claim := range portable.Claims {
			if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO relational_metadata_claims (id, entity_id,
				field_name, value_json, provider, provider_version, evidence_json, confidence, authority, observed_at, created_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`), claim.ID, value.ID, claim.Field, string(claim.ValueJSON),
				claim.Provider, claim.ProviderVersion, string(claim.EvidenceJSON), claim.Confidence, claim.Authority,
				formatTime(claim.ObservedAt), formatTime(claim.CreatedAt)); err != nil {
				return fmt.Errorf("import portable metadata claim: %w", err)
			}
			if err := database.recordClaimAKAKeysTx(ctx, tx, claim.ID, claim.Field, string(claim.ValueJSON)); err != nil {
				return err
			}
		}
	}
	// An import never links what an operator removed by hand: the
	// snapshot's removals, or one this server already holds.
	removed := map[[2]string]bool{}
	for _, removal := range snapshot.RelationshipRemovals {
		removed[[2]string{removal.SceneID, removal.EntityID}] = true
		if err := database.recordSceneLinkRemovalTx(ctx, tx, removal.SceneID, removal.EntityID,
			time.Now().UTC()); err != nil {
			return err
		}
	}
	providers := map[string]string{}
	for _, relationship := range snapshot.Relationships {
		if removed[[2]string{relationship.SceneID, relationship.EntityID}] {
			continue
		}
		if held, err := database.sceneLinkRemovedTx(ctx, tx, relationship.SceneID, relationship.EntityID); err != nil {
			return err
		} else if held {
			continue
		}
		if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO scene_entity_relationships
			(scene_id, entity_id, position) VALUES (?, ?, ?)`), relationship.SceneID, relationship.EntityID,
			relationship.Position); err != nil {
			return fmt.Errorf("import portable relationship: %w", err)
		}
		if relationship.Manual {
			if err := database.markSceneLinkManualTx(ctx, tx, relationship.SceneID, relationship.EntityID,
				time.Now().UTC()); err != nil {
				return err
			}
			continue
		}
		providerID, found := providers[relationship.SourceProviderKey]
		if !found && relationship.SourceProviderKey != "" {
			err := tx.QueryRowContext(ctx, database.bind(`SELECT id FROM metadata_providers WHERE library_id=?
				AND provider_key=?`), libraryID, relationship.SourceProviderKey).Scan(&providerID)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("find portable relationship provider: %w", err)
			}
			providers[relationship.SourceProviderKey] = providerID
		}
		if providerID == "" {
			// V1 has no manual flag, so a link it records with no provider at all may
			// have been added by hand: keep that authority. A link it says a provider
			// owned stays imported when that provider is not configured here, so the
			// provider can adopt it once it is.
			if snapshot.Manifest.Version == portableCatalogLegacyVersion && relationship.SourceProviderKey == "" {
				if err := database.markSceneLinkManualTx(ctx, tx, relationship.SceneID, relationship.EntityID,
					time.Now().UTC()); err != nil {
					return err
				}
			}
			continue
		}
		if err := database.recordSceneLinkProviderTx(ctx, tx, providerID, relationship.SceneID, relationship.EntityID,
			time.Now().UTC()); err != nil {
			return err
		}
		if relationship.NoLongerReturned {
			if err := database.markSceneLinkNotReturnedTx(ctx, tx, providerID, relationship.SceneID, relationship.EntityID); err != nil {
				return err
			}
		}
	}
	for _, membership := range snapshot.GroupMemberships {
		if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO group_scene_memberships
			(group_id, scene_id, position) VALUES (?, ?, ?)`), membership.GroupID, membership.SceneID,
			membership.Position); err != nil {
			return fmt.Errorf("import portable group membership: %w", err)
		}
	}
	for _, portable := range snapshot.Markers {
		marker := portable.Marker
		// An unreadable language is undetermined rather than a failed import.
		language, _ := langtag.Normalize(marker.TitleLanguage)
		if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO scene_markers
			(id, scene_id, title, title_language, start_ms, end_ms, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`),
			marker.ID, marker.SceneID, marker.Title, nullableString(language), marker.StartMS,
			nullableInt64Pointer(marker.EndMS), formatTime(marker.CreatedAt), formatTime(marker.UpdatedAt)); err != nil {
			return fmt.Errorf("import portable marker: %w", err)
		}
		for _, tag := range marker.Tags {
			if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO marker_tags (marker_id, tag_id) VALUES (?, ?)`),
				marker.ID, tag.ID); err != nil {
				return fmt.Errorf("import portable marker tag: %w", err)
			}
		}
		for _, timing := range marker.EditionTimings {
			if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO scene_marker_edition_timings
				(marker_id, edition_id, start_ms, end_ms) VALUES (?, ?, ?, ?)`), marker.ID, timing.EditionID,
				timing.StartMS, nullableInt64Pointer(timing.EndMS)); err != nil {
				return fmt.Errorf("import portable marker timing: %w", err)
			}
		}
	}
	for _, portable := range snapshot.DedupeDecisions {
		candidate := portable.Candidate
		if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO dedupe_candidates (id, library_id, left_scene_id,
			right_scene_id, suggested_relationship, score, evidence_revision, review_status, classification,
			reviewed_revision, updated_unix_nano, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
			candidate.ID, libraryID, candidate.LeftSceneID, candidate.RightSceneID, candidate.SuggestedRelationship,
			candidate.Score, candidate.EvidenceRevision, candidate.ReviewStatus, candidate.Classification,
			candidate.ReviewedRevision, candidate.UpdatedUnixNano, formatTime(candidate.CreatedAt),
			formatTime(candidate.UpdatedAt)); err != nil {
			return fmt.Errorf("import portable dedupe candidate: %w", err)
		}
		for _, evidence := range candidate.Evidence {
			if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO dedupe_evidence (id, candidate_id,
				evidence_key, kind, algorithm, algorithm_version, score, observations_json, observed_at, created_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`), evidence.ID, candidate.ID, evidence.ID, evidence.Kind,
				evidence.Algorithm, evidence.AlgorithmVersion, evidence.Score, string(evidence.ObservationsJSON),
				formatTime(evidence.ObservedAt), formatTime(evidence.CreatedAt)); err != nil {
				return fmt.Errorf("import portable dedupe evidence: %w", err)
			}
		}
		for _, event := range portable.Events {
			if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO dedupe_decision_events (id, candidate_id,
				library_id, left_scene_id, right_scene_id, decision, classification, actor, reason, evidence_revision,
				created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`), event.ID, candidate.ID, libraryID,
				event.LeftSceneID, event.RightSceneID, event.Decision, event.Classification, event.Actor, event.Reason,
				event.EvidenceRevision, formatTime(event.CreatedAt)); err != nil {
				return fmt.Errorf("import portable dedupe decision: %w", err)
			}
		}
	}
	return nil
}

func nullableInt64Pointer(value *int64) any {
	if value == nil {
		return nil
	}
	return *value
}
