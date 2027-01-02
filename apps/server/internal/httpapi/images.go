package httpapi

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/assetstore"
	"github.com/Velvet-Project/velvet-server/internal/confinedfile"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

var archiveImageDeliverySlots = make(chan struct{}, 4)

type imageAssetResponse struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	URL    string `json:"url"`
}

type relationshipEvidenceResponse struct {
	Namespace        string `json:"namespace"`
	ExternalID       string `json:"externalId"`
	ResolvedEntityID string `json:"resolvedEntityId"`
	Evidence         any    `json:"evidence"`
}

type catalogImageResponse struct {
	ID                   string                         `json:"id"`
	LibraryID            string                         `json:"libraryId"`
	BlobID               string                         `json:"blobId"`
	BlobSHA256           string                         `json:"blobSha256"`
	IdentityNamespace    string                         `json:"identityNamespace"`
	IdentityKey          string                         `json:"identityKey"`
	Title                string                         `json:"title"`
	Description          string                         `json:"description"`
	CapturedAt           *time.Time                     `json:"capturedAt"`
	Width                int64                          `json:"width"`
	Height               int64                          `json:"height"`
	Assets               map[string]imageAssetResponse  `json:"assets"`
	Artwork              imageAssetResponse             `json:"artwork"`
	Relationships        []catalogEntityResponse        `json:"relationships"`
	RelationshipEvidence []relationshipEvidenceResponse `json:"relationshipEvidence"`
	CreatedAt            time.Time                      `json:"createdAt"`
	UpdatedAt            time.Time                      `json:"updatedAt"`
}

type galleryChapterResponse struct {
	Index int64  `json:"index"`
	Title string `json:"title"`
}

type galleryItemResponse struct {
	Image        catalogImageResponse `json:"image"`
	Position     int64                `json:"position"`
	ChapterIndex *int64               `json:"chapterIndex"`
}

type catalogGalleryResponse struct {
	ID                   string                         `json:"id"`
	LibraryID            string                         `json:"libraryId"`
	IdentityNamespace    string                         `json:"identityNamespace"`
	IdentityKey          string                         `json:"identityKey"`
	Name                 string                         `json:"name"`
	Description          string                         `json:"description"`
	OriginDigest         string                         `json:"originDigest"`
	Kind                 storage.GalleryKind            `json:"kind"`
	CoverImageID         string                         `json:"coverImageId"`
	ItemCount            int64                          `json:"itemCount"`
	ChapterCount         int64                          `json:"chapterCount"`
	Chapters             []galleryChapterResponse       `json:"chapters"`
	Items                []galleryItemResponse          `json:"items"`
	Artwork              imageAssetResponse             `json:"artwork"`
	Relationships        []catalogEntityResponse        `json:"relationships"`
	Scenes               []relatedSceneResponse         `json:"scenes"`
	RelationshipEvidence []relationshipEvidenceResponse `json:"relationshipEvidence"`
	CreatedAt            time.Time                      `json:"createdAt"`
	UpdatedAt            time.Time                      `json:"updatedAt"`
}

type createImageRequest struct {
	BlobID               string                         `json:"blobId"`
	IdentityNamespace    string                         `json:"identityNamespace"`
	IdentityKey          string                         `json:"identityKey"`
	Title                string                         `json:"title"`
	Description          string                         `json:"description"`
	CapturedAt           *time.Time                     `json:"capturedAt"`
	RelationshipIDs      []string                       `json:"relationshipIds"`
	RelationshipEvidence []storage.RelationshipEvidence `json:"relationshipEvidence"`
}

type optionalTime struct {
	Set   bool
	Value *time.Time
}

func (value *optionalTime) UnmarshalJSON(data []byte) error {
	value.Set = true
	if string(data) == "null" {
		value.Value = nil
		return nil
	}
	var parsed time.Time
	if err := json.Unmarshal(data, &parsed); err != nil {
		return err
	}
	value.Value = &parsed
	return nil
}

type updateImageRequest struct {
	Title           *string      `json:"title"`
	Description     *string      `json:"description"`
	CapturedAt      optionalTime `json:"capturedAt"`
	RelationshipIDs *[]string    `json:"relationshipIds"`
}

type bulkImageUpdateItem struct {
	ID string `json:"id"`
	updateImageRequest
}

type bulkImageUpdateRequest struct {
	Items []bulkImageUpdateItem `json:"items"`
}

type createGalleryRequest struct {
	IdentityNamespace    string                         `json:"identityNamespace"`
	IdentityKey          string                         `json:"identityKey"`
	Name                 string                         `json:"name"`
	Description          string                         `json:"description"`
	OriginDigest         string                         `json:"originDigest"`
	Kind                 storage.GalleryKind            `json:"kind"`
	CoverImageID         string                         `json:"coverImageId"`
	Chapters             []storage.GalleryChapter       `json:"chapters"`
	Items                []storage.GalleryItemInput     `json:"items"`
	RelationshipIDs      []string                       `json:"relationshipIds"`
	RelationshipEvidence []storage.RelationshipEvidence `json:"relationshipEvidence"`
}

