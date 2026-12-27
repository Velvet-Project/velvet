// Package userdata owns the versioned operations Core forwards to the
// app.velvetproject.user-data plugin: Home Rails (Continue, Favorites, resume), the
// account collections, and release following (follow state and the
// release-schedule task). Core stores none of those rows. The Catalog bounds and
// validates each request, chooses the contract it travels under, decodes and
// validates the answer, bounds the call in time, and audits it. It reaches the
// plugin through a narrow Host port that only moves bytes; installation,
// grants, pseudonymous identity, credentials, and the WASI runner stay in the
// extensions package.
package userdata

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// The user-data provider is the only installation Core forwards these
// operations to. It declares the reserved Resource and holds the
// user-data:store grant.
//
// ContractV1 (home-rails.v1) carries the rail operations except OpGetResume.
// ContractV2 adds OpGetResume. ContractV3 adds the account collections (entity
// favorites, settings documents, playlists, viewing history) and OpEraseAll.
// ContractV4 adds account synchronization. ContractV5 adds measured history and
// recommendation feedback. ContractV6 adds clear generations: every
// write carries its category's generation, every answer carries the account's
// generations, OpClearCategories clears chosen categories, and
// OpGetClearGenerations reads them. ContractV7 adds saved searches and their
// category, CategorySavedSearches, so its answers carry 11 generations where a
// v6 answer carries 10. ContractV8 adds saved clips and their category,
// CategoryClips, for 12 total. V9 adds timed-action choices under CategorySettings.
// V10 adds the account's own scene ratings and their category, CategoryRatings,
// for 13 total. V11 adds Continue removal under CategoryResume. V12 adds saved
// searches of the search page (SavedSearchPageSearch); an older contract
// neither stores nor lists them. V13 adds the marks of watched scenes
// (OpListWatched) and taking a scene out of the history (OpRemoveHistory),
// both under CategoryHistory.
// Each contract is a superset of the
// one before, but Core sends every operation except OpImport under ContractV6
// or newer (the guarantee needs the plugin to check every write), choosing the
// newest the provider declares; a provider without ContractV6 answers
// ErrUpgradeRequired, reads included, one without ContractV7 answers it for
// saved searches, one without v8 for clips, one without v9 for timed-action choices, one without v10 for ratings, one without v11 for Continue removal, one without v12 for a search page saved search, and one without v13 for watched marks and history removal.
const (
	PluginID    = "app.velvetproject.user-data"
	Resource    = "home-rails"
	ContractV1  = "home-rails.v1"
	ContractV2  = "home-rails.v2"
	ContractV3  = "home-rails.v3"
	ContractV4  = "home-rails.v4"
	ContractV5  = "home-rails.v5"
	ContractV6  = "home-rails.v6"
	ContractV7  = "home-rails.v7"
	ContractV8  = "home-rails.v8"
	ContractV9  = "home-rails.v9"
	ContractV10 = "home-rails.v10"
	ContractV11 = "home-rails.v11"
	ContractV12 = "home-rails.v12"
	ContractV13 = "home-rails.v13"

	// DefaultTimeout bounds one interactive user-data call, including waiting
	// for the provider's concurrency slot.
	DefaultTimeout = 5 * time.Second

	maximumResponseBytes = 1 << 20
	maximumItems         = 200
)

// ErrUnavailable means no provider is enabled, or the provider failed, timed
// out, or answered outside the contract. Core never falls back to its own
// storage.
var ErrUnavailable = errors.New("user data provider unavailable")

// ErrUpgradeRequired means the enabled provider does not declare the contract
// an operation needs. It is a kind of ErrUnavailable.
var ErrUpgradeRequired = fmt.Errorf("%w: the provider must be upgraded", ErrUnavailable)

// ErrRejected means the provider answered the contract and refused the
// operation. Repeating the same import will not succeed.
var ErrRejected = errors.New("user data provider rejected the operation")

// ErrInvalid means Core refused the request before choosing a provider. It
// keeps the text of the extension sentinel it replaced.
var ErrInvalid = errors.New("extension request invalid")

