package userdata

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
)

// Clear generations. Every user-data category has its own clear
// generation, a counter the plugin bumps whenever the category is cleared.
// Each write carries the generation of the category it touches, and the
// plugin applies it only when that generation is still the stored one, so a
// write made before a clear can never bring cleared data back. The plugin
// checks and bumps inside one invocation; Core's runner makes each
// user-data:store invocation serial and all-or-nothing per installation, so a
// check can never interleave with a clear.
const (
	CategoryResume                    = "resume"
	CategorySceneFavorites            = "scene_favorites"
	CategoryEntityFavoritesPerformers = "entity_favorites.performers"
	CategoryEntityFavoritesStudios    = "entity_favorites.studios"
	CategoryEntityFavoritesTags       = "entity_favorites.tags"
	CategoryPlaylists                 = "playlists"
	CategoryHistory                   = "history"
	CategorySettings                  = "settings"
	CategoryRecommendationFeedback    = "recommendation_feedback"
	CategoryReleaseFollowing          = "release_following"
	// CategorySavedSearches arrived with home-rails.v7.
	CategorySavedSearches = "saved_searches"
	// CategoryClips arrived with home-rails.v8.
	CategoryClips = "clips"
	// CategoryRatings arrived with home-rails.v10.
	CategoryRatings = "ratings"

	// MaximumClearGeneration is the largest generation the contract carries:
	// at most 15 decimal digits, so every client reads it exactly.
	MaximumClearGeneration int64 = 999_999_999_999_999

	// ClearGenerationsHeader carries an account's clear generations on every
	// user-data answer, as an RFC 8941 Dictionary of integers.
	ClearGenerationsHeader = "Velvet-Clear-Generations"
)

// Categories are the clear-generation categories in their canonical order: the
// order of the header, the fixture and the SDK enums.
var Categories = append(append([]string(nil), categoriesV8...), CategoryRatings)

// categoriesV8 are the 12 categories of home-rails.v8 and v9, a prefix of Categories.
var categoriesV8 = append(append([]string(nil), categoriesV7...), CategoryClips)

// categoriesV7 are the 11 categories of home-rails.v7, a prefix of Categories.
var categoriesV7 = append(append([]string(nil), categoriesV6...), CategorySavedSearches)

// categoriesV6 are the 10 categories of home-rails.v6 and release-following.v2,
// a prefix of Categories. Their answers carry exactly these, as they always
// have.
var categoriesV6 = []string{
	CategoryResume, CategorySceneFavorites, CategoryEntityFavoritesPerformers, CategoryEntityFavoritesStudios,
	CategoryEntityFavoritesTags, CategoryPlaylists, CategoryHistory, CategorySettings,
	CategoryRecommendationFeedback, CategoryReleaseFollowing,
}

// CategoriesFor are the categories an answer under contract carries: all of
// them under v10 to v13, the 12 under v8 or v9, the 11 under v7, and otherwise the 10
// of home-rails.v6.
func CategoriesFor(contract string) []string {
	switch contract {
	case ContractV10, ContractV11, ContractV12, ContractV13:
		return Categories
	case ContractV8, ContractV9:
		return categoriesV8
	case ContractV7:
		return categoriesV7
	}
	return categoriesV6
}

// KnownCategory reports whether category is one of Categories.
func KnownCategory(category string) bool { return containsString(Categories, category) }

// ValidClearGeneration reports whether generation is within the contract's range.
func ValidClearGeneration(generation int64) bool {
	return generation >= 0 && generation <= MaximumClearGeneration
}

// ClearGenerations is an account's full generation map: every category, once.
type ClearGenerations map[string]int64

// Valid reports whether generations is a full map under some contract:
// exactly the 10 home-rails.v6 categories, the 11 of home-rails.v7, the 12 of
// v8 and v9, or all of Categories, each within range.
func (generations ClearGenerations) Valid() bool {
	return generations.fullFor(categoriesV6) || generations.fullFor(categoriesV7) ||
		generations.fullFor(categoriesV8) || generations.fullFor(Categories)
}

