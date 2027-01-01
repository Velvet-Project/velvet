package storage

import (
	"context"
	"fmt"
	"time"
)

const maximumInterestEntities = 64

func sceneInterestCapability(capabilities MetadataProviderCapabilities) bool {
	return capabilities.SceneInterest
}

// RecordMetadataInterest queues a refresh, for each on-interest provider in
// which an entity has an alias, of entities someone just looked at.
// TMDB can also propose unlinked performers for review. A
// provider that fetched the entity within its interval, or already has an
// interest refresh queued, is left alone. A SceneInterest provider refreshes
// scenes on interest, never the entities a page shows.
func (database *Database) RecordMetadataInterest(ctx context.Context, entityIDs []string, now time.Time) error {
	sceneInterest, sceneInterestArguments := metadataCapabilitySQL("p", sceneInterestCapability)
	seen := map[string]struct{}{}
	for _, entityID := range entityIDs {
		if _, duplicate := seen[entityID]; duplicate || entityID == "" || len(seen) >= maximumInterestEntities {
			continue
		}
		seen[entityID] = struct{}{}
		_, err := database.sql.ExecContext(ctx, database.bind(`INSERT INTO metadata_provider_refresh_targets
			(provider_id,library_id,entity_id,next_refresh_at,updated_at,purpose)
			SELECT p.id,p.library_id,e.id,?,?,'interest' FROM catalog_entities e
			JOIN metadata_providers p ON p.library_id=e.library_id
			WHERE e.id=? AND p.enabled=? AND p.outbound_enabled=? AND p.refresh_policy=?
			AND NOT `+sceneInterest+`
			AND ((e.kind='performer' AND `+tmdbPluginSQL("p")+`) OR
				(NOT `+filmProviderSQL("p")+` AND EXISTS (SELECT 1 FROM catalog_entity_aliases a WHERE a.entity_id=e.id AND a.namespace=p.provider_key)))
			ON CONFLICT (provider_id,entity_id) DO UPDATE SET next_refresh_at=excluded.next_refresh_at,
			updated_at=excluded.updated_at,purpose='interest'
			WHERE metadata_provider_refresh_targets.next_refresh_at<=excluded.next_refresh_at
			AND metadata_provider_refresh_targets.purpose<>'interest'`),
			append([]any{formatTime(now), formatTime(now), entityID, true, true, MetadataRefreshPolicyOnInterest},
				sceneInterestArguments...)...)
		if err != nil {
			return fmt.Errorf("record metadata interest: %w", err)
		}
	}
	return nil
}

// RecordSceneMetadataInterest records interest in a scene linked to a
// SceneInterest provider, and in its performers.
func (database *Database) RecordSceneMetadataInterest(ctx context.Context, sceneID string, now time.Time) error {
	// SceneInterest providers refresh known identities after playback;
	// unmatched scenes never enroll in a background title search.
	sceneInterest, sceneInterestArguments := metadataCapabilitySQL("p", sceneInterestCapability)
	_, err := database.sql.ExecContext(ctx, database.bind(`INSERT INTO metadata_provider_refresh_targets
		(provider_id,library_id,entity_id,next_refresh_at,updated_at,purpose)
		SELECT p.id,p.library_id,s.id,?,?,'interest' FROM scenes s
		JOIN metadata_providers p ON p.library_id=s.library_id
		WHERE s.id=? AND p.enabled=? AND p.outbound_enabled=? AND p.refresh_policy=?
		AND `+sceneInterest+`
		AND EXISTS (SELECT 1 FROM scene_external_aliases a WHERE a.scene_id=s.id AND a.namespace=p.provider_key)
		ON CONFLICT (provider_id,entity_id) DO UPDATE SET next_refresh_at=excluded.next_refresh_at,
		updated_at=excluded.updated_at,purpose='interest'
		WHERE metadata_provider_refresh_targets.next_refresh_at<=excluded.next_refresh_at
		AND metadata_provider_refresh_targets.purpose<>'interest'`),
		append([]any{formatTime(now), formatTime(now), sceneID, true, true, MetadataRefreshPolicyOnInterest},
			sceneInterestArguments...)...)
	if err != nil {
		return fmt.Errorf("record scene metadata interest: %w", err)
	}
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT relationship.entity_id
		FROM scene_entity_relationships relationship JOIN catalog_entities entity ON entity.id=relationship.entity_id
		WHERE relationship.scene_id=? AND entity.kind=? ORDER BY relationship.position,relationship.entity_id`),
		sceneID, CatalogEntityPerformer)
	if err != nil {
		return fmt.Errorf("list scene performers for interest: %w", err)
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return fmt.Errorf("scan scene performer for interest: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("iterate scene performers for interest: %w", err)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	return database.RecordMetadataInterest(ctx, ids, now)
}

// RequeueMetadataInterest queues an interest refresh at dueAt regardless of
// freshness. Core uses it to continue a website gallery walk.
func (database *Database) RequeueMetadataInterest(ctx context.Context, providerID, entityID string, dueAt time.Time) error {
	_, err := database.sql.ExecContext(ctx, database.bind(`INSERT INTO metadata_provider_refresh_targets
		(provider_id,library_id,entity_id,next_refresh_at,updated_at,purpose)
		SELECT p.id,p.library_id,?,?,?,'interest' FROM metadata_providers p WHERE p.id=?
		ON CONFLICT (provider_id,entity_id) DO UPDATE SET next_refresh_at=excluded.next_refresh_at,
		updated_at=excluded.updated_at,purpose='interest'`), entityID, formatTime(dueAt), formatTime(dueAt), providerID)
	if err != nil {
		return fmt.Errorf("requeue metadata interest: %w", err)
	}
	return nil
}
