package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/accountscope"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/userdata"
)

// Account collections are the rest of a signed-in person's user data: favorite
// performers, studios, and tags; the visual and preferences settings documents;
// playlists; and viewing history. Like the home rails, Core stores none of it.
// It authorizes the person, bounds and validates each request, and forwards
// one typed operation to the user-data plugin over home-rails.v3. A plugin that
// serves only an older contract answers 503 user_data_upgrade_required.

type entityFavoriteInputRequest struct {
	Name     string  `json:"name"`
	ImageURL *string `json:"imageUrl"`
}

type userSettingsInputRequest struct {
	Value           json.RawMessage `json:"value"`
	ExpectedAccount json.RawMessage `json:"expectedAccount"`
}

// queryExpectedAccount is the expectedAccount query parameter of a settings
// read or a removal, or nil when the request does not name one.
func queryExpectedAccount(request *http.Request) *string {
	query := request.URL.Query()
	if !query.Has("expectedAccount") {
		return nil
	}
	value := query.Get("expectedAccount")
	return &value
}

type userSettingsResponse struct {
	Value     json.RawMessage `json:"value"`
	UpdatedAt time.Time       `json:"updatedAt"`
}

type playlistInputRequest struct {
	Name        string                       `json:"name"`
	Description *string                      `json:"description"`
	Items       []userdata.PlaylistItemInput `json:"items"`
}

func (handler *Handler) listEntityFavorites(response http.ResponseWriter, request *http.Request) {
	result, ok := handler.forwardAccountCollection(response, request, userdata.Request{
		Operation: userdata.OpListEntityFavorites, Kind: request.PathValue("kind")})
	if ok {
		writeJSON(response, http.StatusOK, map[string]any{"items": orEmpty(result.EntityFavorites)})
	}
}

func (handler *Handler) putEntityFavorite(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.requireOIDCHomeRails(response, request)
	if !ok {
		return
	}
	generation, ok := clearGenerationQuery(response, request)
	// A write made for another account is refused before Account Scope and
	// the plugin.
	ok = ok && requireExpectedAccount(response, request, principal, queryExpectedAccount(request))
	var input entityFavoriteInputRequest
	if !ok || !decodeAccountCollectionBody(response, request, &input) {
		return
	}
	command := userdata.Request{Operation: userdata.OpPutEntityFavorite, At: time.Now().UTC(),
		Kind: request.PathValue("kind"), EntityID: request.PathValue("entityId"), Name: input.Name,
		ClearGeneration: generation}
	if input.ImageURL != nil {
		command.ImageURL = *input.ImageURL
	}
	if _, ok := handler.invokeAccountCollection(response, request, principal, command); ok {
		response.WriteHeader(http.StatusNoContent)
	}
}

func (handler *Handler) deleteEntityFavorite(response http.ResponseWriter, request *http.Request) {
	if _, ok := handler.forwardCheckedRemoval(response, request, userdata.Request{
		Operation: userdata.OpDeleteEntityFavorite, Kind: request.PathValue("kind"),
		EntityID: request.PathValue("entityId")}); ok {
		response.WriteHeader(http.StatusNoContent)
	}
}

func (handler *Handler) clearEntityFavorites(response http.ResponseWriter, request *http.Request) {
	if _, ok := handler.forwardAccountRemoval(response, request, userdata.Request{
		Operation: userdata.OpClearEntityFavorites, Kind: request.PathValue("kind")}); ok {
		response.WriteHeader(http.StatusNoContent)
	}
}

func (handler *Handler) getUserSettings(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.requireOIDCHomeRails(response, request)
	if !ok || !requireExpectedAccount(response, request, principal, queryExpectedAccount(request)) {
		return
	}
	result, ok := handler.invokeAccountCollection(response, request, principal, userdata.Request{
		Operation: userdata.OpGetSetting, Document: request.PathValue("document")})
	if !ok {
		return
	}
	if result.Setting == nil {
		writeAPIError(response, request, http.StatusNotFound, "settings_not_found", "No settings are stored for this document.")
		return
	}
	writeJSON(response, http.StatusOK, userSettingsResponse{Value: result.Setting.Value, UpdatedAt: result.Setting.UpdatedAt})
}