func (generations ClearGenerations) fullFor(categories []string) bool {
	if len(generations) != len(categories) {
		return false
	}
	for _, category := range categories {
		generation, ok := generations[category]
		if !ok || !ValidClearGeneration(generation) {
			return false
		}
	}
	return true
}

// Header serializes generations as the Velvet-Clear-Generations header value:
// every category the map holds, in canonical order, "key=integer" joined by
// ", ". A v6 map names its 10 categories and a v7 map its 11, and no more.
func (generations ClearGenerations) Header() string {
	parts := make([]string, 0, len(Categories))
	for _, category := range Categories {
		if generation, held := generations[category]; held {
			parts = append(parts, category+"="+strconv.FormatInt(generation, 10))
		}
	}
	return strings.Join(parts, ", ")
}

// ValidClearCategories reports whether categories is a non-empty list of
// unique, known categories, as clear_categories takes it.
func ValidClearCategories(categories []string) bool {
	if len(categories) == 0 || len(categories) > len(Categories) {
		return false
	}
	seen := map[string]bool{}
	for _, category := range categories {
		if !KnownCategory(category) || seen[category] {
			return false
		}
		seen[category] = true
	}
	return true
}

// ErrCleared is the plugin's refusal of a write made against an earlier clear
// generation of Category: nothing was written. ClearGenerations is the
// account's full map after the refusal, from which a client adopts Category
// whatever its value. It is not a kind of ErrUnavailable.
type ErrCleared struct {
	Category         string
	ClearGenerations ClearGenerations
}

func (err *ErrCleared) Error() string {
	return "user data was cleared since this write was made: " + err.Category
}

// CheckedCategory is the category whose generation a write must carry, or ""
// for an operation that is not checked: reads, clears, Core's import, and a
// recommendation-feedback reset (itself a clear).
func CheckedCategory(request Request) string {
	switch request.Operation {
	case OpPutResume, OpDeleteResume, OpHideContinue:
		return CategoryResume
	case OpPutFavorite, OpDeleteFavorite:
		return CategorySceneFavorites
	case OpPutEntityFavorite, OpDeleteEntityFavorite:
		return entityFavoriteCategory(request.Kind)
	case OpPutPlaylist, OpDeletePlaylist:
		return CategoryPlaylists
	case OpPutHistory, OpRemoveHistory:
		return CategoryHistory
	case OpPutSetting, OpDeleteSetting, OpPutTimedActionChoice, OpDeleteTimedActionChoice:
		return CategorySettings
	case OpPutRecommendationFeedback:
		if request.Feedback != nil && request.Feedback.Action != "reset" {
			return CategoryRecommendationFeedback
		}
	case OpPutSavedSearch, OpDeleteSavedSearch:
		return CategorySavedSearches
	case OpPutClip, OpDeleteClip:
		return CategoryClips
	case OpPutRating, OpDeleteRating:
		return CategoryRatings
	case OpSyncApply:
		if request.Sync != nil {
			return SyncCategory(request.Sync.Target)
		}
	}
	return ""
}

// SyncCategory is the category of an account sync target, or "" for a target
// kind the contract does not name.
func SyncCategory(target SyncTarget) string {
	switch target.Kind {
	case "resume":
		return CategoryResume
	case "scene_favorite":
		return CategorySceneFavorites
	case "entity_favorite":
		return entityFavoriteCategory(target.EntityKind)
	case "playlist":
		return CategoryPlaylists
	case "history":
		return CategoryHistory
	case "setting":
		return CategorySettings
	}
	return ""
}

func entityFavoriteCategory(kind string) string {
	if !containsString(EntityFavoriteKinds, kind) {
		return ""
	}
	return "entity_favorites." + kind
}

// ImportCategories are the categories Core's handoff import writes; its map
// must name at least these.
var ImportCategories = []string{CategoryResume, CategorySceneFavorites}

