package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/Velvet-Project/velvet-server/internal/contentcategory"
)

// RecommendationSnapshot holds transient catalog facts and source provenance.
// Optional account retrieval never persists this snapshot or its source choices.
type RecommendationSnapshot struct {
	SourceFailures int
	// RelatedLate: a source of a performer's related scenes ran out of time.
	RelatedLate  bool `json:"-"`
	Scenes       []Scene
	Context      *Scene
	Sources      map[string][]string
	TagFrequency map[string]int
	// Credits reads the performers, studios and tags of Scenes in place. It is
	// set when a performer's candidates carry only those they share with Context.
	Credits func(context.Context, []*Scene) error `json:"-"`
	// Related checks and replaces the candidates of a scene context, which carry
	// only the credits they share with Context.
	Related RelatedScenes `json:"-"`
}

// RecommendationQuery selects one bounded candidate retrieval. At most one of
// SceneID and PerformerID names the context. EntityIDs are transient favorite
// seeds that live only for one request.
type RecommendationQuery struct {
	// RankingOnly defers card summaries until after paging.
	RankingOnly bool
	// Reserve is the part of the request's time that a performer's sources
	// leave for ranking and loading the returned page.
	Reserve     time.Duration
	LibraryID   string
	SceneID     string
	PerformerID string
	Seed        string
	Video       string
	EntityIDs   []string
	// Category drops candidates the content category hides. It does not
	// change a performer context, which is read from all of the performer's
	// eligible scenes.
	Category contentcategory.Category
}

// Performer context bounds: how many of the performer's newest eligible scenes
// are aggregated, how many of the most frequent co-performers, studios and tags
// drive retrieval, and how many of each one's newest scenes it contributes.
const (
	performerSeedScenes        = 40
	performerContextPerformers = 3
	performerContextStudios    = 2
	performerContextTags       = 3
	performerRelatedPerEntity  = 24
)