// User-data operations, by the first contract that carries them.
const (
	// home-rails.v1
	OpPutResume      = "put_resume"
	OpDeleteResume   = "delete_resume"
	OpPutFavorite    = "put_favorite"
	OpDeleteFavorite = "delete_favorite"
	OpListContinue   = "list_continue"
	OpListFavorites  = "list_favorites"
	OpImport         = "import"
	// home-rails.v2
	OpGetResume = "get_resume"
	// home-rails.v3
	OpListEntityFavorites  = "list_entity_favorites"
	OpPutEntityFavorite    = "put_entity_favorite"
	OpDeleteEntityFavorite = "delete_entity_favorite"
	OpClearEntityFavorites = "clear_entity_favorites"
	OpGetSetting           = "get_setting"
	OpPutSetting           = "put_setting"
	OpDeleteSetting        = "delete_setting"
	OpListPlaylists        = "list_playlists"
	OpGetPlaylist          = "get_playlist"
	OpPutPlaylist          = "put_playlist"
	OpDeletePlaylist       = "delete_playlist"
	OpListHistory          = "list_history"
	OpPutHistory           = "put_history"
	OpClearHistory         = "clear_history"
	OpEraseAll             = "erase_user_data"
	// home-rails.v4
	OpSyncGet   = "sync_get"
	OpSyncApply = "sync_apply"
	// home-rails.v5
	OpGetRecommendationFeedback = "get_recommendation_feedback"
	OpPutRecommendationFeedback = "put_recommendation_feedback"
	// home-rails.v6
	OpClearCategories     = "clear_categories"
	OpGetClearGenerations = "get_clear_generations"
	// OpAdvanceAllClearGenerations is the clear-generations system task's
	// operation (ClearGenerationsTask), never a user operation.
	OpAdvanceAllClearGenerations = "advance_all_clear_generations"
	// home-rails.v7
	OpListSavedSearches = "list_saved_searches"
	OpPutSavedSearch    = "put_saved_search"
	OpDeleteSavedSearch = "delete_saved_search"
	// home-rails.v8
	OpListClips  = "list_clips"
	OpPutClip    = "put_clip"
	OpDeleteClip = "delete_clip"
	// home-rails.v9
	OpGetTimedActionChoices   = "get_timed_action_choices"
	OpPutTimedActionChoice    = "put_timed_action_choice"
	OpDeleteTimedActionChoice = "delete_timed_action_choice"
	// home-rails.v10
	OpGetRating    = "get_rating"
	OpPutRating    = "put_rating"
	OpDeleteRating = "delete_rating"
	OpListRatings  = "list_ratings"
	// home-rails.v11
	OpHideContinue = "hide_continue"
	// home-rails.v13
	OpListWatched   = "list_watched"
	OpRemoveHistory = "remove_history"
)

// Cursor is the keyset position after which a list continues: time
// descending, then scene ID descending.
type Cursor struct {
	Time    time.Time `json:"time"`
	SceneID string    `json:"sceneId"`
}

