package storage

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// accountScopeLookupBatch bounds the IDs in one Account Scope read;
// larger requests are answered in several batches.
const accountScopeLookupBatch = 500

// SceneLibraries returns the library of each scene in sceneIDs, keyed by scene
// ID, in bulk. Ids that name no scene are absent. A scene merged into another
// identity still belongs to its library. Account Scope uses it to filter
// person-scoped answers without per-item reads.
func (database *Database) SceneLibraries(ctx context.Context, sceneIDs []string) (map[string]string, error) {
	return database.libraryLookup(ctx, "scene libraries", sceneIDs,
		`SELECT id, library_id FROM scenes WHERE id=ANY($1::varchar[])`)
}

// CatalogEntityLibraries returns the library of each catalog entity in
// entityIDs, keyed by entity ID, in bulk, with CatalogEntityLibrary's
// semantics: a merged-away identity reports its library from the unreversed
// merge event. Ids that name no entity are absent.
func (database *Database) CatalogEntityLibraries(ctx context.Context, entityIDs []string) (map[string]string, error) {
	return database.libraryLookup(ctx, "catalog entity libraries", entityIDs,
		`SELECT id, library_id FROM catalog_entities WHERE id=ANY($1::varchar[])
 UNION ALL SELECT source_id, library_id FROM catalog_entity_merge_events
 WHERE source_id=ANY($1::varchar[]) AND reversed_at=''`)
}

func uniqueLookupIDs(ids []string) []string {
	unique := make([]string, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if _, exists := seen[id]; id == "" || exists {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}
	return unique
}

// Bind the same array for every occurrence and batch size. The first match wins.
func (database *Database) libraryLookup(ctx context.Context, label string, ids []string, query string) (map[string]string, error) {
	unique := uniqueLookupIDs(ids)
	libraries := make(map[string]string, len(unique))
	for batch := range slices.Chunk(unique, accountScopeLookupBatch) {
		if err := database.scanLibraryLookup(ctx, query, []any{batch}, libraries); err != nil {
			return nil, fmt.Errorf("look up %s: %w", label, err)
		}
	}
	return libraries, nil
}

func (database *Database) scanLibraryLookup(ctx context.Context, query string, arguments []any, into map[string]string) error {
	rows, err := database.sql.QueryContext(ctx, query, arguments...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, libraryID string
		if err := rows.Scan(&id, &libraryID); err != nil {
			return err
		}
		if _, exists := into[id]; !exists {
			into[id] = libraryID
		}
	}
	return rows.Err()
}