// validClearFields reports whether request carries exactly the clear fields
// its operation takes: a generation in range on a checked write and on no
// other operation, a category list on clear_categories only, and the
// account's generations (at least ImportCategories, each known and in range)
// on Core's handoff import only.
func validClearFields(request Request) bool {
	checked := CheckedCategory(request) != ""
	if checked != (request.ClearGeneration != nil) ||
		(request.ClearGeneration != nil && !ValidClearGeneration(*request.ClearGeneration)) {
		return false
	}
	if (request.Operation == OpImport) != (request.ClearGenerations != nil) {
		return false
	}
	if request.Operation == OpImport {
		for _, category := range ImportCategories {
			if _, named := request.ClearGenerations[category]; !named {
				return false
			}
		}
		for category, generation := range request.ClearGenerations {
			if !KnownCategory(category) || !ValidClearGeneration(generation) {
				return false
			}
		}
	}
	if request.Operation == OpClearCategories {
		return ValidClearCategories(request.Categories)
	}
	return request.Categories == nil
}

// refusable reports which category a refusal of request may name: a checked
// write's own category, or for the handoff import any category its map names.
// Nothing else may be refused.
func refusable(request Request) func(string) bool {
	if request.Operation == OpImport {
		return func(category string) bool {
			_, named := request.ClearGenerations[category]
			return named
		}
	}
	category := CheckedCategory(request)
	return func(named string) bool { return category != "" && named == category }
}

// clearAnswer is the part of a v6 answer every operation shares.
type clearAnswer struct {
	Status           string                     `json:"status"`
	Category         *string                    `json:"category"`
	ClearGenerations map[string]json.RawMessage `json:"clearGenerations"`
}

// decodeClearGenerations reads a clearGenerations map strictly: exactly the
// categories of contract (CategoriesFor), each a JSON integer within range (no
// fraction, exponent, sign or string).
func decodeClearGenerations(raw map[string]json.RawMessage, contract string) (ClearGenerations, error) {
	invalid := errors.New("user-data clear generations are invalid")
	categories := CategoriesFor(contract)
	if len(raw) != len(categories) {
		return nil, invalid
	}
	generations := make(ClearGenerations, len(raw))
	for key, value := range raw {
		if !containsString(categories, key) {
			return nil, invalid
		}
		generation, ok := parseGeneration(string(value))
		if !ok {
			return nil, invalid
		}
		generations[key] = generation
	}
	return generations, nil
}

// parseGeneration accepts the canonical decimal form of an in-range
// generation: no sign, no leading zero, at most 15 digits.
func parseGeneration(text string) (int64, bool) {
	if text == "" || len(text) > 15 || (len(text) > 1 && text[0] == '0') {
		return 0, false
	}
	for _, character := range text {
		if character < '0' || character > '9' {
			return 0, false
		}
	}
	generation, err := strconv.ParseInt(text, 10, 64)
	return generation, err == nil && ValidClearGeneration(generation)
}

// decodeClearAnswer reads the clear fields of an answer. A refusal (status
// "erased") must carry the map and name a category refusable accepts; it is
// returned as *ErrCleared. required says whether the answer must carry
// clearGenerations; contract is the one the answer came under.
func decodeClearAnswer(payload json.RawMessage, contract string, required bool, refusable func(string) bool) (ClearGenerations, error) {
	var answer clearAnswer
	if err := json.Unmarshal(payload, &answer); err != nil {
		return nil, errors.New("user-data clear generations are invalid")
	}
	if answer.ClearGenerations == nil {
		if required || answer.Status == "erased" {
			return nil, errors.New("user-data answer has no clear generations")
		}
		return nil, nil
	}
	generations, err := decodeClearGenerations(answer.ClearGenerations, contract)
	if err != nil {
		return nil, err
	}
	if answer.Status == "erased" {
		if answer.Category == nil || !KnownCategory(*answer.Category) || !refusable(*answer.Category) {
			return nil, errors.New("user-data refusal names the wrong category")
		}
		return nil, &ErrCleared{Category: *answer.Category, ClearGenerations: generations}
	}
	return generations, nil
}
