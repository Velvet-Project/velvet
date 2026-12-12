package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
)

func tmdbArtworkEnabled(provider MetadataProvider, field string) bool {
	_, hosts := provider.ApprovedProviderHosts()
	return provider.claimAdapter() == MetadataProviderAdapterTMDB && provider.Enabled && provider.OutboundEnabled &&
		provider.AutoGalleryPull && provider.ContentProfile == MetadataContentProfileGeneral && provider.TermsAcceptedAt != nil &&
		slices.Contains(hosts, "image.tmdb.org") && slices.Contains(provider.AllowedFields, field)
}

// TMDBCreditTarget resolves a cast portrait or company logo only for an
// existing, linked film credit. It never links, creates, or searches by name.
func (database *Database) TMDBCreditTarget(ctx context.Context, providerID, filmID, kind, externalID string) (string, error) {
	provider, err := database.GetMetadataProvider(ctx, providerID)
	if err != nil {
		return "", err
	}
	return database.tmdbCreditTarget(ctx, database.sql, provider, filmID, CatalogEntityKind(kind), externalID)
}

func (database *Database) tmdbCreditTarget(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, provider MetadataProvider, filmID string, kind CatalogEntityKind, externalID string) (string, error) {
	if !tmdbArtworkEnabled(provider, "tmdb_people_artwork") {
		return "", nil
	}
	namespace := provider.Key
	switch kind {
	case CatalogEntityPerformer:
		namespace += ":person"
	case CatalogEntityStudio:
		namespace += ":company"
	default:
		return "", nil
	}
	var id string
	err := q.QueryRowContext(ctx, database.bind(`SELECT entity.id FROM catalog_entity_aliases a
		JOIN catalog_entities entity ON entity.library_id=a.library_id AND entity.id=a.entity_id
		JOIN scene_entity_relationships credit ON credit.entity_id=entity.id
		JOIN scenes scene ON scene.id=credit.scene_id AND scene.library_id=entity.library_id
		WHERE a.library_id=? AND a.namespace=? AND a.external_id=? AND entity.kind=?
		AND scene.id=? AND `+sceneContentTypeSQL+`='film'
		AND EXISTS (SELECT 1 FROM scene_external_aliases film WHERE film.scene_id=scene.id
			AND film.library_id=scene.library_id AND film.namespace=? AND NOT EXISTS (
				SELECT 1 FROM metadata_provider_match_candidates candidate WHERE candidate.provider_id=?
				AND candidate.entity_id=scene.id AND candidate.external_id=film.external_id
				AND candidate.review_status IN (?,?)))`),
		provider.LibraryID, namespace, externalID, kind, filmID, provider.Key,
		provider.ID, MetadataMatchUnmatched, MetadataMatchKeepSeparate).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("resolve TMDB film credit: %w", err)
	}
	return id, nil
}

// Downloads may wait in a queue. Recheck the provider, film classification,
// and relationship at persistence, even if a caller requests a manual pull.
func (database *Database) authorizeTMDBArtworkTx(ctx context.Context, tx *sql.Tx, provider MetadataProvider,
	target CatalogEntity, externalID string, params ProviderGalleryImport) error {
	if len(params.RelatedPerformerExternalIDs) != 0 {
		return ErrMetadataClaimInvalid
	}
	if target.Kind == "scene" {
		if !tmdbArtworkEnabled(provider, "scene_image_set") || params.SceneExternalID != externalID {
			return ErrMetadataClaimInvalid
		}
		if err := database.requireFilmTx(ctx, tx, target.ID); err != nil {
			return err
		}
		var linked bool
		if err := tx.QueryRowContext(ctx, database.bind(`SELECT EXISTS(SELECT 1 FROM scene_external_aliases
			WHERE library_id=? AND scene_id=? AND namespace=? AND external_id=?)`),
			provider.LibraryID, target.ID, provider.Key, externalID).Scan(&linked); err != nil {
			return fmt.Errorf("check TMDB film link: %w", err)
		}
		if !linked {
			return ErrMetadataClaimInvalid
		}
		return database.authorizeProviderGalleryTx(ctx, tx, provider, target, externalID, false)
	}
	id, err := database.tmdbCreditTarget(ctx, tx, provider, params.FilmID, target.Kind, externalID)
	if err != nil {
		return err
	}
	if id == "" || id != target.ID {
		return ErrMetadataClaimInvalid
	}
	return nil
}
