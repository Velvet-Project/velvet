package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// A seek video is a full-length, low-resolution, keyframe-dense, silent
// H.264 video a VR player such as DeoVR shows while the viewer scrubs (its
// videoThumbnail). A stereo source keeps one eye. It is generated in its own
// background lane (GeneratedAssetJobLaneSeekVideo): VR renditions first,
// through the seek video walk, and flat renditions only on demand.
const (
	SeekAssetVideo            SeekAssetKind = "seek_video"
	seekVideoGeneratorVersion               = "seek-video-v1"

	// SeekVideoVRBox bounds one eye of a VR seek video, SeekVideoFlatBox a
	// flat one. Each keeps its source's aspect ratio inside the square box.
	SeekVideoVRBox   int64 = 480
	SeekVideoFlatBox int64 = 320

	// Seek video eye regions: the half of a stereo frame a seek video keeps.
	SeekVideoEyeLeftHalf   = "left_half"
	SeekVideoEyeRightHalf  = "right_half"
	SeekVideoEyeTopHalf    = "top_half"
	SeekVideoEyeBottomHalf = "bottom_half"
)

func init() {
	seekAssetRecipes[SeekAssetVideo] = seekAssetRecipe{GeneratorVersion: seekVideoGeneratorVersion,
		// The server chooses a seek video's geometry from the presentation.
		ValidateRequest: func(params SeekAssetParameters) bool {
			return params.SpriteAssetID == "" && params.Width == 0 && params.Height == 0 && params.StartMS == 0 &&
				params.DurationMS == 0 && params.IntervalMS == 0 && params.Columns == 0 && params.Rows == 0
		}, Validate: func(params seekAssetIdentityParameters) bool {
			return validSeekGeometry(params) && params.DurationMS >= 1_000 && validSeekVideoEye(params.Eye)
		}}
}

func validSeekVideoEye(eye string) bool {
	switch eye {
	case "", SeekVideoEyeLeftHalf, SeekVideoEyeRightHalf, SeekVideoEyeTopHalf, SeekVideoEyeBottomHalf:
		return true
	}
	return false
}

// SeekVideoEye is the region of a frame that holds the viewer's left eye,
// which a seek video keeps, or "" for a monoscopic or flat frame. Right-first
// stereo keeps its second half so the seek video always shows the left eye.
func SeekVideoEye(stereoLayout, eyeOrder string) string {
	rightFirst := strings.EqualFold(strings.ReplaceAll(strings.TrimSpace(eyeOrder), "-", "_"), "right_first")
	switch strings.TrimSpace(stereoLayout) {
	case "side_by_side":
		if rightFirst {
			return SeekVideoEyeRightHalf
		}
		return SeekVideoEyeLeftHalf
	case "top_bottom":
		if rightFirst {
			return SeekVideoEyeBottomHalf
		}
		return SeekVideoEyeTopHalf
	}
	return ""
}

// SeekVideoBox is the bounding box of a seek video for a presentation.
func SeekVideoBox(projection string) int64 {
	if isFlatProjection(projection) {
		return SeekVideoFlatBox
	}
	return SeekVideoVRBox
}

func isFlatProjection(projection string) bool {
	projection = strings.TrimSpace(projection)
	return projection == "" || projection == "rectilinear"
}

// resolveSeekVideoIdentity fills a seek video's geometry from the
// rendition's presentation: its eye region and box. The identity already
// holds the source duration, so the video covers the whole rendition.
func (database *Database) resolveSeekVideoIdentity(ctx context.Context,
	identity seekAssetIdentityParameters) (seekAssetIdentityParameters, error) {
	var projection, stereoLayout, eyeOrder string
	err := database.sql.QueryRowContext(ctx, database.bind(`SELECT presentation.projection,
		presentation.stereo_layout,presentation.eye_order FROM renditions rendition
		JOIN presentations presentation ON presentation.id=rendition.presentation_id WHERE rendition.id=?`),
		identity.RenditionID).Scan(&projection, &stereoLayout, &eyeOrder)
	if errors.Is(err, sql.ErrNoRows) {
		return seekAssetIdentityParameters{}, ErrGeneratedAssetNotFound
	}
	if err != nil {
		return seekAssetIdentityParameters{}, fmt.Errorf("resolve seek video presentation: %w", err)
	}
	box := SeekVideoBox(projection)
	identity.Width, identity.Height = box, box
	identity.Eye = SeekVideoEye(stereoLayout, eyeOrder)
	return identity, nil
}

// SeekVideoTarget is one rendition that needs a seek video.
type SeekVideoTarget struct {
	LibraryID, SceneID, RenditionID, BlobID string
	DurationMS                              int64
}

// SeekVideoTargetPage selects one bounded window of renditions for the seek
// video walk, in rendition ID order after AfterRenditionID. VR renditions
// only: a flat rendition gets its seek video on demand.
type SeekVideoTargetPage struct {
	AfterRenditionID string
	Limit            int
	MaxTargets       int
}

