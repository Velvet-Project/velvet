package storage

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

// The title chooser keeps only the winner and the chosen spelling, and asks
// the caller to stop reading at the first claim ranked below the winner, so
// a long claim history costs neither memory nor further rows.
func TestSceneTitleChooserStopsAtTheFirstLowerRankedClaim(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var chooser sceneTitleChooser
	for index, claim := range []sceneTitleClaim{
		{title: "Name Of Scene", providerKey: "beta", id: "3", authority: 50, confidence: 1, observed: at.Add(time.Hour)},
		{title: "Another Title", providerKey: "gamma", id: "2", authority: 50, confidence: 1, observed: at},
		{title: "name of scene!", providerKey: "alpha", id: "1", authority: 50, confidence: 1, observed: at},
	} {
		if !chooser.offer(claim) {
			t.Fatalf("an equal-ranked claim %d stopped the chooser", index)
		}
	}
	if chooser.offer(sceneTitleClaim{title: "NAME OF SCENE", providerKey: "aaa", id: "0", authority: 50,
		confidence: 0.5, observed: at}) {
		t.Fatal("a lower-ranked claim must stop the chooser")
	}
	if title := chooser.title(); title != "name of scene!" {
		t.Fatalf("chosen title %q, want the lowest provider key's spelling", title)
	}
	var empty sceneTitleChooser
	if empty.title() != "" {
		t.Fatal("no claim must choose no title")
	}
}

// TMDB is the only provider with an expiry policy; every other
// provider's claims stay eligible however old they are.
func TestTMDBIsTheOnlyProviderWithAClaimExpiryPolicy(t *testing.T) {
	t.Parallel()
	want := []providerExpiryPolicy{{adapterKind: MetadataProviderAdapterTMDB, pluginID: MetadataTMDBPluginID, retainMonths: 6}}
	if !reflect.DeepEqual(providerExpiryPolicies, want) {
		t.Fatalf("provider expiry policies changed: %#v", providerExpiryPolicies)
	}
	if !reflect.DeepEqual(entityClaimExpiry, want) {
		t.Fatalf("entity claims must apply exactly the provider expiry policies: %#v", entityClaimExpiry)
	}
}

// The predicate keeps the shape entity resolution used before the module
// existed, so both engines plan and compare it identically. Its cutoff is a
// whole second without zone: on 2026-08-31 no February
// observation is still eligible, so the cutoff is the start of March rather
// than a rolled-over 2026-03-03.
func TestUnexpiredClaimSQLKeepsTheEntityExpiryPredicate(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
	predicate, arguments := unexpiredClaimSQL(providerExpiryPolicies, "p", "c", now)
	if predicate != "((p.adapter_kind <> ? AND p.plugin_id <> ?) OR c.observed_at >= ?)" {
		t.Fatalf("predicate changed: %s", predicate)
	}
	if !reflect.DeepEqual(arguments, []any{MetadataProviderAdapterTMDB, MetadataTMDBPluginID, "2026-03-01T00:00:00"}) {
		t.Fatalf("predicate arguments changed: %#v", arguments)
	}
	if predicate, arguments := unexpiredClaimSQL(nil, "p", "c", now); predicate != "1=1" || arguments != nil {
		t.Fatalf("no policies must expire nothing: %s %#v", predicate, arguments)
	}
}

// Every family that reads TMDB-sourced claims applies the provider expiry
// policies: entity claims, scene-provider claims and scene titles.
// Assisted claims have no expiry hook at all, so they never expire.
func TestEveryTMDBSourcedClaimFamilyAppliesProviderExpiry(t *testing.T) {
	t.Parallel()
	for name, policies := range map[string][]providerExpiryPolicy{"entity": entityClaimExpiry,
		"scene-provider": sceneProviderClaimExpiry, "scene title": sceneTitleClaimExpiry} {
		if !reflect.DeepEqual(policies, providerExpiryPolicies) {
			t.Fatalf("%s claims must apply exactly the provider expiry policies: %#v", name, policies)
		}
	}
}

