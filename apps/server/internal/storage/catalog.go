package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/contentcategory"
	"github.com/Velvet-Project/velvet-server/internal/stereopreview"
)

var (
	ErrInvalidCanonicalGraph = errors.New("invalid canonical media graph")
	ErrSceneNotFound         = errors.New("scene not found")
	ErrExternalAliasNotFound = errors.New("external alias not found")
)

type Scene struct {
	ContentType         string               `json:"contentType,omitempty"`
	ContentTypeOverride string               `json:"contentTypeOverride,omitempty"`
	ID                  string               `json:"id"`
	LibraryID           string               `json:"libraryId"`
	Title               string               `json:"title"`
	Description         string               `json:"description"`
	ReleaseDate         string               `json:"releaseDate"`
	StudioCode          string               `json:"studioCode"`
	Director            string               `json:"director"`
	URLs                []string             `json:"urls"`
	CustomFields        map[string]string    `json:"customFields"`
	MetadataOverrides   []string             `json:"metadataOverrides"`
	Performers          []SceneEntitySummary `json:"performers,omitempty"`
	Studios             []SceneEntitySummary `json:"studios,omitempty"`
	Tags                []SceneEntitySummary `json:"tags,omitempty"`
	DurationMS          int64                `json:"durationMs,omitempty"`
	Width               int64                `json:"width,omitempty"`
	Height              int64                `json:"height,omitempty"`
	VersionCount        int64                `json:"versionCount,omitempty"`
	CardRendition       *SceneCardRendition  `json:"cardRendition,omitempty"`
	IsVR                bool                 `json:"isVr,omitempty"`
	// Projections lists the distinct presentation projections of a browse
	// page's scene, so a player can leave out what it cannot show.
	Projections []string `json:"projections,omitempty"`
	// PresentationFormats lists the distinct frame formats of a browse page's
	// scene, so a player that cannot show a
	// right-eye-first fisheye frame can leave the scene out too.
	PresentationFormats []PresentationFormat `json:"presentationFormats,omitempty"`
	Interactive         bool                 `json:"interactive,omitempty"`
	Organized           bool                 `json:"organized"`
	ArtworkState        string               `json:"artworkState,omitempty"`
	ArtworkAssetID      string               `json:"artworkAssetId,omitempty"`
	PreviewState        string               `json:"previewState,omitempty"`
	PreviewAssetID      string               `json:"previewAssetId,omitempty"`
	// PreviewSource is the presentation the preview was made from, so a
	// client can show one eye of a stereo source's preview.
	PreviewSource *PreviewSourceLayout `json:"previewSource,omitempty"`
	// StereoPreviewState, StereoPreviewAssetID and StereoPreview describe the
	// scene's stereo preview, when it has one.
	StereoPreviewState   string                `json:"stereoPreviewState,omitempty"`
	StereoPreviewAssetID string                `json:"stereoPreviewAssetId,omitempty"`
	StereoPreview        *stereopreview.Layout `json:"stereoPreview,omitempty"`
	ScrubberState        string                `json:"scrubberState,omitempty"`
	ScrubberAssetID      string                `json:"scrubberAssetId,omitempty"`
	// CoverWait is set while the frame-cover gate holds the scene's cover:
	// clients show its backup still.
	CoverWait *SceneCoverWait `json:"-"`
	// ScrubberSource is the presentation the thumbnail timeline was made
	// from, which can differ from the preview's.
	ScrubberSource *PreviewSourceLayout `json:"scrubberSource,omitempty"`
	CreatedAt      time.Time            `json:"createdAt"`
	UpdatedAt      time.Time            `json:"updatedAt"`
}

// PreviewSourceLayout is the VR layout of the presentation a preview was made
// from.
type PreviewSourceLayout struct {
	Projection   string `json:"projection"`
	StereoLayout string `json:"stereoLayout"`
	EyeOrder     string `json:"eyeOrder"`
}

type SceneEntitySummary struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type Edition struct {
	ID        string    `json:"id"`
	SceneID   string    `json:"sceneId"`
	Position  int64     `json:"position"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"createdAt"`
}

type Presentation struct {
	ID            string                        `json:"id"`
	EditionID     string                        `json:"editionId"`
	Position      int64                         `json:"position"`
	Kind          string                        `json:"kind"`
	Projection    string                        `json:"projection"`
	HorizontalFOV float64                       `json:"horizontalFov"`
	VerticalFOV   float64                       `json:"verticalFov"`
	StereoLayout  string                        `json:"stereoLayout"`
	EyeOrder      string                        `json:"eyeOrder"`
	LensProfile   string                        `json:"lensProfile"`
	Rendering     PresentationRenderingMetadata `json:"rendering"`
	FlatViewMode  string                        `json:"flatViewMode"`
	CreatedAt     time.Time                     `json:"createdAt"`
}

type PresentationOrientation struct {
	Yaw   float64 `json:"yaw"`
	Pitch float64 `json:"pitch"`
	Roll  float64 `json:"roll"`
}

