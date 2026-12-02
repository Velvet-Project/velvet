package userdata

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func TestHomeRailsV10CarriesTheRatingsCategory(t *testing.T) {
	if got := CategoriesFor(ContractV10); len(got) != 13 || got[12] != CategoryRatings {
		t.Fatalf("home-rails.v10 categories: %v", got)
	}
	for _, contract := range []string{ContractV8, ContractV9} {
		if got := CategoriesFor(contract); len(got) != 12 || containsString(got, CategoryRatings) {
			t.Fatalf("%s categories: %v", contract, got)
		}
	}
	twelve, thirteen := zeroGenerationsFor(ContractV9), zeroGenerationsFor(ContractV10)
	if !twelve.Valid() || !thirteen.Valid() || thirteen.Header() != twelve.Header()+", ratings=0" {
		t.Fatalf("12- and 13-key maps: %q %q", twelve.Header(), thirteen.Header())
	}
	if !ValidClearCategories([]string{CategoryRatings}) {
		t.Fatal("ratings is a category a clear can name")
	}
	ratingsClear := Request{Operation: OpClearCategories, Categories: []string{CategoryRatings}}
	if minimumContract(operations[OpClearCategories], ratingsClear) != sinceV10 {
		t.Fatal("a clear naming ratings needs home-rails.v10")
	}
}

func TestRatingsAreHalfStepsFromAHalfToFive(t *testing.T) {
	for _, value := range []float64{0.5, 1, 2.5, 4.5, 5} {
		if !ValidRating(value) {
			t.Fatalf("%v is a rating", value)
		}
	}
	for _, value := range []float64{0, 0.25, 4.3, 5.5, -1} {
		if ValidRating(value) {
			t.Fatalf("%v is not a rating", value)
		}
	}
}

func TestARatingPastTheLimitIsACapacityRefusal(t *testing.T) {
	catalog, host, _ := newMemoryCatalog(homeRailsProvider(ContractV10))
	generations, _ := json.Marshal(zeroGenerationsFor(ContractV10))
	host.reply = func(context.Context, Call) (Reply, error) {
		return Reply{OK: true, Payload: json.RawMessage(`{"contract":"home-rails.v10","status":"limit_reached",` +
			`"category":"ratings","limit":5000,"clearGenerations":` + string(generations) + `}`)}, nil
	}
	rating := 4.5
	_, err := catalog.Invoke(context.Background(), subject, "user", Request{Operation: OpPutRating, At: time.Now(),
		LibraryID: "library-a", SceneID: "scene-a", Rating: &rating, ClearGeneration: new(int64)})
	var limit *ErrLimitReached
	if !errors.As(err, &limit) || limit.Category != CategoryRatings || limit.Limit != MaximumRatings {
		t.Fatalf("a full account refuses a new rating: %v", err)
	}
}

func TestRatingsNeedHomeRailsV10(t *testing.T) {
	requests := fixtureRequests(t)
	for _, name := range []string{"get_rating", "put_rating", "delete_rating", "list_ratings"} {
		catalog, _, _ := newMemoryCatalog(declarations["v1-v9"])
		if _, err := catalog.Invoke(context.Background(), subject, "user", requests[name]); !errors.Is(err, ErrUpgradeRequired) {
			t.Fatalf("%s under a v9 plugin: %v", name, err)
		}
	}
}
