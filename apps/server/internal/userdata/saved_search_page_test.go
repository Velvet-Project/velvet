package userdata

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

// home-rails.v12 adds the search page to saved searches. A provider without it
// is never asked to store one, and older pages keep their contract.

func searchPageInput() *SavedSearchInput {
	return &SavedSearchInput{Name: "Harbor, newest", Page: SavedSearchPageSearch, Query: "harbor",
		Filters: json.RawMessage(`{"kind":["scene"],"sort":"created_at","direction":"desc","qMode":"prefix","contentCategory":"gay"}`)}
}

func TestASearchPageSavedSearchNeedsHomeRailsV12(t *testing.T) {
	older := homeRailsProvider(contracts[:sinceV12]...)
	catalog, host, _ := newMemoryCatalog(older)
	if _, err := catalog.Invoke(context.Background(), subject, "user", savedSearchPut("search-1", searchPageInput())); !errors.Is(err, ErrUpgradeRequired) {
		t.Fatalf("search page to a v11 provider: %v, want upgrade required", err)
	}
	if len(host.sent()) != 0 {
		t.Fatal("a search page reached a provider that cannot store it")
	}
	if catalog.Capabilities(context.Background()).SearchSavedSearches {
		t.Fatal("a v11 provider must not offer search page saved searches")
	}
	// Scenes and performers pages still go out under the newest declared contract.
	host.reply = func(_ context.Context, call Call) (Reply, error) {
		return v7Answer(call, map[string]any{"items": []any{}}), nil
	}
	if _, err := catalog.Invoke(context.Background(), subject, "user", Request{Operation: OpListSavedSearches}); err != nil {
		t.Fatal(err)
	}
	if got := sentContract(t, host.sent()[0])["contract"]; got != ContractV11 {
		t.Fatalf("list went out under %v", got)
	}
}

func TestASearchPageTravelsUnderV12AndDecodes(t *testing.T) {
	catalog, host, _ := newMemoryCatalog(homeRailsProvider(contracts[:sinceV12+1]...))
	stored := map[string]any{"id": "search-1", "name": "Harbor, newest", "page": "search", "query": "harbor",
		"filters": json.RawMessage(searchPageInput().Filters), "createdAt": "2026-12-05T12:00:00Z",
		"updatedAt": "2026-12-05T12:00:00Z"}
	host.reply = func(_ context.Context, call Call) (Reply, error) {
		return v7Answer(call, map[string]any{"item": stored, "items": []any{stored}}), nil
	}
	result, err := catalog.Invoke(context.Background(), subject, "user", savedSearchPut("search-1", searchPageInput()))
	if err != nil || result.SavedSearch == nil || result.SavedSearch.Page != SavedSearchPageSearch ||
		len(result.ClearGenerations) != len(Categories) {
		t.Fatalf("put: %#v %v", result, err)
	}
	sent := sentContract(t, host.sent()[0])
	if sent["contract"] != ContractV12 || sent["savedSearch"].(map[string]any)["page"] != "search" {
		t.Fatalf("put payload: %#v", sent)
	}
	listed, err := catalog.Invoke(context.Background(), subject, "user", Request{Operation: OpListSavedSearches})
	if err != nil || len(listed.SavedSearches) != 1 || listed.SavedSearches[0].Page != SavedSearchPageSearch {
		t.Fatalf("list: %#v %v", listed, err)
	}
	if !catalog.Capabilities(context.Background()).SearchSavedSearches {
		t.Fatal("a v12 provider offers search page saved searches")
	}
	if !ValidSavedSearchInput(searchPageInput()) || ValidSavedSearchInput(&SavedSearchInput{Name: "x", Page: "images"}) {
		t.Fatal("the search page is valid input and unknown pages are not")
	}
}