type PresentationTextureRegion struct {
	U      float64 `json:"u"`
	V      float64 `json:"v"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

type PresentationLensCalibration struct {
	Model        string    `json:"model"`
	Version      string    `json:"version"`
	FocalScale   float64   `json:"focalScale"`
	CenterX      float64   `json:"centerX"`
	CenterY      float64   `json:"centerY"`
	RadiusX      float64   `json:"radiusX"`
	RadiusY      float64   `json:"radiusY"`
	Coefficients []float64 `json:"coefficients"`
}

type PresentationCubemapMetadata struct {
	Layout        string  `json:"layout"`
	PaddingRatioU float64 `json:"paddingRatioU"`
	PaddingRatioV float64 `json:"paddingRatioV"`
}

type PresentationRenderingMetadata struct {
	Orientation      PresentationOrientation     `json:"orientation"`
	ProjectionBounds PresentationTextureRegion   `json:"projectionBounds"`
	LeftEyeRegion    PresentationTextureRegion   `json:"leftEyeRegion"`
	RightEyeRegion   PresentationTextureRegion   `json:"rightEyeRegion"`
	LeftLens         PresentationLensCalibration `json:"leftLens"`
	RightLens        PresentationLensCalibration `json:"rightLens"`
	Cubemap          PresentationCubemapMetadata `json:"cubemap"`
}

func defaultPresentationRendering(projection, stereoLayout, eyeOrder, lensProfile string, horizontalFOV, verticalFOV float64) PresentationRenderingMetadata {
	full := PresentationTextureRegion{U: 0, V: 0, Width: 1, Height: 1}
	left, right := full, full
	switch stereoLayout {
	case "side_by_side":
		left = PresentationTextureRegion{U: 0, V: 0, Width: .5, Height: 1}
		right = PresentationTextureRegion{U: .5, V: 0, Width: .5, Height: 1}
	case "top_bottom":
		left = PresentationTextureRegion{U: 0, V: 0, Width: 1, Height: .5}
		right = PresentationTextureRegion{U: 0, V: .5, Width: 1, Height: .5}
	}
	if eyeOrder == "right_first" && stereoLayout != "mono" {
		left, right = right, left
	}
	lens := PresentationLensCalibration{Model: "none", Version: "1", FocalScale: 1, CenterX: .5, CenterY: .5,
		RadiusX: .5, RadiusY: .5, Coefficients: []float64{}}
	if strings.HasPrefix(projection, "fisheye") {
		limit := math.Min(horizontalFOV, verticalFOV) * math.Pi / 360
		if limit > 0 {
			lens.FocalScale = 1 / limit
		}
		// Every fisheye lens Core models is equidistant. The lens profile
		// (MKX200, MKX220, VRCA220, RF52, FISHEYE190) stays on the
		// presentation; only MKX200 has its own calibration version.
		lens.Model = "equidistant_v1"
		if strings.EqualFold(strings.TrimSpace(lensProfile), "mkx200") {
			lens.Version = "mkx200-v1"
		}
	}
	cubemap := PresentationCubemapMetadata{}
	if projection == "cubemap_360" {
		cubemap.Layout = "google_3x2"
	}
	return PresentationRenderingMetadata{ProjectionBounds: full, LeftEyeRegion: left, RightEyeRegion: right,
		LeftLens: lens, RightLens: lens, Cubemap: cubemap}
}

func NormalizePresentationRendering(presentation Presentation) PresentationRenderingMetadata {
	if presentationRenderingAbsent(presentation.Rendering) {
		return defaultPresentationRendering(presentation.Projection, presentation.StereoLayout,
			presentation.EyeOrder, presentation.LensProfile, presentation.HorizontalFOV, presentation.VerticalFOV)
	}
	return presentation.Rendering
}

func encodePresentationRendering(value CreatePresentationParams) (string, error) {
	metadata := value.Rendering
	if presentationRenderingAbsent(metadata) {
		metadata = defaultPresentationRendering(strings.TrimSpace(value.Projection), strings.TrimSpace(value.StereoLayout),
			strings.TrimSpace(value.EyeOrder), strings.TrimSpace(value.LensProfile), value.HorizontalFOV, value.VerticalFOV)
	}
	if err := validatePresentationRendering(metadata, strings.TrimSpace(value.Projection), value.HorizontalFOV, value.VerticalFOV); err != nil {
		return "", fmt.Errorf("%w: invalid rendering metadata: %v", ErrInvalidCanonicalGraph, err)
	}
	payload, err := json.Marshal(metadata)
	if err != nil {
		return "", fmt.Errorf("encode presentation rendering metadata: %w", err)
	}
	return string(payload), nil
}

func presentationRenderingAbsent(value PresentationRenderingMetadata) bool {
	return value.Orientation == (PresentationOrientation{}) &&
		value.ProjectionBounds == (PresentationTextureRegion{}) &&
		value.LeftEyeRegion == (PresentationTextureRegion{}) &&
		value.RightEyeRegion == (PresentationTextureRegion{}) &&
		lensCalibrationAbsent(value.LeftLens) && lensCalibrationAbsent(value.RightLens) &&
		value.Cubemap == (PresentationCubemapMetadata{})
}

func lensCalibrationAbsent(value PresentationLensCalibration) bool {
	return value.Model == "" && value.Version == "" && value.FocalScale == 0 && value.CenterX == 0 && value.CenterY == 0 &&
		value.RadiusX == 0 && value.RadiusY == 0 && value.Coefficients == nil
}

func decodePresentationRendering(payload string, presentation Presentation) (PresentationRenderingMetadata, error) {
	metadata := defaultPresentationRendering(presentation.Projection, presentation.StereoLayout,
		presentation.EyeOrder, presentation.LensProfile, presentation.HorizontalFOV, presentation.VerticalFOV)
	if strings.TrimSpace(payload) != "" && strings.TrimSpace(payload) != "{}" {
		if err := json.Unmarshal([]byte(payload), &metadata); err != nil {
			return PresentationRenderingMetadata{}, fmt.Errorf("decode presentation rendering metadata: %w", err)
		}
	}
	if err := validatePresentationRendering(metadata, presentation.Projection, presentation.HorizontalFOV, presentation.VerticalFOV); err != nil {
		return PresentationRenderingMetadata{}, fmt.Errorf("decode presentation rendering metadata: %w", err)
	}
	return metadata, nil
}

func validatePresentationRendering(value PresentationRenderingMetadata, projection string, horizontalFOV, verticalFOV float64) error {
	finite := func(number float64) bool { return !math.IsNaN(number) && !math.IsInf(number, 0) }
	if !finite(value.Orientation.Yaw) || !finite(value.Orientation.Pitch) || !finite(value.Orientation.Roll) ||
		math.Abs(value.Orientation.Yaw) > 360 || math.Abs(value.Orientation.Pitch) > 360 || math.Abs(value.Orientation.Roll) > 360 {
		return errors.New("orientation must be finite degrees")
	}
	validRegion := func(region PresentationTextureRegion) bool {
		return finite(region.U) && finite(region.V) && finite(region.Width) && finite(region.Height) &&
			region.U >= 0 && region.V >= 0 && region.Width > 0 && region.Height > 0 &&
			region.U+region.Width <= 1.0000001 && region.V+region.Height <= 1.0000001
	}
	if !validRegion(value.ProjectionBounds) || !validRegion(value.LeftEyeRegion) || !validRegion(value.RightEyeRegion) {
		return errors.New("texture regions must be normalized and non-empty")
	}
	validLens := func(lens PresentationLensCalibration) bool {
		if strings.TrimSpace(lens.Model) == "" || strings.TrimSpace(lens.Version) == "" || len(lens.Model) > 80 ||
			len(lens.Version) > 40 || lens.Coefficients == nil || !finite(lens.FocalScale) || lens.FocalScale <= 0 ||
			lens.FocalScale > 1000 || !finite(lens.CenterX) || !finite(lens.CenterY) ||
			!finite(lens.RadiusX) || !finite(lens.RadiusY) || lens.CenterX < 0 || lens.CenterX > 1 ||
			lens.CenterY < 0 || lens.CenterY > 1 || lens.RadiusX <= 0 || lens.RadiusX > 1 ||
			lens.RadiusY <= 0 || lens.RadiusY > 1 || len(lens.Coefficients) > 16 {
			return false
		}
		for _, coefficient := range lens.Coefficients {
			if !finite(coefficient) || math.Abs(coefficient) > 1000 {
				return false
			}
		}
		return true
	}
	if !validLens(value.LeftLens) || !validLens(value.RightLens) {
		return errors.New("lens calibration is invalid")
	}
	isFisheye := strings.HasPrefix(projection, "fisheye")
	if (isFisheye && (value.LeftLens.Model != "equidistant_v1" || value.RightLens.Model != "equidistant_v1")) ||
		(!isFisheye && (value.LeftLens.Model != "none" || value.RightLens.Model != "none")) {
		return errors.New("lens calibration does not match the projection")
	}
	validVersion := func(lens PresentationLensCalibration) bool {
		if lens.Model == "none" {
			return lens.Version == "1" && len(lens.Coefficients) == 0
		}
		return lens.Model == "equidistant_v1" && (lens.Version == "1" || lens.Version == "mkx200-v1")
	}
	if !validVersion(value.LeftLens) || !validVersion(value.RightLens) {
		return errors.New("lens calibration version is unsupported")
	}
	if isFisheye {
		limit := math.Min(horizontalFOV, verticalFOV) * math.Pi / 360
		if limit <= 0 || !safeEquidistantLens(value.LeftLens, limit) || !safeEquidistantLens(value.RightLens, limit) {
			return errors.New("lens calibration is not monotonic within its field of view")
		}
	}
	if value.Cubemap.Layout != "" && value.Cubemap.Layout != "google_3x2" {
		return errors.New("cubemap layout is unsupported")
	}
	if !finite(value.Cubemap.PaddingRatioU) || !finite(value.Cubemap.PaddingRatioV) ||
		value.Cubemap.PaddingRatioU < 0 || value.Cubemap.PaddingRatioU >= .5 ||
		value.Cubemap.PaddingRatioV < 0 || value.Cubemap.PaddingRatioV >= .5 {
		return errors.New("cubemap padding is invalid")
	}
	if projection == "cubemap_360" && value.Cubemap.Layout != "google_3x2" {
		return errors.New("cubemap layout is required")
	}
	return nil
}

func safeEquidistantLens(lens PresentationLensCalibration, limit float64) bool {
	previous := -1.0
	for step := 0; step <= 256; step++ {
		theta := limit * float64(step) / 256
		polynomial, power := 1.0, theta*theta
		for _, coefficient := range lens.Coefficients {
			polynomial += coefficient * power
			power *= theta * theta
		}
		radial := lens.FocalScale * theta * polynomial
		if math.IsNaN(radial) || math.IsInf(radial, 0) || radial < previous || radial < 0 ||
			lens.CenterX-radial*lens.RadiusX < -0.0000001 || lens.CenterX+radial*lens.RadiusX > 1.0000001 ||
			lens.CenterY-radial*lens.RadiusY < -0.0000001 || lens.CenterY+radial*lens.RadiusY > 1.0000001 {
			return false
		}
		previous = radial
	}
	return true
}

type Rendition struct {
	ID             string `json:"id"`
	PresentationID string `json:"presentationId"`
	BlobID         string `json:"blobId"`
	Position       int64  `json:"position"`
	Label          string `json:"label"`
	Container      string `json:"container"`
	VideoCodec     string `json:"videoCodec"`
	AudioCodec     string `json:"audioCodec"`
	SubtitleCodec  string `json:"subtitleCodec"`
	HDRFormat      string `json:"hdrFormat"`
	BitDepth       int64  `json:"bitDepth"`
	Width          int64  `json:"width"`
	Height         int64  `json:"height"`
	Bitrate        int64  `json:"bitrate"`
	DurationMS     int64  `json:"durationMs"`
	FrameRate      string `json:"frameRate"`
	// VideoProfile and VideoLevel are FFprobe's values for the first video
	// stream of a completed inspection; empty when unknown.
	VideoProfile string `json:"videoProfile,omitempty"`
	VideoLevel   string `json:"videoLevel,omitempty"`
	// Dolby Vision profile, level and base-layer compatibility id of a
	// completed inspection; -1 when absent.
	DolbyVisionProfile       int64 `json:"-"`
	DolbyVisionLevel         int64 `json:"-"`
	DolbyVisionCompatibility int64 `json:"-"`
	// ChromaSubsampling and AudioBitrate (the first audio stream's) come
	// from a completed inspection; empty or zero when unknown.
	ChromaSubsampling string      `json:"-"`
	AudioBitrate      int64       `json:"-"`
	Colour            VideoColour `json:"-"`
	// AudioStreams are a completed inspection's audio streams in file order
	// (the n of FFmpeg's 0:a:n); nil when unknown.
	AudioStreams []AudioStream `json:"-"`
	// NominalFrameRate is the inspected r_frame_rate (FrameRate is the
	// average); empty when unknown or inspected before it was stored.
	NominalFrameRate string    `json:"nominalFrameRate,omitempty"`
	CreatedAt        time.Time `json:"createdAt"`
}

type ExternalAlias struct {
	Namespace  string    `json:"namespace"`
	ExternalID string    `json:"externalId"`
	SceneID    string    `json:"sceneId"`
	CreatedAt  time.Time `json:"createdAt"`
}

type BlobAvailability struct {
	BlobID             string              `json:"blobId"`
	SHA256             string              `json:"sha256"`
	SizeBytes          int64               `json:"sizeBytes"`
	AvailableLocations []AvailableLocation `json:"availableLocations"`
}

type AvailableLocation struct {
	ID            string            `json:"id"`
	LibraryID     string            `json:"libraryId"`
	SourceID      string            `json:"sourceId"`
	SourceName    string            `json:"sourceName"`
	SourceKind    LibrarySourceKind `json:"sourceKind"`
	SourceEnabled bool              `json:"sourceEnabled"`
	Available     bool              `json:"available"`
	MissingAt     *time.Time        `json:"missingAt"`
}

type PresentationGraph struct {
	Presentation       Presentation        `json:"presentation"`
	ProjectionEvidence *ProjectionEvidence `json:"projectionEvidence,omitempty"`
	Renditions         []RenditionGraph    `json:"renditions"`
}

type RenditionGraph struct {
	Rendition    Rendition        `json:"rendition"`
	Availability BlobAvailability `json:"availability"`
}

type EditionGraph struct {
	Edition       Edition             `json:"edition"`
	Presentations []PresentationGraph `json:"presentations"`
}

type CanonicalSceneGraph struct {
	Library  Library
	Scene    Scene
	Editions []EditionGraph
	Aliases  []ExternalAlias
}

type CreateRenditionParams struct {
	BlobID        string
	Label         string
	Container     string
	VideoCodec    string
	AudioCodec    string
	SubtitleCodec string
	HDRFormat     string
	BitDepth      int64
	Width         int64
	Height        int64
	Bitrate       int64
	DurationMS    int64
}

type CreatePresentationParams struct {
	Kind          string
	Projection    string
	HorizontalFOV float64
	VerticalFOV   float64
	StereoLayout  string
	EyeOrder      string
	LensProfile   string
	Rendering     PresentationRenderingMetadata
	FlatViewMode  string
	Renditions    []CreateRenditionParams
}

type CreateEditionParams struct {
	Name          string
	Presentations []CreatePresentationParams
}

type CreateExternalAliasParams struct {
	Namespace  string
	ExternalID string
}

type CreateCanonicalSceneGraphParams struct {
	LibraryID string
	Title     string
	Editions  []CreateEditionParams
	Aliases   []CreateExternalAliasParams
}

type UpdateSceneParams struct {
	ContentTypeOverride *string
	Title               string
	Actor               string
	Aliases             *[]CreateExternalAliasParams
	SceneMetadataPatch
}

// ListScenesPageParams selects one browse page. SceneIDs, when set, selects
// those scenes and ignores every other browse filter and cursor.
type ListScenesPageParams struct {
	LinksOnly     bool // Headset index needs only IDs and the created-at cursor.
	AvailableOnly bool // Protocol lists require an enabled source, including explicit IDs.
	PageCountOnly bool
	Portrait      bool
	ContentType   string
	SourceIDs     []string
	Review        string
	LibraryID     string
	Query         string
	Sort          string
	Direction     string
	PerformerIDs  []string
	StudioIDs     []string
	TagIDs        []string
	// AnyTagIDs keeps scenes with at least one of these tags (a featured
	// category's tag family); TagIDs requires each of its tags.
	AnyTagIDs []string
	// AnyStudioIDs keeps scenes of at least one of these studios (the
	// studios a person follows); StudioIDs requires each of them.
	AnyStudioIDs []string
	// FeaturedCategory keeps scenes of a featured family, named by its
	// member tag: every member from the stored calculation.
	FeaturedCategory string
	ExcludeSceneIDs  []string
	// WatchedSceneIDs are left out too. They are personal: read for one request, and kept nowhere.
	WatchedSceneIDs     []string
	ExcludePerformerIDs []string
	ExcludeStudioIDs    []string
	ExcludeTagIDs       []string
	SceneIDs            []string
	ReleaseYear         int
	CreatedAfter        *time.Time
	DurationMinMS       *int64
	DurationMaxMS       *int64
	Interactive         bool
	Video               string
	Organized           *bool
	AfterValue          string
	AfterID             string
	// Before reads the page that ends just before the AfterValue/AfterID key instead of the one
	// after it; the items still come in the requested order and HasMore says whether more lie before.
	Before bool
	Limit  int

	// FingerprintMissing keeps scenes with no current perceptual fingerprint, of
	// any supported pHash recipe, on any rendition: the same fact the
	// processing status reports as not ready.
	FingerprintMissing bool

	// Category drops the scenes the content category hides; All keeps
	// every scene.
	Category contentcategory.Category
}

type ScenePage struct {
	Items   []Scene
	HasMore bool
	Total   int64
	// LastSortValue is the sort key of the last item when the key is not a
	// scene column (release_date) or is folded by the database (title), for
	// the next page's cursor.
	LastSortValue string
	// FirstSortValue is the same key of the first item, for the previous page's cursor.
	FirstSortValue string
	// ContentCategoriesPending is set on a page read under a category or VR
	// choice while the library still has content category work queued:
	// the page can lack scenes not yet sorted into the choice.
	ContentCategoriesPending bool
}

func (database *Database) CreateCanonicalSceneGraph(ctx context.Context, params CreateCanonicalSceneGraphParams) (CanonicalSceneGraph, error) {
	params.LibraryID = strings.TrimSpace(params.LibraryID)
	params.Title = strings.TrimSpace(params.Title)
	normalizeMKX200Presentations(&params)
	if err := validateCanonicalSceneGraph(params); err != nil {
		return CanonicalSceneGraph{}, err
	}
	if _, err := database.GetLibrary(ctx, params.LibraryID); err != nil {
		return CanonicalSceneGraph{}, err
	}

	transaction, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return CanonicalSceneGraph{}, fmt.Errorf("begin canonical scene graph: %w", err)
	}
	defer func() { _ = transaction.Rollback() }()
	if len(params.Aliases) > 0 {
		// An alias can combine the new scene into another, which republishes
		// that scene's title: take the library's identity lock first.
		if err := database.lockLibraryIdentitiesTx(ctx, transaction, params.LibraryID); err != nil {
			return CanonicalSceneGraph{}, err
		}
	}

	sceneID, err := newUUIDv7()
	if err != nil {
		return CanonicalSceneGraph{}, fmt.Errorf("create scene identifier: %w", err)
	}
	now := time.Now().UTC()
	if _, err := transaction.ExecContext(ctx, database.bind(`INSERT INTO scenes
		(id, library_id, title, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`),
		sceneID, params.LibraryID, params.Title, formatTime(now), formatTime(now)); err != nil {
		return CanonicalSceneGraph{}, fmt.Errorf("create scene: %w", err)
	}

	for editionPosition, editionParams := range params.Editions {
		editionID, err := newUUID()
		if err != nil {
			return CanonicalSceneGraph{}, fmt.Errorf("create edition identifier: %w", err)
		}
		if _, err := transaction.ExecContext(ctx, database.bind(`INSERT INTO editions
			(id, scene_id, position, name, created_at) VALUES (?, ?, ?, ?, ?)`),
			editionID, sceneID, editionPosition, strings.TrimSpace(editionParams.Name), formatTime(now)); err != nil {
			return CanonicalSceneGraph{}, fmt.Errorf("create edition: %w", err)
		}
		for presentationPosition, presentationParams := range editionParams.Presentations {
			presentationID, err := newUUID()
			if err != nil {
				return CanonicalSceneGraph{}, fmt.Errorf("create presentation identifier: %w", err)
			}
			renderingJSON, err := encodePresentationRendering(presentationParams)
			if err != nil {
				return CanonicalSceneGraph{}, err
			}
			if _, err := transaction.ExecContext(ctx, database.bind(`INSERT INTO presentations
				(id, edition_id, position, kind, projection, horizontal_fov, vertical_fov, stereo_layout,
				eye_order, lens_profile, rendering_metadata_json, flat_view_mode, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
				presentationID, editionID, presentationPosition, strings.TrimSpace(presentationParams.Kind),
				strings.TrimSpace(presentationParams.Projection), presentationParams.HorizontalFOV,
				presentationParams.VerticalFOV, strings.TrimSpace(presentationParams.StereoLayout),
				strings.TrimSpace(presentationParams.EyeOrder), strings.TrimSpace(presentationParams.LensProfile), renderingJSON,
				strings.TrimSpace(presentationParams.FlatViewMode), formatTime(now)); err != nil {
				return CanonicalSceneGraph{}, fmt.Errorf("create presentation: %w", err)
			}
			for renditionPosition, renditionParams := range presentationParams.Renditions {
				if err := requireBlobInLibrary(ctx, database, transaction, params.LibraryID, renditionParams.BlobID); err != nil {
					return CanonicalSceneGraph{}, err
				}
				renditionID, err := newUUID()
				if err != nil {
					return CanonicalSceneGraph{}, fmt.Errorf("create rendition identifier: %w", err)
				}
				if _, err := transaction.ExecContext(ctx, database.bind(`INSERT INTO renditions
					(id, presentation_id, blob_id, position, label, container, video_codec, audio_codec,
					subtitle_codec, hdr_format, bit_depth, width, height, bitrate, duration_ms, created_at)
					VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
					renditionID, presentationID, renditionParams.BlobID, renditionPosition,
					strings.TrimSpace(renditionParams.Label), strings.TrimSpace(renditionParams.Container),
					strings.TrimSpace(renditionParams.VideoCodec), strings.TrimSpace(renditionParams.AudioCodec),
					strings.TrimSpace(renditionParams.SubtitleCodec), strings.TrimSpace(renditionParams.HDRFormat), renditionParams.BitDepth,
					renditionParams.Width, renditionParams.Height, renditionParams.Bitrate,
					renditionParams.DurationMS, formatTime(now)); err != nil {
					return CanonicalSceneGraph{}, fmt.Errorf("create rendition: %w", err)
				}
			}
		}
	}
	for _, alias := range params.Aliases {
		if sceneID, err = database.attachSceneIdentityTx(ctx, transaction, alias.Namespace, alias.ExternalID, sceneID); err != nil {
			return CanonicalSceneGraph{}, fmt.Errorf("create scene external alias: %w", err)
		}
	}
	if err := database.enqueueCatalogChangedTx(ctx, transaction, "catalog.scenes", json.RawMessage(`{"operation":"create"}`)); err != nil {
		return CanonicalSceneGraph{}, err
	}
	if err := transaction.Commit(); err != nil {
		return CanonicalSceneGraph{}, fmt.Errorf("commit canonical scene graph: %w", err)
	}
	return database.GetCanonicalSceneGraph(ctx, sceneID)
}

func normalizeMKX200Presentations(params *CreateCanonicalSceneGraphParams) {
	for editionIndex := range params.Editions {
		for presentationIndex := range params.Editions[editionIndex].Presentations {
			presentation := &params.Editions[editionIndex].Presentations[presentationIndex]
			if strings.EqualFold(strings.TrimSpace(presentation.LensProfile), "mkx200") {
				presentation.Projection = "fisheye_200"
				presentation.HorizontalFOV = 200
				presentation.VerticalFOV = 200
			}
		}
	}
}

// GetPlaybackSceneGraph resolves merged IDs and reads the playback hierarchy
// without catalog-only metadata, aliases, library settings or classification.
// Planning needs only the canonical and library IDs plus playable editions.
func (database *Database) GetPlaybackSceneGraph(ctx context.Context, sceneID string) (CanonicalSceneGraph, error) {
	id, err := database.canonicalSceneID(ctx, strings.TrimSpace(sceneID))
	if err != nil {
		return CanonicalSceneGraph{}, err
	}
	var graph CanonicalSceneGraph
	err = database.sql.QueryRowContext(ctx, database.bind(`SELECT id, library_id FROM scenes WHERE id = ?`), id).
		Scan(&graph.Scene.ID, &graph.Scene.LibraryID)
	if errors.Is(err, sql.ErrNoRows) {
		return CanonicalSceneGraph{}, ErrSceneNotFound
	}
	if err != nil {
		return CanonicalSceneGraph{}, fmt.Errorf("get playback scene: %w", err)
	}
	graph.Editions, err = database.listSceneHierarchy(ctx, id, graph.Scene.LibraryID)
	if err != nil {
		return CanonicalSceneGraph{}, err
	}
	return graph, nil
}

var sceneDetailSQL = `SELECT library.id, library.name, library.created_at, library.updated_at,
 scene.id, scene.title, scene.created_at, scene.updated_at, ` + sceneContentTypeSQL + `,
 COALESCE(scene.content_type_override,''), ` + assistedSceneDescriptionSQL("scene.id") + `
 FROM scenes scene JOIN libraries library ON library.id=scene.library_id WHERE scene.id=$1`

func (database *Database) GetCanonicalSceneGraph(ctx context.Context, sceneID string) (CanonicalSceneGraph, error) {
	var err error
	sceneID, err = database.canonicalSceneID(ctx, strings.TrimSpace(sceneID))
	if err != nil {
		return CanonicalSceneGraph{}, err
	}
	graph := CanonicalSceneGraph{Editions: []EditionGraph{}, Aliases: []ExternalAlias{}}
	var createdAt, updatedAt, description string
	graph.Library, err = scanLibrary(database.sql.QueryRowContext(ctx, sceneDetailSQL, sceneID),
		&graph.Scene.ID, &graph.Scene.Title, &createdAt, &updatedAt, &graph.Scene.ContentType, &graph.Scene.ContentTypeOverride, &description)
	if errors.Is(err, sql.ErrNoRows) {
		return CanonicalSceneGraph{}, ErrSceneNotFound
	}
	if err != nil {
		return CanonicalSceneGraph{}, fmt.Errorf("get scene: %w", err)
	}
	graph.Scene.CreatedAt, err = parseTime(createdAt)
	if err != nil {
		return CanonicalSceneGraph{}, err
	}
	graph.Scene.UpdatedAt, err = parseTime(updatedAt)
	if err != nil {
		return CanonicalSceneGraph{}, err
	}
	graph.Scene.LibraryID = graph.Library.ID
	graph.Scene.Description, err = decodeAssistedSceneDescription(description)
	if err != nil {
		return CanonicalSceneGraph{}, err
	}
	resolved := []Scene{graph.Scene}
	if err := database.hydrateSceneMetadata(ctx, resolved); err != nil {
		return CanonicalSceneGraph{}, err
	}
	graph.Scene = resolved[0]

	if graph.Editions, err = database.listSceneHierarchy(ctx, sceneID, graph.Scene.LibraryID); err != nil {
		return CanonicalSceneGraph{}, err
	}
	if graph.Aliases, err = database.listExternalAliases(ctx, sceneID); err != nil {
		return CanonicalSceneGraph{}, err
	}
	return graph, nil
}

// ResolveExternalAlias resolves a legacy reference when it has one owner
// across the installation. Callers with a library use ResolveExternalAliasInLibrary.
func (database *Database) ResolveExternalAlias(ctx context.Context, namespace, externalID string) (string, error) {
	return database.resolveSceneAlias(ctx, `SELECT MIN(scene_id) FROM scene_external_aliases
		WHERE namespace=? AND external_id=? HAVING COUNT(*)=1`,
		strings.TrimSpace(namespace), strings.TrimSpace(externalID))
}

func (database *Database) ResolveExternalAliasInLibrary(ctx context.Context, libraryID, namespace, externalID string) (string, error) {
	return database.resolveSceneAlias(ctx, `SELECT scene_id FROM scene_external_aliases
		WHERE library_id=? AND namespace=? AND external_id=?`,
		strings.TrimSpace(libraryID), strings.TrimSpace(namespace), strings.TrimSpace(externalID))
}

func (database *Database) resolveSceneAlias(ctx context.Context, query string, args ...any) (string, error) {
	var sceneID string
	err := database.sql.QueryRowContext(ctx, database.bind(query), args...).Scan(&sceneID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrExternalAliasNotFound
	}
	if err != nil {
		return "", fmt.Errorf("resolve external alias: %w", err)
	}
	return sceneID, nil
}

func (database *Database) UpdateScene(ctx context.Context, sceneID string, params UpdateSceneParams) (CanonicalSceneGraph, error) {
	var err error
	sceneID, err = database.canonicalSceneID(ctx, strings.TrimSpace(sceneID))
	if err != nil {
		return CanonicalSceneGraph{}, err
	}
	params.Title = strings.TrimSpace(params.Title)
	if params.Title == "" || len(params.Title) > 500 {
		return CanonicalSceneGraph{}, fmt.Errorf("%w: title must contain 1 to 500 characters", ErrInvalidCanonicalGraph)
	}
	values, err := params.SceneMetadataPatch.values()
	if err != nil {
		return CanonicalSceneGraph{}, err
	}
	if params.Aliases != nil {
		seen := make(map[string]struct{}, len(*params.Aliases))
		for _, alias := range *params.Aliases {
			namespace, externalID := strings.TrimSpace(alias.Namespace), strings.TrimSpace(alias.ExternalID)
			key := namespace + "\x00" + externalID
			if namespace == "" || len(namespace) > 120 || externalID == "" || len(externalID) > 191 {
				return CanonicalSceneGraph{}, fmt.Errorf("%w: invalid external alias", ErrInvalidCanonicalGraph)
			}
			if _, duplicate := seen[key]; duplicate {
				return CanonicalSceneGraph{}, fmt.Errorf("%w: duplicate external alias", ErrInvalidCanonicalGraph)
			}
			seen[key] = struct{}{}
		}
	}
	transaction, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return CanonicalSceneGraph{}, fmt.Errorf("begin scene update: %w", err)
	}
	defer func() { _ = transaction.Rollback() }()
	if params.Aliases != nil {
		// An alias can combine this scene into another, which republishes
		// that scene's title: take the library's identity lock first, before
		// any scene row (the order applies and the title pass take them).
		var libraryID string
		if err := transaction.QueryRowContext(ctx, database.bind(`SELECT library_id FROM scenes WHERE id = ?`),
			strings.TrimSpace(sceneID)).Scan(&libraryID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return CanonicalSceneGraph{}, ErrSceneNotFound
			}
			return CanonicalSceneGraph{}, fmt.Errorf("find scene library: %w", err)
		}
		if err := database.lockLibraryIdentitiesTx(ctx, transaction, libraryID); err != nil {
			return CanonicalSceneGraph{}, err
		}
	}
	var override any
	if params.ContentTypeOverride != nil {
		switch *params.ContentTypeOverride {
		case "scene", "film", "inherit":
			override = *params.ContentTypeOverride
		default:
			return CanonicalSceneGraph{}, fmt.Errorf("%w: invalid content type override", ErrInvalidCanonicalGraph)
		}
	}
	result, err := transaction.ExecContext(ctx, database.bind(`UPDATE scenes SET title = ?, updated_at = ?,
		content_type_override = NULLIF(COALESCE(?::text, content_type_override), 'inherit') WHERE id = ?`),
		params.Title, formatTime(time.Now().UTC()), override, strings.TrimSpace(sceneID))
	if err != nil {
		return CanonicalSceneGraph{}, fmt.Errorf("update scene: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return CanonicalSceneGraph{}, fmt.Errorf("read updated scene count: %w", err)
	}
	if affected == 0 {
		return CanonicalSceneGraph{}, ErrSceneNotFound
	}
	if err := database.writeSceneMetadataOverrides(ctx, transaction, strings.TrimSpace(sceneID), params.Actor, params.ResetFields, values); err != nil {
		return CanonicalSceneGraph{}, err
	}
	if params.Aliases != nil {
		remove := `DELETE FROM scene_external_aliases WHERE scene_id=?`
		args := []any{sceneID}
		if len(*params.Aliases) > 0 {
			// Keep retained rows, especially a copied alias whose original
			// still belongs to a scene in another library.
			remove += ` AND (namespace,external_id) NOT IN (` +
				strings.TrimSuffix(strings.Repeat("(?,?),", len(*params.Aliases)), ",") + ")"
			for _, alias := range *params.Aliases {
				args = append(args, strings.TrimSpace(alias.Namespace), strings.TrimSpace(alias.ExternalID))
			}
		}
		deleted, err := transaction.ExecContext(ctx, database.bind(remove), args...)
		if err != nil {
			return CanonicalSceneGraph{}, fmt.Errorf("replace scene external aliases: %w", err)
		}
		removed, err := deleted.RowsAffected()
		if err != nil {
			return CanonicalSceneGraph{}, fmt.Errorf("count replaced scene aliases: %w", err)
		}
		var retained int
		if err := transaction.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM scene_external_aliases WHERE scene_id=?`),
			sceneID).Scan(&retained); err != nil {
			return CanonicalSceneGraph{}, fmt.Errorf("count retained scene aliases: %w", err)
		}
		if removed > 0 || retained != len(*params.Aliases) {
			if err := database.markSceneIdentityEditedTx(ctx, transaction, sceneID); err != nil {
				return CanonicalSceneGraph{}, err
			}
		}
		if removed > 0 {
			if err := database.releaseRemovedSceneMatchTransfersTx(ctx, transaction, sceneID); err != nil {
				return CanonicalSceneGraph{}, err
			}
		}
		for _, alias := range *params.Aliases {
			if sceneID, err = database.attachSceneIdentityTx(ctx, transaction, alias.Namespace, alias.ExternalID, sceneID); err != nil {
				if errors.Is(err, ErrMetadataMatchOwned) || isUniqueConstraintError(err) {
					return CanonicalSceneGraph{}, fmt.Errorf("%w: external alias already belongs to another scene", ErrInvalidCanonicalGraph)
				}
				return CanonicalSceneGraph{}, fmt.Errorf("replace scene external aliases: %w", err)
			}
		}
	}
	if err := database.enqueueCatalogChangedTx(ctx, transaction, "catalog.scenes", json.RawMessage(`{"operation":"update"}`)); err != nil {
		return CanonicalSceneGraph{}, err
	}
	if err := transaction.Commit(); err != nil {
		return CanonicalSceneGraph{}, fmt.Errorf("commit scene update: %w", err)
	}
	return database.GetCanonicalSceneGraph(ctx, sceneID)
}

func (database *Database) ListScenes(ctx context.Context, libraryID string) ([]Scene, error) {
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT id, library_id, title, created_at, updated_at
		FROM scenes WHERE library_id = ? AND NOT EXISTS (SELECT 1 FROM scene_identity_merges m
		WHERE m.source_scene_id=scenes.id) ORDER BY created_at, id`), strings.TrimSpace(libraryID))
	if err != nil {
		return nil, fmt.Errorf("list scenes: %w", err)
	}
	defer rows.Close()
	result := make([]Scene, 0)
	for rows.Next() {
		var scene Scene
		var createdAt, updatedAt string
		if err := rows.Scan(&scene.ID, &scene.LibraryID, &scene.Title, &createdAt, &updatedAt); err != nil {
			return nil, fmt.Errorf("scan scene: %w", err)
		}
		scene.CreatedAt, err = parseTime(createdAt)
		if err != nil {
			return nil, err
		}
		scene.UpdatedAt, err = parseTime(updatedAt)
		if err != nil {
			return nil, err
		}
		result = append(result, scene)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate scenes: %w", err)
	}
	return result, nil
}

// Presentation classification is based on reviewed or inferred VR metadata. A 2:1
// canvas alone is ordinary video until a projection or stereo signal establishes VR.
const presentationIsVRSQL = `(LOWER(video_presentation.projection) NOT IN ('','flat','rectilinear','2d')
	OR LOWER(video_presentation.stereo_layout) NOT IN ('','mono','none','2d'))`

// ListScenesPage reads a page of a library's scenes. Under a category or VR choice it also says
// whether the library still has content category work queued, as the page can then
// lack scenes not yet sorted into the choice; a read under no choice does no extra work.
func (database *Database) ListScenesPage(ctx context.Context, params ListScenesPageParams) (ScenePage, error) {
	text := len(params.SceneIDs) == 0 && strings.TrimSpace(params.Query) != ""
	page, err := readSearchPage(ctx, text, func(serial bool) (ScenePage, error) {
		return database.listScenesPage(ctx, params, serial)
	})
	if err != nil || len(params.SceneIDs) > 0 ||
		(params.Category == contentcategory.All && strings.TrimSpace(params.Video) == "") {
		return page, err
	}
	page.ContentCategoriesPending, err = database.ContentCategoriesPending(ctx, strings.TrimSpace(params.LibraryID))
	return page, err
}

func (database *Database) listScenesPage(ctx context.Context, params ListScenesPageParams, serial bool) (ScenePage, error) {
	if params.Portrait {
		if len(params.SceneIDs) > 0 || params.Video == "vr" || params.ContentType != "" && params.ContentType != "scene" {
			return ScenePage{}, ErrInvalidCanonicalGraph
		}
		// The portrait subquery already checks the exact classification of its small candidate set.
		params.ContentType = ""
	}
	if len(params.SceneIDs) > 0 {
		params = ListScenesPageParams{LibraryID: params.LibraryID, Limit: params.Limit, SceneIDs: params.SceneIDs, PageCountOnly: params.PageCountOnly, AvailableOnly: params.AvailableOnly}
	}
	params.LibraryID = strings.TrimSpace(params.LibraryID)
	params.Query = strings.TrimSpace(params.Query)
	params.Sort = strings.TrimSpace(params.Sort)
	params.Direction = strings.ToLower(strings.TrimSpace(params.Direction))
	params.Video = strings.ToLower(strings.TrimSpace(params.Video))
	if params.Sort == "" || params.Sort == "date" {
		params.Sort = "created_at"
	}
	if params.Direction == "" {
		params.Direction = "desc"
	}
	if (params.Review != "" && params.Review != "unmatched" && params.Review != "ambiguous" && params.Review != "linking" && params.Review != "missing_artwork") || params.LibraryID == "" || params.Limit < 1 || params.Limit > 200 || len(params.Query) > 500 ||
		(params.Sort != "created_at" && params.Sort != "updated_at" && params.Sort != "title" && params.Sort != "duration" &&
			params.Sort != SceneSortReleaseDate) ||
		(params.Direction != "asc" && params.Direction != "desc") ||
		(params.Video != "" && params.Video != "vr" && params.Video != "flat") ||
		(strings.TrimSpace(params.AfterValue) == "") != (strings.TrimSpace(params.AfterID) == "") ||
		(params.Before && params.AfterValue == "") ||
		len(params.PerformerIDs) > 50 || len(params.StudioIDs) > 50 || len(params.TagIDs) > 50 || len(params.AnyTagIDs) > 50 || len(params.AnyStudioIDs) > 50 ||
		len(params.ExcludeSceneIDs) > 200 || len(params.ExcludePerformerIDs) > 50 ||
		len(params.ExcludeStudioIDs) > 50 || len(params.ExcludeTagIDs) > 50 ||
		len(params.SourceIDs) > 50 || len(params.SceneIDs) > 50 {
		return ScenePage{}, fmt.Errorf("%w: scene page parameters are not valid", ErrInvalidCanonicalGraph)
	}
	if err := database.followMerges(ctx, &params.ExcludeSceneIDs, &params.ExcludePerformerIDs, &params.ExcludeStudioIDs, &params.ExcludeTagIDs); err != nil {
		return ScenePage{}, err
	}
	countQuery := `SELECT COUNT(*) FROM scenes scene WHERE scene.library_id=?
		AND NOT EXISTS (SELECT 1 FROM scene_identity_merges m WHERE m.source_scene_id=scene.id)`
	countArguments := []any{params.LibraryID}
	// Every filter is written against base scenes columns, so the same
	// conditions count matches and select a page of scene IDs before the
	// summary aggregate runs.
	var conditions string
	// Browse rows have the ID, library, date and length, but not these columns.
	readsSceneColumns := params.Query != "" || params.Video != "" || sceneContentCategorySQL(params.Category, "scene") != ""
	appendCondition := func(condition string, values ...any) {
		countQuery += condition
		conditions += condition
		countArguments = append(countArguments, values...)
	}
	if len(params.SceneIDs) > 0 {
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(params.SceneIDs)), ",")
		idArguments := make([]any, len(params.SceneIDs))
		for index, id := range params.SceneIDs {
			idArguments[index] = id
		}
		appendCondition(` AND scene.id IN (`+placeholders+`)`, idArguments...)
	}
	if params.Query != "" {
		// Every word of the folded query is in the scene's search document (title, performers and
		// aliases, studio, tags, code and file names), as catalog search matches them; a query that
		// folds to nothing matches the title.
		if err := database.refreshSearchDocumentsForRead(ctx); err != nil {
			return ScenePage{}, err
		}
		if words := foldedWords(searchFold(params.Query)); len(words) > 0 {
			condition, conditionArgs := discoveryMatch{words: words}.wordsSQL("document.document", "")
			appendCondition(` AND scene.id IN (SELECT document.scene_id FROM scene_search_documents document
				WHERE document.library_id=? AND `+condition+`)`, append([]any{params.LibraryID}, conditionArgs...)...)
		} else {
			literalQuery := strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(strings.ToLower(params.Query))
			appendCondition(` AND LOWER(scene.title) LIKE ? ESCAPE '!'`, "%"+literalQuery+"%")
		}
	}
	for _, filter := range []struct {
		kind string
		ids  []string
	}{{string(CatalogEntityPerformer), params.PerformerIDs}, {string(CatalogEntityStudio), params.StudioIDs}, {string(CatalogEntityTag), params.TagIDs}} {
		for _, id := range filter.ids {
			appendCondition(` AND EXISTS (SELECT 1 FROM scene_entity_relationships rel JOIN catalog_entities ent ON ent.id=rel.entity_id
				WHERE rel.scene_id=scene.id AND ent.kind=? AND ent.id=?)`, filter.kind, id)
		}
	}
	if featuredTag := strings.TrimSpace(params.FeaturedCategory); featuredTag != "" {
		if len(featuredTag) > 36 {
			return ScenePage{}, fmt.Errorf("%w: scene page parameters are not valid", ErrInvalidCanonicalGraph)
		}
		members, err := database.FeaturedCategoryTagIDs(ctx, params.LibraryID, featuredTag)
		if err != nil {
			return ScenePage{}, err
		}
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(members)), ",")
		values := []any{params.LibraryID, string(CatalogEntityTag)}
		for _, id := range members {
			values = append(values, id)
		}
		appendCondition(` AND EXISTS (SELECT 1 FROM scene_entity_relationships rel JOIN catalog_entities ent ON ent.id=rel.entity_id
			WHERE rel.scene_id=scene.id AND ent.library_id=? AND ent.kind=? AND ent.id IN (`+placeholders+`))`, values...)
	}
	for _, filter := range []struct {
		kind string
		ids  []string
	}{{string(CatalogEntityTag), params.AnyTagIDs}, {string(CatalogEntityStudio), params.AnyStudioIDs}} {
		if len(filter.ids) == 0 {
			continue
		}
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(filter.ids)), ",")
		values := []any{filter.kind}
		for _, id := range filter.ids {
			values = append(values, id)
		}
		appendCondition(` AND EXISTS (SELECT 1 FROM scene_entity_relationships rel JOIN catalog_entities ent ON ent.id=rel.entity_id
			WHERE rel.scene_id=scene.id AND ent.kind=? AND ent.id IN (`+placeholders+`))`, values...)
	}
	// What the viewer blocked is no condition like the others: when PostgreSQL expects few scenes, it would collect
	// everything blocked again for each. The total joins it once, and the page looks at its next scenes one by one.
	blocks := ContentBlocks{SceneIDs: params.ExcludeSceneIDs,
		EntityIDs: slices.Concat(params.ExcludePerformerIDs, params.ExcludeStudioIDs, params.ExcludeTagIDs)}
	if params.Portrait {
		appendCondition(portraitSceneFilter, params.LibraryID)
	}
	if params.ContentType != "" && !ValidVideoContentType(params.ContentType) {
		return ScenePage{}, fmt.Errorf("%w: invalid content type", ErrInvalidCanonicalGraph)
	}
	if len(params.SourceIDs) > 0 {
		appendCondition(" AND EXISTS (SELECT 1 "+sceneLocationsSQL+" AND loc.source_id = ANY(?::varchar[]))", params.SourceIDs)
	} else if params.AvailableOnly {
		appendCondition(" AND EXISTS (SELECT 1 " + sceneLocationsSQL + ")")
	}
	var yearCondition string
	var yearArgs []any
	if params.ReleaseYear != 0 {
		if params.ReleaseYear < 1000 || params.ReleaseYear > 9999 {
			return ScenePage{}, fmt.Errorf("%w: invalid release year", ErrInvalidCanonicalGraph)
		}
		key, args := sceneReleaseDateKeySQL(database.claimResolutionNow(), "scene")
		yearCondition = key + " LIKE ?"
		yearArgs = append(args, fmt.Sprintf(`"%04d-%%`, params.ReleaseYear))
		if params.ContentType == "" {
			appendCondition(" AND "+yearCondition, yearArgs...)
		}
	}
	if params.CreatedAfter != nil {
		appendCondition(` AND scene.created_at>=?`, formatTime(params.CreatedAfter.UTC()))
	}
	lengthLimits := func(length string) (condition string, values []any) {
		if params.DurationMinMS != nil {
			condition, values = " AND "+length+">?", append(values, *params.DurationMinMS)
		}
		if params.DurationMaxMS != nil {
			condition, values = condition+" AND "+length+"<?", append(values, *params.DurationMaxMS)
		}
		return condition, values
	}
	appendLength := func(length string) {
		condition, values := lengthLimits(length)
		appendCondition(condition, values...)
	}
	const sceneNotMerged = ` AND NOT EXISTS (SELECT 1 FROM scene_identity_merges m WHERE m.source_scene_id=scene.id)`
	const storedLengthSource = `(SELECT s.id,s.library_id,s.title,s.created_at,s.updated_at,s.content_categories,s.video_formats,s.content_type_override,
		bm.duration_ms FROM browse_page_members bm JOIN scenes s ON s.id=bm.id AND s.library_id=bm.library_id WHERE bm.library_id=? AND bm.kind=?) scene WHERE TRUE`
	if params.Interactive {
		condition := ` AND EXISTS (SELECT 1 FROM editions e JOIN presentations p ON p.edition_id=e.id
			JOIN renditions r ON r.presentation_id=p.id JOIN media_timed_action_bindings b ON b.rendition_id=r.id
			WHERE e.scene_id=scene.id AND b.enabled=TRUE)`
		appendCondition(condition)
	}
	// The video and category choices read the scene's stored formats and
	// categories.
	if params.Video != "" && params.Video != "vr" && params.Video != "flat" {
		return ScenePage{}, fmt.Errorf("%w: scene page parameters are not valid", ErrInvalidCanonicalGraph)
	}
	if condition := sceneVideoFormatSQL(params.Video, "scene"); condition != "" {
		appendCondition(condition)
	}
	if _, ok := contentcategory.Parse(string(params.Category)); !ok {
		return ScenePage{}, fmt.Errorf("%w: scene page parameters are not valid", ErrInvalidCanonicalGraph)
	}
	if condition := sceneContentCategorySQL(params.Category, "scene"); condition != "" {
		appendCondition(condition)
	}
	if params.Organized != nil {
		condition := ` AND EXISTS (SELECT 1 FROM scene_provider_metadata_claims provider_claim WHERE provider_claim.scene_id=scene.id)`
		if !*params.Organized {
			condition = ` AND NOT EXISTS (SELECT 1 FROM scene_provider_metadata_claims provider_claim WHERE provider_claim.scene_id=scene.id)`
		}
		appendCondition(condition)
	}
	if params.FingerprintMissing {
		// Any usable pHash can be matched, so a scene still on an older recipe
		// during a backfill is not missing a fingerprint (see
		// usablePHashRowFilter).
		usable, usableArgs := usablePHashRowFilter("fingerprint")
		appendCondition(` AND NOT EXISTS (SELECT 1 FROM editions fingerprint_edition
			JOIN presentations fingerprint_presentation ON fingerprint_presentation.edition_id=fingerprint_edition.id
			JOIN renditions fingerprint_rendition ON fingerprint_rendition.presentation_id=fingerprint_presentation.id
			JOIN media_fingerprints fingerprint ON fingerprint.blob_id=fingerprint_rendition.blob_id
			WHERE fingerprint_edition.scene_id=scene.id AND `+usable+`)`, usableArgs...)
	}
	switch params.Review {
	case "unmatched":
		appendCondition(` AND NOT EXISTS (SELECT 1 FROM scene_provider_metadata_claims c WHERE c.scene_id=scene.id)`)
	case "ambiguous":
		appendCondition(` AND EXISTS (SELECT 1 FROM metadata_provider_match_candidates c WHERE c.library_id=scene.library_id
			AND c.entity_id=scene.id AND c.entity_kind='scene' AND c.review_status='pending' AND c.available=TRUE
			AND c.match_kind='identity' GROUP BY c.provider_id HAVING COUNT(*)>1)`)
	case "linking":
		// A studio conflict or name tie a scene apply held.
		appendCondition(` AND EXISTS (SELECT 1 FROM metadata_provider_match_candidates c WHERE c.entity_id=scene.id
			AND c.match_kind IN ('studio_conflict','studio_tie','performer_tie') AND c.review_status='pending')`)
	case "missing_artwork":
		appendCondition(` AND (NOT EXISTS (SELECT 1 FROM catalog_artwork_bindings b JOIN generated_assets a ON a.id=b.asset_id
			WHERE b.library_id=scene.library_id AND b.target_kind='scene' AND b.target_id=scene.id AND b.role='cover' AND a.status='ready')
			OR EXISTS (SELECT 1 FROM scene_entity_relationships rel JOIN catalog_entities ent ON ent.id=rel.entity_id
			WHERE rel.scene_id=scene.id AND ent.kind IN ('performer','studio') AND NOT EXISTS
			(SELECT 1 FROM catalog_artwork_bindings b JOIN generated_assets a ON a.id=b.asset_id WHERE b.library_id=scene.library_id
			AND b.target_id=ent.id AND b.target_kind=ent.kind AND b.role IN ('portrait','logo') AND a.status='ready')))`)
	}
	planMode := database.sceneFilterPlanMode(params)
	watched, err := database.canonicalWatched(ctx, params.WatchedSceneIDs)
	if err != nil {
		return ScenePage{}, err
	}
	watchedCondition, watchedArguments := watched.condition("scene")
	var total int64
	var browseTx *sql.Tx
	var reader browseReader = database.sql
	simpleScenePage, lengthStored := false, false
	usesLength := params.DurationMinMS != nil || params.DurationMaxMS != nil || params.Sort == "duration"
	kind := params.ContentType
	// Films and scenes are mutually exclusive results of the same copy
	// classification. Both use a single change stream and snapshot.
	if kind == "scene" || kind == "film" {
		var err error
		browseTx, err = database.browseSnapshot(ctx, "scene")
		if err != nil {
			return ScenePage{}, err
		}
		if browseTx != nil {
			defer browseTx.Rollback()
			reader = browseTx
			params.ContentType = ""
			if usesLength {
				if err := browseTx.QueryRowContext(ctx, `SELECT NOT EXISTS(SELECT 1 FROM browse_page_members WHERE `+sceneLengthMissingSQL+`)`).Scan(&lengthStored); err != nil {
					return ScenePage{}, fmt.Errorf("check stored scene lengths: %w", err)
				}
			}
			simpleScenePage = yearCondition == "" && (params.Sort == "created_at" || params.Sort == "duration") && lengthStored == usesLength &&
				(conditions == "" || lengthStored && !readsSceneColumns)
			if simpleScenePage {
				countQuery = `SELECT COUNT(*) FROM browse_page_members scene WHERE scene.library_id=? AND scene.kind=?` + conditions
				countArguments = slices.Insert(countArguments, 1, any(kind))
				appendLength("scene.duration_ms")
			} else if lengthStored && params.Sort != SceneSortReleaseDate {
				// Join each browse row once, for its kind and its length.
				countQuery = `SELECT COUNT(*) FROM ` + storedLengthSource + sceneNotMerged + conditions
				countArguments = slices.Insert(countArguments, 1, any(kind))
				appendLength("scene.duration_ms")
			} else {
				member := " AND EXISTS (SELECT 1 FROM browse_page_members bm WHERE bm.kind=? AND bm.id=scene.id AND bm.library_id=scene.library_id"
				if lengthStored {
					limits, values := lengthLimits("bm.duration_ms")
					appendCondition(member+limits+")", append([]any{kind}, values...)...)
				} else {
					appendCondition(member+")", kind)
				}
			}
			if yearCondition != "" {
				appendCondition(" AND "+yearCondition, yearArgs...)
			}
		}
	}
	if !lengthStored {
		appendLength(sceneLengthSQL("scene.id"))
	}
	if params.ContentType != "" && !blocks.Empty() {
		// Without the stored types, one statement finds the scenes of a type, their total and the page.
		hidden, hiddenArgs := blocks.hiddenRowSQL(blockedScenes, "scene.id")
		appendCondition(" AND NOT "+hidden, hiddenArgs...)
		blocks = ContentBlocks{}
	}
	pageTx := browseTx
	// Live classification already reads serially in readScenePageKeys.
	// Keep the stronger filter setting for searches narrowed by an entity.
	if params.ContentType == "" && (params.Query != "" || len(planMode) > 0) {
		if len(planMode) > 0 && !serial {
			pageTx, err = database.sceneFilterTx(ctx, browseTx)
		} else {
			pageTx, err = database.searchPageTx(ctx, browseTx, serial)
		}
		if err != nil {
			return ScenePage{}, err
		}
		defer pageTx.Rollback()
		reader = pageTx
	}
	if len(watched) > 0 && params.ContentType == "" {
		if pageTx == nil {
			if pageTx, err = database.sql.BeginTx(ctx, &sql.TxOptions{ReadOnly: true}); err != nil {
				return ScenePage{}, fmt.Errorf("begin scene page: %w", err)
			}
			defer pageTx.Rollback()
			reader = pageTx
		}
		if err := watched.settings(ctx, pageTx); err != nil {
			return ScenePage{}, err
		}
	}
	// Kept apart from the conditions until here: it does not take a page off the browse rows.
	countQuery += watchedCondition
	countArguments = append(countArguments, watchedArguments...)
	if params.ContentType == "" && !params.PageCountOnly {
		values := countArguments
		if !blocks.Empty() {
			countQuery, values = blocks.allowedCountSQL(blockedScenes, strings.Replace(countQuery, `SELECT COUNT(*)`, `SELECT scene.id`, 1), values)
		}
		if err := reader.QueryRowContext(ctx, database.bind(countQuery), slices.Concat(planMode, values)...).Scan(&total); err != nil {
			return ScenePage{}, fmt.Errorf("count scene page: %w", err)
		}
	}
	sortExpression := map[string]string{
		"created_at": "scene.created_at", "updated_at": "scene.updated_at", "title": "LOWER(scene.title)",
		"duration": "scene.duration_ms", SceneSortReleaseDate: "scene.release_date",
	}[params.Sort]
	// A backward read walks the keyset the other way from the cursor and is reversed below.
	readDirection := params.Direction
	if params.Before {
		readDirection = map[string]string{"asc": "desc", "desc": "asc"}[params.Direction]
	}
	cursorCondition := ""
	var cursorArguments []any
	if params.AfterValue != "" {
		operator := ">"
		if readDirection == "desc" {
			operator = "<"
		}
		var cursorValue any = params.AfterValue
		if params.Sort == "duration" {
			var parsed int64
			if _, err := fmt.Sscan(params.AfterValue, &parsed); err != nil {
				return ScenePage{}, fmt.Errorf("%w: scene cursor is not valid", ErrInvalidCanonicalGraph)
			}
			cursorValue = parsed
		}
		cursorCondition = ` AND (` + sortExpression + ` ` + operator + ` ? OR (` + sortExpression + ` = ? AND scene.id ` + operator + ` ?))`
		cursorArguments = []any{cursorValue, cursorValue, params.AfterID}
		// Use a single index range for deep headset catalog walks and stored lengths.
		if params.AvailableOnly && params.Sort == "created_at" || lengthStored && params.Sort == "duration" {
			cursorCondition = " AND (" + sortExpression + ",scene.id) " + operator + " (?,?)"
			cursorArguments = []any{cursorValue, params.AfterID}
		}
	}
	direction := strings.ToUpper(readDirection)
	orderBy := ` ORDER BY ` + sortExpression + ` ` + direction + `, scene.id ` + direction
	// Choose the page keys first, then build summaries only for those scenes;
	// the selected rows and their order are those of the full summary
	// ordering. Created, updated and title keys come from base scenes in index
	// order. Duration keys need only the per-scene MAX(duration_ms) aggregate,
	// not the description, interactive and organized summary columns. Its GROUP
	// BY lists the scenes_library_created_idx columns first, the index order
	// the library is read in.
	keySource := `scenes scene WHERE scene.library_id=?`
	var keyArguments []any
	if lengthStored {
		keySource = storedLengthSource
	} else if params.Sort == "duration" {
		keySource = `(SELECT s.id,s.library_id,s.title,s.created_at,s.updated_at,s.content_categories,s.video_formats,s.content_type_override,
			COALESCE(MAX(r.duration_ms),0) duration_ms
			FROM scenes s LEFT JOIN editions e ON e.scene_id=s.id LEFT JOIN presentations p ON p.edition_id=e.id
			LEFT JOIN renditions r ON r.presentation_id=p.id WHERE s.library_id=?
			GROUP BY s.library_id,s.created_at,s.id,s.title,s.updated_at) scene WHERE 1=1`
	}
	if params.Sort == SceneSortReleaseDate {
		var releaseKey string
		releaseKey, keyArguments = sceneReleaseDateKeySQL(database.claimResolutionNow(), "s")
		keySource = `(SELECT s.id,s.library_id,s.title,s.created_at,s.updated_at,s.content_categories,s.video_formats,s.content_type_override,` +
			releaseKey + ` release_date
			FROM scenes s WHERE s.library_id=?) scene WHERE 1=1`
	}
	filtered := keySource + sceneNotMerged + conditions
	if simpleScenePage {
		filtered = `browse_page_members scene WHERE scene.library_id=? AND scene.kind=?` + conditions
	}
	// Before the blocks: they look at the next few scenes one by one, and those must not all be watched ones.
	filtered += watchedCondition
	pageSource, pageKey, pageOrderBy := filtered+cursorCondition, sortExpression, orderBy
	var query string
	arguments := make([]any, 0, len(planMode)+len(keyArguments)+len(countArguments)+len(cursorArguments)+3)
	arguments = append(arguments, planMode...)
	arguments = append(arguments, keyArguments...)
	arguments = append(arguments, countArguments...)
	if params.ContentType != "" {
		arguments = append(arguments, params.LibraryID, params.ContentType)
		arguments = append(arguments, yearArgs...)
	}
	arguments = append(arguments, cursorArguments...)
	if !blocks.Empty() {
		keyOrder := `sort_value ` + direction + `,id ` + direction
		allowed, values := blocks.allowedPageSQL(blockedScenes, `SELECT scene.id,`+sortExpression+` AS sort_value FROM `+pageSource,
			arguments[len(planMode):], keyOrder, params.Limit+1)
		pageSource, pageKey = `(`+allowed+`) scene`, `scene.sort_value`
		// Named with its table: the page selects the key as text too, and by that 10 comes before 9.
		pageOrderBy = ` ORDER BY scene.sort_value ` + direction + `,scene.id ` + direction
		arguments = slices.Concat(planMode, values)
	}
	arguments = append(arguments, params.Limit+1)
	if params.LinksOnly {
		if !params.AvailableOnly || !params.PageCountOnly || params.Sort != "created_at" || kind != "" || params.Before {
			return ScenePage{}, ErrInvalidCanonicalGraph
		}
		// The initial index has a shorter deadline than the metadata scan.
		// Use the same filtered keys, without hydrating summaries for every title.
		links := "SELECT scene.id," + pageKey + " FROM " + pageSource + pageOrderBy + " LIMIT ?"
		rows, err := reader.QueryContext(ctx, database.bind(links), arguments...)
		if err != nil {
			return ScenePage{}, fmt.Errorf("list available scene links: %w", err)
		}
		defer rows.Close()
		items := make([]Scene, 0, params.Limit)
		for rows.Next() {
			if len(items) == params.Limit {
				return ScenePage{Items: items, Total: int64(len(items)), HasMore: true}, nil
			}
			var item Scene
			var created string
			if err := rows.Scan(&item.ID, &created); err != nil {
				return ScenePage{}, err
			}
			if item.CreatedAt, err = parseTime(created); err != nil {
				return ScenePage{}, err
			}
			items = append(items, item)
		}
		return ScenePage{Items: items, Total: int64(len(items))}, rows.Err()
	}
	var pageOrder []string
	var pageSortKeys map[string]string
	var summaries queryer = database.sql
	if params.Sort == SceneSortReleaseDate || params.ContentType != "" || browseTx != nil {
		// Read the ordered IDs with their database sort keys first. Release dates
		// resolve from claims, and a type filter computes the total in this read.
		var keyQuery string
		var sparse *filmPagePlan
		if params.ContentType != "" {
			keyQuery = classifiedScenePageSQL(filtered, sortExpression, cursorCondition, direction, yearCondition, params.PageCountOnly)
			if params.ContentType == "film" {
				sparse = &filmPagePlan{libraryID: params.LibraryID, argument: len(planMode) + len(keyArguments) + len(countArguments), query: sceneMatchPageSQL(
					`SELECT scene.id,scene.sort_value FROM (SELECT scene.id,scene.library_id,scene.content_type_override,`+sortExpression+` AS sort_value FROM `+filtered+`
 AND (scene.content_type_override='film' OR scene.id=ANY(?::varchar[])) OFFSET 0) scene WHERE `+sceneContentTypeSQL+`=?`, sortExpression, cursorCondition, direction, yearCondition, params.PageCountOnly)}
			}
		} else {
			keyQuery = `SELECT scene.id,` + pageKey + `::text FROM ` + pageSource + pageOrderBy + ` LIMIT ?`
		}
		var keyErr error
		pageOrder, pageSortKeys, keyErr = database.readScenePageKeys(ctx, keyQuery, arguments, params.ContentType != "", &total, sparse, reader, watched)
		if keyErr == nil && pageTx != nil {
			keyErr = pageTx.Commit()
		}
		if keyErr != nil {
			return ScenePage{}, keyErr
		}
		if len(pageOrder) == 0 {
			return ScenePage{Items: []Scene{}, Total: total}, nil
		}
		query = sceneSummaryPageSQL(strings.TrimSuffix(strings.Repeat("?,", len(pageOrder)), ","), "")
		arguments = make([]any, len(pageOrder))
		for index, id := range pageOrder {
			arguments[index] = id
		}
	} else {
		pageKeys := `SELECT scene.id FROM ` + pageSource + pageOrderBy + ` LIMIT ?`
		query = sceneSummaryPageSQL(pageKeys, orderBy)
		summaries = reader
	}
	rows, err := summaries.QueryContext(ctx, database.bind(query), arguments...)
	if err != nil {
		return ScenePage{}, fmt.Errorf("list scene page: %w", err)
	}
	defer rows.Close()
	items, err := readSceneSummaries(rows, params.Limit+1)
	if err != nil {
		return ScenePage{}, err
	}
	if len(pageOrder) == 0 && pageTx != nil {
		// The reads below take their own connection, so give this one back first.
		if err := pageTx.Commit(); err != nil {
			return ScenePage{}, fmt.Errorf("finish scene page: %w", err)
		}
	}
	if len(pageOrder) > 0 {
		position := make(map[string]int, len(pageOrder))
		for index, id := range pageOrder {
			position[id] = index
		}
		sort.SliceStable(items, func(left, right int) bool { return position[items[left].ID] < position[items[right].ID] })
	}
	hasMore := len(items) > params.Limit
	if hasMore {
		items = items[:params.Limit]
	}
	if params.Before {
		slices.Reverse(items)
	}
	lastSortValue, firstSortValue := "", ""
	if len(pageOrder) > 0 && len(items) > 0 && (params.Sort == SceneSortReleaseDate || params.Sort == "title") {
		lastSortValue = pageSortKeys[items[len(items)-1].ID]
		firstSortValue = pageSortKeys[items[0].ID]
	}
	if params.Sort == "title" && len(pageOrder) == 0 && len(items) > 0 {
		// The keyset compares LOWER(title) in the database, whose case folding can differ from Go's
		// outside ASCII; the edge keys are the database's own.
		first, last := items[0].ID, items[len(items)-1].ID
		keys, err := database.sql.QueryContext(ctx, database.bind(`SELECT id, LOWER(title) FROM scenes WHERE id IN (?, ?)`),
			first, last)
		if err != nil {
			return ScenePage{}, fmt.Errorf("read scene title keys: %w", err)
		}
		for keys.Next() {
			var id, key string
			if err := keys.Scan(&id, &key); err != nil {
				_ = keys.Close()
				return ScenePage{}, fmt.Errorf("scan scene title key: %w", err)
			}
			if id == first {
				firstSortValue = key
			}
			if id == last {
				lastSortValue = key
			}
		}
		if err := keys.Close(); err != nil {
			return ScenePage{}, fmt.Errorf("close scene title keys: %w", err)
		}
	}
	if err := database.hydrateSceneSummaries(ctx, items); err != nil {
		return ScenePage{}, err
	}
	if params.PageCountOnly {
		total = int64(len(items))
	}
	return ScenePage{Items: items, HasMore: hasMore, Total: total, LastSortValue: lastSortValue,
		FirstSortValue: firstSortValue}, nil
}

// readScenePageKeys returns database-folded keys in page order before the
// bounded summary read. Only classified pages carry their own total.
func (database *Database) readScenePageKeys(ctx context.Context, query string, args []any, classified bool, total *int64, sparse *filmPagePlan, reader queryer, watched watchedScenes) ([]string, map[string]string, error) {
	if classified {
		// A parallel hash of all renditions can exhaust the 64 MiB shared
		// memory available in a default container. Keep this one reduction
		// local to a single backend, never changing the pooled connection.
		tx, err := database.sql.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
		if err != nil {
			return nil, nil, fmt.Errorf("begin classified page keys: %w", err)
		}
		defer tx.Rollback()
		if _, err := tx.ExecContext(ctx, serialClassificationSQL); err != nil {
			return nil, nil, fmt.Errorf("configure classified page keys: %w", err)
		}
		if err := watched.settings(ctx, tx); err != nil {
			return nil, nil, err
		}
		if sparse != nil {
			ids, err := database.filmCandidates(ctx, tx, sparse.libraryID)
			if err != nil {
				return nil, nil, err
			}
			if ids != nil {
				query = sparse.query
				args[sparse.argument] = ids
			}
		}
		reader = tx
	}
	rows, err := reader.QueryContext(ctx, database.bind(query), args...)
	if err != nil {
		return nil, nil, fmt.Errorf("list scene page keys: %w", err)
	}
	defer rows.Close()
	var order []string
	keys := make(map[string]string)
	var id, key string
	targets := []any{&id, &key}
	if classified {
		targets = append(targets, total)
	}
	for rows.Next() {
		if err := rows.Scan(targets...); err != nil {
			return nil, nil, fmt.Errorf("scan scene page keys: %w", err)
		}
		// A classified read returns its count even past the last cursor.
		if id != "" {
			order = append(order, id)
			keys[id] = key
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("iterate scene page keys: %w", err)
	}
	return order, keys, nil
}

type filmPagePlan struct {
	libraryID, query string
	argument         int
}

// Read the seed and final classification under one snapshot. Include every
// source with folder rules and resolve all copies of each candidate later.
// Path hash ordering bounds the source index walk. Keep unlinked files in
// the limit so a large unscanned source cannot silently truncate the result.
// nil selects the grouped plan. An empty slice still allows manual overrides.
func (database *Database) filmCandidates(ctx context.Context, tx *sql.Tx, libraryID string) ([]string, error) {
	const limit = 4096
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT e.scene_id FROM library_sources fs
 CROSS JOIN LATERAL (SELECT blob_id FROM file_locations WHERE source_id=fs.id AND library_id=? AND available ORDER BY path_hash LIMIT ?) fl
 LEFT JOIN LATERAL (SELECT presentation_id FROM renditions WHERE blob_id=fl.blob_id OFFSET 0) r ON TRUE
 LEFT JOIN LATERAL (SELECT edition_id FROM presentations WHERE id=r.presentation_id OFFSET 0) p ON TRUE
 LEFT JOIN LATERAL (SELECT scene_id FROM editions WHERE id=p.edition_id OFFSET 0) e ON TRUE
 WHERE fs.enabled AND NOT fs.system_managed AND (fs.content_type='film' OR fs.organization_json<>'{}') LIMIT ?`), libraryID, limit+1, limit+1)
	if err != nil {
		return nil, fmt.Errorf("find film candidates: %w", err)
	}
	defer rows.Close()
	ids := make([]string, 0)
	for n := 0; rows.Next(); n++ {
		if n == limit {
			return nil, nil
		}
		var id sql.NullString
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		if id.Valid {
			ids = append(ids, id.String)
		}
	}
	return ids, rows.Err()
}

const serialClassificationSQL = "SET LOCAL max_parallel_workers_per_gather = 0"

// classifiedScenePageSQL reduces the available copies once per library, rather
// than probing the whole rendition graph for every scene in both count and
// keyset queries. Each kind contributes one bit, so duplicates do not matter
// and the longest matching folder rule is resolved once per copy. Location
// filters restrict eligible titles, never the copies used to classify them.
func classifiedScenePageSQL(filtered, sortExpression, cursorCondition, direction, yearCondition string, pageOnly bool) string {
	return sceneMatchPageSQL(`
		SELECT candidate.id, candidate.sort_value
		FROM (SELECT scene.id,scene.content_type_override,`+sortExpression+` AS sort_value FROM `+filtered+`) candidate
		`+sceneCopyTypesJoin+`WHERE COALESCE(candidate.content_type_override,copies.kind,'unclassified')=?`, sortExpression, cursorCondition, direction, yearCondition, pageOnly)
}

func sceneMatchPageSQL(matches, sortExpression, cursorCondition, direction, yearCondition string, pageOnly bool) string {
	cursor := strings.ReplaceAll(cursorCondition, sortExpression, "scene.sort_value")
	if pageOnly {
		if yearCondition != "" {
			yearCondition = " AND " + yearCondition
		}
		return "SELECT scene.id,scene.sort_value::text,0 FROM (" + matches + ") scene WHERE TRUE " + yearCondition + cursor +
			" ORDER BY scene.sort_value " + direction + ",scene.id " + direction + " LIMIT ?"
	}
	// Materialize the requested content type before resolving release dates. A
	// film year should only inspect film claims, even in a large mixed library.
	prefix := "WITH matches AS MATERIALIZED ("
	extra := ""
	if yearCondition != "" {
		prefix = "WITH typed AS MATERIALIZED ("
		extra = ", matches AS MATERIALIZED (SELECT scene.id,scene.sort_value FROM typed scene WHERE " + yearCondition + ")"
	}
	return prefix + matches + `)` + extra + `
	SELECT COALESCE(page.id,''), COALESCE(page.sort_value::text,''), tally.total
	FROM (SELECT COUNT(*) AS total FROM matches) tally
	LEFT JOIN (SELECT id,sort_value FROM matches scene WHERE TRUE ` + cursor + `
		ORDER BY sort_value ` + direction + `,id ` + direction + ` LIMIT ?) page ON TRUE
	ORDER BY page.sort_value ` + direction + `,page.id ` + direction
}

var sceneCopyTypesJoin = copyClassificationSQL("candidate", "", "?")

// A library page supplies its library as a parameter. An index rebuild
// resolves each edition against the library of the owning scene.
func copyClassificationSQL(alias, scope, library string) string {
	return `LEFT JOIN (
			SELECT ce.scene_id, CASE bit_or(CASE COALESCE(` + folderTypeSQL("src", "loc") + `,src.content_type)
				WHEN 'scene' THEN 1 WHEN 'film' THEN 2 ELSE 0 END)
				WHEN 1 THEN 'scene' WHEN 2 THEN 'film' WHEN 3 THEN 'conflict' END AS kind
			FROM editions ce ` + scope + ` JOIN presentations cp ON cp.edition_id=ce.id
			JOIN renditions cr ON cr.presentation_id=cp.id
			JOIN file_locations loc ON loc.blob_id=cr.blob_id
			JOIN library_sources src ON src.id=loc.source_id
			WHERE loc.library_id=` + library + ` AND loc.available AND src.enabled AND NOT src.system_managed
				AND (src.content_type IN ('scene','film') OR src.organization_json <> '{}')
			GROUP BY ce.scene_id
		) copies ON copies.scene_id=` + alias + `.id
		`
}

// SceneSortReleaseDate sorts a scene page by resolved release date: the
// scene's release date override, else its best-ranked usable provider
// claim, as scene reads resolve it. Scenes without one sort as the oldest.
const SceneSortReleaseDate = "release_date"

// unknownReleaseDateKey is the release sort key of a scene with no date.
const unknownReleaseDateKey = `"0000-00-00"`

// sceneReleaseDateKeySQL is the release sort key of scene s: the JSON text of
// its resolved YYYY-MM-DD release date, or unknownReleaseDateKey. JSON
// strings of one date shape sort in date order. It returns the claim expiry
// arguments its placeholders take, in order.
func sceneReleaseDateKeySQL(now time.Time, sceneAlias string) (string, []any) {
	unexpired, expiryArguments := unexpiredClaimSQL(sceneProviderClaimExpiry, "p", "c", now)
	const dateShape = `'"____-__-__"'`
	return `COALESCE((SELECT CASE WHEN o.value_json LIKE ` + dateShape + ` THEN o.value_json ELSE '` +
		unknownReleaseDateKey + `' END FROM scene_metadata_overrides o WHERE o.scene_id=` + sceneAlias + `.id AND o.field_name='releaseDate'),
		(SELECT c.value_json FROM scene_provider_metadata_claims c JOIN metadata_providers p ON p.id=c.provider_id
			WHERE c.scene_id=` + sceneAlias + `.id AND c.field_name='release_date' AND c.value_json LIKE ` + dateShape + `
			AND ` + latestSceneProviderObservationSQL + ` AND ` + unexpired + `
			ORDER BY ` + sceneProviderClaimRankOrder + ` LIMIT 1),'` + unknownReleaseDateKey + `')`, expiryArguments
}

// Browse reads current generated previews, stereo previews and seek manifests
// in one bounded query, with the layout of each preview's presentation.
// Keep a ready hover preview visible while its replacement is queued,
// running or failed. Scrubber manifests retain their newest-per-rendition rule.
func (database *Database) hydrateScenePreviewAssets(ctx context.Context, scenes []Scene) error {
	return database.hydrateSceneAssets(ctx, scenes, "preview", "vtt", string(SeekAssetStereoPreview))
}

// hydrateSceneAssets fills only the named types of hydrateScenePreviewAssets. Each version of an asset is read once: a
// file can have dozens, each on a page of its own.
//
// The page's assets and their links are each looked up as one set, so that PostgreSQL can fetch their pages side by
// side (see resolveSceneProviderClaims for the empty ID) instead of waiting for one after the other. Previews are found
// by their file and type, so the file's other assets are not read. A seek manifest also counts when it is of an earlier
// file, which hides it, so with manifests the links of the page's renditions lead to the assets.
func (database *Database) hydrateSceneAssets(ctx context.Context, scenes []Scene, types ...string) error {
	if len(scenes) == 0 {
		return nil
	}
	sampling, err := database.previewSampling(ctx)
	if err != nil {
		return err
	}
	ids, libraries := make([]string, len(scenes)), make([]string, len(scenes))
	type wanted struct{ sceneID, assetType string }
	indexes := make(map[wanted]int, len(scenes)*len(types))
	for index := range scenes {
		scenes[index].PreviewState = "missing"
		scenes[index].ScrubberState = "missing"
		for _, assetType := range types {
			indexes[wanted{scenes[index].ID, assetType}] = index
		}
		ids[index], libraries[index] = scenes[index].ID, scenes[index].LibraryID
	}
	const assets = `assets AS MATERIALIZED (SELECT asset.id,asset.library_id,asset.blob_id,asset.status,asset.asset_type,
		asset.generator_version,asset.parameters_json,asset.created_at FROM generated_assets asset WHERE asset.asset_type=ANY(?::varchar[])`
	const links = `links AS MATERIALIZED (SELECT link.asset_id,link.rendition_id FROM generated_asset_renditions link WHERE `
	found := assets + ` AND (asset.blob_id=ANY(ARRAY(SELECT blob_id FROM files)) OR asset.blob_id='')),
		` + links + `(link.asset_id=ANY(ARRAY(SELECT id FROM assets)) OR link.asset_id=''))`
	if slices.Contains(types, "vtt") {
		found = links + `(link.rendition_id=ANY(ARRAY(SELECT rendition_id FROM files)) OR link.rendition_id='')),
		` + assets + ` AND (asset.id=ANY(ARRAY(SELECT asset_id FROM links)) OR asset.id=''))`
	}
	rows, err := database.sql.QueryContext(ctx, database.bind(`WITH files AS MATERIALIZED (
			SELECT edition.scene_id,requested.library_id,rendition.id rendition_id,rendition.blob_id,
				presentation.projection,presentation.stereo_layout,presentation.eye_order
			FROM unnest(?::varchar[],?::varchar[]) AS requested(scene_id,library_id)
			JOIN editions edition ON edition.scene_id=requested.scene_id
			JOIN presentations presentation ON presentation.edition_id=edition.id
			JOIN renditions rendition ON rendition.presentation_id=presentation.id),
		`+found+`
		SELECT scene_id,id,status,asset_type,projection,stereo_layout,eye_order,
			CASE WHEN asset_type='preview_stereo' THEN parameters_json ELSE '' END
		FROM (SELECT file.scene_id,asset.id,asset.status,asset.asset_type,asset.parameters_json,asset.created_at,
			file.projection,file.stereo_layout,file.eye_order,`+previewReadPreferenceSQL("asset")+` preference,
			asset.blob_id=file.blob_id current_file,
			ROW_NUMBER() OVER (PARTITION BY file.rendition_id,asset.asset_type,
				CASE WHEN asset.asset_type IN ('preview','preview_stereo') THEN asset.blob_id END
				ORDER BY `+previewReadPreferenceSQL("asset")+` DESC,asset.created_at DESC,asset.id DESC) version
			FROM files file JOIN links link ON link.rendition_id=file.rendition_id
			JOIN assets asset ON asset.id=link.asset_id AND asset.library_id=file.library_id
			CROSS JOIN (SELECT CAST(? AS text) AS current_window) recipe) versions
		WHERE version=1 AND current_file
		ORDER BY preference DESC,CASE WHEN status='ready' THEN 0 ELSE 1 END,created_at DESC,id DESC`),
		ids, libraries, types, sampling.parameterPattern())
	if err != nil {
		return fmt.Errorf("list browse assets: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var sceneID, assetID, status, assetType, parameters string
		var source PreviewSourceLayout
		if err := rows.Scan(&sceneID, &assetID, &status, &assetType, &source.Projection, &source.StereoLayout,
			&source.EyeOrder, &parameters); err != nil {
			return fmt.Errorf("scan browse asset: %w", err)
		}
		key := wanted{sceneID, assetType}
		if index, exists := indexes[key]; exists {
			switch assetType {
			case "vtt":
				scenes[index].ScrubberState = status
				scenes[index].ScrubberAssetID = assetID
				scenes[index].ScrubberSource = &source
			case string(SeekAssetStereoPreview):
				var identity seekAssetIdentityParameters
				if json.Unmarshal([]byte(parameters), &identity) != nil || identity.Stereo == nil {
					// Not a layout this build can describe; the scene keeps
					// its ordinary preview.
					continue
				}
				scenes[index].StereoPreviewState = status
				scenes[index].StereoPreviewAssetID = assetID
				scenes[index].StereoPreview = identity.Stereo
			default:
				scenes[index].PreviewState = status
				scenes[index].PreviewAssetID = assetID
				scenes[index].PreviewSource = &source
			}
			delete(indexes, key)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate browse assets: %w", err)
	}
	return nil
}

func (database *Database) hydrateSceneEntitySummaries(ctx context.Context, scenes []Scene) error {
	if len(scenes) == 0 {
		return nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(scenes)), ",")
	arguments := make([]any, len(scenes))
	byID := make(map[string]*Scene, len(scenes))
	for index := range scenes {
		arguments[index] = scenes[index].ID
		byID[scenes[index].ID] = &scenes[index]
		scenes[index].Performers = []SceneEntitySummary{}
		scenes[index].Studios = []SceneEntitySummary{}
		scenes[index].Tags = []SceneEntitySummary{}
	}
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT relationship.scene_id,entity.kind,entity.id,entity.name
		FROM scene_entity_relationships relationship JOIN catalog_entities entity ON entity.id=relationship.entity_id
		WHERE relationship.scene_id IN (`+placeholders+`) AND entity.kind IN ('performer','studio','tag')
		ORDER BY relationship.scene_id,entity.kind,relationship.position,entity.id`), arguments...)
	if err != nil {
		return fmt.Errorf("list scene relationship summaries: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var sceneID, kind string
		var entity SceneEntitySummary
		if err := rows.Scan(&sceneID, &kind, &entity.ID, &entity.Name); err != nil {
			return fmt.Errorf("scan scene relationship summary: %w", err)
		}
		scene := byID[sceneID]
		if scene == nil {
			continue
		}
		switch CatalogEntityKind(kind) {
		case CatalogEntityPerformer:
			scene.Performers = append(scene.Performers, entity)
		case CatalogEntityStudio:
			scene.Studios = append(scene.Studios, entity)
		case CatalogEntityTag:
			scene.Tags = append(scene.Tags, entity)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate scene relationship summaries: %w", err)
	}
	return nil
}

func validateCanonicalSceneGraph(params CreateCanonicalSceneGraphParams) error {
	if params.LibraryID == "" || params.Title == "" || len(params.Title) > 500 || len(params.Editions) == 0 {
		return fmt.Errorf("%w: library, title, and at least one edition are required", ErrInvalidCanonicalGraph)
	}
	for _, edition := range params.Editions {
		if strings.TrimSpace(edition.Name) == "" || len(edition.Name) > 240 || len(edition.Presentations) == 0 {
			return fmt.Errorf("%w: every edition needs a name and presentation", ErrInvalidCanonicalGraph)
		}
		for _, presentation := range edition.Presentations {
			if strings.TrimSpace(presentation.Kind) == "" || len(presentation.Kind) > 64 ||
				strings.TrimSpace(presentation.Projection) == "" || len(presentation.Projection) > 80 ||
				strings.TrimSpace(presentation.StereoLayout) == "" || len(presentation.StereoLayout) > 64 ||
				strings.TrimSpace(presentation.EyeOrder) == "" || len(presentation.EyeOrder) > 64 ||
				len(presentation.LensProfile) > 191 || strings.TrimSpace(presentation.FlatViewMode) == "" ||
				len(presentation.FlatViewMode) > 64 || presentation.HorizontalFOV < 0 || presentation.VerticalFOV < 0 ||
				math.IsNaN(presentation.HorizontalFOV) || math.IsNaN(presentation.VerticalFOV) ||
				math.IsInf(presentation.HorizontalFOV, 0) || math.IsInf(presentation.VerticalFOV, 0) ||
				len(presentation.Renditions) == 0 {
				return fmt.Errorf("%w: every presentation needs geometry, flat view, and rendition", ErrInvalidCanonicalGraph)
			}
			if _, err := encodePresentationRendering(presentation); err != nil {
				return err
			}
			for _, rendition := range presentation.Renditions {
				if strings.TrimSpace(rendition.BlobID) == "" || strings.TrimSpace(rendition.Label) == "" || len(rendition.Label) > 240 ||
					len(rendition.Container) > 160 || len(rendition.VideoCodec) > 80 || len(rendition.AudioCodec) > 80 ||
					len(rendition.SubtitleCodec) > 80 || len(rendition.HDRFormat) > 80 || rendition.BitDepth < 0 || rendition.BitDepth > 64 ||
					rendition.Width < 0 || rendition.Height < 0 || rendition.Bitrate < 0 || rendition.DurationMS < 0 {
					return fmt.Errorf("%w: invalid rendition", ErrInvalidCanonicalGraph)
				}
			}
		}
	}
	for _, alias := range params.Aliases {
		if strings.TrimSpace(alias.Namespace) == "" || len(alias.Namespace) > 120 ||
			strings.TrimSpace(alias.ExternalID) == "" || len(alias.ExternalID) > 191 {
			return fmt.Errorf("%w: invalid external alias", ErrInvalidCanonicalGraph)
		}
	}
	return nil
}

func requireBlobInLibrary(ctx context.Context, database *Database, transaction *sql.Tx, libraryID, blobID string) error {
	var count int
	if err := transaction.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM file_locations
		WHERE library_id = ? AND blob_id = ?`), libraryID, strings.TrimSpace(blobID)).Scan(&count); err != nil {
		return fmt.Errorf("verify rendition blob ownership: %w", err)
	}
	if count == 0 {
		return fmt.Errorf("%w: rendition blob is not in the library", ErrInvalidCanonicalGraph)
	}
	return nil
}

func (database *Database) listSceneHierarchy(ctx context.Context, sceneID, libraryID string) ([]EditionGraph, error) {
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT
		editions.id, editions.scene_id, editions.position, editions.name, editions.created_at,
		presentations.id, presentations.edition_id, presentations.position, presentations.kind,
		presentations.projection, presentations.horizontal_fov, presentations.vertical_fov,
		presentations.stereo_layout, presentations.eye_order, presentations.lens_profile,
		presentations.rendering_metadata_json, presentations.flat_view_mode, presentations.created_at,
		renditions.id, renditions.presentation_id, renditions.blob_id, renditions.position,
		renditions.label, renditions.container, renditions.video_codec, renditions.audio_codec,
		renditions.subtitle_codec, renditions.hdr_format, renditions.bit_depth,
		renditions.width, renditions.height, renditions.bitrate, renditions.duration_ms,
		COALESCE(inspection.frame_rate,''), COALESCE(inspection.nominal_frame_rate,''), COALESCE(inspection.video_profile,''), COALESCE(inspection.video_level,''),
		COALESCE(inspection.dv_profile,-1), COALESCE(inspection.dv_level,-1), COALESCE(inspection.dv_compatibility,-1),
		COALESCE(inspection.chroma_subsampling,''), COALESCE(inspection.audio_streams_json,''),
		COALESCE(inspection.color_primaries,''), COALESCE(inspection.color_transfer,''),
		COALESCE(inspection.color_matrix,''), COALESCE(inspection.color_range,''),
		renditions.created_at,
		media_blobs.sha256, media_blobs.size_bytes,
		COALESCE(evidence.value,''), COALESCE(evidence.origin,''), COALESCE(evidence.confidence,0),
		COALESCE(evidence.review_status,''), evidence.observed_at, evidence.updated_at
		FROM editions
		JOIN presentations ON presentations.edition_id = editions.id
		JOIN renditions ON renditions.presentation_id = presentations.id
		JOIN media_blobs ON media_blobs.id = renditions.blob_id
		LEFT JOIN projection_evidence evidence ON evidence.presentation_id = presentations.id
		LEFT JOIN media_inspections inspection ON inspection.blob_id = renditions.blob_id
			AND inspection.status = 'completed'
		WHERE editions.scene_id = ?
		ORDER BY editions.position, editions.id, presentations.position, presentations.id,
			renditions.position, renditions.id`), sceneID)
	if err != nil {
		return nil, fmt.Errorf("list scene hierarchy: %w", err)
	}
	editions := make([]EditionGraph, 0)
	defer rows.Close()
	blobIDs := make([]string, 0)
	seenBlobs := make(map[string]struct{})
	for rows.Next() {
		var edition Edition
		var presentation Presentation
		var rendition Rendition
		var editionCreatedAt, presentationCreatedAt, renditionCreatedAt string
		var renderingJSON string
		var audioStreamsJSON string
		var sha256 string
		var sizeBytes int64
		var evidence ProjectionEvidence
		var observed, updated sql.NullString
		if err := rows.Scan(&edition.ID, &edition.SceneID, &edition.Position, &edition.Name, &editionCreatedAt,
			&presentation.ID, &presentation.EditionID, &presentation.Position, &presentation.Kind,
			&presentation.Projection, &presentation.HorizontalFOV, &presentation.VerticalFOV,
			&presentation.StereoLayout, &presentation.EyeOrder, &presentation.LensProfile,
			&renderingJSON, &presentation.FlatViewMode, &presentationCreatedAt,
			&rendition.ID, &rendition.PresentationID, &rendition.BlobID, &rendition.Position,
			&rendition.Label, &rendition.Container, &rendition.VideoCodec, &rendition.AudioCodec,
			&rendition.SubtitleCodec, &rendition.HDRFormat, &rendition.BitDepth,
			&rendition.Width, &rendition.Height, &rendition.Bitrate, &rendition.DurationMS, &rendition.FrameRate, &rendition.NominalFrameRate,
			&rendition.VideoProfile, &rendition.VideoLevel, &rendition.DolbyVisionProfile,
			&rendition.DolbyVisionLevel, &rendition.DolbyVisionCompatibility, &rendition.ChromaSubsampling,
			&audioStreamsJSON, &rendition.Colour.Primaries, &rendition.Colour.Transfer, &rendition.Colour.Matrix,
			&rendition.Colour.Range, &renditionCreatedAt,
			&sha256, &sizeBytes, &evidence.Value, &evidence.Origin, &evidence.Confidence, &evidence.ReviewStatus, &observed, &updated); err != nil {
			return nil, fmt.Errorf("scan scene hierarchy: %w", err)
		}
		edition.CreatedAt, err = parseTime(editionCreatedAt)
		if err != nil {
			return nil, err
		}
		rendition.AudioStreams = inspectedAudioStreams(audioStreamsJSON)
		if len(rendition.AudioStreams) > 0 && rendition.AudioStreams[0].Bitrate > 0 {
			rendition.AudioBitrate = rendition.AudioStreams[0].Bitrate
		}
		presentation.CreatedAt, err = parseTime(presentationCreatedAt)
		if err != nil {
			return nil, err
		}
		presentation.Rendering, err = decodePresentationRendering(renderingJSON, presentation)
		if err != nil {
			return nil, err
		}
		rendition.CreatedAt, err = parseTime(renditionCreatedAt)
		if err != nil {
			return nil, err
		}
		// ORDER BY keeps every edition and its presentations contiguous.
		if len(editions) == 0 || editions[len(editions)-1].Edition.ID != edition.ID {
			editions = append(editions, EditionGraph{Edition: edition})
		}
		group := &editions[len(editions)-1]
		n := len(group.Presentations)
		if n == 0 || group.Presentations[n-1].Presentation.ID != presentation.ID {
			entry := PresentationGraph{Presentation: presentation}
			if observed.Valid {
				evidence.PresentationID = presentation.ID
				if evidence.ObservedAt, err = parseTime(observed.String); err != nil {
					return nil, err
				}
				if evidence.UpdatedAt, err = parseTime(updated.String); err != nil {
					return nil, err
				}
				entry.ProjectionEvidence = &evidence
			}
			group.Presentations = append(group.Presentations, entry)
		}
		current := &group.Presentations[len(group.Presentations)-1]
		applyObservedPresentation(&current.Presentation, &rendition, sizeBytes)
		current.Renditions = append(current.Renditions, RenditionGraph{
			Rendition:    rendition,
			Availability: BlobAvailability{BlobID: rendition.BlobID, SHA256: sha256, SizeBytes: sizeBytes},
		})
		if _, exists := seenBlobs[rendition.BlobID]; !exists {
			seenBlobs[rendition.BlobID] = struct{}{}
			blobIDs = append(blobIDs, rendition.BlobID)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate scene hierarchy: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close scene hierarchy: %w", err)
	}
	availability, err := database.listBlobLocations(ctx, libraryID, blobIDs)
	if err != nil {
		return nil, err
	}
	for editionIndex := range editions {
		for presentationIndex := range editions[editionIndex].Presentations {
			presentationGraph := &editions[editionIndex].Presentations[presentationIndex]
			for renditionIndex := range presentationGraph.Renditions {
				rGraph := &presentationGraph.Renditions[renditionIndex]
				rGraph.Availability.AvailableLocations = availability[rGraph.Rendition.BlobID]
			}
		}
	}
	return editions, nil
}

func (database *Database) listBlobLocations(ctx context.Context, libraryID string, blobIDs []string) (map[string][]AvailableLocation, error) {
	result := make(map[string][]AvailableLocation, len(blobIDs))
	if len(blobIDs) == 0 {
		return result, nil
	}
	for _, blobID := range blobIDs {
		result[blobID] = []AvailableLocation{}
	}
	rows, err := database.sql.QueryContext(ctx, `SELECT locations.blob_id, locations.id,
		locations.library_id, locations.source_id, sources.name, sources.kind, sources.enabled,
		locations.available, locations.missing_at FROM file_locations locations
		JOIN library_sources sources ON sources.id = locations.source_id
		WHERE locations.library_id = $1 AND locations.blob_id = ANY($2::varchar[])
		ORDER BY locations.blob_id, locations.source_id, locations.id`, libraryID, blobIDs)
	if err != nil {
		return nil, fmt.Errorf("list scene blob availability: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var blobID string
		var location AvailableLocation
		var missingAt sql.NullString
		if err := rows.Scan(&blobID, &location.ID, &location.LibraryID, &location.SourceID,
			&location.SourceName, &location.SourceKind, &location.SourceEnabled, &location.Available,
			&missingAt); err != nil {
			return nil, fmt.Errorf("scan scene blob availability: %w", err)
		}
		if missingAt.Valid {
			parsed, err := parseTime(missingAt.String)
			if err != nil {
				return nil, err
			}
			location.MissingAt = &parsed
		}
		result[blobID] = append(result[blobID], location)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate scene blob availability: %w", err)
	}
	return result, nil
}

func (database *Database) listExternalAliases(ctx context.Context, sceneID string) ([]ExternalAlias, error) {
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT namespace, external_id,
		scene_id, created_at FROM scene_external_aliases WHERE scene_id = ?
		ORDER BY namespace, external_id`), sceneID)
	if err != nil {
		return nil, fmt.Errorf("list external aliases: %w", err)
	}
	defer rows.Close()
	aliases := make([]ExternalAlias, 0)
	for rows.Next() {
		var alias ExternalAlias
		var createdAt string
		if err := rows.Scan(&alias.Namespace, &alias.ExternalID, &alias.SceneID, &createdAt); err != nil {
			return nil, fmt.Errorf("scan external alias: %w", err)
		}
		alias.CreatedAt, err = parseTime(createdAt)
		if err != nil {
			return nil, err
		}
		aliases = append(aliases, alias)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate external aliases: %w", err)
	}
	return aliases, nil
}
