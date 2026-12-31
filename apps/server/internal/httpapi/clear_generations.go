package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/Velvet-Project/velvet-server/internal/userdata"
)

// Clear generations. Every write a client makes to its
// user data names, in the required clearGeneration query parameter (or the
// AccountSyncMutation field), the clear generation of the category it touches.
// The user-data plugin applies it only while that generation is current, so a
// write made before a clear can never bring cleared data back. Core checks the
// parameter is present and well formed, forwards it, and reports the account's
// generations on every answer the plugin gave: in the Velvet-Clear-Generations
// header, and in the 409 user_data_erased refusal. Core keeps none of it.

// clearGenerationParameter is the query parameter a checked write carries.
const clearGenerationParameter = "clearGeneration"

// clearGenerationQuery reads the clearGeneration query parameter. A missing
// parameter answers 428 clear_generation_required and a malformed one (not 1
// to 15 decimal digits, or given twice) 400, both written here. Callers check
// it before expectedAccount, Account Scope and the plugin.
func clearGenerationQuery(response http.ResponseWriter, request *http.Request) (*int64, bool) {
	values, present := request.URL.Query()[clearGenerationParameter]
	if !present {
		writeClearGenerationRequired(response, request)
		return nil, false
	}
	generation, ok := parseClearGenerationText(values)
	if !ok {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The clear generation is not valid.")
		return nil, false
	}
	return &generation, true
}

// optionalClearGenerationQuery reads the parameter where a request may omit
// it (a clear sent through a write operation). A malformed value is still 400.
func optionalClearGenerationQuery(response http.ResponseWriter, request *http.Request) bool {
	values, present := request.URL.Query()[clearGenerationParameter]
	if !present {
		return true
	}
	if _, ok := parseClearGenerationText(values); !ok {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The clear generation is not valid.")
		return false
	}
	return true
}

func parseClearGenerationText(values []string) (int64, bool) {
	if len(values) != 1 || len(values[0]) == 0 || len(values[0]) > 15 {
		return 0, false
	}
	for _, character := range values[0] {
		if character < '0' || character > '9' {
			return 0, false
		}
	}
	generation, err := strconv.ParseInt(values[0], 10, 64)
	return generation, err == nil && userdata.ValidClearGeneration(generation)
}

// bodyClearGeneration reads an AccountSyncMutation clearGeneration: nil and ok
// when absent, and false for anything but a JSON integer in range.
func bodyClearGeneration(raw json.RawMessage) (*int64, bool) {
	if raw == nil {
		return nil, true
	}
	text := strings.TrimSpace(string(raw))
	if text == "" || len(text) > 15 || (len(text) > 1 && text[0] == '0') {
		return nil, false
	}
	generation, ok := parseClearGenerationText([]string{text})
	if !ok {
		return nil, false
	}
	return &generation, true
}

func writeClearGenerationRequired(response http.ResponseWriter, request *http.Request) {
	writeAPIError(response, request, http.StatusPreconditionRequired, "clear_generation_required",
		"Send the clear generation of the user data this write changes.")
}

// clearCategoriesQuery reads the optional categories query parameter of an
// erase: a comma-separated, non-empty list of unique known categories. It
// reports nil when the parameter is absent (erase everything) and writes 400
// when it is malformed.
func clearCategoriesQuery(response http.ResponseWriter, request *http.Request) ([]string, bool) {
	values, present := request.URL.Query()["categories"]
	if !present {
		return nil, true
	}
	var categories []string
	if len(values) == 1 {
		categories = strings.Split(values[0], ",")
	}
	if !userdata.ValidClearCategories(categories) {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The user data categories are not valid.")
		return nil, false
	}
	return categories, true
}

// setClearGenerationsHeader reports an account's generations on an answer.
// Nothing is set without a full map.
func setClearGenerationsHeader(response http.ResponseWriter, generations map[string]int64) {
	if !userdata.ClearGenerations(generations).Valid() {
		return
	}
	response.Header().Set(userdata.ClearGenerationsHeader, userdata.ClearGenerations(generations).Header())
}

