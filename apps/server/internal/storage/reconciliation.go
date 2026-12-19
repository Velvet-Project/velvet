package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Velvet-Project/velvet-server/internal/filenameparser"
)

type ProjectionEvidence struct {
	PresentationID string
	Value          string
	Origin         string
	Confidence     float64
	ReviewStatus   string
	ObservedAt     time.Time
	UpdatedAt      time.Time
}

type CatalogTransferEvent struct {
	ID, LibraryID, SceneID, PresentationID, RenditionID string
	FromBlobID, ToBlobID, Reason                        string
	OccurredAt                                          time.Time
}

type FileLocationLineageEvent struct {
	ID, LocationID, FromBlobID, ToBlobID, ScanID string
	ObservedAt                                   time.Time
}

type catalogLocation struct {
	LibraryID      string
	SourceID       string
	LocationID     string
	RelativePath   string
	EvidencePath   string
	PreviousBlobID string
}

type inferredPresentation struct {
	Kind, Projection, StereoLayout, EyeOrder, FlatViewMode string
	// LensProfile is the capture lens a fisheye filename names (MKX200).
	LensProfile                string
	HorizontalFOV, VerticalFOV float64
	EvidenceOrigin             string
	EvidenceValue              string
	Confidence                 float64
}

func (database *Database) GetProjectionEvidence(ctx context.Context, presentationID string) (ProjectionEvidence, error) {
	var evidence ProjectionEvidence
	var observedAt, updatedAt string
	err := database.sql.QueryRowContext(ctx, database.bind(`SELECT presentation_id, value, origin,
		confidence, review_status, observed_at, updated_at FROM projection_evidence
		WHERE presentation_id = ?`), strings.TrimSpace(presentationID)).Scan(&evidence.PresentationID,
		&evidence.Value, &evidence.Origin, &evidence.Confidence, &evidence.ReviewStatus, &observedAt, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ProjectionEvidence{}, sql.ErrNoRows
	}
	if err != nil {
		return ProjectionEvidence{}, fmt.Errorf("get projection evidence: %w", err)
	}
	var parseErr error
	evidence.ObservedAt, parseErr = parseTime(observedAt)
	if parseErr != nil {
		return ProjectionEvidence{}, parseErr
	}
	evidence.UpdatedAt, parseErr = parseTime(updatedAt)
	if parseErr != nil {
		return ProjectionEvidence{}, parseErr
	}
	return evidence, nil
}

// ReviewProjectionEvidence records an operator's accept or reject of the
// projection evidence they saw. It is a VR layout writer: it takes the VR
// layout lock, locks the presentation and then the evidence, and refuses with
// ErrProjectionEvidenceChanged when the projection's revision is no longer
// the one expected names, so a review that waited behind a VR change never
// approves what it did not see.
func (database *Database) ReviewProjectionEvidence(ctx context.Context, presentationID, reviewStatus string,
	expected ProjectionEvidenceExpectation) error {
	if reviewStatus != "accepted" && reviewStatus != "rejected" {
		return fmt.Errorf("invalid projection evidence review status")
	}
	presentationID = strings.TrimSpace(presentationID)
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin projection evidence review: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := database.lockVRLayoutTx(ctx, tx); err != nil {
		return err
	}
	locked, err := database.lockProjectionTx(ctx, tx, presentationID)
	if err != nil {
		return err
	}
	if !locked.found || !locked.evidence {
		return sql.ErrNoRows
	}
	if locked.revision() != expected.Revision {
		return ErrProjectionEvidenceChanged
	}
	if _, err := tx.ExecContext(ctx, database.bind(`UPDATE projection_evidence SET review_status = ?, updated_at = ?
		WHERE presentation_id = ?`), reviewStatus, formatTime(time.Now().UTC()), presentationID); err != nil {
		return fmt.Errorf("review projection evidence: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit projection evidence review: %w", err)
	}
	return nil
}

func (database *Database) ListCatalogTransferEvents(ctx context.Context, renditionID string) ([]CatalogTransferEvent, error) {
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT id, library_id, scene_id,
		presentation_id, rendition_id, from_blob_id, to_blob_id, reason, occurred_at
		FROM catalog_transfer_events WHERE rendition_id = ? ORDER BY occurred_at, id`), renditionID)
	if err != nil {
		return nil, fmt.Errorf("list catalog transfer events: %w", err)
	}
	defer rows.Close()
	events := make([]CatalogTransferEvent, 0)
	for rows.Next() {
		var event CatalogTransferEvent
		var occurredAt string
		if err := rows.Scan(&event.ID, &event.LibraryID, &event.SceneID, &event.PresentationID,
			&event.RenditionID, &event.FromBlobID, &event.ToBlobID, &event.Reason, &occurredAt); err != nil {
			return nil, fmt.Errorf("scan catalog transfer event: %w", err)
		}
		event.OccurredAt, err = parseTime(occurredAt)
		if err != nil {
			return nil, err
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate catalog transfer events: %w", err)
	}
	return events, nil
}

func (database *Database) ListFileLocationLineageEvents(ctx context.Context, locationID string) ([]FileLocationLineageEvent, error) {
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT id, location_id, from_blob_id,
		to_blob_id, scan_id, observed_at FROM file_location_lineage WHERE location_id = ?
		ORDER BY observed_at, id`), locationID)
	if err != nil {
		return nil, fmt.Errorf("list file location lineage events: %w", err)
	}
	defer rows.Close()
	events := make([]FileLocationLineageEvent, 0)
	for rows.Next() {
		var event FileLocationLineageEvent
		var observedAt string
		if err := rows.Scan(&event.ID, &event.LocationID, &event.FromBlobID, &event.ToBlobID,
			&event.ScanID, &observedAt); err != nil {
			return nil, fmt.Errorf("scan file location lineage event: %w", err)
		}
		event.ObservedAt, err = parseTime(observedAt)
		if err != nil {
			return nil, err
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate file location lineage events: %w", err)
	}
	return events, nil
}

func (database *Database) reconcileCompletedBlob(ctx context.Context, transaction *sql.Tx, libraryID, blobID string,
	refreshManaged bool) error {
	inspection, found, err := database.completedInspection(ctx, transaction, blobID)
	if err != nil || !found {
		return err
	}
	return database.reconcileInspectedBlob(ctx, transaction, inspection, libraryID, refreshManaged)
}

func (database *Database) completedInspection(ctx context.Context, transaction *sql.Tx, blobID string) (InspectionResult, bool, error) {
	var result InspectionResult
	var container, videoCodec, projection, stereoMode, subtitleCodec, hdrFormat sql.NullString
	var audioJSON string
	err := transaction.QueryRowContext(ctx, database.bind(`SELECT blob_id, container, duration_ms,
		video_codec, width, height, audio_streams_json, projection, stereo_mode,
		subtitle_codec, hdr_format, bit_depth
		FROM media_inspections WHERE blob_id = ? AND status = ?`), blobID, InspectionCompleted).Scan(
		&result.BlobID, &container, &result.DurationMS, &videoCodec, &result.Width, &result.Height,
		&audioJSON, &projection, &stereoMode, &subtitleCodec, &hdrFormat, &result.BitDepth)
	if errors.Is(err, sql.ErrNoRows) {
		return InspectionResult{}, false, nil
	}
	if err != nil {
		return InspectionResult{}, false, fmt.Errorf("load completed inspection for reconciliation: %w", err)
	}
	result.Container, result.VideoCodec = container.String, videoCodec.String
	result.Projection, result.StereoMode = projection.String, stereoMode.String
	result.SubtitleCodec, result.HDRFormat = subtitleCodec.String, hdrFormat.String
	if err := decodeAudioStreams(audioJSON, &result.Audio); err != nil {
		return InspectionResult{}, false, err
	}
	return result, true, nil
}

func decodeAudioStreams(value string, destination *[]AudioStream) error {
	if err := json.Unmarshal([]byte(value), destination); err != nil {
		return fmt.Errorf("decode inspected audio streams for reconciliation: %w", err)
	}
	return nil
}

func (database *Database) reconcileInspectedBlob(ctx context.Context, transaction *sql.Tx,
	inspection InspectionResult, onlyLibraryID string, refreshManaged bool) error {
	locations, err := database.catalogLocationsForBlob(ctx, transaction, inspection.BlobID)
	if err != nil {
		return err
	}
	byLibrary := make(map[string][]catalogLocation, len(locations))
	for _, location := range locations {
		if onlyLibraryID != "" && location.LibraryID != onlyLibraryID {
			continue
		}
		byLibrary[location.LibraryID] = append(byLibrary[location.LibraryID], location)
	}
	for _, libraryLocations := range byLibrary {
		location := strongestCatalogLocation(inspection, libraryLocations)
		if isImageCatalogPath(location.RelativePath) {
			if err := database.reconcileCatalogImage(ctx, transaction, inspection, location); err != nil {
				return err
			}
			continue
		}
		if err := database.reconcileLibraryBlob(ctx, transaction, inspection, location, refreshManaged); err != nil {
			return err
		}
		if err := database.reconcileTimedActionsForMediaLocationTx(ctx, transaction, location, time.Now().UTC()); err != nil {
			return err
		}
	}
	return nil
}

