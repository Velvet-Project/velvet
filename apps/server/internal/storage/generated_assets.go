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

	"github.com/Velvet-Project/velvet-server/internal/stereopreview"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

type GeneratedAssetStatus string

const (
	GeneratedAssetPending                 GeneratedAssetStatus = "pending"
	GeneratedAssetRunning                 GeneratedAssetStatus = "running"
	GeneratedAssetReady                   GeneratedAssetStatus = "ready"
	GeneratedAssetFailed                  GeneratedAssetStatus = "failed"
	GeneratedAssetStale                   GeneratedAssetStatus = "stale"
	generatedAssetLocationLimit                                = 8
	thumbnailGeneratorVersion                                  = "thumbnail-v1"
	clipGeneratorVersion                                       = "clip-v1"
	previewGeneratorVersion                                    = "preview-video-v3"
	explicitPreviewGeneratorVersion                            = "preview-video-v2"
	stereoPreviewGeneratorVersion                              = "preview-stereo-v1"
	spriteGeneratorVersion                                     = "seek-sprite-v1"
	vttGeneratorVersion                                        = "seek-vtt-v1"
	fingerprintGeneratorVersion                                = "stash-video-phash-v2"
	stashV0311FingerprintGeneratorVersion                      = "stash-video-phash-v1"
	heatmapGeneratorVersion                                    = "seek-heatmap-v1"
	transcodedRenditionGeneratorVersion                        = "transcoded-rendition-v1"
)

const maximumSpriteIntervalMS int64 = 86_400_000

type seekAssetRecipe struct {
	GeneratorVersion string
	Validate         func(seekAssetIdentityParameters) bool
	ValidateRequest  func(SeekAssetParameters) bool
}

var seekAssetRecipes = map[SeekAssetKind]seekAssetRecipe{
	SeekAssetPreview: {GeneratorVersion: previewGeneratorVersion, ValidateRequest: func(params SeekAssetParameters) bool {
		return params.SpriteAssetID == "" && params.IntervalMS == 0 && params.Columns == 0 && params.Rows == 0
	}, Validate: func(params seekAssetIdentityParameters) bool {
		minimum := int64(1_000)
		if params.PreviewWindow != "" {
			minimum = 1
		}
		return validSeekGeometry(params) && params.StartMS >= 0 && params.DurationMS >= minimum && params.DurationMS <= 30_000
	}},
	// A stereo preview is requested with its eye size as Width and Height
	// and samples the rendition as the preview does; its identity records
	// the packed frame and the crop plan (see stereopreview).
	SeekAssetStereoPreview: {GeneratorVersion: stereoPreviewGeneratorVersion, ValidateRequest: func(params SeekAssetParameters) bool {
		cropDegrees := params.CropDegrees
		if cropDegrees == 0 {
			cropDegrees = stereopreview.DefaultCropDegrees
		}
		return params.SpriteAssetID == "" && params.IntervalMS == 0 && params.Columns == 0 && params.Rows == 0 &&
			params.Width == params.Height && params.Width >= stereopreview.MinEyeSize &&
			params.Width <= stereopreview.MaxEyeSize && cropDegrees >= stereopreview.MinCropDegrees &&
			cropDegrees <= stereopreview.MaxCropDegrees
	}, Validate: func(params seekAssetIdentityParameters) bool {
		return validSeekGeometry(params) && params.StartMS >= 0 && params.DurationMS >= 1_000 &&
			params.DurationMS <= 30_000 && params.Stereo != nil && params.Stereo.Valid() &&
			params.Width == params.Stereo.FrameWidth() && params.Height == params.Stereo.FrameHeight()
	}},
	SeekAssetSprite: {GeneratorVersion: spriteGeneratorVersion, ValidateRequest: func(params SeekAssetParameters) bool {
		return params.SpriteAssetID == "" && params.StartMS == 0 && params.DurationMS == 0
	}, Validate: func(params seekAssetIdentityParameters) bool {
		sheetWidth, sheetHeight := params.Width*params.Columns, params.Height*params.Rows
		return validSeekGeometry(params) && params.IntervalMS >= 1_000 && params.IntervalMS <= maximumSpriteIntervalMS &&
			params.Columns >= 1 && params.Columns <= 20 && params.Rows >= 1 && params.Rows <= 20 &&
			sheetWidth <= 8192 && sheetHeight <= 8192 && sheetWidth*sheetHeight <= 32_000_000 &&
			(params.DurationMS+params.IntervalMS-1)/params.IntervalMS <= params.Columns*params.Rows
	}},
	SeekAssetVTT: {GeneratorVersion: vttGeneratorVersion, ValidateRequest: func(params SeekAssetParameters) bool {
		return params.SpriteAssetID != "" && params.Width == 0 && params.Height == 0 && params.StartMS == 0 &&
			params.DurationMS == 0 && params.IntervalMS == 0 && params.Columns == 0 && params.Rows == 0
	}, Validate: func(params seekAssetIdentityParameters) bool {
		return validSeekGeometry(params) && params.IntervalMS >= 1_000 && params.IntervalMS <= maximumSpriteIntervalMS &&
			params.Columns >= 1 && params.Columns <= 20 && strings.TrimSpace(params.SpriteAssetID) != ""
	}},
	// The fingerprint generator version follows the preferred pHash recipe;
	// see seekAssetGeneratorVersion.
	SeekAssetFingerprint: {ValidateRequest: func(params SeekAssetParameters) bool {
		return params.SpriteAssetID == "" && params.Width == 0 && params.Height == 0 && params.StartMS == 0 &&
			params.DurationMS == 0 && params.Columns == 0 && params.Rows == 0
	}, Validate: func(params seekAssetIdentityParameters) bool {
		return params.IntervalMS >= 1_000 && params.IntervalMS <= 120_000 &&
			(params.DurationMS+params.IntervalMS-1)/params.IntervalMS <= 10_000
	}},
	SeekAssetHeatmap: {GeneratorVersion: heatmapGeneratorVersion, ValidateRequest: func(params SeekAssetParameters) bool {
		return params.SpriteAssetID == "" && params.Width == 0 && params.Height == 0 && params.StartMS == 0 &&
			params.DurationMS == 0 && params.IntervalMS == 0 && params.Columns == 0 && params.Rows == 0
	}, Validate: func(params seekAssetIdentityParameters) bool {
		return params.DurationMS >= 1 && params.IntervalMS >= 1_000 && params.IntervalMS <= 120_000
	}},
}

var (
	ErrGeneratedAssetNotFound = errors.New("generated asset not found")
	ErrGeneratedAssetInvalid  = errors.New("invalid generated asset")
)

type ThumbnailParameters struct {
	Framing                    *ArtworkFraming
	Width, Height, TimestampMS int64
	RecipeVersion              string
	Interactive                bool
	// PickFromMS are the times of the full-size frames a last-resort scene
	// cover is picked from, in a PickDurationMS video; the
	// frame at TimestampMS is used when every one is dropped. Empty for any
	// other thumbnail, a person's choice included.
	PickFromMS     []int64
	PickDurationMS int64
	// Format is the still's encoding: "" is JPEG, ThumbnailFormatPNG keeps
	// the source's transparency. NoUpscale keeps a source
	// smaller than Width x Height at its own size; either way the image is
	// fitted inside the box with its aspect ratio, never cropped.
	Format    string
	NoUpscale bool
	// Crop cuts a PNG still from part of its source first (an emblem of a
	// studio logo); nil keeps the whole source. Square pads the
	// PNG to a square with transparent margins, never cropping it further.
	Crop   *ImageCrop
	Square bool
	// KeepQueuedBackground leaves the file's queued background thumbnails
	// (an automatic cover, say) queued when this interactive request is
	// made, rather than superseding them: a clip thumbnail is another frame
	// of the file, not a replacement for them. It is not part
	// of the identity.
	KeepQueuedBackground bool
}

