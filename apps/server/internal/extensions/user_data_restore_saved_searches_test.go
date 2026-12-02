package extensions

import (
	"context"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/userdata"
)

// countersFileFor is a counter file exactly as the plugin version serving
// contract writes it: the 10 home-rails.v6 categories (user-data 0.4.0), the
// 11 of home-rails.v7 (0.5.0), the 12 of home-rails.v8 (0.6.0), or all 13 of home-rails.v10 (0.8.0).
func countersFileFor(contract string, values map[string]int64) string {
	counters := clearCounters{}
	for _, category := range userdata.CategoriesFor(contract) {
		counters[category] = values[category]
	}
	return string(counters.encode())
}

func v6CountersFile(values map[string]int64) string {
	return countersFileFor(userdata.ContractV6, values)
}

// A 0.4.0 plugin's counter files have 10 keys, a 0.5.0 plugin's 11 and a
// 0.6.0 plugin's 12. Core reads each as the plugin does, and writes back the
// key set it read, so a restore never hands an older plugin a file it would
// refuse.
func TestCounterFilesKeepTheKeySetOfThePluginThatWroteThem(t *testing.T) {
	v6 := v6CountersFile(map[string]int64{"history": 3})
	if strings.Contains(v6, userdata.CategorySavedSearches) {
		t.Fatalf("a v6 counter file names saved_searches: %s", v6)
	}
	parsed, err := parseClearCounters([]byte(v6))
	if err != nil || len(parsed) != 10 || parsed["history"] != 3 {
		t.Fatalf("a 0.4.0 counter file: %v %v", parsed, err)
	}
	if string(parsed.encode()) != v6 {
		t.Fatalf("a 0.4.0 counter file is not written back unchanged:\n got %s\nwant %s", parsed.encode(), v6)
	}
	v7 := countersFileFor(userdata.ContractV7, map[string]int64{"history": 3, userdata.CategorySavedSearches: 5})
	parsed, err = parseClearCounters([]byte(v7))
	if err != nil || len(parsed) != 11 || parsed[userdata.CategorySavedSearches] != 5 || string(parsed.encode()) != v7 ||
		strings.Contains(v7, `"clips"`) {
		t.Fatalf("a 0.5.0 counter file: %v %v", parsed, err)
	}
	v8 := countersFileFor(userdata.ContractV8, map[string]int64{"history": 3, userdata.CategoryClips: 2})
	parsed, err = parseClearCounters([]byte(v8))
	if err != nil || len(parsed) != 12 || parsed[userdata.CategoryClips] != 2 || string(parsed.encode()) != v8 {
		t.Fatalf("a 0.6.0 counter file: %v %v", parsed, err)
	}
	// Any other key set still fails closed.
	partial := strings.Replace(v6, `"history":3,`, "", 1)
	for _, malformed := range []string{partial, strings.Replace(v6, `"settings"`, `"saved_searches"`, 1),
		strings.Replace(v7, `"saved_searches"`, `"clips"`, 1)} {
		if _, err := parseClearCounters([]byte(malformed)); err == nil {
			t.Fatalf("a malformed counter file was accepted: %s", malformed)
		}
	}
}

func TestARestoreMergesTenAndElevenKeyCountersByTheirUnion(t *testing.T) {
	registry := restorableUserDataProvider(t)
	writeOwned(t, registry.Registry, "clear-generations/"+restoreActorA+".json", v6CountersFile(map[string]int64{"history": 7}))
	writeOwned(t, registry.Registry, "clear-generations/"+restoreActorB+".json", v6CountersFile(map[string]int64{"resume": 1}))
	writeOwned(t, registry.Registry, "clear-generations-established/"+restoreActorA+".json", `{"highWater":7}`)
	writeOwned(t, registry.Registry, "clear-generations-established/"+restoreActorB+".json", `{"highWater":1}`)
	archive := ownedArchive(t, map[string]string{
		"data/clear-generations/" + restoreActorA + ".json":             countersFileFor(userdata.ContractV7, map[string]int64{"history": 3, userdata.CategorySavedSearches: 4}),
		"data/clear-generations-established/" + restoreActorA + ".json": `{"highWater":4}`,
		"data/clear-generations/" + restoreActorB + ".json":             v6CountersFile(map[string]int64{"resume": 2}),
		"data/clear-generations-established/" + restoreActorB + ".json": `{"highWater":2}`,
	})
	if err := registry.ImportOwnedData(context.Background(), UserDataPluginID, archive); err != nil {
		t.Fatal(err)
	}
	if got, want := readOwned(registry.Registry, "clear-generations/"+restoreActorA+".json"),
		countersFileFor(userdata.ContractV7, map[string]int64{"history": 7, userdata.CategorySavedSearches: 4}); got != want {
		t.Fatalf("a 10- and an 11-key file merge to 11 keys:\n got %s\nwant %s", got, want)
	}
	if got, want := readOwned(registry.Registry, "clear-generations/"+restoreActorB+".json"),
		v6CountersFile(map[string]int64{"resume": 2}); got != want {
		t.Fatalf("two 10-key files merge to 10 keys:\n got %s\nwant %s", got, want)
	}
}

// An 11-key (0.5.0) file and a 12-key (0.6.0) one merge to their union: all
// 12, a clips counter either side holds surviving.
func TestARestoreMergesElevenAndTwelveKeyCountersByTheirUnion(t *testing.T) {
	registry := restorableUserDataProvider(t)
	writeOwned(t, registry.Registry, "clear-generations/"+restoreActorA+".json",
		countersFileFor(userdata.ContractV7, map[string]int64{"history": 7, userdata.CategorySavedSearches: 2}))
	writeOwned(t, registry.Registry, "clear-generations-established/"+restoreActorA+".json", `{"highWater":7}`)
	archive := ownedArchive(t, map[string]string{
		"data/clear-generations/" + restoreActorA + ".json": countersFileFor(userdata.ContractV8,
			map[string]int64{"history": 3, userdata.CategorySavedSearches: 4, userdata.CategoryClips: 5}),
		"data/clear-generations-established/" + restoreActorA + ".json": `{"highWater":5}`,
	})
	if err := registry.ImportOwnedData(context.Background(), UserDataPluginID, archive); err != nil {
		t.Fatal(err)
	}
	if got, want := readOwned(registry.Registry, "clear-generations/"+restoreActorA+".json"),
		countersFileFor(userdata.ContractV8, map[string]int64{"history": 7, userdata.CategorySavedSearches: 4,
			userdata.CategoryClips: 5}); got != want {
		t.Fatalf("an 11- and a 12-key file merge to 12 keys:\n got %s\nwant %s", got, want)
	}
}
