package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// maximumSceneSummaryLookup bounds one ListSceneSummaries call (one rail page).
const maximumSceneSummaryLookup = 200

// SceneCardRendition describes the same rendition that supplies the browse
// summary's width and height.
type SceneCardRendition struct {
	ID           string `json:"id"`
	QualityClass string `json:"qualityClass"`
	Projection   string `json:"projection"`
}

// SceneInLibrary returns ErrSceneNotFound unless the scene exists in the library.
func (database *Database) SceneInLibrary(ctx context.Context, libraryID, sceneID string) error {
	var id string
	err := database.sql.QueryRowContext(ctx, database.bind(`SELECT id FROM scenes WHERE id = ? AND library_id = ?`),
		strings.TrimSpace(sceneID), strings.TrimSpace(libraryID)).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrSceneNotFound
	}
	if err != nil {
		return fmt.Errorf("lookup scene: %w", err)
	}
	return nil
}

// ResolveStashSceneAliases returns unambiguous older Stash scene IDs within
// the libraries the caller can read.
func (database *Database) ResolveStashSceneAliases(ctx context.Context, ids, libraryIDs []string) (map[string]string, error) {
	resolved := map[string]string{}
	if len(ids) == 0 || len(libraryIDs) == 0 {
		return resolved, nil
	}
	if err := database.scanLibraryLookup(ctx, `SELECT external_id,MIN(scene_id) FROM scene_external_aliases
		WHERE namespace='stash' AND external_id=ANY(?::varchar[]) AND library_id=ANY(?::varchar[])
		GROUP BY external_id HAVING COUNT(*)=1`, []any{ids, libraryIDs}, resolved); err != nil {
		return nil, fmt.Errorf("look up scoped Stash scene aliases: %w", err)
	}
	return resolved, nil
}

// ListSceneSummaries returns hydrated browse summaries (entities, metadata,
// projections, previews) for the requested scenes, which may span libraries.
// Scenes that no longer exist or were merged into another identity are omitted;
// callers own ordering and library checks.
func (database *Database) ListSceneSummaries(ctx context.Context, sceneIDs []string) ([]Scene, error) {
	unique := make([]any, 0, len(sceneIDs))
	seen := make(map[string]struct{}, len(sceneIDs))
	for _, id := range sceneIDs {
		id = strings.TrimSpace(id)
		if _, exists := seen[id]; id == "" || exists {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}
	if len(unique) > maximumSceneSummaryLookup {
		return nil, fmt.Errorf("%w: too many scene summaries requested", ErrInvalidCanonicalGraph)
	}
	if len(unique) == 0 {
		return []Scene{}, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(unique)), ",")
	query := sceneSummaryPageSQL(placeholders,
		` WHERE NOT EXISTS (SELECT 1 FROM scene_identity_merges m WHERE m.source_scene_id=scene.id)`)
	rows, err := database.sql.QueryContext(ctx, database.bind(query), unique...)
	if err != nil {
		return nil, fmt.Errorf("list scene summaries: %w", err)
	}
	defer rows.Close()
	scenes := make([]Scene, 0, len(unique))
	for rows.Next() {
		scene, err := scanSceneSummary(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("scan scene summary: %w", err)
		}
		scenes = append(scenes, scene)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate scene summaries: %w", err)
	}
	if err := database.hydrateMixedLibraryScenes(ctx, scenes); err != nil {
		return nil, err
	}
	return scenes, nil
}