type updateGalleryRequest struct {
	Name            *string                     `json:"name"`
	Description     *string                     `json:"description"`
	CoverImageID    *string                     `json:"coverImageId"`
	Chapters        *[]storage.GalleryChapter   `json:"chapters"`
	Items           *[]storage.GalleryItemInput `json:"items"`
	RelationshipIDs *[]string                   `json:"relationshipIds"`
}

type bulkGalleryUpdateItem struct {
	ID string `json:"id"`
	updateGalleryRequest
}

type bulkGalleryUpdateRequest struct {
	Items []bulkGalleryUpdateItem `json:"items"`
}

type portableSnapshotRequest struct {
	Version   int                       `json:"version"`
	Images    []storage.PortableImage   `json:"images"`
	Galleries []storage.PortableGallery `json:"galleries"`
}

func (handler *Handler) createCatalogImage(response http.ResponseWriter, request *http.Request) {
	if !handler.requireImageGallery(response, request, CommandManageCatalog) {
		return
	}
	var body createImageRequest
	if !handler.decodeCatalogBody(response, request, &body) {
		return
	}
	image, err := handler.imageGalleries.CreateCatalogImage(request.Context(), storage.CreateCatalogImageParams{
		LibraryID: request.PathValue("libraryId"), BlobID: body.BlobID, IdentityNamespace: body.IdentityNamespace,
		IdentityKey: body.IdentityKey, Title: body.Title, Description: body.Description, CapturedAt: body.CapturedAt,
		RelationshipIDs: body.RelationshipIDs, Evidence: body.RelationshipEvidence,
	})
	if err != nil {
		handler.writeImageGalleryError(response, request, err)
		return
	}
	writeJSON(response, http.StatusCreated, toCatalogImageResponse(image))
}

func (handler *Handler) listCatalogImages(response http.ResponseWriter, request *http.Request) {
	if !handler.requireImageGallery(response, request, CommandReadCatalog) {
		return
	}
	limit, cursor, ok := parseImageGalleryPage(request)
	if !ok {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_pagination", "Pagination parameters are invalid.")
		return
	}
	blocks, ok := contentBlocks(response, request)
	if !ok {
		return
	}
	page, err := handler.imageGalleries.ListAllowedCatalogImages(request.Context(), request.PathValue("libraryId"), cursor.CreatedAt, cursor.ID, limit, blocks)
	if err != nil {
		handler.writeImageGalleryError(response, request, err)
		return
	}
	items := make([]catalogImageResponse, len(page.Items))
	for index, image := range page.Items {
		items[index] = toCatalogImageResponse(image)
	}
	next := ""
	if page.HasMore && len(page.Items) > 0 {
		last := page.Items[len(page.Items)-1]
		next = encodeCursor(catalogEntityCursor{CreatedAt: last.CreatedAt, ID: last.ID})
	}
	var nextCursor *string
	if next != "" {
		nextCursor = &next
	}
	targets := make([]discoveryTarget, len(page.Items))
	for index, image := range page.Items {
		targets[index] = discoveryNavigationTarget(storage.DiscoveryImage, image.ID)
	}
	writeJSON(response, http.StatusOK, map[string]any{"items": items, "targets": targets,
		"total": page.Total, "nextCursor": nextCursor})
}

func (handler *Handler) getCatalogImage(response http.ResponseWriter, request *http.Request) {
	if !handler.requireImageGallery(response, request, CommandReadCatalog) {
		return
	}
	blocks, ok := contentBlocks(response, request)
	if !ok {
		return
	}
	image, err := handler.imageGalleries.GetAllowedCatalogImage(request.Context(), request.PathValue("libraryId"), request.PathValue("imageId"), blocks)
	if err != nil {
		handler.writeImageGalleryError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, toCatalogImageResponse(image))
}

func (handler *Handler) updateCatalogImage(response http.ResponseWriter, request *http.Request) {
	if !handler.requireImageGallery(response, request, CommandManageCatalog) {
		return
	}
	var body updateImageRequest
	if !handler.decodeCatalogBody(response, request, &body) {
		return
	}
	params := storage.UpdateCatalogImageParams{Title: body.Title, Description: body.Description, RelationshipIDs: body.RelationshipIDs}
	if body.CapturedAt.Set {
		params.CapturedAt = &body.CapturedAt.Value
	}
	image, err := handler.imageGalleries.UpdateCatalogImage(request.Context(), request.PathValue("libraryId"), request.PathValue("imageId"), params)
	if err != nil {
		handler.writeImageGalleryError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, toCatalogImageResponse(image))
}

func (handler *Handler) deleteCatalogImage(response http.ResponseWriter, request *http.Request) {
	if !handler.requireImageGallery(response, request, CommandManageCatalog) {
		return
	}
	force := request.URL.Query().Get("force") == "true"
	if err := handler.imageGalleries.DeleteCatalogImage(request.Context(), request.PathValue("libraryId"), request.PathValue("imageId"), force); err != nil {
		handler.writeImageGalleryError(response, request, err)
		return
	}
	response.WriteHeader(http.StatusNoContent)
}