func (database *Database) catalogLocationsForBlob(ctx context.Context, transaction *sql.Tx, blobID string) ([]catalogLocation, error) {
	rows, err := transaction.QueryContext(ctx, database.bind(`SELECT fl.library_id, fl.source_id, fl.id, fl.relative_path,
		COALESCE((SELECT lineage.from_blob_id FROM file_location_lineage lineage
			WHERE lineage.location_id = fl.id AND lineage.to_blob_id = fl.blob_id
			ORDER BY lineage.observed_at DESC, lineage.id DESC LIMIT 1), '') FROM file_locations fl
		WHERE fl.blob_id = ? AND fl.available = ? ORDER BY fl.library_id, fl.source_id, fl.relative_path`),
		blobID, true)
	if err != nil {
		return nil, fmt.Errorf("list blob locations for catalog reconciliation: %w", err)
	}
	defer rows.Close()
	locations := make([]catalogLocation, 0)
	for rows.Next() {
		var location catalogLocation
		if err := rows.Scan(&location.LibraryID, &location.SourceID, &location.LocationID, &location.RelativePath, &location.PreviousBlobID); err != nil {
			return nil, fmt.Errorf("scan catalog reconciliation location: %w", err)
		}
		locations = append(locations, location)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate catalog reconciliation locations: %w", err)
	}
	return locations, nil
}

func isImageCatalogPath(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".jpg", ".jpeg", ".png", ".webp", ".gif", ".avif", ".heic", ".heif", ".bmp", ".tif", ".tiff", ".svg":
		return true
	default:
		return false
	}
}

func (database *Database) reconcileImageArchiveTx(ctx context.Context, tx *sql.Tx, file ObservedFile,
	archiveLocationID, archiveBlobID string) error {
	if len(file.ArchiveMembers) == 0 {
		return ErrGalleryInvalid
	}
	if _, err := tx.ExecContext(ctx, database.bind(`UPDATE archive_image_locations SET available=?
		WHERE archive_location_id=?`), false, archiveLocationID); err != nil {
		return fmt.Errorf("mark archive image members unavailable: %w", err)
	}
	items := make([]GalleryItemInput, 0, len(file.ArchiveMembers))
	for _, member := range file.ArchiveMembers {
		memberBlobID, err := database.ensureArchiveMemberBlobTx(ctx, tx, member, file.ObservedAt)
		if err != nil {
			return err
		}
		imageID, err := database.upsertCatalogImageTx(ctx, tx, file.LibraryID, memberBlobID,
			file.RelativePath+"/"+member.RelativePath, 0, 0, file.ObservedAt)
		if err != nil {
			return err
		}
		memberHash := hashLocator(member.RelativePath)
		var locationID string
		err = tx.QueryRowContext(ctx, database.bind(`SELECT id FROM archive_image_locations
			WHERE archive_location_id=? AND member_path_hash=?`), archiveLocationID, memberHash).Scan(&locationID)
		if errors.Is(err, sql.ErrNoRows) {
			locationID, err = newUUID()
			if err == nil {
				_, err = tx.ExecContext(ctx, database.bind(`INSERT INTO archive_image_locations
					(id,library_id,source_id,archive_location_id,archive_blob_id,member_blob_id,image_id,
					member_path,member_path_hash,size_bytes,position,available,observed_at,last_scan_id)
					VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)`), locationID, file.LibraryID, file.SourceID,
					archiveLocationID, archiveBlobID, memberBlobID, imageID, member.RelativePath, memberHash,
					member.Size, member.Position, true, formatTime(file.ObservedAt), file.ScanID)
			}
		} else if err == nil {
			_, err = tx.ExecContext(ctx, database.bind(`UPDATE archive_image_locations SET
				archive_blob_id=?,member_blob_id=?,image_id=?,member_path=?,size_bytes=?,position=?,
				available=?,observed_at=?,last_scan_id=? WHERE id=?`), archiveBlobID, memberBlobID, imageID,
				member.RelativePath, member.Size, member.Position, true, formatTime(file.ObservedAt), file.ScanID,
				locationID)
		}
		if err != nil {
			return fmt.Errorf("persist archive image member: %w", err)
		}
		items = append(items, GalleryItemInput{ImageID: imageID, Position: member.Position})
	}
	identityBytes := sha256.Sum256([]byte(file.SourceID + "\x00" + file.RelativePath))
	identityKey := hex.EncodeToString(identityBytes[:])
	name := strings.TrimSpace(strings.TrimSuffix(filepath.Base(file.RelativePath), filepath.Ext(file.RelativePath)))
	if name == "" {
		name = "Image archive"
	}
	var galleryID string
	err := tx.QueryRowContext(ctx, database.bind(`SELECT id FROM catalog_galleries
		WHERE library_id=? AND identity_namespace='scanner-zip' AND identity_key=?`),
		file.LibraryID, identityKey).Scan(&galleryID)
	if errors.Is(err, sql.ErrNoRows) {
		galleryID, err = newUUIDv7()
		if err == nil {
			_, err = tx.ExecContext(ctx, database.bind(`INSERT INTO catalog_galleries
				(id,library_id,identity_namespace,identity_key,name,description,gallery_kind,origin_digest,
				cover_image_id,created_at,updated_at) VALUES (?,?,?,?,?,?,?,?,?,?,?)`), galleryID,
				file.LibraryID, "scanner-zip", identityKey, name, "", GalleryZIP, file.SHA256,
				items[0].ImageID, formatTime(file.ObservedAt), formatTime(file.ObservedAt))
		}
	} else if err == nil {
		_, err = tx.ExecContext(ctx, database.bind(`UPDATE catalog_galleries SET name=?,origin_digest=?,
			updated_at=? WHERE id=?`), name, file.SHA256,
			formatTime(file.ObservedAt), galleryID)
	}
	if err != nil {
		return fmt.Errorf("reconcile image archive gallery: %w", err)
	}
	if err := database.refreshGalleryContentsTx(ctx, tx, file.LibraryID, galleryID, items); err != nil {
		return err
	}
	return nil
}

func (database *Database) ensureArchiveMemberBlobTx(ctx context.Context, tx *sql.Tx,
	member ObservedArchiveMember, observedAt time.Time) (string, error) {
	candidateID, err := newUUID()
	if err != nil {
		return "", fmt.Errorf("create archive member blob identifier: %w", err)
	}
	statement := `INSERT INTO media_blobs (id,sha256,size_bytes,created_at)
		VALUES (?,?,?,?) ON CONFLICT (sha256) DO NOTHING`
	if _, err := tx.ExecContext(ctx, database.bind(statement), candidateID, member.SHA256, member.Size,
		formatTime(observedAt)); err != nil {
		return "", fmt.Errorf("persist archive member blob: %w", err)
	}
	var blobID string
	var size int64
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT id,size_bytes FROM media_blobs WHERE sha256=?`),
		member.SHA256).Scan(&blobID, &size); err != nil {
		return "", fmt.Errorf("resolve archive member blob: %w", err)
	}
	if size != member.Size {
		return "", errors.New("resolve archive member blob: digest size mismatch")
	}
	return blobID, nil
}

func (database *Database) reconcileCatalogImage(ctx context.Context, tx *sql.Tx, inspection InspectionResult, location catalogLocation) error {
	_, err := database.upsertCatalogImageTx(ctx, tx, location.LibraryID, inspection.BlobID, location.RelativePath,
		inspection.Width, inspection.Height, time.Now().UTC())
	return err
}

func (database *Database) upsertCatalogImageTx(ctx context.Context, tx *sql.Tx, libraryID, blobID, relativePath string,
	width, height int64, now time.Time) (string, error) {
	var blobSHA string
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT sha256 FROM media_blobs WHERE id=?`), blobID).Scan(&blobSHA); err != nil {
		return "", fmt.Errorf("load image blob identity: %w", err)
	}
	title := strings.TrimSpace(strings.TrimSuffix(filepath.Base(relativePath), filepath.Ext(relativePath)))
	if title == "" {
		title = "Untitled image"
	}
	var imageID string
	err := tx.QueryRowContext(ctx, database.bind(`SELECT id FROM catalog_images WHERE library_id=? AND identity_namespace='sha256' AND identity_key=?`),
		libraryID, blobSHA).Scan(&imageID)
	if errors.Is(err, sql.ErrNoRows) {
		imageID, err = newUUIDv7()
		if err != nil {
			return "", fmt.Errorf("create scanned image identity: %w", err)
		}
		_, err = tx.ExecContext(ctx, database.bind(`INSERT INTO catalog_images
			(id,library_id,blob_id,blob_sha256,identity_namespace,identity_key,title,description,captured_at,width,height,created_at,updated_at)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`), imageID, libraryID, blobID, blobSHA, "sha256", blobSHA,
			title, "", nil, width, height, formatTime(now), formatTime(now))
	} else if err == nil {
		_, err = tx.ExecContext(ctx, database.bind(`UPDATE catalog_images SET blob_id=?,blob_sha256=?,
			width=CASE WHEN ?>0 THEN ? ELSE width END,height=CASE WHEN ?>0 THEN ? ELSE height END,updated_at=? WHERE id=?`),
			blobID, blobSHA, width, width, height, height, formatTime(now), imageID)
	}
	if err != nil {
		return "", fmt.Errorf("reconcile scanned image: %w", err)
	}
	return imageID, nil
}