// hydrateMixedLibraryScenes fills the same entity, metadata, projection, and
// preview fields as browse. It resolves previews per library because the scenes
// may span libraries.
func (database *Database) hydrateMixedLibraryScenes(ctx context.Context, scenes []Scene) error {
	if err := database.hydrateSceneEntitySummaries(ctx, scenes); err != nil {
		return err
	}
	if err := database.hydrateSceneMetadata(ctx, scenes); err != nil {
		return err
	}
	if err := database.hydrateSceneProjections(ctx, scenes); err != nil {
		return err
	}
	byLibrary := map[string][]int{}
	order := []string{}
	for index := range scenes {
		libraryID := scenes[index].LibraryID
		if _, exists := byLibrary[libraryID]; !exists {
			order = append(order, libraryID)
		}
		byLibrary[libraryID] = append(byLibrary[libraryID], index)
	}
	for _, libraryID := range order {
		indexes := byLibrary[libraryID]
		group := make([]Scene, len(indexes))
		for position, index := range indexes {
			group[position] = scenes[index]
		}
		if err := database.hydrateSceneBrowseAssets(ctx, libraryID, group); err != nil {
			return err
		}
		for position, index := range indexes {
			scenes[index] = group[position]
		}
	}
	return nil
}

// Location defaults apply to current copies in this library only. A mixed or
// gallery location has no opinion about videos. Resolve across all renditions
// so the choice of a card or playback rendition cannot change classification.
const sceneLocationsSQL = ` FROM editions ce JOIN presentations cp ON cp.edition_id=ce.id
	JOIN renditions cr ON cr.presentation_id=cp.id
	JOIN file_locations loc ON loc.blob_id=cr.blob_id AND loc.library_id=scene.library_id
	JOIN library_sources src ON src.id=loc.source_id
	WHERE ce.scene_id=scene.id AND loc.available AND src.enabled AND NOT src.system_managed`

// Match literal folder boundaries, including percent signs and underscores.
// A mixed/gallery subfolder deliberately masks an inherited video type.
var sceneContentTypeSQL = `COALESCE(scene.content_type_override,
	(SELECT CASE WHEN MIN(copy.kind) <> MAX(copy.kind) THEN 'conflict'
		ELSE MIN(copy.kind) END FROM (
			SELECT COALESCE(` + folderTypeSQL("src", "loc") + `,src.content_type) AS kind` + sceneLocationsSQL + `
		) copy WHERE copy.kind IN ('scene','film')), 'unclassified')`

func ValidVideoContentType(value string) bool {
	return value == "scene" || value == "film" || value == "unclassified" || value == "conflict"
}

// sceneSummaryColumns selects one browse summary from the derived scene table
// and cover artwork joins produced by sceneSummarySource. scanSceneSummary
// reads the columns in this order. The description column is the assisted
// description that scene detail resolves too.
var sceneSummaryColumns = `scene.id,scene.library_id,scene.title,scene.created_at,scene.updated_at,
		` + assistedSceneDescriptionSQL("scene.id") + `,
		scene.duration_ms,scene.version_count,COALESCE(dimensions.width,0),COALESCE(dimensions.height,0),scene.is_vr,
		CASE WHEN EXISTS (SELECT 1 FROM editions ie JOIN presentations ip ON ip.edition_id=ie.id
			JOIN renditions ir ON ir.presentation_id=ip.id JOIN media_timed_action_bindings ib ON ib.rendition_id=ir.id
			WHERE ie.scene_id=scene.id AND ib.enabled=TRUE) THEN 1 ELSE 0 END,
		CASE WHEN EXISTS (SELECT 1 FROM scene_provider_metadata_claims provider_claim
			WHERE provider_claim.scene_id=scene.id) THEN 1 ELSE 0 END,
		COALESCE(asset.status,'missing'),COALESCE(asset.id,''),
		COALESCE(dimensions.id,''),COALESCE(dimensions.resolution_rank,0),COALESCE(dimensions.projection,''),` + sceneContentTypeSQL + `,COALESCE(scene.content_type_override,'')`

// sceneSummarySource returns the per-scene aggregate (duration, size, VR) as
// the derived table "scene" with its cover artwork joins. sceneFilter is an
// optional WHERE clause over the scenes alias "s" that bounds the aggregate.
func sceneSummarySource(sceneFilter string) string {
	return sceneSummaryFrom + sceneFilter + sceneSummaryJoins
}

