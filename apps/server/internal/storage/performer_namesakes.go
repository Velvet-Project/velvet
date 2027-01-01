package storage

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"slices"

	"github.com/Velvet-Project/velvet-server/internal/namekey"
)

type performerNamesakes struct {
	matches []performerProfile
	people  []string // one representative ID per distinct competing StashDB person
}

// performerStashDBNamesakesTx finds competing StashDB people who share a scene with an
// unanchored record. Each side may be credited by a local link or a current cast, on a scene of
// the record's library: the holders and owners it finds are of that library, so a scene of another
// library linked to the record names none of them.
func (database *Database) performerStashDBNamesakesTx(ctx context.Context, tx *sql.Tx, source performerProfile) (performerNamesakes, error) {
	if source.holdsStashDBID() || len(source.keys) == 0 {
		return performerNamesakes{}, nil
	}
	casts, err := database.performerLibraryCastObservationsTx(ctx, tx, source.entity.LibraryID, source.entity.ID)
	if err != nil {
		return performerNamesakes{}, err
	}
	aliases := source.splitAliases()
	held := newSplitHeldIDs(aliases)
	for _, alias := range aliases {
		if key, _ := held.find(alias.namespace, alias.externalID); key != alias.key() {
			continue
		}
		byScene, err := database.providerIDCastObservationsTx(ctx, tx, source.entity.LibraryID,
			catalogMergeAlias{Namespace: alias.namespace, ExternalID: alias.externalID})
		if err != nil {
			return performerNamesakes{}, err
		}
		for scene, observations := range byScene {
			if _, seen := casts[scene]; seen {
				continue
			}
			if slices.ContainsFunc(observations, func(cast performerCastObservation) bool {
				return len(cast.heldIDs(held)) > 0
			}) {
				casts[scene] = observations
			}
		}
	}

	holders, err := database.performerStashDBSceneHoldersTx(ctx, tx, source.entity.LibraryID, source.entity.ID,
		slices.Collect(maps.Keys(casts)))
	if err != nil {
		return performerNamesakes{}, err
	}
	candidates := map[string]bool{} // true if a cast also supplies a matching name
	for _, id := range holders {
		candidates[id] = false
	}
	owners := map[string]string{}
	for _, observations := range casts {
		for _, cast := range observations {
			if !IsStashDBNamespace(cast.providerKey) {
				continue
			}
			for _, credit := range cast.credits {
				if !IsStashDBNamespace(credit.Namespace) || credit.ID == "" {
					continue
				}
				owner, known := owners[credit.ID]
				if !known {
					owner, err = database.providerIDOwnerTx(ctx, tx, source.entity.LibraryID, credit.Namespace, credit.ID)
					if err != nil {
						return performerNamesakes{}, err
					}
					owners[credit.ID] = owner
				}
				if owner != "" {
					candidates[owner] = candidates[owner] || source.keys[namekey.Key(credit.Name)]
				}
			}
		}
	}

	// The candidates are every StashDB holder on those scenes, co-stars included: read their
	// profiles in one batch, not one at a time. A missing one fails either way.
	profiles, err := database.performerProfilesTx(ctx, tx, slices.Collect(maps.Keys(candidates)))
	if err != nil {
		return performerNamesakes{}, err
	}
	var matches []performerProfile
	var entityIDs []string
	for _, id := range slices.Sorted(maps.Keys(candidates)) {
		other := profiles[id]
		if other.entity.Kind != CatalogEntityPerformer || (!candidates[id] && !nameKeysIntersect(source.keys, other.keys)) ||
			performerGendersDiffer(source.gender, other.gender) || birthDatesDiffer(source.birthDate, other.birthDate) {
			continue
		}
		matches = append(matches, other)
		entityIDs = append(entityIDs, id)
	}
	// A lone holder with conflicting IDs follows the provider-ID conflict and split review paths.
	if len(matches) < 2 {
		return performerNamesakes{}, nil
	}
	ids, joins, err := database.performerProviderIDsAndJoinsTx(ctx, tx, source.entity.LibraryID, entityIDs)
	if err != nil {
		return performerNamesakes{}, err
	}
	if distinct, found := performerProviderConflict(ids, joins); found {
		return performerNamesakes{matches: matches, people: distinct.IDs}, nil
	}
	return performerNamesakes{}, nil
}

// performerStashDBSceneHoldersSQL finds the library's StashDB holders linked to a scene of
// castScenes or to a scene of the library linked to the record. The scenes are gathered first and
// their links read by scene: a disjunction of the two sets in the link filter cannot use an index,
// and PostgreSQL scanned every scene link for it. Its arguments are castScenes, the
// record, and the library twice. A nil castScenes is a NULL array, which unnests to no scenes.
const performerStashDBSceneHoldersSQL = `SELECT DISTINCT alias.entity_id
	FROM (SELECT unnest(?::varchar[]) AS scene_id
		UNION SELECT own.scene_id FROM scene_entity_relationships own JOIN scenes scene ON scene.id = own.scene_id
		WHERE own.entity_id = ? AND scene.library_id = ?) wanted
	JOIN scene_entity_relationships link ON link.scene_id = wanted.scene_id
	JOIN catalog_entity_aliases alias ON alias.entity_id = link.entity_id
	WHERE alias.library_id = ? AND (alias.namespace = 'stashdb' OR alias.namespace LIKE 'stash-box:stashdb.org:%')`

func (database *Database) performerStashDBSceneHoldersTx(ctx context.Context, tx *sql.Tx, libraryID, entityID string,
	castScenes []string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, database.bind(performerStashDBSceneHoldersSQL), castScenes, entityID, libraryID, libraryID)
	if err != nil {
		return nil, fmt.Errorf("find StashDB scene credits: %w", err)
	}
	defer rows.Close()
	var holders []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		holders = append(holders, id)
	}
	return holders, rows.Err()
}

// Reuse the result for a performer across the pairs in one check or page.
type performerNamesakeCache map[string]performerNamesakes

func (database *Database) performerNamesakesTx(ctx context.Context, tx *sql.Tx, cache performerNamesakeCache,
	source performerProfile) (performerNamesakes, error) {
	if matches, found := cache[source.entity.ID]; found {
		return matches, nil
	}
	matches, err := database.performerStashDBNamesakesTx(ctx, tx, source)
	if err == nil {
		cache[source.entity.ID] = matches
	}
	return matches, err
}

func ambiguousStashDBPeople(groups ...performerNamesakes) []string {
	var people []string
	for _, group := range groups {
		people = append(people, group.people...)
	}
	slices.Sort(people)
	return slices.Compact(people)
}

func (database *Database) checkPerformerNamesakeMergeTx(ctx context.Context, tx *sql.Tx, destinationID, sourceID string, keepProviderIDsApart bool) error {
	ids := []string{destinationID, sourceID}
	profiles, err := database.performerProfilesTx(ctx, tx, ids)
	if err != nil {
		return err
	}
	if keepProviderIDsApart && tmdbPeopleDiffer(profiles[destinationID], profiles[sourceID]) {
		return ErrTMDBPersonConflict
	}
	for _, id := range ids {
		profile := profiles[id]
		namesakes, err := database.performerStashDBNamesakesTx(ctx, tx, profile)
		if err != nil {
			return err
		}
		if len(namesakes.people) > 0 {
			return ErrPerformerStashDBAmbiguous
		}
	}
	return nil
}