// ImageCrop is a box inside a source image, as fractions of its width and
// height, so it does not depend on the size the box was measured at.
type ImageCrop struct {
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

// Valid reports whether the box lies inside its source and is not empty.
func (crop ImageCrop) Valid() bool {
	return crop.X >= 0 && crop.Y >= 0 && crop.Width > 0 && crop.Height > 0 &&
		crop.X+crop.Width <= 1.000001 && crop.Y+crop.Height <= 1.000001
}

// ThumbnailFormatPNG is the alpha-capable thumbnail encoding.
const ThumbnailFormatPNG = "png"

// maxFrameCoverCandidates bounds a picked frame cover's candidates.
const maxFrameCoverCandidates = 16

type ClipParameters struct {
	Width, Height, StartMS, DurationMS int64
	Interactive                        bool
}

type TranscodedRenditionParameters struct {
	RenditionID                             string
	Client                                  transcode.Client
	Projections, StereoLayouts, VRViewModes []string
}

type transcodedRenditionIdentity struct {
	RenditionID  string                 `json:"renditionId"`
	DurationMS   int64                  `json:"durationMs"`
	Width        int64                  `json:"width"`
	Height       int64                  `json:"height"`
	Bitrate      int64                  `json:"bitrate"`
	BitDepth     int64                  `json:"bitDepth"`
	StreamPlan   transcode.Plan         `json:"streamPlan"`
	Presentation transcode.Presentation `json:"presentation"`
	Derived2D    bool                   `json:"derived2D"`
}

type SeekAssetKind string

const (
	SeekAssetPreview     SeekAssetKind = "preview"
	SeekAssetSprite      SeekAssetKind = "sprite"
	SeekAssetVTT         SeekAssetKind = "vtt"
	SeekAssetFingerprint SeekAssetKind = "perceptual_fingerprint"
	SeekAssetHeatmap     SeekAssetKind = "heatmap"
	// SeekAssetStereoPreview is the 3D preview of a stereo VR rendition:
	// each eye's center, side by side. It is not one of the
	// rendition seek slots a scene reports; browse reports it next to the
	// preview.
	SeekAssetStereoPreview SeekAssetKind = "preview_stereo"
)

type SeekAssetParameters struct {
	Kind                       SeekAssetKind
	RenditionID, SpriteAssetID string
	Width, Height              int64
	StartMS, DurationMS        int64
	IntervalMS, Columns, Rows  int64
	// CropDegrees is the angle a stereo preview's eye crop covers; zero is
	// stereopreview.DefaultCropDegrees.
	CropDegrees int64
	Interactive bool
	// SceneOpen asks at scene-open priority: ahead of background
	// work, behind resource admission. SceneOpenAccount is the account whose
	// playback asked. Neither is part of the identity.
	SceneOpen        bool
	SceneOpenAccount string
	// MetadataRefreshSceneID, when set, asks for a stash-box match of this
	// scene once the fingerprint is ready. It is kept on the job's request,
	// not in the asset's identity.
	MetadataRefreshSceneID string
	// PHashBackfill marks a background fingerprint that recomputes a blob's
	// stored pHash under the preferred recipe. Its job runs in the pHash
	// backfill lane, below every other background work. It is kept on the
	// job's request, not in the asset's identity.
	PHashBackfill bool
	// PreviewRefresh replaces an older ready preview. It runs for playback
	// with SceneOpen, for a card with PreviewOnView, or as idle background work.
	PreviewRefresh bool
	PreviewOnView  bool
}

type seekAssetIdentityParameters struct {
	RenditionID    string  `json:"renditionId"`
	SpriteAssetID  string  `json:"spriteAssetId,omitempty"`
	Width          int64   `json:"width,omitempty"`
	Height         int64   `json:"height,omitempty"`
	StartMS        int64   `json:"startMs,omitempty"`
	DurationMS     int64   `json:"durationMs"`
	IntervalMS     int64   `json:"intervalMs,omitempty"`
	Columns        int64   `json:"columns,omitempty"`
	Rows           int64   `json:"rows,omitempty"`
	SegmentCount   int64   `json:"segmentCount,omitempty"`
	SegmentMS      int64   `json:"segmentMs,omitempty"`
	SegmentStarts  []int64 `json:"segmentStarts,omitempty"`
	PreviewWindow  string  `json:"previewWindow,omitempty"`
	TimelineDigest string  `json:"timelineDigest,omitempty"`
	// Stereo is a stereo preview's layout: its eye crops and packing.
	Stereo *stereopreview.Layout `json:"stereo,omitempty"`
	// Eye is the stereo eye region a seek video keeps (see seek_video.go).
	Eye string `json:"eye,omitempty"`
}

type GeneratedAsset struct {
	ID, LibraryID, BlobID, Type, GeneratorVersion, IdentityDigest, Status, Checksum, JobID string
	Parameters                                                                             json.RawMessage
	SizeBytes, AttemptCount                                                                int64
	// ReopenCount is how many times reopening its source reset its attempts:
	// repair keys derived from attempts include it.
	ReopenCount          int64
	Error                JobError
	StaleAt, CompletedAt *time.Time
	CreatedAt, UpdatedAt time.Time
}

type PresentationAssetRepairTarget struct {
	LibraryID, SceneID, RenditionID, BlobID, ReadySpriteAssetID string
	DurationMS                                                  int64
	// NeedsArtwork marks a scene that needs a frame-grab cover: it has no
	// cover, and no metadata agent's cover can still come (coverAwaitedSQL).
	NeedsArtwork bool
	// HasPreview marks an ordinary preview that can be served now.
	HasPreview bool
	// Refresh flags mark ready previews awaiting a different sampling window.
	NeedsPreviewRefresh, NeedsStereoPreviewRefresh bool
	// NeedsStereoPreview marks a stereo rendition without a covered stereo recipe.
	NeedsStereoPreview bool
}

const AutomaticPresentationAssetAttemptLimit int64 = 6

// PresentationAssetTargetPage selects the renditions one presentation repair
// page examines: at most Limit renditions after AfterRenditionID in rendition
// ID order, or, when BlobIDs is set, the renditions of those blobs. A page
// returns at most MaxTargets targets.
type PresentationAssetTargetPage struct {
	AfterRenditionID string
	BlobIDs          []string
	Limit            int
	MaxTargets       int
	// IncludeCovered also returns renditions that miss nothing (their assets
	// queued, running or ready), for a scene open that promotes what is
	// queued. It applies to a BlobIDs page.
	IncludeCovered bool
	// RefreshPreviews allows a background page to include preview replacements.
	RefreshPreviews bool
}

const (
	// maxPresentationTargetWindow bounds the renditions one page examines.
	maxPresentationTargetWindow = 5000
	// maxPresentationTargetBlobs bounds the blobs a page may name.
	maxPresentationTargetBlobs = 500
)

// ListPresentationAssetTargetPage lists the renditions in one bounded window
// that still need a cover, preview, scrubber sprite, or seek manifest. The
// window counts every rendition, including those too short or without video
// to have presentation assets. It returns the cursor the next page resumes
// after: the last rendition it examined, or "" once the window reached the
// last rendition, so the next page starts over. A page that names blobs
// returns no cursor.
//
// Each rendition is checked through its own asset links, so a page costs the
// same however many renditions and assets the library holds. Targets whose
// scene needs a cover come first, so covers are requested before sprites.
func (database *Database) ListPresentationAssetTargetPage(ctx context.Context,
	page PresentationAssetTargetPage) ([]PresentationAssetRepairTarget, string, error) {
	if page.Limit < 1 || page.Limit > maxPresentationTargetWindow || page.MaxTargets < 1 ||
		page.MaxTargets > maxPresentationTargetWindow || len(page.BlobIDs) > maxPresentationTargetBlobs {
		return nil, "", ErrGeneratedAssetInvalid
	}
	window := `renditions.id>?`
	windowArgs := []any{page.AfterRenditionID}
	if len(page.BlobIDs) > 0 {
		window = `renditions.blob_id IN (` + strings.TrimSuffix(strings.Repeat("?,", len(page.BlobIDs)), ",") + `)`
		windowArgs = windowArgs[:0]
		for _, blobID := range page.BlobIDs {
			windowArgs = append(windowArgs, blobID)
		}
	}
	sampling, err := database.previewSampling(ctx)
	if err != nil {
		return nil, "", err
	}
	refresh := false
	if page.RefreshPreviews {
		refresh, err = previewRefreshAvailable(ctx, database.sql)
		if err != nil {
			return nil, "", err
		}
	}
	query, args := presentationTargetPageQuery(window, windowArgs, page.Limit, sampling.parameterPattern(), page.IncludeCovered)
	// The page is many small indexed probes per rendition, which JIT
	// compilation only slows: past PostgreSQL's optimize and inline cost
	// thresholds, LLVM spent about 800 ms on a 5000-rendition page that runs
	// in about 110 ms without it (EXPLAIN on 17.11). The read runs
	// in its own read-only transaction with JIT off. Every Velvet session
	// already starts with JIT off (postgresconn); the SET LOCAL stays for a
	// connection pooler that drops startup parameters.
	tx, err := database.sql.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, "", fmt.Errorf("begin presentation asset target page: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SET LOCAL jit = off`); err != nil {
		return nil, "", fmt.Errorf("prepare presentation asset target page: %w", err)
	}
	rows, err := tx.QueryContext(ctx, database.bind(query), args...)
	if err != nil {
		return nil, "", fmt.Errorf("list presentation asset targets: %w", err)
	}
	defer rows.Close()
	result := make([]PresentationAssetRepairTarget, 0)
	examined, last := 0, ""
	for rows.Next() {
		var target PresentationAssetRepairTarget
		var eligible, available, hasCover, previewCovered, spriteCovered, manifestCovered bool
		var stereoEligible, stereoCovered, hasStereo, replaceableFlat, previewActive bool
		if err := rows.Scan(&target.LibraryID, &target.SceneID, &target.RenditionID, &target.BlobID,
			&target.DurationMS, &eligible, &available, &hasCover, &previewCovered, &spriteCovered,
			&manifestCovered, &target.ReadySpriteAssetID, &stereoEligible, &stereoCovered,
			&target.HasPreview, &hasStereo, &replaceableFlat, &previewActive); err != nil {
			return nil, "", fmt.Errorf("scan presentation asset target: %w", err)
		}
		target.NeedsArtwork = !hasCover
		target.NeedsStereoPreview = stereoEligible && !hasStereo && !stereoCovered
		canReplace := page.IncludeCovered || (refresh && !previewActive)
		target.NeedsPreviewRefresh = canReplace && target.HasPreview && replaceableFlat && !previewCovered
		target.NeedsStereoPreviewRefresh = canReplace && stereoEligible && hasStereo && !stereoCovered
		examined++
		last = target.RenditionID
		// A missing seek manifest counts only once its sprite is ready, since
		// the manifest cannot be requested before then; otherwise every
		// rendition still waiting on its sprite would be listed without being
		// actionable.
		missing := target.NeedsArtwork || (!previewCovered && !target.HasPreview) || target.NeedsPreviewRefresh || !spriteCovered ||
			(!manifestCovered && target.ReadySpriteAssetID != "") || target.NeedsStereoPreview ||
			target.NeedsStereoPreviewRefresh
		if !eligible || !available || (!missing && !page.IncludeCovered) {
			continue
		}
		result = append(result, target)
		if len(result) == page.MaxTargets {
			break
		}
	}
	if err := rows.Err(); err != nil {
		return nil, "", fmt.Errorf("iterate presentation asset targets: %w", err)
	}
	next := last
	if len(page.BlobIDs) > 0 || (examined < page.Limit && len(result) < page.MaxTargets) {
		next = ""
	}
	sortCoversFirst(result)
	return result, next, nil
}

// presentationTargetPageQuery selects the window of renditions that window
// matches, at most limit of them in rendition ID order, with what each one
// has: whether it can have presentation assets at all, an available source,
// a cover, a preview, a sprite, a seek manifest, its latest ready sprite, and
// whether it is a stereo VR rendition still without a stereo preview.
//
// The window's LIMIT stays inside its subquery and counts every rendition,
// eligible or not, so the window is chosen from the rendition key alone and
// a run of renditions too short or without video still bounds the page. The
// checks run only for eligible renditions. Each one is a scalar LIMIT 1
// subquery rather than EXISTS: PostgreSQL may run an EXISTS as a hashed
// subplan that reads the whole generated_assets table, while a scalar
// subquery is always one index lookup per rendition, so a page costs the
// same however large the library is. The queued preview check reads each
// linked asset by ID (OFFSET 0), or stale statistics make it scan the queue.
func presentationTargetPageQuery(window string, windowArgs []any, limit int, previewPattern string, onView bool) (string, []any) {
	const eligible = `(renditions.duration_ms>=1000 AND renditions.video_codec<>'')`
	// A scene without a cover still needs none while an agent cover may come:
	// the frame grab is the last resort. An agent's cover whose
	// asset failed is no cover: while a re-pull is in flight
	// the gate holds, and then the frame is the fallback. A person's choice
	// always counts.
	awaited, awaitedArguments := coverAwaitedSQL()
	whenEligible := func(check, otherwise string) string {
		return `CASE WHEN ` + eligible + ` THEN ` + check + ` ELSE ` + otherwise + ` END`
	}
	// has is 1 when the rendition has an asset of the kind that is queued,
	// running, ready, or failed too often to repair automatically.
	has := func(extra string) string {
		return whenEligible(`COALESCE((SELECT 1 FROM generated_asset_renditions asset_rendition
			JOIN generated_assets asset ON asset.id=asset_rendition.asset_id
			WHERE asset_rendition.rendition_id=renditions.id AND asset.library_id=scenes.library_id
			AND asset.blob_id=renditions.blob_id AND asset.asset_type=? AND asset.generator_version=?`+extra+`
			AND (asset.status IN ('pending','running','ready')
			OR (asset.status='failed' AND asset.attempt_count>=?)) LIMIT 1),0)`, `0`)
	}
	hasPreview := func(predicate string) string {
		return whenEligible(`COALESCE((SELECT 1 FROM generated_asset_renditions link
			JOIN generated_assets asset ON asset.id=link.asset_id
			WHERE link.rendition_id=renditions.id AND asset.library_id=scenes.library_id
			AND asset.blob_id=renditions.blob_id AND `+predicate+` LIMIT 1),0)`, `0`)
	}
	const readyPreview = `asset.asset_type='preview' AND asset.status='ready'`
	replaceable := "1"
	currentPreview := ` AND asset.parameters_json LIKE ?`
	if onView {
		replaceable = hasPreview(readyPreview + ` AND asset.parameters_json LIKE '%"segmentStarts":%'`)
		// A pending replacement can still be promoted when playback asks
		// for the same recipe. Running replacements already cover the target.
		currentPreview += ` AND NOT EXISTS (SELECT 1 FROM operational_jobs job
			WHERE asset.status='pending' AND job.id=asset.job_id AND job.status='queued'
			AND (job.` + previewOnViewJobSQL + ` OR job.` + previewRefreshJobSQL + `))`
	}
	query := `SELECT scenes.library_id,scenes.id,renditions.id,renditions.blob_id,renditions.duration_ms,
		CASE WHEN ` + eligible + ` THEN 1 ELSE 0 END,
		` + whenEligible(`COALESCE((SELECT 1 FROM file_locations
			JOIN library_sources ON library_sources.id=file_locations.source_id
			WHERE file_locations.blob_id=renditions.blob_id AND file_locations.library_id=scenes.library_id
			AND file_locations.available=? AND library_sources.enabled=? AND library_sources.kind=? LIMIT 1),
		(SELECT 1 FROM archive_image_locations
			JOIN file_locations ON file_locations.id=archive_image_locations.archive_location_id
			JOIN library_sources ON library_sources.id=archive_image_locations.source_id
			WHERE archive_image_locations.member_blob_id=renditions.blob_id
			AND archive_image_locations.library_id=scenes.library_id AND archive_image_locations.available=?
			AND file_locations.available=? AND library_sources.enabled=? AND library_sources.kind=? LIMIT 1),0)`, `0`) + `,
		` + whenEligible(`CASE WHEN COALESCE((SELECT 1 FROM catalog_artwork_bindings binding
			WHERE binding.library_id=scenes.library_id AND binding.target_kind='scene'
			AND binding.target_id=scenes.id AND binding.role='cover'
			AND ((binding.selected_by<>'automatic' AND binding.recipe_version<>'provider-scene-cover-v1')
				OR (binding.recipe_version='provider-scene-cover-v1' AND COALESCE((SELECT 1 FROM generated_assets
					provider_asset WHERE provider_asset.id=binding.asset_id AND provider_asset.status<>'failed'
					LIMIT 1),0)=1)
				OR (binding.selected_by='automatic' AND COALESCE((SELECT 1 FROM generated_assets cover_asset
				WHERE cover_asset.id=binding.asset_id AND (cover_asset.status IN ('pending','running','ready')
				OR (cover_asset.status='failed' AND cover_asset.attempt_count>=?)) LIMIT 1),0)=1)) LIMIT 1),0)=1 THEN 1
			WHEN `+awaited+` THEN 1 ELSE 0 END`, `0`) + `,
		` + has(currentPreview) + `,` + has("") + `,` + has("") + `,
		` + whenEligible(`COALESCE((SELECT asset.id FROM generated_asset_renditions asset_rendition
			JOIN generated_assets asset ON asset.id=asset_rendition.asset_id
			WHERE asset_rendition.rendition_id=renditions.id AND asset.library_id=scenes.library_id
			AND asset.blob_id=renditions.blob_id AND asset.asset_type=? AND asset.generator_version=?
			AND asset.status=? ORDER BY asset.updated_at DESC LIMIT 1),'')`, `''`) + `,
		` + whenEligible(`CASE WHEN `+stereoPreviewEligibleSQL+` THEN 1 ELSE 0 END`, `0`) + `,
		` + has(currentPreview) + `,
		` + hasPreview(readyPreview) + `,
		` + hasPreview(`asset.asset_type='preview_stereo' AND asset.status='ready'`) + `,
		` + replaceable + `,
		` + whenEligible(`COALESCE((SELECT 1 FROM generated_asset_renditions queued_link
			CROSS JOIN LATERAL (SELECT * FROM generated_assets WHERE id=queued_link.asset_id OFFSET 0) queued_preview
			WHERE queued_link.rendition_id=renditions.id AND queued_preview.library_id=scenes.library_id
			AND queued_preview.blob_id=renditions.blob_id AND queued_preview.asset_type IN ('preview','preview_stereo')
			AND queued_preview.status IN ('pending','running')
			AND queued_preview.parameters_json LIKE '%"segmentStarts":%' LIMIT 1),0)`, `0`) + `
		FROM (SELECT renditions.id,renditions.presentation_id,renditions.blob_id,renditions.duration_ms,
			renditions.video_codec,renditions.width,renditions.height FROM renditions WHERE ` + window + `
			ORDER BY renditions.id LIMIT ?) renditions
		JOIN presentations ON presentations.id=renditions.presentation_id
		JOIN editions ON editions.id=presentations.edition_id
		JOIN scenes ON scenes.id=editions.scene_id
		ORDER BY renditions.id`
	args := []any{true, true, LibrarySourceKindFilesystem, true, true, true, LibrarySourceKindFilesystem,
		AutomaticPresentationAssetAttemptLimit}
	args = append(args, awaitedArguments...)
	args = append(args, SeekAssetPreview, previewGeneratorVersion, previewPattern, AutomaticPresentationAssetAttemptLimit)
	for _, kind := range []SeekAssetKind{SeekAssetSprite, SeekAssetVTT} {
		args = append(args, kind, seekAssetGeneratorVersion(kind), AutomaticPresentationAssetAttemptLimit)
	}
	args = append(args, SeekAssetSprite, spriteGeneratorVersion, GeneratedAssetReady)
	args = append(args, SeekAssetStereoPreview, stereoPreviewGeneratorVersion, previewPattern, AutomaticPresentationAssetAttemptLimit)
	return query, append(append(args, windowArgs...), limit)
}

// stereoPreviewEligibleSQL matches the renditions stereopreview plans a
// stereo preview for (stereopreview.Eligible): a side-by-side or over-under
// presentation, at least stereopreview's minimum source size, whose
// projection is equirectangular, rectilinear, or a fisheye with a known lens
// (or, naming no lens, a projection that states its angle).
var stereoPreviewEligibleSQL = func() string {
	list := func(values []string) string {
		quoted := make([]string, len(values))
		for index, value := range values {
			quoted[index] = "'" + value + "'"
		}
		return strings.Join(quoted, ",")
	}
	projection := "LOWER(TRIM(presentations.projection))"
	lens := "LOWER(TRIM(presentations.lens_profile))"
	return fmt.Sprintf(`(LOWER(TRIM(presentations.stereo_layout)) IN (%s) AND renditions.width>=%d AND renditions.height>=%d
		AND (%s IN (%s) OR %s IN (%s) OR (%s LIKE 'fisheye%%' AND (%s IN (%s) OR (%s='' AND %s IN (%s))))))`,
		list(stereopreview.StereoLayouts), stereopreview.MinSourceWidth, stereopreview.MinSourceHeight,
		projection, list(stereopreview.SortedKeys(stereopreview.EquirectangularProjections)),
		projection, list(stereopreview.RectilinearProjections),
		projection, lens, list(stereopreview.SortedKeys(stereopreview.FisheyeLenses)),
		lens, projection, list(stereopreview.SortedKeys(stereopreview.NamedFisheyeProjections)))
}()

// sortCoversFirst moves targets whose scene needs a cover ahead of the rest,
// keeping rendition order within each group.
func sortCoversFirst(targets []PresentationAssetRepairTarget) {
	sort.SliceStable(targets, func(left, right int) bool {
		return targets[left].NeedsArtwork && !targets[right].NeedsArtwork
	})
}

// ListMissingPresentationAssetTargets walks every rendition a page at a time
// and lists up to limit that still need presentation assets, covers first.
// Its cost grows with the library, so the background loop pages instead (see
// ListPresentationAssetTargetPage).
func (database *Database) ListMissingPresentationAssetTargets(ctx context.Context,
	limit int) ([]PresentationAssetRepairTarget, error) {
	if limit < 1 || limit > 500 {
		return nil, ErrGeneratedAssetInvalid
	}
	result := make([]PresentationAssetRepairTarget, 0)
	cursor := ""
	for {
		page, next, err := database.ListPresentationAssetTargetPage(ctx, PresentationAssetTargetPage{
			AfterRenditionID: cursor, Limit: maxPresentationTargetWindow, MaxTargets: maxPresentationTargetWindow})
		if err != nil {
			return nil, err
		}
		result = append(result, page...)
		if next == "" {
			break
		}
		cursor = next
	}
	sortCoversFirst(result)
	if len(result) > limit {
		result = result[:limit]
	}
	return result, nil
}

// SeekManifestSprite reports the rendition whose seek manifest a ready
// scrubber sprite of the current recipe lets the server request.
func SeekManifestSprite(asset GeneratedAsset) (string, bool) {
	if asset.Type != string(SeekAssetSprite) || asset.Status != string(GeneratedAssetReady) ||
		asset.GeneratorVersion != spriteGeneratorVersion {
		return "", false
	}
	var identity seekAssetIdentityParameters
	if json.Unmarshal(asset.Parameters, &identity) != nil || strings.TrimSpace(identity.RenditionID) == "" {
		return "", false
	}
	return identity.RenditionID, true
}

type GeneratedAssetAttempt struct {
	ID, AssetID, JobID, Executor, CapabilityKey, Status string
	Attempt                                             int64
	Error                                               JobError
	StartedAt                                           time.Time
	CompletedAt                                         *time.Time
}

type GeneratedAssetWork struct {
	Asset        GeneratedAsset
	Locations    []InspectionLocation
	StorageKey   string
	SourceSHA256 string
	// FallbackStarvations is how many attempts in a row before this one
	// failed as FingerprintFallbackStarved.
	FallbackStarvations int64
	// Inspected is the source blob's completed media inspection, read for a
	// sprite only (its single-pass gate needs the codec); zero
	// when the blob is not inspected yet.
	Inspected InspectedVideo
}

// InspectedVideo is what a blob's completed media inspection recorded of its
// container and first video stream, in FFprobe's names (format_name,
// codec_name).
type InspectedVideo struct {
	Container, Codec string
}

type generatedAssetRequest struct {
	AssetID                 string   `json:"assetId"`
	Interactive             bool     `json:"interactive,omitempty"`
	SceneOpen               bool     `json:"sceneOpen,omitempty"`
	SceneOpenAccount        string   `json:"sceneOpenAccount,omitempty"`
	PHashBackfill           bool     `json:"phashBackfill,omitempty"`
	PreviewRefresh          bool     `json:"previewRefresh,omitempty"`
	PreviewOnView           bool     `json:"previewOnView,omitempty"`
	PlaybackPreviewRefresh  bool     `json:"playbackPreviewRefresh,omitempty"`
	MetadataRefreshSceneIDs []string `json:"metadataRefreshSceneIds,omitempty"`
}
type thumbnailIdentityParameters struct {
	Framing       *ArtworkFraming `json:"framing,omitempty"`
	Width         int64           `json:"width"`
	Height        int64           `json:"height"`
	TimestampMS   int64           `json:"timestampMs"`
	RecipeVersion string          `json:"recipeVersion,omitempty"`
	// PickFromMS and PickDurationMS are a picked frame cover's candidates.
	PickFromMS     []int64 `json:"pickFromMs,omitempty"`
	PickDurationMS int64   `json:"pickDurationMs,omitempty"`
	// Format and NoUpscale are omitted when unset, so every JPEG
	// thumbnail's identity is unchanged.
	Format    string `json:"format,omitempty"`
	NoUpscale bool   `json:"noUpscale,omitempty"`
	// Crop and Square are omitted when unset, so every earlier PNG and JPEG
	// thumbnail's identity is unchanged.
	Crop   *ImageCrop `json:"crop,omitempty"`
	Square bool       `json:"square,omitempty"`
}
type clipIdentityParameters struct {
	Width, Height, StartMS, DurationMS int64
}

const generatedAssetColumns = `id, library_id, blob_id, asset_type, generator_version, parameters_json,
	identity_digest, status, COALESCE(checksum, ''), COALESCE(size_bytes, 0), attempt_count,
	COALESCE(error_code, ''), COALESCE(error_message, ''), COALESCE(job_id, ''), stale_at,
	completed_at, created_at, updated_at, COALESCE(reopen_count, 0)`

func (database *Database) RequestThumbnail(ctx context.Context, libraryID, blobID, idempotencyKey string,
	params ThumbnailParameters) (GeneratedAsset, Job, bool, error) {
	database.generatedAssetRequests.Lock()
	defer database.generatedAssetRequests.Unlock()
	var lastErr error
	for attempt := 0; attempt < 8; attempt++ {
		asset, job, created, err := database.requestThumbnailOnce(ctx, libraryID, blobID, idempotencyKey, params)
		if err == nil || !generatedAssetRequestConflict(err) {
			return asset, job, created, err
		}
		lastErr = err
		timer := time.NewTimer(time.Duration(attempt+1) * 5 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return GeneratedAsset{}, Job{}, false, ctx.Err()
		case <-timer.C:
		}
	}
	return GeneratedAsset{}, Job{}, false, fmt.Errorf("retry concurrent generated asset request: %w", lastErr)
}

func (database *Database) RequestClip(ctx context.Context, libraryID, blobID, idempotencyKey string,
	params ClipParameters) (GeneratedAsset, Job, bool, error) {
	database.generatedAssetRequests.Lock()
	defer database.generatedAssetRequests.Unlock()
	var lastErr error
	for attempt := 0; attempt < 8; attempt++ {
		asset, job, created, err := database.requestClipOnce(ctx, libraryID, blobID, idempotencyKey, params)
		if err == nil || !generatedAssetRequestConflict(err) {
			return asset, job, created, err
		}
		lastErr = err
		timer := time.NewTimer(time.Duration(attempt+1) * 5 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return GeneratedAsset{}, Job{}, false, ctx.Err()
		case <-timer.C:
		}
	}
	return GeneratedAsset{}, Job{}, false, fmt.Errorf("retry concurrent clip request: %w", lastErr)
}

func (database *Database) RequestSeekAsset(ctx context.Context, libraryID, blobID, idempotencyKey string,
	params SeekAssetParameters) (GeneratedAsset, Job, bool, error) {
	database.generatedAssetRequests.Lock()
	defer database.generatedAssetRequests.Unlock()
	if strings.TrimSpace(libraryID) == "" || strings.TrimSpace(blobID) == "" ||
		strings.TrimSpace(idempotencyKey) == "" || strings.TrimSpace(params.RenditionID) == "" ||
		!validSeekAssetKind(params.Kind) || !validSeekAssetRequestFields(params) {
		return GeneratedAsset{}, Job{}, false, ErrGeneratedAssetInvalid
	}
	identity, err := database.resolveSeekAssetIdentity(ctx, libraryID, blobID, params)
	if err != nil {
		return GeneratedAsset{}, Job{}, false, err
	}
	parameters, err := json.Marshal(identity)
	if err != nil {
		return GeneratedAsset{}, Job{}, false, fmt.Errorf("encode seek asset parameters: %w", err)
	}
	version := seekAssetGeneratorVersion(params.Kind)
	if params.PreviewRefresh && identity.PreviewWindow == "" {
		return GeneratedAsset{}, Job{}, false, ErrGeneratedAssetInvalid
	}
	if params.Kind == SeekAssetPreview && identity.PreviewWindow == "" {
		version = explicitPreviewGeneratorVersion
	}
	asset, job, created, err := database.requestGeneratedAsset(ctx, libraryID, blobID, idempotencyKey, string(params.Kind),
		version, parameters, params.RenditionID, seekRequestPriority(params),
		params.Kind == SeekAssetFingerprint && params.PHashBackfill)
	if err == nil && params.MetadataRefreshSceneID != "" {
		job, err = database.attachFingerprintMetadataRefresh(ctx, asset, job, params.MetadataRefreshSceneID)
	}
	return asset, job, created, err
}

// RegenerateSceneFingerprint regenerates a fingerprint asset interactively,
// as RegenerateThumbnail does, and asks for a stash-box match of sceneID
// once the fingerprint is ready.
func (database *Database) RegenerateSceneFingerprint(ctx context.Context, libraryID, assetID, idempotencyKey,
	sceneID string) (GeneratedAsset, Job, bool, error) {
	asset, job, created, err := database.regenerateThumbnail(ctx, libraryID, assetID, idempotencyKey, priorityInteractive, time.Time{}, nil)
	if err == nil {
		job, err = database.attachFingerprintMetadataRefresh(ctx, asset, job, sceneID)
	}
	return asset, job, created, err
}

// attachFingerprintMetadataRefresh adds sceneID to the fingerprint job's
// metadataRefreshSceneIds, keeping the requested scene out of the hashed job
// identity. It also attaches to a fingerprint that was already running. A
// fingerprint that is no longer pending or running is left as it is.
func (database *Database) attachFingerprintMetadataRefresh(ctx context.Context, asset GeneratedAsset, job Job, sceneID string) (Job, error) {
	if asset.Type != string(SeekAssetFingerprint) ||
		(asset.Status != string(GeneratedAssetPending) && asset.Status != string(GeneratedAssetRunning)) {
		return job, nil
	}
	if !isUUID(sceneID) {
		return Job{}, ErrGeneratedAssetInvalid
	}
	var belongs bool
	if err := database.sql.QueryRowContext(ctx, database.bind(`SELECT EXISTS (SELECT 1 FROM scenes
		JOIN editions ON editions.scene_id=scenes.id JOIN presentations ON presentations.edition_id=editions.id
		JOIN renditions ON renditions.presentation_id=presentations.id
		WHERE scenes.library_id=? AND scenes.id=? AND renditions.blob_id=?)`),
		asset.LibraryID, sceneID, asset.BlobID).Scan(&belongs); err != nil {
		return Job{}, fmt.Errorf("validate fingerprint metadata refresh: %w", err)
	}
	if !belongs {
		return Job{}, ErrGeneratedAssetInvalid
	}
	for attempt := 0; attempt < 3; attempt++ {
		current, err := database.GetJob(ctx, job.LibraryID, job.ID)
		if err != nil {
			return Job{}, err
		}
		var request generatedAssetRequest
		if err := json.Unmarshal(current.RequestJSON, &request); err != nil {
			return Job{}, err
		}
		for _, existing := range request.MetadataRefreshSceneIDs {
			if existing == sceneID {
				return current, nil
			}
		}
		request.MetadataRefreshSceneIDs = append(request.MetadataRefreshSceneIDs, sceneID)
		encoded, _ := json.Marshal(request)
		result, err := database.sql.ExecContext(ctx, database.bind(`UPDATE operational_jobs SET request_json=?
			WHERE id=? AND library_id=? AND request_json=?`), string(encoded), job.ID, job.LibraryID, string(current.RequestJSON))
		if err != nil {
			return Job{}, fmt.Errorf("attach fingerprint metadata refresh: %w", err)
		}
		count, err := result.RowsAffected()
		if err != nil {
			return Job{}, err
		}
		if count == 1 {
			return database.GetJob(ctx, job.LibraryID, job.ID)
		}
	}
	return Job{}, ErrJobConflict
}

func (database *Database) RequestTranscodedRendition(ctx context.Context, libraryID, idempotencyKey string,
	params TranscodedRenditionParameters) (GeneratedAsset, Job, bool, error) {
	database.generatedAssetRequests.Lock()
	defer database.generatedAssetRequests.Unlock()
	if strings.TrimSpace(libraryID) == "" || strings.TrimSpace(idempotencyKey) == "" ||
		strings.TrimSpace(params.RenditionID) == "" {
		return GeneratedAsset{}, Job{}, false, ErrGeneratedAssetInvalid
	}
	var source transcode.Source
	var presentation transcode.Presentation
	var blobID string
	var durationMS, bitDepth int64
	err := database.sql.QueryRowContext(ctx, database.bind(`SELECT rendition.blob_id,rendition.container,
		rendition.video_codec,rendition.audio_codec,rendition.subtitle_codec,rendition.hdr_format,
		rendition.width,rendition.height,rendition.bitrate,rendition.duration_ms,rendition.bit_depth,
		presentation.kind,presentation.projection,presentation.stereo_layout,presentation.horizontal_fov,presentation.vertical_fov
		FROM renditions rendition JOIN presentations presentation ON presentation.id=rendition.presentation_id
		JOIN editions edition ON edition.id=presentation.edition_id JOIN scenes scene ON scene.id=edition.scene_id
		WHERE scene.library_id=? AND rendition.id=?`), libraryID, params.RenditionID).Scan(&blobID,
		&source.Container, &source.VideoCodec, &source.AudioCodec, &source.SubtitleCodec, &source.HDRFormat,
		&source.Width, &source.Height, &source.Bitrate, &durationMS, &bitDepth, &presentation.Kind,
		&presentation.Projection, &presentation.StereoLayout, &presentation.HorizontalFOV, &presentation.VerticalFOV)
	if errors.Is(err, sql.ErrNoRows) {
		return GeneratedAsset{}, Job{}, false, ErrGeneratedAssetNotFound
	}
	if err != nil {
		return GeneratedAsset{}, Job{}, false, fmt.Errorf("resolve generated rendition source: %w", err)
	}
	derived2D, presentationOK := transcode.RequiresDerived2D(presentation, params.Client, params.Projections,
		params.StereoLayouts, params.VRViewModes)
	if derived2D {
		if _, filterErr := transcode.Derived2DFilter(presentation, transcode.Derived2DSize{}); filterErr != nil {
			return GeneratedAsset{}, Job{}, false, ErrGeneratedAssetInvalid
		}
		params.Client.ForceVideoTranscode = true
	}
	plan, ok := transcode.Resolve(source, params.Client)
	if !presentationOK || !ok || plan.Intent != transcode.IntentTranscode || durationMS < 1 {
		return GeneratedAsset{}, Job{}, false, ErrGeneratedAssetInvalid
	}
	if derived2D && !transcode.ApplyDerived2DEnvelope(&plan, presentation) {
		return GeneratedAsset{}, Job{}, false, ErrGeneratedAssetInvalid
	}
	plan.ExpectedDurationMS = durationMS
	identity := transcodedRenditionIdentity{RenditionID: params.RenditionID, DurationMS: durationMS,
		Width: min(source.Width, params.Client.MaxWidth), Height: min(source.Height, params.Client.MaxHeight),
		Bitrate: min(source.Bitrate, params.Client.MaxBitrate), BitDepth: bitDepth, StreamPlan: transcode.IdentityPlan(plan),
		Presentation: presentation, Derived2D: derived2D}
	parameters, err := json.Marshal(identity)
	if err != nil {
		return GeneratedAsset{}, Job{}, false, fmt.Errorf("encode generated rendition plan: %w", err)
	}
	return database.requestGeneratedAsset(ctx, libraryID, blobID, idempotencyKey, "transcoded_rendition",
		transcodedRenditionGeneratorVersion, parameters, params.RenditionID, priorityBackground, false)
}

// seekRequestPriority is the priority a seek asset request asks at.
func seekRequestPriority(params SeekAssetParameters) requestPriority {
	if !params.Interactive && params.SceneOpen {
		priority := sceneOpenPriority(params.SceneOpenAccount)
		priority.playbackPreviewRefresh = params.PreviewRefresh
		return priority
	}
	if params.PreviewRefresh && !params.Interactive {
		if params.PreviewOnView {
			return priorityViewedPreview
		}
		return priorityPreviewRefresh
	}
	return priorityOf(params.Interactive)
}

func validSeekAssetRequestFields(params SeekAssetParameters) bool {
	recipe, valid := seekAssetRecipes[params.Kind]
	return valid && recipe.ValidateRequest(params)
}

func validSeekAssetKind(kind SeekAssetKind) bool {
	_, valid := seekAssetRecipes[kind]
	return valid
}

func seekAssetGeneratorVersion(kind SeekAssetKind) string {
	if kind == SeekAssetFingerprint {
		// New pHash work always computes the preferred recipe.
		return preferredPHashGenerator()
	}
	return seekAssetRecipes[kind].GeneratorVersion
}

const (
	previewSegmentCount      = 12
	previewSegmentDurationMS = 750
	previewLegacyClipMS      = 10_000
)

type previewSample struct {
	StartMS, DurationMS int64
}

// previewUsesSourceSamples recognizes the historical "clip from the start" request
// and replaces it with samples spread across the rendition.
func previewUsesSourceSamples(params SeekAssetParameters, sourceDurationMS int64) bool {
	if params.StartMS != 0 || sourceDurationMS < 1 {
		return false
	}
	legacy := sourceDurationMS
	if legacy > previewLegacyClipMS {
		legacy = previewLegacyClipMS
	}
	return params.DurationMS == legacy
}

func (database *Database) resolveSeekAssetIdentity(ctx context.Context, libraryID, blobID string,
	params SeekAssetParameters) (seekAssetIdentityParameters, error) {
	var sourceDurationMS int64
	err := database.sql.QueryRowContext(ctx, database.bind(`SELECT rendition.duration_ms
		FROM renditions rendition JOIN presentations presentation ON presentation.id=rendition.presentation_id
		JOIN editions edition ON edition.id=presentation.edition_id JOIN scenes scene ON scene.id=edition.scene_id
		WHERE scene.library_id=? AND rendition.id=? AND rendition.blob_id=?`),
		libraryID, params.RenditionID, blobID).Scan(&sourceDurationMS)
	if errors.Is(err, sql.ErrNoRows) {
		return seekAssetIdentityParameters{}, ErrGeneratedAssetNotFound
	}
	if err != nil {
		return seekAssetIdentityParameters{}, fmt.Errorf("resolve seek asset rendition: %w", err)
	}
	if sourceDurationMS < 1 {
		return seekAssetIdentityParameters{}, ErrGeneratedAssetInvalid
	}
	identity := seekAssetIdentityParameters{RenditionID: params.RenditionID, SpriteAssetID: params.SpriteAssetID,
		Width: params.Width, Height: params.Height, StartMS: params.StartMS, DurationMS: sourceDurationMS,
		IntervalMS: params.IntervalMS, Columns: params.Columns, Rows: params.Rows}
	if params.Kind == SeekAssetStereoPreview {
		layout, err := database.planStereoPreview(ctx, libraryID, blobID, params)
		if err != nil {
			return seekAssetIdentityParameters{}, err
		}
		identity.Stereo = &layout
		identity.Width, identity.Height = layout.FrameWidth(), layout.FrameHeight()
	}
	if params.Kind == SeekAssetPreview || params.Kind == SeekAssetStereoPreview {
		identity.DurationMS = params.DurationMS
		if previewUsesSourceSamples(params, sourceDurationMS) {
			sampling, err := database.previewSampling(ctx)
			if err != nil {
				return seekAssetIdentityParameters{}, err
			}
			samples := windowedPreviewSamples(sourceDurationMS, sampling)
			identity.PreviewWindow = sampling.key()
			identity.StartMS = 0
			identity.SegmentStarts = make([]int64, len(samples))
			identity.DurationMS = 0
			for index, sample := range samples {
				identity.SegmentStarts[index] = sample.StartMS
				identity.DurationMS += sample.DurationMS
			}
			identity.SegmentCount = int64(len(samples))
			identity.SegmentMS = previewSegmentDurationMS
			if len(samples) == 1 {
				identity.SegmentMS = samples[0].DurationMS
			}
		}
	}
	if params.Kind == SeekAssetHeatmap && identity.IntervalMS == 0 {
		identity.IntervalMS = max(int64(1_000), (sourceDurationMS+99)/100)
	}
	if (params.Kind == SeekAssetPreview || params.Kind == SeekAssetStereoPreview) &&
		(params.StartMS > sourceDurationMS || params.DurationMS > sourceDurationMS-params.StartMS) {
		return seekAssetIdentityParameters{}, ErrGeneratedAssetInvalid
	}
	if params.Kind == SeekAssetVTT {
		var spriteType, spriteStatus, spriteParametersJSON string
		err := database.sql.QueryRowContext(ctx, database.bind(`SELECT asset_type,status,parameters_json FROM generated_assets
			WHERE library_id=? AND id=? AND blob_id=?`), libraryID, params.SpriteAssetID, blobID).
			Scan(&spriteType, &spriteStatus, &spriteParametersJSON)
		if errors.Is(err, sql.ErrNoRows) {
			return seekAssetIdentityParameters{}, ErrGeneratedAssetInvalid
		}
		if err != nil {
			return seekAssetIdentityParameters{}, fmt.Errorf("resolve VTT sprite asset: %w", err)
		}
		if spriteType != string(SeekAssetSprite) || spriteStatus != string(GeneratedAssetReady) {
			return seekAssetIdentityParameters{}, ErrGeneratedAssetInvalid
		}
		var spriteIdentity seekAssetIdentityParameters
		if err := json.Unmarshal([]byte(spriteParametersJSON), &spriteIdentity); err != nil {
			return seekAssetIdentityParameters{}, fmt.Errorf("decode VTT sprite parameters: %w", err)
		}
		if spriteIdentity.RenditionID != params.RenditionID {
			return seekAssetIdentityParameters{}, ErrGeneratedAssetInvalid
		}
		identity.Width = spriteIdentity.Width
		identity.Height = spriteIdentity.Height
		identity.DurationMS = spriteIdentity.DurationMS
		identity.IntervalMS = spriteIdentity.IntervalMS
		identity.Columns = spriteIdentity.Columns
		identity.Rows = spriteIdentity.Rows
	}
	if params.Kind == SeekAssetVideo {
		if identity, err = database.resolveSeekVideoIdentity(ctx, identity); err != nil {
			return seekAssetIdentityParameters{}, err
		}
	}
	if params.Kind == SeekAssetHeatmap {
		timelineJSON, _ := json.Marshal([]any{params.RenditionID, sourceDurationMS, identity.IntervalMS, heatmapGeneratorVersion})
		digest := sha256.Sum256(timelineJSON)
		identity.TimelineDigest = hex.EncodeToString(digest[:])
	}
	if err := validateSeekAssetIdentity(params.Kind, identity); err != nil {
		return seekAssetIdentityParameters{}, err
	}
	return identity, nil
}

// CountActiveStereoPreviewJobs counts queued and running stereo preview jobs,
// stopping at limit. The presentation walk requests new stereo previews only
// while this stays below its backlog bound, so the backfill of existing VR
// scenes drips into the background lane instead of queueing every scene at
// once.
func (database *Database) CountActiveStereoPreviewJobs(ctx context.Context, limit int) (int, error) {
	if limit < 1 || limit > maxPresentationTargetWindow {
		return 0, ErrGeneratedAssetInvalid
	}
	var count int
	if err := database.sql.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM (SELECT 1 FROM operational_jobs jobs
		JOIN generated_assets assets ON assets.job_id=jobs.id
		WHERE jobs.job_type=? AND jobs.status IN (?,?) AND assets.asset_type=? AND assets.status IN (?,?) LIMIT ?) active`),
		JobTypeGeneratedAsset, JobQueued, JobRunning, SeekAssetStereoPreview, GeneratedAssetPending,
		GeneratedAssetRunning, limit).Scan(&count); err != nil {
		return 0, fmt.Errorf("count active stereo preview jobs: %w", err)
	}
	return count, nil
}

// CountActiveSceneOpenAssetJobs counts, up to limit, the generated asset jobs
// a scene's playback queued (JobRequestSceneOpen) that are queued or
// running, so the scene-open bound holds across restarts. The
// interactive predicate lets it read the interactive asset index: scene-open
// requests are interactive ones.
func (database *Database) CountActiveSceneOpenAssetJobs(ctx context.Context, limit int) (int, error) {
	if limit < 1 || limit > maxPresentationTargetWindow {
		return 0, ErrGeneratedAssetInvalid
	}
	var count int
	if err := database.sql.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM (SELECT 1 FROM operational_jobs
		WHERE job_type=? AND status IN (?,?) AND `+interactiveAssetJobSQL+` AND `+sceneOpenAssetJobSQL+` LIMIT ?) active`),
		JobTypeGeneratedAsset, JobQueued, JobRunning, limit).Scan(&count); err != nil {
		return 0, fmt.Errorf("count active scene open asset jobs: %w", err)
	}
	return count, nil
}