// Build the static projection and joins once. The only dynamic parts of a
// bounded summary read are its page keys and optional outer order or filter.
var sceneSummarySelect = `SELECT ` + sceneSummaryColumns + ` FROM ` + sceneSummaryFrom + `WHERE s.id IN (`

func sceneSummaryPageSQL(keys, tail string) string {
	return sceneSummarySelect + keys + `)` + sceneSummaryJoins + tail
}

var sceneSummaryFrom = `(
		SELECT s.id,s.library_id,s.title,s.created_at,s.updated_at,s.content_type_override,
			COALESCE(MAX(r.duration_ms),0) duration_ms,COUNT(r.id) version_count,
			MAX(CASE WHEN p.id IS NOT NULL AND ` + strings.ReplaceAll(presentationIsVRSQL, "video_presentation.", "p.") + ` THEN 1 ELSE 0 END) is_vr
		FROM scenes s LEFT JOIN editions e ON e.scene_id=s.id LEFT JOIN presentations p ON p.edition_id=e.id
		LEFT JOIN renditions r ON r.presentation_id=p.id `

const sceneSummaryJoins = ` GROUP BY s.id,s.library_id,s.title,s.created_at,s.updated_at
	) scene
		LEFT JOIN LATERAL (
			` + cardDimensionsSQL + `
		) dimensions ON TRUE
		LEFT JOIN catalog_artwork_bindings binding ON binding.library_id=scene.library_id
			AND binding.target_kind='scene' AND binding.target_id=scene.id AND binding.role='cover'
		LEFT JOIN generated_assets asset ON asset.id=binding.asset_id`

// Match Web's presentationSpecs: use the long edge for VR and short edge
// for flat video. Named classes rank ahead of other sizes in their range.
const sceneRenditionResolutionRankSQL = `CASE WHEN scene.is_vr=1 THEN
	CASE
		WHEN GREATEST(r.width,r.height)>=7296 THEN 100000
		WHEN GREATEST(r.width,r.height)>=6800 THEN 99999
		WHEN GREATEST(r.width,r.height)>=5472 THEN 99998
		WHEN GREATEST(r.width,r.height)>=4864 THEN 99997
		WHEN GREATEST(r.width,r.height)>=3648 THEN 99996
		WHEN GREATEST(r.width,r.height)>=2736 THEN 99995
		WHEN GREATEST(r.width,r.height)>=1824 THEN 99994
		ELSE LEAST(r.width,r.height)
	END
ELSE
	CASE
		WHEN LEAST(r.width,r.height)>=4104 THEN 100000
		WHEN LEAST(r.width,r.height)>=3825 THEN 99999
		WHEN LEAST(r.width,r.height)>=3078 THEN 99998
		WHEN LEAST(r.width,r.height)>=2736 THEN 99997
		WHEN LEAST(r.width,r.height)>=2052 THEN 99996
		WHEN LEAST(r.width,r.height)>=1368 THEN 99993
		WHEN LEAST(r.width,r.height)>=1026 THEN 99992
		WHEN LEAST(r.width,r.height)>=684 THEN 99991
		WHEN LEAST(r.width,r.height)>=456 THEN 99990
		ELSE LEAST(r.width,r.height)
	END
END`

// The named classes follow the SQL ranks above, starting at 100000.
var sceneResolutionClasses = [...]string{"8K", "7K", "6K", "5K", "4K", "3K", "2K", "1440p", "1080p", "720p", "480p"}

func (scene *Scene) setCardRendition(id string, rank int64, projection string) {
	if id == "" {
		return
	}
	var label string
	if index := 100_000 - rank; index >= 0 && index < int64(len(sceneResolutionClasses)) {
		label = sceneResolutionClasses[index]
	} else {
		label = strconv.FormatInt(rank, 10) + "p"
	}
	scene.CardRendition = &SceneCardRendition{ID: id, QualityClass: label, Projection: projection}
}