func (handler *Handler) putUserSettings(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.requireOIDCHomeRails(response, request)
	if !ok {
		return
	}
	generation, ok := clearGenerationQuery(response, request)
	var input userSettingsInputRequest
	if !ok || !decodeAccountCollectionBody(response, request, &input) {
		return
	}
	expected, valid := bodyExpectedAccount(input.ExpectedAccount)
	if !valid {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The expected account is not valid.")
		return
	}
	if !requireExpectedAccount(response, request, principal, expected) {
		return
	}
	if _, ok := handler.invokeAccountCollection(response, request, principal, userdata.Request{
		Operation: userdata.OpPutSetting, At: time.Now().UTC(), Document: request.PathValue("document"),
		Value: input.Value, ClearGeneration: generation}); ok {
		response.WriteHeader(http.StatusNoContent)
	}
}

func (handler *Handler) deleteUserSettings(response http.ResponseWriter, request *http.Request) {
	if _, ok := handler.forwardCheckedRemoval(response, request, userdata.Request{
		Operation: userdata.OpDeleteSetting, Document: request.PathValue("document")}); ok {
		response.WriteHeader(http.StatusNoContent)
	}
}

func (handler *Handler) listPlaylists(response http.ResponseWriter, request *http.Request) {
	result, ok := handler.forwardAccountCollection(response, request, userdata.Request{
		Operation: userdata.OpListPlaylists})
	if ok {
		writeJSON(response, http.StatusOK, map[string]any{"items": orEmpty(result.Playlists)})
	}
}

func (handler *Handler) getPlaylist(response http.ResponseWriter, request *http.Request) {
	result, ok := handler.forwardAccountCollection(response, request, userdata.Request{
		Operation: userdata.OpGetPlaylist, PlaylistID: request.PathValue("playlistId")})
	if !ok {
		return
	}
	if result.Playlist == nil {
		writeAPIError(response, request, http.StatusNotFound, "playlist_not_found", "The playlist was not found.")
		return
	}
	writeJSON(response, http.StatusOK, result.Playlist)
}

func (handler *Handler) putPlaylist(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.requireOIDCHomeRails(response, request)
	if !ok {
		return
	}
	generation, ok := clearGenerationQuery(response, request)
	// A write made for another account is refused before Account Scope and
	// the plugin.
	ok = ok && requireExpectedAccount(response, request, principal, queryExpectedAccount(request))
	var input playlistInputRequest
	if !ok || !decodeAccountCollectionBody(response, request, &input) {
		return
	}
	if input.Items == nil {
		input.Items = []userdata.PlaylistItemInput{}
	}
	result, ok := handler.invokeAccountCollection(response, request, principal, userdata.Request{
		Operation: userdata.OpPutPlaylist, At: time.Now().UTC(), PlaylistID: request.PathValue("playlistId"),
		Playlist:        &userdata.PlaylistInput{Name: input.Name, Description: input.Description, Items: input.Items},
		ClearGeneration: generation})
	if ok {
		writeJSON(response, http.StatusOK, result.Playlist)
	}
}

func (handler *Handler) deletePlaylist(response http.ResponseWriter, request *http.Request) {
	if _, ok := handler.forwardCheckedRemoval(response, request, userdata.Request{
		Operation: userdata.OpDeletePlaylist, PlaylistID: request.PathValue("playlistId")}); ok {
		response.WriteHeader(http.StatusNoContent)
	}
}

// Saved searches (home-rails.v7) are a name, the browse page they reopen, its
// search text, and the page's own filter parameters. Core bounds them and never
// interprets the filters, so, like the settings documents, they pass Account
// Scope unfiltered: reopening one runs the page's ordinary, scoped request.
type savedSearchInputRequest struct {
	Name    string          `json:"name"`
	Page    string          `json:"page"`
	Query   string          `json:"query"`
	Filters json.RawMessage `json:"filters"`
}

