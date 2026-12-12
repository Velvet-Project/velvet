package storage

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/namekey"
)

// PerformerRepairStudio identifies the credited studio or the network that connects two studios.
type PerformerRepairStudio struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// PerformerNameOnlyRecord summarizes the credits and provider IDs a new performer receives.
type PerformerNameOnlyRecord struct {
	EntityID    string                    `json:"entityId"`
	Name        string                    `json:"name"`
	ProviderIDs []string                  `json:"providerIds"`
	SceneCount  int                       `json:"sceneCount"`
	Studios     []PerformerNameOnlyStudio `json:"studios"`
}

// PerformerNameOnlyStudio is a studio a new record is credited at, with its network when the
// network is another studio (the studio's top-level parent).
type PerformerNameOnlyStudio struct {
	ID      string                 `json:"id"`
	Name    string                 `json:"name"`
	Network *PerformerRepairStudio `json:"network,omitempty"`
}

// PerformerNameOnlyReview is a proposed pair with matching stage names and studio networks.
type PerformerNameOnlyReview struct {
	NewEntityID      string                  `json:"newEntityId"`
	ExistingEntityID string                  `json:"existingEntityId"`
	SharedNetworks   []PerformerRepairStudio `json:"sharedNetworks"`
}

type nameOnlyStudioLink struct {
	studio, network PerformerRepairStudio
}

type nameOnlySceneStudios map[string][]nameOnlyStudioLink

func (database *Database) nameOnlySceneStudiosTx(ctx context.Context, tx *sql.Tx, library string, scenes []string) (nameOnlySceneStudios, error) {
	// Full previews use the library tree once. Applying a reviewed batch only
	// needs its credited studios and their ancestors. UNION stops parent cycles.
	tree := "SELECT id, name, parent_id FROM catalog_entities WHERE library_id = $1 AND kind = 'studio'"
	condition, args := "", []any{library}
	if scenes != nil {
		tree = `SELECT studio.id, studio.name, studio.parent_id FROM scene_entity_relationships link
			JOIN catalog_entities studio ON studio.id=link.entity_id
			WHERE link.scene_id=ANY($2::text[]) AND studio.library_id=$1 AND studio.kind='studio'
			UNION
			SELECT parent.id, parent.name, parent.parent_id FROM studios child
			JOIN catalog_entities parent ON parent.id=child.parent_id
			WHERE parent.library_id=$1 AND parent.kind='studio'`
		condition = " WHERE link.scene_id=ANY($2::text[])"
		args = append(args, scenes)
	}
	rows, err := tx.QueryContext(ctx, `WITH RECURSIVE studios AS (`+tree+`), networks(id, network_id, network_name) AS (
		SELECT studio.id, studio.id, studio.name FROM studios studio
		LEFT JOIN studios parent ON parent.id = studio.parent_id WHERE parent.id IS NULL
		UNION ALL
		SELECT child.id, parent.network_id, parent.network_name
		FROM studios child JOIN networks parent ON child.parent_id = parent.id
	)
	SELECT link.scene_id, studio.id, studio.name, COALESCE(network.network_id, studio.id),
		COALESCE(network.network_name, studio.name)
	FROM studios studio JOIN scene_entity_relationships link ON link.entity_id = studio.id
	JOIN scenes scene ON scene.id = link.scene_id AND scene.library_id = $1
	LEFT JOIN networks network ON network.id = studio.id`+condition, args...)
	if err != nil {
		return nil, fmt.Errorf("read performer repair scene studios: %w", err)
	}
	defer rows.Close()
	studios := nameOnlySceneStudios{}
	for rows.Next() {
		var scene string
		var link nameOnlyStudioLink
		if err := rows.Scan(&scene, &link.studio.ID, &link.studio.Name, &link.network.ID, &link.network.Name); err != nil {
			return nil, err
		}
		studios[scene] = append(studios[scene], link)
	}
	return studios, rows.Err()
}

// Every scene must identify the same single network before two otherwise
// disconnected components can be grouped.
func (studios nameOnlySceneStudios) singleNetwork(scenes []string) string {
	network := ""
	for _, scene := range scenes {
		if len(studios[scene]) == 0 {
			return ""
		}
		for _, link := range studios[scene] {
			if network != "" && link.network.ID != network {
				return ""
			}
			network = link.network.ID
		}
	}
	return network
}

