package storage

import "testing"

// Disambiguations agree when they share a phrase, compared the same way on each side, never a
// substring ("west" matched "western…"). Two one-word "Alex" records, of "Girls Out
// West" and of "West Coast, 2019", disagree: one shared word is not a shared phrase.
func TestDisambiguationsCompareWholePhrases(t *testing.T) {
	t.Parallel()
	for _, item := range []struct {
		first, second string
		conflict      bool
	}{
		{"Pebble Society, 2017", "Brunette, c2017-2020, PebbleSociety", false},
		{"Pebble Society", "PebbleSociety", false},
		{"Gals Out West", "GalsOutWest", false},
		{"Cosmid", "Cosmid, UK", false},
		{"Gals Out West", "Brunette, UK, 2012", true},
		{"Gals Out West", "West Coast, 2019", true},
		{"West", "Western Pictures", true},
		{"Pebble Society 2017", "PebbleSociety", false},
		{"2017", "2017", true},
	} {
		if got := disambiguationsConflict([]string{item.first}, []string{item.second}); got != item.conflict {
			t.Errorf("%q and %q: conflict %v, want %v", item.first, item.second, got, item.conflict)
		}
		if got := disambiguationsConflict([]string{item.second}, []string{item.first}); got != item.conflict {
			t.Errorf("%q and %q (reversed): conflict %v, want %v", item.second, item.first, got, item.conflict)
		}
	}
}

// A URL links another record only on that record's provider site, naming its ID as a whole path
// segment or query value (any URL containing an ID of eight characters counted).
func TestALinkNamesAProviderIDOnlyOnItsSiteAndWhole(t *testing.T) {
	t.Parallel()
	for _, item := range []struct {
		link, namespace, id string
		want                bool
	}{
		{"theporndb.net/performers/hollis-halden-ts", "theporndb", "hollis-halden-ts", true},
		// A stored link may keep a slug's capitals; it still names that ThePornDB performer.
		{"theporndb.net/performers/Hollis-Halden-TS", "theporndb", "Hollis-Halden-TS", true},
		{"stashdb.org/performers/7538f679-0b8e-4c4c-9c3a-1f2e3d4c5b6a", "stash-box:stashdb.org:performer", "7538f679-0b8e-4c4c-9c3a-1f2e3d4c5b6a", true},
		{"stashdb.org/performers/7538f679-0b8e-4c4c-9c3a-1f2e3d4c5b6a", "stashdb", "7538f679-0b8e-4c4c-9c3a-1f2e3d4c5b6a", true},
		{"theporndb.net/performer?id=abc12345", "theporndb", "abc12345", true},
		{"example.com/gallery/abcdef12", "theporndb", "abcdef12", false},
		{"theporndb.net/performers/abcdef123456-extra", "theporndb", "abcdef123456", false},
		{"theporndb.net/scenes/x?ref=abcdef123456-extra", "theporndb", "abcdef123456", false},
		{"stashdb.org/performers/abcdef12", "theporndb", "abcdef12", false},
		// A stash-box performer page names its performer by stash-box ID (a UUID).
		{"stashdb.org/performers/7538f679-0b8e-4c4c", "stashdb", "7538f679-0b8e-4c4c", false},
		{"stashdb.org/performers/search", "stashdb", "search", false},
	} {
		if got := linkNamesProviderID(item.link, item.namespace, item.id); got != item.want {
			t.Errorf("%s names %s:%s = %v, want %v", item.link, item.namespace, item.id, got, item.want)
		}
	}
}
