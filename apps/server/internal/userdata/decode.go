package userdata

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

// envelope is the part of every answer Core reads before the operation's own
// decoder: the echoed contract and the list or item fields.
type envelope struct {
	Contract string          `json:"contract"`
	Items    json.RawMessage `json:"items"`
	HasMore  bool            `json:"hasMore"`
	Item     json.RawMessage `json:"item"`
}

// decodeResult requires the provider to echo the contract Core sent, then
// hands the answer to the operation's decoder. Mutations decode nothing. A
// home-rails.v6 answer must carry the account's full clear generations; a
// refusal of a checked write, or of the handoff import, comes back as
// *ErrCleared before any decoder.
func decodeResult(spec operation, request Request, contract string, payload json.RawMessage) (Result, error) {
	if len(payload) == 0 || len(payload) > maximumResponseBytes {
		return Result{}, errors.New("user-data response is empty or too large")
	}
	var answer envelope
	if err := json.Unmarshal(payload, &answer); err != nil || answer.Contract != contract {
		return Result{}, errors.New("user-data response is outside the contract")
	}
	result := Result{HasMore: answer.HasMore}
	// Every v6 to v13 answer carries the account's generations. Core's
	// handoff import, under whatever contract, may answer a refusal naming one
	// of the categories it was prepared under.
	if contract == ContractV6 || contract == ContractV7 || contract == ContractV8 || contract == ContractV9 ||
		contract == ContractV10 || contract == ContractV11 || contract == ContractV12 || contract == ContractV13 || request.Operation == OpImport {
		generations, err := decodeClearAnswer(payload, contract, request.Operation != OpImport, refusable(request))
		if err != nil {
			return Result{}, err
		}
		result.ClearGenerations = generations
		// A write refused at the account's capacity carries no item.
		if err := decodeLimitRefusal(payload, contract, request, generations); err != nil {
			return Result{}, err
		}
	}
	if spec.decode == nil {
		return result, nil
	}
	if err := spec.decode(request, payload, answer, &result); err != nil {
		return Result{}, err
	}
	return result, nil
}

func decodeResume(request Request, _ json.RawMessage, answer envelope, result *Result) error {
	if len(answer.Item) == 0 {
		return errors.New("user-data resume read has no item")
	}
	if err := json.Unmarshal(answer.Item, &result.ResumeItem); err != nil {
		return errors.New("user-data resume item is invalid")
	}
	if item := result.ResumeItem; item != nil && (item.LibraryID != request.LibraryID || item.SceneID != request.SceneID ||
		item.UpdatedAt.IsZero() || item.PositionMS < 0 || item.DurationMS < 0) {
		return errors.New("user-data resume item is invalid")
	}
	return nil
}

func decodeContinue(_ Request, _ json.RawMessage, answer envelope, result *Result) error {
	if err := json.Unmarshal(answer.Items, &result.Resume); err != nil || len(result.Resume) > maximumItems {
		return errors.New("user-data continue page is invalid")
	}
	for _, item := range result.Resume {
		if !idPattern.MatchString(item.LibraryID) || !idPattern.MatchString(item.SceneID) || item.UpdatedAt.IsZero() {
			return errors.New("user-data continue item is invalid")
		}
	}
	return nil
}

// decodeRating reads get_rating (item or null) and put_rating (the stored item).
func decodeRating(request Request, _ json.RawMessage, answer envelope, result *Result) error {
	if len(answer.Item) == 0 || json.Unmarshal(answer.Item, &result.RatingItem) != nil {
		return errors.New("user-data rating item is invalid")
	}
	item := result.RatingItem
	if item != nil && !validRatingOf(*item, request) {
		return errors.New("user-data rating item is invalid")
	}
	if request.Operation == OpPutRating && (item == nil || item.Value != *request.Rating) {
		return errors.New("user-data rating put answered another rating")
	}
	return nil
}

// decodeWatched reads the marks as the plugin stores them: 16 bytes a scene, base64.
func decodeWatched(_ Request, payload json.RawMessage, _ envelope, result *Result) error {
	invalid := errors.New("user-data watched marks are invalid")
	var answer struct {
		Watched *string `json:"watched"`
	}
	if json.Unmarshal(payload, &answer) != nil || answer.Watched == nil {
		return invalid
	}
	marks, err := base64.StdEncoding.DecodeString(*answer.Watched)
	if err != nil || len(marks)%16 != 0 || len(marks)/16 > MaximumWatched {
		return invalid
	}
	result.Watched = make([]string, 0, len(marks)/16)
	for mark := range slices.Chunk(marks, 16) {
		result.Watched = append(result.Watched, fmt.Sprintf("%x-%x-%x-%x-%x", mark[:4], mark[4:6], mark[6:8], mark[8:10], mark[10:]))
	}
	return nil
}

