package storage

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
)

func TestRecommendationBatchMatchesScopedRailPages(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, err := Open(ctx, upgradeTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	loadQueryPlanFixture(t, ctx, db, 250, false)
	ids := make([]string, 250)
	for i := range ids {
		ids[i] = fmt.Sprintf("s%07d", i)
	}
	scope := []string{defaultLibraryID}
	if _, err := db.ListSceneSummaries(ctx, ids, scope); !errors.Is(err, ErrInvalidCanonicalGraph) {
		t.Fatalf("public limit: %v", err)
	}
	var want []Scene
	for page := range slices.Chunk(ids, maximumSceneSummaryLookup) {
		scenes, err := db.ListSceneSummaries(ctx, page, scope)
		if err != nil {
			t.Fatal(err)
		}
		want = append(want, scenes...)
	}
	var got RecommendationSnapshot
	if err := db.hydrateRecommendationScenes(ctx, defaultLibraryID, ids, &got); err != nil {
		t.Fatal(err)
	}
	sortRecommendationScenes(got.Scenes)
	sortRecommendationScenes(want)
	if len(want) != 225 || !reflect.DeepEqual(got.Scenes, want) {
		t.Fatalf("recommendation batch differs from scoped pages: got %d, want %d", len(got.Scenes), len(want))
	}
}