// CountActiveSceneOpenAssetJobsForAccount is CountActiveSceneOpenAssetJobs
// for the jobs account's playback asked for: the per-account
// bound, counted in storage so it holds across restarts.
func (database *Database) CountActiveSceneOpenAssetJobsForAccount(ctx context.Context, account string,
	limit int) (int, error) {
	if limit < 1 || limit > maxPresentationTargetWindow {
		return 0, ErrGeneratedAssetInvalid
	}
	var count int
	if err := database.sql.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM (SELECT 1 FROM operational_jobs
		WHERE job_type=? AND status IN (?,?) AND `+interactiveAssetJobSQL+` AND `+sceneOpenAssetJobSQL+`
		AND request_json LIKE ? LIMIT ?) active`), JobTypeGeneratedAsset, JobQueued, JobRunning,
		likeFragment(sceneOpenAccountFragment(account)), limit).Scan(&count); err != nil {
		return 0, fmt.Errorf("count an account's active scene open asset jobs: %w", err)
	}
	return count, nil
}

// ErrStereoPreviewUnavailable is the error of a stereo preview request for a
// rendition whose presentation is mono, flat, or a projection without a
// center region.
var ErrStereoPreviewUnavailable = fmt.Errorf("%w: rendition has no stereo preview", ErrGeneratedAssetInvalid)

// planStereoPreview plans the stereo preview of a rendition from its frame
// size and its presentation's projection, stereo layout and eye regions.
func (database *Database) planStereoPreview(ctx context.Context, libraryID, blobID string,
	params SeekAssetParameters) (stereopreview.Layout, error) {
	var presentation Presentation
	var width, height int64
	var renderingJSON string
	err := database.sql.QueryRowContext(ctx, database.bind(`SELECT rendition.width,rendition.height,
		presentation.projection,presentation.stereo_layout,presentation.eye_order,presentation.lens_profile,
		presentation.horizontal_fov,presentation.vertical_fov,presentation.rendering_metadata_json
		FROM renditions rendition JOIN presentations presentation ON presentation.id=rendition.presentation_id
		JOIN editions edition ON edition.id=presentation.edition_id JOIN scenes scene ON scene.id=edition.scene_id
		WHERE scene.library_id=? AND rendition.id=? AND rendition.blob_id=?`), libraryID, params.RenditionID, blobID).
		Scan(&width, &height, &presentation.Projection, &presentation.StereoLayout, &presentation.EyeOrder,
			&presentation.LensProfile, &presentation.HorizontalFOV, &presentation.VerticalFOV, &renderingJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return stereopreview.Layout{}, ErrGeneratedAssetNotFound
	}
	if err != nil {
		return stereopreview.Layout{}, fmt.Errorf("resolve stereo preview presentation: %w", err)
	}
	if !stereopreview.Eligible(presentation.Projection, presentation.StereoLayout, presentation.LensProfile) {
		return stereopreview.Layout{}, ErrStereoPreviewUnavailable
	}
	rendering, err := decodePresentationRendering(renderingJSON, presentation)
	if err != nil {
		return stereopreview.Layout{}, ErrStereoPreviewUnavailable
	}
	region := func(value PresentationTextureRegion) stereopreview.Region {
		return stereopreview.Region{U: value.U, V: value.V, Width: value.Width, Height: value.Height}
	}
	// A fisheye eye's equidistant calibration; any other lens model leaves
	// the plan to the lens's own field of view.
	lens := func(value PresentationLensCalibration) stereopreview.Lens {
		if value.Model != "equidistant_v1" {
			return stereopreview.Lens{}
		}
		return stereopreview.Lens{FocalScale: value.FocalScale, CenterX: value.CenterX, CenterY: value.CenterY,
			RadiusX: value.RadiusX, RadiusY: value.RadiusY, Coefficients: value.Coefficients}
	}
	cropDegrees := params.CropDegrees
	if cropDegrees == 0 {
		cropDegrees = stereopreview.DefaultCropDegrees
	}
	layout, err := stereopreview.Plan(stereopreview.Source{Width: width, Height: height,
		Projection: presentation.Projection, StereoLayout: presentation.StereoLayout, EyeOrder: presentation.EyeOrder,
		LensProfile: presentation.LensProfile,
		LeftEye:     region(rendering.LeftEyeRegion), RightEye: region(rendering.RightEyeRegion),
		LeftLens: lens(rendering.LeftLens), RightLens: lens(rendering.RightLens)}, params.Width, cropDegrees)
	if err != nil {
		return stereopreview.Layout{}, fmt.Errorf("%w: %v", ErrStereoPreviewUnavailable, err)
	}
	return layout, nil
}

func validateSeekAssetIdentity(kind SeekAssetKind, params seekAssetIdentityParameters) error {
	recipe, valid := seekAssetRecipes[kind]
	if !valid || !recipe.Validate(params) {
		return ErrGeneratedAssetInvalid
	}
	return nil
}

func validSeekGeometry(params seekAssetIdentityParameters) bool {
	return params.Width >= 16 && params.Width <= 1920 && params.Height >= 16 && params.Height <= 1080
}

func (database *Database) requestClipOnce(ctx context.Context, libraryID, blobID, idempotencyKey string,
	params ClipParameters) (GeneratedAsset, Job, bool, error) {
	if strings.TrimSpace(libraryID) == "" || strings.TrimSpace(idempotencyKey) == "" ||
		strings.TrimSpace(blobID) == "" || params.Width < 2 || params.Width > 4096 ||
		params.Height < 2 || params.Height > 4096 || params.StartMS < 0 ||
		params.DurationMS < 250 || params.DurationMS > 30_000 {
		return GeneratedAsset{}, Job{}, false, ErrGeneratedAssetInvalid
	}
	parameters, _ := json.Marshal(clipIdentityParameters{params.Width, params.Height, params.StartMS, params.DurationMS})
	return database.requestGeneratedAsset(ctx, libraryID, blobID, idempotencyKey, "clip", clipGeneratorVersion, parameters, "", priorityOf(params.Interactive), false)
}

func (database *Database) requestGeneratedAsset(ctx context.Context, libraryID, blobID, idempotencyKey,
	assetType, generatorVersion string, parameters json.RawMessage, renditionID string, priority requestPriority,
	phashBackfill bool) (GeneratedAsset, Job, bool, error) {
	interactive := priority.interactive()
	var blobSHA string
	err := database.sql.QueryRowContext(ctx, database.bind(`SELECT mb.sha256 FROM media_blobs mb WHERE mb.id=? AND (
		EXISTS (SELECT 1 FROM file_locations fl JOIN library_sources ls ON ls.id=fl.source_id
			WHERE fl.blob_id=mb.id AND fl.library_id=? AND fl.available=? AND ls.enabled=?) OR
		EXISTS (SELECT 1 FROM archive_image_locations ail JOIN file_locations fl ON fl.id=ail.archive_location_id
			JOIN library_sources ls ON ls.id=ail.source_id WHERE ail.member_blob_id=mb.id AND ail.library_id=?
			AND ail.available=? AND fl.available=? AND ls.enabled=?))`),
		blobID, libraryID, true, true, libraryID, true, true, true).Scan(&blobSHA)
	if errors.Is(err, sql.ErrNoRows) {
		return GeneratedAsset{}, Job{}, false, ErrGeneratedAssetNotFound
	}
	if err != nil {
		return GeneratedAsset{}, Job{}, false, fmt.Errorf("find generated asset source: %w", err)
	}
	digestBytes := sha256.Sum256([]byte(blobSHA + "\x00" + assetType + "\x00" + generatorVersion + "\x00" + string(parameters)))
	digest := hex.EncodeToString(digestBytes[:])
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return GeneratedAsset{}, Job{}, false, fmt.Errorf("begin generated asset request: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	existing, err := scanGeneratedAsset(tx.QueryRowContext(ctx, database.bind(`SELECT `+generatedAssetColumns+
		` FROM generated_assets WHERE library_id=? AND identity_digest=?`), libraryID, digest))
	if err == nil {
		job, jobErr := database.generatedAssetJob(ctx, tx, existing.JobID)
		if jobErr != nil {
			return GeneratedAsset{}, Job{}, false, jobErr
		}
		if interactive && existing.Status == string(GeneratedAssetPending) && job.Status == JobQueued &&
			requestPriorityOf(string(job.RequestJSON)) < priority.rank {
			// No request-key lookup here: the promotion is keyed
			// by the job it replaces, never by the request's key, so it cannot
			// repeat one; and the walk's, a repair's and a scene open's keys
			// are reused for new work, which a lookup would answer with an old
			// job instead of promoting the one now queued.
			if priority.isPreviewReplacement() {
				if err := reservePreviewReplacement(ctx, tx, libraryID, blobID, renditionID, assetType,
					parameters, priority, job.ID); err != nil {
					return GeneratedAsset{}, Job{}, false, err
				}
			}
			now := time.Now().UTC()
			_, cancelled, cancelErr := database.cancelReprioritizedJobTx(ctx, tx, job.ID, now)
			if cancelErr != nil {
				return GeneratedAsset{}, Job{}, false, fmt.Errorf("replace queued generated asset job: %w", cancelErr)
			}
			if cancelled {
				requestJSON, _ := json.Marshal(priority.request(existing.ID, false))
				promoted, insertErr := database.insertJobTx(ctx, tx, CreateJobParams{LibraryID: libraryID,
					Type: JobTypeGeneratedAsset, IdempotencyKey: generatedAssetJobKey("promote", existing.ID, job.ID),
					MaxAttempts: 3, ProgressTotal: 1, ProgressUnit: "asset", RequestJSON: requestJSON})
				if insertErr != nil {
					return GeneratedAsset{}, Job{}, false, fmt.Errorf("create interactive generated asset job: %w", insertErr)
				}
				if _, eventErr := database.appendJobEventTx(ctx, tx, &promoted, "queued",
					json.RawMessage(priority.queueReason())); eventErr != nil {
					return GeneratedAsset{}, Job{}, false, fmt.Errorf("record interactive generated asset queue: %w", eventErr)
				}
				updated, updateErr := tx.ExecContext(ctx, database.bind(`UPDATE generated_assets SET job_id=?,updated_at=?
					WHERE id=? AND job_id=? AND status=?`), promoted.ID, formatTime(now), existing.ID, job.ID,
					GeneratedAssetPending)
				if updateErr != nil {
					return GeneratedAsset{}, Job{}, false, fmt.Errorf("attach interactive generated asset job: %w", updateErr)
				}
				attached, err := updated.RowsAffected()
				if err != nil {
					return GeneratedAsset{}, Job{}, false, fmt.Errorf("read interactive generated asset attachment: %w", err)
				}
				if attached != 1 {
					return GeneratedAsset{}, Job{}, false, ErrGeneratedAssetInvalid
				}
				if assetType == string(SeekAssetFingerprint) {
					if supersedeErr := database.supersedeQueuedFingerprintAssetsTx(ctx, tx, libraryID, blobID,
						existing.ID, now); supersedeErr != nil {
						return GeneratedAsset{}, Job{}, false, supersedeErr
					}
				} else if !priority.isPreviewReplacement() && !priority.keepsBackground {
					if err := database.supersedeQueuedBackgroundAssetsTx(ctx, tx, libraryID, blobID,
						assetType, existing.ID, now); err != nil {
						return GeneratedAsset{}, Job{}, false, err
					}
				}
				if err := tx.Commit(); err != nil {
					return GeneratedAsset{}, Job{}, false, fmt.Errorf("commit interactive generated asset job: %w", err)
				}
				existing.JobID = promoted.ID
				existing.UpdatedAt = now
				return existing, promoted, true, nil
			}
		}
		if interactive && !priority.isPreviewReplacement() && !priority.keepsBackground &&
			assetType != string(SeekAssetFingerprint) {
			if supersedeErr := database.supersedeQueuedBackgroundAssetsTx(ctx, tx, libraryID, blobID,
				assetType, existing.ID, time.Now().UTC()); supersedeErr != nil {
				return GeneratedAsset{}, Job{}, false, supersedeErr
			}
		}
		if err := tx.Commit(); err != nil {
			return GeneratedAsset{}, Job{}, false, fmt.Errorf("commit generated asset promotion: %w", err)
		}
		return existing, job, false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return GeneratedAsset{}, Job{}, false, fmt.Errorf("find generated asset: %w", err)
	}
	if priority.isPreviewReplacement() {
		if err := reservePreviewReplacement(ctx, tx, libraryID, blobID, renditionID, assetType, parameters, priority, ""); err != nil {
			return GeneratedAsset{}, Job{}, false, err
		}
	}
	assetID, err := newUUID()
	if err != nil {
		return GeneratedAsset{}, Job{}, false, err
	}
	now := time.Now().UTC()
	if interactive && assetType == string(SeekAssetFingerprint) {
		if err := database.supersedeQueuedFingerprintAssetsTx(ctx, tx, libraryID, blobID, "", now); err != nil {
			return GeneratedAsset{}, Job{}, false, err
		}
	} else if interactive && !priority.isPreviewReplacement() && !priority.keepsBackground {
		if err := database.supersedeQueuedBackgroundAssetsTx(ctx, tx, libraryID, blobID, assetType, "", now); err != nil {
			return GeneratedAsset{}, Job{}, false, err
		}
	}
	requestJSON, _ := json.Marshal(priority.request(assetID, phashBackfill))
	job, err := database.insertJobTx(ctx, tx, CreateJobParams{LibraryID: libraryID, Type: JobTypeGeneratedAsset,
		IdempotencyKey: generatedAssetJobKey("request", idempotencyKey, digest), MaxAttempts: 3,
		ProgressTotal: 1, ProgressUnit: "asset", RequestJSON: requestJSON})
	if err != nil {
		if isUniqueConstraintError(err) {
			_ = tx.Rollback()
			return database.findGeneratedAssetIdentity(ctx, libraryID, digest)
		}
		return GeneratedAsset{}, Job{}, false, fmt.Errorf("create generated asset job: %w", err)
	}
	if _, err := database.appendJobEventTx(ctx, tx, &job, "queued", json.RawMessage(`{}`)); err != nil {
		return GeneratedAsset{}, Job{}, false, fmt.Errorf("record generated asset queue: %w", err)
	}
	_, err = tx.ExecContext(ctx, database.bind(`INSERT INTO generated_assets
		(id,library_id,blob_id,asset_type,generator_version,parameters_json,identity_digest,status,
		attempt_count,job_id,created_at,updated_at) VALUES (?,?,?,?,?,?,?,?,0,?,?,?)`), assetID,
		libraryID, blobID, assetType, generatorVersion, string(parameters), digest, GeneratedAssetPending,
		job.ID, formatTime(now), formatTime(now))
	if err != nil {
		if isUniqueConstraintError(err) {
			_ = tx.Rollback()
			return database.findGeneratedAssetIdentity(ctx, libraryID, digest)
		}
		return GeneratedAsset{}, Job{}, false, fmt.Errorf("create generated asset: %w", err)
	}
	if renditionID != "" {
		if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO generated_asset_renditions
			(asset_id,rendition_id) VALUES (?,?)`), assetID, renditionID); err != nil {
			return GeneratedAsset{}, Job{}, false, fmt.Errorf("link generated asset rendition: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return GeneratedAsset{}, Job{}, false, fmt.Errorf("commit generated asset request: %w", err)
	}
	return GeneratedAsset{ID: assetID, LibraryID: libraryID, BlobID: blobID, Type: assetType,
		GeneratorVersion: generatorVersion, Parameters: parameters, IdentityDigest: digest,
		Status: string(GeneratedAssetPending), JobID: job.ID, CreatedAt: now, UpdatedAt: now}, job, true, nil
}