type folderGalleryCandidate struct{ imageID, relativePath string }

func (database *Database) reconcileFolderGalleriesForSourcesTx(ctx context.Context, tx *sql.Tx, libraryID string,
	sourceIDs []string, now time.Time) error {
	if len(sourceIDs) == 0 {
		return nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(sourceIDs)), ",")
	arguments := []any{libraryID}
	for _, sourceID := range sourceIDs {
		arguments = append(arguments, sourceID)
	}
	arguments = append(arguments, true)
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT fl.source_id,ci.id,fl.relative_path FROM catalog_images ci
		JOIN file_locations fl ON fl.blob_id=ci.blob_id AND fl.library_id=ci.library_id
		WHERE ci.library_id=? AND fl.source_id IN (`+placeholders+`) AND fl.available=?
		ORDER BY fl.source_id,fl.relative_path,ci.id`), arguments...)
	if err != nil {
		return fmt.Errorf("list scanned folder gallery candidates: %w", err)
	}
	groups := make(map[string][]folderGalleryCandidate)
	groupSources := make(map[string]string)
	seen := make(map[string]bool)
	for rows.Next() {
		var sourceID string
		var item folderGalleryCandidate
		if err := rows.Scan(&sourceID, &item.imageID, &item.relativePath); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan scanned folder gallery candidate: %w", err)
		}
		directory := filepath.ToSlash(filepath.Dir(item.relativePath))
		if directory == "." {
			directory = ""
		}
		key := sourceID + "\x00" + directory
		identity := key + "\x00" + item.imageID
		if !seen[identity] {
			groups[key] = append(groups[key], item)
			groupSources[key] = sourceID
			seen[identity] = true
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate scanned folder gallery candidates: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close scanned folder gallery candidates: %w", err)
	}
	keys := make([]string, 0, len(groups))
	for key := range groups {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		directory := strings.TrimPrefix(key, groupSources[key]+"\x00")
		if err := database.reconcileFolderGalleryCandidatesTx(ctx, tx, libraryID, groupSources[key], directory,
			groups[key], now); err != nil {
			return err
		}
	}
	staleRows, err := tx.QueryContext(ctx, database.bind(`SELECT gallery_id,source_id,directory_path
		FROM scanner_folder_galleries WHERE source_id IN (`+placeholders+`)`), sourceIDArguments(sourceIDs)...)
	if err != nil {
		return fmt.Errorf("list scanner folder galleries: %w", err)
	}
	staleGalleryIDs := make([]string, 0)
	for staleRows.Next() {
		var galleryID, sourceID, directory string
		if err := staleRows.Scan(&galleryID, &sourceID, &directory); err != nil {
			_ = staleRows.Close()
			return fmt.Errorf("scan scanner folder gallery: %w", err)
		}
		if _, active := groups[sourceID+"\x00"+directory]; !active {
			staleGalleryIDs = append(staleGalleryIDs, galleryID)
		}
	}
	if err := staleRows.Err(); err != nil {
		_ = staleRows.Close()
		return fmt.Errorf("iterate scanner folder galleries: %w", err)
	}
	_ = staleRows.Close()
	for _, galleryID := range staleGalleryIDs {
		if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM catalog_galleries WHERE id=? AND library_id=?
			AND identity_namespace='scanner-folder'`), galleryID, libraryID); err != nil {
			return fmt.Errorf("delete stale scanner folder gallery: %w", err)
		}
	}
	return nil
}

func sourceIDArguments(sourceIDs []string) []any {
	arguments := make([]any, len(sourceIDs))
	for index, sourceID := range sourceIDs {
		arguments[index] = sourceID
	}
	return arguments
}

func (database *Database) reconcileFolderGalleryCandidatesTx(ctx context.Context, tx *sql.Tx, libraryID, sourceID,
	directory string, candidates []folderGalleryCandidate, now time.Time) error {
	if len(candidates) == 0 {
		return nil
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].relativePath == candidates[j].relativePath {
			return candidates[i].imageID < candidates[j].imageID
		}
		return naturalFilenameLess(candidates[i].relativePath, candidates[j].relativePath)
	})
	origin := sha256.Sum256([]byte(sourceID + "\x00" + directory))
	originDigest := hex.EncodeToString(origin[:])
	galleryName := filepath.Base(directory)
	if directory == "" || galleryName == "." {
		galleryName = "Root gallery"
	}
	var galleryID string
	err := tx.QueryRowContext(ctx, database.bind(`SELECT id FROM catalog_galleries WHERE library_id=? AND identity_namespace='scanner-folder' AND identity_key=?`),
		libraryID, originDigest).Scan(&galleryID)
	if errors.Is(err, sql.ErrNoRows) {
		galleryID, err = newUUIDv7()
		if err != nil {
			return fmt.Errorf("create folder gallery identity: %w", err)
		}
		_, err = tx.ExecContext(ctx, database.bind(`INSERT INTO catalog_galleries
			(id,library_id,identity_namespace,identity_key,name,description,gallery_kind,origin_digest,cover_image_id,created_at,updated_at)
			VALUES (?,?,?,?,?,?,?,?,?,?,?)`), galleryID, libraryID, "scanner-folder", originDigest,
			galleryName, "", GalleryFolder, originDigest, candidates[0].imageID, formatTime(now), formatTime(now))
	} else if err == nil {
		_, err = tx.ExecContext(ctx, database.bind(`UPDATE catalog_galleries SET updated_at=? WHERE id=?`),
			formatTime(now), galleryID)
	}
	if err != nil {
		return fmt.Errorf("reconcile folder gallery: %w", err)
	}
	if _, err := tx.ExecContext(ctx, database.bind(`UPDATE catalog_galleries SET provider_content_role=? WHERE id=?`),
		folderGalleryContentRole(candidates), galleryID); err != nil {
		return fmt.Errorf("classify scanned gallery: %w", err)
	}
	if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM scanner_folder_galleries WHERE gallery_id=?`), galleryID); err != nil {
		return fmt.Errorf("clear scanner folder gallery ownership: %w", err)
	}
	if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO scanner_folder_galleries
		(gallery_id,source_id,directory_path) VALUES (?,?,?)`), galleryID, sourceID, directory); err != nil {
		return fmt.Errorf("record scanner folder gallery ownership: %w", err)
	}
	items := make([]GalleryItemInput, len(candidates))
	for index, item := range candidates {
		items[index] = GalleryItemInput{ImageID: item.imageID, Position: int64(index)}
	}
	return database.refreshGalleryContentsTx(ctx, tx, libraryID, galleryID, items)
}

func strongestCatalogLocation(inspection InspectionResult, locations []catalogLocation) catalogLocation {
	selected := locations[0]
	bestPath := selected.RelativePath
	best := inferPresentation(inspection, bestPath)
	for _, location := range locations[1:] {
		if selected.PreviousBlobID == "" && location.PreviousBlobID != "" {
			selected = location
		}
		candidate := inferPresentation(inspection, location.RelativePath)
		if candidate.Confidence > best.Confidence {
			best, bestPath = candidate, location.RelativePath
		}
	}
	selected.EvidencePath = bestPath
	return selected
}

