package storage

import (
	"context"
	"reflect"
	"testing"
	"time"
)

// The cover-wait statement carries Core's fixed
// arguments as literals, numbers the per-call ones first, and keeps as a
// parameter any value it cannot write as a literal.
func TestInlineFixedArgumentsWritesConstantsAsLiterals(t *testing.T) {
	t.Parallel()
	type kind string
	text, arguments := inlineFixedArguments(`a=? AND b=? AND c=? AND d=ANY(?) AND e=? AND f=? AND g=?`,
		[]any{"it's", kind("sprite"), int64(7), true, time.Unix(0, 0).UTC()}, 2)
	want := `a='it''s' AND b='sprite' AND c=$1 AND d=ANY($2) AND e=7 AND f=TRUE AND g=$3`
	if text != want {
		t.Fatalf("text = %s\nwant   %s", text, want)
	}
	if !reflect.DeepEqual(arguments, []any{time.Unix(0, 0).UTC()}) {
		t.Fatalf("arguments = %v; want only the value with no literal", arguments)
	}
}

// Only a scene without a ready cover can wait, so
// a page whose every scene shows a cover reads nothing: here the database is
// closed, and any query would fail.
func TestAPageOfCoveredScenesMakesNoCoverWaitQuery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := Open(ctx, upgradeTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	covered := []Scene{{ID: "covered-1", ArtworkState: string(GeneratedAssetReady)},
		{ID: "covered-2", ArtworkState: string(GeneratedAssetReady)}}
	if err := database.hydrateSceneCoverWaits(ctx, defaultLibraryID, covered); err != nil {
		t.Fatalf("covered page = %v; want no query", err)
	}
	uncovered := append(covered, Scene{ID: "missing", ArtworkState: "missing"})
	if err := database.hydrateSceneCoverWaits(ctx, defaultLibraryID, uncovered); err == nil {
		t.Fatal("a page with a scene without a cover made no query")
	}
}
