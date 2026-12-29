// Package recommendations builds bounded, explainable catalog recommendations.
// Histories are absent; optional favorite catalog IDs live only for one request.
// The service persists no personal state.
package recommendations

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/contentcategory"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// Version names the algorithm of an answer; relatedVersion the one of a scene's related scenes.
const (
	Version        = "catalog-v1"
	relatedVersion = "catalog-v2"
)

func (r Request) version() string {
	if r.SceneID != "" {
		return relatedVersion
	}
	return Version
}

var ErrInvalid = errors.New("invalid recommendation request")
var ErrChanged = errors.New("recommendation candidates changed")

// ErrLate: related scenes were not found or loaded in time. Asking again can succeed.
var ErrLate = errors.New("related scenes took too long")

// Budget is the time one request may take. Related scenes load after the page
// and may read a library that is not in memory yet; Home waits for its own.
func (r Request) Budget() time.Duration {
	if r.SceneID != "" || r.PerformerID != "" {
		return 8 * time.Second
	}
	return 3 * time.Second
}

// relatedAtOnce bounds the related requests that read at a time. Each holds up
// to two database connections of the 25 that playback, sign-in and Home share.
const relatedAtOnce = 4

// cardPart is how many related scenes load at a time, the best ranked first.
const cardPart = 12

// pageReserve is the time kept for loading the returned page. The first part of
// it reads hundreds of pages of a library that is not in memory.
const pageReserve = 3 * time.Second

type Store interface {
	ListSceneSummaries(context.Context, []string, []string) ([]storage.Scene, error)
	RecommendationCandidates(context.Context, storage.RecommendationQuery) (storage.RecommendationSnapshot, error)
}

// Request is one candidate page. SceneID or PerformerID (at most one) names
// the context; neither means library-wide recent and exploration candidates.
type Request struct {
	EntityIDs   []string
	LibraryID   string
	SceneID     string
	PerformerID string
	Seed        string
	Video       string
	Cursor      string
	Limit       int
	// Category drops candidates the content category hides. Related
	// scenes (a SceneID context) are never filtered, so it must be All there.
	Category contentcategory.Category
}

// query binds a cursor to everything that selects candidates. The performer
// and category terms are appended only when present so existing cursors stay
// valid; a cursor from one category is invalid under another.
func (r Request) query() string {
	key := r.LibraryID + "|" + r.SceneID + "|" + r.Seed + "|" + r.Video + "|" + strings.Join(r.EntityIDs, ",")
	if r.PerformerID != "" {
		key += "|performer:" + r.PerformerID
	}
	if r.Category != contentcategory.All {
		key += "|category:" + string(r.Category)
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(key)))
}

type Reason struct {
	Code     string                       `json:"code"`
	Entities []storage.SceneEntitySummary `json:"entities"`
}
type Item struct {
	Scene   storage.Scene
	Score   float64
	Reasons []Reason
	Sources []string
}
type Page struct {
	Items      []Item
	NextCursor *string
	Revision   string
	// Version names the algorithm that found and ranked the items.
	Version     string
	Diagnostics Diagnostics
}
type Diagnostics struct {
	SourceFailures     int            `json:"sourceFailures"`
	Candidates         int            `json:"candidates"`
	SourceCounts       map[string]int `json:"sourceCounts"`
	Selected           int            `json:"selected"`
	DistinctStudios    int            `json:"distinctStudios"`
	DistinctPerformers int            `json:"distinctPerformers"`
	Fallback           bool           `json:"fallback"`
	DurationMS         int64          `json:"durationMs"`
}
type Totals struct {
	Requests        uint64 `json:"requests"`
	Failures        uint64 `json:"failures"`
	Candidates      uint64 `json:"candidates"`
	Returned        uint64 `json:"returned"`
	Fallbacks       uint64 `json:"fallbacks"`
	TotalDurationMS uint64 `json:"totalDurationMs"`
}
type Service struct {
	store                                                         Store
	related                                                       chan struct{}
	requests, failures, candidates, returned, fallbacks, duration atomic.Uint64
}

func New(store Store) *Service {
	return &Service{store: store, related: make(chan struct{}, relatedAtOnce)}
}
func (s *Service) Diagnostics() Totals {
	return Totals{s.requests.Load(), s.failures.Load(), s.candidates.Load(), s.returned.Load(), s.fallbacks.Load(), s.duration.Load()}
}

type cursor struct {
	Version, Query, Revision string
	Offset                   int
	// Last is the related scene the page ended with. Later checks can change
	// which scenes come before it without changing the revision.
	Last string `json:",omitempty"`
}

