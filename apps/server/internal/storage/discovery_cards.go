package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
)

// DiscoveryCard is what a search result shows beyond its title, read the way
// the entity and scene lists read the same row.
type DiscoveryCard struct {
	// Entity is a performer, studio, tag or group with its scene count and
	// artwork, as the entity list hydrates it.
	Entity *CatalogEntity
	// Gender is a performer's resolved gender: its override, else its
	// best-ranked unexpired provider claim. Empty when unknown.
	Gender string
	// Scene is a scene with its type, cover, preview, studios and release date,
	// as the scene list hydrates them. Its other fields are not read.
	Scene *Scene
}

// DiscoveryCards reads the cards of a search page, parallel to results.
// Each kind takes a fixed number of statements, however many results it
// has. Kinds without a card (images, galleries, markers, files and folders)
// are left empty.
func (database *Database) DiscoveryCards(ctx context.Context, libraryID string, results []DiscoveryResult) ([]DiscoveryCard, error) {
	cards := make([]DiscoveryCard, len(results))
	var entities []CatalogEntity
	var scenes []Scene
	for _, result := range results {
		switch result.Kind {
		case DiscoveryPerformer, DiscoveryStudio, DiscoveryTag, DiscoveryGroup:
			// The search read the kind from the entity's own row.
			entities = append(entities, CatalogEntity{ID: result.ID, LibraryID: libraryID, Kind: CatalogEntityKind(result.Kind)})
		case DiscoveryScene:
			scenes = append(scenes, Scene{ID: result.ID, LibraryID: libraryID})
		}
	}
	// One lane per kind: each lane's reads run in turn, and the two lanes
	// side by side. More lanes outrun the pool's idle connections.
	var genders map[string]string
	entityLane := []func() error{
		func() error { return database.hydrateCatalogEntitySceneCounts(ctx, entities) },
		func() error { return database.hydrateCatalogEntityArtwork(ctx, entities) },
		func() (err error) { genders, err = database.discoveryPerformerGenders(ctx, entities); return err },
	}
	sceneLane := []func() error{
		func() error { return database.hydrateDiscoverySceneTypes(ctx, libraryID, scenes) },
		func() error { return database.hydrateDiscoverySceneCovers(ctx, libraryID, scenes) },
		func() error { return database.hydrateSceneEntitySummaries(ctx, scenes) },
		func() error { return database.hydrateDiscoverySceneReleaseDates(ctx, scenes) },
		func() error { return database.hydrateSceneAssets(ctx, scenes, "preview") },
	}
	lanes := []func() error{}
	if len(entities) > 0 {
		lanes = append(lanes, func() error { return inTurn(entityLane) })
	}
	if len(scenes) > 0 {
		lanes = append(lanes, func() error { return inTurn(sceneLane) })
	}
	if err := concurrently(lanes); err != nil {
		return nil, err
	}
	nextEntity, nextScene := 0, 0
	for index, result := range results {
		switch result.Kind {
		case DiscoveryPerformer, DiscoveryStudio, DiscoveryTag, DiscoveryGroup:
			cards[index].Entity = &entities[nextEntity]
			cards[index].Gender = genders[result.ID]
			nextEntity++
		case DiscoveryScene:
			cards[index].Scene = &scenes[nextScene]
			nextScene++
		}
	}
	return cards, nil
}

// inTurn runs reads one after another and stops at the first error.
func inTurn(reads []func() error) error {
	for _, read := range reads {
		if err := read(); err != nil {
			return err
		}
	}
	return nil
}

// concurrently runs reads side by side and answers the first error.
func concurrently(reads []func() error) error {
	failures := make([]error, len(reads))
	var wait sync.WaitGroup
	for index, read := range reads {
		wait.Go(func() { failures[index] = read() })
	}
	wait.Wait()
	for _, err := range failures {
		if err != nil {
			return err
		}
	}
	return nil
}

// discoveryPerformerGenders answers the performers' resolved genders.
func (database *Database) discoveryPerformerGenders(ctx context.Context, entities []CatalogEntity) (map[string]string, error) {
	arguments := []any{}
	for index := range entities {
		if entities[index].Kind == CatalogEntityPerformer {
			arguments = append(arguments, entities[index].ID)
		}
	}
	genders := map[string]string{}
	if len(arguments) == 0 {
		return genders, nil
	}
	resolved, resolvedArguments := database.resolvedEntityFieldSQL("entity", "gender")
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(arguments)), ",")
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT entity.id,`+resolved+`
		FROM catalog_entities entity WHERE entity.kind = 'performer' AND entity.id IN (`+placeholders+`)`),
		append(resolvedArguments, arguments...)...)
	if err != nil {
		return nil, fmt.Errorf("resolve discovery performer genders: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, value string
		if err := rows.Scan(&id, &value); err != nil {
			return nil, fmt.Errorf("scan discovery performer gender: %w", err)
		}
		var gender string
		// A value that is not a JSON string is no gender.
		if json.Unmarshal([]byte(value), &gender) == nil {
			if gender = strings.TrimSpace(gender); gender != "" {
				genders[id] = gender
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate discovery performer genders: %w", err)
	}
	return genders, nil
}

// hydrateDiscoverySceneCovers fills each scene's cover by the scene list's
// own binding.
func (database *Database) hydrateDiscoverySceneCovers(ctx context.Context, libraryID string, scenes []Scene) error {
	ids := make([]string, len(scenes))
	for index := range scenes {
		ids[index] = scenes[index].ID
	}
	covers, err := database.loadArtworkStatesWith(ctx, database.sql, ArtworkTargetScene, ids)
	if err != nil {
		return err
	}
	for index := range scenes {
		scenes[index].ArtworkState = "missing"
		if cover := covers[scenes[index].ID]; cover != nil && cover.LibraryID == libraryID {
			scenes[index].ArtworkState, scenes[index].ArtworkAssetID = cover.Status, cover.ID
		}
	}
	return nil
}

// hydrateDiscoverySceneReleaseDates resolves the release date as hydrateSceneMetadata does. A card shows none of the
// other provider fields, and their claims are most of what that reads.
func (database *Database) hydrateDiscoverySceneReleaseDates(ctx context.Context, scenes []Scene) error {
	ids := make([]any, len(scenes))
	byID := make(map[string]*Scene, len(scenes))
	for index := range scenes {
		ids[index], byID[scenes[index].ID] = scenes[index].ID, &scenes[index]
	}
	if err := database.resolveSceneProviderClaims(ctx, ids, byID, []string{"release_date"}); err != nil {
		return err
	}
	return database.applySceneOverrides(ctx, ids, byID)
}

// Read just the effective type for the bounded page without loading playback graphs.
func (database *Database) hydrateDiscoverySceneTypes(ctx context.Context, libraryID string, scenes []Scene) error {
	ids := make([]string, len(scenes))
	for i := range scenes {
		ids[i] = scenes[i].ID
	}
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT scene.id,`+sceneContentTypeSQL+`
 FROM scenes scene WHERE scene.library_id=? AND scene.id=ANY(?::varchar[])`), libraryID, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	types := make(map[string]string, len(scenes))
	for rows.Next() {
		var id, kind string
		if err := rows.Scan(&id, &kind); err != nil {
			return err
		}
		types[id] = kind
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for i := range scenes {
		scenes[i].ContentType = types[scenes[i].ID]
	}
	return nil
}