// listSavedSearches answers the saved searches of the pages the client names
// in page (repeated or comma-separated). Without page it answers the scenes and
// performers pages only: clients from before the search page decode the page
// strictly and would fail on one.
func (handler *Handler) listSavedSearches(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.requireOIDCHomeRails(response, request)
	if !ok {
		return
	}
	pages, ok := savedSearchListPages(request.URL.Query()["page"])
	if !ok {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The saved search page is not valid.")
		return
	}
	result, ok := handler.invokeAccountCollection(response, request, principal, userdata.Request{
		Operation: userdata.OpListSavedSearches})
	if !ok {
		return
	}
	items := make([]userdata.SavedSearch, 0, len(result.SavedSearches))
	for _, item := range result.SavedSearches {
		if pages[item.Page] {
			items = append(items, item)
		}
	}
	writeJSON(response, http.StatusOK, map[string]any{"items": items})
}

// savedSearchListPages reads the page filter of a saved-search list; ok is
// false for an unknown page.
func savedSearchListPages(values []string) (map[string]bool, bool) {
	pages := map[string]bool{}
	for _, value := range values {
		for _, part := range strings.Split(value, ",") {
			page := strings.TrimSpace(part)
			if page == "" {
				continue
			}
			if !slices.Contains(userdata.SavedSearchPages, page) {
				return nil, false
			}
			pages[page] = true
		}
	}
	if len(pages) == 0 {
		pages = map[string]bool{"scenes": true, "performers": true}
	}
	return pages, true
}

func (handler *Handler) putSavedSearch(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.requireOIDCHomeRails(response, request)
	if !ok {
		return
	}
	generation, ok := clearGenerationQuery(response, request)
	// A write made for another account is refused before the plugin.
	ok = ok && requireExpectedAccount(response, request, principal, queryExpectedAccount(request))
	var input savedSearchInputRequest
	if !ok || !decodeAccountCollectionBody(response, request, &input) {
		return
	}
	if string(input.Filters) == "null" {
		input.Filters = nil
	}
	result, ok := handler.invokeAccountCollection(response, request, principal, userdata.Request{
		Operation: userdata.OpPutSavedSearch, At: time.Now().UTC(), SavedSearchID: request.PathValue("savedSearchId"),
		SavedSearch: &userdata.SavedSearchInput{Name: input.Name, Page: input.Page, Query: input.Query,
			Filters: input.Filters},
		ClearGeneration: generation})
	if ok {
		writeJSON(response, http.StatusOK, result.SavedSearch)
	}
}

func (handler *Handler) deleteSavedSearch(response http.ResponseWriter, request *http.Request) {
	if _, ok := handler.forwardCheckedRemoval(response, request, userdata.Request{
		Operation: userdata.OpDeleteSavedSearch, SavedSearchID: request.PathValue("savedSearchId")}); ok {
		response.WriteHeader(http.StatusNoContent)
	}
}

func (handler *Handler) listViewingHistory(response http.ResponseWriter, request *http.Request) {
	result, ok := handler.forwardAccountCollection(response, request, userdata.Request{
		Operation: userdata.OpListHistory})
	if ok {
		writeJSON(response, http.StatusOK, map[string]any{"items": orEmpty(result.History)})
	}
}

// recordViewingHistory records one viewing of a catalog scene. A view time
// later than Core's clock is treated as now.
func (handler *Handler) recordViewingHistory(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.requireOIDCHomeRails(response, request)
	if !ok {
		return
	}
	generation, ok := clearGenerationQuery(response, request)
	// A write made for another account is refused before Account Scope and
	// the plugin.
	ok = ok && requireExpectedAccount(response, request, principal, queryExpectedAccount(request))
	var input userdata.HistoryInput
	if !ok || !decodeAccountCollectionBody(response, request, &input) {
		return
	}
	at := time.Now().UTC()
	if input.ViewedAt != nil && input.ViewedAt.After(at) {
		input.ViewedAt = nil
	}
	// Account Scope refuses a scene the caller cannot list exactly as a
	// missing one, before the plugin is invoked.
	command := userdata.Request{Operation: userdata.OpPutHistory, At: at,
		SceneID: request.PathValue("sceneId"), History: &input, ClearGeneration: generation}
	if _, ok := handler.invokeAccountCollection(response, request, principal, command); ok {
		response.WriteHeader(http.StatusNoContent)
	}
}

