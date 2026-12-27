package userdata

import (
	"bytes"
	"encoding/json"
	"math"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// Core bounds and validates every request before it chooses a provider, and
// every answer before returning it.

var idPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,63}$`)

var syncRevisionPattern = regexp.MustCompile(`^v1:[a-f0-9]{32}:[a-f0-9]{64}$`)

// validHistoryRemoval takes every ID one scene has had.
func validHistoryRemoval(request Request) bool {
	return len(request.SceneIDs) > 0 && len(request.SceneIDs) <= MaximumSceneIDs &&
		!slices.ContainsFunc(request.SceneIDs, func(id string) bool { return !idPattern.MatchString(id) })
}

// validRailTarget is the shared shape of a resume or scene-favorite request.
func validRailTarget(request Request) bool {
	return idPattern.MatchString(request.LibraryID) && idPattern.MatchString(request.SceneID) &&
		request.PositionMS >= 0 && request.DurationMS >= 0
}

func validRailWrite(request Request) bool { return !request.At.IsZero() && validRailTarget(request) }

func validRailPage(request Request) bool {
	if request.Limit < 1 || request.Limit > maximumItems || len(request.LibraryIDs) > 1000 ||
		(request.After != nil && (request.After.Time.IsZero() || !idPattern.MatchString(request.After.SceneID))) {
		return false
	}
	for _, id := range request.LibraryIDs {
		if !idPattern.MatchString(id) {
			return false
		}
	}
	return true
}

func validImport(request Request) bool {
	return len(request.Resume) <= 1000 && len(request.Favorites) <= 1000 &&
		len(request.Resume)+len(request.Favorites) > 0
}

func validEntityFavoriteKind(request Request) bool {
	return containsString(EntityFavoriteKinds, request.Kind)
}

func validEntityFavoritePut(request Request) bool {
	return !request.At.IsZero() && containsString(EntityFavoriteKinds, request.Kind) &&
		idPattern.MatchString(request.EntityID) && boundedName(request.Name, MaximumNameLength) &&
		boundedOptional(request.ImageURL, MaximumURLLength)
}

func validEntityFavoriteDelete(request Request) bool {
	return containsString(EntityFavoriteKinds, request.Kind) && idPattern.MatchString(request.EntityID)
}

func validSettingDocument(request Request) bool {
	return containsString(SettingDocuments, request.Document)
}

func validSettingPut(request Request) bool {
	return !request.At.IsZero() && containsString(SettingDocuments, request.Document) &&
		ValidSettingValue(request.Value)
}

func validPlaylistID(request Request) bool { return idPattern.MatchString(request.PlaylistID) }

func validPlaylistPut(request Request) bool {
	return !request.At.IsZero() && idPattern.MatchString(request.PlaylistID) && ValidPlaylistInput(request.Playlist)
}

func validSavedSearchID(request Request) bool { return idPattern.MatchString(request.SavedSearchID) }

func validSavedSearchPut(request Request) bool {
	return !request.At.IsZero() && idPattern.MatchString(request.SavedSearchID) && ValidSavedSearchInput(request.SavedSearch)
}

var timedActionVariantPattern = regexp.MustCompile(`^([a-z0-9][a-z0-9-]{0,39})?$`)

func validTimedActionScene(request Request) bool { return idPattern.MatchString(request.SceneID) }

func validTimedActionChoiceTarget(request Request) bool {
	return idPattern.MatchString(request.SceneID) && containsString(TimedActionAxes, request.Axis)
}

func validTimedActionChoicePut(request Request) bool {
	return !request.At.IsZero() && validTimedActionChoiceTarget(request) && request.Variant != nil &&
		timedActionVariantPattern.MatchString(*request.Variant)
}

// ValidTimedActionChoice checks that a provider choice matches the requested scene.
func ValidTimedActionChoice(choice TimedActionChoice, sceneID string) bool {
	return choice.SceneID == sceneID && containsString(TimedActionAxes, choice.Axis) &&
		timedActionVariantPattern.MatchString(choice.Variant) && !choice.UpdatedAt.IsZero()
}

// ValidRating is a person's scene rating: 0.5 to 5 in steps of 0.5.
func ValidRating(value float64) bool {
	return value >= 0.5 && value <= MaximumRating && math.Mod(value*2, 1) == 0
}

func validRatingPut(request Request) bool {
	return !request.At.IsZero() && validRailTarget(request) && request.Rating != nil && ValidRating(*request.Rating)
}

// validRatingOf checks one rating the plugin answered for request's scene.
func validRatingOf(item SceneRating, request Request) bool {
	return item.LibraryID == request.LibraryID && item.SceneID == request.SceneID && ValidRating(item.Value) &&
		!item.UpdatedAt.IsZero()
}

func validClipID(request Request) bool { return idPattern.MatchString(request.ClipID) }

func validClipPut(request Request) bool {
	return !request.At.IsZero() && idPattern.MatchString(request.ClipID) && ValidClipInput(request.Clip)
}

// ValidClipInput reports whether input is within the clip bounds: a scene id,
// a name, and a range with 0 <= StartMS < EndMS <= MaximumClipPositionMS.
func ValidClipInput(input *ClipInput) bool {
	return input != nil && idPattern.MatchString(input.SceneID) && boundedName(input.Name, MaximumNameLength) &&
		input.StartMS >= 0 && input.EndMS > input.StartMS && input.EndMS <= MaximumClipPositionMS
}

var savedSearchFilterKey = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]{0,63}$`)

