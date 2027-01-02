package httpapi

import (
	"errors"
	"net/http"
	"time"
	"unicode/utf8"

	"github.com/Velvet-Project/velvet-server/internal/releases"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

type releaseFollowingInput struct {
	Operation string `json:"operation"`
	Follow    *struct {
		LibraryID     string `json:"libraryId"`
		PerformerID   string `json:"performerId"`
		SourceActorID string `json:"sourceActorId"`
	} `json:"follow,omitempty"`
	FollowID   string `json:"followId,omitempty"`
	ExternalID string `json:"externalId,omitempty"`
	State      string `json:"state,omitempty"`
}

// Release following is its own user-data resource: the catalog gates it on
// its declared contract, so the Home Rails availability check (and the
// legacy Home Rails handoff gate behind it) does not apply here.
func (h *Handler) releaseReady(w http.ResponseWriter, r *http.Request) bool {
	if h.releases != nil {
		return true
	}
	writeAPIError(w, r, 503, "release_source_unavailable", "Release following is unavailable.")
	return false
}
func (h *Handler) getReleaseFollowing(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.requireAccountPrincipal(w, r)
	if !ok || !h.releaseReady(w, r) {
		return
	}
	scope, ok := h.resolveAccountScope(w, r)
	if !ok {
		return
	}
	v, err := h.invokeReleaseFollowing(w, r, principal, releases.Command{Operation: "get"})
	if err != nil {
		writeReleaseFollowingError(w, r, err)
		return
	}
	// Follows outside the caller's Account Scope, and their releases, are
	// filtered from the answer; the plugin request is unchanged.
	if v, err = scope.ReleaseFollowing(r.Context(), v); err != nil {
		writeAPIError(w, r, http.StatusInternalServerError, "internal_error", "Release following could not be read.")
		return
	}
	libraries := make(map[string]string, len(v.Follows))
	for _, follow := range v.Follows {
		libraries[follow.ID] = follow.LibraryID
	}
	for index := range v.Items {
		item := &v.Items[index]
		item.SceneID = ""
		seen := map[string]bool{}
		for _, followID := range item.FollowIDs {
			libraryID := libraries[followID]
			if seen[libraryID] {
				continue
			}
			seen[libraryID] = true
			id, err := h.canonicalScenes.ResolveExternalAliasInLibrary(r.Context(), libraryID, "javdb", item.ExternalID)
			if err != nil {
				continue
			}
			if item.SceneID != "" {
				item.SceneID = ""
				break
			}
			item.SceneID = id
		}
	}
	w.Header().Set("Cache-Control", "private, no-store")
	writeJSON(w, 200, v)
}
func (h *Handler) putReleaseFollowing(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.requireAccountPrincipal(w, r)
	if !ok || !h.releaseReady(w, r) {
		return
	}
	var input releaseFollowingInput
	if !decodeAccountCollectionBody(w, r, &input) {
		return
	}
	c := releases.Command{Operation: input.Operation, At: time.Now().UTC(), FollowID: input.FollowID, ExternalID: input.ExternalID, State: input.State}
	if input.Operation == "get" {
		writeAPIError(w, r, 400, "invalid_request", "Use GET to read release following.")
		return
	}
	// follow, unfollow and state are checked writes and carry the
	// release_following generation; erase is a clear and takes none (a
	// well-formed one is ignored). Both come before Account Scope.
	if input.Operation == "follow" || input.Operation == "unfollow" || input.Operation == "state" {
		if c.ClearGeneration, ok = clearGenerationQuery(w, r); !ok {
			return
		}
	} else if !optionalClearGenerationQuery(w, r) {
		return
	}
	// A change made for another account is refused before Account Scope and
	// the plugin.
	if !requireExpectedAccount(w, r, principal, queryExpectedAccount(r)) {
		return
	}
	if input.Follow != nil {
		f := input.Follow
		// A performer outside the caller's Account Scope reads exactly as a
		// missing one, before the plugin is invoked. The refusal
		// is Core's own not-found answer and is not audited.
		scope, ok := h.resolveAccountScope(w, r)
		if !ok {
			return
		}
		if err := scope.Entity(r.Context(), f.LibraryID, f.PerformerID); err != nil {
			writeAccountScopeChangeError(w, r, err)
			return
		}
		performer, err := h.catalogEntities.GetCatalogEntity(r.Context(), f.PerformerID)
		if err != nil {
			writeCatalogEntityLookupError(w, r, err)
			return
		}
		if performer.LibraryID != f.LibraryID || performer.Kind != storage.CatalogEntityPerformer {
			writeAPIError(w, r, 400, "invalid_performer", "Choose a performer in this library.")
			return
		}
		name := performer.Name
		for len(name) > 200 || !utf8.ValidString(name) {
			name = name[:len(name)-1]
		}
		c.Follow = &releases.Follow{ID: performer.ID, LibraryID: f.LibraryID, PerformerID: performer.ID, Name: name, SourceActorID: f.SourceActorID}
	}
	if !releases.ValidCommand(c) {
		writeAPIError(w, r, 400, "invalid_request", "The release following request is invalid.")
		return
	}
	if _, err := h.invokeReleaseFollowing(w, r, principal, c); err != nil {
		writeReleaseFollowingError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// invokeReleaseFollowing forwards one command and reports the account's clear
// generations from the answer, success or refusal, in the response header.
func (h *Handler) invokeReleaseFollowing(w http.ResponseWriter, r *http.Request, p Principal, c releases.Command) (releases.Snapshot, error) {
	subject, role := h.accountActor(p)
	snapshot, err := h.releases.Invoke(r.Context(), subject, role, c)
	reportClearGenerations(w, snapshot.ClearGenerations, err)
	return snapshot, err
}
func (h *Handler) getPerformerReleases(w http.ResponseWriter, r *http.Request) {
	if !h.releaseReady(w, r) {
		return
	}
	actorID := r.PathValue("actorId")
	if !releases.PageID.MatchString(actorID) {
		writeAPIError(w, r, 400, "invalid_source_identity", "Use an explicit JavDB actor ID.")
		return
	}
	v, err := h.releases.Fetch(r.Context(), actorID)
	if err != nil {
		if errors.Is(err, releases.ErrUnavailable) {
			writeAPIError(w, r, 503, "release_source_unavailable", "Release discovery is unavailable.")
		} else {
			writeAPIError(w, r, 503, "release_source_unavailable", "The release source could not be read.")
		}
		return
	}
	type entry struct {
		releases.Entry
		SceneID string `json:"sceneId,omitempty"`
	}
	items := []entry{}
	for _, value := range v.Items {
		id, _ := h.canonicalScenes.ResolveExternalAlias(r.Context(), "javdb", value.ExternalID)
		items = append(items, entry{value, id})
	}
	w.Header().Set("Cache-Control", "private, no-store")
	writeJSON(w, 200, map[string]any{"outcome": v.Outcome, "items": items, "failure": v.Failure})
}

func writeReleaseFollowingError(w http.ResponseWriter, r *http.Request, err error) {
	writeUserDataError(w, r, err, releaseFollowingErrors)
}

// writeCatalogEntityLookupError answers an entity read that failed after
// Account Scope admitted it: a concurrent removal reads as missing.
func writeCatalogEntityLookupError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, storage.ErrCatalogEntityNotFound) {
		writeAccountScopeChangeError(w, r, err)
		return
	}
	writeAPIError(w, r, http.StatusInternalServerError, "internal_error", "The performer could not be retrieved.")
}
