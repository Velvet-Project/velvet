package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// RequiresFilm follows the TMDB plugin even for a custom provider key, and
// protects the reserved TMDB namespace on older provider configurations.
func (p MetadataProvider) RequiresFilm() bool {
	return p.Key == "tmdb" || p.claimAdapter() == MetadataProviderAdapterTMDB
}

// filmProviderSQL mirrors RequiresFilm for discovery and target selection.
// All identifiers passed here are internal SQL aliases. Use a CASE to avoid
// resolving file locations for every other provider in the library.
func filmProviderSQL(p string) string {
	return "(" + p + ".provider_key='tmdb' OR " + p + ".adapter_kind='tmdb' OR (" + p + ".adapter_kind='plugin' AND " + p + ".plugin_id='" + MetadataTMDBPluginID + "'))"
}

func metadataEligibleSQL(provider, entity string) string {
	return "CASE WHEN " + filmProviderSQL(provider) + " THEN EXISTS (SELECT 1 FROM scenes scene WHERE scene.id=" + entity + " AND scene.library_id=" + provider + ".library_id AND " + sceneContentTypeSQL + "='film' OFFSET 0) ELSE TRUE END"
}

// Recheck inside the write transaction. An override, a location change or a
// merge may have changed the classification during an outbound request.
func (database *Database) requireFilmTx(ctx context.Context, tx *sql.Tx, sceneID string) error {
	var film bool
	if err := tx.QueryRowContext(ctx, database.bind("SELECT EXISTS(SELECT 1 FROM scenes scene WHERE scene.id=? AND "+sceneContentTypeSQL+"='film')"), sceneID).Scan(&film); err != nil {
		return fmt.Errorf("check film metadata eligibility: %w", err)
	}
	if !film {
		return ErrMetadataClaimInvalid
	}
	return nil
}
