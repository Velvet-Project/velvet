package storage

import "testing"

// Only one performer's page corroborates, per site (two records merged
// because both listed IAFD's homepage). Each recognized site has its performer page and pages of
// it that are not one performer's: the homepage, a search, a listing.
func TestOnlyAPerformersOwnPageCorroborates(t *testing.T) {
	t.Parallel()
	for _, item := range []struct {
		url          string
		page, shared bool
	}{
		// IAFD.
		{"https://www.iafd.com/person.rme/id=7d58546c-0000-4000-8000-000000000001", true, true},
		{"https://www.iafd.com/person.rme/perfid=corinne/gender=f/corinne.htm", true, true},
		{"https://www.iafd.com/", false, true},
		{"https://www.iafd.com/results.asp?searchtype=comprehensive&searchstring=corinne", false, true},
		{"https://www.iafd.com/person.rme/id=", false, true},
		{"https://www.iafd.com/person.asp?perfid=corinne&gender=f", true, true},
		{"https://www.iafd.com/person.asp", false, true},
		{"https://www.iafd.com/title.rme/id=7d58546c-0000-4000-8000-000000000001", false, true},
		// Babepedia and Boobpedia.
		{"https://www.babepedia.com/babe/Corinne_Chase", true, true},
		{"https://www.babepedia.com/", false, true},
		{"https://www.babepedia.com/babelist", false, true},
		{"https://www.boobpedia.com/boobs/Corinne_Chase", true, true},
		{"https://www.boobpedia.com/wiki/index.php?search=corinne", false, true},
		// Providers' performer paths.
		{"https://stashdb.org/performers/7d58546c-0000-4000-8000-000000000001", true, false},
		{"https://stashdb.org/performers/7d58546c-0000-4000-8000-000000000001/scenes", true, false},
		{"https://stashdb.org/", false, false},
		{"https://stashdb.org/performers", false, false},
		{"https://stashdb.org/performers?q=corinne", false, false},
		{"https://theporndb.net/performers/corinne", true, false},
		{"https://api.theporndb.net/performers/corinne", true, false},
		{"https://theporndb.net/performer?id=abc12345", true, false},
		{"https://theporndb.net/", false, false},
		{"https://theporndb.net/scenes/corinne-scene", false, false},
		{"https://fansdb.cc/performers/0b9e5c1a-3f4d-4e2a-9c8b-7a6d5e4f3c2b", true, false},
		{"https://fansdb.cc/performers/abc", false, false},
		// Only an ID (a UUID on stash-box, or ThePornDB's own slug) names one performer: a site
		// page under /performers counts for nothing.
		{"https://stashdb.org/performers/search", false, false},
		{"https://stashdb.org/performers/add", false, false},
		{"https://stashdb.org/performers/corinne", false, false},
		{"https://stashdb.org/performers/7d58546c-0000-4000-8000-000000000001/somewhere", false, false},
		{"https://stashdb.org/performers/7d58546c-0000-4000-8000-000000000001/scenes/more", false, false},
		{"https://stashdb.org/performer?id=7d58546c-0000-4000-8000-000000000001", true, false},
		{"https://stashdb.org/performer?id=search", false, false},
		{"https://fansdb.cc/performers/search", false, false},
		{"https://fansdb.cc/performers/search?q=corinne", false, false},
		{"https://theporndb.net/performers/search", false, false},
		{"https://theporndb.net/performers/add", false, false},
		{"https://theporndb.net/performers/Corinne%20Chase", false, false},
		{"https://theporndb.net/performers/7d58546c-0000-4000-8000-000000000001", true, false},
		{"https://theporndb.net/performers/corinne/scenes", true, false},
		{"https://theporndb.net/performers/corinne/elsewhere", false, false},
		{"https://javdb.com/actors/abc", true, false},
		{"https://javdb.com/search?q=abc", false, false},
		// Other profile sites.
		{"https://www.indexxx.com/m/corinne", true, true},
		{"https://www.indexxx.com/", false, true},
		{"https://www.data18.com/name/corinne", true, true},
		{"https://www.data18.com/search/?k=corinne", false, true},
		{"https://www.adultfilmdatabase.com/actor/corinne-12345/", true, true},
		{"https://www.adultfilmdatabase.com/browse.cfm?type=actor", false, true},
		{"https://www.egafd.com/actresses/details.php/id/c12345", true, true},
		{"https://www.egafd.com/actresses/index.php", false, true},
		{"https://www.thenude.com/Corinne_12345.htm", true, true},
		{"https://www.thenude.com/", false, true},
		{"https://www.eurobabeindex.com/sbandoindex/corinne.html", true, true},
		{"https://www.eurobabeindex.com/sbandoindex/index.html", false, true},
		{"https://www.freeones.com/corinne/bio", true, true},
		{"https://www.freeones.com/corinne/links", true, true},
		{"https://www.freeones.com/html/c_links/Corinne_Chase/", true, true},
		// A bare /<name> is shaped like the site's own pages, and counts for nothing.
		{"https://www.freeones.com/corinne", false, true},
		{"https://www.freeones.com/about", false, true},
		{"https://www.freeones.com/forums", false, true},
		{"https://www.freeones.com/forums/threads/corinne.12345", false, true},
		{"https://www.freeones.com/html/c_links", false, true},
		{"https://www.freeones.com/de", false, true},
		{"https://www.freeones.com/babes", false, true},
		{"https://www.freeones.com/", false, true},
		// Social profiles, with a handle.
		{"https://twitter.com/corinne", true, true},
		{"https://x.com/corinne", true, true},
		{"https://x.com/search?q=corinne", false, true},
		{"https://twitter.com/", false, true},
		{"https://www.instagram.com/corinne.official/", true, true},
		{"https://www.instagram.com/explore/tags/corinne", false, true},
		{"https://onlyfans.com/corinne", true, true},
		{"https://onlyfans.com/", false, true},
		{"https://fansly.com/corinne/posts", true, true},
		{"https://fansly.com/explore", false, true},
		{"https://www.tiktok.com/@corinne", true, true},
		{"https://www.tiktok.com/discover/corinne", false, true},
		{"https://www.reddit.com/user/corinne", true, true},
		{"https://www.reddit.com/r/corinne", false, true},
		// Sites Core has no shape for, and lookalikes.
		{"https://www.someones-blog.example/models/corinne", false, false},
		{"https://stashdb.example.invalid/performers/corinne", false, false},
	} {
		page, shared := performerPageOf(normalizeProfileURL(item.url), nil)
		if page != item.page || page && shared != item.shared {
			t.Errorf("%s: page %v shared %v, want page %v shared %v", item.url, page, shared, item.page, item.shared)
		}
	}
}

// Another stash-box endpoint a record's namespace names has stash-box's performer pages.
func TestAStashBoxEndpointsPerformerPageCorroborates(t *testing.T) {
	t.Parallel()
	endpoint := func(host string) bool { return host == "pmvstash.org" }
	for link, want := range map[string]bool{"pmvstash.org/performers/0b9e5c1a-3f4d-4e2a-9c8b-7a6d5e4f3c2b": true,
		"pmvstash.org": false, "pmvstash.org/scenes/abc": false, "pmvstash.org/performers/abc": false,
		"pmvstash.org/performers/search": false, "otherbox.org/performers/0b9e5c1a-3f4d-4e2a-9c8b-7a6d5e4f3c2b": false} {
		if page, _ := performerPageOf(link, endpoint); page != want {
			t.Errorf("%s: page %v, want %v", link, page, want)
		}
	}
}
