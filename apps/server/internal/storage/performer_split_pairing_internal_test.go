package storage

import (
	"fmt"
	"slices"
	"testing"
)

// pairingFacts is a record holding the given IDs ("namespace:externalId"), oldest first.
func pairingFacts(keys ...string) splitFacts {
	facts := splitFacts{countries: map[string]string{}, disambiguations: map[string][]string{},
		scenes: map[string][]string{}, studios: map[string][]string{}}
	for index, key := range keys {
		alias := splitAlias{createdAt: fmt.Sprintf("2026-09-%02dT00:00:00Z", index+1)}
		for position := len(key) - 1; position >= 0; position-- {
			if key[position] == ':' {
				alias.namespace, alias.externalID = key[:position], key[position+1:]
				break
			}
		}
		facts.aliases = append(facts.aliases, alias)
	}
	return facts
}

func (facts splitFacts) onScene(scene string, keys ...string) splitFacts {
	facts.scenes[scene] = append(facts.scenes[scene], keys...)
	return facts
}

// How a record's IDs pair into people: only two StashDB people split a
// record; each other provider's ID goes with the StashDB person the evidence names best, several of
// one provider's IDs may go with one person, an ID the evidence names nobody for stays with the
// record, and equal best matches leave the record whole.
func TestPairingARecordsIDsIntoPeople(t *testing.T) {
	t.Parallel()
	for _, item := range []struct {
		name      string
		facts     splitFacts
		want      [][]string
		unmatched int
		ambiguous bool
	}{{
		name:  "one StashDB ID is one person, whatever else the record holds",
		facts: pairingFacts("stashdb:s1", "theporndb:t1", "theporndb:t2", "babepedia:b1"),
	}, {
		name: "a shared scene pairs each ThePornDB ID with its StashDB person",
		facts: pairingFacts("stashdb:s1", "theporndb:t1", "stashdb:s2", "theporndb:t2").
			onScene("a", "stashdb:s1", "theporndb:t1").onScene("b", "stashdb:s2", "theporndb:t2"),
		want: [][]string{{"stashdb:s1", "theporndb:t1"}, {"stashdb:s2", "theporndb:t2"}},
	}, {
		name: "two ThePornDB IDs of one StashDB person both go with it",
		facts: pairingFacts("stashdb:s1", "stashdb:s2", "theporndb:t1", "theporndb:t2").
			onScene("a", "stashdb:s1", "theporndb:t1").onScene("b", "stashdb:s1", "theporndb:t2").onScene("c", "stashdb:s2"),
		want: [][]string{{"stashdb:s1", "theporndb:t1", "theporndb:t2"}, {"stashdb:s2"}},
	}, {
		name: "an ID the evidence names nobody for stays with the record",
		facts: pairingFacts("stashdb:s1", "stashdb:s2", "theporndb:t1", "theporndb:t2").
			onScene("a", "stashdb:s2", "theporndb:t1"),
		want:      [][]string{{"stashdb:s1", "theporndb:t2"}, {"stashdb:s2", "theporndb:t1"}},
		unmatched: 1,
	}, {
		name: "different known countries rule a partner out, however many scenes",
		facts: func() splitFacts {
			facts := pairingFacts("stashdb:s1", "stashdb:s2", "theporndb:t1").onScene("a", "stashdb:s2", "theporndb:t1")
			facts.countries["stashdb:s2"], facts.countries["theporndb:t1"] = "RO", "US"
			return facts
		}(),
		want:      [][]string{{"stashdb:s1", "theporndb:t1"}, {"stashdb:s2"}},
		unmatched: 1,
	}, {
		name: "different known birth dates rule a partner out, however many scenes",
		facts: func() splitFacts {
			facts := pairingFacts("stashdb:s1", "stashdb:s2", "theporndb:t1").
				onScene("a", "stashdb:s1", "theporndb:t1").onScene("b", "stashdb:s1", "theporndb:t1").onScene("c", "stashdb:s2", "theporndb:t1")
			facts.birthDates = map[string]string{"stashdb:s1": "1990-03-01", "theporndb:t1": "1980-03-01", "stashdb:s2": "1980-03-01"}
			return facts
		}(),
		want: [][]string{{"stashdb:s1"}, {"stashdb:s2", "theporndb:t1"}},
	}, {
		name: "a studio and a country pair an ID no scene names with the StashDB person",
		facts: func() splitFacts {
			facts := pairingFacts("stashdb:s1", "stashdb:s2", "theporndb:t1").
				onScene("a", "stashdb:s1").onScene("b", "theporndb:t1").onScene("c", "stashdb:s2")
			facts.studios["a"], facts.studios["b"], facts.studios["c"] = []string{"studio-x"}, []string{"studio-x"}, []string{"studio-y"}
			facts.countries["stashdb:s1"], facts.countries["theporndb:t1"], facts.countries["stashdb:s2"] = "CZ", "CZ", "CZ"
			return facts
		}(),
		want: [][]string{{"stashdb:s1", "theporndb:t1"}, {"stashdb:s2"}},
	}, {
		name: "disambiguations sharing no word rule a partner out",
		facts: func() splitFacts {
			facts := pairingFacts("stashdb:s1", "stashdb:s2", "theporndb:t1").
				onScene("a", "stashdb:s1", "theporndb:t1").onScene("b", "stashdb:s2", "theporndb:t1")
			facts.disambiguations["stashdb:s1"] = []string{"Gals Out West"}
			facts.disambiguations["stashdb:s2"] = []string{"Pebble Society, 2017"}
			facts.disambiguations["theporndb:t1"] = []string{"Brunette, c2017-2020, PebbleSociety"}
			return facts
		}(),
		want: [][]string{{"stashdb:s1"}, {"stashdb:s2", "theporndb:t1"}},
	}, {
		name: "one ThePornDB ID equally tied to two StashDB people is ambiguous",
		facts: pairingFacts("stashdb:s1", "stashdb:s2", "theporndb:t1").
			onScene("a", "stashdb:s1", "theporndb:t1").onScene("b", "stashdb:s2", "theporndb:t1"),
		ambiguous: true,
	}, {
		name: "both StashDB spellings of one ID are one person; two of them are two",
		facts: pairingFacts("stashdb:s1", "stash-box:stashdb.org:performer:s1", "stash-box:stashdb.org:performer:s2").
			onScene("a", "stashdb:s1"),
		want: [][]string{{"stashdb:s1", "stash-box:stashdb.org:performer:s1"}, {"stash-box:stashdb.org:performer:s2"}},
	}, {
		name: "StashDB's redirect joins its two IDs",
		facts: func() splitFacts {
			facts := pairingFacts("stashdb:old", "stashdb:new")
			facts.redirects = []storedProviderRedirect{{namespace: "stashdb", from: "old", to: "new"}}
			return facts
		}(),
	}, {
		name:  "without StashDB, several of another provider's IDs are one person",
		facts: pairingFacts("theporndb:t1", "babepedia:b1", "theporndb:t2"),
	}} {
		t.Run(item.name, func(t *testing.T) {
			got := pairSplitPeople(item.facts)
			if got.ambiguous != item.ambiguous || !slices.EqualFunc(got.people, item.want, slices.Equal[[]string]) ||
				got.unmatched != item.unmatched {
				t.Fatalf("people %v unmatched %d ambiguous %v, want %v %d %v", got.people, got.unmatched, got.ambiguous,
					item.want, item.unmatched, item.ambiguous)
			}
		})
	}
}
