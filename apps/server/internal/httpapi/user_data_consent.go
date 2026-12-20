package httpapi

import (
	"context"
	"net/http"

	"github.com/Velvet-Project/velvet-server/internal/userdata"
)

type consentStore interface {
	UserDataConsent(context.Context, string, *bool) (bool, error)
}

// Public capability discovery never grants server storage to an older client.
// The account-specific response is private and cannot be shared by a proxy.
func (h *Handler) publicUserDataCapabilities(ctx context.Context) map[string]any {
	caps := h.userDataCapabilities(ctx)
	if _, ok := h.extensions.(consentStore); ok {
		return map[string]any{"enabled": caps["enabled"], "available": false, "consentRequired": true, "syncOffered": caps["available"]}
	}
	return caps
}

func (h *Handler) userDataConsent(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	principal, ok := h.requireAccountPrincipal(w, r)
	if !ok {
		return
	}
	if !isAccountSession(principal) {
		writeAPIError(w, r, http.StatusForbidden, "command_forbidden", "Sign in to manage sync.")
		return
	}
	store, ok := h.extensions.(consentStore)
	if !ok || !h.userDataAvailable(r.Context()) {
		writeHomeRailError(w, r, userdata.ErrUnavailable)
		return
	}
	var input struct {
		Enabled         *bool  `json:"enabled"`
		ExpectedAccount string `json:"expectedAccount"`
		Erase           bool   `json:"erase"`
	}
	if r.Method == http.MethodPut {
		if decodeJSONBody(w, r, &input) != nil {
			return
		}
		if input.Enabled == nil || (input.Erase && *input.Enabled) {
			writeAPIError(w, r, 400, "invalid_request", "Choose whether to sync this account.")
			return
		}
		if !requireExpectedAccount(w, r, principal, &input.ExpectedAccount) {
			return
		}
	}
	subject, _ := h.accountActor(principal)
	enabled, err := store.UserDataConsent(r.Context(), subject, input.Enabled)
	if err != nil {
		writeHomeRailError(w, r, userdata.ErrUnavailable)
		return
	}
	if input.Erase {
		if _, ok := h.invokeAccountCollection(w, r, principal, userdata.Request{Operation: userdata.OpEraseAll}); !ok {
			return
		}
	}
	caps := map[string]any{"available": false, "enabled": true}
	if enabled {
		caps = h.userDataCapabilities(r.Context())
	}
	writeJSON(w, http.StatusOK, map[string]any{"enabled": enabled, "accountPin": principalAccount(principal), "capabilities": caps})
}