func (handler *Handler) bulkUpdateCatalogImages(response http.ResponseWriter, request *http.Request) {
	if !handler.requireImageGallery(response, request, CommandManageCatalog) {
		return
	}
	var body bulkImageUpdateRequest
	if !handler.decodeCatalogBody(response, request, &body) {
		return
	}
	updates := make([]storage.CatalogImageUpdate, len(body.Items))
	for index, item := range body.Items {
		params := storage.UpdateCatalogImageParams{Title: item.Title, Description: item.Description, RelationshipIDs: item.RelationshipIDs}
		if item.CapturedAt.Set {
			params.CapturedAt = &item.CapturedAt.Value
		}
		updates[index] = storage.CatalogImageUpdate{ID: item.ID, Params: params}
	}
	if err := handler.imageGalleries.BulkUpdateCatalogImages(request.Context(), request.PathValue("libraryId"), updates); err != nil {
		handler.writeImageGalleryError(response, request, err)
		return
	}
	response.WriteHeader(http.StatusNoContent)
}

func (handler *Handler) createCatalogGallery(response http.ResponseWriter, request *http.Request) {
	if !handler.requireImageGallery(response, request, CommandManageCatalog) {
		return
	}
	var body createGalleryRequest
	if !handler.decodeCatalogBody(response, request, &body) {
		return
	}
	gallery, err := handler.imageGalleries.CreateCatalogGallery(request.Context(), storage.CreateCatalogGalleryParams{
		LibraryID: request.PathValue("libraryId"), IdentityNamespace: body.IdentityNamespace, IdentityKey: body.IdentityKey,
		Name: body.Name, Description: body.Description, OriginDigest: body.OriginDigest, Kind: body.Kind,
		CoverImageID: body.CoverImageID, Chapters: body.Chapters, Items: body.Items,
		RelationshipIDs: body.RelationshipIDs, Evidence: body.RelationshipEvidence,
	})
	if err != nil {
		handler.writeImageGalleryError(response, request, err)
		return
	}
	writeJSON(response, http.StatusCreated, toCatalogGalleryResponse(gallery))
}

func (handler *Handler) listCatalogGalleries(response http.ResponseWriter, request *http.Request) {
	if !handler.requireImageGallery(response, request, CommandReadCatalog) {
		return
	}
	limit, cursor, ok := parseImageGalleryPage(request)
	if !ok {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_pagination", "Pagination parameters are invalid.")
		return
	}
	blocks, ok := contentBlocks(response, request)
	if !ok {
		return
	}
	page, err := handler.imageGalleries.ListAllowedCatalogGalleries(request.Context(), request.PathValue("libraryId"), cursor.CreatedAt, cursor.ID, limit, request.URL.Query().Get("entityId"), blocks)
	if err != nil {
		handler.writeImageGalleryError(response, request, err)
		return
	}
	items := make([]catalogGalleryResponse, len(page.Items))
	for index, gallery := range page.Items {
		items[index] = toCatalogGalleryResponse(gallery)
	}
	next := ""
	if page.HasMore && len(page.Items) > 0 {
		last := page.Items[len(page.Items)-1]
		next = encodeCursor(catalogEntityCursor{CreatedAt: last.CreatedAt, ID: last.ID})
	}
	var nextCursor *string
	if next != "" {
		nextCursor = &next
	}
	targets := make([]discoveryTarget, len(page.Items))
	for index, gallery := range page.Items {
		targets[index] = discoveryNavigationTarget(storage.DiscoveryGallery, gallery.ID)
	}
	writeJSON(response, http.StatusOK, map[string]any{"items": items, "targets": targets,
		"total": page.Total, "nextCursor": nextCursor})
}

func (handler *Handler) getCatalogGallery(response http.ResponseWriter, request *http.Request) {
	if !handler.requireImageGallery(response, request, CommandReadCatalog) {
		return
	}
	blocks, ok := contentBlocks(response, request)
	if !ok {
		return
	}
	gallery, err := handler.imageGalleries.GetAllowedCatalogGallery(request.Context(), request.PathValue("libraryId"), request.PathValue("galleryId"), blocks)
	if err != nil {
		handler.writeImageGalleryError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, toCatalogGalleryResponse(gallery))
}

func (handler *Handler) updateCatalogGallery(response http.ResponseWriter, request *http.Request) {
	if !handler.requireImageGallery(response, request, CommandManageCatalog) {
		return
	}
	var body updateGalleryRequest
	if !handler.decodeCatalogBody(response, request, &body) {
		return
	}
	gallery, err := handler.imageGalleries.UpdateCatalogGallery(request.Context(), request.PathValue("libraryId"), request.PathValue("galleryId"),
		storage.UpdateCatalogGalleryParams{Name: body.Name, Description: body.Description, CoverImageID: body.CoverImageID,
			Chapters: body.Chapters, Items: body.Items, RelationshipIDs: body.RelationshipIDs})
	if err != nil {
		handler.writeImageGalleryError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, toCatalogGalleryResponse(gallery))
}