// The SQL cutoff is the exact inverse of expiresAt: comparing the
// stored observation text with the formatted cutoff, as unexpiredClaimSQL does,
// keeps a claim eligible exactly while now is before its expiresAt. Checked for
// observations across two years at odd offsets, with and without fractions,
// at instants around each expiry and across the months either side of it.
func TestClaimExpiryCutoffInvertsExpiresAt(t *testing.T) {
	t.Parallel()
	eligibleBySQL := func(observed, now time.Time) bool {
		return formatTime(observed) >= tmdbClaimExpiry.cutoff(now).Format(claimObservationSecondLayout)
	}
	start := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	for observed := start; observed.Before(start.AddDate(2, 0, 0)); observed = observed.Add(7*time.Hour + 13*time.Minute + 370*time.Millisecond) {
		for _, candidate := range []time.Time{observed, observed.Truncate(time.Second), observed.Truncate(24 * time.Hour),
			observed.Truncate(24 * time.Hour).Add(-time.Nanosecond)} {
			expiresAt := tmdbClaimExpiry.expiresAt(candidate)
			probes := []time.Time{expiresAt, expiresAt.Add(-time.Nanosecond), expiresAt.Add(time.Nanosecond),
				expiresAt.Add(-time.Second), expiresAt.Add(time.Second)}
			for now := candidate.AddDate(0, 5, 0); now.Before(candidate.AddDate(0, 7, 0)); now = now.Add(5*time.Hour + 500*time.Millisecond) {
				probes = append(probes, now)
			}
			for _, now := range probes {
				if got, want := eligibleBySQL(candidate, now), now.Before(expiresAt); got != want {
					t.Fatalf("observed %s now %s: SQL eligibility %t, but expiresAt %s", formatTime(candidate),
						formatTime(now), got, formatTime(expiresAt))
				}
			}
		}
	}
}

// Monotonic expiry needs both halves of the rule to only rise: a later
// observation never expires earlier, and a later clock never brings an
// older observation back.
func TestClaimExpiryOnlyMovesForward(t *testing.T) {
	t.Parallel()
	start := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	previousExpiry, previousCutoff := tmdbClaimExpiry.expiresAt(start), tmdbClaimExpiry.cutoff(start)
	for instant := start; instant.Before(start.AddDate(4, 0, 0)); instant = instant.Add(9*time.Minute + 250*time.Millisecond) {
		expiry, cutoff := tmdbClaimExpiry.expiresAt(instant), tmdbClaimExpiry.cutoff(instant)
		if expiry.Before(previousExpiry) {
			t.Fatalf("observed %s expires at %s, before an earlier observation's %s", instant, expiry, previousExpiry)
		}
		if cutoff.Before(previousCutoff) {
			t.Fatalf("cutoff fell from %s to %s at %s", previousCutoff, cutoff, instant)
		}
		if !expiry.After(instant) || expiry.After(instant.AddDate(0, 6, 0).Add(time.Second)) {
			t.Fatalf("observed %s expires at %s, outside six calendar months", instant, expiry)
		}
		previousExpiry, previousCutoff = expiry, cutoff
	}
}

// Each scene family keeps its own order.
func TestSceneClaimFamiliesKeepTheirOwnOrders(t *testing.T) {
	t.Parallel()
	for name, got := range map[string]string{
		"c.authority DESC,c.confidence DESC,p.provider_key,c.field_name,c.id":                                                                       sceneProviderClaimRankOrder,
		"claim.authority DESC,claim.confidence DESC,claim.created_at DESC,claim.id DESC":                                                            assistedSceneClaimRankOrder,
		"authority DESC,confidence DESC,(substr(observed_at,1,19)||substr(rtrim(substr(observed_at,21),'Z')||'000000000',1,9)) DESC,provider_id,id": sceneTitleClaimRankOrder,
	} {
		if got != name {
			t.Fatalf("family order changed: got %q want %q", got, name)
		}
	}
	if !strings.Contains(sceneSummaryColumns, assistedSceneDescriptionSQL("scene.id")) {
		t.Fatal("browse summaries must resolve the assisted description through the shared fragment")
	}
}