func (database *Database) supersedeQueuedFingerprintAssetsTx(ctx context.Context, tx *sql.Tx, libraryID,
	blobID, keepAssetID string, now time.Time) error {
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT assets.id,jobs.id FROM generated_assets assets
		JOIN operational_jobs jobs ON jobs.id=assets.job_id
		WHERE assets.library_id=? AND assets.blob_id=? AND assets.asset_type=? AND assets.status=?
		AND assets.id<>? AND jobs.status=?`), libraryID, blobID, SeekAssetFingerprint, GeneratedAssetPending,
		keepAssetID, JobQueued)
	if err != nil {
		return fmt.Errorf("list superseded fingerprint jobs: %w", err)
	}
	items := make([]queuedAssetJob, 0, 1)
	for rows.Next() {
		var item queuedAssetJob
		if err := rows.Scan(&item.assetID, &item.jobID); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan superseded fingerprint job: %w", err)
		}
		items = append(items, item)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close superseded fingerprint jobs: %w", err)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate superseded fingerprint jobs: %w", err)
	}
	_, err = database.cancelQueuedAssetJobsTx(ctx, tx, items, "Replaced by a current interactive fingerprint request.",
		json.RawMessage(`{"code":"superseded","reason":"interactive_fingerprint"}`), now)
	return err
}

func (database *Database) supersedeQueuedBackgroundAssetsTx(ctx context.Context, tx *sql.Tx, libraryID, blobID,
	assetType, keepAssetID string, now time.Time) error {
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT assets.id,jobs.id,jobs.request_json,assets.parameters_json FROM generated_assets assets
		JOIN operational_jobs jobs ON jobs.id=assets.job_id
		WHERE assets.library_id=? AND assets.blob_id=? AND assets.asset_type=? AND assets.status=?
		AND assets.id<>? AND jobs.status=?`), libraryID, blobID, assetType, GeneratedAssetPending, keepAssetID, JobQueued)
	if err != nil {
		return fmt.Errorf("list superseded background jobs: %w", err)
	}
	items := make([]queuedAssetJob, 0, 1)
	for rows.Next() {
		var item queuedAssetJob
		var requestJSON, parameters string
		if err := rows.Scan(&item.assetID, &item.jobID, &requestJSON, &parameters); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan superseded background job: %w", err)
		}
		if AdmissionLane(assetType, requestJSON, parameters) != AdmissionLaneBackground {
			continue
		}
		items = append(items, item)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close superseded background jobs: %w", err)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate superseded background jobs: %w", err)
	}
	_, err = database.cancelQueuedAssetJobsTx(ctx, tx, items, "Replaced by a current interactive generation request.",
		json.RawMessage(`{"code":"superseded","reason":"interactive_generation"}`), now)
	return err
}

// queuedAssetJob is a pending generated asset and the queued job that would produce it.
type queuedAssetJob struct{ assetID, jobID string }

// A queued job an interactive request replaces ends with this error and event.
var (
	reprioritizedJobError  = JobError{Code: "reprioritized", Message: "Replaced by an interactive request."}
	reprioritizedJobDetail = json.RawMessage(`{"code":"reprioritized","reason":"interactive_request"}`)
)

// cancelReprioritizedJobTx cancels a queued job an interactive job replaces. It
// reports false when the job already started or ended, leaving it alone.
func (database *Database) cancelReprioritizedJobTx(ctx context.Context, tx *sql.Tx, jobID string,
	now time.Time) (Job, bool, error) {
	return database.cancelJobTx(ctx, tx, jobCancellation{JobID: jobID, From: []JobStatus{JobQueued},
		Error: reprioritizedJobError, Detail: reprioritizedJobDetail, At: now})
}

// cancelQueuedAssetJobsTx cancels each job that is still queued and marks its
// asset stale as superseded, returning how many it canceled. A job that
// started meanwhile is left to finish.
func (database *Database) cancelQueuedAssetJobsTx(ctx context.Context, tx *sql.Tx, items []queuedAssetJob,
	message string, detail json.RawMessage, now time.Time) (int64, error) {
	var cancelledCount int64
	for _, item := range items {
		_, cancelled, err := database.cancelJobTx(ctx, tx, jobCancellation{JobID: item.jobID,
			From: []JobStatus{JobQueued}, Error: JobError{Code: "superseded", Message: message}, Detail: detail, At: now})
		if err != nil {
			return cancelledCount, fmt.Errorf("cancel superseded asset job: %w", err)
		}
		if !cancelled {
			continue
		}
		if _, err := tx.ExecContext(ctx, database.bind(`UPDATE generated_assets SET status=?,error_code=?,
			error_message=?,stale_at=?,updated_at=? WHERE id=? AND job_id=? AND status=?`), GeneratedAssetStale,
			"superseded", message, formatTime(now), formatTime(now), item.assetID, item.jobID,
			GeneratedAssetPending); err != nil {
			return cancelledCount, fmt.Errorf("stale superseded asset: %w", err)
		}
		cancelledCount++
	}
	return cancelledCount, nil
}

// currentGeneratorVersions names the generator version each asset type is
// requested with today. An asset of any other version was requested before an
// upgrade replaced its generator, and readers ask for the current one again.
// The pHash generator is the preferred recipe's, so queued work of an older
// recipe is retired while its ready assets keep serving.
func currentGeneratorVersions() map[string]string {
	return map[string]string{
		"thumbnail": thumbnailGeneratorVersion, "clip": clipGeneratorVersion,
		string(SeekAssetPreview): previewGeneratorVersion, string(SeekAssetSprite): spriteGeneratorVersion,
		string(SeekAssetVTT): vttGeneratorVersion, string(SeekAssetFingerprint): preferredPHashGenerator(),
		string(SeekAssetHeatmap): heatmapGeneratorVersion, "transcoded_rendition": transcodedRenditionGeneratorVersion,
		string(SeekAssetStereoPreview): stereoPreviewGeneratorVersion,
		string(SeekAssetVideo):         seekVideoGeneratorVersion,
	}
}

// supersededGeneratorClause matches assets whose type has a current generator
// version that differs from theirs.
func supersededGeneratorClause() (string, []any) {
	currentGeneratorVersions := currentGeneratorVersions()
	types := make([]string, 0, len(currentGeneratorVersions))
	for assetType := range currentGeneratorVersions {
		types = append(types, assetType)
	}
	sort.Strings(types)
	clauses := make([]string, 0, len(types))
	arguments := make([]any, 0, 2*len(types))
	for _, assetType := range types {
		clause := "assets.asset_type=? AND assets.generator_version<>?"
		arguments = append(arguments, assetType, currentGeneratorVersions[assetType])
		if assetType == string(SeekAssetPreview) {
			// Explicit ranges still use v2. Keep v2 montage history as
			// well so the walk recognizes replacements even if no old
			// preview made it to ready.
			clause += " AND assets.generator_version<>?"
			arguments = append(arguments, explicitPreviewGeneratorVersion)
		}
		clauses = append(clauses, "("+clause+")")
	}
	return "(" + strings.Join(clauses, " OR ") + ")", arguments
}

