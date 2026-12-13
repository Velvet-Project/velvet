package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/assetstore"
)

type ProviderGalleryFile struct {
	Width, Height                                         int64
	ExternalID, RelativePath, SHA256, Rights, Attribution string
	Size                                                  int64
	CapturedAt                                            *time.Time
}

type ProviderGalleryImport struct {
	// ManualPull permits a one-off performer import with automatic pulling off.
	// It does not override a saved rejection or supply identity approval.
	ManualPull bool
	// FilmID names the originating local film for TMDB cast and company artwork.
	FilmID                                             string
	ProviderID, PerformerEntityID, PerformerExternalID string
	EntityKind, EntityID, EntityExternalID             string
	GalleryExternalID, SceneExternalID, Title          string
	RunID                                              string
	RelatedPerformerExternalIDs                        []string
	SourceRoot                                         string
	Files                                              []ProviderGalleryFile
	ObservedAt                                         time.Time
}

func (database *Database) ImportProviderGallery(ctx context.Context, params ProviderGalleryImport) (CatalogGallery, error) {
	entityKind := CatalogEntityKind(params.EntityKind)
	if entityKind == "" {
		entityKind = CatalogEntityPerformer
	}
	entityID, externalID := strings.TrimSpace(params.EntityID), strings.TrimSpace(params.EntityExternalID)
	if entityID == "" {
		entityID = strings.TrimSpace(params.PerformerEntityID)
	}
	if externalID == "" {
		externalID = strings.TrimSpace(params.PerformerExternalID)
	}
	params.PerformerEntityID, params.PerformerExternalID = entityID, externalID
	if strings.TrimSpace(params.ProviderID) == "" || strings.TrimSpace(params.PerformerEntityID) == "" ||
		strings.TrimSpace(params.PerformerExternalID) == "" || strings.TrimSpace(params.GalleryExternalID) == "" ||
		strings.TrimSpace(params.Title) == "" || len(params.Title) > 160 || (!safeAbsoluteProviderRoot(params.SourceRoot) && !assetstore.IsRemoteSource(params.SourceRoot)) ||
		len(params.Files) == 0 || len(params.Files) > 200 ||
		params.ObservedAt.IsZero() || (entityKind != CatalogEntityPerformer && entityKind != CatalogEntityStudio && entityKind != CatalogEntityKind("scene")) ||
		(entityKind == CatalogEntityStudio && len(params.RelatedPerformerExternalIDs) != 0) {
		return CatalogGallery{}, ErrMetadataClaimInvalid
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return CatalogGallery{}, fmt.Errorf("begin provider gallery import: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	provider, err := database.scanMetadataProvider(tx.QueryRowContext(ctx, database.bind(`SELECT id, library_id,
		provider_key, name, provider_version, endpoint, secret_reference, allowed_fields_json, enabled,
		outbound_enabled, include_drafts, include_fingerprints, timeout_ms, max_retries, max_result_bytes,
		created_at, updated_at, adapter_kind, content_profile, request_budget, auto_gallery_pull, refresh_interval_hours,
		terms_accepted_at, image_hosts_json, plugin_id, approved_hosts_json, refresh_policy, hold_until, connection_settings_json FROM metadata_providers WHERE id = ?`), params.ProviderID))
	if err != nil {
		return CatalogGallery{}, err
	}
	target := CatalogEntity{ID: params.PerformerEntityID, Kind: entityKind}
	if entityKind == CatalogEntityKind("scene") {
		if err := tx.QueryRowContext(ctx, database.bind(`SELECT library_id FROM scenes WHERE id=?`),
			params.PerformerEntityID).Scan(&target.LibraryID); errors.Is(err, sql.ErrNoRows) {
			return CatalogGallery{}, ErrSceneNotFound
		} else if err != nil {
			return CatalogGallery{}, fmt.Errorf("find provider gallery scene: %w", err)
		}
	} else {
		target, err = database.getCatalogEntityTx(ctx, tx, params.PerformerEntityID)
		if err != nil {
			return CatalogGallery{}, err
		}
	}
	if !provider.Enabled || !provider.OutboundEnabled || (!provider.AutoGalleryPull && !(params.ManualPull && entityKind == CatalogEntityPerformer)) ||
		!provider.ImportsProviderGalleries() ||
		target.LibraryID != provider.LibraryID || target.Kind != entityKind ||
		(entityKind != CatalogEntityPerformer && provider.claimAdapter() != MetadataProviderAdapterStashBox &&
			provider.claimAdapter() != MetadataProviderAdapterTMDB) {
		return CatalogGallery{}, ErrMetadataProviderInvalid
	}
	if provider.claimAdapter() == MetadataProviderAdapterTMDB {
		if err := database.authorizeTMDBArtworkTx(ctx, tx, provider, target, externalID, params); err != nil {
			return CatalogGallery{}, err
		}
	} else if err := database.authorizeProviderGalleryTx(ctx, tx, provider, target, externalID, params.ManualPull); err != nil {
		return CatalogGallery{}, err
	}
	sourceID, err := database.ensureProviderImageSourceTx(ctx, tx, provider, params.SourceRoot)
	if err != nil {
		return CatalogGallery{}, err
	}
	now := time.Now().UTC()
	relatedPerformers := []resolvedProviderEntity{}
	if entityKind != CatalogEntityKind("scene") {
		relatedPerformers, err = database.resolveProviderGalleryPerformersTx(ctx, tx, provider, target, entityKind, params.RelatedPerformerExternalIDs)
		if err != nil {
			return CatalogGallery{}, err
		}
	}
	// A studio's image set is its logo, its artwork, never a gallery,
	// and a stash-box performer's is the performer's portraits:
	// their images are stored and returned as the items of a
	// gallery that is not recorded, with no ID. A performer's photo set stays
	// a gallery.
	studioArtwork := entityKind == CatalogEntityStudio
	portraitSet := entityKind == CatalogEntityPerformer && provider.Capabilities().PortraitArtwork &&
		providerGalleryContentRole(provider, params.GalleryExternalID) == GalleryContentArtwork
	artworkOnly := studioArtwork || portraitSet
	// A portrait set's membership is its images' evidence; the images it
	// held before this import are read before the import records its own.
	previousPortraits := []string{}
	if portraitSet {
		previousPortraits, err = database.portraitSetImageIDsTx(ctx, tx, provider, target.ID, params.GalleryExternalID)
		if err != nil {
			return CatalogGallery{}, err
		}
	}
	items := make([]GalleryItemInput, 0, len(params.Files))
	activePaths := make(map[string]struct{}, len(params.Files))
	for index, file := range params.Files {
		if !lowerHexDigest(file.SHA256) || file.Size < 1 || strings.TrimSpace(file.ExternalID) == "" ||
			len(file.ExternalID) > 191 || !safeRelativeProviderPath(file.RelativePath) || strings.TrimSpace(file.Rights) == "" ||
			file.Width < 0 || file.Height < 0 || file.Width > 65535 || file.Height > 65535 {
			return CatalogGallery{}, ErrMetadataClaimInvalid
		}
		activePaths[file.RelativePath] = struct{}{}
		blobID, err := database.ensureProviderBlobTx(ctx, tx, file, params.ObservedAt)
		if err != nil {
			return CatalogGallery{}, err
		}
		if err := database.upsertProviderLocationTx(ctx, tx, provider.LibraryID, sourceID, blobID, file, params.ObservedAt); err != nil {
			return CatalogGallery{}, err
		}
		imageID, err := database.upsertProviderImageTx(ctx, tx, provider, relatedPerformers, file, blobID, params,
			portraitSet, now)
		if err != nil {
			return CatalogGallery{}, err
		}
		items = append(items, GalleryItemInput{ImageID: imageID, Position: int64(index)})
	}
	escapedPrefix := filepath.ToSlash(filepath.Join(params.PerformerEntityID,
		providerStorageSegment(params.GalleryExternalID))) + "/"
	retained := []retainedGalleryItem{}
	if provider.claimAdapter() == MetadataProviderAdapterTMDB {
		retained, err = database.retainedTMDBArtworkTx(ctx, tx, provider, target, params, sourceID, escapedPrefix)
	} else if !artworkOnly {
		retained, err = database.legacyBabepediaItemsTx(ctx, tx, provider, sourceID, params.GalleryExternalID)
	} else if portraitSet {
		retained, err = database.legacyBabepediaPortraitsTx(ctx, tx, provider, sourceID, previousPortraits)
	}
	if err != nil {
		return CatalogGallery{}, err
	}
	listed := make(map[string]struct{}, len(items))
	for _, item := range items {
		listed[item.ImageID] = struct{}{}
	}
	for _, item := range retained {
		activePaths[item.path] = struct{}{}
		if _, duplicate := listed[item.imageID]; !duplicate {
			listed[item.imageID] = struct{}{}
			items = append(items, GalleryItemInput{ImageID: item.imageID, Position: int64(len(items))})
		}
	}
	if err := database.staleRemovedProviderLocationsTx(ctx, tx, sourceID, escapedPrefix, activePaths, now); err != nil {
		return CatalogGallery{}, err
	}
	galleryID := ""
	if artworkOnly {
		// One an earlier version recorded goes now, if the migration left it.
		remove := database.removeStudioProviderGalleriesTx
		if portraitSet {
			remove = database.removePerformerPortraitGalleriesTx
		}
		if _, err := remove(ctx, tx, ` AND g.library_id=? AND g.identity_namespace=? AND g.identity_key=?`,
			provider.LibraryID, provider.Key+":gallery", params.GalleryExternalID); err != nil {
			return CatalogGallery{}, err
		}
	}
	if portraitSet {
		// An image the set no longer lists leaves it; another set that holds
		// it keeps it.
		for _, imageID := range previousPortraits {
			if _, current := listed[imageID]; !current {
				if err := database.rewritePortraitImageEvidenceTx(ctx, tx, provider, imageID,
					params.GalleryExternalID, nil, now); err != nil {
					return CatalogGallery{}, err
				}
			}
		}
	}
	if !artworkOnly {
		galleryID, err = database.upsertProviderGalleryTx(ctx, tx, provider, relatedPerformers, params, items, now)
		if err != nil {
			return CatalogGallery{}, err
		}
		if err := database.insertMetadataProviderEvent(ctx, tx, MetadataProviderEvent{ID: providerGalleryEventID(params.RunID, galleryID), ProviderID: provider.ID,
			LibraryID: provider.LibraryID, Action: "gallery_imported", Actor: "system", EntityID: target.ID,
			DetailJSON: mustMetadataJSON(map[string]any{"galleryId": galleryID, "imageCount": len(items)}), OccurredAt: now}); err != nil {
			return CatalogGallery{}, err
		}
		if err := database.enqueueCatalogChangedTx(ctx, tx, "catalog.galleries", json.RawMessage(`{"operation":"provider_import"}`)); err != nil {
			return CatalogGallery{}, err
		}
	}
	imageIDs := make([]string, 0, len(items))
	for _, item := range items {
		imageIDs = append(imageIDs, item.ImageID)
	}
	if err := database.enqueueCatalogImageChangedTx(ctx, tx, provider.LibraryID, "provider_import", imageIDs); err != nil {
		return CatalogGallery{}, err
	}
	// TMDB portraits and logos refresh only through the film, never by a
	// direct provider request for the credited entity.
	if provider.claimAdapter() != MetadataProviderAdapterTMDB || entityKind == "scene" {
		if err := upsertMetadataRefreshTargetTx(ctx, tx, database, provider.ID, provider.LibraryID,
			params.PerformerEntityID, now.Add(time.Duration(provider.RefreshIntervalHours)*time.Hour)); err != nil {
			return CatalogGallery{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return CatalogGallery{}, fmt.Errorf("commit provider gallery import: %w", err)
	}
	if artworkOnly {
		images, err := database.loadCatalogImages(ctx, provider.LibraryID, imageIDs)
		if err != nil {
			return CatalogGallery{}, err
		}
		artwork := CatalogGallery{LibraryID: provider.LibraryID, Name: params.Title,
			ItemCount: int64(len(images)), Items: make([]GalleryItem, len(images))}
		for index, image := range images {
			artwork.Items[index] = GalleryItem{Image: image, Position: int64(index)}
		}
		return artwork, nil
	}
	return database.GetCatalogGallery(ctx, provider.LibraryID, galleryID)
}

// authorizeProviderGalleryTx rechecks the exact identity at persistence: queued
// work and a manual-pull flag carry no lasting approval. Rejections win over
// links; otherwise scenes, available matches and current links may import.
// Lock an existing candidate before gallery/refresh writes, in the same order
// as review and alias writers, so a later rejection removes refresh enrollment.
func (database *Database) authorizeProviderGalleryTx(ctx context.Context, tx *sql.Tx, provider MetadataProvider,
	target CatalogEntity, externalID string, manual bool) error {
	decision, err := database.metadataMatchDecision(ctx, tx, provider.ID, target.ID, externalID, true)
	if err != nil {
		return err
	}
	if decision == MetadataMatchUnmatched || decision == MetadataMatchKeepSeparate {
		return ErrMetadataClaimInvalid
	}
	if target.Kind == CatalogEntityKind("scene") || decision == MetadataMatchMatched {
		return nil
	}
	legacyNamespace := provider.Key
	if provider.claimAdapter() == MetadataProviderAdapterStashBox {
		// Explicit pulls also support the endpoint-scoped alias used by Stash
		// imports, just as the metadata service's manual-pull entry does. A
		// studio so linked is linked for every pull.
		if manual && target.Kind == CatalogEntityPerformer {
			legacyNamespace = StashBoxEndpointNamespace(provider.Endpoint, "performer")
		} else if target.Kind == CatalogEntityStudio {
			legacyNamespace = StashBoxEndpointNamespace(provider.Endpoint, "studio")
		}
		if legacyNamespace == "" {
			legacyNamespace = provider.Key
		}
	}
	var linked bool
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT EXISTS (SELECT 1 FROM catalog_entity_aliases
		WHERE library_id=? AND entity_id=? AND external_id=? AND (namespace=? OR namespace=?))`),
		provider.LibraryID, target.ID, externalID, provider.Key, legacyNamespace).Scan(&linked); err != nil {
		return fmt.Errorf("check provider gallery identity: %w", err)
	}
	if !linked {
		return ErrMetadataClaimInvalid
	}
	return nil
}