// RecommendationCandidates queries independent bounded sources across the library.
// UUID pivot sampling avoids ORDER BY RANDOM() and makes exploration reproducible.
// A performer context retrieves related candidates only (no recent or
// exploration padding) and never returns a scene that features the performer.
func (database *Database) RecommendationCandidates(ctx context.Context, query RecommendationQuery) (RecommendationSnapshot, error) {
	libraryID, sceneID, video := query.LibraryID, query.SceneID, query.Video
	result := RecommendationSnapshot{Sources: map[string][]string{}, TagFrequency: map[string]int{}}
	if _, err := database.GetLibrary(ctx, libraryID); err != nil {
		return result, err
	}
	if sceneID != "" {
		seed, err := database.recommendationScene(ctx, libraryID, sceneID)
		if err != nil {
			return result, err
		}
		result.Context = &seed
	}
	eligibility := ` FROM scenes s WHERE s.library_id=? AND NOT EXISTS (SELECT 1 FROM scene_identity_merges m WHERE m.source_scene_id=s.id)
 AND EXISTS (SELECT 1 FROM editions e JOIN presentations p ON p.edition_id=e.id JOIN renditions r ON r.presentation_id=p.id
 JOIN file_locations f ON f.blob_id=r.blob_id AND f.library_id=s.library_id AND f.available=TRUE
 JOIN library_sources source ON source.id=f.source_id AND source.enabled=TRUE WHERE e.scene_id=s.id`
	if video == "vr" {
		eligibility += ` AND ` + strings.ReplaceAll(presentationIsVRSQL, "video_presentation.", "p.")
	} else if video == "flat" {
		eligibility += ` AND NOT (` + strings.ReplaceAll(presentationIsVRSQL, "video_presentation.", "p.") + `)`
	}
	eligibility += `)`
	if result.Context != nil {
		if err := database.relatedTagFrequency(ctx, result.Context.Tags, result.TagFrequency); err != nil {
			return result, err
		}
		source := database.newRelatedSource(*result.Context, result.TagFrequency, eligibility)
		result.Related = source
		scenes, err := source.newest(ctx)
		if err != nil {
			return result, err
		}
		result.Scenes = scenes
		for _, scene := range scenes {
			result.Sources[scene.ID] = []string{"related"}
		}
		sortRecommendationScenes(result.Scenes)
		return result, nil
	}
	if _, ok := contentcategory.Parse(string(query.Category)); !ok {
		return result, fmt.Errorf("recommendation category %q is not valid", query.Category)
	}
	// Every candidate source applies the category before its LIMIT, so a
	// filtered source still returns its full bound.
	category := sceneContentCategorySQL(query.Category, "s")
	ids := []string{}
	rankingOnly := query.RankingOnly
	var sourceError error
	type sourceRead struct {
		source     string
		candidates []recommendationCandidate
		err        error
		late       bool
	}
	var reads []*sourceRead
	// Run at most two source queries per Home request. Merge in declaration
	// order so completion timing never changes provenance or cursor hashes.
	var workers errgroup.Group
	workers.SetLimit(2)
	sourcesCtx, sourceTime := ctx, 750*time.Millisecond
	if query.PerformerID != "" {
		sourceTime = 2 * time.Second
	}
	if deadline, ok := ctx.Deadline(); ok && query.Reserve > 0 {
		var cancel context.CancelFunc
		sourcesCtx, cancel = context.WithDeadline(ctx, deadline.Add(-query.Reserve))
		defer cancel()
	}
	read := func(source string, load func(context.Context) ([]recommendationCandidate, error)) {
		read := &sourceRead{source: source}
		reads = append(reads, read)
		run := func() {
			sourceCtx, cancel := context.WithTimeout(sourcesCtx, sourceTime)
			defer cancel()
			read.candidates, read.err = load(sourceCtx)
			read.late = OutOfTime(sourceCtx, read.err)
		}
		if rankingOnly {
			workers.Go(func() error { run(); return nil })
		} else {
			run()
		}
	}
	collect := func(source, condition, order string, args ...any) {
		read(source, func(ctx context.Context) ([]recommendationCandidate, error) {
			return database.recommendationSource(ctx, "SELECT s.id,s.updated_at"+eligibility+category+condition+" ORDER BY "+order, append([]any{libraryID}, args...)...)
		})
	}
	merge := func() error {
		_ = workers.Wait()
		for _, read := range reads {
			if read.err != nil {
				result.SourceFailures++
				sourceError = read.err
				if read.source == "related" && read.late {
					result.RelatedLate = true
				}
				continue
			}
			for _, row := range read.candidates {
				id := row.id
				if _, ok := result.Sources[id]; !ok {
					ids = append(ids, id)
					if rankingOnly {
						result.Scenes = append(result.Scenes, Scene{ID: id, LibraryID: libraryID, UpdatedAt: row.updated})
					}
				}
				if !slices.Contains(result.Sources[id], read.source) {
					result.Sources[id] = append(result.Sources[id], read.source)
				}
			}
		}
		if len(ids) == 0 {
			return sourceError
		}
		return nil
	}
	if query.PerformerID != "" {
		performerContext, err := database.performerRecommendationContext(ctx, eligibility, query)
		if err != nil {
			return result, err
		}
		result.Context = &performerContext
		// One bounded query per connection, as each one reads that
		// connection's newest scenes; the performer's own scenes never qualify.
		for _, entity := range slices.Concat(performerContext.Performers, performerContext.Studios, performerContext.Tags) {
			read("related", func(ctx context.Context) ([]recommendationCandidate, error) {
				return database.newestEntityScenes(ctx, entity.ID, performerRelatedPerEntity, eligibility+category+
					` AND NOT EXISTS (SELECT 1 FROM scene_entity_relationships own WHERE own.scene_id=s.id AND own.entity_id=?)`, libraryID, query.PerformerID)
			})
		}
		if err := merge(); err != nil {
			return result, err
		}
		if rankingOnly {
			result.Credits = database.recommendationCredits
			err = database.hydrateSharedEntities(ctx, performerContext, result.Scenes)
		} else {
			err = database.hydrateRecommendationScenes(ctx, libraryID, ids, &result)
		}
		if err != nil {
			return result, err
		}
		if err := database.relatedTagFrequency(ctx, performerContext.Tags, result.TagFrequency); err != nil {
			return result, err
		}
		sortRecommendationScenes(result.Scenes)
		return result, nil
	}
	if entityIDs := query.EntityIDs; len(entityIDs) > 0 {
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(entityIDs)), ",")
		values := make([]any, len(entityIDs))
		for i, id := range entityIDs {
			values[i] = id
		}
		collect("favorites", ` AND EXISTS (SELECT 1 FROM scene_entity_relationships rel WHERE rel.scene_id=s.id AND rel.entity_id IN (`+placeholders+`))`, `s.created_at DESC,s.id DESC LIMIT 96`, values...)
	}
	collect("recent", "", `s.created_at DESC,s.id DESC LIMIT 128`)
	sum := sha256.Sum256([]byte(query.Seed))
	pivot := fmt.Sprintf("%x-%x-%x-%x-%x", sum[:4], sum[4:6], sum[6:8], sum[8:10], sum[10:16])
	collect("exploration", ` AND s.id>=?`, `s.id ASC LIMIT 64`, pivot)
	collect("exploration", ` AND s.id<?`, `s.id DESC LIMIT 64`, pivot)
	if err := merge(); err != nil {
		return result, err
	}
	if rankingOnly {
		// Rank uses relationships, provenance and IDs. Metadata, projections,
		// artwork and rendition selection are needed only for displayed cards.
		if err := database.hydrateRankingEntities(ctx, libraryID, &result); err != nil {
			return result, err
		}
	} else if err := database.hydrateRecommendationScenes(ctx, libraryID, ids, &result); err != nil {
		return result, err
	}
	sortRecommendationScenes(result.Scenes)
	return result, nil
}