func (database *Database) reconcileLibraryBlob(ctx context.Context, transaction *sql.Tx,
	inspection InspectionResult, location catalogLocation, refreshManaged bool) error {
	var sceneID, presentationID, renditionID string
	var managed bool
	err := transaction.QueryRowContext(ctx, database.bind(`SELECT scene_id, presentation_id, rendition_id, managed
		FROM scanner_renditions WHERE library_id = ? AND blob_id = ?`), location.LibraryID,
		inspection.BlobID).Scan(&sceneID, &presentationID, &renditionID, &managed)
	if err == nil {
		if !managed {
			return nil
		}
		// The scan re-decides nothing itself: it queues the scene on every
		// refresh or rescan of a managed file (the frame, the name, or the
		// probe may have changed), and the drain re-decides the layout.
		if err := database.queueVRReevaluationTx(ctx, transaction, []string{sceneID}); err != nil {
			return err
		}
		if err := database.refreshUntouchedManagedSceneTitle(ctx, transaction, sceneID,
			location.RelativePath, inspection); err != nil {
			return err
		}
		if refreshManaged {
			return database.updateManagedRendition(ctx, transaction, presentationID, renditionID, inspection, false)
		}
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("find scanner rendition: %w", err)
	}

	if location.PreviousBlobID != "" {
		transferred, err := database.transferUnavailableManagedRendition(ctx, transaction, location,
			inspection)
		if err != nil || transferred {
			return err
		}
	}

	err = transaction.QueryRowContext(ctx, database.bind(`SELECT scenes.id, presentations.id, renditions.id
		FROM renditions JOIN presentations ON presentations.id = renditions.presentation_id
		JOIN editions ON editions.id = presentations.edition_id JOIN scenes ON scenes.id = editions.scene_id
		WHERE scenes.library_id = ? AND renditions.blob_id = ? ORDER BY scenes.created_at, renditions.id LIMIT 1`),
		location.LibraryID, inspection.BlobID).Scan(&sceneID, &presentationID, &renditionID)
	if err == nil {
		now := time.Now().UTC()
		if err := database.insertScannerRendition(ctx, transaction, location.LibraryID, inspection.BlobID,
			sceneID, presentationID, renditionID, false, now); err != nil {
			return err
		}
		// The adopted presentation keeps its layout and its evidence: the
		// scanner never writes either for a graph it did not create.
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("find existing canonical rendition: %w", err)
	}
	return database.createScannerGraph(ctx, transaction, location, inspection)
}

func (database *Database) refreshUntouchedManagedSceneTitle(ctx context.Context, transaction *sql.Tx,
	sceneID string, relativePath string, inspection InspectionResult) error {
	title := scannerTitle(relativePath, inspection)
	if _, err := transaction.ExecContext(ctx, database.bind(`UPDATE scenes SET title = ?
		WHERE id = ? AND created_at = updated_at AND title <> ?
		AND NOT EXISTS (SELECT 1 FROM scene_provider_metadata_claims
			WHERE scene_id = ? AND field_name = 'title')`), title, sceneID, title, sceneID); err != nil {
		return fmt.Errorf("refresh untouched managed scene title: %w", err)
	}
	return nil
}

func (database *Database) transferUnavailableManagedRendition(ctx context.Context, transaction *sql.Tx,
	location catalogLocation, inspection InspectionResult) (bool, error) {
	var sceneID, presentationID, renditionID string
	var managed bool
	err := transaction.QueryRowContext(ctx, database.bind(`SELECT scene_id, presentation_id, rendition_id, managed
		FROM scanner_renditions WHERE library_id = ? AND blob_id = ?`), location.LibraryID,
		location.PreviousBlobID).Scan(&sceneID, &presentationID, &renditionID, &managed)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("find previous scanner rendition: %w", err)
	}
	if !managed {
		return false, nil
	}
	var available bool
	if err := transaction.QueryRowContext(ctx, database.bind(`SELECT EXISTS (SELECT 1 FROM file_locations
		WHERE library_id = ? AND blob_id = ? AND available = ?)`), location.LibraryID,
		location.PreviousBlobID, true).Scan(&available); err != nil {
		return false, fmt.Errorf("check previous blob locations: %w", err)
	}
	if available {
		return false, nil
	}
	// New bytes: the scene is queued, and the drain re-decides the layout;
	// the presentation's byte identity no longer matches its evidence's, so
	// an administrator's projection made for the old bytes is dropped.
	if err := database.queueVRReevaluationTx(ctx, transaction, []string{sceneID}); err != nil {
		return false, err
	}
	if err := database.updateManagedRendition(ctx, transaction, presentationID, renditionID, inspection,
		true); err != nil {
		return false, err
	}
	now := time.Now().UTC()
	eventID, err := newUUID()
	if err != nil {
		return false, fmt.Errorf("create catalog transfer event identifier: %w", err)
	}
	if _, err := transaction.ExecContext(ctx, database.bind(`INSERT INTO catalog_transfer_events
		(id, library_id, scene_id, presentation_id, rendition_id, from_blob_id, to_blob_id, reason, occurred_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`), eventID, location.LibraryID, sceneID, presentationID,
		renditionID, location.PreviousBlobID, inspection.BlobID, "single_location_bytes_replaced",
		formatTime(now)); err != nil {
		return false, fmt.Errorf("record catalog transfer event: %w", err)
	}
	if _, err := transaction.ExecContext(ctx, database.bind(`UPDATE renditions SET blob_id = ? WHERE id = ?`),
		inspection.BlobID, renditionID); err != nil {
		return false, fmt.Errorf("transfer rendition blob: %w", err)
	}
	if _, err := transaction.ExecContext(ctx, database.bind(`UPDATE scanner_renditions SET blob_id = ?,
		updated_at = ? WHERE library_id = ? AND blob_id = ?`), inspection.BlobID,
		formatTime(now), location.LibraryID, location.PreviousBlobID); err != nil {
		return false, fmt.Errorf("transfer scanner rendition mapping: %w", err)
	}
	return true, nil
}

func (database *Database) createScannerGraph(ctx context.Context, transaction *sql.Tx, location catalogLocation,
	inspection InspectionResult) error {
	sceneID, err := newUUIDv7()
	if err != nil {
		return fmt.Errorf("create reconciled scene identifier: %w", err)
	}
	editionID, err := newUUID()
	if err != nil {
		return fmt.Errorf("create reconciled edition identifier: %w", err)
	}
	presentationID, err := newUUID()
	if err != nil {
		return fmt.Errorf("create reconciled presentation identifier: %w", err)
	}
	renditionID, err := newUUID()
	if err != nil {
		return fmt.Errorf("create reconciled rendition identifier: %w", err)
	}
	now := time.Now().UTC()
	// A new scene has no tags yet; the tag rule applies when they arrive
	// (sceneTagsChangedTx).
	evidence, err := database.vrEvidenceTx(ctx, transaction, location.LibraryID, "", inspection.BlobID)
	if err != nil {
		return err
	}
	inference := inferPresentationWithEvidence(inspection, location.EvidencePath, evidence)
	title := scannerTitle(location.RelativePath, inspection)
	if _, err := transaction.ExecContext(ctx, database.bind(`INSERT INTO scenes
		(id, library_id, title, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`), sceneID,
		location.LibraryID, title, formatTime(now), formatTime(now)); err != nil {
		return fmt.Errorf("create reconciled scene: %w", err)
	}
	if _, err := transaction.ExecContext(ctx, database.bind(`INSERT INTO editions
		(id, scene_id, position, name, created_at) VALUES (?, ?, 0, ?, ?)`), editionID, sceneID,
		"Original", formatTime(now)); err != nil {
		return fmt.Errorf("create reconciled edition: %w", err)
	}
	if _, err := transaction.ExecContext(ctx, database.bind(`INSERT INTO presentations
		(id, edition_id, position, kind, projection, horizontal_fov, vertical_fov, stereo_layout,
		eye_order, lens_profile, rendering_metadata_json, flat_view_mode, created_at)
		VALUES (?, ?, 0, ?, ?, ?, ?, ?, ?, ?, '{}', ?, ?)`),
		presentationID, editionID, inference.Kind, inference.Projection, inference.HorizontalFOV,
		inference.VerticalFOV, inference.StereoLayout, inference.EyeOrder, inference.LensProfile, inference.FlatViewMode,
		formatTime(now)); err != nil {
		return fmt.Errorf("create reconciled presentation: %w", err)
	}
	if err := database.insertRendition(ctx, transaction, presentationID, renditionID, inspection, inference, 0, now); err != nil {
		return err
	}
	if err := database.insertScannerRendition(ctx, transaction, location.LibraryID, inspection.BlobID,
		sceneID, presentationID, renditionID, true, now); err != nil {
		return err
	}
	if err := database.upsertProjectionEvidence(ctx, transaction, presentationID, inference, now); err != nil {
		return err
	}
	if err := database.recordEvidenceSourceTx(ctx, transaction, presentationID,
		vrDecisionSource(renditionID, inspection.BlobID)); err != nil {
		return err
	}
	preferred, err := database.scannerSourceDefaultsTx(ctx, transaction, location, sceneID)
	if err != nil {
		return fmt.Errorf("apply scanner location defaults: %w", err)
	}
	return database.enrollScannerSceneMetadataDiscoveryTx(ctx, transaction, location.LibraryID, sceneID, preferred, now)
}

