package storage

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"golang.org/x/sync/errgroup"
)

// Related scenes start from what a scene has: the newest scenes of each of its
// performers and studios, then of its rarest tags. Those rank highest. The
// newest scenes sharing anything at all, as a common tag makes them, are only
// the newest of the library.
const (
	relatedRelations = 10
	relatedNewest    = 24
	// Unavailable scenes are replaced by the relation's next older ones, twice
	// as many each time: up to 360 scenes of a relation are looked at.
	relatedReads = 4
	// relatedChecks bounds the availability checks of one request.
	relatedChecks = 480
)

// RelatedScenes checks, replaces and fills up the candidates of one scene.
type RelatedScenes interface {
	// Check reads when scenes changed and all their credits. It names those that
	// cannot be shown and returns older scenes in their place.
	Check(ctx context.Context, scenes []*Scene) (gone map[string]bool, older []Scene, err error)
	// Older returns the next older scenes of every relation that has more.
	Older(ctx context.Context) ([]Scene, error)
	// Exhausted reports that no more scenes may be checked for this request.
	Exhausted() bool
	// Late counts the reads that ran out of time and brought nothing.
	Late() int
	// Recent reads the newest scenes that can be shown.
	Recent(ctx context.Context) ([]Scene, error)
	// Credits reads all performers, studios and tags of scenes in place.
	Credits(ctx context.Context, scenes []*Scene) error
}

type relatedSource struct {
	database    *Database
	seed        Scene
	libraryID   string
	eligibility string
	relations   []relatedRelation
	of          map[string][]int // a candidate's relations
	checked     int
	late        int
}

type relatedRelation struct {
	id     string
	oldest string // the last scene read, or a value above every ID
	reads  int
	done   bool
}

func (database *Database) newRelatedSource(seed Scene, frequency map[string]int, eligibility string) *relatedSource {
	source := &relatedSource{database: database, seed: seed, libraryID: seed.LibraryID, eligibility: eligibility, of: map[string][]int{}}
	tags := slices.Clone(seed.Tags)
	slices.SortStableFunc(tags, func(a, b SceneEntitySummary) int {
		return cmp.Or(frequency[a.ID]-frequency[b.ID], cmp.Compare(a.ID, b.ID))
	})
	for _, entity := range slices.Concat(seed.Performers, seed.Studios, tags) {
		if len(source.relations) < relatedRelations {
			source.relations = append(source.relations, relatedRelation{id: entity.ID, oldest: "zzzz"})
		}
	}
	return source
}

// newest reads the first candidates.
func (source *relatedSource) newest(ctx context.Context) ([]Scene, error) {
	every := make([]int, len(source.relations))
	for i := range every {
		every[i] = i
	}
	return source.next(ctx, every)
}

// next reads the next older scenes of some relations and returns those not seen
// yet, with the credits they share with the context. A relation that runs out
// of time brings nothing; the others still count.
func (source *relatedSource) next(ctx context.Context, relations []int) ([]Scene, error) {
	found := make([][]string, len(relations))
	late := make([]bool, len(relations))
	var workers errgroup.Group
	workers.SetLimit(2)
	for i, index := range relations {
		relation := source.relations[index]
		workers.Go(func() error {
			readCtx, cancel := context.WithTimeout(ctx, 750*time.Millisecond)
			defer cancel()
			var err error
			found[i], err = source.links(readCtx, relation)
			if OutOfTime(readCtx, err) {
				late[i], err = true, nil
			}
			return err
		})
	}
	if err := workers.Wait(); err != nil {
		return nil, err
	}
	var scenes []Scene
	for i, index := range relations {
		relation := &source.relations[index]
		if late[i] {
			source.late++
			relation.done = true
			continue
		}
		relation.reads++
		if len(found[i]) > 0 {
			relation.oldest = found[i][len(found[i])-1]
		}
		relation.done = relation.reads == relatedReads || len(found[i]) < relatedNewest<<(relation.reads-1)
		for _, id := range found[i] {
			if source.of[id] == nil {
				scenes = append(scenes, Scene{ID: id, LibraryID: source.libraryID})
			}
			source.of[id] = append(source.of[id], index)
		}
	}
	return scenes, source.database.hydrateSharedEntities(ctx, source.seed, scenes)
}