type recommendationCandidate struct {
	id      string
	updated time.Time
}

// recommendationSource reads the IDs and change times that a statement selects.
func (database *Database) recommendationSource(ctx context.Context, statement string, values ...any) ([]recommendationCandidate, error) {
	rows, err := database.sql.QueryContext(ctx, database.bind(statement), values...)
	if err != nil {
		return nil, fmt.Errorf("retrieve recommendation source: %w", err)
	}
	defer rows.Close()
	var candidates []recommendationCandidate
	for rows.Next() {
		var row recommendationCandidate
		var updated string
		if err := rows.Scan(&row.id, &updated); err != nil {
			return nil, err
		}
		if row.updated, err = parseTime(updated); err != nil {
			return nil, err
		}
		candidates = append(candidates, row)
	}
	return candidates, rows.Err()
}

// How many links of an entity one statement may walk: at first, and at most.
const (
	newestLinksFirst = 96
	newestLinksMost  = 384
)

// newestEntityScenes reads an entity's newest scenes that pass a filter: its
// links from the newest scene ID down, each scene checked until limit passed.
// Scene IDs start with the time the scene was made. Ordered by created_at
// instead, every scene of the entity would be checked before the first is left
// out, thousands for a popular one.
func (database *Database) newestEntityScenes(ctx context.Context, entityID string, limit int, filter string, values ...any) ([]recommendationCandidate, error) {
	var candidates []recommendationCandidate
	// Above every ID.
	before := "zzzz"
	for links := newestLinksFirst; ; links = min(links*2, newestLinksMost) {
		arguments := append([]any{entityID, before, links}, values...)
		found, err := database.recommendationSource(ctx, newestEntityScenesSQL(filter), append(arguments, limit-len(candidates))...)
		if err != nil {
			return nil, err
		}
		if candidates = append(candidates, found...); len(candidates) == limit {
			return candidates, nil
		}
		// All of these links were walked. The last one is where the next begin.
		err = database.sql.QueryRowContext(ctx, database.bind(`SELECT scene_id FROM scene_entity_relationships WHERE entity_id=? AND scene_id<? ORDER BY scene_id DESC OFFSET ? LIMIT 1`),
			entityID, before, links-1).Scan(&before)
		if errors.Is(err, sql.ErrNoRows) {
			return candidates, nil
		}
		if err != nil {
			return nil, fmt.Errorf("read an entity's next scenes: %w", err)
		}
	}
}

// newestEntityScenesSQL walks some links of an entity. The links have a limit of
// their own: with one only around the whole, PostgreSQL plans to read every
// link, which at its default page cost means the whole table. Each scene is
// checked by its ID alone, and the walk ends when enough passed. Binds the
// entity, the ID to start below, the links, the filter's values and the limit.
func newestEntityScenesSQL(filter string) string {
	return `SELECT s.id,s.updated_at FROM (SELECT scene_id FROM scene_entity_relationships WHERE entity_id=? AND scene_id<? ORDER BY scene_id DESC LIMIT ?) newest
 CROSS JOIN LATERAL (SELECT s.id,s.updated_at` + filter + ` AND s.id=newest.scene_id OFFSET 0) s ORDER BY newest.scene_id DESC LIMIT ?`
}

