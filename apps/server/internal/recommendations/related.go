package recommendations

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// recentTime bounds the read of recent scenes. Where hardly any can be shown, as
// with a drive offline, it would walk the whole library.
const recentTime = 750 * time.Millisecond

// pickRelated selects the first need scenes related to a context: in score
// order, each sharing no studio or performer with the one before it where
// possible, as Rank does. Only scenes about to be picked are checked. One that
// cannot be shown makes room for older scenes, which join the scenes still to
// be picked. The picks before stay, so every page continues the same list.
//
// Recent scenes fill up a list whose related scenes have run out, unless some of
// those were late. more reports
// that further picks may exist. When time runs out, the picks so far are the
// answer, and late is true.
func pickRelated(ctx context.Context, snapshot storage.RecommendationSnapshot, seed string, need int) (picks []Item, more, late bool, err error) {
	source := snapshot.Related
	scored := func(scenes []storage.Scene, from string) []Item {
		part := storage.RecommendationSnapshot{Scenes: scenes, Context: snapshot.Context, TagFrequency: snapshot.TagFrequency, Sources: map[string][]string{}}
		for _, scene := range scenes {
			part.Sources[scene.ID] = []string{from}
		}
		return score(part, seed)
	}
	rest := scored(snapshot.Scenes, "related")
	known, picked := map[string]bool{}, map[string]bool{}
	for len(picks) < need {
		if len(rest) == 0 {
			if source.Exhausted() {
				break
			}
			older, err := source.Older(ctx)
			if err != nil {
				return inTime(ctx, picks, err)
			}
			if len(older) == 0 {
				break
			}
			rest = scored(older, "related")
		}
		next := 0
		if len(picks) > 0 {
			last := picks[len(picks)-1].Scene
			next = max(0, slices.IndexFunc(rest, func(item Item) bool {
				return !overlap(last.Studios, item.Scene.Studios) && !overlap(last.Performers, item.Scene.Performers)
			}))
		}
		if known[rest[next].Scene.ID] {
			picks = append(picks, rest[next])
			picked[rest[next].Scene.ID] = true
			rest = slices.Delete(rest, next, next+1)
			continue
		}
		if source.Exhausted() {
			// Nothing more is checked. What passed already still comes first.
			rest = slices.DeleteFunc(rest, func(item Item) bool { return !known[item.Scene.ID] })
			continue
		}
		batch := []*storage.Scene{}
		for i := next; i < len(rest) && len(batch) < creditBatch; i++ {
			if id := rest[i].Scene.ID; !known[id] {
				known[id] = true
				batch = append(batch, &rest[i].Scene)
			}
		}
		gone, older, err := source.Check(ctx, batch)
		if err != nil {
			return inTime(ctx, picks, err)
		}
		rest = slices.DeleteFunc(rest, func(item Item) bool { return gone[item.Scene.ID] })
		if len(older) > 0 {
			rest = append(rest, scored(older, "related")...)
			slices.SortFunc(rest, byScore)
		}
	}
	if len(picks) == need {
		return picks, true, false, nil
	}
	if source.Late() > 0 {
		// The missing scenes may be related ones that were late. Recent scenes never stand in for those.
		if len(picks) == 0 {
			return nil, false, true, ErrLate
		}
		return picks, false, true, nil
	}
	recentCtx, stop := context.WithTimeout(ctx, recentTime)
	recent, err := source.Recent(recentCtx)
	defer stop()
	if err != nil {
		return inTime(recentCtx, picks, err)
	}
	recent = slices.DeleteFunc(recent, func(scene storage.Scene) bool { return picked[scene.ID] })
	filled, err := varied(ctx, scored(recent, "recent"), need-len(picks), source.Credits)
	if err != nil {
		return inTime(ctx, picks, err)
	}
	return append(picks, filled...), false, false, nil
}

// sharesContext reports that an item shares a performer, studio or tag with the context.
func sharesContext(item Item) bool {
	return len(item.Reasons) > 0 && strings.HasPrefix(item.Reasons[0].Code, "shared_")
}

// inTime keeps the scenes found before the time ran out; without any it is ErrLate.
func inTime(ctx context.Context, picks []Item, err error) (_ []Item, more, late bool, _ error) {
	if !storage.OutOfTime(ctx, err) {
		return nil, false, false, err
	}
	if len(picks) > 0 {
		return picks, false, true, nil
	}
	return nil, false, true, ErrLate
}

func byScore(a, b Item) int {
	return cmp.Or(cmp.Compare(b.Score, a.Score), strings.Compare(a.Scene.ID, b.Scene.ID))
}