func decodeRatings(request Request, _ json.RawMessage, answer envelope, result *Result) error {
	if json.Unmarshal(answer.Items, &result.Ratings) != nil || result.Ratings == nil || len(result.Ratings) > maximumItems {
		return errors.New("user-data rating page is invalid")
	}
	for _, item := range result.Ratings {
		if !containsString(request.LibraryIDs, item.LibraryID) || !idPattern.MatchString(item.SceneID) ||
			!ValidRating(item.Value) || item.UpdatedAt.IsZero() {
			return errors.New("user-data rating item is invalid")
		}
	}
	return nil
}

func decodeFavorites(_ Request, _ json.RawMessage, answer envelope, result *Result) error {
	if err := json.Unmarshal(answer.Items, &result.Favorites); err != nil || len(result.Favorites) > maximumItems {
		return errors.New("user-data favorite page is invalid")
	}
	for _, item := range result.Favorites {
		if !idPattern.MatchString(item.LibraryID) || !idPattern.MatchString(item.SceneID) || item.CreatedAt.IsZero() {
			return errors.New("user-data favorite item is invalid")
		}
	}
	return nil
}

// decodeCollectionsAnswer decodes every home-rails.v3 account-collection
// operation from the answer's top-level fields.
func decodeCollectionsAnswer(request Request, payload json.RawMessage, _ envelope, result *Result) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(payload, &raw); err != nil {
		return err
	}
	return decodeCollections(request, raw, result)
}