func (s *Service) List(ctx context.Context, r Request) (page Page, err error) {
	start := time.Now()
	s.requests.Add(1)
	defer func() {
		s.duration.Add(uint64(time.Since(start).Milliseconds()))
		if err != nil {
			s.failures.Add(1)
		}
	}()
	if len(r.EntityIDs) > 24 || len(r.LibraryID) > 64 || len(r.SceneID) > 64 || len(r.PerformerID) > 64 || (r.SceneID != "" && r.PerformerID != "") || r.Limit < 1 || r.Limit > 100 || len(r.Seed) > 64 || len(r.Cursor) > 2048 || (r.Video != "" && r.Video != "vr" && r.Video != "flat") || strings.TrimSpace(r.LibraryID) == "" {
		return page, ErrInvalid
	}
	if _, ok := contentcategory.Parse(string(r.Category)); !ok || (r.SceneID != "" && r.Category != contentcategory.All) {
		return page, ErrInvalid
	}
	if r.Seed == "" {
		r.Seed = "catalog"
	}
	query := r.query()
	if r.SceneID != "" || r.PerformerID != "" {
		defer func() {
			if storage.OutOfTime(ctx, err) {
				err = ErrLate
			}
		}()
	}
	c := cursor{}
	if r.Cursor != "" {
		raw, e := base64.RawURLEncoding.DecodeString(r.Cursor)
		if e != nil || json.Unmarshal(raw, &c) != nil || c.Version != r.version() || c.Query != query || c.Offset < 1 || c.Offset > 544 {
			return page, ErrInvalid
		}
	}
	ctx, cancel := context.WithTimeout(ctx, r.Budget())
	defer cancel()
	if r.SceneID != "" || r.PerformerID != "" {
		if err := ctx.Err(); err != nil {
			return page, err
		}
		select {
		case s.related <- struct{}{}:
			defer func() { <-s.related }()
		case <-ctx.Done():
			return page, ctx.Err()
		}
	}
	page, err = s.once(ctx, r, c, start)
	if r.Cursor != "" || !errors.Is(err, ErrChanged) {
		return page, err
	}
	// A returned scene was edited since it was ranked, as a metadata run does with the newest. One
	// new try with the time and the place this request already has.
	again, e := s.once(ctx, r, c, start)
	if r.SceneID == "" && r.PerformerID == "" && storage.OutOfTime(ctx, e) {
		return page, err // Home answers as it did without a new try.
	}
	return again, e
}