// legacyBabepediaPrefix marks images Core's retired Babepedia merge added to
// stash-box performer galleries. They stay in those galleries after the merge
// is gone; the Babepedia plugin's own galleries carry them forward.
const legacyBabepediaPrefix = "babepedia:"

type retainedGalleryItem struct {
	imageID, path string
}

// TMDB may change the image path for a poster, portrait or logo. Keep earlier
// originals after the current selection, but only while both the source file
// and its original gallery membership or credit are still active. A matching
// blob alone does not establish membership: several titles can share bytes.
func (database *Database) retainedTMDBArtworkTx(ctx context.Context, tx *sql.Tx, provider MetadataProvider,
	target CatalogEntity, params ProviderGalleryImport, sourceID, prefix string) ([]retainedGalleryItem, error) {
	query := `SELECT ci.id,fl.relative_path FROM catalog_images ci
		JOIN file_locations fl ON fl.blob_id=ci.blob_id AND fl.library_id=ci.library_id
		WHERE ci.library_id=? AND ci.identity_namespace=? AND fl.source_id=? AND fl.available=TRUE
		AND fl.relative_path COLLATE "C">=? AND fl.relative_path COLLATE "C"<?`
	args := []any{provider.LibraryID, provider.Key + ":image", sourceID, prefix, strings.TrimSuffix(prefix, "/") + "0"}
	if target.Kind == "scene" {
		query += ` AND EXISTS (SELECT 1 FROM gallery_items gi
			JOIN catalog_galleries g ON g.id=gi.gallery_id
			JOIN catalog_gallery_scenes gs ON gs.gallery_id=g.id
			WHERE gi.image_id=ci.id AND g.library_id=ci.library_id AND g.identity_namespace=?
			AND g.identity_key=? AND gs.scene_id=?)`
		args = append(args, provider.Key+":gallery", params.GalleryExternalID, target.ID)
	} else {
		query += ` AND EXISTS (SELECT 1 FROM catalog_relationship_evidence e
			JOIN metadata_provider_relationship_ownership o ON o.target_kind=e.target_kind
			  AND o.target_id=e.target_id AND o.entity_id=e.resolved_entity_id
			JOIN image_catalog_entities r ON r.image_id=e.target_id AND r.entity_id=e.resolved_entity_id
			WHERE e.target_kind='image' AND e.target_id=ci.id AND e.library_id=ci.library_id
			AND o.provider_id=? AND o.active=TRUE AND e.namespace=? AND e.resolved_entity_id=?
			AND e.external_id=? AND e.evidence_json::jsonb->>'galleryExternalId'=?)`
		args = append(args, provider.ID, provider.Key, target.ID, params.PerformerExternalID, params.GalleryExternalID)
	}
	rows, err := tx.QueryContext(ctx, database.bind(query+` ORDER BY ci.created_at DESC,ci.id,fl.relative_path`), args...)
	if err != nil {
		return nil, fmt.Errorf("list retained TMDB artwork: %w", err)
	}
	defer rows.Close()
	var items []retainedGalleryItem
	for rows.Next() {
		var item retainedGalleryItem
		if err := rows.Scan(&item.imageID, &item.path); err != nil {
			return nil, fmt.Errorf("scan retained TMDB artwork: %w", err)
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (database *Database) legacyBabepediaItemsTx(ctx context.Context, tx *sql.Tx, provider MetadataProvider,
	sourceID, galleryExternalID string) ([]retainedGalleryItem, error) {
	if provider.claimAdapter() != MetadataProviderAdapterStashBox {
		return nil, nil
	}
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT ci.id,fl.relative_path FROM catalog_galleries g
		JOIN gallery_items gi ON gi.gallery_id=g.id
		JOIN catalog_images ci ON ci.id=gi.image_id
		JOIN file_locations fl ON fl.blob_id=ci.blob_id AND fl.source_id=? AND fl.available=?
		WHERE g.library_id=? AND g.identity_namespace=? AND g.identity_key=? AND ci.identity_key LIKE ?
		ORDER BY gi.position`), sourceID, true, provider.LibraryID, provider.Key+":gallery", galleryExternalID,
		legacyBabepediaPrefix+"%")
	if err != nil {
		return nil, fmt.Errorf("list legacy babepedia gallery items: %w", err)
	}
	defer rows.Close()
	items := []retainedGalleryItem{}
	for rows.Next() {
		var item retainedGalleryItem
		if err := rows.Scan(&item.imageID, &item.path); err != nil {
			return nil, fmt.Errorf("scan legacy babepedia gallery item: %w", err)
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

// legacyBabepediaPortraitsTx is legacyBabepediaItemsTx for a stash-box
// portrait set, which is no gallery: the set's earlier images are
// those its evidence records (previous), and the legacy Babepedia ones among
// them, still available on the provider's source, stay in the set.
func (database *Database) legacyBabepediaPortraitsTx(ctx context.Context, tx *sql.Tx, provider MetadataProvider,
	sourceID string, previous []string) ([]retainedGalleryItem, error) {
	if provider.claimAdapter() != MetadataProviderAdapterStashBox || len(previous) == 0 {
		return nil, nil
	}
	args := []any{sourceID, true, provider.LibraryID, legacyBabepediaPrefix + "%"}
	for _, imageID := range previous {
		args = append(args, imageID)
	}
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT ci.id,fl.relative_path FROM catalog_images ci
		JOIN file_locations fl ON fl.blob_id=ci.blob_id AND fl.source_id=? AND fl.available=?
		WHERE ci.library_id=? AND ci.identity_key LIKE ? AND ci.id IN (`+sqlPlaceholders(len(previous))+`)
		ORDER BY ci.created_at,ci.id,fl.relative_path`), args...)
	if err != nil {
		return nil, fmt.Errorf("list legacy babepedia portraits: %w", err)
	}
	defer rows.Close()
	items := []retainedGalleryItem{}
	for rows.Next() {
		var item retainedGalleryItem
		if err := rows.Scan(&item.imageID, &item.path); err != nil {
			return nil, fmt.Errorf("scan legacy babepedia portrait: %w", err)
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func providerStorageSegment(value string) string {
	digest := sha256.Sum256([]byte(strings.TrimSpace(value)))
	return fmt.Sprintf("%x", digest[:16])
}

type resolvedProviderEntity struct {
	Entity     CatalogEntity
	ExternalID string
}

func (database *Database) resolveProviderGalleryPerformersTx(ctx context.Context, tx *sql.Tx, provider MetadataProvider,
	primary CatalogEntity, entityKind CatalogEntityKind, relatedExternalIDs []string) ([]resolvedProviderEntity, error) {
	if len(relatedExternalIDs) > 100 {
		return nil, ErrMetadataClaimInvalid
	}
	result := []resolvedProviderEntity{{Entity: primary, ExternalID: ""}}
	seen := map[string]struct{}{primary.ID: {}}
	for _, externalID := range relatedExternalIDs {
		externalID = strings.TrimSpace(externalID)
		if externalID == "" || len(externalID) > 191 {
			return nil, ErrMetadataClaimInvalid
		}
		var entityID string
		if err := tx.QueryRowContext(ctx, database.bind(`SELECT a.entity_id FROM catalog_entity_aliases a
			JOIN catalog_entities e ON e.id=a.entity_id WHERE a.library_id=? AND a.namespace=? AND a.external_id=?
			AND e.kind=?`), provider.LibraryID, provider.Key, externalID, entityKind).Scan(&entityID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			return nil, fmt.Errorf("resolve provider gallery performer: %w", err)
		}
		if _, duplicate := seen[entityID]; duplicate {
			continue
		}
		entity, err := database.getCatalogEntityTx(ctx, tx, entityID)
		if err != nil {
			return nil, err
		}
		seen[entityID] = struct{}{}
		result = append(result, resolvedProviderEntity{Entity: entity, ExternalID: externalID})
	}
	return result, nil
}

func catalogEntityIDs(values []resolvedProviderEntity) []string {
	result := make([]string, len(values))
	for index := range values {
		result[index] = values[index].Entity.ID
	}
	return result
}

func providerGalleryEventID(runID, galleryID string) string {
	if runID == "" {
		return ""
	}
	digest := sha256.Sum256([]byte(runID + "\x00gallery_imported\x00" + galleryID))
	digest[6] = (digest[6] & 0x0f) | 0x50
	digest[8] = (digest[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", digest[0:4], digest[4:6], digest[6:8], digest[8:10], digest[10:16])
}

func (database *Database) ensureProviderImageSourceTx(ctx context.Context, tx *sql.Tx, provider MetadataProvider, locator string) (string, error) {
	// Provider image roots may be shared by multiple logical libraries. Scope the
	// source identity to the owning library while retaining the real filesystem
	// locator so one library can never inherit another library's locations.
	locatorDigest := hashLocator(provider.LibraryID + "\x00" + locator)
	var sourceID string
	err := tx.QueryRowContext(ctx, database.bind(`SELECT s.id FROM library_sources s
		JOIN library_source_memberships m ON m.source_id=s.id WHERE m.library_id=? AND s.locator_hash=?`),
		provider.LibraryID, locatorDigest).Scan(&sourceID)
	if err == nil {
		if _, updateErr := tx.ExecContext(ctx, database.bind(`UPDATE library_sources SET system_managed=TRUE,
			updated_at=? WHERE id=?`), formatTime(time.Now().UTC()), sourceID); updateErr != nil {
			return "", fmt.Errorf("mark provider image source as system-managed: %w", updateErr)
		}
		return sourceID, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("find provider image source: %w", err)
	}
	sourceID, err = newUUIDv7()
	if err != nil {
		return "", err
	}
	now := formatTime(time.Now().UTC())
	name := "Metadata images " + provider.ID
	kind := LibrarySourceKindFilesystem
	if assetstore.IsRemoteSource(locator) {
		kind = LibrarySourceKindObjectStore
	}
	if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO library_sources
		(id,name,name_key,kind,locator,locator_hash,enabled,system_managed,created_at,updated_at)
		VALUES (?,?,?,?,?,?,?,?,?,?)`), sourceID, name, strings.ToLower(name), kind,
		locator, locatorDigest, true, true, now, now); err != nil {
		return "", fmt.Errorf("create provider image source: %w", err)
	}
	if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO library_source_memberships (library_id,source_id) VALUES (?,?)`),
		provider.LibraryID, sourceID); err != nil {
		return "", fmt.Errorf("attach provider image source: %w", err)
	}
	return sourceID, nil
}

func (database *Database) ensureProviderBlobTx(ctx context.Context, tx *sql.Tx, file ProviderGalleryFile, observedAt time.Time) (string, error) {
	var blobID string
	err := tx.QueryRowContext(ctx, database.bind(`SELECT id FROM media_blobs WHERE sha256=?`), file.SHA256).Scan(&blobID)
	if errors.Is(err, sql.ErrNoRows) {
		blobID, err = newUUIDv7()
		if err != nil {
			return "", err
		}
		if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO media_blobs (id,sha256,size_bytes,created_at) VALUES (?,?,?,?)`),
			blobID, file.SHA256, file.Size, formatTime(observedAt)); err != nil {
			return "", fmt.Errorf("create provider image blob: %w", err)
		}
		if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO media_inspections
			(blob_id,status,attempt_count,audio_streams_json,hardware_acceleration_used,created_at,updated_at)
			VALUES (?,?,0,'[]',?,?,?)`), blobID, InspectionPending, false, formatTime(observedAt), formatTime(observedAt)); err != nil {
			return "", fmt.Errorf("queue provider image inspection: %w", err)
		}
	} else if err != nil {
		return "", fmt.Errorf("find provider image blob: %w", err)
	}
	return blobID, nil
}

func (database *Database) upsertProviderLocationTx(ctx context.Context, tx *sql.Tx, libraryID, sourceID, blobID string,
	file ProviderGalleryFile, observedAt time.Time) error {
	pathDigest := hashLocator(file.RelativePath)
	var locationID string
	err := tx.QueryRowContext(ctx, database.bind(`SELECT id FROM file_locations WHERE source_id=? AND path_hash=?`), sourceID, pathDigest).Scan(&locationID)
	if errors.Is(err, sql.ErrNoRows) {
		locationID, err = newUUIDv7()
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, database.bind(`INSERT INTO file_locations
			(id,library_id,source_id,blob_id,relative_path,path_hash,size_bytes,modified_at,observed_at,last_scan_id,
			available,missing_at,created_at,updated_at) VALUES (?,?,?,?,?,?,?,?,?,NULL,?,NULL,?,?)`), locationID,
			libraryID, sourceID, blobID, file.RelativePath, pathDigest, file.Size, formatTime(observedAt), formatTime(observedAt),
			true, formatTime(observedAt), formatTime(observedAt))
	} else if err == nil {
		_, err = tx.ExecContext(ctx, database.bind(`UPDATE file_locations AS loc SET blob_id=v.blob,relative_path=v.path,size_bytes=v.size,
            observed_at=v.stamp,available=true,missing_at=NULL,
            modified_at=CASE WHEN loc.blob_id IS DISTINCT FROM v.blob THEN v.stamp ELSE loc.modified_at END,
            updated_at=CASE WHEN (loc.blob_id,loc.relative_path,loc.size_bytes,loc.available,loc.missing_at)
              IS DISTINCT FROM (v.blob,v.path,v.size,true,NULL::varchar) THEN v.stamp ELSE loc.updated_at END
            FROM (VALUES (?::varchar,?::text,?::bigint,?::varchar)) v(blob,path,size,stamp)
            WHERE loc.id=?`), blobID, file.RelativePath, file.Size, formatTime(observedAt), locationID)
	}
	if err != nil {
		return fmt.Errorf("upsert provider image location: %w", err)
	}
	return nil
}

func (database *Database) upsertProviderImageTx(ctx context.Context, tx *sql.Tx, provider MetadataProvider,
	performers []resolvedProviderEntity, file ProviderGalleryFile, blobID string, params ProviderGalleryImport,
	portraitSet bool, now time.Time) (string, error) {
	if len(performers) > 0 {
		performers[0].ExternalID = params.PerformerExternalID
	}
	namespace := provider.Key + ":image"
	var imageID string
	err := tx.QueryRowContext(ctx, database.bind(`SELECT id FROM catalog_images WHERE library_id=? AND identity_namespace=? AND identity_key=?`),
		provider.LibraryID, namespace, file.ExternalID).Scan(&imageID)
	// The same photo is often a different provider image id on each performer.
	// Reuse the existing catalog image when the bytes match, the way a checksum
	// scan collapses two downloaded copies onto one image.
	if errors.Is(err, sql.ErrNoRows) && len(performers) > 0 && performers[0].Entity.Kind == CatalogEntityPerformer {
		err = tx.QueryRowContext(ctx, database.bind(`SELECT id FROM catalog_images WHERE library_id=? AND identity_namespace=? AND blob_sha256=?
			ORDER BY created_at,id LIMIT 1`), provider.LibraryID, namespace, file.SHA256).Scan(&imageID)
	}
	evidence := make([]RelationshipEvidence, 0, len(performers))
	for _, related := range performers {
		evidenceDetail := map[string]any{"provider": provider.Key, "galleryExternalId": params.GalleryExternalID,
			"imageExternalId": file.ExternalID, "rights": file.Rights, "attribution": file.Attribution,
			"artworkCandidate": true}
		if related.Entity.Kind == CatalogEntityPerformer {
			evidenceDetail["portraitCandidate"] = true
		}
		evidence = append(evidence, RelationshipEvidence{Namespace: provider.Key, ExternalID: related.ExternalID,
			EvidenceJSON: mustMetadataJSON(evidenceDetail), ResolvedEntityID: related.Entity.ID})
	}
	relationshipIDs := catalogEntityIDs(performers)
	if errors.Is(err, sql.ErrNoRows) {
		image, createErr := database.createCatalogImageTx(ctx, tx, CreateCatalogImageParams{LibraryID: provider.LibraryID,
			BlobID: blobID, IdentityNamespace: namespace, IdentityKey: file.ExternalID, Title: params.Title,
			Description: "Imported from " + provider.Name, CapturedAt: file.CapturedAt,
			RelationshipIDs: relationshipIDs, Evidence: evidence})
		if createErr != nil {
			return "", createErr
		}
		imageID = image.ID
	} else if err != nil {
		return "", fmt.Errorf("find provider catalog image: %w", err)
	}
	// An identical reimport must not move an image to the top of Updated.
	if _, err := tx.ExecContext(ctx, database.bind(`UPDATE catalog_images AS ci SET
    blob_id=v.blob,blob_sha256=v.sha,captured_at=v.captured,width=v.w,height=v.h,updated_at=?
    FROM (SELECT ?::varchar AS blob,?::varchar AS sha,?::varchar AS captured,
     COALESCE((SELECT width FROM media_inspections WHERE blob_id=? AND status='completed'),?::bigint) AS w,
     COALESCE((SELECT height FROM media_inspections WHERE blob_id=? AND status='completed'),?::bigint) AS h) v
    WHERE ci.id=? AND (ci.blob_id,ci.blob_sha256,ci.captured_at,ci.width,ci.height)
      IS DISTINCT FROM (v.blob,v.sha,v.captured,v.w,v.h)`),
		formatTime(now), blobID, file.SHA256, nullableTime(file.CapturedAt), blobID, file.Width, blobID, file.Height, imageID); err != nil {
		return "", fmt.Errorf("refresh provider catalog image: %w", err)
	}
	for _, related := range performers {
		if err := database.ensureTargetRelationshipTx(ctx, tx, provider.LibraryID, "image", imageID, related.Entity.ID); err != nil {
			return "", err
		}
	}
	if portraitSet {
		// A portrait set records only its own rows; another set's stay.
		if err := database.rewritePortraitImageEvidenceTx(ctx, tx, provider, imageID, params.GalleryExternalID,
			evidence, now); err != nil {
			return "", err
		}
		return imageID, nil
	}
	if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM catalog_relationship_evidence WHERE target_kind='image' AND target_id=? AND namespace=?`), imageID, provider.Key); err != nil {
		return "", fmt.Errorf("refresh provider image evidence: %w", err)
	}
	if err := database.insertRelationshipEvidenceTx(ctx, tx, provider.LibraryID, "image", imageID, evidence, now); err != nil {
		return "", err
	}
	if err := database.reconcileProviderRelationshipOwnershipTx(ctx, tx, provider.ID, "image", imageID,
		relationshipIDs, now); err != nil {
		return "", err
	}
	return imageID, nil
}

func (database *Database) upsertProviderGalleryTx(ctx context.Context, tx *sql.Tx, provider MetadataProvider,
	performers []resolvedProviderEntity, params ProviderGalleryImport, items []GalleryItemInput, now time.Time) (string, error) {
	if len(performers) > 0 {
		performers[0].ExternalID = params.PerformerExternalID
	}
	namespace := provider.Key + ":gallery"
	var galleryID string
	err := tx.QueryRowContext(ctx, database.bind(`SELECT id FROM catalog_galleries WHERE library_id=? AND identity_namespace=? AND identity_key=?`),
		provider.LibraryID, namespace, params.GalleryExternalID).Scan(&galleryID)
	digest := providerGalleryDigest(params)
	evidence := make([]RelationshipEvidence, 0, len(performers))
	for _, related := range performers {
		evidence = append(evidence, RelationshipEvidence{Namespace: provider.Key, ExternalID: related.ExternalID,
			EvidenceJSON: mustMetadataJSON(map[string]any{"provider": provider.Key, "galleryExternalId": params.GalleryExternalID,
				"sceneExternalId": params.SceneExternalID}), ResolvedEntityID: related.Entity.ID})
	}
	if errors.Is(err, sql.ErrNoRows) {
		galleryID, err = newUUIDv7()
		if err != nil {
			return "", err
		}
		if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO catalog_galleries
			(id,library_id,identity_namespace,identity_key,name,description,gallery_kind,origin_digest,cover_image_id,created_at,updated_at)
			VALUES (?,?,?,?,?,?,?,?,NULL,?,?)`), galleryID, provider.LibraryID, namespace, params.GalleryExternalID,
			params.Title, "Imported from "+provider.Name, GalleryManual, digest, formatTime(now), formatTime(now)); err != nil {
			return "", fmt.Errorf("create provider gallery: %w", err)
		}
	} else if err != nil {
		return "", fmt.Errorf("find provider gallery: %w", err)
	} else if _, err := tx.ExecContext(ctx, database.bind(`UPDATE catalog_galleries SET name=?,origin_digest=?,updated_at=? WHERE id=? AND (name,origin_digest) IS DISTINCT FROM (?,?)`),
		params.Title, digest, formatTime(now), galleryID, params.Title, digest); err != nil {
		return "", fmt.Errorf("refresh provider gallery: %w", err)
	}
	previousImageIDs, err := database.providerGalleryImageIDsTx(ctx, tx, galleryID)
	if err != nil {
		return "", err
	}
	contentRole := providerGalleryContentRole(provider, params.GalleryExternalID)
	if _, err := tx.ExecContext(ctx, database.bind(`UPDATE catalog_galleries SET provider_content_role=? WHERE id=? AND provider_content_role IS DISTINCT FROM ?`),
		contentRole, galleryID, contentRole); err != nil {
		return "", fmt.Errorf("classify provider gallery: %w", err)
	}
	if err := database.refreshGalleryContentsTx(ctx, tx, provider.LibraryID, galleryID, items); err != nil {
		return "", err
	}
	for _, related := range performers {
		if err := database.ensureTargetRelationshipTx(ctx, tx, provider.LibraryID, "gallery", galleryID, related.Entity.ID); err != nil {
			return "", err
		}
	}
	if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM catalog_relationship_evidence WHERE target_kind='gallery' AND target_id=? AND namespace=?`), galleryID, provider.Key); err != nil {
		return "", fmt.Errorf("refresh provider gallery evidence: %w", err)
	}
	if err := database.insertRelationshipEvidenceTx(ctx, tx, provider.LibraryID, "gallery", galleryID, evidence, now); err != nil {
		return "", err
	}
	if err := database.reconcileProviderRelationshipOwnershipTx(ctx, tx, provider.ID, "gallery", galleryID,
		catalogEntityIDs(performers), now); err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM catalog_gallery_scenes WHERE gallery_id=?`), galleryID); err != nil {
		return "", fmt.Errorf("clear provider gallery scenes: %w", err)
	}
	if len(performers) > 0 && performers[0].Entity.Kind == CatalogEntityPerformer {
		sharedImageIDs := append([]string{}, previousImageIDs...)
		for _, item := range items {
			sharedImageIDs = append(sharedImageIDs, item.ImageID)
		}
		if err := database.reconcileSharedPerformerImagesTx(ctx, tx, provider, sharedImageIDs, now); err != nil {
			return "", err
		}
	}
	if strings.TrimSpace(params.SceneExternalID) != "" {
		var sceneID string
		err := tx.QueryRowContext(ctx, database.bind(`SELECT scene_id FROM scene_external_aliases
			WHERE namespace=? AND external_id=? AND library_id=?`),
			provider.Key, params.SceneExternalID, provider.LibraryID).Scan(&sceneID)
		if err == nil {
			if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO catalog_gallery_scenes
				(gallery_id,scene_id,created_at) VALUES (?,?,?)`), galleryID, sceneID, formatTime(now)); err != nil {
				return "", fmt.Errorf("relate provider gallery scene: %w", err)
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return "", fmt.Errorf("resolve provider gallery scene: %w", err)
		}
	}
	return galleryID, nil
}

func (database *Database) providerGalleryImageIDsTx(ctx context.Context, tx *sql.Tx, galleryID string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT image_id FROM gallery_items WHERE gallery_id=?`), galleryID)
	if err != nil {
		return nil, fmt.Errorf("list provider gallery images: %w", err)
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var imageID string
		if err := rows.Scan(&imageID); err != nil {
			return nil, fmt.Errorf("scan provider gallery image: %w", err)
		}
		ids = append(ids, imageID)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate provider gallery images: %w", err)
	}
	return ids, nil
}