func decodeCollections(request Request, raw map[string]json.RawMessage, result *Result) error {
	invalid := errors.New("user-data collections answer is invalid")
	item, hasItem := raw["item"]
	switch request.Operation {
	case OpListEntityFavorites:
		if json.Unmarshal(raw["items"], &result.EntityFavorites) != nil || result.EntityFavorites == nil ||
			len(result.EntityFavorites) > MaximumEntityFavorites {
			return invalid
		}
		for _, favorite := range result.EntityFavorites {
			if !idPattern.MatchString(favorite.ID) || !boundedName(favorite.Name, MaximumNameLength) ||
				!boundedOptional(favorite.ImageURL, MaximumURLLength) || favorite.CreatedAt.IsZero() {
				return invalid
			}
		}
	case OpGetSetting:
		if !hasItem || json.Unmarshal(item, &result.Setting) != nil {
			return invalid
		}
		if setting := result.Setting; setting != nil && (!ValidSettingValue(setting.Value) || setting.UpdatedAt.IsZero()) {
			return invalid
		}
	case OpListPlaylists:
		if json.Unmarshal(raw["items"], &result.Playlists) != nil || result.Playlists == nil ||
			len(result.Playlists) > MaximumPlaylists {
			return invalid
		}
		for _, summary := range result.Playlists {
			if !idPattern.MatchString(summary.ID) || !boundedName(summary.Name, MaximumNameLength) ||
				(summary.Description != nil && !boundedOptional(*summary.Description, MaximumDescription)) ||
				summary.ItemCount < 0 || summary.ItemCount > MaximumPlaylistItems ||
				(summary.FirstSceneID != nil && !idPattern.MatchString(*summary.FirstSceneID)) ||
				summary.CreatedAt.IsZero() || summary.UpdatedAt.IsZero() {
				return invalid
			}
		}
	case OpGetPlaylist, OpPutPlaylist:
		if !hasItem || json.Unmarshal(item, &result.Playlist) != nil {
			return invalid
		}
		if result.Playlist == nil {
			if request.Operation == OpPutPlaylist {
				return invalid
			}
			return nil
		}
		if !validPlaylist(*result.Playlist, request.PlaylistID) {
			return invalid
		}
	case OpListHistory:
		if json.Unmarshal(raw["items"], &result.History) != nil || result.History == nil ||
			len(result.History) > MaximumHistoryEntries {
			return invalid
		}
		for _, entry := range result.History {
			if entry.Unavailable || !idPattern.MatchString(entry.SceneID) || entry.ViewedAt.IsZero() ||
				entry.PlayCount < 1 || entry.PlayCount > MaximumHistoryPlays ||
				(entry.ActiveWatchSeconds != nil && !validSeconds(*entry.ActiveWatchSeconds)) || !validSeconds(entry.WatchedSeconds) || !validSeconds(entry.DurationSeconds) ||
				!boundedOptional(entry.Title, MaximumTitleLength) ||
				!boundedOptional(entry.ThumbnailURL, MaximumURLLength) ||
				(entry.Studio != nil && !validEntityRefs([]EntityRef{*entry.Studio}, 1)) ||
				!validEntityRefs(entry.Performers, MaximumHistoryActors) ||
				!validEntityRefs(entry.Tags, MaximumHistoryTags) {
				return invalid
			}
		}
	case OpListSavedSearches:
		if json.Unmarshal(raw["items"], &result.SavedSearches) != nil || result.SavedSearches == nil ||
			len(result.SavedSearches) > MaximumSavedSearches {
			return invalid
		}
		for _, search := range result.SavedSearches {
			if !validSavedSearch(search, search.ID) {
				return invalid
			}
		}
	case OpPutSavedSearch:
		if !hasItem || json.Unmarshal(item, &result.SavedSearch) != nil || result.SavedSearch == nil ||
			!validSavedSearch(*result.SavedSearch, request.SavedSearchID) {
			return invalid
		}
	case OpListClips:
		if json.Unmarshal(raw["items"], &result.Clips) != nil || result.Clips == nil || len(result.Clips) > MaximumClips {
			return invalid
		}
		for _, clip := range result.Clips {
			if !validClip(clip, clip.ID) {
				return invalid
			}
		}
	case OpPutClip:
		if !hasItem || json.Unmarshal(item, &result.Clip) != nil || result.Clip == nil ||
			!validClip(*result.Clip, request.ClipID) {
			return invalid
		}
	case OpGetTimedActionChoices:
		if json.Unmarshal(raw["items"], &result.TimedActionChoices) != nil || result.TimedActionChoices == nil ||
			len(result.TimedActionChoices) > len(TimedActionAxes) {
			return invalid
		}
		seen := map[string]bool{}
		for _, choice := range result.TimedActionChoices {
			if !ValidTimedActionChoice(choice, request.SceneID) || seen[choice.Axis] {
				return invalid
			}
			seen[choice.Axis] = true
		}
	case OpPutTimedActionChoice:
		if !hasItem || json.Unmarshal(item, &result.TimedActionChoice) != nil || result.TimedActionChoice == nil ||
			!ValidTimedActionChoice(*result.TimedActionChoice, request.SceneID) ||
			result.TimedActionChoice.Axis != request.Axis || result.TimedActionChoice.Variant != *request.Variant {
			return invalid
		}
	}
	return nil
}

// validSavedSearch checks a stored saved search the plugin answered: the id
// asked for, the bounds of its input, and both times.
func validSavedSearch(search SavedSearch, id string) bool {
	return search.ID == id && idPattern.MatchString(search.ID) && search.Filters != nil &&
		ValidSavedSearchInput(&SavedSearchInput{Name: search.Name, Page: search.Page, Query: search.Query,
			Filters: search.Filters}) &&
		!search.CreatedAt.IsZero() && !search.UpdatedAt.IsZero()
}

// validClip checks a stored clip the plugin answered: the id asked for, the
// bounds of its input, and both times.
func validClip(clip Clip, id string) bool {
	return clip.ID == id && idPattern.MatchString(clip.ID) &&
		ValidClipInput(&ClipInput{SceneID: clip.SceneID, StartMS: clip.StartMS, EndMS: clip.EndMS, Name: clip.Name}) &&
		!clip.CreatedAt.IsZero() && !clip.UpdatedAt.IsZero()
}

func validPlaylist(playlist Playlist, id string) bool {
	if playlist.ID != id || !boundedName(playlist.Name, MaximumNameLength) ||
		(playlist.Description != nil && !boundedOptional(*playlist.Description, MaximumDescription)) ||
		playlist.CreatedAt.IsZero() || playlist.UpdatedAt.IsZero() || len(playlist.Items) > MaximumPlaylistItems {
		return false
	}
	for _, item := range playlist.Items {
		if !idPattern.MatchString(item.ID) || !idPattern.MatchString(item.SceneID) || item.AddedAt.IsZero() || item.Unavailable {
			return false
		}
	}
	return true
}

