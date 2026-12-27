package httpapi_test

import (
	"context"
	"fmt"
	"maps"
	"math/rand"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// followingEntities counts how often a read asks what the blocked entities were merged into.
type followingEntities struct {
	*storage.Database
	asked int
}

func (entities *followingEntities) FollowedCatalogEntityIDs(ctx context.Context, ids []string) ([]string, error) {
	entities.asked++
	return entities.Database.FollowedCatalogEntityIDs(ctx, ids)
}

// walkDirectory reads a directory from a cursor, or its start, to its end and returns its IDs and the total each page gave.
func walkDirectory(t *testing.T, routes http.Handler, target, next string) ([]string, int) {
	t.Helper()
	ids, total := []string{}, -1
	for range 100 {
		cursor := ""
		if next != "" {
			cursor = "&cursor=" + url.QueryEscape(next)
		}
		page := readDirectory(t, routes, target+cursor, nil)
		if page.status != http.StatusOK {
			t.Fatalf("%s: status %d", target+cursor, page.status)
		}
		if got := int(page.body["total"].(float64)); total >= 0 && got != total {
			t.Fatalf("%s: total %d, then %d", target, total, got)
		} else {
			total = got
		}
		for _, item := range page.body["items"].([]any) {
			ids = append(ids, item.(map[string]any)["id"].(string))
		}
		more := false
		if next, more = page.body["nextCursor"].(string); !more {
			return ids, total
		}
	}
	t.Fatalf("%s: the walk does not end", target)
	return nil, 0
}

// The directory, its total and its letters are the ones without a list, minus what is blocked, for every order,
// page size and search. Nothing is cached for one viewer's list.
func TestEntityDirectoryLeavesOutWhatTheViewerBlocked(t *testing.T) {
	random := rand.New(rand.NewSource(9))
	names := []string{"7 Up", "Éva"}
	for _, letter := range "AABBBCDDEFGHIJKLMNOPQRSTUVWXYYZ" {
		names = append(names, fmt.Sprintf("%c%c %d", letter, 'a'+rune(random.Intn(26)), len(names)))
	}
	fixture := newDirectoryFixture(t, names...)
	all := slices.Sorted(maps.Values(fixture.performer))
	if err := fixture.database.SetSceneCatalogEntities(context.Background(), fixture.scene.ID, storage.CatalogEntityPerformer, all[:9]); err != nil {
		t.Fatal(err)
	}
	letterOf := map[string]string{}
	for name, id := range fixture.performer {
		letterOf[id] = storage.DirectoryLetter(name)
	}
	letterBase := strings.Replace(fixture.base, "/entity-directory?", "/entity-directory/letters?", 1)
	orders := []string{"&sort=name", "&sort=name&direction=desc", "&sort=created_at&direction=desc", "&sort=sceneCount&direction=desc",
		"&sort=birth_date", "&sort=name&q=a", "&sort=name&direction=desc&q=a", "&sort=sceneCount&q=a"}
	for _, order := range orders {
		if ids, total := walkDirectory(t, fixture.routes, fixture.base+order+"&limit=4", ""); total != len(ids) || len(ids) == 0 {
			t.Fatalf("%s: %d of %d", order, len(ids), total)
		}
	}
	keys := fixture.handler.EntityDirectoryCacheKeys()
	for round := range 12 {
		blocked := []string{}
		switch round {
		case 0: // every one
			blocked = all
		case 1: // whole letters, one at each end
			for _, id := range all {
				if strings.Contains("#ABZ", letterOf[id]) {
					blocked = append(blocked, id)
				}
			}
		default:
			for _, index := range random.Perm(len(all))[:random.Intn(20)] {
				blocked = append(blocked, all[index])
			}
		}
		list := ""
		for _, id := range blocked {
			list += "&excludeEntityId=" + strings.ToUpper(id)
		}
		for _, order := range orders {
			whole, _ := walkDirectory(t, fixture.routes, fixture.base+order, "")
			want := slices.DeleteFunc(slices.Clone(whole), func(id string) bool { return slices.Contains(blocked, id) })
			for _, limit := range []string{"", "&limit=1", "&limit=4", "&limit=500"} {
				got, total := walkDirectory(t, fixture.routes, fixture.base+order+list+limit, "")
				if !slices.Equal(got, want) || total != len(want) {
					t.Fatalf("round %d, %s%s: %d of %d\n got %v\nwant %v", round, order, limit, len(got), total, got, want)
				}
			}
			if !strings.HasPrefix(order, "&sort=name") {
				continue
			}
			answer := readDirectory(t, fixture.routes, letterBase+order+list, nil)
			letters := []string{}
			for _, raw := range answer.body["letters"].([]any) {
				entry := raw.(map[string]any)
				letter := entry["letter"].(string)
				letters = append(letters, letter)
				// The letter's cursor starts at its first entity that is left, and the walk goes on to the end.
				first := slices.IndexFunc(want, func(id string) bool { return letterOf[id] == letter })
				cursor, jumps := entry["cursor"].(string)
				if first < 0 || jumps != (first > 0) {
					t.Fatalf("round %d, %s: letter %s starts at %d, cursor %q", round, order, letter, first, cursor)
				}
				if !jumps {
					continue
				}
				got, total := walkDirectory(t, fixture.routes, fixture.base+order+list+"&limit=3", cursor)
				if !slices.Equal(got, want[first:]) || total != len(want) {
					t.Fatalf("round %d, %s: from %s %v of %d, want %v", round, order, letter, got, total, want[first:])
				}
			}
			wantLetters := []string{}
			for _, id := range want {
				if !slices.Contains(wantLetters, letterOf[id]) {
					wantLetters = append(wantLetters, letterOf[id])
				}
			}
			if !slices.Equal(letters, wantLetters) {
				t.Fatalf("round %d, %s: letters %v, want %v", round, order, letters, wantLetters)
			}
		}
	}
	// The walks without a page size above are the only new entries.
	for _, key := range fixture.handler.EntityDirectoryCacheKeys() {
		if !slices.Contains(keys, key) && !strings.HasPrefix(key, "page\x00") {
			t.Errorf("a list added the cache key %q", key)
		}
	}
}

// A block follows a merge into the surviving performer. Without a list nothing is asked, more than 50 answer 400, and
// a cached page without a list is not what a viewer with one gets.
func TestEntityDirectoryBlocksFollowMergesAndHaveALimit(t *testing.T) {
	fixture := newDirectoryFixture(t, "Ada", "Bea", "Cy")
	entities := &followingEntities{Database: fixture.database}
	fixture.routes = httpapi.NewTestHandler(t, httpapi.Dependencies{
		Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "reader", Roles: []string{"user"}}},
		Audit:    fixture.database, Entities: entities, Scenes: fixture.database,
	}).Routes()
	read := func(list string, want ...string) {
		t.Helper()
		for _, target := range []string{fixture.summary + "&limit=2", fixture.summary + "&q=a&limit=2", fixture.base} {
			names := []string{}
			for _, name := range want {
				if !strings.Contains(target, "&q=a") || strings.Contains(strings.ToLower(name), "a") {
					names = append(names, name)
				}
			}
			if got := directoryNames(readDirectory(t, fixture.routes, target+list, nil).body); !slices.Equal(got, names[:min(2, len(names))]) && target != fixture.base ||
				target == fixture.base && !slices.Equal(got, names) {
				t.Errorf("%s: %v, want %v", target+list, got, names)
			}
		}
	}
	read("", "Ada", "Bea", "Cy")
	if entities.asked != 0 {
		t.Errorf("%d reads without a list asked for merges", entities.asked)
	}
	list := "&excludeEntityId=" + fixture.performer["Ada"]
	read(list, "Bea", "Cy")
	if _, err := fixture.database.MergeCatalogEntities(context.Background(), fixture.performer["Bea"], fixture.performer["Ada"], "test"); err != nil {
		t.Fatal(err)
	}
	read(list, "Cy")
	read("", "Bea", "Cy")
	for count, status := range map[int]int{50: http.StatusOK, 51: http.StatusBadRequest} {
		for _, target := range []string{fixture.base, fixture.summary, strings.Replace(fixture.base, "/entity-directory?", "/entity-directory/letters?", 1)} {
			if got := readDirectory(t, fixture.routes, target+strings.Repeat(list, count), nil).status; got != status {
				t.Errorf("%d blocked: status %d, want %d", count, got, status)
			}
		}
	}
}