// Scene IDs start with the time the scene was made, so the entity index alone
// gives the newest.
const relatedLinksSQL = `SELECT scene_id FROM scene_entity_relationships WHERE entity_id=? AND scene_id<? AND scene_id<>? ORDER BY scene_id DESC LIMIT ?`

func (source *relatedSource) links(ctx context.Context, relation relatedRelation) ([]string, error) {
	rows, err := source.database.sql.QueryContext(ctx, source.database.bind(relatedLinksSQL), relation.id, relation.oldest, source.seed.ID, relatedNewest<<relation.reads)
	if err != nil {
		return nil, fmt.Errorf("read related scenes: %w", err)
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// Check finds scenes without an available file, of another video type or merged
// away. Checking each candidate would read several pages for hundreds of scenes, so only the
// best ranked are checked, and older scenes of the same relations replace the
// ones that fail.
func (source *relatedSource) Check(ctx context.Context, scenes []*Scene) (gone map[string]bool, older []Scene, err error) {
	ids, byID := make([]string, len(scenes)), make(map[string]*Scene, len(scenes))
	gone = map[string]bool{}
	for i, scene := range scenes {
		ids[i], byID[scene.ID], gone[scene.ID] = scene.ID, scene, true
	}
	source.checked += len(ids)
	rows, err := source.database.sql.QueryContext(ctx, source.database.bind(`SELECT s.id,s.updated_at`+source.eligibility+` AND s.id=ANY(?::varchar[])`), source.libraryID, ids)
	if err != nil {
		return nil, nil, fmt.Errorf("check related scenes: %w", err)
	}
	defer rows.Close()
	shown := []*Scene{}
	for rows.Next() {
		var id, updated string
		if err := rows.Scan(&id, &updated); err != nil {
			return nil, nil, err
		}
		scene := byID[id]
		if scene.UpdatedAt, err = parseTime(updated); err != nil {
			return nil, nil, err
		}
		delete(gone, id)
		shown = append(shown, scene)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("check related scenes: %w", err)
	}
	if err := source.database.recommendationCredits(ctx, shown); err != nil {
		return nil, nil, err
	}
	short := []int{}
	for id := range gone {
		for _, index := range source.of[id] {
			if !source.relations[index].done && !slices.Contains(short, index) {
				short = append(short, index)
			}
		}
	}
	if len(short) > 0 {
		slices.Sort(short)
		older, err = source.next(ctx, short)
	}
	return gone, older, err
}

func (source *relatedSource) Older(ctx context.Context) ([]Scene, error) {
	for {
		open := []int{}
		for i, relation := range source.relations {
			if !relation.done {
				open = append(open, i)
			}
		}
		if len(open) == 0 {
			return nil, nil
		}
		if scenes, err := source.next(ctx, open); err != nil || len(scenes) > 0 {
			return scenes, err
		}
	}
}

func (source *relatedSource) Exhausted() bool { return source.checked >= relatedChecks }

func (source *relatedSource) Late() int { return source.late }

func (source *relatedSource) Recent(ctx context.Context) ([]Scene, error) {
	rows, err := source.database.sql.QueryContext(ctx, source.database.bind(`SELECT s.id,s.updated_at`+source.eligibility+` AND s.id<>? ORDER BY s.created_at DESC,s.id DESC LIMIT 128`),
		source.libraryID, source.seed.ID)
	if err != nil {
		return nil, fmt.Errorf("read recent scenes: %w", err)
	}
	defer rows.Close()
	scenes := []Scene{}
	for rows.Next() {
		scene := Scene{LibraryID: source.libraryID}
		var updated string
		if err := rows.Scan(&scene.ID, &updated); err != nil {
			return nil, err
		}
		if scene.UpdatedAt, err = parseTime(updated); err != nil {
			return nil, err
		}
		scenes = append(scenes, scene)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return scenes, source.database.hydrateSharedEntities(ctx, source.seed, scenes)
}

func (source *relatedSource) Credits(ctx context.Context, scenes []*Scene) error {
	return source.database.recommendationCredits(ctx, scenes)
}
