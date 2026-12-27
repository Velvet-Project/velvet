package storage

import (
	"context"
	"fmt"
	"slices"
)

// followMerges adds, to each list of blocked scenes and of blocked performers, studios or tags, the ones they were
// merged into since: a client keeps the ID it blocked, and that one has nothing left to hide. It reads only when
// something is blocked. A merge that was undone no longer counts.
func (database *Database) followMerges(ctx context.Context, scenes *[]string, entities ...*[]string) error {
	asked := []string{}
	for _, list := range entities {
		asked = append(asked, *list...)
	}
	if len(*scenes)+len(asked) == 0 {
		return nil
	}
	// UNION ends a circle of merges.
	rows, err := database.sql.QueryContext(ctx, `WITH RECURSIVE
		entity(asked,id) AS (SELECT blocked,blocked FROM unnest($1::varchar[]) blocked
			UNION SELECT entity.asked,merged.destination_id FROM entity
			JOIN catalog_entity_merge_events merged ON merged.source_id=entity.id AND merged.reversed_at=''),
		scene(asked,id) AS (SELECT blocked,blocked FROM unnest($2::varchar[]) blocked
			UNION SELECT scene.asked,merged.canonical_scene_id FROM scene
			JOIN scene_identity_merges merged ON merged.source_scene_id=scene.id)
		SELECT asked,id FROM entity WHERE asked<>id UNION ALL SELECT asked,id FROM scene WHERE asked<>id`, asked, *scenes)
	if err != nil {
		return fmt.Errorf("follow merges of blocked items: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, into string
		if err := rows.Scan(&id, &into); err != nil {
			return fmt.Errorf("scan merge of a blocked item: %w", err)
		}
		for _, list := range append(slices.Clone(entities), scenes) {
			if slices.Contains(*list, id) && !slices.Contains(*list, into) {
				*list = append(slices.Clone(*list), into)
			}
		}
	}
	return rows.Err()
}

// followed are the blocks with what the blocked items were merged into.
func (blocks ContentBlocks) followed(ctx context.Context, database *Database) (ContentBlocks, error) {
	err := database.followMerges(ctx, &blocks.SceneIDs, &blocks.EntityIDs)
	return blocks, err
}

// FollowedCatalogEntityIDs are the performers, studios or tags a viewer blocked, with what they were merged into.
func (database *Database) FollowedCatalogEntityIDs(ctx context.Context, ids []string) ([]string, error) {
	err := database.followMerges(ctx, &[]string{}, &ids)
	return ids, err
}