// PruneSupersededGeneratedAssets retires up to limit assets requested with a
// generator version that is no longer current. Their queued jobs are
// canceled, and failed or stale ones, which never stored output, are
// deleted, so the count is of deleted assets. Running jobs finish, and ready
// assets keep serving until replaced.
func (database *Database) PruneSupersededGeneratedAssets(ctx context.Context, now time.Time, limit int) (int64, error) {
	if now.IsZero() || limit < 1 || limit > 10_000 {
		return 0, fmt.Errorf("%w: superseded asset retention parameters are invalid", ErrGeneratedAssetInvalid)
	}
	superseded, arguments := supersededGeneratorClause()
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT assets.id,jobs.id FROM generated_assets assets
		JOIN operational_jobs jobs ON jobs.id=assets.job_id
		WHERE assets.status=? AND jobs.status=? AND `+superseded+` LIMIT ?`),
		append(append([]any{GeneratedAssetPending, JobQueued}, arguments...), limit)...)
	if err != nil {
		return 0, fmt.Errorf("list superseded asset jobs: %w", err)
	}
	items := make([]queuedAssetJob, 0, limit)
	for rows.Next() {
		var item queuedAssetJob
		if err := rows.Scan(&item.assetID, &item.jobID); err != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("scan superseded asset job: %w", err)
		}
		items = append(items, item)
	}
	if err := rows.Close(); err != nil {
		return 0, fmt.Errorf("close superseded asset jobs: %w", err)
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("iterate superseded asset jobs: %w", err)
	}
	if len(items) > 0 {
		tx, err := database.sql.BeginTx(ctx, nil)
		if err != nil {
			return 0, fmt.Errorf("begin superseded asset cancellation: %w", err)
		}
		defer tx.Rollback()
		if _, err := database.cancelQueuedAssetJobsTx(ctx, tx, items,
			"Replaced by a newer generator version.", json.RawMessage(`{"code":"superseded","reason":"generator_version"}`), now); err != nil {
			return 0, err
		}
		if err := tx.Commit(); err != nil {
			return 0, fmt.Errorf("commit superseded asset cancellation: %w", err)
		}
	}
	result, err := database.sql.ExecContext(ctx, database.bind(`DELETE FROM generated_assets WHERE id IN (
		SELECT assets.id FROM generated_assets assets WHERE assets.status IN (?,?) AND COALESCE(assets.error_code,'')<>'video_retired' AND `+superseded+` LIMIT ?)`),
		append(append([]any{GeneratedAssetFailed, GeneratedAssetStale}, arguments...), limit)...)
	if err != nil {
		return 0, fmt.Errorf("delete superseded assets: %w", err)
	}
	deleted, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("count deleted superseded assets: %w", err)
	}
	return deleted, nil
}

// validFrameCoverCandidates is true for a thumbnail without candidates, or
// a frame cover's at most maxFrameCoverCandidates, each inside the video.
func validFrameCoverCandidates(params ThumbnailParameters) bool {
	if len(params.PickFromMS) == 0 {
		return params.PickDurationMS == 0
	}
	if len(params.PickFromMS) > maxFrameCoverCandidates || params.PickDurationMS < 1 || params.Framing != nil {
		return false
	}
	for _, timestamp := range params.PickFromMS {
		if timestamp < 0 || timestamp >= params.PickDurationMS {
			return false
		}
	}
	return true
}

func (database *Database) requestThumbnailOnce(ctx context.Context, libraryID, blobID, idempotencyKey string,
	params ThumbnailParameters) (GeneratedAsset, Job, bool, error) {
	if strings.TrimSpace(libraryID) == "" || strings.TrimSpace(idempotencyKey) == "" ||
		strings.TrimSpace(blobID) == "" || params.Width < 1 || params.Width > 4096 || params.Height < 1 || params.Height > 4096 || params.TimestampMS < 0 || len(params.RecipeVersion) > 64 ||
		!validFrameCoverCandidates(params) || (params.Format != "" && params.Format != ThumbnailFormatPNG) ||
		(params.Format == ThumbnailFormatPNG && (params.Framing != nil || len(params.PickFromMS) > 0 || params.TimestampMS != 0)) ||
		(params.Format != ThumbnailFormatPNG && (params.Crop != nil || params.Square)) ||
		(params.Crop != nil && !params.Crop.Valid()) {
		return GeneratedAsset{}, Job{}, false, ErrGeneratedAssetInvalid
	}
	parameters := thumbnailIdentity(params)
	if params.Interactive {
		priority := priorityInteractive
		if params.KeepQueuedBackground {
			priority = priorityInteractiveBeside
		}
		return database.requestGeneratedAsset(ctx, libraryID, blobID, idempotencyKey, "thumbnail",
			thumbnailGeneratorVersion, parameters, "", priority, false)
	}
	var blobSHA string
	err := database.sql.QueryRowContext(ctx, database.bind(`SELECT mb.sha256 FROM media_blobs mb WHERE mb.id=? AND (
		EXISTS (SELECT 1 FROM file_locations fl JOIN library_sources ls ON ls.id=fl.source_id
			WHERE fl.blob_id=mb.id AND fl.library_id=? AND fl.available=? AND ls.enabled=?) OR
		EXISTS (SELECT 1 FROM archive_image_locations ail JOIN file_locations fl ON fl.id=ail.archive_location_id
			JOIN library_sources ls ON ls.id=ail.source_id WHERE ail.member_blob_id=mb.id AND ail.library_id=?
			AND ail.available=? AND fl.available=? AND ls.enabled=?))`),
		blobID, libraryID, true, true, libraryID, true, true, true).Scan(&blobSHA)
	if errors.Is(err, sql.ErrNoRows) {
		return GeneratedAsset{}, Job{}, false, ErrGeneratedAssetNotFound
	}
	if err != nil {
		return GeneratedAsset{}, Job{}, false, fmt.Errorf("find thumbnail source: %w", err)
	}
	digest := thumbnailIdentityDigest(blobSHA, parameters)
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return GeneratedAsset{}, Job{}, false, fmt.Errorf("begin thumbnail request: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	existing, err := scanGeneratedAsset(tx.QueryRowContext(ctx, database.bind(`SELECT `+generatedAssetColumns+
		` FROM generated_assets WHERE library_id = ? AND identity_digest = ?`), libraryID, digest))
	if err == nil {
		job, jobErr := database.generatedAssetJob(ctx, tx, existing.JobID)
		if jobErr != nil {
			return GeneratedAsset{}, Job{}, false, fmt.Errorf("get generated asset job: %w", jobErr)
		}
		forcedInteractive := params.Interactive
		replaced := false
		if forcedInteractive && existing.Status == string(GeneratedAssetPending) && job.Status == JobQueued &&
			!JobRequestInteractive(string(job.RequestJSON)) {
			promoted, didReplace, promoteErr := database.replaceQueuedJobWithInteractiveTx(ctx, tx, libraryID, existing, job,
				generatedAssetJobKey("request", idempotencyKey, digest), priorityInteractive)
			if promoteErr != nil {
				return GeneratedAsset{}, Job{}, false, promoteErr
			}
			if didReplace {
				job = promoted
				existing.JobID = promoted.ID
				existing.UpdatedAt = time.Now().UTC()
				replaced = true
			}
		}
		if forcedInteractive {
			if supersedeErr := database.supersedeQueuedBackgroundAssetsTx(ctx, tx, libraryID, blobID, "thumbnail",
				existing.ID, time.Now().UTC()); supersedeErr != nil {
				return GeneratedAsset{}, Job{}, false, supersedeErr
			}
			if err := tx.Commit(); err != nil {
				return GeneratedAsset{}, Job{}, false, fmt.Errorf("commit interactive thumbnail job: %w", err)
			}
			return existing, job, replaced, nil
		}
		return existing, job, false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return GeneratedAsset{}, Job{}, false, fmt.Errorf("find generated asset: %w", err)
	}
	assetID, err := newUUID()
	if err != nil {
		return GeneratedAsset{}, Job{}, false, err
	}
	now := time.Now().UTC()
	requestJSON, _ := json.Marshal(generatedAssetRequest{AssetID: assetID, Interactive: params.Interactive})
	job, err := database.insertJobTx(ctx, tx, CreateJobParams{LibraryID: libraryID, Type: JobTypeGeneratedAsset,
		IdempotencyKey: generatedAssetJobKey("request", idempotencyKey, digest), MaxAttempts: 3, ProgressTotal: 1,
		ProgressUnit: "asset", RequestJSON: requestJSON})
	if err != nil {
		if isUniqueConstraintError(err) {
			_ = tx.Rollback()
			return database.findGeneratedAssetIdentity(ctx, libraryID, digest)
		}
		return GeneratedAsset{}, Job{}, false, fmt.Errorf("create generated asset job: %w", err)
	}
	if _, err := database.appendJobEventTx(ctx, tx, &job, "queued", json.RawMessage(`{}`)); err != nil {
		return GeneratedAsset{}, Job{}, false, fmt.Errorf("record generated asset queue: %w", err)
	}
	_, err = tx.ExecContext(ctx, database.bind(`INSERT INTO generated_assets
		(id, library_id, blob_id, asset_type, generator_version, parameters_json, identity_digest, status,
		attempt_count, job_id, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?, ?)`),
		assetID, libraryID, blobID, "thumbnail", thumbnailGeneratorVersion, string(parameters), digest,
		GeneratedAssetPending, job.ID, formatTime(now), formatTime(now))
	if err != nil {
		if isUniqueConstraintError(err) {
			_ = tx.Rollback()
			return database.findGeneratedAssetIdentity(ctx, libraryID, digest)
		}
		return GeneratedAsset{}, Job{}, false, fmt.Errorf("create generated asset: %w", err)
	}
	if params.Interactive {
		if supersedeErr := database.supersedeQueuedBackgroundAssetsTx(ctx, tx, libraryID, blobID, "thumbnail",
			assetID, now); supersedeErr != nil {
			return GeneratedAsset{}, Job{}, false, supersedeErr
		}
	}
	if err := tx.Commit(); err != nil {
		return GeneratedAsset{}, Job{}, false, fmt.Errorf("commit thumbnail request: %w", err)
	}
	asset := GeneratedAsset{ID: assetID, LibraryID: libraryID, BlobID: blobID, Type: "thumbnail",
		GeneratorVersion: thumbnailGeneratorVersion, Parameters: parameters, IdentityDigest: digest,
		Status: string(GeneratedAssetPending), JobID: job.ID, CreatedAt: now, UpdatedAt: now}
	return asset, job, true, nil
}

func generatedAssetRequestConflict(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	return isUniqueConstraintError(err) || strings.Contains(message, "deadlock detected") ||
		strings.Contains(message, "serialization failure") || strings.Contains(message, "lock wait timeout") ||
		strings.Contains(message, "recover concurrent generated asset")
}

func (database *Database) findGeneratedAssetIdentity(ctx context.Context, libraryID, digest string) (GeneratedAsset, Job, bool, error) {
	asset, err := scanGeneratedAsset(database.sql.QueryRowContext(ctx, database.bind(`SELECT `+generatedAssetColumns+
		` FROM generated_assets WHERE library_id=? AND identity_digest=?`), libraryID, digest))
	if err != nil {
		return GeneratedAsset{}, Job{}, false, fmt.Errorf("recover concurrent generated asset request: %w", err)
	}
	job, err := database.generatedAssetJob(ctx, database.sql, asset.JobID)
	if err != nil {
		return GeneratedAsset{}, Job{}, false, fmt.Errorf("recover concurrent generated asset job: %w", err)
	}
	return asset, job, false, nil
}

// generatedAssetJob loads the job an asset names. Job retention deletes
// finished jobs and clears the asset's reference, so an asset without a job
// answers an empty Job rather than an error.
func (database *Database) generatedAssetJob(ctx context.Context, querier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, jobID string) (Job, error) {
	if jobID == "" {
		return Job{}, nil
	}
	job, err := scanJob(querier.QueryRowContext(ctx, database.bind(`SELECT `+jobColumns+` FROM operational_jobs WHERE id=?`), jobID))
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, nil
	}
	return job, err
}

func (database *Database) GetGeneratedAsset(ctx context.Context, libraryID, assetID string) (GeneratedAsset, error) {
	asset, err := scanGeneratedAsset(database.sql.QueryRowContext(ctx, database.bind(`SELECT `+generatedAssetColumns+
		` FROM generated_assets WHERE library_id = ? AND id = ?`), libraryID, assetID))
	if errors.Is(err, sql.ErrNoRows) {
		return GeneratedAsset{}, ErrGeneratedAssetNotFound
	}
	if err != nil {
		return GeneratedAsset{}, fmt.Errorf("get generated asset: %w", err)
	}
	return asset, nil
}

func (database *Database) ListGeneratedAssetAttempts(ctx context.Context, libraryID, assetID string) ([]GeneratedAssetAttempt, error) {
	if _, err := database.GetGeneratedAsset(ctx, libraryID, assetID); err != nil {
		return nil, err
	}
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT id,asset_id,job_id,attempt,executor,capability_key,status,
		COALESCE(error_code,''),COALESCE(error_message,''),started_at,completed_at
		FROM generated_asset_attempts WHERE asset_id=? ORDER BY attempt,id`), assetID)
	if err != nil {
		return nil, fmt.Errorf("list generated asset attempts: %w", err)
	}
	defer rows.Close()
	attempts := []GeneratedAssetAttempt{}
	for rows.Next() {
		var attempt GeneratedAssetAttempt
		var startedAt string
		var completedAt sql.NullString
		if err := rows.Scan(&attempt.ID, &attempt.AssetID, &attempt.JobID, &attempt.Attempt, &attempt.Executor, &attempt.CapabilityKey,
			&attempt.Status, &attempt.Error.Code, &attempt.Error.Message, &startedAt, &completedAt); err != nil {
			return nil, fmt.Errorf("scan generated asset attempt: %w", err)
		}
		attempt.StartedAt, err = time.Parse(time.RFC3339Nano, startedAt)
		if err == nil && completedAt.Valid {
			value, parseErr := time.Parse(time.RFC3339Nano, completedAt.String)
			err = parseErr
			attempt.CompletedAt = &value
		}
		if err != nil {
			return nil, fmt.Errorf("parse generated asset attempt time: %w", err)
		}
		attempts = append(attempts, attempt)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate generated asset attempts: %w", err)
	}
	return attempts, nil
}

// regenerateAfterAssetRead, when set by a test, runs in a regeneration after
// it read the asset and before it queues it again.
var regenerateAfterAssetRead func()

// promoteAfterFirstLock, when set by a test, runs in promoteQueuedAsset once
// it holds its first row lock (the job's).
var promoteAfterFirstLock func()

// promoteAfterAssetRead, when set by a test, runs in promoteQueuedAsset after
// it read the asset and before it locks the asset's job.
var promoteAfterAssetRead func()

// errGeneratedAssetAlreadyScheduled is a regeneration whose asset became
// pending or running after it was read. It is still ErrGeneratedAssetInvalid
// to callers that queue within a larger transaction.
var errGeneratedAssetAlreadyScheduled = fmt.Errorf("%w: already scheduled", ErrGeneratedAssetInvalid)

func (database *Database) RegenerateThumbnail(ctx context.Context, libraryID, assetID, idempotencyKey string, interactive bool) (GeneratedAsset, Job, bool, error) {
	return database.regenerateThumbnail(ctx, libraryID, assetID, idempotencyKey, priorityOf(interactive), time.Time{}, nil)
}

// promotionAttempts bounds how often promoteQueuedAsset re-evaluates an
// asset another request moved to a new job meanwhile (C).
const promotionAttempts = 3

// promoteQueuedAsset replaces the queued job that holds assetID with one at
// priority when that job's rank is lower, and reports whether it did. The
// asset is returned with the job that holds it, which is Job{} when it holds
// none.
//
// It locks the job and then the asset, the order cancellation
// (RequestJobCancellation) and every other job-then-asset path take them:
// the asset's job is read first, locked, and the asset then
// locked and checked to be still on it. Taken the other way round, a
// concurrent cancellation of that job deadlocks with it.
//
// The job lock is FOR NO KEY UPDATE (A): it conflicts with a
// cancellation's update, but not with the KEY SHARE a worker's attempt row
// takes on the job through its foreign key after it updated the asset; and a
// job that is not queued is left before the asset is locked. FOR UPDATE
// there deadlocked a promotion with StartGeneratedAssetAttempt.
//
// When another request moved the asset to a new job between the read and
// the lock (a scene open's promotion, say), the asset is evaluated again
// against that job, up to promotionAttempts times (C); a request
// that outranks it still promotes it. Past the bound it reports the asset as
// it is.
func (database *Database) promoteQueuedAsset(ctx context.Context, libraryID, assetID, idempotencyKey string,
	priority requestPriority) (GeneratedAsset, Job, bool, error) {
	for range promotionAttempts {
		asset, job, promoted, moved, err := database.promoteQueuedAssetOnce(ctx, libraryID, assetID,
			idempotencyKey, priority)
		if err != nil || !moved {
			return asset, job, promoted, err
		}
	}
	current, err := database.GetGeneratedAsset(ctx, libraryID, assetID)
	if err != nil || current.JobID == "" {
		return current, Job{}, false, err
	}
	currentJob, err := database.GetJob(ctx, libraryID, current.JobID)
	if err != nil && !errors.Is(err, ErrJobNotFound) {
		return GeneratedAsset{}, Job{}, false, err
	}
	return current, currentJob, false, nil
}

// promoteQueuedAssetOnce is one promoteQueuedAsset attempt, in its own
// transaction. moved reports that the asset was no longer on the job it
// locked, so nothing was decided.
func (database *Database) promoteQueuedAssetOnce(ctx context.Context, libraryID, assetID, idempotencyKey string,
	priority requestPriority) (asset GeneratedAsset, job Job, promoted, moved bool, err error) {
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return GeneratedAsset{}, Job{}, false, false, fmt.Errorf("begin generated asset promotion: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	readAsset := func(lock string) (GeneratedAsset, error) {
		return scanGeneratedAsset(tx.QueryRowContext(ctx, database.bind(`SELECT `+generatedAssetColumns+
			` FROM generated_assets WHERE library_id=? AND id=?`+lock), libraryID, assetID))
	}
	asset, err = readAsset("")
	if errors.Is(err, sql.ErrNoRows) {
		return GeneratedAsset{}, Job{}, false, false, ErrGeneratedAssetNotFound
	}
	if err != nil {
		return GeneratedAsset{}, Job{}, false, false, fmt.Errorf("get generated asset for promotion: %w", err)
	}
	if asset.JobID == "" {
		return asset, Job{}, false, false, nil
	}
	if promoteAfterAssetRead != nil {
		promoteAfterAssetRead()
	}
	job, err = scanJob(tx.QueryRowContext(ctx, database.bind(`SELECT `+jobColumns+
		` FROM operational_jobs WHERE id=? FOR NO KEY UPDATE`), asset.JobID))
	if errors.Is(err, sql.ErrNoRows) {
		return asset, Job{}, false, false, nil
	}
	if err != nil {
		return GeneratedAsset{}, Job{}, false, false, fmt.Errorf("lock generated asset job for promotion: %w", err)
	}
	if promoteAfterFirstLock != nil {
		promoteAfterFirstLock()
	}
	// Still the asset's job? Read again (not locked) now that the job is.
	current, err := readAsset("")
	if err != nil {
		return GeneratedAsset{}, Job{}, false, false, fmt.Errorf("get generated asset for promotion: %w", err)
	}
	if current.JobID != job.ID {
		return current, Job{}, false, true, nil
	}
	if job.Status != JobQueued {
		return current, job, false, false, nil
	}
	asset, err = readAsset(" FOR UPDATE")
	if err != nil {
		return GeneratedAsset{}, Job{}, false, false, fmt.Errorf("lock generated asset for promotion: %w", err)
	}
	if asset.JobID != job.ID {
		return asset, Job{}, false, true, nil
	}
	if asset.Status != string(GeneratedAssetPending) || requestPriorityOf(string(job.RequestJSON)) >= priority.rank {
		return asset, job, false, false, nil
	}
	if keyed, found, err := database.jobByKeyTx(ctx, tx, libraryID, idempotencyKey); err != nil || found {
		// The request's job already exists: it is that job.
		return asset, keyed, false, false, err
	}
	replacement, replaced, err := database.replaceQueuedJobWithInteractiveTx(ctx, tx, libraryID, asset, job,
		idempotencyKey, priority)
	if err != nil || !replaced {
		return asset, job, false, false, err
	}
	if err := tx.Commit(); err != nil {
		return GeneratedAsset{}, Job{}, false, false, fmt.Errorf("commit generated asset promotion: %w", err)
	}
	asset.JobID = replacement.ID
	asset.UpdatedAt = time.Now().UTC()
	return asset, replacement, true, false, nil
}

// RegenerateSceneOpenAsset queues assetID again at scene-open priority:
// a failed preview, sprite or manifest a person's playback
// retries. A queued background job is promoted, one a person asked
// for is left alone.
func (database *Database) RegenerateSceneOpenAsset(ctx context.Context, libraryID, assetID,
	idempotencyKey, account string) (GeneratedAsset, Job, bool, error) {
	return database.regenerateThumbnail(ctx, libraryID, assetID, idempotencyKey, sceneOpenPriority(account), time.Time{}, nil)
}

// RegeneratePreviewReplacement retries a replacement at the priority of
// the seek request, with the same eligibility and capacity checks.
func (database *Database) RegeneratePreviewReplacement(ctx context.Context, libraryID, assetID,
	idempotencyKey string, params SeekAssetParameters) (GeneratedAsset, Job, bool, error) {
	return database.regenerateThumbnail(ctx, libraryID, assetID, idempotencyKey, seekRequestPriority(params), time.Time{}, nil)
}

// regenerateThumbnail queues assetID again. A non-zero notDeferredAt refuses
// a fingerprint asset deferred for a slow seek whose wait has not passed by
// then (RetryFailedFingerprintAsset). reserve, when set, runs first in the
// same transaction (RepairFingerprintAsset records its repair there); when it
// reports false, nothing is queued and the result is not created, no error.
func (database *Database) regenerateThumbnail(ctx context.Context, libraryID, assetID, idempotencyKey string,
	priority requestPriority, notDeferredAt time.Time,
	reserve func(context.Context, *sql.Tx) (bool, error)) (GeneratedAsset, Job, bool, error) {
	if strings.TrimSpace(idempotencyKey) == "" {
		return GeneratedAsset{}, Job{}, false, ErrGeneratedAssetInvalid
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return GeneratedAsset{}, Job{}, false, fmt.Errorf("begin thumbnail regeneration: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if reserve != nil {
		reserved, err := reserve(ctx, tx)
		if err != nil || !reserved {
			return GeneratedAsset{}, Job{}, false, err
		}
	}
	asset, err := scanGeneratedAsset(tx.QueryRowContext(ctx, database.bind(`SELECT `+generatedAssetColumns+
		` FROM generated_assets WHERE library_id=? AND id=?`), libraryID, assetID))
	if errors.Is(err, sql.ErrNoRows) {
		return GeneratedAsset{}, Job{}, false, ErrGeneratedAssetNotFound
	}
	if err != nil {
		return GeneratedAsset{}, Job{}, false, fmt.Errorf("get thumbnail for regeneration: %w", err)
	}
	if regenerateAfterAssetRead != nil {
		regenerateAfterAssetRead()
	}
	if asset.Type == string(SeekAssetVTT) {
		if err := database.requireReadyVTTSpriteTx(ctx, tx, libraryID, asset.Parameters); err != nil {
			return GeneratedAsset{}, Job{}, false, err
		}
	}
	// A seek video is long background work: regenerated, it waits in its own
	// background lane behind admission like the walk's, never interactively,
	// whoever asks.
	if asset.Type == string(SeekAssetVideo) {
		priority = priorityBackground
	}
	if priority.interactive() && !priority.isPreviewReplacement() && asset.JobID != "" {
		currentJob, jobErr := scanJob(tx.QueryRowContext(ctx, database.bind(`SELECT `+jobColumns+
			` FROM operational_jobs WHERE id=?`), asset.JobID))
		if jobErr != nil && !errors.Is(jobErr, sql.ErrNoRows) {
			return GeneratedAsset{}, Job{}, false, fmt.Errorf("get generated asset job: %w", jobErr)
		}
		if jobErr == nil && currentJob.Status == JobQueued && asset.Status == string(GeneratedAssetPending) {
			if requestPriorityOf(string(currentJob.RequestJSON)) >= priority.rank {
				if err := tx.Commit(); err != nil {
					return GeneratedAsset{}, Job{}, false, fmt.Errorf("commit interactive generated asset job: %w", err)
				}
				return asset, currentJob, false, nil
			}
			key := generatedAssetJobKey("regenerate", assetID, idempotencyKey)
			if keyed, found, keyErr := database.jobByKeyTx(ctx, tx, libraryID, key); keyErr != nil || found {
				// A replay of K once K's job exists is that job.
				return asset, keyed, false, keyErr
			}
			promoted, replaced, promoteErr := database.replaceQueuedJobWithInteractiveTx(ctx, tx, libraryID, asset,
				currentJob, key, priority)
			if promoteErr != nil {
				return GeneratedAsset{}, Job{}, false, promoteErr
			}
			if replaced {
				if err := tx.Commit(); err != nil {
					return GeneratedAsset{}, Job{}, false, fmt.Errorf("commit interactive generated asset job: %w", err)
				}
				asset.JobID = promoted.ID
				asset.UpdatedAt = time.Now().UTC()
				return asset, promoted, true, nil
			}
		}
	}
	job, created, now, err := database.queueRegenerationTx(ctx, tx, libraryID, assetID, asset, idempotencyKey,
		priority, notDeferredAt)
	if errors.Is(err, errGeneratedAssetAlreadyScheduled) {
		// It lost the race to another repair or a worker:
		// the asset is scheduled, so this one creates nothing (its
		// transaction is not committed) and reports the asset as it is.
		_ = tx.Rollback()
		if priority.interactive() {
			// Unless it outranks the job that won: a person's
			// or a scene open's request promotes a queued job of a lower
			// rank, as it would have had it read the asset after the winner,
			// and reports the promotion. A background request (startup
			// recovery) never promotes, so it only reads and never fails.
			return database.promoteQueuedAsset(ctx, libraryID, assetID,
				generatedAssetJobKey("regenerate", assetID, idempotencyKey), priority)
		}
		current, readErr := database.GetGeneratedAsset(ctx, libraryID, assetID)
		if readErr != nil {
			return GeneratedAsset{}, Job{}, false, readErr
		}
		currentJob, readErr := database.GetJob(ctx, libraryID, current.JobID)
		if readErr != nil && !errors.Is(readErr, ErrJobNotFound) {
			return GeneratedAsset{}, Job{}, false, readErr
		}
		return current, currentJob, false, nil
	}
	if err != nil {
		return GeneratedAsset{}, Job{}, false, err
	}
	if !created {
		return asset, job, false, nil
	}
	if err := tx.Commit(); err != nil {
		return GeneratedAsset{}, Job{}, false, fmt.Errorf("commit thumbnail regeneration: %w", err)
	}
	asset.Status = string(GeneratedAssetPending)
	asset.JobID = job.ID
	asset.Checksum = ""
	asset.SizeBytes = 0
	asset.Error = JobError{}
	asset.StaleAt = nil
	asset.CompletedAt = nil
	asset.UpdatedAt = now
	return asset, job, true, nil
}

// jobByKeyTx is libraryID's generated asset job under idempotency key, if
// one exists. A regeneration's key is one job for good, as queueRegenerationTx
// has always found it: a regeneration that promotes under it
// asks first, so a replay is the job the request made, never a second insert
// of its key (a duplicate key) or a cancellation of what recovery queued
// since. requestGeneratedAsset never promotes under a request's key and does
// not ask.
func (database *Database) jobByKeyTx(ctx context.Context, tx *sql.Tx, libraryID, key string) (Job, bool, error) {
	job, err := scanJob(tx.QueryRowContext(ctx, database.bind(`SELECT `+jobColumns+
		` FROM operational_jobs WHERE library_id=? AND job_type=? AND idempotency_key=?`),
		libraryID, JobTypeGeneratedAsset, key))
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, false, nil
	}
	if err != nil {
		return Job{}, false, fmt.Errorf("find generated asset job by key: %w", err)
	}
	return job, true, nil
}