// scanSceneSummary scans sceneSummaryColumns after any caller-owned prefix
// destinations.
func scanSceneSummary(scan func(dest ...any) error, prefix ...any) (Scene, error) {
	var scene Scene
	var createdAt, updatedAt, descriptionJSON string
	var isVR, interactive, organized int64
	var renditionID, projection string
	var resolutionRank int64
	dest := append(append([]any{}, prefix...), &scene.ID, &scene.LibraryID, &scene.Title, &createdAt, &updatedAt,
		&descriptionJSON, &scene.DurationMS, &scene.VersionCount, &scene.Width, &scene.Height, &isVR, &interactive, &organized,
		&scene.ArtworkState, &scene.ArtworkAssetID, &renditionID, &resolutionRank, &projection, &scene.ContentType, &scene.ContentTypeOverride)
	if err := scan(dest...); err != nil {
		return Scene{}, err
	}
	var err error
	if scene.Description, err = decodeAssistedSceneDescription(descriptionJSON); err != nil {
		return Scene{}, err
	}
	if scene.CreatedAt, err = parseTime(createdAt); err != nil {
		return Scene{}, err
	}
	if scene.UpdatedAt, err = parseTime(updatedAt); err != nil {
		return Scene{}, err
	}
	scene.IsVR = isVR != 0
	scene.Interactive = interactive != 0
	scene.Organized = organized != 0
	scene.setCardRendition(renditionID, resolutionRank, projection)
	return scene, nil
}

// Use the identical tie-breaker for the portrait filter and displayed version.
const cardDimensionsSQL = `SELECT r.width,r.height,r.id,r.blob_id,p.projection,` + sceneRenditionResolutionRankSQL + ` AS resolution_rank
			FROM editions e JOIN presentations p ON p.edition_id=e.id
			JOIN renditions r ON r.presentation_id=p.id
			WHERE e.scene_id=scene.id AND r.width>0 AND r.height>0
			ORDER BY resolution_rank DESC, r.width::double precision*r.height DESC, r.id COLLATE "C"
			LIMIT 1`

// Start at the partial portrait index. Resolve availability, effective type,
// mixed versions and VR before keyset pagination, without a catalog-wide walk.
// PostgreSQL estimates a third of all renditions for height > width.
// Keep the two key lookups driven by the partial index. Materialize the
// final IDs once to avoid a semi-join comparing every scene to every clip.
var portraitSceneFilter = ` AND scene.id = ANY(ARRAY(
 SELECT scene.id FROM (
 SELECT DISTINCT e.scene_id FROM renditions r
 CROSS JOIN LATERAL (SELECT edition_id FROM presentations WHERE id=r.presentation_id OFFSET 0) p
 CROSS JOIN LATERAL (SELECT scene_id FROM editions WHERE id=p.edition_id OFFSET 0) e
 WHERE r.width>0 AND r.height>r.width
 ) candidates
 JOIN (SELECT s.id,s.library_id,s.content_type_override,0 AS is_vr FROM scenes s WHERE s.library_id=?) scene ON scene.id=candidates.scene_id
 CROSS JOIN LATERAL (` + cardDimensionsSQL + `) chosen
 WHERE chosen.height>chosen.width AND ` + sceneContentTypeSQL + `='scene'
 AND NOT EXISTS (SELECT 1 FROM editions ve JOIN presentations video_presentation ON video_presentation.edition_id=ve.id
 WHERE ve.scene_id=scene.id AND ` + presentationIsVRSQL + `)
 AND EXISTS (SELECT 1 FROM file_locations fl JOIN library_sources ls ON ls.id=fl.source_id
 WHERE fl.library_id=scene.library_id AND fl.blob_id=chosen.blob_id AND fl.available AND ls.enabled AND NOT ls.system_managed)
 ))`
