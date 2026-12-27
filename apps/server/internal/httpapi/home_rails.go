package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/accountscope"
	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/userdata"
	"golang.org/x/sync/singleflight"
)

type resumeInputRequest struct {
	PositionMS int64 `json:"positionMs"`
	DurationMS int64 `json:"durationMs"`
}

// userDataAvailable uses the HTTP store's provider check, including the legacy
// handoff gate, rather than inspecting the extension registry independently.
func (handler *Handler) userDataAvailable(ctx context.Context) bool {
	return handler.homeRails.Available(ctx) == nil
}

// Activation includes browser-only mode; it grants no server persistence
// authority. The catalog derives every flag; HTTP reads no plugin manifest.
func (handler *Handler) userDataCapabilities(ctx context.Context) map[string]any {
	capabilities := handler.homeRails.Capabilities(ctx)
	return map[string]any{"available": capabilities.Available, "enabled": capabilities.Enabled,
		"syncAvailable": capabilities.Sync, "measuredHistoryAvailable": capabilities.MeasuredHistory,
		"recommendationFeedbackAvailable": capabilities.RecommendationFeedback,
		"savedSearchesAvailable":          capabilities.SavedSearches,
		"searchSavedSearchesAvailable":    capabilities.SearchSavedSearches,
		"clipsAvailable":                  capabilities.Clips,
		"timedActionChoicesAvailable":     capabilities.TimedActionChoices,
		"ratingsAvailable":                capabilities.Ratings,
		"continueHide":                    capabilities.ContinueHide,
		"watchedFilterAvailable":          capabilities.Watched && handler.keepsPersonalValuesPrivate()}
}

