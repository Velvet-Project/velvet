package userdata

import (
	"encoding/json"
	"errors"
	"strconv"
)

// Capacity refusals (home-rails.v8). An account holds at most MaximumClips
// clips, MaximumSavedSearches saved searches and MaximumRatings ratings. A put of a new one past that
// is answered ok:true with status limit_reached, the category, the limit and
// the account's generations, so it is told apart from an unavailable plugin
// (an ok:false answer, which Core reports as user data being unavailable).

const limitReachedStatus = "limit_reached"

// ErrLimitReached is a write the plugin refused because the account already
// holds the most records its category allows. Nothing was written.
type ErrLimitReached struct {
	Category         string
	Limit            int
	ClearGenerations ClearGenerations
}

func (err *ErrLimitReached) Error() string {
	return "the account holds the most " + err.Category + " it can: " + strconv.Itoa(err.Limit)
}

// limitOf is the category a write can be refused for at capacity, and its
// bound; "" for every other operation.
func limitOf(request Request) (string, int) {
	switch request.Operation {
	case OpPutClip:
		return CategoryClips, MaximumClips
	case OpPutSavedSearch:
		return CategorySavedSearches, MaximumSavedSearches
	case OpPutRating:
		return CategoryRatings, MaximumRatings
	}
	return "", 0
}

// decodeLimitRefusal reads a capacity refusal, if the answer is one: only
// under home-rails.v8 or later, only for a write limitOf names, naming that write's
// category and a whole limit from 1 to its bound. It returns nil for any other
// answer, and an error outside the contract for a malformed refusal.
func decodeLimitRefusal(payload json.RawMessage, contract string, request Request, generations ClearGenerations) error {
	var answer struct {
		Status   string          `json:"status"`
		Category *string         `json:"category"`
		Limit    json.RawMessage `json:"limit"`
	}
	if json.Unmarshal(payload, &answer) != nil || answer.Status != limitReachedStatus {
		return nil
	}
	invalid := errors.New("user-data limit refusal is outside the contract")
	category, maximum := limitOf(request)
	if (contract != ContractV8 && contract != ContractV9 && contract != ContractV10 && contract != ContractV11 && contract != ContractV12 && contract != ContractV13) || category == "" || answer.Category == nil || *answer.Category != category ||
		generations == nil {
		return invalid
	}
	limit, ok := parseGeneration(string(answer.Limit))
	if !ok || limit < 1 || limit > int64(maximum) {
		return invalid
	}
	return &ErrLimitReached{Category: category, Limit: int(limit), ClearGenerations: generations}
}
