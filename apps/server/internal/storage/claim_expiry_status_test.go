package storage_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"
)

// Expired claim status. Every claim in the public entity claim
// lists states whether Claim Resolution may use it. The status is decided by
// the very predicate and clock resolution uses, so the list and the resolved
// value cannot disagree; an expired claim also reports when it expired.

func TestEntityClaimExpiryStatus(t *testing.T) {
	t.Parallel()
	runEntityClaimExpiryStatus(t, storagetest.Open(t))
}

// listedClaim is the status part of one listed claim, keyed by its value.
type listedClaim struct {
	status    storage.MetadataClaimStatus
	expiredAt *time.Time
}

func (fixture entityClaimFixture) listed(entity storage.CatalogEntity, field string) map[string]listedClaim {
	fixture.t.Helper()
	claims, err := fixture.database.ListMetadataClaims(fixture.ctx, entity.ID, field)
	if err != nil {
		fixture.t.Fatalf("list %s claims: %v", field, err)
	}
	listed := map[string]listedClaim{}
	for _, claim := range claims {
		listed[string(claim.ValueJSON)] = listedClaim{status: claim.Status, expiredAt: claim.ExpiredAt}
	}
	return listed
}

func expectListedClaim(t *testing.T, label string, got listedClaim, status storage.MetadataClaimStatus, expiredAt *time.Time) {
	t.Helper()
	if got.status != status {
		t.Fatalf("%s: status %q, want %q", label, got.status, status)
	}
	switch {
	case expiredAt == nil && got.expiredAt != nil:
		t.Fatalf("%s: a claim that is not expired reports expiredAt %s", label, got.expiredAt)
	case expiredAt != nil && (got.expiredAt == nil || !got.expiredAt.Equal(*expiredAt)):
		t.Fatalf("%s: expiredAt %v, want %s", label, got.expiredAt, expiredAt)
	}
}

func timeAt(value time.Time) *time.Time { return &value }