// ValidSavedSearchInput reports whether input is within the saved-search
// bounds: a name, a known page, bounded search text, and filters that are a
// JSON object (or absent) of at most MaximumSavedSearchFilterKeys keys whose
// values are bounded strings or bounded arrays of non-empty strings, at most
// MaximumSavedSearchFiltersBytes in all.
func ValidSavedSearchInput(input *SavedSearchInput) bool {
	if input == nil || !boundedName(input.Name, MaximumNameLength) || !containsString(SavedSearchPages, input.Page) ||
		!boundedOptional(input.Query, MaximumSavedSearchQuery) {
		return false
	}
	if input.Filters == nil {
		return true
	}
	if len(input.Filters) > MaximumSavedSearchFiltersBytes {
		return false
	}
	var filters map[string]json.RawMessage
	if json.Unmarshal(input.Filters, &filters) != nil || filters == nil || len(filters) > MaximumSavedSearchFilterKeys {
		return false
	}
	for key, raw := range filters {
		if !savedSearchFilterKey.MatchString(key) {
			return false
		}
		var text string
		if json.Unmarshal(raw, &text) == nil {
			if !boundedOptional(text, MaximumSavedSearchFilterValue) {
				return false
			}
			continue
		}
		var list []string
		if json.Unmarshal(raw, &list) != nil || list == nil || len(list) > MaximumSavedSearchFilterItems {
			return false
		}
		for _, item := range list {
			if !boundedName(item, MaximumSavedSearchFilterItem) {
				return false
			}
		}
	}
	return true
}

func validHistoryPut(request Request) bool {
	return !request.At.IsZero() && idPattern.MatchString(request.SceneID) && request.History != nil &&
		ValidHistoryInput(*request.History) &&
		(request.History.ViewedAt == nil || !request.History.ViewedAt.After(request.At))
}

func validFeedbackPut(request Request) bool {
	return !request.At.IsZero() && validFeedback(request.Feedback)
}

func validSyncGet(request Request) bool { return ValidSyncCommand(request.Sync, false) }

func validSyncApply(request Request) bool {
	return ValidSyncCommand(request.Sync, true) && !request.At.IsZero()
}

func always(Request) bool { return true }

// ValidSettingValue reports whether value is a JSON object within the
// settings document bound.
func ValidSettingValue(value json.RawMessage) bool {
	if len(value) == 0 || len(value) > MaximumSettingBytes {
		return false
	}
	var object map[string]json.RawMessage
	return json.Unmarshal(value, &object) == nil && object != nil
}

// ValidPlaylistInput bounds a playlist write: a name, an optional
// description, and at most MaximumPlaylistItems distinct items.
func ValidPlaylistInput(input *PlaylistInput) bool {
	if input == nil || !boundedName(input.Name, MaximumNameLength) ||
		(input.Description != nil && !boundedOptional(*input.Description, MaximumDescription)) ||
		len(input.Items) > MaximumPlaylistItems {
		return false
	}
	seen := make(map[string]struct{}, len(input.Items))
	for _, item := range input.Items {
		if _, duplicate := seen[item.ID]; duplicate || !idPattern.MatchString(item.ID) ||
			!idPattern.MatchString(item.SceneID) {
			return false
		}
		seen[item.ID] = struct{}{}
	}
	return true
}

// ValidHistoryInput bounds one history write.
func ValidHistoryInput(input HistoryInput) bool {
	return input.Plays >= 0 && input.Plays <= MaximumHistoryPlays &&
		(input.ActiveWatchSeconds == nil || validSeconds(*input.ActiveWatchSeconds)) && validSeconds(input.WatchedSeconds) && (input.DurationSeconds == nil || validSeconds(*input.DurationSeconds)) &&
		(input.ViewedAt == nil || !input.ViewedAt.IsZero()) &&
		(input.Title == nil || boundedOptional(*input.Title, MaximumTitleLength)) &&
		(input.ThumbnailURL == nil || boundedOptional(*input.ThumbnailURL, MaximumURLLength)) &&
		(input.Studio == nil || validEntityRefs([]EntityRef{*input.Studio}, 1)) &&
		validEntityRefs(input.Performers, MaximumHistoryActors) && validEntityRefs(input.Tags, MaximumHistoryTags)
}

func validSeconds(value float64) bool { return value >= 0 && value <= MaximumHistorySeconds }