func (handler *Handler) deleteCatalogGallery(response http.ResponseWriter, request *http.Request) {
	if !handler.requireImageGallery(response, request, CommandManageCatalog) {
		return
	}
	if err := handler.imageGalleries.DeleteCatalogGallery(request.Context(), request.PathValue("libraryId"), request.PathValue("galleryId")); err != nil {
		handler.writeImageGalleryError(response, request, err)
		return
	}
	response.WriteHeader(http.StatusNoContent)
}

func (handler *Handler) bulkUpdateCatalogGalleries(response http.ResponseWriter, request *http.Request) {
	if !handler.requireImageGallery(response, request, CommandManageCatalog) {
		return
	}
	var body bulkGalleryUpdateRequest
	if !handler.decodeCatalogBody(response, request, &body) {
		return
	}
	updates := make([]storage.CatalogGalleryUpdate, len(body.Items))
	for index, item := range body.Items {
		updates[index] = storage.CatalogGalleryUpdate{ID: item.ID, Params: storage.UpdateCatalogGalleryParams{
			Name: item.Name, Description: item.Description, RelationshipIDs: item.RelationshipIDs,
		}}
	}
	if err := handler.imageGalleries.BulkUpdateCatalogGalleries(request.Context(), request.PathValue("libraryId"), updates); err != nil {
		handler.writeImageGalleryError(response, request, err)
		return
	}
	response.WriteHeader(http.StatusNoContent)
}

func (handler *Handler) exportImageGalleryCatalog(response http.ResponseWriter, request *http.Request) {
	if !handler.requireImageGallery(response, request, CommandManageCatalog) {
		return
	}
	snapshot, err := handler.imageGalleries.ExportImageGalleryCatalog(request.Context(), request.PathValue("libraryId"))
	if err != nil {
		handler.writeImageGalleryError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, snapshot)
}

func (handler *Handler) importImageGalleryCatalog(response http.ResponseWriter, request *http.Request) {
	if !handler.requireImageGallery(response, request, CommandManageCatalog) {
		return
	}
	extendLargeUploadDeadlines(response, request)
	var body portableSnapshotRequest
	if !handler.decodeCatalogBody(response, request, &body) {
		return
	}
	if err := handler.imageGalleries.ImportImageGalleryCatalog(request.Context(), request.PathValue("libraryId"),
		storage.ImageGallerySnapshot{Version: body.Version, Images: body.Images, Galleries: body.Galleries}); err != nil {
		handler.writeImageGalleryError(response, request, err)
		return
	}
	response.WriteHeader(http.StatusNoContent)
}

func (handler *Handler) exportPortableCatalog(response http.ResponseWriter, request *http.Request) {
	if !handler.requireImageGallery(response, request, CommandManageCatalog) {
		return
	}
	snapshot, err := handler.imageGalleries.ExportPortableCatalog(request.Context(), request.PathValue("libraryId"))
	if err != nil {
		handler.writeImageGalleryError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, snapshot)
}

type portableCatalogImportRequest struct {
	Snapshot    storage.PortableCatalogSnapshot `json:"snapshot"`
	DryRun      bool                            `json:"dryRun"`
	SourceRemap map[string]string               `json:"sourceRemap"`
	PathRemap   map[string]string               `json:"pathRemap"`
	// EnrichMissingProviderAliases is accepted for compatibility and
	// ignored: import keeps the source's discovery state.
	EnrichMissingProviderAliases bool `json:"enrichMissingProviderAliases"`
}

func (handler *Handler) importPortableCatalog(response http.ResponseWriter, request *http.Request) {
	if !handler.requireImageGallery(response, request, CommandManageCatalog) {
		return
	}
	extendLargeUploadDeadlines(response, request)
	var body portableCatalogImportRequest
	if !handler.decodeCatalogBody(response, request, &body) {
		return
	}
	result, err := handler.imageGalleries.ImportPortableCatalog(request.Context(), request.PathValue("libraryId"),
		body.Snapshot, storage.PortableCatalogImportOptions{DryRun: body.DryRun, SourceRemap: body.SourceRemap,
			PathRemap: body.PathRemap})
	if err != nil {
		switch {
		case errors.Is(err, storage.ErrPortableCatalogVersion), errors.Is(err, storage.ErrPortableCatalogChecksum),
			errors.Is(err, storage.ErrPortableCatalogConflict):
			writeAPIError(response, request, http.StatusBadRequest, "invalid_portable_catalog",
				"The portable catalog version, checksum, or stable identities are invalid.")
		default:
			handler.writeImageGalleryError(response, request, err)
		}
		return
	}
	writeJSON(response, http.StatusOK, result)
}