type Resume struct {
	LibraryID  string    `json:"libraryId"`
	SceneID    string    `json:"sceneId"`
	PositionMS int64     `json:"positionMs"`
	DurationMS int64     `json:"durationMs"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

// FinishedRemainingMS is the remaining playback below which a resume point is
// finished. It matches the user-data plugin's own rule.
const FinishedRemainingMS int64 = 5000

// Finished reports whether the resume point has a known duration and under
// FinishedRemainingMS remaining; a position at or past the end has none
// remaining. Core applies it to Continue and resume reads only, never to sync
// or export, and never to favorites.
func (item Resume) Finished() bool {
	return item.DurationMS > 0 && item.DurationMS-item.PositionMS < FinishedRemainingMS
}

type Favorite struct {
	LibraryID string    `json:"libraryId"`
	SceneID   string    `json:"sceneId"`
	CreatedAt time.Time `json:"createdAt"`
}

// Request is one typed home-rails operation. Core fills At because the WASI
// guest has no trusted clock. Its JSON encoding, with the chosen contract
// added, is the wire payload the plugin reads.
type Request struct {
	Feedback  *FeedbackCommand `json:"feedback,omitempty"`
	Sync      *SyncCommand     `json:"sync,omitempty"`
	Operation string           `json:"operation"`
	At        time.Time        `json:"at,omitzero"`
	LibraryID string           `json:"libraryId,omitempty"`
	SceneID   string           `json:"sceneId,omitempty"`
	// SceneIDs (home-rails.v13) are every ID one scene has had, for OpRemoveHistory.
	SceneIDs []string `json:"sceneIds,omitempty"`
	// SceneSeconds (home-rails.v13) is the scene's length in the catalog, beside a view that is saved; absent when unknown.
	// The provider counts a quarter of a short scene as watched by it, never by the length a client sends. It is not part of
	// the view, so nothing of it is stored and a retry still matches. Older providers never get it.
	SceneSeconds float64 `json:"sceneSeconds,omitempty"`

	PositionMS int64      `json:"positionMs,omitempty"`
	DurationMS int64      `json:"durationMs,omitempty"`
	LibraryIDs []string   `json:"libraryIds,omitempty"`
	Limit      int        `json:"limit,omitempty"`
	After      *Cursor    `json:"after,omitempty"`
	Resume     []Resume   `json:"resume,omitempty"`
	Favorites  []Favorite `json:"favorites,omitempty"`
	// home-rails.v3 account collections.
	Kind       string          `json:"kind,omitempty"`
	EntityID   string          `json:"entityId,omitempty"`
	Name       string          `json:"name,omitempty"`
	ImageURL   string          `json:"imageUrl,omitempty"`
	Document   string          `json:"document,omitempty"`
	Value      json.RawMessage `json:"value,omitempty"`
	PlaylistID string          `json:"playlistId,omitempty"`
	Playlist   *PlaylistInput  `json:"playlist,omitempty"`
	History    *HistoryInput   `json:"history,omitempty"`
	// home-rails.v7 saved searches.
	SavedSearchID string            `json:"savedSearchId,omitempty"`
	SavedSearch   *SavedSearchInput `json:"savedSearch,omitempty"`
	// home-rails.v8 clips.
	ClipID string     `json:"clipId,omitempty"`
	Clip   *ClipInput `json:"clip,omitempty"`
	// V9 choices use SceneID. An empty Variant selects the unnamed script.
	Axis    string  `json:"axis,omitempty"`
	Variant *string `json:"variant,omitempty"`
	// V10 ratings use LibraryID and SceneID.
	Rating *float64 `json:"rating,omitempty"`
	// home-rails.v6: the generation of the category a checked write touches
	// (CheckedCategory), and the categories OpClearCategories clears.
	ClearGeneration *int64   `json:"clearGeneration,omitempty"`
	Categories      []string `json:"categories,omitempty"`
	// ClearGenerations is the account's map Core's handoff import was prepared
	// under (read with OpGetClearGenerations just before); the plugin refuses
	// the import when any category it names has moved on.
	ClearGenerations ClearGenerations `json:"clearGenerations,omitempty"`
}

// Result carries a list page or one read; mutations return an empty result.
// ResumeItem, Setting, and Playlist are nil when the read finds nothing
// (put_playlist always returns the stored playlist).
type Result struct {
	Feedback        []Feedback
	Sync            *SyncResult
	Resume          []Resume
	Favorites       []Favorite
	HasMore         bool
	ResumeItem      *Resume
	EntityFavorites []EntityFavorite
	Setting         *Setting
	Playlists       []PlaylistSummary
	Playlist        *Playlist
	History         []HistoryEntry
	SavedSearches   []SavedSearch
	SavedSearch     *SavedSearch
	Clips           []Clip
	Clip            *Clip
	// V9 returns a list for GET and one choice for PUT.
	TimedActionChoices []TimedActionChoice
	TimedActionChoice  *TimedActionChoice
	// V10 returns a page for a list and one rating (nil when unrated) for a read or put.
	Ratings    []SceneRating
	RatingItem *SceneRating
	// V13 returns the IDs of every scene marked as watched, oldest mark first, as they were when marked.
	Watched []string
	// ClearGenerations is the account's full map after the operation, carried
	// by every home-rails.v6 answer; nil for an import sent under an older
	// contract.
	ClearGenerations ClearGenerations
}

// Entity favorite kinds and settings documents the contract names.
var (
	EntityFavoriteKinds = []string{"performers", "studios", "tags"}
	SettingDocuments    = []string{"visual", "preferences"}
)

// Bounds shared by Core and the user-data plugin.
const (
	MaximumEntityFavorites = 500
	MaximumPlaylists       = 100
	MaximumPlaylistItems   = 1000
	MaximumHistoryEntries  = 100
	MaximumSettingBytes    = 16 << 10
	MaximumNameLength      = 200
	MaximumDescription     = 2000
	MaximumURLLength       = 1024
	MaximumTitleLength     = 300
	MaximumRefNameLength   = 120
	MaximumHistoryActors   = 20
	MaximumHistoryTags     = 30
	MaximumHistoryPlays    = 1_000_000
	MaximumHistorySeconds  = 1_000_000

	// Saved searches (home-rails.v7). Lengths are bytes of UTF-8.
	MaximumSavedSearches           = 100
	MaximumSavedSearchQuery        = 500
	MaximumSavedSearchFilterKeys   = 32
	MaximumSavedSearchFilterValue  = 500
	MaximumSavedSearchFilterItems  = 200
	MaximumSavedSearchFilterItem   = 200
	MaximumSavedSearchFiltersBytes = 8192

	// Clips (home-rails.v8). A clip ends at most 1,000,000 seconds in, the
	// bound history places on watched time.
	MaximumClips          = 500
	MaximumClipPositionMS = 1_000_000_000

	// Ratings (home-rails.v10): 0.5 to MaximumRating in halves, at most
	// MaximumRatings an account.
	MaximumRating  = 5
	MaximumRatings = 5000

	// Watched marks (home-rails.v13): 16 bytes each, so the most an account can hold fits one answer.
	MaximumWatched = 45000
	// MaximumSceneIDs bounds the IDs one history removal names.
	MaximumSceneIDs = 200
)

var TimedActionAxes = []string{"stroke", "surge", "sway", "twist", "roll", "pitch", "vibrate", "valve", "suction",
	"lubricate"}

// TimedActionChoice stores a scene axis selection. An empty variant selects the unnamed script.
type TimedActionChoice struct {
	SceneID   string    `json:"sceneId"`
	Axis      string    `json:"axis"`
	Variant   string    `json:"variant"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// SceneRating is a person's own rating of one scene in one library.
type SceneRating struct {
	LibraryID string    `json:"libraryId"`
	SceneID   string    `json:"sceneId"`
	Value     float64   `json:"rating"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// ClipInput is one clip write: the scene, the range from StartMS to EndMS in
// milliseconds, and the clip's name.
type ClipInput struct {
	SceneID string `json:"sceneId"`
	StartMS int64  `json:"startMs"`
	EndMS   int64  `json:"endMs"`
	Name    string `json:"name"`
}

// Clip is one stored clip: a named range of one scene that plays back as an
// A-B loop. SceneID is the scene the plugin stored; Account Scope answers it
// as the scene it now reads as (after a scene identity merge, the canonical
// scene).
type Clip struct {
	ID        string    `json:"id"`
	SceneID   string    `json:"sceneId"`
	StartMS   int64     `json:"startMs"`
	EndMS     int64     `json:"endMs"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// SavedSearchPageSearch is the catalog search page (home-rails.v12).
const SavedSearchPageSearch = "search"

// SavedSearchPages are the pages a saved search reopens.
var SavedSearchPages = []string{"scenes", "performers", SavedSearchPageSearch}

// SavedSearchInput is one saved-search write: its name, the browse page it
// reopens, the page's search text, and the page's own filter parameters.
// Filters is a JSON object whose values are strings or arrays of strings;
// Core and the plugin bound it and never interpret it.
type SavedSearchInput struct {
	Name    string          `json:"name"`
	Page    string          `json:"page"`
	Query   string          `json:"query"`
	Filters json.RawMessage `json:"filters,omitempty"`
}

// SavedSearch is one stored saved search.
type SavedSearch struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Page      string          `json:"page"`
	Query     string          `json:"query"`
	Filters   json.RawMessage `json:"filters"`
	CreatedAt time.Time       `json:"createdAt"`
	UpdatedAt time.Time       `json:"updatedAt"`
}

type EntityFavorite struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	ImageURL  string    `json:"imageUrl,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
}

type Setting struct {
	Value     json.RawMessage `json:"value"`
	UpdatedAt time.Time       `json:"updatedAt"`
}

// PlaylistItemInput is one entry of a playlist write. The plugin always
// receives a SceneID; a client may send an Unavailable Entry back by its ID
// alone, and Core restores the stored scene before forwarding.
type PlaylistItemInput struct {
	ID      string `json:"id"`
	SceneID string `json:"sceneId"`
}

type PlaylistInput struct {
	Name        string              `json:"name"`
	Description *string             `json:"description"`
	Items       []PlaylistItemInput `json:"items"`
}

// PlaylistItem is one stored playlist entry. Only Core sets Unavailable: an
// entry outside the caller's Account Scope is answered as an Unavailable
// Entry, its ID and AddedAt without a SceneID. A plugin answer that marks an
// entry unavailable is rejected.
type PlaylistItem struct {
	ID          string    `json:"id"`
	SceneID     string    `json:"sceneId,omitempty"`
	AddedAt     time.Time `json:"addedAt"`
	Unavailable bool      `json:"unavailable,omitempty"`
}

type Playlist struct {
	ID          string         `json:"id"`
	Name        string         `json:"name"`
	Description *string        `json:"description"`
	CreatedAt   time.Time      `json:"createdAt"`
	UpdatedAt   time.Time      `json:"updatedAt"`
	Items       []PlaylistItem `json:"items"`
}

type PlaylistSummary struct {
	ID           string    `json:"id"`
	Name         string    `json:"name"`
	Description  *string   `json:"description"`
	ItemCount    int       `json:"itemCount"`
	FirstSceneID *string   `json:"firstSceneId"`
	CreatedAt    time.Time `json:"createdAt"`
	UpdatedAt    time.Time `json:"updatedAt"`
}

type EntityRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// HistoryInput records one viewing of SceneID. Plays is added to the entry's
// count; ViewedAt (never later than At) lets an import keep its time.
type HistoryInput struct {
	ActiveWatchSeconds *float64    `json:"activeWatchSeconds,omitempty"`
	ViewedAt           *time.Time  `json:"viewedAt,omitempty"`
	Plays              int         `json:"plays"`
	Title              *string     `json:"title,omitempty"`
	Studio             *EntityRef  `json:"studio,omitempty"`
	Performers         []EntityRef `json:"performers,omitempty"`
	Tags               []EntityRef `json:"tags,omitempty"`
	ThumbnailURL       *string     `json:"thumbnailUrl,omitempty"`
	WatchedSeconds     float64     `json:"watchedSeconds"`
	DurationSeconds    *float64    `json:"durationSeconds,omitempty"`
}

type HistoryEntry struct {
	// Unavailable is a redacted Core response projection. Providers never set it.
	Unavailable        bool        `json:"unavailable,omitempty"`
	ActiveWatchSeconds *float64    `json:"activeWatchSeconds,omitempty"`
	SceneID            string      `json:"sceneId"`
	ViewedAt           time.Time   `json:"viewedAt"`
	Title              string      `json:"title,omitempty"`
	Studio             *EntityRef  `json:"studio,omitempty"`
	Performers         []EntityRef `json:"performers,omitempty"`
	Tags               []EntityRef `json:"tags,omitempty"`
	ThumbnailURL       string      `json:"thumbnailUrl,omitempty"`
	WatchedSeconds     float64     `json:"watchedSeconds"`
	DurationSeconds    float64     `json:"durationSeconds,omitempty"`
	PlayCount          int         `json:"playCount"`
}

type FeedbackCommand struct {
	Action    string `json:"action"`
	Kind      string `json:"kind,omitempty"`
	ID        string `json:"id,omitempty"`
	LibraryID string `json:"libraryId,omitempty"`
}

type Feedback struct {
	Action    string    `json:"action"`
	Kind      string    `json:"kind"`
	ID        string    `json:"id"`
	LibraryID string    `json:"libraryId"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// Sync revisions and receipts belong to the provider. Core only bounds and
// forwards them; it does not gain personal-data storage or an alternate
// backend.
type SyncTarget struct {
	Kind       string `json:"kind"`
	ID         string `json:"id"`
	LibraryID  string `json:"libraryId,omitempty"`
	EntityKind string `json:"entityKind,omitempty"`
}

type SyncCommand struct {
	Target           SyncTarget      `json:"target"`
	OperationID      string          `json:"operationId,omitempty"`
	ExpectedRevision string          `json:"expectedRevision,omitempty"`
	Value            json.RawMessage `json:"value"`
}

// UnavailableRecord is the value of a sync read or conflict whose single
// record (resume point, favorite or viewing history) is outside the caller's
// Account Scope: the id the caller named and unavailable true, with the same
// meaning as on an Unavailable Entry of a playlist. It also keeps
// the one timestamp the plugin's record carries for that target, so a client
// can still order and reconcile it: updatedAt for a resume,
// createdAt for a scene or entity favorite, viewedAt for history. Nothing else
// of the record is kept: no title, artwork, library or other catalog detail.
// Only Core writes it.
type UnavailableRecord struct {
	ID          string     `json:"id"`
	Unavailable bool       `json:"unavailable"`
	UpdatedAt   *time.Time `json:"updatedAt,omitempty"`
	CreatedAt   *time.Time `json:"createdAt,omitempty"`
	ViewedAt    *time.Time `json:"viewedAt,omitempty"`
}

type SyncResult struct {
	Status   string          `json:"status"`
	Revision string          `json:"revision"`
	Value    json.RawMessage `json:"value,omitempty"`
}