// removeViewingHistoryEntry takes one scene out of the history and unmarks it as watched, under every
// ID the scene has had. A scene the caller can no longer see goes too, and an unknown one is no error.
func (handler *Handler) removeViewingHistoryEntry(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.requireOIDCHomeRails(response, request)
	if !ok {
		return
	}
	generation, ok := clearGenerationQuery(response, request)
	if !ok || !requireExpectedAccount(response, request, principal, queryExpectedAccount(request)) {
		return
	}
	ids, ok := handler.everyIDOf(response, request)
	if !ok {
		return
	}
	// One call names a limited number of IDs, and a scene can have had more. Removing is idempotent, so a request
	// that stops between two calls can be sent again.
	for part := range slices.Chunk(ids, userdata.MaximumSceneIDs) {
		if _, ok := handler.invokeAccountCollection(response, request, principal, userdata.Request{
			Operation: userdata.OpRemoveHistory, SceneIDs: part, ClearGeneration: generation}); !ok {
			return
		}
	}
	response.WriteHeader(http.StatusNoContent)
}

// everyIDOf lists the IDs the scene in the path has had; for an unknown scene only the one given.
func (handler *Handler) everyIDOf(response http.ResponseWriter, request *http.Request) ([]string, bool) {
	id := request.PathValue("sceneId")
	store, ok := handler.canonicalScenes.(interface {
		SceneIDsOf(context.Context, string) ([]string, error)
	})
	if !ok || !isSceneUUID(id) {
		return []string{id}, true
	}
	ids, err := store.SceneIDsOf(request.Context(), strings.ToLower(id))
	if err != nil {
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "Catalog items could not be checked.")
		return nil, false
	}
	return ids, true
}

func (handler *Handler) clearViewingHistory(response http.ResponseWriter, request *http.Request) {
	if _, ok := handler.forwardAccountRemoval(response, request, userdata.Request{
		Operation: userdata.OpClearHistory}); ok {
		response.WriteHeader(http.StatusNoContent)
	}
}

// eraseUserData removes every record the user-data plugin holds for the
// caller: rails, resume, collections, and the legacy state document. With
// categories it clears exactly those categories instead. Either way the plugin
// bumps each cleared category's generation in the same invocation, and the
// answer's header carries the new generations.
func (handler *Handler) eraseUserData(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.requireOIDCHomeRails(response, request)
	if !ok {
		return
	}
	categories, ok := clearCategoriesQuery(response, request)
	if !ok || !requireExpectedAccount(response, request, principal, queryExpectedAccount(request)) {
		return
	}
	command := userdata.Request{Operation: userdata.OpEraseAll}
	if categories != nil {
		command = userdata.Request{Operation: userdata.OpClearCategories, Categories: categories}
	}
	if _, ok := handler.invokeAccountCollection(response, request, principal, command); ok {
		response.WriteHeader(http.StatusNoContent)
	}
}

// forwardAccountCollection authorizes the caller and forwards one operation,
// writing the error response itself when it reports false.
func (handler *Handler) forwardAccountCollection(response http.ResponseWriter, request *http.Request,
	command userdata.Request) (userdata.Result, bool) {
	principal, ok := handler.requireOIDCHomeRails(response, request)
	if !ok {
		return userdata.Result{}, false
	}
	return handler.invokeAccountCollection(response, request, principal, command)
}