func decodeFeedbackAnswer(_ Request, _ json.RawMessage, answer envelope, result *Result) error {
	var err error
	result.Feedback, err = decodeFeedback(answer.Items)
	return err
}

func decodeFeedback(raw json.RawMessage) ([]Feedback, error) {
	var items []Feedback
	if json.Unmarshal(raw, &items) != nil || items == nil || len(items) > 500 {
		return nil, errors.New("invalid recommendation feedback")
	}
	seen := map[string]bool{}
	for _, item := range items {
		key := item.LibraryID + ":" + item.Kind + ":" + item.ID
		if item.Action == "reset" || item.Action == "remove" || item.UpdatedAt.IsZero() || seen[key] || !validFeedback(&FeedbackCommand{item.Action, item.Kind, item.ID, item.LibraryID}) {
			return nil, errors.New("invalid recommendation feedback")
		}
		seen[key] = true
	}
	return items, nil
}

func decodeSyncAnswer(request Request, payload json.RawMessage, _ envelope, result *Result) error {
	result.Sync = &SyncResult{}
	if err := json.Unmarshal(payload, result.Sync); err != nil || !validSyncResult(request, *result.Sync) {
		return errors.New("user-data sync response is invalid")
	}
	normalized, err := canonicalSyncValue(request.Sync.Target, result.Sync.Value)
	if err != nil {
		return err
	}
	result.Sync.Value = normalized
	return nil
}

func validSyncResult(request Request, result SyncResult) bool {
	if request.Sync == nil || !syncRevisionPattern.MatchString(result.Revision) {
		return false
	}
	if request.Operation == OpSyncGet {
		if result.Status != "read" {
			return false
		}
	} else if result.Status != "applied" && result.Status != "conflict" {
		return false
	}
	if result.Status == "applied" {
		return len(result.Value) == 0
	}
	if len(result.Value) == 0 || len(result.Value) > 256<<10 || !json.Valid(result.Value) {
		return false
	}
	if string(result.Value) == "null" {
		return true
	}
	t := request.Sync.Target
	switch t.Kind {
	case "resume":
		var v Resume
		return json.Unmarshal(result.Value, &v) == nil && v.LibraryID == t.LibraryID && v.SceneID == t.ID && v.PositionMS >= 0 && v.DurationMS >= 0 && !v.UpdatedAt.IsZero()
	case "scene_favorite":
		var v Favorite
		return json.Unmarshal(result.Value, &v) == nil && v.LibraryID == t.LibraryID && v.SceneID == t.ID && !v.CreatedAt.IsZero()
	case "entity_favorite":
		var v EntityFavorite
		return json.Unmarshal(result.Value, &v) == nil && v.ID == t.ID && boundedName(v.Name, MaximumNameLength) && boundedOptional(v.ImageURL, MaximumURLLength) && !v.CreatedAt.IsZero()
	case "setting":
		var v Setting
		return json.Unmarshal(result.Value, &v) == nil && !v.UpdatedAt.IsZero() && ValidSettingValue(v.Value)
	case "playlist":
		var v Playlist
		return json.Unmarshal(result.Value, &v) == nil && validPlaylist(v, t.ID)
	case "history":
		var v HistoryEntry
		if json.Unmarshal(result.Value, &v) != nil || v.SceneID != t.ID {
			return false
		}
		var decoded Result
		return decodeCollections(Request{Operation: OpListHistory}, map[string]json.RawMessage{"items": append(append([]byte{'['}, result.Value...), ']')}, &decoded) == nil
	}
	return false
}

func canonicalSyncValue(target SyncTarget, raw json.RawMessage) (json.RawMessage, error) {
	if string(raw) == "null" || len(raw) == 0 {
		return raw, nil
	}
	var value any
	switch target.Kind {
	case "resume":
		value = &Resume{}
	case "scene_favorite":
		value = &Favorite{}
	case "entity_favorite":
		value = &EntityFavorite{}
	case "setting":
		value = &Setting{}
	case "playlist":
		value = &Playlist{}
	case "history":
		value = &HistoryEntry{}
	default:
		return nil, errors.New("unknown sync target")
	}
	if err := json.Unmarshal(raw, value); err != nil {
		return nil, err
	}
	return json.Marshal(value)
}