type sceneResumeResponse struct {
	PositionMS int64     `json:"positionMs"`
	DurationMS int64     `json:"durationMs"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

type continueItemResponse struct {
	PositionMS int64                          `json:"positionMs"`
	DurationMS int64                          `json:"durationMs"`
	UpdatedAt  time.Time                      `json:"updatedAt"`
	Scene      canonicalSceneListItemResponse `json:"scene"`
}

type favoriteItemResponse struct {
	CreatedAt time.Time                      `json:"createdAt"`
	Scene     canonicalSceneListItemResponse `json:"scene"`
}

type continueCursor struct {
	UpdatedAt time.Time `json:"updatedAt"`
	ID        string    `json:"id"`
}

type favoriteCursor struct {
	CreatedAt time.Time `json:"createdAt"`
	ID        string    `json:"id"`
}

// requireOIDCHomeRails authorizes a rail operation for one person. Rails are
// keyed by the principal subject, so only OIDC users own them; a device token
// owns its own rails only on an appliance without OIDC.
func (handler *Handler) requireOIDCHomeRails(response http.ResponseWriter, request *http.Request) (Principal, bool) {
	principal, ok := handler.requireAccountPrincipal(response, request)
	if !ok {
		return Principal{}, false
	}
	if !handler.userDataAvailable(request.Context()) {
		writeAPIError(response, request, http.StatusServiceUnavailable, "user_data_unavailable", "User data is unavailable.")
		return Principal{}, false
	}
	return principal, true
}

// requireAccountPrincipal admits an identity that owns account data: an OIDC
// user, or a device token when OIDC is not configured. It does not check
// any resource's availability; each user-data resource gates itself.
func (handler *Handler) requireAccountPrincipal(response http.ResponseWriter, request *http.Request) (Principal, bool) {
	principal, ok := handler.requireAuthorization(response, request, CommandReadCatalog)
	if !ok {
		return Principal{}, false
	}
	if !handler.homeRailsPrincipalAllowed(principal) {
		writeAPIError(response, request, http.StatusForbidden, "command_forbidden", "This identity cannot perform the requested command.")
		return Principal{}, false
	}
	setAccountHeader(response, principal)
	return principal, true
}

// AccountHeader names, on every user-data answer, the account the answer was
// made for: the authenticated principal's account pin, exactly the value
// expectedAccount is compared with and the gateway's /auth/user accountPin.
// A client checks it before applying an answer to an account's local state.
const AccountHeader = "Velvet-Account"

// setAccountHeader sets AccountHeader for a principal with an OIDC account
// (an OIDC user or one of its devices); other principals get none.
func setAccountHeader(response http.ResponseWriter, principal Principal) {
	if hasAccountIdentity(principal) {
		response.Header().Set(AccountHeader, principalAccount(principal))
	}
}

func (handler *Handler) homeRailsPrincipalAllowed(principal Principal) bool {
	if strings.TrimSpace(principal.Subject) == "" {
		return false
	}
	switch principal.Kind {
	case PrincipalOIDCUser, PrincipalLocalAdmin, PrincipalUserDevice:
		return true
	case PrincipalDeviceToken:
		return handler.administrator == nil && !handler.authentication.OIDCConfigured
	default:
		return false
	}
}

func (handler *Handler) listAccountContinue(response http.ResponseWriter, request *http.Request) {
	handler.listContinuePage(response, request, "")
}

func (handler *Handler) listLibraryContinue(response http.ResponseWriter, request *http.Request) {
	handler.listContinuePage(response, request, request.PathValue("libraryId"))
}

func (handler *Handler) listAccountFavorites(response http.ResponseWriter, request *http.Request) {
	handler.listFavoritesPage(response, request, "")
}

func (handler *Handler) listLibraryFavorites(response http.ResponseWriter, request *http.Request) {
	handler.listFavoritesPage(response, request, request.PathValue("libraryId"))
}

// getSceneResume reads the caller's unfinished resume point for one scene from
// the user-data provider over home-rails.v6 or later. A finished point reads as absent.
func (handler *Handler) getSceneResume(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.requireOIDCHomeRails(response, request)
	if !ok {
		return
	}
	if !handler.requireListedLibrary(response, request, request.PathValue("libraryId")) {
		return
	}
	graph, found := handler.homeRailScene(response, request)
	if !found {
		return
	}
	result, err := handler.invokeHomeRails(response, request, principal, userdata.Request{Operation: userdata.OpGetResume,
		LibraryID: request.PathValue("libraryId"), SceneID: request.PathValue("sceneId")})
	if err != nil {
		writeHomeRailError(response, request, err)
		return
	}
	if result.ResumeItem == nil || result.ResumeItem.Finished() {
		writeAPIError(response, request, http.StatusNotFound, "resume_not_found", "No resume point exists for this scene.")
		return
	}
	if warmer, ok := handler.playbackPlanner.(interface {
		WarmPlaybackSource(storage.CanonicalSceneGraph, string, int64)
	}); ok && result.ResumeItem.PositionMS > 0 {
		if owner, open := sceneOpenAccount(request); open {
			warmer.WarmPlaybackSource(graph, owner, result.ResumeItem.PositionMS)
		}
	}
	writeJSON(response, http.StatusOK, sceneResumeResponse{PositionMS: result.ResumeItem.PositionMS,
		DurationMS: result.ResumeItem.DurationMS, UpdatedAt: result.ResumeItem.UpdatedAt})
}

func (handler *Handler) putSceneResume(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.requireOIDCHomeRails(response, request)
	if !ok {
		return
	}
	generation, ok := clearGenerationQuery(response, request)
	// A write made for another account is refused before Account Scope and
	// the plugin.
	if !ok || !requireExpectedAccount(response, request, principal, queryExpectedAccount(request)) {
		return
	}
	if !handler.requireListedLibrary(response, request, request.PathValue("libraryId")) {
		return
	}
	var input resumeInputRequest
	if err := decodeJSONBody(response, request, &input); err != nil || input.PositionMS < 0 ||
		input.DurationMS < 0 || input.PositionMS > input.DurationMS {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The resume position is not valid.")
		return
	}
	if !handler.requireHomeRailScene(response, request) {
		return
	}
	_, err := handler.invokeHomeRails(response, request, principal, userdata.Request{Operation: userdata.OpPutResume,
		At: time.Now().UTC(), LibraryID: request.PathValue("libraryId"), SceneID: request.PathValue("sceneId"),
		PositionMS: input.PositionMS, DurationMS: input.DurationMS, ClearGeneration: generation})
	if errors.Is(err, storage.ErrSceneNotFound) {
		writeAPIError(response, request, http.StatusNotFound, "scene_not_found", "The scene was not found.")
		return
	}
	if err != nil {
		writeHomeRailError(response, request, err)
		return
	}
	response.WriteHeader(http.StatusNoContent)
}

func (handler *Handler) deleteSceneResume(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.requireOIDCHomeRails(response, request)
	if !ok {
		return
	}
	generation, ok := clearGenerationQuery(response, request)
	// A removal made for another account is refused before the plugin is invoked.
	if !ok || !requireExpectedAccount(response, request, principal, queryExpectedAccount(request)) {
		return
	}
	if !handler.requireListedLibrary(response, request, request.PathValue("libraryId")) {
		return
	}
	if _, err := handler.invokeHomeRails(response, request, principal, userdata.Request{Operation: userdata.OpDeleteResume,
		LibraryID: request.PathValue("libraryId"), SceneID: request.PathValue("sceneId"), ClearGeneration: generation}); err != nil {
		writeHomeRailError(response, request, err)
		return
	}
	response.WriteHeader(http.StatusNoContent)
}

func (handler *Handler) hideContinueItem(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.requireOIDCHomeRails(response, request)
	if !ok {
		return
	}
	generation, ok := clearGenerationQuery(response, request)
	if !ok || !requireExpectedAccount(response, request, principal, queryExpectedAccount(request)) {
		return
	}
	if !handler.requireListedLibrary(response, request, request.PathValue("libraryId")) {
		return
	}
	if _, err := handler.invokeHomeRails(response, request, principal, userdata.Request{Operation: userdata.OpHideContinue,
		LibraryID: request.PathValue("libraryId"), SceneID: request.PathValue("sceneId"), ClearGeneration: generation}); err != nil {
		writeHomeRailError(response, request, err)
		return
	}
	response.WriteHeader(http.StatusNoContent)
}

func (handler *Handler) putSceneFavorite(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.requireOIDCHomeRails(response, request)
	if !ok {
		return
	}
	generation, ok := clearGenerationQuery(response, request)
	// A write made for another account is refused before Account Scope and
	// the plugin.
	if !ok || !requireExpectedAccount(response, request, principal, queryExpectedAccount(request)) {
		return
	}
	if !handler.requireListedLibrary(response, request, request.PathValue("libraryId")) {
		return
	}
	if !handler.requireHomeRailScene(response, request) {
		return
	}
	_, err := handler.invokeHomeRails(response, request, principal, userdata.Request{Operation: userdata.OpPutFavorite,
		At: time.Now().UTC(), LibraryID: request.PathValue("libraryId"), SceneID: request.PathValue("sceneId"),
		ClearGeneration: generation})
	if errors.Is(err, storage.ErrSceneNotFound) {
		writeAPIError(response, request, http.StatusNotFound, "scene_not_found", "The scene was not found.")
		return
	}
	if err != nil {
		writeHomeRailError(response, request, err)
		return
	}
	response.WriteHeader(http.StatusNoContent)
}

func (handler *Handler) deleteSceneFavorite(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.requireOIDCHomeRails(response, request)
	if !ok {
		return
	}
	generation, ok := clearGenerationQuery(response, request)
	// A removal made for another account is refused before the plugin is invoked.
	if !ok || !requireExpectedAccount(response, request, principal, queryExpectedAccount(request)) {
		return
	}
	if !handler.requireListedLibrary(response, request, request.PathValue("libraryId")) {
		return
	}
	if _, err := handler.invokeHomeRails(response, request, principal, userdata.Request{Operation: userdata.OpDeleteFavorite,
		LibraryID: request.PathValue("libraryId"), SceneID: request.PathValue("sceneId"), ClearGeneration: generation}); err != nil {
		writeHomeRailError(response, request, err)
		return
	}
	response.WriteHeader(http.StatusNoContent)
}

func (handler *Handler) listContinuePage(response http.ResponseWriter, request *http.Request, libraryID string) {
	principal, ok := handler.requireOIDCHomeRails(response, request)
	if !ok {
		return
	}
	params, ok := handler.homeRailListParams(response, request, principal.Subject, libraryID, true)
	if !ok {
		return
	}
	params.Operation = userdata.OpListContinue
	page, err := handler.invokeHomeRails(response, request, principal, params)
	if errors.Is(err, userdata.ErrInvalid) {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The pagination parameters are not valid.")
		return
	}
	if err != nil {
		writeHomeRailError(response, request, err)
		return
	}
	// Finished items leave the answer only; the cursor below still follows the
	// provider's raw page so a fully filtered page keeps advancing.
	sceneIDs := make([]string, 0, len(page.Resume))
	// A newer finished position shadows an older unfinished alias on this page.
	for _, record := range page.Resume {
		sceneIDs = append(sceneIDs, record.SceneID)
	}
	scenes, err := handler.homeRailScenes(request, params.LibraryIDs, sceneIDs)
	if err != nil {
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "Catalog summaries could not be retrieved.")
		return
	}
	seen := make(map[string]bool)
	items := make([]continueItemResponse, 0, len(page.Resume))
	for _, record := range page.Resume {
		scene, ok := scenes[record.SceneID]
		if !ok || scene.LibraryID != record.LibraryID || seen[scene.ID] {
			continue
		}
		seen[scene.ID] = true
		if record.Finished() {
			continue
		}
		items = append(items, continueItemResponse{PositionMS: record.PositionMS, DurationMS: record.DurationMS,
			UpdatedAt: record.UpdatedAt, Scene: sceneListItem(scene)})
	}
	var nextCursor *string
	if page.HasMore && len(page.Resume) > 0 {
		last := page.Resume[len(page.Resume)-1]
		encoded := encodeCursor(continueCursor{UpdatedAt: last.UpdatedAt, ID: last.SceneID})
		nextCursor = &encoded
	}
	writeJSON(response, http.StatusOK, map[string]any{"items": items, "nextCursor": nextCursor})
}

func (handler *Handler) listFavoritesPage(response http.ResponseWriter, request *http.Request, libraryID string) {
	principal, ok := handler.requireOIDCHomeRails(response, request)
	if !ok {
		return
	}
	params, ok := handler.homeRailListParams(response, request, principal.Subject, libraryID, false)
	if !ok {
		return
	}
	params.Operation = userdata.OpListFavorites
	page, err := handler.invokeHomeRails(response, request, principal, params)
	if errors.Is(err, userdata.ErrInvalid) {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The pagination parameters are not valid.")
		return
	}
	if err != nil {
		writeHomeRailError(response, request, err)
		return
	}
	sceneIDs := make([]string, 0, len(page.Favorites))
	for _, record := range page.Favorites {
		sceneIDs = append(sceneIDs, record.SceneID)
	}
	scenes, err := handler.homeRailScenes(request, params.LibraryIDs, sceneIDs)
	if err != nil {
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "Catalog summaries could not be retrieved.")
		return
	}
	seen := make(map[string]bool)
	items := make([]favoriteItemResponse, 0, len(page.Favorites))
	for _, record := range page.Favorites {
		scene, ok := scenes[record.SceneID]
		if !ok || scene.LibraryID != record.LibraryID || seen[scene.ID] {
			continue
		}
		seen[scene.ID] = true
		items = append(items, favoriteItemResponse{CreatedAt: record.CreatedAt, Scene: sceneListItem(scene)})
	}
	var nextCursor *string
	if page.HasMore && len(page.Favorites) > 0 {
		last := page.Favorites[len(page.Favorites)-1]
		encoded := encodeCursor(favoriteCursor{CreatedAt: last.CreatedAt, ID: last.SceneID})
		nextCursor = &encoded
	}
	writeJSON(response, http.StatusOK, map[string]any{"items": items, "nextCursor": nextCursor})
}

func (handler *Handler) homeRailListParams(response http.ResponseWriter, request *http.Request, subject, libraryID string,
	continueRail bool) (userdata.Request, bool) {
	limit, err := parseCatalogLimit(request.URL.Query().Get("limit"))
	if err != nil {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The pagination parameters are not valid.")
		return userdata.Request{}, false
	}
	params := userdata.Request{Limit: limit}
	if encoded := strings.TrimSpace(request.URL.Query().Get("cursor")); encoded != "" {
		afterTime, afterID, cursorErr := decodeHomeRailCursor(encoded, continueRail)
		if cursorErr != nil {
			writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The pagination parameters are not valid.")
			return userdata.Request{}, false
		}
		params.After = &userdata.Cursor{Time: afterTime, SceneID: afterID}
	}
	scope, ok := handler.resolveAccountScope(response, request)
	if !ok {
		return userdata.Request{}, false
	}
	if libraryID != "" {
		if !scope.Contains(libraryID) {
			writeLibraryOperationError(response, request, storage.ErrLibraryNotFound, "retrieved")
			return userdata.Request{}, false
		}
		params.LibraryIDs = []string{libraryID}
		return params, true
	}
	params.LibraryIDs = scope.LibraryIDs()
	return params, true
}

// resolveAccountScope resolves the caller's Account Scope once for this
// request, writing the error response itself when it reports false.
func (handler *Handler) resolveAccountScope(response http.ResponseWriter, request *http.Request) (accountscope.Scope, bool) {
	scope, err := accountscope.Resolve(request.Context(), handler.libraries, handler.accountScope)
	if err != nil {
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "Libraries could not be listed.")
		return accountscope.Scope{}, false
	}
	return scope, true
}

// requireListedLibrary admits a person-scoped read or change of one library
// only when the caller can list it; any other library reads as missing.
func (handler *Handler) requireListedLibrary(response http.ResponseWriter, request *http.Request, libraryID string) bool {
	scope, ok := handler.resolveAccountScope(response, request)
	if !ok {
		return false
	}
	if !scope.Contains(libraryID) {
		writeLibraryOperationError(response, request, storage.ErrLibraryNotFound, "retrieved")
		return false
	}
	return true
}

func decodeHomeRailCursor(encoded string, continueRail bool) (time.Time, string, error) {
	if continueRail {
		var cursor continueCursor
		if err := decodeCursor(encoded, &cursor); err != nil || cursor.ID == "" || cursor.UpdatedAt.IsZero() {
			return time.Time{}, "", errors.New("invalid continue cursor")
		}
		return cursor.UpdatedAt, cursor.ID, nil
	}
	var cursor favoriteCursor
	if err := decodeCursor(encoded, &cursor); err != nil || cursor.ID == "" || cursor.CreatedAt.IsZero() {
		return time.Time{}, "", errors.New("invalid favorite cursor")
	}
	return cursor.CreatedAt, cursor.ID, nil
}

// accountActor is the extension actor subject and role every user-data
// resource is invoked with for principal: the issuer-qualified subject, and
// admin only when the principal holds the admin role.
func (handler *Handler) accountActor(principal Principal) (subject, role string) {
	issuer := principal.Issuer
	if issuer == "" {
		issuer = handler.authentication.OIDCIssuer
	}
	role = "user"
	for _, granted := range principal.Roles {
		if granted == "admin" {
			role = "admin"
		}
	}
	return extensions.ActorSubject(hasAccountIdentity(principal), issuer, principal.Subject), role
}

// Share only overlapping reads. Each caller still authorizes and filters
// its own response. No account data remains cached after the provider returns.
func (handler *Handler) entityFavoriteRead(ctx context.Context, subject, role, kind string) (userdata.Result, error) {
	key := subject + "\x00" + role + "\x00" + kind
	done := handler.favoriteReads.DoChan(key, func() (any, error) {
		// One reader navigating away must not cancel another reader's request.
		read, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		return handler.homeRails.Invoke(read, subject, role, userdata.Request{Operation: userdata.OpListEntityFavorites, Kind: kind})
	})
	return awaitSharedRead(ctx, done)
}

// awaitSharedRead waits for a read several requests may share, or for this request to end.
func awaitSharedRead(ctx context.Context, done <-chan singleflight.Result) (userdata.Result, error) {
	select {
	case <-ctx.Done():
		return userdata.Result{}, ctx.Err()
	case answer := <-done:
		return answer.Val.(userdata.Result), answer.Err
	}
}

// invokeHomeRails forwards one operation and reports the account's clear
// generations from the plugin's answer, success or refusal, in the
// Velvet-Clear-Generations header of the response being written.
func (handler *Handler) invokeHomeRails(response http.ResponseWriter, request *http.Request, principal Principal,
	command userdata.Request) (userdata.Result, error) {
	subject, role := handler.accountActor(principal)
	if command.Operation == userdata.OpListEntityFavorites {
		result, err := handler.entityFavoriteRead(request.Context(), subject, role, command.Kind)
		reportClearGenerations(response, result.ClearGenerations, err)
		return result, err
	}
	if !userdata.ReadsOnly(command.Operation) {
		// The plugin decides which changes count as watching. One that failed may still have been saved.
		defer handler.forgetWatchedRead(subject)
	}
	ids := []string{command.SceneID}
	switch command.Operation {
	case userdata.OpGetResume, userdata.OpDeleteResume, userdata.OpDeleteFavorite, userdata.OpHideContinue:
		if store, ok := handler.canonicalScenes.(interface {
			PersonalSceneIDs(context.Context, string, string) ([]string, error)
		}); ok {
			keys, err := store.PersonalSceneIDs(request.Context(), command.LibraryID, command.SceneID)
			if err != nil {
				return userdata.Result{}, err
			}
			ids = keys
		}
	}
	// Every request uses the same subject, library and clear generation. The
	// newest position wins even if it is finished. Never revive an older play.
	var result userdata.Result
	for i, id := range ids {
		command.SceneID = id
		next, err := handler.homeRails.Invoke(request.Context(), subject, role, command)
		reportClearGenerations(response, next.ClearGenerations, err)
		if err != nil {
			return next, err
		}
		if i == 0 || next.ResumeItem != nil && (result.ResumeItem == nil || next.ResumeItem.UpdatedAt.After(result.ResumeItem.UpdatedAt)) {
			result = next
		}
	}
	return result, nil
}

// userDataErrorAnswers are the code and message a user-data resource answers
// each catalog failure class with.
type userDataErrorAnswers struct {
	invalid                      string
	unavailableCode, unavailable string
	upgradeCode, upgrade         string
}

var (
	homeRailErrors = userDataErrorAnswers{invalid: "The user data request is not valid.",
		unavailableCode: "user_data_unavailable", unavailable: "User data is unavailable.",
		upgradeCode: "user_data_upgrade_required", upgrade: "The user-data plugin must be upgraded."}
	// A release-following failure names only release following, so clients
	// never mistake it for the account's storage becoming unavailable.
	releaseFollowingErrors = userDataErrorAnswers{invalid: "The release following request is invalid.",
		unavailableCode: "release_following_unavailable",
		unavailable:     "Release following could not be read or saved. Your storage choice is unchanged.",
		upgradeCode:     "release_following_unavailable", upgrade: "Update Velvet User Data in Plugins to use release following."}
)

// writeUserDataError maps a userdata catalog error the same way for every
// resource: a write refused for an earlier clear generation is 409
// user_data_erased, invalid is 400, anything else 503, upgrade required
// distinctly.
func writeUserDataError(response http.ResponseWriter, request *http.Request, err error, answers userDataErrorAnswers) {
	var cleared *userdata.ErrCleared
	var limit *userdata.ErrLimitReached
	switch {
	case errors.As(err, &cleared):
		writeUserDataErased(response, request, cleared)
	case errors.As(err, &limit):
		writeUserDataLimit(response, request, limit)
	case errors.Is(err, userdata.ErrInvalid):
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", answers.invalid)
	case errors.Is(err, userdata.ErrUpgradeRequired):
		writeAPIError(response, request, http.StatusServiceUnavailable, answers.upgradeCode, answers.upgrade)
	default:
		writeAPIError(response, request, http.StatusServiceUnavailable, answers.unavailableCode, answers.unavailable)
	}
}

func writeHomeRailError(response http.ResponseWriter, request *http.Request, err error) {
	writeUserDataError(response, request, err, homeRailErrors)
}

func (handler *Handler) requireHomeRailScene(response http.ResponseWriter, request *http.Request) bool {
	_, ok := handler.homeRailScene(response, request)
	return ok
}

func (handler *Handler) homeRailScene(response http.ResponseWriter, request *http.Request) (storage.CanonicalSceneGraph, bool) {
	graph, err := handler.canonicalScenes.GetCanonicalSceneGraph(request.Context(), request.PathValue("sceneId"))
	if errors.Is(err, storage.ErrSceneNotFound) || (err == nil && graph.Scene.LibraryID != request.PathValue("libraryId")) {
		writeAPIError(response, request, http.StatusNotFound, "scene_not_found", "The scene was not found.")
		return graph, false
	}
	if err != nil {
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "The scene could not be retrieved.")
		return graph, false
	}
	request.SetPathValue("sceneId", graph.Scene.ID)
	return graph, true
}

func (handler *Handler) homeRailScenes(request *http.Request, libraries, sceneIDs []string) (map[string]storage.Scene, error) {
	// Browse summaries preserve the existing rail response's metadata and previews.
	return handler.catalog.SceneSummaryMatches(request.Context(), sceneIDs, libraries)
}