func (handler *Handler) serveCatalogImageOriginal(response http.ResponseWriter, request *http.Request) {
	if !handler.requireImageGallery(response, request, CommandReadCatalog) {
		return
	}
	location, err := handler.imageGalleries.ResolveImageOriginal(request.Context(), request.PathValue("libraryId"), request.PathValue("imageId"))
	if err != nil {
		handler.writeImageGalleryError(response, request, err)
		return
	}
	if assetstore.IsRemoteSource(location.SourceRoot) {
		reference, _ := assetstore.SourceReference(location.SourceRoot, location.RelativePath)
		file, openErr := handler.managedAssets.Open(request.Context(), reference)
		if openErr != nil {
			if errors.Is(openErr, os.ErrNotExist) {
				writeAPIError(response, request, http.StatusNotFound, "media_not_found", "Media content was not found.")
			} else {
				writeAPIError(response, request, http.StatusServiceUnavailable, "asset_delivery_unavailable", "Managed artwork storage is temporarily unavailable.")
			}
			return
		}
		defer file.Close()
		response.Header().Set("ETag", `"`+location.BlobSHA256+`"`)
		serveManagedFile(response, request, file, location.RelativePath)
		return
	}
	if location.ArchiveMemberPath != "" {
		handler.servePrivateArchiveMember(response, request, location)
		return
	}
	handler.servePrivateRootFile(response, request, location.SourceRoot, location.RelativePath)
}

func (handler *Handler) servePrivateArchiveMember(response http.ResponseWriter, request *http.Request,
	location storage.OriginalImageLocation) {
	select {
	case archiveImageDeliverySlots <- struct{}{}:
		defer func() { <-archiveImageDeliverySlots }()
	case <-request.Context().Done():
		return
	}
	root, err := confinedfile.OpenRoot(location.SourceRoot)
	if err != nil {
		writeAPIError(response, request, http.StatusNotFound, "media_not_found", "Media content was not found.")
		return
	}
	defer root.Close()
	archive, info, err := confinedfile.OpenRegular(root, filepath.FromSlash(location.RelativePath))
	if err != nil {
		writeAPIError(response, request, http.StatusNotFound, "media_not_found", "Media content was not found.")
		return
	}
	defer archive.Close()
	reader, err := zip.NewReader(archive, info.Size())
	if err != nil {
		writeAPIError(response, request, http.StatusNotFound, "media_not_found", "Media content was not found.")
		return
	}
	for _, member := range reader.File {
		if filepath.ToSlash(filepath.Clean(member.Name)) != location.ArchiveMemberPath || member.UncompressedSize64 > 64<<20 {
			continue
		}
		stream, openErr := member.Open()
		if openErr != nil {
			break
		}
		staged, stageErr := os.CreateTemp("", "velvet-archive-image-*")
		if stageErr != nil {
			_ = stream.Close()
			break
		}
		defer func() {
			_ = staged.Close()
			_ = os.Remove(staged.Name())
		}()
		written, readErr := io.Copy(staged,
			io.LimitReader(&requestContextReader{ctx: request.Context(), reader: stream}, 64<<20+1))
		closeErr := stream.Close()
		if readErr != nil || closeErr != nil || written > 64<<20 {
			break
		}
		if _, seekErr := staged.Seek(0, io.SeekStart); seekErr != nil {
			break
		}
		contentType := mime.TypeByExtension(strings.ToLower(filepath.Ext(location.ArchiveMemberPath)))
		if contentType != "" {
			response.Header().Set("Content-Type", contentType)
		}
		response.Header().Set("Cache-Control", "private, max-age=300")
		response.Header().Set("Content-Disposition", fmt.Sprintf("inline; filename=%q", filepath.Base(location.ArchiveMemberPath)))
		http.ServeContent(response, request, filepath.Base(location.ArchiveMemberPath), info.ModTime(), staged)
		return
	}
	writeAPIError(response, request, http.StatusNotFound, "media_not_found", "Media content was not found.")
}

type requestContextReader struct {
	ctx    context.Context
	reader io.Reader
}

type requestContextReadSeeker struct {
	ctx    context.Context
	seeker io.ReadSeeker
}

func (reader *requestContextReadSeeker) Read(buffer []byte) (int, error) {
	select {
	case <-reader.ctx.Done():
		return 0, reader.ctx.Err()
	default:
		return reader.seeker.Read(buffer)
	}
}

func (reader *requestContextReadSeeker) Seek(offset int64, whence int) (int64, error) {
	select {
	case <-reader.ctx.Done():
		return 0, reader.ctx.Err()
	default:
		return reader.seeker.Seek(offset, whence)
	}
}

func (reader *requestContextReader) Read(buffer []byte) (int, error) {
	select {
	case <-reader.ctx.Done():
		return 0, reader.ctx.Err()
	default:
		return reader.reader.Read(buffer)
	}
}