func (database *Database) replaceQueuedJobWithInteractiveTx(ctx context.Context, tx *sql.Tx, libraryID string,
	asset GeneratedAsset, job Job, idempotencyKey string, priority requestPriority) (Job, bool, error) {
	now := time.Now().UTC()
	_, cancelled, err := database.cancelReprioritizedJobTx(ctx, tx, job.ID, now)
	if err != nil {
		return Job{}, false, fmt.Errorf("replace queued generated asset job: %w", err)
	}
	if !cancelled {
		return job, false, nil
	}
	requestJSON, _ := json.Marshal(priority.request(asset.ID, false))
	// The promoted job takes the request's own key, so a replay of that
	// request finds it for good, after it finished too (B).
	promoted, err := database.insertJobTx(ctx, tx, CreateJobParams{LibraryID: libraryID, Type: JobTypeGeneratedAsset,
		IdempotencyKey: idempotencyKey, MaxAttempts: 3, ProgressTotal: 1, ProgressUnit: "asset",
		RequestJSON: requestJSON})
	if err != nil {
		return Job{}, false, fmt.Errorf("create interactive generated asset job: %w", err)
	}
	if _, err := database.appendJobEventTx(ctx, tx, &promoted, "queued",
		json.RawMessage(priority.queueReason())); err != nil {
		return Job{}, false, fmt.Errorf("record interactive generated asset queue: %w", err)
	}
	updated, err := tx.ExecContext(ctx, database.bind(`UPDATE generated_assets SET job_id=?,updated_at=?
		WHERE id=? AND job_id=? AND status=?`), promoted.ID, formatTime(now), asset.ID, job.ID, GeneratedAssetPending)
	if err != nil {
		return Job{}, false, fmt.Errorf("attach interactive generated asset job: %w", err)
	}
	attached, err := updated.RowsAffected()
	if err != nil {
		return Job{}, false, fmt.Errorf("read interactive generated asset attachment: %w", err)
	}
	if attached != 1 {
		return Job{}, false, ErrGeneratedAssetInvalid
	}
	return promoted, true, nil
}

func (database *Database) staleDependentVTTsTx(ctx context.Context, tx *sql.Tx, libraryID, spriteAssetID string,
	observedAt time.Time) error {
	pattern := `%"spriteAssetId":"` + spriteAssetID + `"%`
	if _, err := tx.ExecContext(ctx, database.bind(`UPDATE generated_assets SET status=?,stale_at=?,updated_at=?
		WHERE library_id=? AND asset_type=? AND status=? AND parameters_json LIKE ?`), GeneratedAssetStale,
		formatTime(observedAt), formatTime(observedAt), libraryID, SeekAssetVTT, GeneratedAssetReady, pattern); err != nil {
		return fmt.Errorf("mark dependent VTT assets stale: %w", err)
	}
	return nil
}

func (database *Database) requireReadyVTTSpriteTx(ctx context.Context, tx *sql.Tx, libraryID string,
	parameters json.RawMessage) error {
	var identity seekAssetIdentityParameters
	if err := json.Unmarshal(parameters, &identity); err != nil || identity.SpriteAssetID == "" {
		return ErrGeneratedAssetInvalid
	}
	var status string
	err := tx.QueryRowContext(ctx, database.bind(`SELECT status FROM generated_assets
		WHERE library_id=? AND id=? AND asset_type=?`), libraryID, identity.SpriteAssetID, SeekAssetSprite).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) || status != string(GeneratedAssetReady) {
		return ErrGeneratedAssetInvalid
	}
	if err != nil {
		return fmt.Errorf("verify VTT sprite dependency: %w", err)
	}
	return nil
}

func (database *Database) ListGeneratedAssets(ctx context.Context, libraryID string, status GeneratedAssetStatus, limit int) ([]GeneratedAsset, error) {
	if limit < 1 || limit > 100 {
		return nil, ErrGeneratedAssetInvalid
	}
	query := `SELECT ` + generatedAssetColumns + ` FROM generated_assets WHERE library_id = ?`
	args := []any{libraryID}
	if status != "" {
		query += ` AND status = ?`
		args = append(args, status)
	}
	query += ` ORDER BY created_at DESC, id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := database.sql.QueryContext(ctx, database.bind(query), args...)
	if err != nil {
		return nil, fmt.Errorf("list generated assets: %w", err)
	}
	defer rows.Close()
	assets := []GeneratedAsset{}
	for rows.Next() {
		asset, scanErr := scanGeneratedAsset(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		assets = append(assets, asset)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate generated assets: %w", err)
	}
	return assets, nil
}

func (database *Database) ListRenditionSeekAssets(ctx context.Context, libraryID, renditionID string) ([]GeneratedAsset, error) {
	byRendition, err := database.ListRenditionsSeekAssets(ctx, libraryID, []string{renditionID})
	if err != nil {
		return nil, err
	}
	return byRendition[renditionID], nil
}

func (database *Database) ListRenditionsSeekAssets(ctx context.Context, libraryID string,
	renditionIDs []string) (map[string][]GeneratedAsset, error) {
	if strings.TrimSpace(libraryID) == "" || len(renditionIDs) == 0 || len(renditionIDs) > 500 {
		return nil, ErrGeneratedAssetInvalid
	}
	args := make([]any, 0, len(renditionIDs)+1)
	for _, renditionID := range renditionIDs {
		if strings.TrimSpace(renditionID) == "" {
			return nil, ErrGeneratedAssetInvalid
		}
		args = append(args, renditionID)
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(renditionIDs)), ",")
	sampling, err := database.previewSampling(ctx)
	if err != nil {
		return nil, err
	}
	query := `SELECT ` + generatedAssetColumns + `, link.rendition_id FROM generated_assets asset
		JOIN generated_asset_renditions link ON link.asset_id=asset.id
		CROSS JOIN (SELECT CAST(? AS text) AS current_window) recipe
		WHERE asset.library_id=? AND link.rendition_id IN (` + placeholders + `)
		AND (asset.asset_type NOT IN ('preview','preview_stereo') OR asset.blob_id=(SELECT blob_id FROM renditions WHERE id=link.rendition_id))
		` + newestSeekAssetSQL("link.rendition_id") + `
		ORDER BY asset.created_at DESC,asset.id DESC`
	args = append([]any{sampling.parameterPattern(), libraryID}, args...)
	rows, err := database.sql.QueryContext(ctx, database.bind(query), args...)
	if err != nil {
		return nil, fmt.Errorf("list renditions seek assets: %w", err)
	}
	defer rows.Close()
	result := make(map[string][]GeneratedAsset, len(renditionIDs))
	for rows.Next() {
		asset, renditionID, scanErr := scanGeneratedAssetWithRendition(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		result[renditionID] = append(result[renditionID], asset)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate renditions seek assets: %w", err)
	}
	return result, nil
}

func scanGeneratedAssetWithRendition(row rowScanner) (GeneratedAsset, string, error) {
	var asset GeneratedAsset
	var renditionID, status, parameters, createdAt, updatedAt string
	var staleAt, completedAt sql.NullString
	if err := row.Scan(&asset.ID, &asset.LibraryID, &asset.BlobID, &asset.Type, &asset.GeneratorVersion,
		&parameters, &asset.IdentityDigest, &status, &asset.Checksum, &asset.SizeBytes, &asset.AttemptCount,
		&asset.Error.Code, &asset.Error.Message, &asset.JobID, &staleAt, &completedAt, &createdAt, &updatedAt,
		&asset.ReopenCount, &renditionID); err != nil {
		return GeneratedAsset{}, "", fmt.Errorf("scan rendition seek asset: %w", err)
	}
	asset.Status = status
	asset.Parameters = json.RawMessage(parameters)
	var parseErr error
	if staleAt.Valid {
		value, err := time.Parse(time.RFC3339Nano, staleAt.String)
		parseErr, asset.StaleAt = err, &value
	}
	if parseErr == nil && completedAt.Valid {
		value, err := time.Parse(time.RFC3339Nano, completedAt.String)
		parseErr, asset.CompletedAt = err, &value
	}
	if parseErr == nil {
		asset.CreatedAt, parseErr = time.Parse(time.RFC3339Nano, createdAt)
	}
	if parseErr == nil {
		asset.UpdatedAt, parseErr = time.Parse(time.RFC3339Nano, updatedAt)
	}
	if parseErr != nil {
		return GeneratedAsset{}, "", fmt.Errorf("parse rendition seek asset time: %w", parseErr)
	}
	return asset, renditionID, nil
}

// claimAfterLocations, when set by a test, runs in a claim that found nothing
// readable, before it decides whether the asset waits for a disabled source.
var claimAfterLocations func()

func (database *Database) ClaimGeneratedAsset(ctx context.Context, assetID, jobID string) (GeneratedAssetWork, error) {
	work, err := database.claimGeneratedAsset(ctx, assetID, jobID)
	if isLockTimeout(err) {
		// Its sources or it stayed locked past claimLockTimeout (a stalled
		// enable): a deferral, nothing recorded.
		return GeneratedAssetWork{}, ErrGeneratedAssetClaimDeferred
	}
	return work, err
}

func (database *Database) claimGeneratedAsset(ctx context.Context, assetID, jobID string) (GeneratedAssetWork, error) {
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return GeneratedAssetWork{}, fmt.Errorf("begin generated asset claim: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := database.boundLockWaitTx(ctx, tx); err != nil {
		return GeneratedAssetWork{}, err
	}
	// One lock order everywhere: the sources, then the asset.
	// An enable or conversion updates the source row and
	// then the assets it queues again; the claim locks every source holding
	// an available copy of the asset FOR SHARE, by id, before it reads or
	// updates the asset, and reads the asset and its locations under those
	// locks.
	if err := database.lockGeneratedAssetSourcesTx(ctx, tx, assetID); err != nil {
		return GeneratedAssetWork{}, err
	}
	asset, err := scanGeneratedAsset(tx.QueryRowContext(ctx, database.bind(`SELECT `+generatedAssetColumns+` FROM generated_assets WHERE id = ?`), assetID))
	if errors.Is(err, sql.ErrNoRows) {
		return GeneratedAssetWork{}, ErrGeneratedAssetNotFound
	}
	if err != nil {
		return GeneratedAssetWork{}, fmt.Errorf("get generated asset claim: %w", err)
	}
	if asset.JobID != jobID || (asset.Status != string(GeneratedAssetPending) && asset.Status != string(GeneratedAssetFailed) && asset.Status != string(GeneratedAssetStale)) {
		return GeneratedAssetWork{}, ErrGeneratedAssetInvalid
	}
	if asset.Type == string(SeekAssetVTT) {
		if err := database.requireReadyVTTSpriteTx(ctx, tx, asset.LibraryID, asset.Parameters); err != nil {
			return GeneratedAssetWork{}, err
		}
	}
	var sourceSHA256 string
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT sha256 FROM media_blobs WHERE id=?`), asset.BlobID).
		Scan(&sourceSHA256); err != nil {
		return GeneratedAssetWork{}, fmt.Errorf("get generated asset source digest: %w", err)
	}
	var inspected InspectedVideo
	if asset.Type == string(SeekAssetSprite) {
		err := tx.QueryRowContext(ctx, database.bind(`SELECT COALESCE(container,''), COALESCE(video_codec,'')
			FROM media_inspections WHERE blob_id=? AND status=?`), asset.BlobID, InspectionCompleted).
			Scan(&inspected.Container, &inspected.Codec)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return GeneratedAssetWork{}, fmt.Errorf("get generated asset source inspection: %w", err)
		}
	}
	var fallbackStarvations int64
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT fallback_starvations FROM generated_assets WHERE id=?`),
		assetID).Scan(&fallbackStarvations); err != nil {
		return GeneratedAssetWork{}, fmt.Errorf("get generated asset fallback starvations: %w", err)
	}
	now := time.Now().UTC()
	result, err := tx.ExecContext(ctx, database.bind(`UPDATE generated_assets SET status = ?, attempt_count = ?, error_code = NULL,
		error_message = NULL, updated_at = ? WHERE id = ?`), GeneratedAssetRunning, asset.AttemptCount, formatTime(now), assetID)
	if err != nil {
		return GeneratedAssetWork{}, fmt.Errorf("claim generated asset: %w", err)
	}
	if err := requireGeneratedAssetChanged(result); err != nil {
		return GeneratedAssetWork{}, err
	}
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT ls.locator, fl.relative_path, fl.size_bytes, fl.modified_at FROM file_locations fl
		JOIN library_sources ls ON ls.id=fl.source_id WHERE fl.blob_id=? AND fl.library_id=?
		AND ls.enabled=? AND `+usableFileCopySQL+` ORDER BY fl.source_id,fl.relative_path LIMIT ?`), asset.BlobID,
		asset.LibraryID, true, generatedAssetLocationLimit)
	if err != nil {
		return GeneratedAssetWork{}, fmt.Errorf("list generated asset sources: %w", err)
	}
	locations := []InspectionLocation{}
	for rows.Next() {
		var location InspectionLocation
		var modifiedAt string
		if err := rows.Scan(&location.SourceRoot, &location.RelativePath, &location.Size, &modifiedAt); err != nil {
			_ = rows.Close()
			return GeneratedAssetWork{}, err
		}
		// An unreadable timestamp leaves the location unverified by stat, so
		// the source is hashed in full instead.
		location.ModifiedAt, _ = parseTime(modifiedAt)
		locations = append(locations, location)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return GeneratedAssetWork{}, fmt.Errorf("iterate generated asset sources: %w", err)
	}
	_ = rows.Close()
	remaining := generatedAssetLocationLimit - len(locations)
	if remaining > 0 {
		archiveRows, err := tx.QueryContext(ctx, database.bind(`SELECT ls.locator,fl.relative_path,ail.member_path
		FROM archive_image_locations ail JOIN file_locations fl ON fl.id=ail.archive_location_id
		JOIN library_sources ls ON ls.id=ail.source_id WHERE ail.member_blob_id=? AND ail.library_id=?
		AND ls.enabled=? AND `+usableArchiveCopySQL+`
		ORDER BY ail.source_id,ail.archive_location_id,ail.position LIMIT ?`), asset.BlobID, asset.LibraryID,
			true, remaining)
		if err != nil {
			return GeneratedAssetWork{}, fmt.Errorf("list generated asset archive sources: %w", err)
		}
		for archiveRows.Next() {
			var location InspectionLocation
			if err := archiveRows.Scan(&location.SourceRoot, &location.RelativePath, &location.ArchiveMemberPath); err != nil {
				_ = archiveRows.Close()
				return GeneratedAssetWork{}, fmt.Errorf("scan generated asset archive source: %w", err)
			}
			locations = append(locations, location)
		}
		if err := archiveRows.Err(); err != nil {
			_ = archiveRows.Close()
			return GeneratedAssetWork{}, fmt.Errorf("iterate generated asset archive sources: %w", err)
		}
		_ = archiveRows.Close()
	}
	if len(locations) == 0 {
		// Nothing readable on an enabled source. When a usable copy is on a
		// disabled source the asset waits for it:
		// the wait is recorded here, failed as source_disabled with no
		// attempt spent, in the claim's transaction, the sources still locked,
		// so an enable that follows finds it failed and queues it again, and
		// one that came first is already in the locations read above.
		if claimAfterLocations != nil {
			claimAfterLocations()
		}
		disabled, err := database.generatedAssetOnDisabledSourceTx(ctx, tx, asset)
		if err != nil {
			return GeneratedAssetWork{}, err
		}
		if disabled {
			if _, err := tx.ExecContext(ctx, database.bind(`UPDATE generated_assets SET status = ?, error_code = ?,
				error_message = ?, updated_at = ? WHERE id = ?`), GeneratedAssetFailed, "source_disabled",
				GeneratedAssetFailureMessage("source_disabled"), formatTime(now), assetID); err != nil {
				return GeneratedAssetWork{}, fmt.Errorf("record generated asset wait: %w", err)
			}
			if err := tx.Commit(); err != nil {
				return GeneratedAssetWork{}, fmt.Errorf("commit generated asset wait: %w", err)
			}
			return GeneratedAssetWork{}, ErrGeneratedAssetSourceDisabled
		}
		// No usable copy anywhere (a deletion took it, and may yet put it
		// back): a wait of its own, no_readable_copy, recorded like the one
		// for a disabled source, no attempt spent, and resumed by the sweep
		// once a usable copy is back.
		if _, err := tx.ExecContext(ctx, database.bind(`UPDATE generated_assets SET status = ?, error_code = ?,
			error_message = ?, updated_at = ? WHERE id = ?`), GeneratedAssetFailed, "no_readable_copy",
			GeneratedAssetFailureMessage("no_readable_copy"), formatTime(now), assetID); err != nil {
			return GeneratedAssetWork{}, fmt.Errorf("record generated asset wait: %w", err)
		}
		if err := tx.Commit(); err != nil {
			return GeneratedAssetWork{}, fmt.Errorf("commit generated asset wait: %w", err)
		}
		return GeneratedAssetWork{}, ErrGeneratedAssetNoReadableCopy
	}
	if err := tx.Commit(); err != nil {
		return GeneratedAssetWork{}, fmt.Errorf("commit generated asset claim: %w", err)
	}
	asset.Status = string(GeneratedAssetRunning)
	asset.UpdatedAt = now
	extension := generatedAssetExtension(asset.Type)
	if asset.Type == generatedAssetThumbnailType && ThumbnailFormat(asset.Parameters) == ThumbnailFormatPNG {
		extension = ".png"
	}
	return GeneratedAssetWork{Asset: asset, Locations: locations, StorageKey: asset.ID + extension,
		SourceSHA256: sourceSHA256, FallbackStarvations: fallbackStarvations, Inspected: inspected}, nil
}

// ThumbnailFormat is a thumbnail's stored encoding: ThumbnailFormatPNG, or ""
// for JPEG, which every older thumbnail is.
func ThumbnailFormat(parameters json.RawMessage) string {
	var identity struct {
		Format string `json:"format"`
	}
	if json.Unmarshal(parameters, &identity) != nil || identity.Format != ThumbnailFormatPNG {
		return ""
	}
	return ThumbnailFormatPNG
}

func generatedAssetExtension(assetType string) string {
	switch assetType {
	case "clip", "transcoded_rendition", string(SeekAssetPreview), string(SeekAssetStereoPreview), string(SeekAssetVideo):
		return ".mp4"
	case string(SeekAssetVTT):
		return ".vtt"
	case string(SeekAssetFingerprint), string(SeekAssetHeatmap):
		return ".json"
	default:
		return ".jpg"
	}
}

func (database *Database) StartGeneratedAssetAttempt(ctx context.Context, assetID, jobID, executor, capabilityKey string) error {
	executor = strings.TrimSpace(executor)
	capabilityKey = strings.TrimSpace(capabilityKey)
	if executor == "" || len(executor) > 40 || capabilityKey == "" || len(capabilityKey) > 191 {
		return ErrGeneratedAssetInvalid
	}
	now := time.Now().UTC()
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin generated asset attempt: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var attempt int64
	err = tx.QueryRowContext(ctx, database.bind(`SELECT attempt_count FROM generated_assets
		WHERE id=? AND job_id=? AND status=?`), assetID, jobID, GeneratedAssetRunning).Scan(&attempt)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrGeneratedAssetInvalid
	}
	if err != nil {
		return fmt.Errorf("read generated asset attempt count: %w", err)
	}
	attempt++
	result, err := tx.ExecContext(ctx, database.bind(`UPDATE generated_assets SET attempt_count=?,updated_at=?
		WHERE id=? AND job_id=? AND status=?`), attempt, formatTime(now), assetID, jobID, GeneratedAssetRunning)
	if err != nil {
		return fmt.Errorf("increment generated asset attempt: %w", err)
	}
	if err := requireGeneratedAssetChanged(result); err != nil {
		return err
	}
	attemptID, err := newUUID()
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, database.bind(`INSERT INTO generated_asset_attempts
		(id,asset_id,job_id,attempt,executor,capability_key,status,started_at) VALUES (?,?,?,?,?,?,?,?)`), attemptID,
		assetID, jobID, attempt, executor, capabilityKey, GeneratedAssetRunning, formatTime(now)); err != nil {
		return fmt.Errorf("record generated asset attempt: %w", err)
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("commit generated asset attempt: %w", err)
	}
	return nil
}