// once finds, ranks and loads one page.
func (s *Service) once(ctx context.Context, r Request, c cursor, start time.Time) (page Page, err error) {
	reserve := time.Duration(0)
	if r.PerformerID != "" {
		reserve = pageReserve + time.Second // for ranking them
	}
	// Only the returned page needs full summaries.
	snapshot, e := s.store.RecommendationCandidates(ctx, storage.RecommendationQuery{RankingOnly: true, Reserve: reserve, LibraryID: r.LibraryID, SceneID: r.SceneID, PerformerID: r.PerformerID, Seed: r.Seed, Video: r.Video, EntityIDs: r.EntityIDs, Category: r.Category})
	if snapshot.RelatedLate && len(snapshot.Scenes) == 0 {
		return page, ErrLate
	}
	if e != nil {
		return page, e
	}
	encoded, _ := json.Marshal(snapshot)
	page.Version = r.version()
	page.Revision = fmt.Sprintf("%x", sha256.Sum256(encoded))
	if r.Cursor != "" && c.Revision != page.Revision {
		return page, ErrChanged
	}
	var ranked []Item
	more := false
	switch {
	case snapshot.Credits != nil:
		if ranked, e = varied(ctx, score(snapshot, r.Seed), c.Offset+r.Limit, snapshot.Credits); e != nil {
			return page, e
		}
	case snapshot.Related == nil:
		ranked = Rank(snapshot, r.Seed, r.EntityIDs...)
	default:
		var late bool
		deadline, _ := ctx.Deadline()
		pickCtx, stop := context.WithDeadline(ctx, deadline.Add(-pageReserve))
		ranked, more, late, e = pickRelated(pickCtx, snapshot, r.Seed, c.Offset+r.Limit)
		stop()
		if e != nil {
			return page, e
		}
		snapshot.SourceFailures += snapshot.Related.Late()
		snapshot.RelatedLate = late || snapshot.Related.Late() > 0
		if c.Last != "" && (c.Offset > len(ranked) || ranked[c.Offset-1].Scene.ID != c.Last) {
			return page, ErrChanged
		}
	}
	// Recent scenes fill a related list up; they never stand in for one that was late.
	if snapshot.RelatedLate && !slices.ContainsFunc(ranked, func(item Item) bool { return slices.Contains(item.Sources, "related") }) {
		return page, ErrLate
	}
	if snapshot.RelatedLate && snapshot.SourceFailures == 0 {
		snapshot.SourceFailures = 1
	}
	if c.Offset > len(ranked) {
		return page, ErrInvalid
	}
	end := min(c.Offset+r.Limit, len(ranked))
	page.Items = ranked[c.Offset:end]
	part := max(1, len(page.Items))
	if r.SceneID != "" || r.PerformerID != "" {
		part = cardPart
	}
	for from := 0; from < len(page.Items); from += part {
		err := s.load(ctx, r.LibraryID, page.Items[from:min(from+part, len(page.Items))])
		if from > 0 && storage.OutOfTime(ctx, err) {
			// The best ranked are loaded; a shorter list is better than none.
			page.Items, end = page.Items[:from], c.Offset+from
			snapshot.SourceFailures++
			break
		}
		if err != nil {
			return Page{}, err
		}
	}
	if end < len(ranked) || more && end == c.Offset+r.Limit && end <= 544 {
		following := cursor{Version: r.version(), Query: r.query(), Revision: page.Revision, Offset: end}
		if snapshot.Related != nil {
			following.Last = ranked[end-1].Scene.ID
		}
		encoded, _ := json.Marshal(following)
		next := base64.RawURLEncoding.EncodeToString(encoded)
		page.NextCursor = &next
	}
	page.Diagnostics = Diagnostics{SourceFailures: snapshot.SourceFailures, Candidates: len(snapshot.Scenes), SourceCounts: map[string]int{}, Selected: len(page.Items), Fallback: snapshot.SourceFailures > 0, DurationMS: time.Since(start).Milliseconds()}
	studios, performers := map[string]bool{}, map[string]bool{}
	for _, item := range ranked {
		for _, source := range item.Sources {
			page.Diagnostics.SourceCounts[source]++
		}
	}
	for _, item := range page.Items {
		for _, v := range item.Scene.Studios {
			studios[v.ID] = true
		}
		for _, v := range item.Scene.Performers {
			performers[v.ID] = true
		}
	}
	page.Diagnostics.DistinctStudios = len(studios)
	page.Diagnostics.DistinctPerformers = len(performers)
	// A performer context has no fallback sources, so only a failed source
	// counts as fallback there.
	if snapshot.Context != nil && r.PerformerID == "" {
		page.Diagnostics.Fallback = snapshot.SourceFailures > 0 || !slices.ContainsFunc(ranked, sharesContext)
	}
	s.candidates.Add(uint64(len(snapshot.Scenes)))
	s.returned.Add(uint64(len(page.Items)))
	if page.Diagnostics.Fallback {
		s.fallbacks.Add(1)
	}
	return page, nil
}

// load replaces the ranked scenes with their full summaries.
func (s *Service) load(ctx context.Context, libraryID string, items []Item) error {
	ids := make([]string, len(items))
	for i, item := range items {
		ids[i] = item.Scene.ID
	}
	scenes, err := s.store.ListSceneSummaries(ctx, ids, []string{libraryID})
	if err != nil {
		return err
	}
	byID := make(map[string]storage.Scene, len(scenes))
	for _, scene := range scenes {
		byID[scene.ID] = scene
	}
	for i, item := range items {
		scene, ok := byID[item.Scene.ID]
		if !ok || !scene.UpdatedAt.Equal(item.Scene.UpdatedAt) || !slices.Equal(scene.Performers, item.Scene.Performers) || !slices.Equal(scene.Studios, item.Scene.Studios) || !slices.Equal(scene.Tags, item.Scene.Tags) {
			return ErrChanged
		}
		items[i].Scene = scene
	}
	return nil
}

// Rank is shared by serving and the executable fixture evaluation. Scores are
// deterministic heuristics, not probabilities or a trained model.
func Rank(snapshot storage.RecommendationSnapshot, seed string, favoriteIDs ...string) []Item {
	// Without reads there is nothing to fail.
	items, _ := varied(context.Background(), score(snapshot, seed, favoriteIDs...), len(snapshot.Scenes), nil)
	return items
}