func runEntityClaimExpiryStatus(t *testing.T, database *storage.Database) {
	fixture := newEntityClaimFixture(t, database)
	ctx := fixture.ctx
	clock := claimResolutionNow
	storage.SetClaimResolutionClockForTest(database, func() time.Time { return clock })
	t.Cleanup(func() { storage.SetClaimResolutionClockForTest(database, nil) })
	alpha := fixture.provider("status-alpha")
	adapter, plugin := fixture.tmdbAdapterProvider("status-tmdb"), fixture.tmdbPluginProvider("status-tmdb-plugin")

	t.Run("each listed claim states whether resolution may use it", func(t *testing.T) {
		clock = claimResolutionNow
		entity := fixture.entity("Status")
		expiredObserved := time.Date(2026, 1, 15, 9, 30, 0, 0, time.UTC)
		fixture.claim(adapter, entity, "name", `"Expired adapter"`, 100, 1, expiredObserved)
		fixture.claim(plugin, entity, "name", `"Expired plugin"`, 100, 1, expiredObserved)
		fixture.claim(plugin, entity, "name", `"Fresh plugin"`, 90, 1, claimResolutionNow.AddDate(0, -5, 0))
		fixture.claim(alpha, entity, "name", `"Ancient non-expiring"`, 5, 0.1, claimResolutionNow.AddDate(-9, 0, 0))

		listed := fixture.listed(entity, "name")
		if len(listed) != 4 {
			t.Fatalf("every stored claim must stay listed: %#v", listed)
		}
		// Six calendar months after 2026-01-15T09:30:00Z, the first whole
		// second the claim is no longer eligible.
		expiredAt := timeAt(time.Date(2026, 7, 15, 9, 30, 1, 0, time.UTC))
		expectListedClaim(t, "expired adapter", listed[`"Expired adapter"`], storage.MetadataClaimExpired, expiredAt)
		expectListedClaim(t, "expired plugin", listed[`"Expired plugin"`], storage.MetadataClaimExpired, expiredAt)
		expectListedClaim(t, "fresh TMDB", listed[`"Fresh plugin"`], storage.MetadataClaimEligible, nil)
		expectListedClaim(t, "provider without expiry", listed[`"Ancient non-expiring"`], storage.MetadataClaimEligible, nil)

		// The fresh claim from the same provider wins; the expired ones are
		// neither the winner nor candidates.
		resolution := fixture.resolve(entity, "name")
		expectClaimResolution(t, "fresh wins", resolution, `"Fresh plugin"`, "status-tmdb-plugin", "highest authority", 2)
		expectListAgreesWithResolution(t, fixture, entity, "name")
	})

	t.Run("a claim no library provider supplies is listed but never resolves", func(t *testing.T) {
		clock = claimResolutionNow
		entity := fixture.entity("No provider")
		if _, _, err := database.SetMetadataOverride(ctx, storage.SetMetadataOverrideParams{EntityID: entity.ID,
			Field: "name", ValueJSON: json.RawMessage(`"Manual"`), Actor: "operator"}); err != nil {
			t.Fatal(err)
		}
		expectListedClaim(t, "manual seed", fixture.listed(entity, "name")[`"Manual"`], storage.MetadataClaimNoProvider, nil)

		// The entity graph projects the active override as the field's
		// effective claim: it is what resolves, so it is eligible.
		graph, err := database.GetCatalogEntityGraph(ctx, entity.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(graph.Claims) != 1 || graph.Claims[0].Status != storage.MetadataClaimEligible || graph.Claims[0].ExpiredAt != nil {
			t.Fatalf("projected override must be an eligible, non-expiring claim: %#v", graph.Claims)
		}
	})

	t.Run("the entity graph lists the same status", func(t *testing.T) {
		clock = claimResolutionNow
		entity := fixture.entity("Graph")
		fixture.claim(adapter, entity, "overview", `"Expired overview"`, 100, 1, time.Date(2026, 1, 15, 9, 30, 0, 0, time.UTC))
		fixture.claim(alpha, entity, "overview", `"Live overview"`, 10, 1, claimResolutionNow.AddDate(0, 0, -1))
		graph, err := database.GetCatalogEntityGraph(ctx, entity.ID)
		if err != nil {
			t.Fatal(err)
		}
		statuses := map[string]listedClaim{}
		for _, claim := range graph.Claims {
			statuses[string(claim.ValueJSON)] = listedClaim{status: claim.Status, expiredAt: claim.ExpiredAt}
		}
		expectListedClaim(t, "graph expired", statuses[`"Expired overview"`], storage.MetadataClaimExpired,
			timeAt(time.Date(2026, 7, 15, 9, 30, 1, 0, time.UTC)))
		expectListedClaim(t, "graph live", statuses[`"Live overview"`], storage.MetadataClaimEligible, nil)
	})

	t.Run("status flips exactly where resolution stops using the claim", func(t *testing.T) {
		observed := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
		boundary := time.Date(2026, 9, 10, 12, 0, 1, 0, time.UTC)
		entity := fixture.entity("Boundary")
		fixture.claim(plugin, entity, "overview", `"TMDB"`, 100, 1, observed)
		fixture.claim(alpha, entity, "overview", `"Fallback"`, 1, 0.1, observed)
		for _, testCase := range []struct {
			label     string
			now       time.Time
			status    storage.MetadataClaimStatus
			expiredAt *time.Time
		}{
			{"six calendar months later", time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC), storage.MetadataClaimEligible, nil},
			{"the last nanosecond of that second", boundary.Add(-time.Nanosecond), storage.MetadataClaimEligible, nil},
			{"the next whole second", boundary, storage.MetadataClaimExpired, timeAt(boundary)},
			{"long after", boundary.AddDate(1, 0, 0), storage.MetadataClaimExpired, timeAt(boundary)},
		} {
			clock = testCase.now
			expectListedClaim(t, testCase.label, fixture.listed(entity, "overview")[`"TMDB"`], testCase.status, testCase.expiredAt)
			expectListAgreesWithResolution(t, fixture, entity, "overview")
		}
	})

	t.Run("a claim observed on any day of a year never becomes eligible again", func(t *testing.T) {
		// Monotonic claim expiry. One TMDB claim is observed on
		// every UTC day from 2027-08-01 to 2028-07-31, which takes in every
		// month end, the 2028 leap day and observations whose six-month
		// anniversary does not exist (2027-08-30 → February 2028). Half the
		// observations carry a sub-second fraction. The clock then walks every
		// day from 2028-01-01 to 2029-02-28, twice a day: once a claim is
		// expired it stays expired, and its expiredAt never moves.
		// The public list returns at most 200 claims per field, so each half
		// of the year is observed on its own entity.
		entities := []storage.CatalogEntity{fixture.entity("Every day, first half"), fixture.entity("Every day, second half")}
		for _, entity := range entities {
			fixture.claim(alpha, entity, "overview", `"Fallback"`, 1, 0.1, claimResolutionNow)
		}
		entityOf := map[string]storage.CatalogEntity{}
		observedOn := map[string]time.Time{}
		first, last := time.Date(2027, 8, 1, 0, 0, 0, 0, time.UTC), time.Date(2028, 7, 31, 0, 0, 0, 0, time.UTC)
		for day, index := first, 0; !day.After(last); day, index = day.AddDate(0, 0, 1), index+1 {
			observed := day.Add(time.Duration(index%24)*time.Hour + 17*time.Minute)
			if index%2 == 1 {
				observed = observed.Add(250 * time.Millisecond)
			}
			value := `"TMDB ` + observed.Format(time.RFC3339Nano) + `"`
			entity := entities[index*len(entities)/366]
			fixture.claim(plugin, entity, "overview", value, 100, 1, observed)
			observedOn[value], entityOf[value] = observed, entity
		}
		expiredAt := map[string]time.Time{}
		for day := time.Date(2028, 1, 1, 0, 0, 0, 0, time.UTC); day.Before(time.Date(2029, 3, 1, 0, 0, 0, 0, time.UTC)); day = day.AddDate(0, 0, 1) {
			for _, now := range []time.Time{day, day.Add(12*time.Hour + 750*time.Millisecond)} {
				clock = now
				listed := map[string]listedClaim{}
				for _, entity := range entities {
					for value, claim := range fixture.listed(entity, "overview") {
						if entityOf[value].ID == entity.ID {
							listed[value] = claim
						}
					}
					expectListAgreesWithResolution(t, fixture, entity, "overview")
				}
				for value, observed := range observedOn {
					got := listed[value]
					since, wasExpired := expiredAt[value]
					switch {
					case got.status == storage.MetadataClaimEligible:
						if wasExpired {
							t.Fatalf("claim observed %s expired at %s but is eligible again at %s", observed, since, now)
						}
						if got.expiredAt != nil {
							t.Fatalf("claim observed %s is eligible at %s but reports expiredAt %s", observed, now, got.expiredAt)
						}
					case got.status == storage.MetadataClaimExpired && got.expiredAt != nil:
						if got.expiredAt.After(now) {
							t.Fatalf("claim observed %s at %s reports expiredAt %s, after the read", observed, now, got.expiredAt)
						}
						if wasExpired && !got.expiredAt.Equal(since) {
							t.Fatalf("claim observed %s: expiredAt moved from %s to %s at %s", observed, since, got.expiredAt, now)
						}
						expiredAt[value] = *got.expiredAt
					default:
						t.Fatalf("claim observed %s at %s: unexpected listing %#v", observed, now, got)
					}
				}
			}
		}
		if len(expiredAt) != len(observedOn) {
			t.Fatalf("every claim must have expired by 2029-03-01: %d of %d", len(expiredAt), len(observedOn))
		}
	})

	t.Run("expiredAt is six calendar months on, or the end of a month that is too short", func(t *testing.T) {
		// expiredAt is fixed by the observation and the provider policy alone,
		// and it is exactly the instant resolution first rejects the claim: the
		// nanosecond before it the claim still resolves, from it on it never
		// does. The policy keeps a claim for six calendar months through the
		// end of its observation second; when that day does not exist, the
		// claim expires as the shorter month ends.
		for _, testCase := range []struct {
			observed, expiredAt time.Time
		}{
			// The issue's example: no early expiry on 2026-08-30.
			{time.Date(2026, 3, 2, 12, 0, 0, 0, time.UTC), time.Date(2026, 9, 2, 12, 0, 1, 0, time.UTC)},
			{time.Date(2026, 3, 31, 8, 0, 0, 0, time.UTC), time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)},
			{time.Date(2026, 8, 29, 12, 0, 0, 0, time.UTC), time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)},
			{time.Date(2026, 8, 31, 23, 59, 59, 900000000, time.UTC), time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)},
			{time.Date(2027, 8, 29, 6, 0, 0, 0, time.UTC), time.Date(2028, 2, 29, 6, 0, 1, 0, time.UTC)},
			{time.Date(2027, 8, 30, 6, 0, 0, 0, time.UTC), time.Date(2028, 3, 1, 0, 0, 0, 0, time.UTC)},
			{time.Date(2028, 2, 29, 12, 0, 0, 0, time.UTC), time.Date(2028, 8, 29, 12, 0, 1, 0, time.UTC)},
			{time.Date(2026, 12, 31, 18, 30, 0, 250, time.UTC), time.Date(2027, 7, 1, 0, 0, 0, 0, time.UTC)},
			{time.Date(2026, 1, 31, 23, 59, 59, 0, time.UTC), time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)},
			{time.Date(2026, 6, 30, 23, 59, 59, 999999999, time.UTC), time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)},
		} {
			label := testCase.observed.Format(time.RFC3339Nano)
			entity := fixture.entity("First rejection " + label)
			fixture.claim(plugin, entity, "overview", `"TMDB"`, 100, 1, testCase.observed)
			fixture.claim(alpha, entity, "overview", `"Fallback"`, 1, 0.1, claimResolutionNow)
			for _, probe := range []struct {
				now    time.Time
				status storage.MetadataClaimStatus
				winner string
			}{
				{testCase.expiredAt.Add(-time.Second), storage.MetadataClaimEligible, `"TMDB"`},
				{testCase.expiredAt.Add(-time.Nanosecond), storage.MetadataClaimEligible, `"TMDB"`},
				{testCase.expiredAt, storage.MetadataClaimExpired, `"Fallback"`},
				{testCase.expiredAt.AddDate(0, 0, 1), storage.MetadataClaimExpired, `"Fallback"`},
				{testCase.expiredAt.AddDate(0, 1, 0), storage.MetadataClaimExpired, `"Fallback"`},
				{testCase.expiredAt.AddDate(2, 0, 0), storage.MetadataClaimExpired, `"Fallback"`},
			} {
				clock = probe.now
				var want *time.Time
				if probe.status == storage.MetadataClaimExpired {
					want = timeAt(testCase.expiredAt)
				}
				expectListedClaim(t, label+" at "+probe.now.Format(time.RFC3339Nano), fixture.listed(entity, "overview")[`"TMDB"`],
					probe.status, want)
				if resolved := fixture.resolve(entity, "overview"); string(resolved.ValueJSON) != probe.winner {
					t.Fatalf("%s at %s: resolved %s, want %s", label, probe.now.Format(time.RFC3339Nano), resolved.ValueJSON, probe.winner)
				}
				expectListAgreesWithResolution(t, fixture, entity, "overview")
			}
		}
	})

	t.Run("observations in the same second expire at the same moment", func(t *testing.T) {
		// Stored observation text orders "12:00:00Z" after "12:00:00.5Z", so a
		// text cutoff inside that second used to expire the fractional claims
		// first. Whole- and fractional-second observations of one second now
		// share their status at every instant and one expiredAt.
		entity := fixture.entity("Same second")
		fixture.claim(alpha, entity, "overview", `"Fallback"`, 1, 0.1, claimResolutionNow)
		second := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
		values := []string{}
		for index, fraction := range []time.Duration{0, time.Nanosecond, time.Millisecond, 500 * time.Millisecond,
			time.Second - time.Nanosecond} {
			value := `"TMDB ` + string(rune('a'+index)) + `"`
			fixture.claim(plugin, entity, "overview", value, 100, 1, second.Add(fraction))
			values = append(values, value)
		}
		anniversary := time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC)
		probes := []time.Time{anniversary.Add(-time.Nanosecond), anniversary.Add(time.Second - time.Nanosecond),
			anniversary.Add(time.Second), anniversary.Add(time.Second + time.Nanosecond)}
		for step := -time.Second; step <= 2*time.Second; step += 50 * time.Millisecond {
			probes = append(probes, anniversary.Add(step))
		}
		for _, now := range probes {
			clock = now
			listed := fixture.listed(entity, "overview")
			reference := listed[values[0]]
			for _, value := range values[1:] {
				got := listed[value]
				if got.status != reference.status || (got.expiredAt == nil) != (reference.expiredAt == nil) ||
					(got.expiredAt != nil && !got.expiredAt.Equal(*reference.expiredAt)) {
					t.Fatalf("at %s %s is %s/%v but the whole-second claim is %s/%v", now.Format(time.RFC3339Nano), value,
						got.status, got.expiredAt, reference.status, reference.expiredAt)
				}
			}
			expectListAgreesWithResolution(t, fixture, entity, "overview")
		}
	})

	t.Run("a sub-second observation never reports an expiry after the read", func(t *testing.T) {
		// Observation times compare as stored RFC3339Nano text, so inside the
		// observation's own second the text order decides. An expired claim's
		// expiredAt is never later than the clock it was listed at.
		entity := fixture.entity("Sub-second")
		fixture.claim(plugin, entity, "overview", `"TMDB"`, 100, 1, time.Date(2026, 3, 10, 12, 0, 0, 500000000, time.UTC))
		fixture.claim(alpha, entity, "overview", `"Fallback"`, 1, 0.1, claimResolutionNow)
		for _, now := range []time.Time{
			time.Date(2026, 9, 10, 12, 0, 0, 400000000, time.UTC),
			time.Date(2026, 9, 10, 12, 0, 0, 600000000, time.UTC),
			time.Date(2026, 9, 10, 12, 0, 1, 0, time.UTC),
		} {
			clock = now
			got := fixture.listed(entity, "overview")[`"TMDB"`]
			if got.status == storage.MetadataClaimExpired && (got.expiredAt == nil || got.expiredAt.After(now)) {
				t.Fatalf("at %s an expired claim reports expiredAt %v", now, got.expiredAt)
			}
			if got.status == storage.MetadataClaimEligible && got.expiredAt != nil {
				t.Fatalf("at %s an eligible claim reports expiredAt %v", now, got.expiredAt)
			}
			expectListAgreesWithResolution(t, fixture, entity, "overview")
		}
	})
}

// expectListAgreesWithResolution checks that exactly the claims the list
// marks eligible are resolution candidates, and that the winner is one of them.
func expectListAgreesWithResolution(t *testing.T, fixture entityClaimFixture, entity storage.CatalogEntity, field string) {
	t.Helper()
	claims, err := fixture.database.ListMetadataClaims(fixture.ctx, entity.ID, field)
	if err != nil {
		t.Fatal(err)
	}
	eligible := map[string]bool{}
	for _, claim := range claims {
		if claim.Status == storage.MetadataClaimEligible {
			eligible[claim.ID] = true
		}
	}
	resolution, err := fixture.database.ResolveMetadataField(fixture.ctx, entity.ID, field)
	if len(eligible) == 0 {
		if err == nil {
			t.Fatalf("resolved %s with no eligible listed claim: %#v", field, resolution)
		}
		return
	}
	if err != nil {
		t.Fatalf("resolve %s: %v", field, err)
	}
	if resolution.ClaimID == nil || !eligible[*resolution.ClaimID] || resolution.CandidateCount != int64(len(eligible)) {
		t.Fatalf("list and resolution disagree: eligible=%v winner=%v candidates=%d", eligible, resolution.ClaimID,
			resolution.CandidateCount)
	}
}
