package storage

import (
	"fmt"
	"slices"
	"testing"
)

// A provider's redirects are followed to the end of their chain, and a chain that loops, names two
// survivors for one ID, or runs past providerRedirectHopLimit is parked whole for review.
func TestRedirectChainsAreFollowedToTheirEnd(t *testing.T) {
	t.Parallel()
	redirect := func(from, to string) storedProviderRedirect {
		return storedProviderRedirect{namespace: "stashdb", from: from, to: to}
	}
	ends, parked := providerRedirectChainEnds([]storedProviderRedirect{redirect("tinna", "tina-mabel"), redirect("tina-mabel", "survivor")})
	if len(parked) != 0 || len(ends) != 2 {
		t.Fatalf("two hops: ends %+v parked %+v", ends, parked)
	}
	for _, end := range ends {
		if end.to != "survivor" {
			t.Fatalf("%s ends at %s, want the last survivor", end.from, end.to)
		}
	}
	if ends[1].from != "tinna" || !slices.Equal(ends[1].chain, []string{"tinna", "tina-mabel", "survivor"}) {
		t.Fatalf("the chain from the first ID is %+v", ends[1])
	}

	for _, item := range []struct {
		name      string
		redirects []storedProviderRedirect
		reason    string
	}{
		{"a loop", []storedProviderRedirect{redirect("a", "b"), redirect("b", "a")}, PerformerIdentityRedirectCycle},
		{"a loop after a tail", []storedProviderRedirect{redirect("a", "b"), redirect("b", "c"), redirect("c", "b")}, PerformerIdentityRedirectCycle},
		{"two survivors for one ID", []storedProviderRedirect{redirect("a", "b"), redirect("a", "c")}, PerformerIdentityRedirectConflict},
		{"a chain past the hop limit", func() []storedProviderRedirect {
			chain := []storedProviderRedirect{}
			for hop := 0; hop <= providerRedirectHopLimit; hop++ {
				chain = append(chain, redirect(fmt.Sprint("id-", hop), fmt.Sprint("id-", hop+1)))
			}
			return chain
		}(), PerformerIdentityRedirectTooLong},
	} {
		ends, parked := providerRedirectChainEnds(append(item.redirects, storedProviderRedirect{namespace: "theporndb", from: "t1", to: "t2"}))
		if len(parked) != 1 || parked[0].Reason != item.reason || parked[0].Namespace != "stashdb" {
			t.Fatalf("%s: parked %+v, want one %s", item.name, parked, item.reason)
		}
		// Another namespace's chain is still followed.
		if len(ends) != 1 || ends[0].namespace != "theporndb" || ends[0].to != "t2" {
			t.Fatalf("%s: ends %+v", item.name, ends)
		}
	}
	// Exactly the hop limit is followed.
	chain := []storedProviderRedirect{}
	for hop := 0; hop < providerRedirectHopLimit; hop++ {
		chain = append(chain, redirect(fmt.Sprint("id-", hop), fmt.Sprint("id-", hop+1)))
	}
	if ends, parked := providerRedirectChainEnds(chain); len(parked) != 0 || len(ends) != providerRedirectHopLimit {
		t.Fatalf("a chain of the hop limit: ends %d parked %+v", len(ends), parked)
	}
}
