package httpapi

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/userdata"
)

// watchedReadTimeout is short: a client falls back to a list with fewer scenes left out.
const watchedReadTimeout = 1500 * time.Millisecond

// leaveOutWatched reads watched=hide: the scenes the caller has watched stay out of this one list. The
// marks come from the caller's own plugin data, go into the query and are gone with the request. The
// answer is personal, so nothing may store it. It writes the error response and returns false when the
// list cannot leave them out; a list that still shows them would be a wrong answer.
func (handler *Handler) leaveOutWatched(response http.ResponseWriter, request *http.Request, values url.Values,
	params *storage.ListScenesPageParams) bool {
	if !values.Has("watched") {
		return true
	}
	if len(values["watched"]) != 1 || values.Get("watched") != "hide" || len(params.SceneIDs) > 0 {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The scene filters are not valid.")
		return false
	}
	response.Header().Set("Cache-Control", "private, no-store")
	principal, ok := handler.requireOIDCHomeRails(response, request)
	if !ok {
		return false
	}
	if !handler.keepsPersonalValuesPrivate() {
		writeAPIError(response, request, http.StatusServiceUnavailable, "user_data_unavailable",
			"Watched scenes cannot be left out over this database connection.")
		return false
	}
	subject, role := handler.accountActor(principal)
	result, err := handler.watchedRead(request.Context(), subject, role)
	reportClearGenerations(response, result.ClearGenerations, err)
	if err != nil {
		writeHomeRailError(response, request, err)
		return false
	}
	params.WatchedSceneIDs = result.Watched
	return true
}

// getSceneWatched answers whether one scene is marked, under any ID it has had, so that a mark can be taken
// back long after its history entry is gone.
func (handler *Handler) getSceneWatched(response http.ResponseWriter, request *http.Request) {
	response.Header().Set("Cache-Control", "private, no-store")
	principal, ok := handler.requireOIDCHomeRails(response, request)
	if !ok {
		return
	}
	if !isSceneUUID(request.PathValue("sceneId")) {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The scene ID is not valid.")
		return
	}
	ids, ok := handler.everyIDOf(response, request)
	if !ok {
		return
	}
	subject, role := handler.accountActor(principal)
	result, err := handler.watchedRead(request.Context(), subject, role)
	reportClearGenerations(response, result.ClearGenerations, err)
	if err != nil {
		writeHomeRailError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, map[string]bool{
		"watched": slices.ContainsFunc(ids, func(id string) bool { return slices.Contains(result.Watched, id) })})
}

// watchedRead shares only overlapping reads, as entityFavoriteRead does: Home asks for several lists at
// once. No mark remains here after the plugin has answered.
func (handler *Handler) watchedRead(ctx context.Context, subject, role string) (userdata.Result, error) {
	ctx, cancel := context.WithTimeout(ctx, watchedReadTimeout)
	defer cancel()
	return awaitSharedRead(ctx, handler.watchedReads.DoChan(watchedReadKey(subject, role), func() (any, error) {
		// A list stops waiting, but the read goes on to the plugin's own limit. Ending it ends the plugin's
		// process, and a version that is still being compiled for its first call would never get further.
		return handler.homeRails.Invoke(context.WithoutCancel(ctx), subject, role, userdata.Request{Operation: userdata.OpListWatched})
	}))
}

func watchedReadKey(subject, role string) string { return subject + "\x00" + role }

// forgetWatchedRead keeps later lists from joining a read that began before the account's data changed.
// The person may be signed in elsewhere with another role.
func (handler *Handler) forgetWatchedRead(subject string) {
	for _, role := range []string{"user", "admin"} {
		handler.watchedReads.Forget(watchedReadKey(subject, role))
	}
}

// keepsPersonalValuesPrivate reports whether the catalog database takes a caller's marks beside a
// statement. One that would write them into its text may not get them.
func (handler *Handler) keepsPersonalValuesPrivate() bool {
	store, ok := handler.canonicalScenes.(interface{ KeepsValuesOutOfStatements() bool })
	return ok && store.KeepsValuesOutOfStatements()
}