// enrollScannerSceneMetadataDiscoveryTx enrolls a newly scanned scene for a
// one-shot search with the preferred provider if eligible. Otherwise use
// the library's normal enabled, outbound discovery providers.
func (database *Database) enrollScannerSceneMetadataDiscoveryTx(ctx context.Context, tx *sql.Tx,
	libraryID, sceneID, preferred string, dueAt time.Time) error {
	discovers, discoveryArguments := metadataCapabilitySQL("p", func(capabilities MetadataProviderCapabilities) bool {
		return capabilities.SceneDiscovery
	})
	arguments := append([]any{libraryID, true, true}, discoveryArguments...)
	arguments = append(arguments, sceneID)
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT p.id FROM metadata_providers p
		WHERE p.library_id=? AND p.enabled=? AND p.outbound_enabled=? AND `+discovers+` AND `+metadataEligibleSQL("p", "?")+`
		ORDER BY p.provider_key,p.id`), arguments...)
	if err != nil {
		return fmt.Errorf("list scanner metadata discovery providers: %w", err)
	}
	providerIDs := make([]string, 0, 3)
	for rows.Next() {
		var providerID string
		if err := rows.Scan(&providerID); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan scanner metadata discovery provider: %w", err)
		}
		providerIDs = append(providerIDs, providerID)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate scanner metadata discovery providers: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close scanner metadata discovery providers: %w", err)
	}
	if preferred != "" {
		for _, id := range providerIDs {
			if id == preferred {
				providerIDs = []string{id}
				break
			}
		}
	}
	for _, providerID := range providerIDs {
		_, err := tx.ExecContext(ctx, database.bind(`INSERT INTO metadata_provider_refresh_targets
			(provider_id,library_id,entity_id,next_refresh_at,updated_at,purpose)
			VALUES (?,?,?,?,?,'discovery') ON CONFLICT (provider_id,entity_id) DO NOTHING`), providerID, libraryID,
			sceneID, formatTime(dueAt), formatTime(dueAt))
		if err != nil {
			return fmt.Errorf("enroll scanner metadata discovery: %w", err)
		}
	}
	return nil
}

func (database *Database) insertRendition(ctx context.Context, transaction *sql.Tx, presentationID,
	renditionID string, inspection InspectionResult, inference inferredPresentation, position int64, now time.Time) error {
	if _, err := transaction.ExecContext(ctx, database.bind(`INSERT INTO renditions
		(id, presentation_id, blob_id, position, label, container, video_codec, audio_codec,
		subtitle_codec, hdr_format, bit_depth, width, height, bitrate, duration_ms, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
		renditionID, presentationID, inspection.BlobID, position, renditionLabel(inspection, inference),
		strings.TrimSpace(inspection.Container), strings.TrimSpace(inspection.VideoCodec), firstAudioCodec(inspection.Audio),
		strings.TrimSpace(inspection.SubtitleCodec), strings.TrimSpace(inspection.HDRFormat), inspection.BitDepth,
		inspection.Width, inspection.Height, inspection.Bitrate, inspection.DurationMS, formatTime(now)); err != nil {
		return fmt.Errorf("create reconciled rendition: %w", err)
	}
	return nil
}

// updateManagedRendition refreshes a managed rendition's technical fields
// (codecs, frame, duration, label) from a new inspection. It never decides
// the presentation's VR layout: the caller queued the scene first, and the
// drain re-decides the layout. The label follows the layout the
// presentation has now.
func (database *Database) updateManagedRendition(ctx context.Context, transaction *sql.Tx, presentationID,
	renditionID string, inspection InspectionResult, forceStale bool) error {
	var layout inferredPresentation
	var currentLabel, currentContainer, currentVideoCodec, currentAudioCodec, currentSubtitleCodec, currentHDRFormat string
	var currentWidth, currentHeight, currentDurationMS, currentBitDepth int64
	if err := transaction.QueryRowContext(ctx, database.bind(`SELECT presentation.kind, presentation.projection,
		rendition.label,rendition.container,
		rendition.video_codec,rendition.audio_codec,rendition.subtitle_codec,rendition.hdr_format,rendition.bit_depth,
		rendition.width,rendition.height,rendition.duration_ms FROM renditions rendition
		JOIN presentations presentation ON presentation.id = rendition.presentation_id
		WHERE rendition.presentation_id=? AND rendition.id=?`), presentationID, renditionID).Scan(&layout.Kind,
		&layout.Projection, &currentLabel, &currentContainer, &currentVideoCodec, &currentAudioCodec,
		&currentSubtitleCodec, &currentHDRFormat, &currentBitDepth, &currentWidth, &currentHeight,
		&currentDurationMS); err != nil {
		return fmt.Errorf("read reconciled rendition before update: %w", err)
	}
	if layout.Kind != "flat" && !flatProjection(layout.Projection) {
		layout.Kind = "vr"
	}
	nextLabel := renditionLabel(inspection, layout)
	nextContainer, nextVideoCodec, nextAudioCodec := strings.TrimSpace(inspection.Container),
		strings.TrimSpace(inspection.VideoCodec), firstAudioCodec(inspection.Audio)
	nextSubtitleCodec, nextHDRFormat := strings.TrimSpace(inspection.SubtitleCodec), strings.TrimSpace(inspection.HDRFormat)
	changed := currentLabel != nextLabel || currentContainer != nextContainer ||
		currentVideoCodec != nextVideoCodec || currentAudioCodec != nextAudioCodec || currentWidth != inspection.Width ||
		currentSubtitleCodec != nextSubtitleCodec || currentHDRFormat != nextHDRFormat || currentBitDepth != inspection.BitDepth ||
		currentHeight != inspection.Height || currentDurationMS != inspection.DurationMS
	if !changed && !forceStale {
		return nil
	}
	if _, err := transaction.ExecContext(ctx, database.bind(`UPDATE renditions SET label = ?, container = ?,
		video_codec = ?, audio_codec = ?, subtitle_codec = ?, hdr_format = ?, bit_depth = ?,
		width = ?, height = ?, bitrate = ?, duration_ms = ? WHERE id = ?`),
		nextLabel, nextContainer, nextVideoCodec, nextAudioCodec, nextSubtitleCodec, nextHDRFormat, inspection.BitDepth,
		inspection.Width, inspection.Height, inspection.Bitrate, inspection.DurationMS,
		renditionID); err != nil {
		return fmt.Errorf("update reconciled rendition: %w", err)
	}
	if err := database.invalidateEditionMarkerTimingsTx(ctx, transaction, renditionID); err != nil {
		return err
	}
	return database.staleRenditionSeekAssetsTx(ctx, transaction, renditionID, time.Now().UTC())
}

func (database *Database) invalidateEditionMarkerTimingsTx(ctx context.Context, transaction *sql.Tx,
	renditionID string) error {
	var editionID string
	if err := transaction.QueryRowContext(ctx, database.bind(`SELECT presentation.edition_id FROM renditions rendition
		JOIN presentations presentation ON presentation.id=rendition.presentation_id WHERE rendition.id=?`), renditionID).
		Scan(&editionID); err != nil {
		return fmt.Errorf("resolve changed rendition edition: %w", err)
	}
	var playableDuration int64
	if err := transaction.QueryRowContext(ctx, database.bind(`SELECT COALESCE(MIN(NULLIF(rendition.duration_ms,0)),0)
		FROM renditions rendition JOIN presentations presentation ON presentation.id=rendition.presentation_id
		WHERE presentation.edition_id=?`), editionID).Scan(&playableDuration); err != nil {
		return fmt.Errorf("read changed edition playable duration: %w", err)
	}
	rows, err := transaction.QueryContext(ctx, database.bind(`SELECT marker_id FROM scene_marker_edition_timings
		WHERE edition_id=? AND (start_ms>=? OR (end_ms IS NOT NULL AND end_ms>?))`), editionID,
		playableDuration, playableDuration)
	if err != nil {
		return fmt.Errorf("list marker timings outside changed edition: %w", err)
	}
	markerIDs := []string{}
	for rows.Next() {
		var markerID string
		if err := rows.Scan(&markerID); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan marker timing outside changed edition: %w", err)
		}
		markerIDs = append(markerIDs, markerID)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate marker timings outside changed edition: %w", err)
	}
	_ = rows.Close()
	for _, markerID := range markerIDs {
		if _, err := transaction.ExecContext(ctx, database.bind(automaticArtworkOnly(`DELETE FROM catalog_artwork_bindings
			WHERE target_kind=? AND target_id=? AND role=?`)), ArtworkTargetMarker, markerID, "marker",
			manualArtworkRecipeVersion); err != nil {
			return fmt.Errorf("invalidate marker artwork outside changed edition: %w", err)
		}
	}
	if _, err := transaction.ExecContext(ctx, database.bind(`DELETE FROM scene_marker_edition_timings
		WHERE edition_id=? AND (start_ms>=? OR (end_ms IS NOT NULL AND end_ms>?))`), editionID,
		playableDuration, playableDuration); err != nil {
		return fmt.Errorf("invalidate marker timings outside changed edition: %w", err)
	}
	return nil
}