func (handler *Handler) serveGeneratedAssetContent(response http.ResponseWriter, request *http.Request) {
	if !handler.requireImageGallery(response, request, CommandReadCatalog) {
		return
	}
	content, err := handler.imageGalleries.ResolveGeneratedAssetContent(request.Context(), request.PathValue("libraryId"), request.PathValue("assetId"))
	if err != nil && !errors.Is(err, storage.ErrGeneratedAssetNotFound) {
		writeAPIError(response, request, http.StatusServiceUnavailable, "asset_delivery_unavailable", "Generated asset information is temporarily unavailable.")
		return
	}
	if err != nil {
		writeAPIError(response, request, http.StatusNotFound, "asset_not_found", "Generated asset content was not found.")
		return
	}
	if content.Status == string(storage.GeneratedAssetPending) || content.Status == string(storage.GeneratedAssetRunning) {
		writeGeneratedAssetRepairing(response, request)
		return
	}
	if content.Status != string(storage.GeneratedAssetReady) || content.StorageKey == "" {
		writeAPIError(response, request, http.StatusNotFound, "asset_not_found", "Generated asset content was not found.")
		return
	}
	file, openErr := handler.managedAssets.Open(request.Context(), content.StorageKey)
	if openErr != nil && !errors.Is(openErr, os.ErrNotExist) {
		writeAPIError(response, request, http.StatusServiceUnavailable, "asset_delivery_unavailable", "Managed asset storage is temporarily unavailable.")
		return
	}
	if errors.Is(openErr, os.ErrNotExist) {
		// An administrator can explicitly regenerate a missing preview or seek video.
		// A view can request a new recipe only while the old file is still playable.
		if content.AssetType == string(storage.SeekAssetPreview) || content.AssetType == string(storage.SeekAssetStereoPreview) || content.AssetType == string(storage.SeekAssetVideo) {
			writeAPIError(response, request, http.StatusNotFound, "asset_not_found", "Generated asset content was not found.")
			return
		}
		// A lost scene cover is recovered from where it came, never as a new
		// frame grab on a view: the view gets the
		// fallback while the cover precedence or the agent's re-pull runs.
		repairing, repairErr := handler.jobs.RecoverMissingContent(request.Context(), request.PathValue("libraryId"),
			request.PathValue("assetId"), fmt.Sprintf("missing-content-%s-%d", request.PathValue("assetId"),
				content.RepairGeneration))
		if repairErr != nil {
			writeAPIError(response, request, http.StatusServiceUnavailable, "asset_repair_unavailable",
				"Generated asset repair could not be started.")
			return
		}
		if !repairing {
			writeAPIError(response, request, http.StatusNotFound, "asset_not_found", "Generated asset content was not found.")
			return
		}
		writeGeneratedAssetRepairing(response, request)
		return
	}
	defer file.Close()
	if request.Method == http.MethodGet &&
		(content.AssetType == string(storage.SeekAssetPreview) || content.AssetType == string(storage.SeekAssetStereoPreview)) {
		if queue, ok := handler.jobs.(interface {
			QueueViewedPreview(context.Context, string, string) error
		}); ok {
			if _, person := sceneOpenAccount(request); person {
				if err := queue.QueueViewedPreview(request.Context(), request.PathValue("libraryId"),
					request.PathValue("assetId")); err != nil && request.Context().Err() == nil {
					slog.Warn("viewed preview replacement could not be queued", "error", err)
				}
			}
		}
	}
	if content.Checksum != "" {
		etag := `"` + content.Checksum + `"`
		response.Header().Set("ETag", etag)
		response.Header().Set("Cache-Control", "private, max-age=300")
		if etagMatches(request.Header.Get("If-None-Match"), etag) {
			response.WriteHeader(http.StatusNotModified)
			return
		}
	}
	serveManagedFile(response, request, file, content.StorageKey)
}

func serveManagedFile(response http.ResponseWriter, request *http.Request, file *assetstore.File, key string) {
	response.Header().Set("Content-Type", generatedContentType(key))
	response.Header().Set("Cache-Control", "private, max-age=300")
	response.Header().Set("Content-Disposition", fmt.Sprintf("inline; filename=%q", filepath.Base(key)))
	clearDeliveryWriteDeadline(response, request)
	http.ServeContent(response, request, filepath.Base(key), file.Modified,
		&requestContextReadSeeker{ctx: request.Context(), seeker: file})
}

func writeGeneratedAssetRepairing(response http.ResponseWriter, request *http.Request) {
	response.Header().Set("Retry-After", "2")
	writeAPIError(response, request, http.StatusNotFound, "asset_repairing",
		"Generated asset content is being recreated.")
}

func etagMatches(header, etag string) bool {
	for _, candidate := range strings.Split(header, ",") {
		candidate = strings.TrimSpace(candidate)
		if candidate == "*" || candidate == etag || strings.TrimPrefix(candidate, "W/") == etag {
			return true
		}
	}
	return false
}

func (handler *Handler) servePrivateRootFile(response http.ResponseWriter, request *http.Request, rootPath, relativePath string) {
	handler.servePrivateRootFileVersion(response, request, rootPath, relativePath, nil)
}