// reconcileSharedPerformerImagesTx keeps one catalog image for shared bytes and
// tags every performer whose gallery still contains it. Refreshing one performer
// does not drop the others.
func (database *Database) reconcileSharedPerformerImagesTx(ctx context.Context, tx *sql.Tx, provider MetadataProvider,
	imageIDs []string, now time.Time) error {
	seenImages := map[string]struct{}{}
	for _, imageID := range imageIDs {
		if imageID == "" {
			continue
		}
		if _, duplicate := seenImages[imageID]; duplicate {
			continue
		}
		seenImages[imageID] = struct{}{}
		// Each performer is named by the provider record its gallery was
		// pulled for: the gallery's own evidence. A performer can
		// hold several IDs on one provider, so any alias would misattribute the
		// image; an alias, the lowest, is used only for a gallery recorded
		// before galleries kept evidence.
		rows, err := tx.QueryContext(ctx, database.bind(`SELECT e.id, COALESCE(ge.external_id, a.external_id), g.identity_key
			FROM gallery_items gi
			JOIN catalog_galleries g ON g.id=gi.gallery_id
			JOIN gallery_catalog_entities gce ON gce.gallery_id=g.id
			JOIN catalog_entities e ON e.id=gce.entity_id AND e.kind=?
			JOIN metadata_provider_relationship_ownership o ON o.provider_id=? AND o.target_kind='gallery'
				AND o.target_id=g.id AND o.entity_id=e.id AND o.active=?
			JOIN catalog_entity_aliases a ON a.entity_id=e.id AND a.library_id=e.library_id AND a.namespace=?
			LEFT JOIN catalog_relationship_evidence ge ON ge.target_kind='gallery' AND ge.target_id=g.id
				AND ge.resolved_entity_id=e.id AND ge.namespace=?
			WHERE gi.image_id=? AND g.library_id=? AND g.identity_namespace=?
			ORDER BY e.id, ge.external_id IS NULL, g.identity_key, ge.external_id, a.external_id`), CatalogEntityPerformer,
			provider.ID, true, provider.Key, provider.Key, imageID, provider.LibraryID, provider.Key+":gallery")
		if err != nil {
			return fmt.Errorf("list performers sharing provider image: %w", err)
		}
		type sharedPerformer struct{ entityID, externalID, galleryExternalID string }
		shared := []sharedPerformer{}
		seenPerformers := map[string]struct{}{}
		for rows.Next() {
			var item sharedPerformer
			if err := rows.Scan(&item.entityID, &item.externalID, &item.galleryExternalID); err != nil {
				_ = rows.Close()
				return fmt.Errorf("scan performer sharing provider image: %w", err)
			}
			if _, duplicate := seenPerformers[item.entityID]; duplicate {
				continue
			}
			seenPerformers[item.entityID] = struct{}{}
			shared = append(shared, item)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return fmt.Errorf("iterate performers sharing provider image: %w", err)
		}
		if err := rows.Close(); err != nil {
			return fmt.Errorf("close performers sharing provider image: %w", err)
		}
		entityIDs := make([]string, 0, len(shared))
		evidence := make([]RelationshipEvidence, 0, len(shared))
		for _, item := range shared {
			if err := database.ensureTargetRelationshipTx(ctx, tx, provider.LibraryID, "image", imageID, item.entityID); err != nil {
				return err
			}
			entityIDs = append(entityIDs, item.entityID)
			evidence = append(evidence, RelationshipEvidence{Namespace: provider.Key, ExternalID: item.externalID,
				EvidenceJSON: mustMetadataJSON(map[string]any{"provider": provider.Key, "galleryExternalId": item.galleryExternalID,
					"sharedImage": true, "portraitCandidate": true}), ResolvedEntityID: item.entityID})
		}
		if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM catalog_relationship_evidence WHERE target_kind='image' AND target_id=? AND namespace=?`),
			imageID, provider.Key); err != nil {
			return fmt.Errorf("refresh shared provider image evidence: %w", err)
		}
		if err := database.insertRelationshipEvidenceTx(ctx, tx, provider.LibraryID, "image", imageID, evidence, now); err != nil {
			return err
		}
		if err := database.reconcileProviderRelationshipOwnershipTx(ctx, tx, provider.ID, "image", imageID, entityIDs, now); err != nil {
			return err
		}
	}
	return nil
}

func (database *Database) reconcileProviderRelationshipOwnershipTx(ctx context.Context, tx *sql.Tx,
	providerID, targetKind, targetID string, currentEntityIDs []string, now time.Time) error {
	if _, err := tx.ExecContext(ctx, database.bind(`UPDATE metadata_provider_relationship_ownership SET active=?
		WHERE provider_id=? AND target_kind=? AND target_id=?`), false, providerID, targetKind, targetID); err != nil {
		return fmt.Errorf("deactivate provider relationships: %w", err)
	}
	for _, entityID := range currentEntityIDs {
		result, err := tx.ExecContext(ctx, database.bind(`UPDATE metadata_provider_relationship_ownership SET active=?
			WHERE provider_id=? AND target_kind=? AND target_id=? AND entity_id=?`), true, providerID, targetKind,
			targetID, entityID)
		if err != nil {
			return fmt.Errorf("reactivate provider relationship: %w", err)
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("inspect provider relationship ownership: %w", err)
		}
		if changed == 0 {
			if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO metadata_provider_relationship_ownership
				(provider_id,target_kind,target_id,entity_id,active,created_at) VALUES (?,?,?,?,?,?)`), providerID,
				targetKind, targetID, entityID, true, formatTime(now)); err != nil {
				return fmt.Errorf("record provider relationship ownership: %w", err)
			}
		}
	}
	return nil
}