func (database *Database) FailGeneratedAssetAttempt(ctx context.Context, assetID, jobID, code, message string) error {
	now := time.Now().UTC()
	result, err := database.sql.ExecContext(ctx, database.bind(`UPDATE generated_asset_attempts
		SET status=?,error_code=?,error_message=?,completed_at=? WHERE asset_id=? AND job_id=? AND status=?`),
		GeneratedAssetFailed, code, message, formatTime(now), assetID, jobID, GeneratedAssetRunning)
	if err != nil {
		return fmt.Errorf("fail generated asset attempt: %w", err)
	}
	return requireGeneratedAssetChanged(result)
}

func (database *Database) CompleteGeneratedAsset(ctx context.Context, assetID, jobID, storageKey, checksum string, size int64) (GeneratedAsset, error) {
	return database.completeGeneratedAsset(ctx, assetID, jobID, storageKey, checksum, size, "", nil, "")
}

// Image tones are how a transparent PNG still's visible pixels read:
// a client may set a dark logo on a light backdrop. An opaque
// image, which brings its own background, has none.
const (
	ImageToneLight = "light"
	ImageToneDark  = "dark"
	ImageToneMixed = "mixed"
)

// ValidImageTone reports whether tone is an image tone, or "" for none.
func ValidImageTone(tone string) bool {
	return tone == "" || tone == ImageToneLight || tone == ImageToneDark || tone == ImageToneMixed
}

// CompleteGeneratedAssetWithImageTone completes a PNG still with the tone
// of its visible pixels, "" for an opaque one.
func (database *Database) CompleteGeneratedAssetWithImageTone(ctx context.Context, assetID, jobID, storageKey,
	checksum string, size int64, tone string) (GeneratedAsset, error) {
	if !ValidImageTone(tone) {
		return GeneratedAsset{}, ErrGeneratedAssetInvalid
	}
	return database.completeGeneratedAsset(ctx, assetID, jobID, storageKey, checksum, size, "", nil, tone)
}

func (database *Database) CompleteGeneratedAssetWithFingerprints(ctx context.Context, assetID, jobID, storageKey,
	checksum string, size int64, blobID string, fingerprints []MediaFingerprintInput) (GeneratedAsset, error) {
	if strings.TrimSpace(blobID) == "" || len(fingerprints) == 0 {
		return GeneratedAsset{}, ErrGeneratedAssetInvalid
	}
	return database.completeGeneratedAsset(ctx, assetID, jobID, storageKey, checksum, size, blobID, fingerprints, "")
}

func (database *Database) completeGeneratedAsset(ctx context.Context, assetID, jobID, storageKey, checksum string,
	size int64, fingerprintBlobID string, fingerprints []MediaFingerprintInput, tone string) (GeneratedAsset, error) {
	if storageKey == "" || len(checksum) != 64 || size < 1 {
		return GeneratedAsset{}, ErrGeneratedAssetInvalid
	}
	now := time.Now().UTC()
	tx, err := database.sql.BeginTx(ctx, database.artworkTransactionOptions())
	if err != nil {
		return GeneratedAsset{}, err
	}
	defer func() { _ = tx.Rollback() }()
	// A completed run ends any slow-seek deferral or run of starved attempts,
	// and records the tone this run measured, none for anything but a
	// transparent PNG still.
	result, err := tx.ExecContext(ctx, database.bind(`UPDATE generated_assets SET status=?,storage_key=?,checksum=?,size_bytes=?,completed_at=?,updated_at=?,
		slow_seek_deferred=?,fallback_starvations=0,image_tone=?
		WHERE id=? AND job_id=? AND status=?`), GeneratedAssetReady, storageKey, checksum, size, formatTime(now), formatTime(now), false,
		tone, assetID, jobID, GeneratedAssetRunning)
	if err != nil {
		return GeneratedAsset{}, fmt.Errorf("complete generated asset: %w", err)
	}
	if err := requireGeneratedAssetChanged(result); err != nil {
		return GeneratedAsset{}, err
	}
	if len(fingerprints) > 0 {
		var assetBlobID string
		if err := tx.QueryRowContext(ctx, database.bind(`SELECT blob_id FROM generated_assets WHERE id=? AND job_id=?`),
			assetID, jobID).Scan(&assetBlobID); err != nil || assetBlobID != fingerprintBlobID {
			return GeneratedAsset{}, ErrGeneratedAssetInvalid
		}
		if err := database.upsertMediaFingerprintsTx(ctx, tx, fingerprintBlobID, fingerprints, now); err != nil {
			return GeneratedAsset{}, err
		}
		// Discovery first ran by oshash; a pHash gives unmatched scenes one
		// more attempt that can match re-encoded copies.
		if err := database.enrollFingerprintMetadataRefreshTargetsTx(ctx, tx, fingerprintBlobID, fingerprints, now); err != nil {
			return GeneratedAsset{}, err
		}
	}
	_, err = tx.ExecContext(ctx, database.bind(`UPDATE generated_asset_attempts SET status=?,completed_at=? WHERE asset_id=? AND job_id=? AND status=?`), GeneratedAssetReady, formatTime(now), assetID, jobID, GeneratedAssetRunning)
	if err != nil {
		return GeneratedAsset{}, fmt.Errorf("complete generated asset attempt: %w", err)
	}
	completed, err := scanGeneratedAsset(tx.QueryRowContext(ctx, database.bind(`SELECT `+generatedAssetColumns+
		` FROM generated_assets WHERE id=?`), assetID))
	if err != nil {
		return GeneratedAsset{}, fmt.Errorf("read completed generated asset: %w", err)
	}
	if err := database.promoteCompletedArtworkTx(ctx, tx, assetID); err != nil {
		return GeneratedAsset{}, fmt.Errorf("promote completed artwork: %w", err)
	}
	if err = tx.Commit(); err != nil {
		return GeneratedAsset{}, err
	}
	return completed, nil
}

func (database *Database) FailGeneratedAsset(ctx context.Context, assetID, jobID, code, message string) error {
	now := time.Now().UTC()
	tx, err := database.sql.BeginTx(ctx, database.artworkTransactionOptions())
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	result, err := tx.ExecContext(ctx, database.bind(`UPDATE generated_assets SET status=?,error_code=?,error_message=?,updated_at=?
		WHERE id=? AND job_id=? AND status IN (?,?)`), GeneratedAssetFailed, code, message, formatTime(now), assetID, jobID,
		GeneratedAssetPending, GeneratedAssetRunning)
	if err != nil {
		return err
	}
	if err := requireGeneratedAssetChanged(result); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, database.bind(`UPDATE generated_asset_attempts SET status=?,error_code=?,error_message=?,completed_at=? WHERE asset_id=? AND job_id=? AND status=?`), GeneratedAssetFailed, code, message, formatTime(now), assetID, jobID, GeneratedAssetRunning)
	if err != nil {
		return err
	}
	switch code {
	case FingerprintDeferredSlowSeek:
		// A deferred pHash backs off long before its next repair, and stays
		// marked deferred through a canceled or abandoned run.
		var repairs int64
		if err := tx.QueryRowContext(ctx, database.bind(`SELECT repair_count FROM generated_assets WHERE id=?`),
			assetID).Scan(&repairs); err != nil {
			return fmt.Errorf("read deferred fingerprint repairs: %w", err)
		}
		next := now.Add(FingerprintDeferredRepairDelay(repairs + 1))
		if _, err := tx.ExecContext(ctx, database.bind(`UPDATE generated_assets SET retry_after=?,error_message=?,
			slow_seek_deferred=?,fallback_starvations=0 WHERE id=?`),
			formatHoldTime(next), strings.TrimSpace(message+" "+fingerprintNextTry(next)), true, assetID); err != nil {
			return fmt.Errorf("defer fingerprint repair: %w", err)
		}
	case FingerprintFallbackStarved:
		// One more attempt in a row whose fallback had too little time; a
		// deferral it follows still stands.
		if _, err := tx.ExecContext(ctx, database.bind(`UPDATE generated_assets SET fallback_starvations=fallback_starvations+1
			WHERE id=?`), assetID); err != nil {
			return fmt.Errorf("count fingerprint fallback starvation: %w", err)
		}
	case "cancelled", "worker_abandoned":
		// Not an outcome of the run: a canceled or abandoned run keeps both
		// (they normally arrive through CancelGeneratedAsset and
		// recoverGeneratedAssetTx, which leave them alone too).
	default:
		// A failure for another reason ends the deferral and the run of
		// starved attempts.
		if _, err := tx.ExecContext(ctx, database.bind(`UPDATE generated_assets SET slow_seek_deferred=?,fallback_starvations=0
			WHERE id=?`), false, assetID); err != nil {
			return fmt.Errorf("clear fingerprint deferral: %w", err)
		}
	}
	if err := database.rankArtworkAfterFailureTx(ctx, tx, assetID); err != nil {
		return err
	}
	return tx.Commit()
}

// rankArtworkAfterFailureTx ranks again, under their artwork locks, the
// targets whose candidate assetID is, now that it failed: a person's newest
// request that failed holds nothing back, so their older ready request is
// bound in the same transaction, whichever finished first.
func (database *Database) rankArtworkAfterFailureTx(ctx context.Context, tx *sql.Tx, assetID string) error {
	if err := database.promoteCompletedArtworkTx(ctx, tx, assetID); err != nil {
		return fmt.Errorf("rank artwork after a failed asset: %w", err)
	}
	return nil
}

func (database *Database) CancelGeneratedAsset(ctx context.Context, assetID, jobID string) error {
	now := time.Now().UTC()
	tx, err := database.sql.BeginTx(ctx, database.artworkTransactionOptions())
	if err != nil {
		return fmt.Errorf("begin generated asset cancellation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	result, err := tx.ExecContext(ctx, database.bind(`UPDATE generated_assets SET status=?,error_code=?,error_message=?,updated_at=?
		WHERE id=? AND job_id=? AND status IN (?,?)`), GeneratedAssetFailed, "cancelled", "Generation was canceled.",
		formatTime(now), assetID, jobID, GeneratedAssetPending, GeneratedAssetRunning)
	if err != nil {
		return fmt.Errorf("cancel generated asset: %w", err)
	}
	if err := requireGeneratedAssetChanged(result); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, database.bind(`UPDATE generated_asset_attempts SET status=?,error_code=?,error_message=?,completed_at=?
		WHERE asset_id=? AND job_id=? AND status=?`), "cancelled", "cancelled", "Generation was canceled.",
		formatTime(now), assetID, jobID, GeneratedAssetRunning); err != nil {
		return fmt.Errorf("record generated asset cancellation: %w", err)
	}
	if err := database.rankArtworkAfterFailureTx(ctx, tx, assetID); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("commit generated asset cancellation: %w", err)
	}
	return nil
}

func (database *Database) RetryGeneratedAssetJob(ctx context.Context, jobID, workerID, code, message string) (Job, error) {
	code = strings.TrimSpace(code)
	message = strings.TrimSpace(message)
	if strings.TrimSpace(workerID) == "" || code == "" || len(code) > 64 || len(message) > 1000 {
		return Job{}, ErrInvalidJob
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return Job{}, fmt.Errorf("begin generated asset retry: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	job, err := database.retryLeasedJobTx(ctx, tx, leasedJobRetry{JobID: jobID, WorkerID: workerID,
		Type: JobTypeGeneratedAsset, Error: JobError{Code: code, Message: message}, Detail: json.RawMessage(`{}`)})
	if err != nil {
		return Job{}, err
	}
	var request generatedAssetRequest
	if err := json.Unmarshal(job.RequestJSON, &request); err != nil || strings.TrimSpace(request.AssetID) == "" {
		return Job{}, ErrGeneratedAssetInvalid
	}
	// A claim that found no copy rolled back and left the asset pending on
	// this job; that retries too.
	result, err := tx.ExecContext(ctx, database.bind(`UPDATE generated_assets SET status=?,error_code=?,error_message=?,updated_at=?
		WHERE id=? AND job_id=? AND status IN (?,?)`), GeneratedAssetPending, code, message, formatTime(job.UpdatedAt),
		request.AssetID, job.ID, GeneratedAssetFailed, GeneratedAssetPending)
	if err != nil {
		return Job{}, fmt.Errorf("make generated asset retryable: %w", err)
	}
	if err := requireGeneratedAssetChanged(result); err != nil {
		return Job{}, err
	}
	if err := tx.Commit(); err != nil {
		return Job{}, fmt.Errorf("commit generated asset retry: %w", err)
	}
	return job, nil
}

func (database *Database) cancelGeneratedAssetForJobTx(ctx context.Context, tx *sql.Tx, job Job, now time.Time) error {
	if job.Type != JobTypeGeneratedAsset {
		return nil
	}
	var request generatedAssetRequest
	if err := json.Unmarshal(job.RequestJSON, &request); err != nil || strings.TrimSpace(request.AssetID) == "" {
		return fmt.Errorf("decode generated asset cancellation request: %w", ErrGeneratedAssetInvalid)
	}
	if _, err := tx.ExecContext(ctx, database.bind(`UPDATE generated_assets SET status=?,error_code=?,error_message=?,updated_at=?
		WHERE id=? AND job_id=? AND status IN (?,?)`), GeneratedAssetFailed, "cancelled", "Generation was canceled.",
		formatTime(now), request.AssetID, job.ID, GeneratedAssetPending, GeneratedAssetRunning); err != nil {
		return fmt.Errorf("cancel generated asset for queued job: %w", err)
	}
	if _, err := tx.ExecContext(ctx, database.bind(`UPDATE generated_asset_attempts SET status=?,error_code=?,error_message=?,completed_at=?
		WHERE asset_id=? AND job_id=? AND status=?`), "cancelled", "cancelled", "Generation was canceled.",
		formatTime(now), request.AssetID, job.ID, GeneratedAssetRunning); err != nil {
		return fmt.Errorf("cancel generated asset attempt for queued job: %w", err)
	}
	return nil
}

// candidates is a scan-owned SELECT of blob IDs which just lost a copy.
// Include both standalone and archive copies when checking for a surviving location.
func (database *Database) markUnavailableGeneratedAssetsStaleTx(ctx context.Context, tx *sql.Tx, libraryID string,
	observedAt time.Time, candidates string, args ...any) error {
	_, err := tx.ExecContext(ctx, database.bind(`UPDATE generated_assets SET status=?,stale_at=?,updated_at=?
		WHERE library_id=? AND status=? AND blob_id IN (`+candidates+`) AND NOT EXISTS (SELECT 1 FROM file_locations fl
		WHERE fl.library_id=? AND fl.blob_id=generated_assets.blob_id AND fl.available=?)
		AND NOT EXISTS (SELECT 1 FROM archive_image_locations ail JOIN file_locations fl
			ON fl.id=ail.archive_location_id AND fl.blob_id=ail.archive_blob_id
			WHERE ail.library_id=generated_assets.library_id AND ail.member_blob_id=generated_assets.blob_id
			AND ail.available=TRUE AND fl.available=TRUE)
		AND NOT (asset_type='thumbnail' AND EXISTS (SELECT 1 FROM catalog_artwork_bindings b
			WHERE b.library_id=generated_assets.library_id AND b.asset_id=generated_assets.id
			AND b.recipe_version IN ('manual-selection-v1','automatic-reset-v1',`+providerArtworkRecipesSQL+`))
			AND EXISTS (SELECT 1 FROM file_locations retained JOIN library_sources source ON source.id=retained.source_id
			WHERE retained.library_id=generated_assets.library_id AND retained.blob_id=generated_assets.blob_id
			AND source.system_managed=TRUE))`),
		append(append([]any{GeneratedAssetStale, formatTime(observedAt), formatTime(observedAt), libraryID,
			GeneratedAssetReady}, args...), libraryID, true)...)
	if err != nil {
		return fmt.Errorf("mark unavailable generated assets stale: %w", err)
	}
	return nil
}

func (database *Database) recoverGeneratedAssetTx(ctx context.Context, tx *sql.Tx, job Job, now time.Time) error {
	assetStatus := GeneratedAssetPending
	attemptStatus := "failed"
	errorCode := "worker_abandoned"
	errorMessage := "Generation worker stopped before completing the asset."
	if job.Status == JobFailed {
		assetStatus = GeneratedAssetFailed
		if job.Error.Code != "" {
			errorCode, errorMessage = job.Error.Code, job.Error.Message
		}
	} else if job.Status == JobCancelled {
		assetStatus = GeneratedAssetFailed
		attemptStatus = "cancelled"
		errorCode = "cancelled"
		errorMessage = "Generation was canceled."
	}
	if _, err := tx.ExecContext(ctx, database.bind(`UPDATE generated_assets SET status=?,error_code=?,error_message=?,updated_at=?
		WHERE job_id=? AND status IN (?,?)`), assetStatus, errorCode, errorMessage, formatTime(now), job.ID,
		GeneratedAssetPending, GeneratedAssetRunning); err != nil {
		return fmt.Errorf("recover generated asset: %w", err)
	}
	if _, err := tx.ExecContext(ctx, database.bind(`UPDATE generated_asset_attempts SET status=?,error_code=?,error_message=?,completed_at=?
		WHERE job_id=? AND status=?`), attemptStatus, errorCode, errorMessage, formatTime(now), job.ID,
		GeneratedAssetRunning); err != nil {
		return fmt.Errorf("recover generated asset attempt: %w", err)
	}
	return nil
}

func (database *Database) getGeneratedAssetByID(ctx context.Context, id string) (GeneratedAsset, error) {
	return scanGeneratedAsset(database.sql.QueryRowContext(ctx, database.bind(`SELECT `+generatedAssetColumns+` FROM generated_assets WHERE id=?`), id))
}

func requireGeneratedAssetChanged(result sql.Result) error {
	count, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read generated asset change result: %w", err)
	}
	if count != 1 {
		return ErrGeneratedAssetInvalid
	}
	return nil
}

func generatedAssetJobKey(parts ...string) string {
	digest := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return "generated-asset:" + hex.EncodeToString(digest[:])
}

func scanGeneratedAsset(row rowScanner) (GeneratedAsset, error) {
	var asset GeneratedAsset
	var status, parameters, createdAt, updatedAt string
	var staleAt, completedAt sql.NullString
	err := row.Scan(&asset.ID, &asset.LibraryID, &asset.BlobID, &asset.Type, &asset.GeneratorVersion,
		&parameters, &asset.IdentityDigest, &status, &asset.Checksum, &asset.SizeBytes, &asset.AttemptCount,
		&asset.Error.Code, &asset.Error.Message, &asset.JobID, &staleAt, &completedAt, &createdAt, &updatedAt,
		&asset.ReopenCount)
	if err != nil {
		return GeneratedAsset{}, err
	}
	asset.Status = status
	asset.Parameters = json.RawMessage(parameters)
	var parseErr error
	if staleAt.Valid {
		value, e := time.Parse(time.RFC3339Nano, staleAt.String)
		parseErr = e
		asset.StaleAt = &value
	}
	if parseErr == nil && completedAt.Valid {
		value, e := time.Parse(time.RFC3339Nano, completedAt.String)
		parseErr = e
		asset.CompletedAt = &value
	}
	if parseErr == nil {
		asset.CreatedAt, parseErr = time.Parse(time.RFC3339Nano, createdAt)
	}
	if parseErr == nil {
		asset.UpdatedAt, parseErr = time.Parse(time.RFC3339Nano, updatedAt)
	}
	if parseErr != nil {
		return GeneratedAsset{}, fmt.Errorf("parse generated asset time: %w", parseErr)
	}
	return asset, nil
}

// GeneratedAssetFailureMessage returns public copy for a durable failure code without raw executor diagnostics.
func GeneratedAssetFailureMessage(code string) string {
	switch code {
	case "no_readable_copy":
		return "No readable copy of the file is available; the asset is generated again when one is."
	case "source_disabled":
		return "The file's library source is disabled; the asset is generated again when the source is enabled."
	case "", "generated_asset_failed":
		return "No detailed failure reason was recorded."
	case "asset_storage_unavailable":
		return "Managed asset storage could not publish or read the file. Check the storage connection and retry."
	case "asset_storage_invalid":
		return "The asset exceeds storage limits or its storage configuration is invalid."
	case "media_decode_failed":
		return "The media file could not be decoded."
	case "media_undecodable":
		return "The media file could not be decoded, again after its source was confirmed readable, so it was skipped. Replace the file to generate this asset."
	case "media_damaged":
		return "The media file is damaged, so it was skipped. Replace the file to generate this asset."
	case "source_unreadable":
		return "The media file could not be read."
	case "source_unavailable":
		return "The media file was unavailable."
	case "executor_resource_exhausted":
		return "The media worker ran out of available resources."
	case "generation_timeout":
		return "Media processing timed out."
	case "invalid_generated_output":
		return "The generated media output was invalid."
	case "hardware_output_mismatch":
		return "Hardware decoding changed the fingerprint, so software decoding is used instead."
	case "hardware_unsupported":
		return "The GPU cannot decode this media, so software decoding is used instead."
	case "hardware_decode_stalled":
		return "A GPU decode stalled and was stopped, so software decoding is used instead."
	case FingerprintFallbackStarved:
		return "A frame could not be found by a fast seek with too little of the job's time left to decode from the start of the file, so the fingerprint is retried."
	case FingerprintDeferredSlowSeek:
		return "A frame could not be found by a fast seek, and decoding from the start of the file ran past its time budget, so the fingerprint was deferred. It is retried after a long wait; any older fingerprint stays in use."
	default:
		return "The executor could not generate the media asset."
	}
}

// queueRegenerationTx queues, in the caller's transaction, a regeneration job
// for an asset that is not pending or running, under idempotencyKey: the
// asset becomes pending on that job. It reports false, and changes nothing,
// when a job under that key exists already. RegenerateThumbnail and enabling
// a source share it.
func (database *Database) queueRegenerationTx(ctx context.Context, tx *sql.Tx, libraryID, assetID string,
	asset GeneratedAsset, idempotencyKey string, priority requestPriority, notDeferredAt time.Time) (Job, bool, time.Time, error) {
	// Background retries keep their queue priority. A preview replacement
	// whose old job was pruned still waits behind the same backlog.
	phashBackfill := false
	if !priority.interactive() && (asset.Type == string(SeekAssetFingerprint) || isPreviewAssetType(asset.Type)) {
		var previous string
		if asset.JobID != "" {
			if err := tx.QueryRowContext(ctx, database.bind(`SELECT request_json FROM operational_jobs WHERE id=?`),
				asset.JobID).Scan(&previous); err != nil && !errors.Is(err, sql.ErrNoRows) {
				return Job{}, false, time.Time{}, fmt.Errorf("get generated asset job request: %w", err)
			}
		}
		phashBackfill = JobRequestPHashBackfill(previous)
		if JobRequestPreviewRefresh(previous) || JobRequestViewedPreview(previous) ||
			strings.Contains(previous, playbackPreviewRefreshFragment) {
			priority = priorityPreviewRefresh
		} else if previous == "" && isPreviewAssetType(asset.Type) {
			replacement, err := wasPreviewReplacement(ctx, tx, asset)
			if err != nil {
				return Job{}, false, time.Time{}, fmt.Errorf("resolve preview refresh priority: %w", err)
			}
			if replacement {
				priority = priorityPreviewRefresh
			}
		}
	}
	requestJSON, _ := json.Marshal(priority.request(assetID, phashBackfill))
	jobParams := CreateJobParams{LibraryID: libraryID, Type: JobTypeGeneratedAsset,
		IdempotencyKey: generatedAssetJobKey("regenerate", assetID, idempotencyKey), MaxAttempts: 3,
		ProgressTotal: 1, ProgressUnit: "asset", RequestJSON: requestJSON}
	existingJob, findErr := scanJob(tx.QueryRowContext(ctx, database.bind(`SELECT `+jobColumns+
		` FROM operational_jobs WHERE library_id=? AND job_type=? AND idempotency_key=?`),
		libraryID, JobTypeGeneratedAsset, jobParams.IdempotencyKey))
	if findErr == nil {
		return existingJob, false, time.Time{}, nil
	}
	if !errors.Is(findErr, sql.ErrNoRows) {
		return Job{}, false, time.Time{}, fmt.Errorf("find thumbnail regeneration job: %w", findErr)
	}
	if priority.isPreviewReplacement() {
		var recipe seekAssetIdentityParameters
		if err := json.Unmarshal(asset.Parameters, &recipe); err != nil {
			return Job{}, false, time.Time{}, err
		}
		if err := reservePreviewReplacement(ctx, tx, libraryID, asset.BlobID, recipe.RenditionID,
			asset.Type, asset.Parameters, priority, ""); err != nil {
			return Job{}, false, time.Time{}, err
		}
	}
	job, err := database.insertJobTx(ctx, tx, jobParams)
	if err != nil {
		return Job{}, false, time.Time{}, fmt.Errorf("create thumbnail regeneration job: %w", err)
	}
	if _, err := database.appendJobEventTx(ctx, tx, &job, "queued", json.RawMessage(`{}`)); err != nil {
		return Job{}, false, time.Time{}, fmt.Errorf("record thumbnail regeneration queue: %w", err)
	}
	now := time.Now().UTC()
	// A guarded retry reopens the asset only if, in the same statement, it
	// is not deferred for a slow seek and still inside its wait.
	guard, guardArgs := "", []any(nil)
	if !notDeferredAt.IsZero() {
		guard = ` AND NOT (` + slowSeekDeferredSQL + ` AND retry_after IS NOT NULL AND retry_after>?)`
		guardArgs = append(slowSeekDeferredArgs(), formatHoldTime(notDeferredAt))
	}
	result, err := tx.ExecContext(ctx, database.bind(`UPDATE generated_assets SET status=?,job_id=?,storage_key=NULL,
		checksum=NULL,size_bytes=NULL,error_code=NULL,error_message=NULL,stale_at=NULL,completed_at=NULL,updated_at=?
		WHERE library_id=? AND id=? AND status NOT IN (?,?)`+guard), append([]any{GeneratedAssetPending, job.ID, formatTime(now),
		libraryID, assetID, GeneratedAssetPending, GeneratedAssetRunning}, guardArgs...)...)
	if err != nil {
		return Job{}, false, time.Time{}, fmt.Errorf("queue thumbnail regeneration: %w", err)
	}
	if count, _ := result.RowsAffected(); count != 1 {
		if guard != "" {
			var deferred int
			if err := tx.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM generated_assets WHERE id=? AND
				`+slowSeekDeferredSQL+` AND retry_after IS NOT NULL AND retry_after>?`),
				append(append([]any{assetID}, slowSeekDeferredArgs()...), formatHoldTime(notDeferredAt))...).
				Scan(&deferred); err == nil && deferred == 1 {
				return Job{}, false, time.Time{}, ErrFingerprintRetryDeferred
			}
		}
		// Another repair queued it, or a worker claimed it, after it was read.
		var status string
		if err := tx.QueryRowContext(ctx, database.bind(`SELECT status FROM generated_assets
			WHERE library_id=? AND id=?`), libraryID, assetID).Scan(&status); err == nil &&
			(status == string(GeneratedAssetPending) || status == string(GeneratedAssetRunning)) {
			return Job{}, false, time.Time{}, errGeneratedAssetAlreadyScheduled
		}
		return Job{}, false, time.Time{}, ErrGeneratedAssetInvalid
	}
	if asset.Type == string(SeekAssetSprite) {
		if err := database.staleDependentVTTsTx(ctx, tx, libraryID, asset.ID, now); err != nil {
			return Job{}, false, time.Time{}, err
		}
	}
	return job, true, now, nil
}

