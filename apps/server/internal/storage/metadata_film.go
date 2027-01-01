package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// IsTMDBPerson permits person lookups only through the TMDB plugin.
// A reserved key alone cannot opt another adapter into person searches.
func (p MetadataProvider) IsTMDBPerson(kind string) bool {
	return kind == string(CatalogEntityPerformer) && p.Adapter == MetadataProviderAdapterPlugin && p.PluginID == MetadataTMDBPluginID
}

// IdentityNamespace mirrors the plugin's cast credits. TMDB may issue the
// same number for a person, a movie and a production company.
func (p MetadataProvider) IdentityNamespace(kind string) string {
	if p.IsTMDBPerson(kind) {
		return p.Key + ":person"
	}
	return p.Key
}

// RequiresFilm restricts scene lookups and discovery, including custom
// TMDB provider keys and the reserved namespace on older configurations.
func (p MetadataProvider) RequiresFilm() bool {
	return p.Key == "tmdb" || p.claimAdapter() == MetadataProviderAdapterTMDB
}

// tmdbPluginSQL is the provider half of IsTMDBPerson for queued work.
func tmdbPluginSQL(p string) string {
	return "(" + p + ".adapter_kind='plugin' AND " + p + ".plugin_id='" + MetadataTMDBPluginID + "')"
}

var ErrTMDBPersonConflict = errors.New("unlink the conflicting TMDB person before combining these records")

func tmdbPeopleDiffer(first, second performerProfile) bool {
	for _, left := range first.tmdbPersonIDs {
		for _, right := range second.tmdbPersonIDs {
			if left != right {
				return true
			}
		}
	}
	return false
}

// tmdbPersonAliasSQL recognizes active cast credits and approved people, including
// TMDB installations configured under a custom key. Other providers may also
// use namespaces ending in :person.
func tmdbPersonAliasSQL(a string) string {
	return a + ".retired_into='' AND (" + a + ".namespace='" + tmdbPersonNamespace + "' OR (" +
		a + ".namespace LIKE '%:person' AND EXISTS (SELECT 1 FROM metadata_providers p WHERE p.library_id=" +
		a + ".library_id AND p.provider_key||':person'=" + a + ".namespace AND " + tmdbPluginSQL("p") + ")))"
}

// filmProviderSQL mirrors RequiresFilm for discovery and target selection.
// All identifiers passed here are internal SQL aliases. Use a CASE to avoid
// resolving file locations for every other provider in the library.
func filmProviderSQL(p string) string {
	return "(" + p + ".provider_key='tmdb' OR " + p + ".adapter_kind='tmdb' OR " + tmdbPluginSQL(p) + ")"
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