func (database *Database) ensureTargetRelationshipTx(ctx context.Context, tx *sql.Tx, libraryID, targetKind,
	targetID, entityID string) error {
	table, column := "image_catalog_entities", "image_id"
	if targetKind == "gallery" {
		table, column = "gallery_catalog_entities", "gallery_id"
	}
	var found int
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT 1 FROM catalog_entities WHERE library_id=? AND id=?`),
		libraryID, entityID).Scan(&found); errors.Is(err, sql.ErrNoRows) {
		return ErrCatalogRelationshipInvalid
	} else if err != nil {
		return fmt.Errorf("validate provider %s relationship: %w", targetKind, err)
	}
	err := tx.QueryRowContext(ctx, database.bind(`SELECT 1 FROM `+table+` WHERE `+column+`=? AND entity_id=?`),
		targetID, entityID).Scan(&found)
	if err == nil {
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("find provider %s relationship: %w", targetKind, err)
	}
	if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO `+table+` (`+column+`,entity_id) VALUES (?,?)`),
		targetID, entityID); err != nil {
		return fmt.Errorf("insert provider %s relationship: %w", targetKind, err)
	}
	return nil
}

func (database *Database) staleRemovedProviderLocationsTx(ctx context.Context, tx *sql.Tx, sourceID, prefix string,
	active map[string]struct{}, now time.Time) error {
	// A provider source can contain locations for thousands of entities. Keep
	// stale reconciliation within this gallery's path instead of reading all of
	// the source's locations on every refresh.
	// The path prefix ends in '/', whose next ASCII character is '0'. The range is
	// compared byte by byte (COLLATE "C"): under a glibc locale such as en_US.utf8
	// (Debian's PostgreSQL images) '/' and '0' sort by other rules, and the range
	// would miss this gallery's files.
	upperBound := strings.TrimSuffix(prefix, "/") + "0"
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT id,relative_path FROM file_locations
		WHERE source_id=? AND available=? AND relative_path COLLATE "C">=? AND relative_path COLLATE "C"<?`),
		sourceID, true, prefix, upperBound)
	if err != nil {
		return fmt.Errorf("list provider gallery locations: %w", err)
	}
	type staleLocation struct{ id, path string }
	stale := []staleLocation{}
	for rows.Next() {
		var value staleLocation
		if err := rows.Scan(&value.id, &value.path); err != nil {
			return fmt.Errorf("scan provider gallery location: %w", err)
		}
		if strings.HasPrefix(value.path, prefix) {
			if _, ok := active[value.path]; ok {
				continue
			}
			stale = append(stale, value)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate provider gallery locations: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close provider gallery locations: %w", err)
	}
	for _, value := range stale {
		if _, err := tx.ExecContext(ctx, database.bind(`UPDATE file_locations SET available=?,missing_at=?,updated_at=? WHERE id=?`), false, formatTime(now), formatTime(now), value.id); err != nil {
			return fmt.Errorf("stale provider gallery location: %w", err)
		}
	}
	return nil
}

func providerGalleryDigest(params ProviderGalleryImport) string {
	digest := sha256.New()
	_, _ = fmt.Fprintf(digest, "%s\x00%s\x00%s\x00", params.ProviderID, params.PerformerExternalID, params.GalleryExternalID)
	for _, file := range params.Files {
		_, _ = fmt.Fprintf(digest, "%s\x00%s\x00", file.ExternalID, file.SHA256)
	}
	return fmt.Sprintf("%x", digest.Sum(nil))
}

func lowerHexDigest(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, character := range value {
		if character < '0' || character > '9' {
			if character < 'a' || character > 'f' {
				return false
			}
		}
	}
	return true
}

func safeRelativeProviderPath(value string) bool {
	cleaned := filepath.ToSlash(filepath.Clean(value))
	return value != "" && len(value) <= 1024 && value == cleaned && !strings.HasPrefix(value, "/") &&
		!strings.Contains(value, "\\") && cleaned != ".." && !strings.HasPrefix(cleaned, "../")
}

func safeAbsoluteProviderRoot(value string) bool {
	return value != "" && len(value) <= 1024 && filepath.IsAbs(value) && filepath.Clean(value) == value
}
