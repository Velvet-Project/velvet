package storage

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
)

// TestPerformerSplitExtractEstimate runs the split's pairing over a read-only extract of a
// library's performers holding two StashDB IDs. Evidence, not a contract: it
// runs only with VELVET_PERFORMER_SPLIT_EXTRACT naming the extract's directory, which holds
// phase1.jsonl (each record's IDs and claims) and, once written, phase2.jsonl (their scenes'
// provider claims and studios). Without phase2.jsonl it writes several.txt, the records that still
// hold several people after each provider's own joins, whose scenes phase 2 extracts.
func TestPerformerSplitExtractEstimate(t *testing.T) {
	t.Parallel()
	dir := os.Getenv("VELVET_PERFORMER_SPLIT_EXTRACT")
	if dir == "" {
		t.Skip("set VELVET_PERFORMER_SPLIT_EXTRACT to estimate the split over a library extract")
	}
	type record struct {
		aliases []splitAlias
		claims  []splitClaim
		scenes  [][3]string // scene, provider key, value
		studios [][2]string // scene, studio
	}
	records := map[string]*record{}
	get := func(entity string) *record {
		if records[entity] == nil {
			records[entity] = &record{}
		}
		return records[entity]
	}
	read := func(name string) bool {
		file, err := os.Open(filepath.Join(dir, name))
		if os.IsNotExist(err) {
			return false
		}
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		scanner := bufio.NewScanner(file)
		scanner.Buffer(make([]byte, 1<<20), 64<<20)
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" || !strings.HasPrefix(line, "{") {
				continue
			}
			var item map[string]string
			if err := json.Unmarshal([]byte(line), &item); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			switch item["t"] {
			case "alias":
				get(item["e"]).aliases = append(get(item["e"]).aliases,
					splitAlias{namespace: item["ns"], externalID: item["id"], createdAt: item["at"]})
			case "claim":
				get(item["e"]).claims = append(get(item["e"]).claims, splitClaim{id: item["cid"], field: item["f"],
					value: item["v"], provider: item["p"], evidence: item["ev"], createdAt: item["at"]})
			case "scene":
				get(item["e"]).scenes = append(get(item["e"]).scenes, [3]string{item["s"], item["p"], item["v"]})
			case "studio":
				get(item["e"]).studios = append(get(item["e"]).studios, [2]string{item["s"], item["st"]})
			}
		}
		if err := scanner.Err(); err != nil {
			t.Fatal(err)
		}
		return true
	}
	read("phase1.jsonl")
	withScenes := read("phase2.jsonl")
	entities := slices.Sorted(func(yield func(string) bool) {
		for entity := range records {
			if !yield(entity) {
				return
			}
		}
	})
	var several, split, newPerformers, unmatched, ambiguous, whole int
	severalIDs := []string{}
	for _, entity := range entities {
		item := records[entity]
		// As planPerformerSplitTx reads them.
		sort.Slice(item.aliases, func(i, j int) bool {
			left, right := item.aliases[i], item.aliases[j]
			if left.createdAt != right.createdAt {
				return left.createdAt < right.createdAt
			}
			if left.namespace != right.namespace {
				return left.namespace < right.namespace
			}
			return left.externalID < right.externalID
		})
		sort.Slice(item.claims, func(i, j int) bool { return item.claims[i].id < item.claims[j].id })
		facts := splitFacts{aliases: item.aliases, countries: map[string]string{}, disambiguations: map[string][]string{},
			scenes: map[string][]string{}, studios: map[string][]string{}}
		held := newSplitHeldIDs(item.aliases)
		attributeSplitClaims(item.claims, held)
		facts.addClaims(item.claims)
		// As storedProviderRedirectsTx reads them: chains from an ID the record holds, transitively.
		stated := []storedProviderRedirect{}
		for _, claim := range item.claims {
			if strings.Contains(claim.evidence, "mergedIntoId") {
				if redirect, found := providerRedirectFromClaims([]ProviderMetadataClaim{{EvidenceJSON: json.RawMessage(claim.evidence)}}); found {
					stated = append(stated, storedProviderRedirect{namespace: canonicalProviderNamespace(claim.provider), from: redirect.from, to: redirect.to})
				}
			}
		}
		facts.redirects = append(facts.redirects, redirectsFromHeldIDs(stated, func(redirect storedProviderRedirect) bool {
			_, found := held.find(redirect.namespace, redirect.from)
			return found
		})...)
		facts.redirects = append(facts.redirects, splitListingJoins(item.claims)...)
		for _, scene := range item.scenes {
			for _, key := range sceneClaimNames(scene[1], scene[2], held) {
				if !slices.Contains(facts.scenes[scene[0]], key) {
					facts.scenes[scene[0]] = append(facts.scenes[scene[0]], key)
				}
			}
		}
		for _, studio := range item.studios {
			facts.studios[studio[0]] = append(facts.studios[studio[0]], studio[1])
		}
		paired := pairSplitPeople(facts)
		if entity == os.Getenv("VELVET_PERFORMER_SPLIT_SHOW") {
			t.Logf("%s: people %v unmatched %d ambiguous %v countries %v disambiguations %v", entity, paired.people,
				paired.unmatched, paired.ambiguous, facts.countries, facts.disambiguations)
		}
		if !paired.ambiguous && len(paired.people) < 2 {
			whole++
			continue
		}
		several++
		severalIDs = append(severalIDs, entity)
		if paired.ambiguous {
			ambiguous++
			continue
		}
		split++
		newPerformers += len(paired.people) - 1
		unmatched += paired.unmatched
	}
	t.Logf("records %d: one StashDB person (or none) after StashDB's own joins %d, several StashDB people %d", len(entities), whole, several)
	if !withScenes {
		if err := os.WriteFile(filepath.Join(dir, "several.txt"), []byte(strings.Join(severalIDs, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote several.txt; extract phase 2 for those records")
		return
	}
	t.Logf("split %d into %d new performers; other providers' IDs no evidence pairs, left with the record %d; ambiguous, left whole %d",
		split, newPerformers, unmatched, ambiguous)
}

// TestProviderRedirectChainExtractEstimate counts, over a read-only extract of a library's
// performer IDs and the redirects their claims state (redirects.jsonl in
// VELVET_PERFORMER_SPLIT_EXTRACT), the performers holding a redirected ID whose chain ends at an ID
// they do not hold, and the chains that would be parked. Evidence, not a contract.
// A chain ending at another performer's ID merges the two unless the pair holds two StashDB people
// StashDB has not joined, which becomes a possible same performer: with
// redirect-claims.jsonl (both performers' external_alias claims) present, its listings join too;
// without it, the test writes redirect-pairs.txt, the performers to extract it for.
func TestProviderRedirectChainExtractEstimate(t *testing.T) {
	t.Parallel()
	dir := os.Getenv("VELVET_PERFORMER_SPLIT_EXTRACT")
	if dir == "" {
		t.Skip("set VELVET_PERFORMER_SPLIT_EXTRACT to count redirect chains over a library extract")
	}
	file, err := os.Open(filepath.Join(dir, "redirects.jsonl"))
	if err != nil {
		t.Skip(err)
	}
	defer file.Close()
	owners := map[string]string{} // provider\x00id -> performer
	held := map[string]map[string]bool{}
	ids := map[string][]heldProviderID{}
	stated := map[string][]storedProviderRedirect{}
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 1<<20), 64<<20)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var item map[string]string
		if err := json.Unmarshal([]byte(line), &item); err != nil {
			t.Fatal(err)
		}
		switch item["t"] {
		case "alias":
			key := PerformerIDProvider(item["ns"]) + "\x00" + item["id"]
			owners[key] = item["e"]
			if held[item["e"]] == nil {
				held[item["e"]] = map[string]bool{}
			}
			held[item["e"]][key] = true
			ids[item["e"]] = append(ids[item["e"]], heldProviderID{namespace: item["ns"], externalID: item["id"]})
		case "redirect":
			stated[item["e"]] = append(stated[item["e"]], storedProviderRedirect{namespace: item["p"], from: item["from"], to: item["to"]})
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	var withRedirects, endHeld, endOther, endNobody, multiHop int
	parked := map[string]int{}
	pairs := [][2]string{}
	for entity, redirects := range stated {
		kept := redirectsFromHeldIDs(redirects, func(redirect storedProviderRedirect) bool {
			return held[entity][PerformerIDProvider(redirect.namespace)+"\x00"+redirect.from]
		})
		if len(kept) == 0 {
			continue
		}
		withRedirects++
		ends, stuck := providerRedirectChainEnds(kept)
		for _, chain := range stuck {
			parked[chain.Reason]++
		}
		elsewhere, other, hops := false, false, false
		for _, end := range ends {
			if !held[entity][PerformerIDProvider(end.namespace)+"\x00"+end.from] {
				continue
			}
			hops = hops || len(end.chain) > 2
			if key := PerformerIDProvider(end.namespace) + "\x00" + end.to; !held[entity][key] {
				elsewhere = true
				if owner := owners[key]; owner != "" {
					other = true
					pairs = append(pairs, [2]string{entity, owner})
				}
			}
		}
		switch {
		case !elsewhere:
			endHeld++
		case other:
			endOther++
		default:
			endNobody++
		}
		if hops {
			multiHop++
		}
	}
	t.Logf("performers holding a redirected ID: %d; chain ends at an ID they hold %d, held by another performer %d, held by none %d",
		withRedirects, endHeld, endOther, endNobody)
	t.Logf("with a chain of two hops or more: %d; parked: %v", multiHop, parked)
	listings := map[string][]splitClaim{}
	claims, err := os.Open(filepath.Join(dir, "redirect-claims.jsonl"))
	if os.IsNotExist(err) {
		entities := []string{}
		for _, pair := range pairs {
			entities = append(entities, pair[0], pair[1])
		}
		slices.Sort(entities)
		if err := os.WriteFile(filepath.Join(dir, "redirect-pairs.txt"), []byte(strings.Join(slices.Compact(entities), "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote redirect-pairs.txt; extract redirect-claims.jsonl for those performers")
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	defer claims.Close()
	scanner = bufio.NewScanner(claims)
	scanner.Buffer(make([]byte, 1<<20), 64<<20)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var item map[string]string
		if err := json.Unmarshal([]byte(line), &item); err != nil {
			t.Fatal(err)
		}
		listings[item["e"]] = append(listings[item["e"]], splitClaim{id: item["cid"], field: item["f"], value: item["v"],
			provider: item["p"], evidence: item["ev"], createdAt: item["at"]})
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	// As the redirect merge's StashDB guard sees the pair: both performers' IDs, joined by their
	// redirects and by the IDs one fetch lists.
	var merges, proposals int
	seen := map[[2]string]bool{}
	for _, pair := range pairs {
		key := pair
		if key[1] < key[0] {
			key[0], key[1] = key[1], key[0]
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		union := append(slices.Clone(ids[pair[0]]), ids[pair[1]]...)
		inUnion := map[string]bool{}
		for _, id := range union {
			inUnion[PerformerIDProvider(id.namespace)+"\x00"+id.externalID] = true
		}
		joins := redirectsFromHeldIDs(append(slices.Clone(stated[pair[0]]), stated[pair[1]]...), func(redirect storedProviderRedirect) bool {
			return inUnion[PerformerIDProvider(redirect.namespace)+"\x00"+redirect.from]
		})
		joins = append(joins, splitListingJoins(listings[pair[0]])...)
		joins = append(joins, splitListingJoins(listings[pair[1]])...)
		if _, conflict := performerProviderConflict(union, joins); conflict {
			proposals++
			t.Logf("possible same performer: %s and %s", pair[0], pair[1])
			continue
		}
		merges++
	}
	t.Logf("pairs a redirect joins: %d; merged %d, possible same performer (two StashDB people StashDB has not joined) %d",
		len(seen), merges, proposals)
}