// forwardAccountRemoval forwards a destructive operation the way
// forwardAccountCollection does, after the expectedAccount query parameter, when
// present, names the authenticated principal (requireExpectedAccount). A removal
// made for another account (a session shared between tabs switched account
// after the client last checked it) is refused before the plugin is invoked.
func (handler *Handler) forwardAccountRemoval(response http.ResponseWriter, request *http.Request,
	command userdata.Request) (userdata.Result, bool) {
	principal, ok := handler.requireOIDCHomeRails(response, request)
	if !ok || !requireExpectedAccount(response, request, principal, queryExpectedAccount(request)) {
		return userdata.Result{}, false
	}
	return handler.invokeAccountCollection(response, request, principal, command)
}

// forwardCheckedRemoval forwards a removal that is also a checked write: its
// clearGeneration is required (428 when missing, 400 when malformed) and is
// checked before expectedAccount, Account Scope and the plugin.
func (handler *Handler) forwardCheckedRemoval(response http.ResponseWriter, request *http.Request,
	command userdata.Request) (userdata.Result, bool) {
	principal, ok := handler.requireOIDCHomeRails(response, request)
	if !ok {
		return userdata.Result{}, false
	}
	generation, ok := clearGenerationQuery(response, request)
	if !ok || !requireExpectedAccount(response, request, principal, queryExpectedAccount(request)) {
		return userdata.Result{}, false
	}
	command.ClearGeneration = generation
	return handler.invokeAccountCollection(response, request, principal, command)
}

func (handler *Handler) invokeAccountCollection(response http.ResponseWriter, request *http.Request, principal Principal,
	command userdata.Request) (userdata.Result, bool) {
	return handler.invokeScopedAccountCollection(response, request, principal, nil, command)
}

// savedView is the scene whose view command saves, directly or through account sync; "" for anything else.
func savedView(command userdata.Request) string {
	switch {
	case command.Operation == userdata.OpPutHistory:
		return command.SceneID
	case command.Operation == userdata.OpSyncApply && command.Sync != nil && command.Sync.Target.Kind == "history":
		return command.Sync.Target.ID
	}
	return ""
}

// sceneSeconds is a scene's length in the catalog, or 0. A view is saved without it too: it then takes a full minute to
// count as watched for good.
func (handler *Handler) sceneSeconds(ctx context.Context, sceneID string) float64 {
	store, ok := handler.canonicalScenes.(interface {
		SceneLength(context.Context, string) (time.Duration, error)
	})
	if !ok {
		return 0
	}
	length, err := store.SceneLength(ctx, sceneID)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("a view is saved without its scene's length", "error", err)
		}
		return 0
	}
	return length.Seconds()
}