// ListSeekVideoTargetPage lists the VR renditions in one window that can
// have a seek video (a second or more of video with an available filesystem
// copy) and have none queued, running, ready, or failed too often to repair.
// It returns the cursor the next page resumes after, or "" once the window
// reached the last rendition. Like the presentation walk, the window counts
// every rendition, so a page's cost does not grow with the library.
func (database *Database) ListSeekVideoTargetPage(ctx context.Context,
	page SeekVideoTargetPage) ([]SeekVideoTarget, string, error) {
	if page.Limit < 1 || page.Limit > maxPresentationTargetWindow || page.MaxTargets < 1 ||
		page.MaxTargets > maxPresentationTargetWindow {
		return nil, "", ErrGeneratedAssetInvalid
	}
	query := `SELECT scenes.library_id,scenes.id,renditions.id,renditions.blob_id,renditions.duration_ms,
		CASE WHEN renditions.duration_ms>=1000 AND renditions.video_codec<>''
			AND presentations.projection<>'rectilinear' AND presentations.projection<>''
			AND COALESCE((SELECT 1 FROM file_locations
				JOIN library_sources ON library_sources.id=file_locations.source_id
				WHERE file_locations.blob_id=renditions.blob_id AND file_locations.library_id=scenes.library_id
				AND file_locations.available=? AND library_sources.enabled=? AND library_sources.kind=? LIMIT 1),0)=1
			AND COALESCE((SELECT 1 FROM generated_asset_renditions asset_rendition
				JOIN generated_assets asset ON asset.id=asset_rendition.asset_id
				WHERE asset_rendition.rendition_id=renditions.id AND asset.library_id=scenes.library_id
				AND asset.blob_id=renditions.blob_id AND asset.asset_type=? AND asset.generator_version=?
				AND (asset.status IN ('pending','running','ready')
				OR (asset.status='stale' AND asset.error_code='video_retired')
				OR (asset.status='failed' AND asset.attempt_count>=?)) LIMIT 1),0)=0
		THEN 1 ELSE 0 END
		FROM (SELECT renditions.id,renditions.presentation_id,renditions.blob_id,renditions.duration_ms,
			renditions.video_codec FROM renditions WHERE renditions.id>? ORDER BY renditions.id LIMIT ?) renditions
		JOIN presentations ON presentations.id=renditions.presentation_id
		JOIN editions ON editions.id=presentations.edition_id
		JOIN scenes ON scenes.id=editions.scene_id
		ORDER BY renditions.id`
	rows, err := database.sql.QueryContext(ctx, database.bind(query), true, true, LibrarySourceKindFilesystem,
		string(SeekAssetVideo), seekVideoGeneratorVersion, AutomaticPresentationAssetAttemptLimit,
		page.AfterRenditionID, page.Limit)
	if err != nil {
		return nil, "", fmt.Errorf("list seek video targets: %w", err)
	}
	defer rows.Close()
	result := make([]SeekVideoTarget, 0)
	examined, last := 0, ""
	for rows.Next() {
		var target SeekVideoTarget
		var needed bool
		if err := rows.Scan(&target.LibraryID, &target.SceneID, &target.RenditionID, &target.BlobID,
			&target.DurationMS, &needed); err != nil {
			return nil, "", fmt.Errorf("scan seek video target: %w", err)
		}
		examined++
		last = target.RenditionID
		if !needed {
			continue
		}
		result = append(result, target)
		if len(result) == page.MaxTargets {
			break
		}
	}
	if err := rows.Err(); err != nil {
		return nil, "", fmt.Errorf("iterate seek video targets: %w", err)
	}
	next := last
	if examined < page.Limit && len(result) < page.MaxTargets {
		next = ""
	}
	return result, next, nil
}

// SeekVideoRendition names the rendition a seek video request is for, with
// the blob the request needs.
type SeekVideoRendition struct {
	LibraryID, SceneID, RenditionID, BlobID string
	DurationMS                              int64
	Flat                                    bool
}

// ResolveSeekVideoRendition reads what a seek video request needs for one
// rendition of a scene, under the same eligibility as the walk.
func (database *Database) ResolveSeekVideoRendition(ctx context.Context, sceneID,
	renditionID string) (SeekVideoRendition, error) {
	var value SeekVideoRendition
	var projection, videoCodec string
	err := database.sql.QueryRowContext(ctx, database.bind(`SELECT scenes.library_id,scenes.id,renditions.id,
		renditions.blob_id,renditions.duration_ms,renditions.video_codec,presentations.projection FROM renditions
		JOIN presentations ON presentations.id=renditions.presentation_id
		JOIN editions ON editions.id=presentations.edition_id
		JOIN scenes ON scenes.id=editions.scene_id WHERE scenes.id=? AND renditions.id=?`), sceneID, renditionID).
		Scan(&value.LibraryID, &value.SceneID, &value.RenditionID, &value.BlobID, &value.DurationMS, &videoCodec,
			&projection)
	if errors.Is(err, sql.ErrNoRows) {
		return SeekVideoRendition{}, ErrGeneratedAssetNotFound
	}
	if err != nil {
		return SeekVideoRendition{}, fmt.Errorf("resolve seek video rendition: %w", err)
	}
	if value.DurationMS < 1_000 || strings.TrimSpace(videoCodec) == "" {
		return SeekVideoRendition{}, ErrGeneratedAssetInvalid
	}
	value.Flat = isFlatProjection(projection)
	return value, nil
}

// FindSeekVideo returns the rendition's seek video of the current recipe,
// most recent first, and whether there is one.
func (database *Database) FindSeekVideo(ctx context.Context, libraryID, renditionID string) (GeneratedAsset, bool, error) {
	var assetID string
	err := database.sql.QueryRowContext(ctx, database.bind(`SELECT asset.id FROM generated_asset_renditions link
		JOIN generated_assets asset ON asset.id=link.asset_id
		WHERE link.rendition_id=? AND asset.library_id=? AND asset.asset_type=? AND asset.generator_version=?
		ORDER BY asset.updated_at DESC LIMIT 1`), renditionID, libraryID, string(SeekAssetVideo),
		seekVideoGeneratorVersion).Scan(&assetID)
	if errors.Is(err, sql.ErrNoRows) {
		return GeneratedAsset{}, false, nil
	}
	if err != nil {
		return GeneratedAsset{}, false, fmt.Errorf("find seek video: %w", err)
	}
	asset, err := database.GetGeneratedAsset(ctx, libraryID, assetID)
	if err != nil {
		return GeneratedAsset{}, false, err
	}
	return asset, true, nil
}