func sortedRepairStudios(studios map[string]PerformerRepairStudio) []PerformerRepairStudio {
	result := make([]PerformerRepairStudio, 0, len(studios))
	for _, id := range slices.Sorted(maps.Keys(studios)) {
		result = append(result, studios[id])
	}
	return result
}

func (studios nameOnlySceneStudios) records(split *PerformerRepairSplit) []PerformerNameOnlyRecord {
	credited := map[string][]string{}
	for _, change := range split.Credits {
		if change.After.Position != nil {
			credited[change.EntityID] = append(credited[change.EntityID], change.SceneID)
		}
	}
	records := make([]PerformerNameOnlyRecord, 0, len(split.NewEntities))
	for i, id := range split.NewEntities {
		group := split.Plan.Groups[i+1]
		direct := map[string]PerformerNameOnlyStudio{}
		for _, scene := range credited[id] {
			for _, link := range studios[scene] {
				studio := PerformerNameOnlyStudio{ID: link.studio.ID, Name: link.studio.Name}
				if link.network.ID != "" && link.network.ID != link.studio.ID {
					network := link.network
					studio.Network = &network
				}
				direct[link.studio.ID] = studio
			}
		}
		credits := make([]PerformerNameOnlyStudio, 0, len(direct))
		for _, studio := range slices.Sorted(maps.Keys(direct)) {
			credits = append(credits, direct[studio])
		}
		records = append(records, PerformerNameOnlyRecord{EntityID: id, Name: group.Name, ProviderIDs: group.IDs,
			SceneCount: len(credited[id]), Studios: credits})
	}
	return records
}