// reportClearGenerations sets the header from a catalog answer: the map of a
// success, or of a refusal.
func reportClearGenerations(response http.ResponseWriter, generations userdata.ClearGenerations, err error) {
	var cleared *userdata.ErrCleared
	var limit *userdata.ErrLimitReached
	switch {
	case err == nil:
		setClearGenerationsHeader(response, generations)
	case errors.As(err, &cleared):
		setClearGenerationsHeader(response, cleared.ClearGenerations)
	case errors.As(err, &limit):
		setClearGenerationsHeader(response, limit.ClearGenerations)
	}
}

// limitCodes are the error codes of a write refused at the account's capacity.
var limitCodes = map[string]string{
	userdata.CategoryClips:         "clip_limit_reached",
	userdata.CategorySavedSearches: "saved_search_limit_reached",
	userdata.CategoryRatings:       "rating_limit_reached",
}

// writeUserDataLimit answers a write the plugin refused because the account
// already holds the most records its category allows: 409, naming the category
// and the limit. Nothing was written, and the account's user data stays
// available; only this write was refused.
func writeUserDataLimit(response http.ResponseWriter, request *http.Request, limit *userdata.ErrLimitReached) {
	setClearGenerationsHeader(response, limit.ClearGenerations)
	requestID, _ := request.Context().Value(requestIDContextKey{}).(string)
	writeJSON(response, http.StatusConflict, map[string]any{"error": map[string]any{
		"code": limitCodes[limit.Category], "message": "The account already holds as many of these as it can.",
		"requestId": requestID, "details": map[string]any{"category": limit.Category, "limit": limit.Limit},
	}})
}

// writeUserDataErased answers the plugin's refusal of a write made against an
// earlier clear generation: 409 user_data_erased, naming the category and the
// account's generations, which the header also carries.
func writeUserDataErased(response http.ResponseWriter, request *http.Request, cleared *userdata.ErrCleared) {
	setClearGenerationsHeader(response, cleared.ClearGenerations)
	requestID, _ := request.Context().Value(requestIDContextKey{}).(string)
	writeJSON(response, http.StatusConflict, map[string]any{"error": map[string]any{
		"code": "user_data_erased", "message": "This user data was cleared after the change was made; nothing was saved.",
		"requestId": requestID, "details": map[string]any{
			"category": cleared.Category, "clearGenerations": orderedGenerations(cleared.ClearGenerations)},
	}})
}

// orderedGenerations is a generation map whose JSON keys follow the canonical
// category order (encoding/json would sort them).
type orderedGenerations userdata.ClearGenerations

func (generations orderedGenerations) MarshalJSON() ([]byte, error) {
	if generations == nil {
		return []byte("null"), nil
	}
	var builder strings.Builder
	builder.WriteByte('{')
	// The categories the map holds, in canonical order: a home-rails.v6
	// provider's 10 never gain a saved_searches it did not issue.
	written := 0
	for _, category := range userdata.Categories {
		generation, held := generations[category]
		if !held {
			continue
		}
		if written > 0 {
			builder.WriteByte(',')
		}
		key, _ := json.Marshal(category)
		builder.Write(key)
		builder.WriteByte(':')
		builder.WriteString(strconv.FormatInt(generation, 10))
		written++
	}
	builder.WriteByte('}')
	return []byte(builder.String()), nil
}

// getUserDataStatus answers the account's clear generations, which a client
// reads at sign-in before its first write.
func (handler *Handler) getUserDataStatus(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.requireOIDCHomeRails(response, request)
	if !ok {
		return
	}
	response.Header().Set("Cache-Control", "private, no-store")
	// Some clients ask for generations while discovering sync at sign-in.
	// Avoid starting the plugin for an opted-out account. The host checks
	// again under its workspace lock in case consent changes while queued.
	if store, ok := handler.extensions.(consentStore); ok && isAccountSession(principal) {
		subject, _ := handler.accountActor(principal)
		enabled, err := store.UserDataConsent(request.Context(), subject, nil)
		if err != nil {
			writeHomeRailError(response, request, userdata.ErrUnavailable)
			return
		}
		if !enabled {
			writeAPIError(response, request, http.StatusForbidden, "command_forbidden", "Account sync is off.")
			return
		}
	}
	result, err := handler.invokeHomeRails(response, request, principal, userdata.Request{Operation: userdata.OpGetClearGenerations})
	if err == nil && !result.ClearGenerations.Valid() {
		err = userdata.ErrUnavailable
	}
	if err != nil {
		writeHomeRailError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, map[string]any{"clearGenerations": orderedGenerations(result.ClearGenerations)})
}