// A native grant must not silently follow a file that was replaced since inventory.
// Check the same open descriptor we stream, preserving confinement and Range behavior.
func (handler *Handler) servePrivateRootFileVersion(response http.ResponseWriter, request *http.Request, rootPath, relativePath string, expected *storage.OriginalMediaLocation) {
	root, err := confinedfile.OpenRoot(rootPath)
	if err != nil {
		writeAPIError(response, request, http.StatusNotFound, "media_not_found", "Media content was not found.")
		return
	}
	defer root.Close()
	file, info, err := confinedfile.OpenRegular(root, filepath.FromSlash(relativePath))
	if err != nil {
		writeAPIError(response, request, http.StatusNotFound, "media_not_found", "Media content was not found.")
		return
	}
	defer file.Close()
	if expected != nil && (info.Size() != expected.SizeBytes || !info.ModTime().Equal(expected.ModifiedAt)) {
		writeAPIError(response, request, http.StatusNotFound, "media_not_found", "Media content was not found.")
		return
	}
	contentType := generatedContentType(relativePath)
	if contentType != "" && response.Header().Get("Content-Type") == "" {
		response.Header().Set("Content-Type", contentType)
	}
	if response.Header().Get("Cache-Control") == "" {
		response.Header().Set("Cache-Control", "private, max-age=300")
	}
	if response.Header().Get("Content-Disposition") == "" {
		response.Header().Set("Content-Disposition", fmt.Sprintf("inline; filename=%q", filepath.Base(relativePath)))
	}
	clearDeliveryWriteDeadline(response, request)
	http.ServeContent(response, request, filepath.Base(relativePath), info.ModTime(),
		&requestContextReadSeeker{ctx: request.Context(), seeker: file})
}

func generatedContentType(relativePath string) string {
	switch strings.ToLower(filepath.Ext(relativePath)) {
	case ".vtt":
		return "text/vtt; charset=utf-8"
	case ".json":
		return "application/json"
	default:
		return mime.TypeByExtension(strings.ToLower(filepath.Ext(relativePath)))
	}
}

func (handler *Handler) requireImageGallery(response http.ResponseWriter, request *http.Request, command Command) bool {
	_, authorized := handler.requireAuthorization(response, request, command)
	return authorized
}

// contentBlocks reads what the viewer hides, in the scene list's four parameters and within its bounds.
func contentBlocks(response http.ResponseWriter, request *http.Request) (storage.ContentBlocks, bool) {
	values := request.URL.Query()
	if !exclusionsInBounds(response, request, values, "The filters are not valid") {
		return storage.ContentBlocks{}, false
	}
	return storage.ContentBlocks{SceneIDs: lowerIDs(values["excludeSceneId"]), EntityIDs: lowerIDs(slices.Concat(
		values["excludePerformerId"], values["excludeStudioId"], values["excludeTagId"]))}, true
}

// exclusionsInBounds answers 400 to more IDs of a type than a read takes, before storage.
func exclusionsInBounds(response http.ResponseWriter, request *http.Request, values url.Values, problem string) bool {
	for _, limit := range []struct {
		name  string
		bound int
	}{{"excludeSceneId", 200}, {"excludePerformerId", 50}, {"excludeStudioId", 50}, {"excludeTagId", 50}} {
		if len(values[limit.name]) > limit.bound {
			writeAPIError(response, request, http.StatusBadRequest, "invalid_request",
				problem+": "+limit.name+" takes at most "+strconv.Itoa(limit.bound)+" values.")
			return false
		}
	}
	return true
}

func parseImageGalleryPage(request *http.Request) (int, catalogEntityCursor, bool) {
	limit := 50
	if value := request.URL.Query().Get("limit"); value != "" {
		parsed, err := strconv.Atoi(value)
		if err != nil {
			return 0, catalogEntityCursor{}, false
		}
		limit = parsed
	}
	if limit < 1 || limit > 200 {
		return 0, catalogEntityCursor{}, false
	}
	var cursor catalogEntityCursor
	if encoded := request.URL.Query().Get("cursor"); encoded != "" {
		if err := decodeCursor(encoded, &cursor); err != nil || cursor.ID == "" || cursor.CreatedAt.IsZero() {
			return 0, catalogEntityCursor{}, false
		}
	}
	return limit, cursor, true
}

func toCatalogImageResponse(image storage.CatalogImage) catalogImageResponse {
	assets := map[string]imageAssetResponse{
		"original": {Status: "missing"}, "thumbnail": {Status: "missing"}, "clip": {Status: "missing"},
	}
	if image.OriginalAvailable {
		assets["original"] = imageAssetResponse{Status: "ready", URL: "/api/v1/libraries/" + image.LibraryID + "/images/" + image.ID + "/original"}
	}
	for name, asset := range map[string]*storage.ImageAssetState{"thumbnail": image.Thumbnail, "clip": image.Clip} {
		if asset == nil {
			continue
		}
		value := imageAssetResponse{ID: asset.ID, Status: asset.Status}
		if asset.Status == string(storage.GeneratedAssetReady) {
			value.URL = "/api/v1/libraries/" + image.LibraryID + "/generated-assets/" + asset.ID + "/content"
		}
		assets[name] = value
	}
	relationships := make([]catalogEntityResponse, len(image.Relationships))
	for index, entity := range image.Relationships {
		relationships[index] = toCatalogEntityResponse(entity)
	}
	return catalogImageResponse{ID: image.ID, LibraryID: image.LibraryID, BlobID: image.BlobID,
		BlobSHA256: image.BlobSHA256, IdentityNamespace: image.IdentityNamespace, IdentityKey: image.IdentityKey,
		Title: image.Title, Description: image.Description, CapturedAt: image.CapturedAt, Width: image.Width, Height: image.Height,
		Assets: assets, Artwork: toImageAssetResponse(image.LibraryID, image.Artwork), Relationships: relationships,
		RelationshipEvidence: toRelationshipEvidenceResponse(image.Evidence),
		CreatedAt:            image.CreatedAt, UpdatedAt: image.UpdatedAt}
}