// Find namesakes with current credits in the same networks in one catalog query.
// Exclude new performers from this preview and each detached record's keeper.
func (database *Database) nameOnlyReviewsTx(ctx context.Context, tx *sql.Tx,
	preview *PerformerIdentityRepairPreview, studios nameOnlySceneStudios) ([]PerformerNameOnlyReview, error) {
	type detached struct {
		id, keeper string
	}
	type studioName struct{ name, network string }
	created := map[string]bool{}
	detachedNames := map[string]bool{}
	detachedNetworks := map[studioName][]detached{}
	for _, action := range preview.Actions {
		if action.Split == nil {
			continue
		}
		for _, id := range action.Split.NewEntities {
			created[id] = true
		}
		if action.Kind != performerNameOnlyDetach {
			continue
		}
		names := map[string]string{}
		for _, record := range action.Split.NameOnlyRecords {
			names[record.EntityID] = namekey.Key(record.Name)
		}
		seen := map[[2]string]bool{}
		for _, change := range action.Split.Credits {
			name, isNew := names[change.EntityID]
			if !isNew || change.After.Position == nil {
				continue
			}
			for _, link := range studios[change.SceneID] {
				pair := [2]string{change.EntityID, link.network.ID}
				if !seen[pair] {
					seen[pair] = true
					detachedNames[name] = true
					key := studioName{name, link.network.ID}
					detachedNetworks[key] = append(detachedNetworks[key], detached{change.EntityID, action.Split.Plan.EntityID})
				}
			}
		}
	}
	if len(detachedNames) == 0 {
		return nil, nil
	}
	ready, err := database.nameMatchKeysReady(ctx, tx)
	if err != nil {
		return nil, err
	}
	match := "performer.match_key = ANY(CAST(? AS text[]))"
	matching := slices.Sorted(maps.Keys(detachedNames))
	if !ready {
		// Older catalog rows may still have a missing or obsolete match key.
		// Normalize the names once, then look up credits only for matches.
		names, err := tx.QueryContext(ctx, database.bind(`SELECT id, name FROM catalog_entities
			WHERE library_id = ? AND kind = 'performer'`), preview.LibraryID)
		if err != nil {
			return nil, err
		}
		defer names.Close()
		matching = make([]string, 0)
		match = "performer.id = ANY(CAST(? AS text[]))"
		for names.Next() {
			var id, name string
			if err := names.Scan(&id, &name); err != nil {
				return nil, err
			}
			if !created[id] && detachedNames[namekey.Key(name)] {
				matching = append(matching, id)
			}
		}
		if err := names.Err(); err != nil {
			return nil, err
		}
	}
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT performer.id, performer.name, credit.scene_id
		FROM catalog_entities performer JOIN scene_entity_relationships credit ON credit.entity_id = performer.id
		WHERE performer.library_id = ? AND performer.kind = 'performer' AND `+match), preview.LibraryID, matching)
	if err != nil {
		return nil, fmt.Errorf("find performer review candidates by name and scene: %w", err)
	}
	defer rows.Close()
	type pair struct{ newID, existing string }
	matches := map[pair]map[string]PerformerRepairStudio{}
	keepers := map[string]string{}
	nameKeys := map[string]string{}
	for rows.Next() {
		var existing, name, scene string
		if err := rows.Scan(&existing, &name, &scene); err != nil {
			return nil, err
		}
		if created[existing] {
			continue
		}
		key, known := nameKeys[existing]
		if !known {
			key = namekey.Key(name)
			nameKeys[existing] = key
		}
		for _, link := range studios[scene] {
			for _, candidate := range detachedNetworks[studioName{key, link.network.ID}] {
				if existing == candidate.keeper {
					continue
				}
				key := pair{candidate.id, existing}
				if matches[key] == nil {
					matches[key] = map[string]PerformerRepairStudio{}
				}
				matches[key][link.network.ID] = link.network
				keepers[candidate.id] = candidate.keeper
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// The new UUIDs have no history yet. Carry each keeper's earlier
	// separation from its namesake forward to the proposed pair, deciding
	// every pair from one read of the decisions.
	ordered := slices.SortedFunc(maps.Keys(matches), func(a, b pair) int {
		if order := strings.Compare(a.newID, b.newID); order != 0 {
			return order
		}
		return strings.Compare(a.existing, b.existing)
	})
	checks := make([][2]string, 0, len(ordered))
	for _, pair := range ordered {
		checks = append(checks, [2]string{keepers[pair.newID], pair.existing})
	}
	separated, err := database.performerPairsSeparatedTx(ctx, tx, checks, true, "")
	if err != nil {
		return nil, err
	}
	var reviews []PerformerNameOnlyReview
	for index, pair := range ordered {
		if !separated[checks[index]] {
			reviews = append(reviews, PerformerNameOnlyReview{NewEntityID: pair.newID, ExistingEntityID: pair.existing,
				SharedNetworks: sortedRepairStudios(matches[pair])})
		}
	}
	return reviews, nil
}

// proposeNameOnlyReviewsTx records the reviews as possible-same-performer items, each naming the
// split event that created its new performer (events, by new performer), so undoing that split
// removes exactly its suggestions.
func (database *Database) proposeNameOnlyReviewsTx(ctx context.Context, tx *sql.Tx, reviews []PerformerNameOnlyReview,
	events map[string]string, now time.Time) error {
	if len(reviews) == 0 {
		return nil
	}
	ids := make([]string, 0, len(reviews)*2)
	for _, review := range reviews {
		ids = append(ids, review.NewEntityID, review.ExistingEntityID)
	}
	profiles, err := database.performerProfilesTx(ctx, tx, ids)
	if err != nil {
		return err
	}
	proposals := make([]performerIdentityProposal, 0, len(reviews))
	for _, review := range reviews {
		ids := []string{review.NewEntityID, review.ExistingEntityID}
		slices.Sort(ids)
		first, second := profiles[ids[0]], profiles[ids[1]]
		evidence := performerIdentityEvidence{
			Rule: performerNameOnlyDetach, LocalEntityIDs: ids, NameKeys: []string{namekey.Key(first.entity.Name)},
			Corroborations: []string{}, Contradictions: []string{}, StudioNetworks: review.SharedNetworks,
			Entities: []performerIdentityEntityRef{first.reference(), second.reference()},
		}
		if event := events[review.NewEntityID]; event != "" {
			evidence.SplitEventIDs = []string{event}
		}
		proposals = append(proposals, performerIdentityProposal{first, second, evidence})
	}
	return database.proposePerformerIdentitiesTx(ctx, tx, proposals, now)
}