func (database *Database) staleRenditionSeekAssetsTx(ctx context.Context, transaction *sql.Tx,
	renditionID string, observedAt time.Time) error {
	rows, err := transaction.QueryContext(ctx, database.bind(`SELECT asset.id,asset.job_id,asset.status
		FROM generated_assets asset JOIN generated_asset_renditions link ON link.asset_id=asset.id
		WHERE link.rendition_id=? AND asset.status IN (?,?,?,?)`), renditionID, GeneratedAssetPending,
		GeneratedAssetRunning, GeneratedAssetReady, GeneratedAssetFailed)
	if err != nil {
		return fmt.Errorf("list seek assets for rendition invalidation: %w", err)
	}
	type activeAsset struct {
		id, status string
		jobID      sql.NullString
	}
	assets := []activeAsset{}
	for rows.Next() {
		var asset activeAsset
		if err := rows.Scan(&asset.id, &asset.jobID, &asset.status); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan seek asset for rendition invalidation: %w", err)
		}
		assets = append(assets, asset)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate seek assets for rendition invalidation: %w", err)
	}
	_ = rows.Close()
	now := formatTime(observedAt)
	for _, asset := range assets {
		if asset.status == string(GeneratedAssetPending) || asset.status == string(GeneratedAssetRunning) {
			if _, err := transaction.ExecContext(ctx, database.bind(`UPDATE generated_asset_attempts SET status=?,
				error_code=?,error_message=?,completed_at=? WHERE asset_id=? AND status=?`), "cancelled",
				"input_changed", "Source media changed during generation.", now, asset.id, GeneratedAssetRunning); err != nil {
				return fmt.Errorf("cancel obsolete seek asset attempt: %w", err)
			}
			if asset.jobID.Valid {
				if _, err := transaction.ExecContext(ctx, database.bind(`UPDATE operational_job_subtasks SET status=?,
				error_code=?,error_message=?,updated_at=? WHERE job_id=? AND status IN (?,?)`), "cancelled",
					"input_changed", "Source media changed during generation.", now, asset.jobID.String, "queued", "running"); err != nil {
					return fmt.Errorf("cancel obsolete seek asset subtask: %w", err)
				}
				if _, _, err := database.cancelJobTx(ctx, transaction, jobCancellation{JobID: asset.jobID.String,
					From:   []JobStatus{JobQueued, JobRunning, JobCancelling},
					Error:  JobError{Code: "input_changed", Message: "Source media changed during generation."},
					Detail: json.RawMessage(`{"reason":"input_changed"}`), At: observedAt}); err != nil {
					return fmt.Errorf("cancel obsolete seek asset job: %w", err)
				}
			}
		}
		if _, err := transaction.ExecContext(ctx, database.bind(`UPDATE generated_assets SET status=?,stale_at=?,
			updated_at=? WHERE id=?`), GeneratedAssetStale, now, now, asset.id); err != nil {
			return fmt.Errorf("stale seek asset after rendition change: %w", err)
		}
	}
	return nil
}

func (database *Database) insertScannerRendition(ctx context.Context, transaction *sql.Tx, libraryID,
	blobID, sceneID, presentationID, renditionID string, managed bool, now time.Time) error {
	statement := `INSERT INTO scanner_renditions (library_id, blob_id, scene_id, presentation_id,
		rendition_id, managed, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (library_id, blob_id) DO NOTHING`
	if _, err := transaction.ExecContext(ctx, database.bind(statement), libraryID, blobID, sceneID,
		presentationID, renditionID, managed, formatTime(now), formatTime(now)); err != nil {
		return fmt.Errorf("map scanner rendition: %w", err)
	}
	return nil
}

func (database *Database) upsertProjectionEvidence(ctx context.Context, transaction *sql.Tx,
	presentationID string, inference inferredPresentation, now time.Time) error {
	value := inference.EvidenceValue
	if value == "" {
		value = inference.Projection
	}
	var existingValue, existingOrigin string
	var existingConfidence float64
	err := transaction.QueryRowContext(ctx, database.bind(`SELECT value, origin, confidence
		FROM projection_evidence WHERE presentation_id = ?`), presentationID).Scan(&existingValue,
		&existingOrigin, &existingConfidence)
	if err == nil && existingValue == value && existingOrigin == inference.EvidenceOrigin &&
		existingConfidence == inference.Confidence {
		return nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("read projection evidence before update: %w", err)
	}
	if err == nil {
		if _, err := transaction.ExecContext(ctx, database.bind(`UPDATE projection_evidence SET value = ?,
			origin = ?, confidence = ?, review_status = 'pending', observed_at = ?, updated_at = ?
			WHERE presentation_id = ?`), value, inference.EvidenceOrigin, inference.Confidence,
			formatTime(now), formatTime(now), presentationID); err != nil {
			return fmt.Errorf("update projection evidence: %w", err)
		}
		return nil
	}
	if _, err := transaction.ExecContext(ctx, database.bind(`INSERT INTO projection_evidence
		(presentation_id, value, origin, confidence, review_status, observed_at, updated_at)
		VALUES (?, ?, ?, ?, 'pending', ?, ?)`), presentationID, value, inference.EvidenceOrigin,
		inference.Confidence, formatTime(now), formatTime(now)); err != nil {
		return fmt.Errorf("store projection evidence: %w", err)
	}
	return nil
}

// repairUnreviewedCanvasPresentation stores a VR canvas that was left flat
// because the frame size was not known, or the canvas rule did not exist,
// when the managed rendition was first written. An ordinary scan does not
// refresh managed renditions, so this is the narrow update: presentation,
// label, and projection evidence. It leaves ffprobe, filename, and reviewed
// evidence alone, and it does not invalidate seek assets. Only a migration
// calls it (repairUnreviewedVRCanvases), while nothing else runs; at run time
// a scan queues the scene instead and the drain decides.
func (database *Database) repairUnreviewedCanvasPresentation(ctx context.Context, transaction *sql.Tx,
	presentationID, renditionID string, inspection InspectionResult, relativePath string, evidence vrEvidence) error {
	var projection, origin, review, label string
	// Lock the presentation and then its evidence, as every projection writer
	// does, so a review or a VR change committed meanwhile is read below and
	// never overwritten.
	if _, err := database.lockProjectionTx(ctx, transaction, presentationID); err != nil {
		return err
	}
	err := transaction.QueryRowContext(ctx, database.bind(`SELECT presentation.projection,
		COALESCE(evidence.origin, ''), COALESCE(evidence.review_status, ''), rendition.label
		FROM presentations presentation
		JOIN renditions rendition ON rendition.presentation_id = presentation.id
		LEFT JOIN projection_evidence evidence ON evidence.presentation_id = presentation.id
		WHERE presentation.id = ? AND rendition.id = ?`), presentationID, renditionID).Scan(
		&projection, &origin, &review, &label)
	if err != nil {
		return fmt.Errorf("read unreviewed canvas presentation: %w", err)
	}
	if canvasEvidenceLocked(origin, review) {
		return nil
	}
	normalized := strings.ToLower(strings.TrimSpace(projection))
	if normalized != "" && normalized != "rectilinear" && normalized != "flat" && normalized != "2d" {
		return nil
	}
	inference := inferPresentationWithEvidence(inspection, relativePath, evidence)
	if inference.Kind != "vr" {
		return nil
	}
	if _, err := transaction.ExecContext(ctx, database.bind(`UPDATE presentations SET kind = ?, projection = ?,
		horizontal_fov = ?, vertical_fov = ?, stereo_layout = ?, eye_order = ?, flat_view_mode = ?, lens_profile = ?
		WHERE id = ?`),
		inference.Kind, inference.Projection, inference.HorizontalFOV, inference.VerticalFOV,
		inference.StereoLayout, inference.EyeOrder, inference.FlatViewMode, inference.LensProfile, presentationID); err != nil {
		return fmt.Errorf("repair unreviewed canvas presentation: %w", err)
	}
	nextLabel := renditionLabel(inspection, inference)
	if nextLabel != label {
		if _, err := transaction.ExecContext(ctx, database.bind(`UPDATE renditions SET label = ? WHERE id = ?`),
			nextLabel, renditionID); err != nil {
			return fmt.Errorf("repair unreviewed canvas label: %w", err)
		}
	}
	return database.upsertProjectionEvidence(ctx, transaction, presentationID, inference, time.Now().UTC())
}

func canvasEvidenceLocked(origin, review string) bool {
	switch review {
	case "accepted", "rejected":
		return true
	}
	switch origin {
	case "ffprobe", "ffprobe_unknown", "ffprobe_filename", "dimensions", "filename":
		return true
	default:
		return false
	}
}