func toCatalogGalleryResponse(gallery storage.CatalogGallery) catalogGalleryResponse {
	chapters := make([]galleryChapterResponse, len(gallery.Chapters))
	for index, chapter := range gallery.Chapters {
		chapters[index] = galleryChapterResponse{Index: chapter.Index, Title: chapter.Title}
	}
	items := make([]galleryItemResponse, len(gallery.Items))
	for index, item := range gallery.Items {
		items[index] = galleryItemResponse{Image: toCatalogImageResponse(item.Image), Position: item.Position, ChapterIndex: item.ChapterIndex}
	}
	relationships := make([]catalogEntityResponse, len(gallery.Relationships))
	for index, entity := range gallery.Relationships {
		relationships[index] = toCatalogEntityResponse(entity)
	}
	scenes := make([]relatedSceneResponse, len(gallery.Scenes))
	for index, scene := range gallery.Scenes {
		scenes[index] = relatedSceneResponse{ID: scene.ID, Title: scene.Title}
	}
	return catalogGalleryResponse{ID: gallery.ID, LibraryID: gallery.LibraryID, IdentityNamespace: gallery.IdentityNamespace,
		IdentityKey: gallery.IdentityKey, Name: gallery.Name, Description: gallery.Description, OriginDigest: gallery.OriginDigest,
		Kind: gallery.Kind, CoverImageID: gallery.CoverImageID, ItemCount: gallery.ItemCount,
		ChapterCount: gallery.ChapterCount, Chapters: chapters, Items: items,
		Artwork:       toImageAssetResponse(gallery.LibraryID, gallery.Artwork),
		Relationships: relationships, Scenes: scenes, RelationshipEvidence: toRelationshipEvidenceResponse(gallery.Evidence),
		CreatedAt: gallery.CreatedAt, UpdatedAt: gallery.UpdatedAt}
}

func toImageAssetResponse(libraryID string, asset *storage.ImageAssetState) imageAssetResponse {
	if asset == nil {
		return imageAssetResponse{Status: "missing"}
	}
	result := imageAssetResponse{ID: asset.ID, Status: asset.Status}
	if asset.Status == string(storage.GeneratedAssetReady) {
		if libraryID == "" {
			libraryID = asset.LibraryID
		}
		result.URL = generatedAssetContentURL(libraryID, asset.ID)
	}
	return result
}

func toRelationshipEvidenceResponse(items []storage.RelationshipEvidence) []relationshipEvidenceResponse {
	result := make([]relationshipEvidenceResponse, len(items))
	for index, item := range items {
		var evidence any
		_ = jsonUnmarshalSafe(item.EvidenceJSON, &evidence)
		result[index] = relationshipEvidenceResponse{Namespace: item.Namespace, ExternalID: item.ExternalID,
			ResolvedEntityID: item.ResolvedEntityID, Evidence: evidence}
	}
	return result
}

func jsonUnmarshalSafe(value []byte, destination any) error {
	if len(value) == 0 {
		value = []byte(`{}`)
	}
	return json.Unmarshal(value, destination)
}

func (handler *Handler) writeImageGalleryError(response http.ResponseWriter, request *http.Request, err error) {
	switch {
	case errors.Is(err, storage.ErrImageNotFound), errors.Is(err, storage.ErrGalleryNotFound), errors.Is(err, storage.ErrImageOriginalNotFound):
		writeAPIError(response, request, http.StatusNotFound, "catalog_item_not_found", "The image or gallery was not found.")
	case errors.Is(err, storage.ErrImageInUse):
		writeAPIError(response, request, http.StatusConflict, "image_in_use", "The image is still used by a gallery. Confirm forced catalog removal to continue.")
	case errors.Is(err, storage.ErrImageInvalid), errors.Is(err, storage.ErrGalleryInvalid), errors.Is(err, storage.ErrCatalogImportInvalid),
		errors.Is(err, storage.ErrCatalogRelationshipInvalid):
		writeAPIError(response, request, http.StatusBadRequest, "invalid_image_catalog_request", "The image or gallery request is invalid.")
	case errors.Is(err, storage.ErrLibraryNotFound):
		writeAPIError(response, request, http.StatusNotFound, "library_not_found", "The library was not found.")
	default:
		writeAPIError(response, request, http.StatusInternalServerError, "image_catalog_failed", "The image catalog operation could not be completed.")
	}
}