func validEntityRefs(refs []EntityRef, limit int) bool {
	if len(refs) > limit {
		return false
	}
	for _, ref := range refs {
		if !idPattern.MatchString(ref.ID) || !boundedOptional(ref.Name, MaximumRefNameLength) {
			return false
		}
	}
	return true
}

// boundedName is non-blank valid UTF-8 of at most limit bytes.
func boundedName(value string, limit int) bool {
	return strings.TrimSpace(value) != "" && boundedOptional(value, limit)
}

func boundedOptional(value string, limit int) bool {
	return len(value) <= limit && utf8.ValidString(value)
}

func validFeedback(command *FeedbackCommand) bool {
	if command == nil {
		return false
	}
	if command.Action == "reset" {
		return command.Kind == "" && command.ID == "" && command.LibraryID == ""
	}
	if !idPattern.MatchString(command.ID) || !idPattern.MatchString(command.LibraryID) {
		return false
	}
	validKind := command.Kind == "scene" || command.Kind == "performer" || command.Kind == "studio" || command.Kind == "tag"
	return validKind && (command.Action == "remove" || ((command.Action == "dismiss" || command.Action == "more") && command.Kind == "scene") || (command.Action == "less" && command.Kind != "scene"))
}

// ValidSyncCommand bounds one account synchronization read or mutation as the
// provider receives it: every playlist entry names its scene.
func ValidSyncCommand(input *SyncCommand, mutation bool) bool {
	return validSyncCommand(input, mutation, false)
}

// ValidSyncRequest bounds a client's synchronization request. It is
// ValidSyncCommand, except that a playlist entry may be sent back by its id
// alone, the way an Unavailable Entry is. Core restores the stored
// scene before the provider is invoked, so only a restored request is ever
// forwarded.
func ValidSyncRequest(input *SyncCommand, mutation bool) bool {
	return validSyncCommand(input, mutation, true)
}

func validSyncCommand(input *SyncCommand, mutation, idOnlyEntries bool) bool {
	if input == nil || !idPattern.MatchString(input.Target.ID) {
		return false
	}
	t := input.Target
	switch t.Kind {
	case "resume", "scene_favorite":
		if !idPattern.MatchString(t.LibraryID) || t.EntityKind != "" {
			return false
		}
	case "entity_favorite":
		if !containsString(EntityFavoriteKinds, t.EntityKind) || t.LibraryID != "" {
			return false
		}
	case "setting":
		if !containsString(SettingDocuments, t.ID) || t.LibraryID != "" || t.EntityKind != "" {
			return false
		}
	case "playlist", "history":
		if t.LibraryID != "" || t.EntityKind != "" {
			return false
		}
	default:
		return false
	}
	if !mutation {
		return input.OperationID == "" && input.ExpectedRevision == "" && (len(input.Value) == 0 || string(input.Value) == "null")
	}
	if !idPattern.MatchString(input.OperationID) || !syncRevisionPattern.MatchString(input.ExpectedRevision) || len(input.Value) == 0 || len(input.Value) > 256<<10 || !json.Valid(input.Value) {
		return false
	}
	if strings.TrimSpace(string(input.Value)) == "null" {
		return true
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(input.Value, &fields) != nil || fields == nil {
		return false
	}
	required := map[string][]string{"resume": {"positionMs", "durationMs"}, "scene_favorite": {"favorite"}, "playlist": {"name", "items"}, "history": {"watchedSeconds"}}
	for _, key := range required[t.Kind] {
		if len(fields[key]) == 0 || string(fields[key]) == "null" {
			return false
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(input.Value))
	decoder.DisallowUnknownFields()
	switch t.Kind {
	case "resume":
		var value struct {
			PositionMS int64 `json:"positionMs"`
			DurationMS int64 `json:"durationMs"`
		}
		return decoder.Decode(&value) == nil && value.PositionMS >= 0 && value.DurationMS >= 0 && (value.DurationMS == 0 || value.PositionMS <= value.DurationMS)
	case "scene_favorite":
		var value struct {
			Favorite bool `json:"favorite"`
		}
		return decoder.Decode(&value) == nil
	case "entity_favorite":
		var value struct {
			Name     string `json:"name"`
			ImageURL string `json:"imageUrl"`
		}
		return decoder.Decode(&value) == nil && boundedName(value.Name, MaximumNameLength) && boundedOptional(value.ImageURL, MaximumURLLength)
	case "setting":
		var value struct {
			Value json.RawMessage `json:"value"`
		}
		return decoder.Decode(&value) == nil && ValidSettingValue(value.Value)
	case "playlist":
		var value PlaylistInput
		if decoder.Decode(&value) != nil {
			return false
		}
		if idOnlyEntries {
			// Validate each id-only entry as if it named a scene; Core
			// restores the real one before forwarding.
			for index := range value.Items {
				if value.Items[index].SceneID == "" {
					value.Items[index].SceneID = value.Items[index].ID
				}
			}
		}
		return ValidPlaylistInput(&value)
	case "history":
		var value HistoryInput
		return decoder.Decode(&value) == nil && ValidHistoryInput(value)
	}
	return false
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}