// lockGeneratedAssetSourcesTx locks every source holding an available copy
// of an asset (a file, or an archive with the member), FOR SHARE and in id
// order, so a claim and an enable or conversion take their locks in one
// order.
func (database *Database) lockGeneratedAssetSourcesTx(ctx context.Context, tx *sql.Tx, assetID string) error {
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT ls.id FROM library_sources ls WHERE ls.id IN (
		SELECT fl.source_id FROM file_locations fl JOIN generated_assets ga
			ON ga.blob_id = fl.blob_id AND ga.library_id = fl.library_id WHERE ga.id = ? AND fl.available = ?
		UNION SELECT ail.source_id FROM archive_image_locations ail JOIN generated_assets ga
			ON ga.blob_id = ail.member_blob_id AND ga.library_id = ail.library_id WHERE ga.id = ? AND ail.available = ?)
		ORDER BY ls.id FOR SHARE`), assetID, true, assetID, true)
	if err != nil {
		return fmt.Errorf("lock generated asset sources: %w", err)
	}
	for rows.Next() {
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("lock generated asset sources: %w", err)
	}
	return rows.Close()
}

// generatedAssetOnDisabledSourceTx reports, in the claim's transaction with
// the asset's sources locked, an asset with a usable available copy (as the
// claim reads them: a file on a filesystem or managed source, or an archive
// member) on a disabled source. The claim calls it only when no usable copy
// is on an enabled source, so it waits only when every usable copy is on a
// disabled one.
func (database *Database) generatedAssetOnDisabledSourceTx(ctx context.Context, tx *sql.Tx,
	asset GeneratedAsset) (bool, error) {
	var count int
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT
		(SELECT COUNT(*) FROM file_locations fl JOIN library_sources ls ON ls.id = fl.source_id
			WHERE fl.blob_id = ? AND fl.library_id = ? AND ls.enabled = ? AND `+usableFileCopySQL+`)
		+ (SELECT COUNT(*) FROM archive_image_locations ail JOIN file_locations fl ON fl.id = ail.archive_location_id
			JOIN library_sources ls ON ls.id = ail.source_id WHERE ail.member_blob_id = ? AND ail.library_id = ?
			AND ls.enabled = ? AND `+usableArchiveCopySQL+`)`),
		asset.BlobID, asset.LibraryID, false, asset.BlobID, asset.LibraryID, false).Scan(&count); err != nil {
		return false, fmt.Errorf("check generated asset sources: %w", err)
	}
	return count > 0, nil
}

// ErrGeneratedAssetNoReadableCopy reports a claim that found no usable copy of
// the asset's file on any source, enabled or not, and recorded the wait
// (no_readable_copy): a copy can come back (a failed deletion restores it),
// and the sweep then queues it again.
var ErrGeneratedAssetNoReadableCopy = fmt.Errorf("%w: no readable copy of its file", ErrGeneratedAssetNotFound)

// ErrGeneratedAssetClaimDeferred reports a claim that could not take its
// locks in time: a deferral, with no attempt spent and nothing recorded.
var ErrGeneratedAssetClaimDeferred = errors.New("generated asset claim deferred: its sources are busy")

// claimLockTimeout bounds how long a claim waits for its locks (PostgreSQL).
var claimLockTimeout = 5 * time.Second

// updateSourceAfterRead, when set by a test, runs in UpdateLibrarySource
// after it reads the source and before its transaction.
var updateSourceAfterRead func()

// usableFileCopySQL is a file copy (file_locations fl of source ls) a claim
// reads: available, on a filesystem source or Velvet's managed store. With
// usableArchiveCopySQL it is the one definition of a usable copy, shared by
// the claim, the wait check, the resume and the sweep.
const usableFileCopySQL = `fl.available = TRUE AND (ls.kind = 'filesystem'
	OR (ls.kind = 'object_store' AND ls.system_managed = TRUE))`

// usableArchiveCopySQL is an archive member copy (archive_image_locations
// ail, in archive file fl, of source ls) a claim reads: the member and its
// archive file both available, on a filesystem source.
const usableArchiveCopySQL = `ail.available = TRUE AND fl.available = TRUE AND ls.kind = 'filesystem'`

// enabledUsableCopySQL reports, for generated asset ga, a usable copy of its
// file on an enabled source.
const enabledUsableCopySQL = `(EXISTS (SELECT 1 FROM file_locations fl JOIN library_sources ls ON ls.id = fl.source_id
		WHERE fl.blob_id = ga.blob_id AND fl.library_id = ga.library_id AND ls.enabled = TRUE AND ` + usableFileCopySQL + `)
	OR EXISTS (SELECT 1 FROM archive_image_locations ail JOIN file_locations fl ON fl.id = ail.archive_location_id
		JOIN library_sources ls ON ls.id = ail.source_id
		WHERE ail.member_blob_id = ga.blob_id AND ail.library_id = ga.library_id AND ls.enabled = TRUE
		AND ` + usableArchiveCopySQL + `))`

// sourceWaitSweepPages bounds one sweep: at most this many pages of waits.
const sourceWaitSweepPages = 50

// sourceWaitSQL selects generated asset ga waiting for a usable copy: failed
// as source_disabled (its copies are on disabled sources) or no_readable_copy
// (it had none), neither of which spent an attempt. The partial index
// generated_assets_waits has exactly this predicate.
const sourceWaitSQL = `ga.status = 'failed' AND ga.error_code IN ('source_disabled', 'no_readable_copy')`

// ErrSourceWaitsRemain reports a sweep that reached its bound with waits
// possibly left: run it again soon.
var ErrSourceWaitsRemain = errors.New("source waits remain past this sweep's bound")

// ReconcileSourceWaits is the safety net that makes resuming waits eventually
// consistent: it queues again, in pages
// of batch, every generated asset waiting for a copy (sourceWaitSQL) whose
// file has a usable copy on an enabled source, the way an enable resumes one,
// whatever race left it waiting. It resets no attempts and raises no reopen
// count (the explicit reopen owns those), skips what is no longer such a wait,
// and costs one scan of a partial index when nothing waits. It returns how
// many it queued, with ErrSourceWaitsRemain when it stopped at its bound
// (each queued wait is already committed).
func (database *Database) ReconcileSourceWaits(ctx context.Context, batch int) (int, error) {
	if batch < 1 {
		batch = 200
	}
	requeued, after := 0, ""
	for page := 0; page < sourceWaitSweepPages; page++ {
		rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT ga.id FROM generated_assets ga
			WHERE `+sourceWaitSQL+` AND ga.id > ? AND `+enabledUsableCopySQL+`
			ORDER BY ga.id LIMIT ?`), after, batch)
		if err != nil {
			return requeued, fmt.Errorf("list source waits: %w", err)
		}
		var ids []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				_ = rows.Close()
				return requeued, fmt.Errorf("scan source wait: %w", err)
			}
			ids = append(ids, id)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return requeued, fmt.Errorf("list source waits: %w", err)
		}
		_ = rows.Close()
		for _, id := range ids {
			queued, err := database.requeueSourceWait(ctx, id)
			if err != nil {
				return requeued, err
			}
			if queued {
				requeued++
			}
		}
		if len(ids) < batch {
			return requeued, nil
		}
		after = ids[len(ids)-1]
	}
	return requeued, ErrSourceWaitsRemain
}

// requeueSourceWait queues one wait again in its own transaction, locks
// taken in the one order (its sources, then it) with the claim's bounded
// wait, if it is still a wait with a usable copy on an enabled source. A lock
// that times out leaves it for the next sweep.
func (database *Database) requeueSourceWait(ctx context.Context, assetID string) (bool, error) {
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin source wait requeue: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	queued, err := func() (bool, error) {
		if err := database.boundLockWaitTx(ctx, tx); err != nil {
			return false, err
		}
		if err := database.lockGeneratedAssetSourcesTx(ctx, tx, assetID); err != nil {
			return false, err
		}
		asset, err := scanGeneratedAsset(tx.QueryRowContext(ctx, database.bind(`SELECT `+generatedAssetColumns+
			` FROM generated_assets WHERE id = ? FOR UPDATE`), assetID))
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("get source wait %s: %w", assetID, err)
		}
		if asset.Status != string(GeneratedAssetFailed) ||
			(asset.Error.Code != "source_disabled" && asset.Error.Code != "no_readable_copy") {
			return false, nil
		}
		var usable int
		if err := tx.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM generated_assets ga WHERE ga.id = ? AND `+
			enabledUsableCopySQL), assetID).Scan(&usable); err != nil {
			return false, fmt.Errorf("check source wait %s: %w", assetID, err)
		}
		if usable == 0 {
			return false, nil
		}
		now := time.Now().UTC()
		if err := database.resumeHeldAssetTx(ctx, tx, asset,
			fmt.Sprintf("source-sweep-%s-%d", assetID, now.UnixNano()), now); err != nil {
			return false, err
		}
		return true, tx.Commit()
	}()
	if isLockTimeout(err) {
		return false, nil
	}
	return queued, err
}

// resumeHeldAssetTx queues a held asset again under key. A seek manifest
// whose sprite is not ready or a preview replacement that cannot run yet
// stays stale for the presentation walk.
func (database *Database) resumeHeldAssetTx(ctx context.Context, tx *sql.Tx, asset GeneratedAsset, key string,
	now time.Time) error {
	if asset.Type != string(SeekAssetVTT) || database.requireReadyVTTSpriteTx(ctx, tx, asset.LibraryID, asset.Parameters) == nil {
		_, _, _, err := database.queueRegenerationTx(ctx, tx, asset.LibraryID, asset.ID, asset, key,
			priorityBackground, time.Time{})
		if !errors.Is(err, ErrPreviewRefreshDeferred) {
			if err != nil {
				return fmt.Errorf("queue the repair of generated asset %s: %w", asset.ID, err)
			}
			return nil
		}
	}
	// Leave a manifest for its sprite or a preview replacement for the
	// current-window walk. Neither should hold up the rest of a source reopen.
	if _, err := tx.ExecContext(ctx, database.bind(`UPDATE generated_assets SET status = ?,
		stale_at = ?, error_code = NULL, error_message = NULL, updated_at = ? WHERE id = ?`),
		GeneratedAssetStale, formatTime(now), formatTime(now), asset.ID); err != nil {
		return fmt.Errorf("leave generated asset %s stale for repair: %w", asset.ID, err)
	}
	return nil
}

// boundLockWaitTx bounds, on PostgreSQL, every lock wait in the transaction
// to claimLockTimeout.
func (database *Database) boundLockWaitTx(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("SET LOCAL lock_timeout = %d", claimLockTimeout.Milliseconds())); err != nil {
		return fmt.Errorf("bound lock wait: %w", err)
	}
	return nil
}

// isLockTimeout reports a PostgreSQL lock_timeout (SQLSTATE 55P03).
func isLockTimeout(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "55p03") || strings.Contains(message, "lock timeout")
}

// DeferGeneratedAssetJob returns a generated-asset job this worker leases to
// the queue with its attempt given back and no error recorded: its claim could
// not take its locks in time, which is no failure.
// The asset stays pending (or returns to pending after an executor hold).
func (database *Database) DeferGeneratedAssetJob(ctx context.Context, jobID, workerID string) error {
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin generated asset deferral: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	job, err := scanJob(tx.QueryRowContext(ctx, database.bind(`SELECT `+jobColumns+` FROM operational_jobs WHERE id=?`),
		jobID))
	if errors.Is(err, sql.ErrNoRows) {
		return ErrJobNotFound
	}
	if err != nil {
		return fmt.Errorf("get job to defer: %w", err)
	}
	if job.Type != JobTypeGeneratedAsset || job.Status != JobRunning || job.LeaseOwner != workerID {
		return ErrJobConflict
	}
	now := time.Now().UTC()
	previousNano := job.UpdatedUnixNano
	job.Status, job.Error, job.LeaseOwner, job.LeaseExpiresAt = JobQueued, JobError{}, "", nil
	job.UpdatedAt, job.UpdatedUnixNano = now, now.UnixNano()
	result, err := tx.ExecContext(ctx, database.bind(`UPDATE operational_jobs SET status=?,error_code='',error_message='',
		attempt=CASE WHEN attempt > 0 THEN attempt - 1 ELSE 0 END,lease_owner='',lease_expires_at=NULL,
		updated_unix_nano=?,updated_at=?,queue_class=? WHERE id=? AND status=? AND lease_owner=? AND updated_unix_nano=?`),
		JobQueued, job.UpdatedUnixNano, formatTime(now), metadataQueueClass(job.Type, job.RequestJSON), job.ID,
		JobRunning, workerID, previousNano)
	if err != nil {
		return fmt.Errorf("defer generated asset job: %w", err)
	}
	if count, err := result.RowsAffected(); err != nil || count != 1 {
		if err != nil {
			return fmt.Errorf("read generated asset deferral: %w", err)
		}
		return ErrJobConflict
	}
	if _, err := tx.ExecContext(ctx, `UPDATE generated_assets SET status='pending', updated_at=$2
		WHERE job_id=$1 AND status='running'`, jobID, formatTime(now)); err != nil {
		return fmt.Errorf("return deferred generated asset to pending: %w", err)
	}
	if _, err := database.appendJobEventTx(ctx, tx, &job, "deferred", json.RawMessage(`{}`)); err != nil {
		return err
	}
	return tx.Commit()
}

// ErrGeneratedAssetSourceDisabled reports a claim whose asset can only be read
// from a disabled source: it waits for the source.
var ErrGeneratedAssetSourceDisabled = errors.New("generated asset source is disabled")