// recommendationScene reads what related scenes are ranked against: the scene's credits.
func (database *Database) recommendationScene(ctx context.Context, libraryID, sceneID string) (Scene, error) {
	scenes := []Scene{{ID: sceneID, LibraryID: libraryID}}
	var updated string
	err := database.sql.QueryRowContext(ctx, database.bind(`SELECT s.updated_at FROM scenes s WHERE s.id=? AND s.library_id=?
 AND NOT EXISTS (SELECT 1 FROM scene_identity_merges m WHERE m.source_scene_id=s.id)`), sceneID, libraryID).Scan(&updated)
	if errors.Is(err, sql.ErrNoRows) {
		return scenes[0], ErrSceneNotFound
	}
	if err != nil {
		return scenes[0], fmt.Errorf("read recommendation scene: %w", err)
	}
	if scenes[0].UpdatedAt, err = parseTime(updated); err != nil {
		return scenes[0], err
	}
	err = database.hydrateSceneEntitySummaries(ctx, scenes)
	return scenes[0], err
}

// hydrateSharedEntities gives each candidate only the performers, studios and
// tags it shares with the context, whose names and kinds are known already.
// They decide the score. The other credits of up to 448 scenes are hundreds of
// entities, each possibly on a page of its own; they are read for the few scenes
// that are compared for variety.
func (database *Database) hydrateSharedEntities(ctx context.Context, seed Scene, scenes []Scene) error {
	known := map[string]SceneEntitySummary{}
	kinds := map[string]func(*Scene) *[]SceneEntitySummary{}
	entities := []string{}
	for _, list := range []func(*Scene) *[]SceneEntitySummary{
		func(s *Scene) *[]SceneEntitySummary { return &s.Performers },
		func(s *Scene) *[]SceneEntitySummary { return &s.Studios },
		func(s *Scene) *[]SceneEntitySummary { return &s.Tags },
	} {
		for _, entity := range *list(&seed) {
			known[entity.ID], kinds[entity.ID] = entity, list
			entities = append(entities, entity.ID)
		}
	}
	ids := make([]string, len(scenes))
	byID := make(map[string]*Scene, len(scenes))
	for i := range scenes {
		scene := &scenes[i]
		scene.Performers, scene.Studios, scene.Tags = []SceneEntitySummary{}, []SceneEntitySummary{}, []SceneEntitySummary{}
		ids[i], byID[scene.ID] = scene.ID, scene
	}
	if len(entities) == 0 || len(ids) == 0 {
		return nil
	}
	rows, err := database.sql.QueryContext(ctx, `SELECT scene_id,entity_id FROM scene_entity_relationships
 WHERE scene_id=ANY($1::varchar[]) AND entity_id=ANY($2::varchar[]) ORDER BY scene_id,position,entity_id`, ids, entities)
	if err != nil {
		return fmt.Errorf("read shared recommendation entities: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var sceneID, entityID string
		if err := rows.Scan(&sceneID, &entityID); err != nil {
			return err
		}
		list := kinds[entityID](byID[sceneID])
		*list = append(*list, known[entityID])
	}
	return rows.Err()
}

func (database *Database) recommendationCredits(ctx context.Context, scenes []*Scene) error {
	loaded := make([]Scene, len(scenes))
	for i, scene := range scenes {
		loaded[i].ID = scene.ID
	}
	if err := database.hydrateSceneEntitySummaries(ctx, loaded); err != nil {
		return err
	}
	for i, scene := range scenes {
		scene.Performers, scene.Studios, scene.Tags = loaded[i].Performers, loaded[i].Studios, loaded[i].Tags
	}
	return nil
}

// performerContextSQL counts the entities of some scenes, then looks each one up by its ID.
const performerContextSQL = `SELECT ent.kind, ent.id, ent.name
 FROM (SELECT entity_id,COUNT(*) scenes FROM scene_entity_relationships WHERE scene_id=ANY(?::varchar[]) GROUP BY entity_id) rel
 CROSS JOIN LATERAL (SELECT * FROM catalog_entities WHERE id=rel.entity_id OFFSET 0) ent
 WHERE ent.library_id=? AND ent.id<>? AND ent.kind IN (?,?,?)
 ORDER BY ent.kind, rel.scenes DESC, ent.id`

// performerRecommendationContext stands in for a context scene: the most
// frequent co-performers, studios and tags across the performer's newest
// eligible scenes, counted in SQL over that bounded seed set (ties go to the
// lower ID). Any entity that is not a performer of this library is not found.
func (database *Database) performerRecommendationContext(ctx context.Context, eligibility string, query RecommendationQuery) (Scene, error) {
	performer := Scene{ID: query.PerformerID, LibraryID: query.LibraryID,
		Performers: []SceneEntitySummary{}, Studios: []SceneEntitySummary{}, Tags: []SceneEntitySummary{}}
	err := database.sql.QueryRowContext(ctx, database.bind(`SELECT name FROM catalog_entities WHERE id=? AND library_id=? AND kind=?`),
		query.PerformerID, query.LibraryID, string(CatalogEntityPerformer)).Scan(&performer.Title)
	if errors.Is(err, sql.ErrNoRows) {
		return performer, ErrCatalogEntityNotFound
	}
	if err != nil {
		return performer, fmt.Errorf("read recommendation performer: %w", err)
	}
	seeds, err := database.newestEntityScenes(ctx, query.PerformerID, performerSeedScenes, eligibility, query.LibraryID)
	if err != nil || len(seeds) == 0 {
		return performer, err
	}
	ids := make([]string, len(seeds))
	for i, seed := range seeds {
		ids[i] = seed.id
	}
	rows, err := database.sql.QueryContext(ctx, database.bind(performerContextSQL), ids, query.LibraryID, query.PerformerID,
		string(CatalogEntityPerformer), string(CatalogEntityStudio), string(CatalogEntityTag))
	if err != nil {
		return performer, fmt.Errorf("aggregate recommendation performer scenes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var kind string
		var entity SceneEntitySummary
		if err := rows.Scan(&kind, &entity.ID, &entity.Name); err != nil {
			return performer, err
		}
		switch CatalogEntityKind(kind) {
		case CatalogEntityPerformer:
			if len(performer.Performers) < performerContextPerformers {
				performer.Performers = append(performer.Performers, entity)
			}
		case CatalogEntityStudio:
			if len(performer.Studios) < performerContextStudios {
				performer.Studios = append(performer.Studios, entity)
			}
		case CatalogEntityTag:
			if len(performer.Tags) < performerContextTags {
				performer.Tags = append(performer.Tags, entity)
			}
		}
	}
	return performer, rows.Err()
}

// exactTagCountLinks is up to how many scene links tags are counted exactly.
const exactTagCountLinks = 100_000

// relatedTagFrequency records about how many scenes carry each tag, which
// ranking takes the logarithm of. Counting reads every link of a common tag,
// and on a large library those are spread over the whole table. There the
// numbers come from the planner's statistics: the share of the links that each
// of the most common entities has. A tag outside a full list gets its smallest
// share, which it cannot be far above; outside a shorter list, which names every
// entity that stands out, the average share of the rest. A large table without
// statistics, as just after a restore, gives no numbers: all tags weigh the
// same until PostgreSQL has analyzed it.
func (database *Database) relatedTagFrequency(ctx context.Context, tags []SceneEntitySummary, frequency map[string]int) error {
	if len(tags) == 0 {
		return nil
	}
	ids := make([]string, len(tags))
	for i, tag := range tags {
		ids[i] = tag.ID
	}
	rows, err := database.sql.QueryContext(ctx, `WITH home AS MATERIALIZED (SELECT nspname FROM pg_class JOIN pg_namespace ON pg_namespace.oid=relnamespace
	WHERE pg_class.oid='scene_entity_relationships'::regclass
 ), common AS MATERIALIZED (
	SELECT known.id,known.share FROM pg_stats,unnest(most_common_vals::text::text[],most_common_freqs) known(id,share)
	WHERE schemaname=(SELECT nspname FROM home) AND tablename='scene_entity_relationships' AND attname='entity_id'
 ), unlisted AS (SELECT CASE WHEN COUNT(*)>=current_setting('default_statistics_target')::int THEN MIN(share)
	ELSE GREATEST(1-SUM(share),0)/GREATEST((SELECT CASE WHEN n_distinct<0 THEN -n_distinct*(SELECT reltuples FROM pg_class WHERE oid='scene_entity_relationships'::regclass) ELSE n_distinct END FROM pg_stats
	WHERE schemaname=(SELECT nspname FROM home) AND tablename='scene_entity_relationships' AND attname='entity_id')-COUNT(*),1) END AS share FROM common HAVING COUNT(*)>0)
 SELECT tag.id,ROUND(COALESCE(common.share,(SELECT share FROM unlisted))*links.reltuples)::bigint
 FROM unnest($1::text[]) tag(id) LEFT JOIN common ON common.id=tag.id
 JOIN pg_class links ON links.oid='scene_entity_relationships'::regclass
 AND CASE WHEN EXISTS (SELECT 1 FROM common) THEN links.reltuples ELSE pg_relation_size(links.oid)/current_setting('block_size')::int*60 END>$2`, ids, exactTagCountLinks)
	if err != nil {
		return fmt.Errorf("estimate recommendation tags: %w", err)
	}
	defer rows.Close()
	large := false
	for rows.Next() {
		var id string
		var count sql.NullInt64
		if err := rows.Scan(&id, &count); err != nil {
			return err
		}
		if large = true; count.Valid {
			frequency[id] = int(count.Int64)
		}
	}
	if err := rows.Err(); err != nil || large {
		return err
	}
	return database.countRecommendationTags(ctx, tags, frequency)
}

// countRecommendationTags records each tag's library-wide scene count, which
// discounts common tags in ranking.
func (database *Database) countRecommendationTags(ctx context.Context, tags []SceneEntitySummary, frequency map[string]int) error {
	if len(tags) == 0 {
		return nil
	}
	values := make([]any, len(tags))
	for i, tag := range tags {
		values[i] = tag.ID
	}
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT entity_id, COUNT(*) FROM scene_entity_relationships
 WHERE entity_id IN (`+strings.TrimSuffix(strings.Repeat("?,", len(tags)), ",")+`) GROUP BY entity_id`), values...)
	if err != nil {
		return fmt.Errorf("count recommendation tags: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var count int
		if err := rows.Scan(&id, &count); err != nil {
			return err
		}
		frequency[id] = count
	}
	return rows.Err()
}

// hydrateRecommendationScenes loads full summaries for the bounded pool and
// keeps only scenes of the requested library.
func (database *Database) hydrateRecommendationScenes(ctx context.Context, libraryID string, ids []string, result *RecommendationSnapshot) error {
	// The source limits bound this internal set. Hydrate it once so every
	// 200 candidates don't repeat all metadata, projection and artwork queries.
	const maxCandidates = 96 + 128 + 2*64 // favorites, recent, exploration
	scenes, err := database.listSceneSummaries(ctx, ids, []string{libraryID}, maxCandidates)
	if err != nil {
		return err
	}
	result.Scenes = append(result.Scenes, scenes...)
	return nil
}

func sortRecommendationScenes(scenes []Scene) {
	slices.SortFunc(scenes, func(a, b Scene) int { return strings.Compare(a.ID, b.ID) })
}

// Keep one bounded recent set, never personalized picks, availability or artwork.
// Fresh source queries still decide eligibility, including disabled locations.
type recentRecommendationEntities struct {
	library    string
	generation int64
	rows       map[string]Scene
}

func (database *Database) hydrateRankingEntities(ctx context.Context, library string, result *RecommendationSnapshot) error {
	generation, err := database.CatalogChangeGeneration(ctx)
	if err != nil {
		return database.hydrateSceneEntitySummaries(ctx, result.Scenes)
	}
	cached := database.recentEntities.Load()
	if cached != nil && (cached.generation != generation || cached.library != library) {
		cached = nil
	}
	missing := make([]Scene, 0, len(result.Scenes))
	for i, s := range result.Scenes {
		if cached != nil {
			if row, ok := cached.rows[s.ID]; ok && row.UpdatedAt.Equal(s.UpdatedAt) {
				result.Scenes[i] = row
				continue
			}
		}
		missing = append(missing, s)
	}
	if err := database.hydrateSceneEntitySummaries(ctx, missing); err != nil {
		return err
	}
	next := &recentRecommendationEntities{library: library, generation: generation, rows: make(map[string]Scene)}
	for i, s := range result.Scenes {
		if len(missing) > 0 && missing[0].ID == s.ID {
			s = missing[0]
			result.Scenes[i] = s
			missing = missing[1:]
		}
		if slices.Contains(result.Sources[s.ID], "recent") {
			next.rows[s.ID] = s
		}
	}
	if len(next.rows) > 0 {
		database.recentEntities.Store(next)
	}
	return nil
}