// score orders the candidates by score and explains each one.
func score(snapshot storage.RecommendationSnapshot, seed string, favoriteIDs ...string) []Item {
	items := make([]Item, 0, len(snapshot.Scenes))
	for _, scene := range snapshot.Scenes {
		item := Item{Scene: scene, Reasons: []Reason{}, Sources: snapshot.Sources[scene.ID]}
		if snapshot.Context != nil {
			pairs := []struct {
				code                 string
				candidate, reference []storage.SceneEntitySummary
				weight               float64
			}{{"shared_performers", scene.Performers, snapshot.Context.Performers, 0.45}, {"shared_studios", scene.Studios, snapshot.Context.Studios, 0.15}, {"shared_tags", scene.Tags, snapshot.Context.Tags, 0.4}}
			for _, pair := range pairs {
				entities := []storage.SceneEntitySummary{}
				for _, v := range pair.candidate {
					for _, ref := range pair.reference {
						if v.ID == ref.ID {
							entities = append(entities, v)
							weight := pair.weight
							if pair.code == "shared_tags" {
								weight /= math.Log2(float64(max(2, snapshot.TagFrequency[v.ID]+1)))
							}
							item.Score += weight
						}
					}
				}
				if len(entities) > 0 {
					item.Reasons = append(item.Reasons, Reason{pair.code, entities})
				}
			}
		}
		if len(item.Reasons) == 0 {
			code := "discovery"
			if slices.Contains(item.Sources, "recent") {
				code = "recently_added"
			}
			item.Reasons = append(item.Reasons, Reason{code, []storage.SceneEntitySummary{}})
		}
		hash := sha256.Sum256([]byte(seed + scene.ID))
		item.Score += float64(hash[0]) / 255 * 0.02
		if slices.Contains(item.Sources, "favorites") {
			item.Score += 0.15
			matched := []storage.SceneEntitySummary{}
			for _, entity := range append(append(append([]storage.SceneEntitySummary{}, scene.Performers...), scene.Studios...), scene.Tags...) {
				if slices.Contains(favoriteIDs, entity.ID) {
					matched = append(matched, entity)
				}
			}
			if len(matched) > 0 {
				item.Reasons = append([]Reason{{"favorite_entities", matched}}, item.Reasons...)
			}
		}
		if slices.Contains(item.Sources, "recent") {
			item.Score += 0.03
		}
		items = append(items, item)
	}
	slices.SortFunc(items, func(a, b Item) int {
		if a.Score > b.Score {
			return -1
		}
		if a.Score < b.Score {
			return 1
		}
		return strings.Compare(a.Scene.ID, b.Scene.ID)
	})
	if snapshot.Context == nil {
		recent, exploration := []Item{}, []Item{}
		for _, item := range items {
			if slices.Contains(item.Sources, "recent") {
				recent = append(recent, item)
			} else {
				exploration = append(exploration, item)
			}
		}
		items = []Item{}
		for len(recent) > 0 || len(exploration) > 0 {
			for range 3 {
				if len(recent) > 0 {
					items = append(items, recent[0])
					recent = recent[1:]
				}
			}
			if len(exploration) > 0 {
				items = append(items, exploration[0])
				exploration = exploration[1:]
			} else if len(recent) > 0 {
				items = append(items, recent[0])
				recent = recent[1:]
			}
		}
	}
	return items
}

// creditBatch is how many scenes' credits are read at a time.
const creditBatch = 24

// varied is the diversity selection: repeatedly take the first remaining item
// sharing no studio or performer with the previous pick, else the first
// remaining item. A taken bitmap replaces per-pick slice deletion, which copied
// the remaining Items on every pick.
//
// It selects the first need items; the rest follow in score order. With
// credits, items name only the credits they share with the context: two items
// that overlap in those overlap, and any others are read before they are
// compared, so the selection is the same.
func varied(ctx context.Context, items []Item, need int, credits func(context.Context, []*storage.Scene) error) ([]Item, error) {
	result := make([]Item, 0, len(items))
	taken, known := make([]bool, len(items)), make([]bool, len(items))
	read := func(from int) error {
		if credits == nil || known[from] {
			return nil
		}
		batch := []*storage.Scene{}
		for i := from; i < len(items) && len(batch) < creditBatch; i++ {
			if !known[i] {
				known[i] = true
				batch = append(batch, &items[i].Scene)
			}
		}
		return credits(ctx, batch)
	}
	first := 0
	for len(result) < min(need, len(items)) {
		for taken[first] {
			first++
		}
		pick := first
		if len(result) > 0 {
			last := result[len(result)-1].Scene
			overlaps := func(i int) bool {
				return overlap(last.Studios, items[i].Scene.Studios) || overlap(last.Performers, items[i].Scene.Performers)
			}
			for i := first; i < len(items); i++ {
				if taken[i] || overlaps(i) {
					continue
				}
				if err := read(i); err != nil {
					return nil, err
				}
				if !overlaps(i) {
					pick = i
					break
				}
			}
		}
		if err := read(pick); err != nil {
			return nil, err
		}
		taken[pick] = true
		result = append(result, items[pick])
	}
	for i, item := range items {
		if !taken[i] {
			result = append(result, item)
		}
	}
	return result, nil
}
func overlap(a, b []storage.SceneEntitySummary) bool {
	for _, x := range a {
		for _, y := range b {
			if x.ID == y.ID {
				return true
			}
		}
	}
	return false
}