// repairUnreviewedVRCanvases stores the same classification for canvases that
// were scanned before the rule existed and will not be refreshed in place.
func (database *Database) repairUnreviewedVRCanvases(ctx context.Context, transaction *sql.Tx) error {
	rows, err := transaction.QueryContext(ctx, database.bind(`SELECT presentation.id, rendition.id,
		rendition.width, rendition.height, COALESCE(rendition.duration_ms, 0),
		COALESCE(inspection.projection, ''), COALESCE(inspection.stereo_mode, ''),
		COALESCE(fl.relative_path, '')
		FROM presentations presentation
		JOIN renditions rendition ON rendition.presentation_id = presentation.id
		LEFT JOIN projection_evidence evidence ON evidence.presentation_id = presentation.id
		LEFT JOIN media_inspections inspection ON inspection.blob_id = rendition.blob_id AND inspection.status = ?
		LEFT JOIN file_locations fl ON fl.blob_id = rendition.blob_id AND fl.available = ?
		WHERE LOWER(presentation.projection) IN ('', 'flat', 'rectilinear', '2d')
			AND rendition.width >= 2880 AND rendition.height >= 1440
			AND rendition.width * 50 BETWEEN rendition.height * 99 AND rendition.height * 101
			AND (evidence.presentation_id IS NULL OR (
				evidence.review_status NOT IN ('accepted', 'rejected')
				AND evidence.origin NOT IN ('ffprobe', 'ffprobe_unknown', 'ffprobe_filename', 'dimensions', 'filename')))`),
		InspectionCompleted, true)
	if err != nil {
		return fmt.Errorf("list unreviewed VR canvases: %w", err)
	}
	type canvasRow struct {
		presentationID, renditionID, projection, stereo, path string
		width, height, duration                               int64
	}
	pending := map[string]canvasRow{}
	confidence := map[string]float64{}
	for rows.Next() {
		var row canvasRow
		if err := rows.Scan(&row.presentationID, &row.renditionID, &row.width, &row.height, &row.duration,
			&row.projection, &row.stereo, &row.path); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan unreviewed VR canvas: %w", err)
		}
		inference := inferPresentation(InspectionResult{Width: row.width, Height: row.height, DurationMS: row.duration,
			Projection: row.projection, StereoMode: row.stereo}, row.path)
		if inference.Kind != "vr" {
			continue
		}
		if current, ok := confidence[row.renditionID]; ok && inference.Confidence <= current {
			continue
		}
		confidence[row.renditionID] = inference.Confidence
		pending[row.renditionID] = row
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate unreviewed VR canvases: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close unreviewed VR canvases: %w", err)
	}
	for _, row := range pending {
		if err := database.repairUnreviewedCanvasPresentation(ctx, transaction, row.presentationID, row.renditionID,
			InspectionResult{Width: row.width, Height: row.height, DurationMS: row.duration,
				Projection: row.projection, StereoMode: row.stereo}, row.path, vrEvidence{}); err != nil {
			return err
		}
	}
	return nil
}

// repairDimensionOnlyPresentations revisits the old 2:1 inference. It changes
// only unreviewed, dimension-derived VR presentations; explicit probe,
// filename, and human decisions remain authoritative.
func (database *Database) repairDimensionOnlyPresentations(ctx context.Context, transaction *sql.Tx) error {
	rows, err := transaction.QueryContext(ctx, database.bind(`SELECT presentation.id, rendition.id,
		rendition.width, rendition.height, COALESCE(rendition.duration_ms, 0),
		COALESCE(inspection.projection, ''), COALESCE(inspection.stereo_mode, ''),
		COALESCE(location.relative_path, '')
		FROM presentations presentation
		JOIN projection_evidence evidence ON evidence.presentation_id = presentation.id
		JOIN renditions rendition ON rendition.presentation_id = presentation.id
		LEFT JOIN media_inspections inspection ON inspection.blob_id = rendition.blob_id AND inspection.status = ?
		LEFT JOIN file_locations location ON location.blob_id = rendition.blob_id AND location.available = ?
		WHERE presentation.kind = 'vr' AND evidence.origin = 'dimensions'
			AND evidence.review_status NOT IN ('accepted', 'rejected')`), InspectionCompleted, true)
	if err != nil {
		return fmt.Errorf("list dimension-only presentations: %w", err)
	}
	type repair struct {
		presentationID, renditionID string
		inspection                  InspectionResult
		inference                   inferredPresentation
	}
	type repairGroup struct {
		best       repair
		renditions map[string]InspectionResult
	}
	pending := map[string]*repairGroup{}
	for rows.Next() {
		var item repair
		var path string
		if err := rows.Scan(&item.presentationID, &item.renditionID,
			&item.inspection.Width, &item.inspection.Height, &item.inspection.DurationMS,
			&item.inspection.Projection, &item.inspection.StereoMode, &path); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan dimension-only presentation: %w", err)
		}
		item.inference = inferPresentation(item.inspection, path)
		group := pending[item.presentationID]
		if group == nil {
			group = &repairGroup{best: item, renditions: map[string]InspectionResult{}}
			pending[item.presentationID] = group
		} else if item.inference.Confidence > group.best.inference.Confidence {
			group.best = item
		}
		group.renditions[item.renditionID] = item.inspection
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate dimension-only presentations: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close dimension-only presentations: %w", err)
	}
	for presentationID, group := range pending {
		inference := group.best.inference
		if _, err := transaction.ExecContext(ctx, database.bind(`UPDATE presentations SET kind = ?, projection = ?,
			horizontal_fov = ?, vertical_fov = ?, stereo_layout = ?, eye_order = ?, flat_view_mode = ? WHERE id = ?`),
			inference.Kind, inference.Projection, inference.HorizontalFOV, inference.VerticalFOV,
			inference.StereoLayout, inference.EyeOrder, inference.FlatViewMode, presentationID); err != nil {
			return fmt.Errorf("repair dimension-only presentation: %w", err)
		}
		for renditionID, inspection := range group.renditions {
			if _, err := transaction.ExecContext(ctx, database.bind(`UPDATE renditions SET label = ? WHERE id = ?`),
				renditionLabel(inspection, inference), renditionID); err != nil {
				return fmt.Errorf("repair dimension-only rendition label: %w", err)
			}
		}
		if err := database.upsertProjectionEvidence(ctx, transaction, presentationID, inference, time.Now().UTC()); err != nil {
			return err
		}
	}
	return nil
}

func inferPresentation(inspection InspectionResult, relativePath string) inferredPresentation {
	return inferPresentationWithEvidence(inspection, relativePath, vrEvidence{})
}

// inferPresentationWithEvidence classifies one rendition's presentation. In
// order: probed spherical metadata; an explicit VR filename (see
// filenameparser.DetectVR); then, only when neither says anything, the
// scene's VR tag or the source's VR library setting, or a stereo word,
// together with a VR-shaped frame (see vrEvidenceLayout). A 2:1 frame alone
// is never VR.
func inferPresentationWithEvidence(inspection InspectionResult, relativePath string, evidence vrEvidence) inferredPresentation {
	rawProjection := strings.ToLower(strings.TrimSpace(inspection.Projection))
	fileName := strings.ToLower(filepath.Base(relativePath))
	// Filename words match whole tokens (filenameparser.DetectVR), so
	// vr1800 or vr3600 never becomes explicit VR evidence.
	hint := filenameparser.DetectVR(relativePath)
	filename180 := hint.Explicit && hint.Projection == "equirectangular_180"
	projection, origin, confidence := "rectilinear", "technical_default", 0.3
	evidenceValue := projection
	lens := ""
	var fieldOfView [2]float64
	switch {
	case containsAny(rawProjection, "rectilinear", "flat", "2d"):
		projection, origin, confidence, evidenceValue = "rectilinear", "ffprobe", 0.98, rawProjection
	case strings.Contains(rawProjection, "cube"):
		projection, origin, confidence, evidenceValue = "cubemap_360", "ffprobe", 0.95, rawProjection
	case strings.Contains(rawProjection, "180"):
		projection, origin, confidence = "equirectangular_180", "ffprobe", 0.95
		evidenceValue = rawProjection
	case strings.Contains(rawProjection, "equirectangular") && filename180:
		projection, origin, confidence = "equirectangular_180", "ffprobe_filename", 0.85
		evidenceValue = projection
	case containsAny(rawProjection, "equirectangular", "360", "spherical"):
		projection, origin, confidence = "equirectangular_360", "ffprobe", 0.9
		evidenceValue = rawProjection
	case rawProjection != "":
		projection, origin, confidence, evidenceValue = "rectilinear", "ffprobe_unknown", 0.2, rawProjection
	case hint.LensProfile != "":
		// A capture lens is the most specific name: fisheye at the lens's
		// field of view, with the lens kept as the lens profile.
		projection, origin, confidence = hint.Projection, "filename", 0.6
		evidenceValue, lens = projection, hint.LensProfile
		fieldOfView = [2]float64{hint.HorizontalFOV, hint.VerticalFOV}
	case hint.Explicit:
		projection, origin, confidence = hint.Projection, "filename", 0.55
		evidenceValue = projection
		if strings.HasPrefix(projection, "fisheye") {
			fieldOfView = [2]float64{hint.HorizontalFOV, hint.VerticalFOV}
		}
	}
	stereo := normalizeStereoMode(inspection.StereoMode, fileName, hint)
	// A mono VR180 frame is square. A 2:1 frame labeled VR180 (or fisheye)
	// is the two eyes packed side by side, even when the filename never says
	// SBS.
	if (projection == "equirectangular_180" || strings.HasPrefix(projection, "fisheye")) && stereo == "mono" &&
		hint.StereoLayout != "mono" {
		if _, canvas := vrCanvasProjection(inspection.Width, inspection.Height, "mono"); canvas {
			stereo = "side_by_side"
		}
	}
	// A 2:1 canvas can also be an ordinary wide video. Dimensions alone do
	// not supply projection evidence; retain the flat default until a probe,
	// filename, tag, VR library, or review supplies a VR signal.
	if origin == "technical_default" {
		if layout, ok := vrEvidenceLayout(inspection, hint, evidence); ok {
			projection, stereo, origin, confidence = layout.projection, layout.stereo, layout.origin, layout.confidence
			evidenceValue = layout.value
		}
	}
	result := inferredPresentation{Kind: "flat", Projection: projection, StereoLayout: "mono",
		EyeOrder: "not_applicable", FlatViewMode: "native", EvidenceOrigin: origin,
		EvidenceValue: evidenceValue, Confidence: confidence}
	if projection != "rectilinear" {
		result.Kind, result.StereoLayout, result.EyeOrder, result.FlatViewMode = "vr", stereo, "unspecified", "viewport"
		result.HorizontalFOV, result.VerticalFOV = 360, 180
		if projection == "equirectangular_180" {
			result.HorizontalFOV = 180
		}
		if fieldOfView[0] > 0 {
			result.HorizontalFOV, result.VerticalFOV = fieldOfView[0], fieldOfView[1]
		}
		result.LensProfile = lens
		if result.StereoLayout != "mono" && hint.EyeOrder == "right_first" {
			result.EyeOrder = "right_first"
		}
	}
	return result
}