// invokeScopedAccountCollection forwards one operation under the caller's
// Account Scope: a change naming an out-of-scope scene or entity is refused as
// not found before the plugin is invoked, and a person-scoped answer is
// filtered after it. An admitted plugin request is never changed. A nil scope
// is resolved here, before the plugin is invoked, and only when the operation
// needs it. A view is sent with its scene's length beside it; a caller forwarding several operations in one request resolves it
// once and passes it in.
//
// A playlist edit that sends an Unavailable Entry back by its id alone has
// the stored scene restored first, so the plugin receives every
// entry as before. Malformed input is left to the catalog's own bounds (400),
// so only a well-formed id is ever looked up. A refusal is Core's own
// not-found answer and, like the scene check it replaces, is not audited: the
// plugin is never invoked and the refused id is never recorded.
func (handler *Handler) invokeScopedAccountCollection(response http.ResponseWriter, request *http.Request, principal Principal,
	scope *accountscope.Scope, command userdata.Request) (userdata.Result, bool) {
	playlistID := command.PlaylistID
	if command.Sync != nil {
		// A playlist sync names its playlist by target; the plugin request
		// itself carries no playlist id and is not changed.
		playlistID = command.Sync.Target.ID
	}
	current := handler.storedPlaylist(response, request, principal, playlistID)
	if accountscope.Echoes(command) {
		restored, err := accountscope.Restore(request.Context(), command, current)
		if err != nil {
			writeAccountScopeChangeError(response, request, err)
			return userdata.Result{}, false
		}
		if accountscope.Echoes(restored) {
			// An id-only entry the playlist does not hold names no scene.
			writeHomeRailError(response, request, userdata.ErrInvalid)
			return userdata.Result{}, false
		}
		command = restored
	}
	syncScoped := accountscope.NamesCatalogItems(command)
	scoped := accountscope.Filters(command.Operation) || syncScoped
	checked := (syncScoped || (command.Sync == nil && accountscope.Checks(command.Operation))) && userdata.Valid(command)
	if (scoped || checked) && scope == nil {
		resolved, ok := handler.resolveAccountScope(response, request)
		if !ok {
			return userdata.Result{}, false
		}
		scope = &resolved
	}
	if checked {
		if err := scope.Change(request.Context(), command, current); err != nil {
			writeAccountScopeChangeError(response, request, err)
			return userdata.Result{}, false
		}
		if sceneID := savedView(command); sceneID != "" && handler.homeRails.Capabilities(request.Context()).Watched {
			command.SceneSeconds = handler.sceneSeconds(request.Context(), sceneID)
		}
	}
	result, err := handler.invokeHomeRails(response, request, principal, command)
	if err != nil {
		writeHomeRailError(response, request, err)
		return userdata.Result{}, false
	}
	if !scoped {
		return result, true
	}
	if command.Sync != nil {
		result, err = scope.SyncAnswer(request.Context(), command.Sync.Target, result)
	} else if command.Operation == userdata.OpListHistory && request.URL.Query().Get("includeUnavailable") == "true" {
		result, err = scope.HistoryWithUnavailable(request.Context(), result)
	} else {
		result, err = scope.Answer(request.Context(), command.Operation, result)
	}
	if err != nil {
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "Catalog summaries could not be retrieved.")
		return userdata.Result{}, false
	}
	return result, true
}

// storedPlaylist reads the playlist an edit replaces, at most once per
// request however many rules need it.
func (handler *Handler) storedPlaylist(response http.ResponseWriter, request *http.Request, principal Principal,
	playlistID string) accountscope.CurrentPlaylist {
	var (
		read   bool
		stored *userdata.Playlist
		err    error
	)
	return func(context.Context) (*userdata.Playlist, error) {
		if !read {
			read = true
			var result userdata.Result
			result, err = handler.invokeHomeRails(response, request, principal, userdata.Request{
				Operation: userdata.OpGetPlaylist, PlaylistID: playlistID})
			stored = result.Playlist
		}
		return stored, err
	}
}

// writeAccountScopeChangeError answers a refused change exactly as a missing
// item is answered, and a failed check as an error, never as not found.
func writeAccountScopeChangeError(response http.ResponseWriter, request *http.Request, err error) {
	switch {
	case errors.Is(err, storage.ErrLibraryNotFound):
		writeAPIError(response, request, http.StatusNotFound, "library_not_found", "The library was not found.")
	case errors.Is(err, storage.ErrSceneNotFound):
		writeAPIError(response, request, http.StatusNotFound, "scene_not_found", "The scene was not found.")
	case errors.Is(err, storage.ErrCatalogEntityNotFound):
		writeAPIError(response, request, http.StatusNotFound, "catalog_entity_not_found", "The catalog entity was not found.")
	case errors.Is(err, userdata.ErrInvalid), errors.Is(err, userdata.ErrUnavailable), errors.Is(err, userdata.ErrUpgradeRequired),
		errors.As(err, new(*userdata.ErrCleared)):
		writeHomeRailError(response, request, err)
	default:
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "Catalog items could not be checked.")
	}
}

func decodeAccountCollectionBody(response http.ResponseWriter, request *http.Request, target any) bool {
	if err := decodeJSONBody(response, request, target); err != nil {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The user data request is not valid.")
		return false
	}
	return true
}

// orEmpty keeps an empty list an empty JSON array rather than null.
func orEmpty[T any](items []T) []T {
	if items == nil {
		return []T{}
	}
	return items
}