// isLegacyOculus180Filename recognizes the legacy Oculus convention, "oculus"
// then "180" as adjacent whole tokens: a side-by-side VR180 file.
func isLegacyOculus180Filename(fileName string) bool {
	tokens := strings.FieldsFunc(fileName, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	for i := 1; i < len(tokens); i++ {
		if tokens[i-1] == "oculus" && tokens[i] == "180" {
			return true
		}
	}
	return false
}

// normalizeStereoMode reads the packing: probed stereo metadata first, then a
// whole-token stereo word in the filename, then the legacy Oculus convention.
func normalizeStereoMode(raw, fileName string, hint filenameparser.VRHint) string {
	value := strings.ToLower(strings.TrimSpace(raw))
	switch {
	case value == "mono":
		return "mono"
	case containsAny(value, "left_right", "side_by_side", "sbs"):
		return "side_by_side"
	case containsAny(value, "top_bottom", "over_under", "tb"):
		return "top_bottom"
	case value != "":
		return "mono"
	case hint.StereoLayout == "side_by_side" || hint.StereoLayout == "top_bottom":
		return hint.StereoLayout
	case isLegacyOculus180Filename(fileName):
		return "side_by_side"
	default:
		return "mono"
	}
}

var (
	// Some VR releases put a catalog number and a dotted date before the title.
	scanNumberDate = regexp.MustCompile(`^[0-9]{2,7}-([0-9]{4}\.[0-9]{2}\.[0-9]{2})-(.+)$`)
	// Require a paired field of view and stereo layout. A bare number or a
	// hyphen in a regular film title is not a technical suffix.
	scanVRSuffix = regexp.MustCompile(`(?i)(?:[_-][0-9]{5,7})?(?:[_-]([3-9]k|[0-9]{3,4}p|h26[45]))?[_-](?:(?:180_)?(?:180x180|180|360)[_-](?:3dh|3dv|lr|sbs)|(?:lr|sbs)[_-](?:180|360))(?:_lr)?(?:[ _]oculus)?$`)
)

// Use the same display name before and after verification. These hints are
// never evidence for playback layout, media identity or metadata matching.
func scannerName(relativePath string, inspection InspectionResult) filenameparser.Result {
	base := filepath.Base(relativePath)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	var date, resolution string
	if match := scanNumberDate.FindStringSubmatch(stem); match != nil {
		if d, err := time.Parse("2006.01.02", match[1]); err == nil {
			date = d.Format("2006-01-02")
			stem = match[2]
		}
	}
	if match := scanVRSuffix.FindStringSubmatch(stem); match != nil && len(match[0]) < len(stem) {
		stem = strings.TrimSuffix(stem, match[0])
		if !strings.Contains(stem, " ") && strings.Count(stem, "-") >= 2 {
			stem = strings.ReplaceAll(stem, "-", " ")
		}
		if strings.HasSuffix(strings.ToLower(match[1]), "k") {
			resolution = strings.ToUpper(match[1])
		} else if strings.HasSuffix(strings.ToLower(match[1]), "p") {
			resolution = strings.ToLower(match[1])
		}
	}
	parsed := filenameparser.Parse(filenameparser.Input{RelativePath: stem + ext, DurationMS: inspection.DurationMS, Width: inspection.Width, Height: inspection.Height})
	if parsed.Title == "" {
		parsed.Title = "Untitled media"
	}
	if date != "" {
		parsed.Date = date
	}
	if resolution != "" {
		parsed.Technical.Resolution = resolution
	}
	return parsed
}

func scannerTitle(relativePath string, inspection InspectionResult) string {
	return scannerName(relativePath, inspection).Title
}

func renditionLabel(inspection InspectionResult, inference inferredPresentation) string {
	if inference.Kind == "vr" || inference.Kind == "vr180" || inference.Kind == "vr360" {
		if inference.Projection == "equirectangular_180" {
			return "VR 180"
		}
		return "VR " + vrCanvasLabel(inspection.Width, inspection.Height)
	}
	return flatResolutionLabel(inspection.Width, inspection.Height)
}

func flatResolutionLabel(width, height int64) string {
	switch {
	case width >= 7680:
		return "8K"
	case width >= 3840:
		return "4K"
	case width >= 1920:
		return "1080p"
	case height > 0:
		return fmt.Sprintf("%dp", height)
	default:
		return "Media"
	}
}

// vrCanvasProjection recognizes a full-frame 2:1 canvas. Broadcast 16:9
// (1280×720, 1920×1080, 2560×1440, 3840×2160, 5120×2880, 7680×4320) is about
// 1.78:1. This shape helper only resolves packing after independent VR evidence;
// it must not classify a video as VR on its own.
func vrCanvasProjection(width, height int64, stereo string) (string, bool) {
	if width < 2880 || height < 1440 {
		return "", false
	}
	ratio := float64(width) / float64(height)
	if ratio < 1.98 || ratio > 2.02 {
		return "", false
	}
	if stereo == "side_by_side" || stereo == "top_bottom" {
		return "equirectangular_180", true
	}
	return "equirectangular_360", true
}

func vrCanvasLabel(width, height int64) string {
	switch {
	case width >= 7600:
		return "8K"
	case width >= 7000:
		return "7K"
	case width >= 5600:
		return "6K"
	case width >= 5000:
		return "5K"
	case width >= 3800:
		return "4K"
	case height > 0:
		return fmt.Sprintf("%dp", height)
	default:
		return "Media"
	}
}

func derivedBitrate(stored, sizeBytes, durationMS int64) int64 {
	if stored > 0 || sizeBytes <= 0 || durationMS <= 0 {
		return stored
	}
	return sizeBytes * 8 * 1000 / durationMS
}

func applyObservedPresentation(presentation *Presentation, rendition *Rendition, sizeBytes int64) {
	// Older scanner rows leave eye order unspecified. Publish a concrete order
	// consistent with their already-authoritative eye regions for strict clients.
	if presentation.EyeOrder == "unspecified" {
		switch presentation.StereoLayout {
		case "mono":
			presentation.EyeOrder = "not_applicable"
		case "side_by_side":
			presentation.EyeOrder = "left_first"
			if presentation.Rendering.LeftEyeRegion.U > presentation.Rendering.RightEyeRegion.U {
				presentation.EyeOrder = "right_first"
			}
		case "top_bottom":
			presentation.EyeOrder = "left_first"
			if presentation.Rendering.LeftEyeRegion.V > presentation.Rendering.RightEyeRegion.V {
				presentation.EyeOrder = "right_first"
			}
		}
	}
	rendition.Bitrate = derivedBitrate(rendition.Bitrate, sizeBytes, rendition.DurationMS)
}

func firstAudioCodec(audio []AudioStream) string {
	if len(audio) == 0 {
		return ""
	}
	return strings.TrimSpace(audio[0].Codec)
}

func containsAny(value string, candidates ...string) bool {
	for _, candidate := range candidates {
		if strings.Contains(value, candidate) {
			return true
		}
	}
	return false
}

func truncateRunes(value string, maximum int) string {
	if utf8.RuneCountInString(value) <= maximum {
		return value
	}
	runes := []rune(value)
	return string(runes[:maximum])
}
