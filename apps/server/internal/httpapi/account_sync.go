package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"regexp"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/userdata"
)

// accountSyncRequest is a synchronization request as a client sends it: the
// provider's command, plus the account the client made it for. Only the
// command is forwarded.
type accountSyncRequest struct {
	userdata.SyncCommand
	ExpectedAccount json.RawMessage `json:"expectedAccount"`
	// ClearGeneration is required on a mutation: the generation of its
	// target's category. A read takes none.
	ClearGeneration json.RawMessage `json:"clearGeneration"`
}

// bodyExpectedAccount reads an expectedAccount body field: nil when absent, and
// a pointer to the given string otherwise. A present null or non-string is not
// absent; it is reported as invalid (ok false).
func bodyExpectedAccount(raw json.RawMessage) (*string, bool) {
	if raw == nil {
		return nil, true
	}
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return nil, false
	}
	return &value, true
}

var expectedAccountPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)

// principalAccount names a principal's account as the web client does: the hex
// SHA-256 of its account subject, "oidc" NUL issuer NUL subject for an OIDC
// user and "device" NUL id for a device token. The identity is taken exactly as
// it is, byte for byte: two subjects that differ only in spaces are two accounts.
// A user device names its owner's account.
func principalAccount(principal Principal) string {
	subject := "device\x00" + principal.Subject
	if hasAccountIdentity(principal) {
		subject = "oidc\x00" + principal.Issuer + "\x00" + principal.Subject
	}
	sum := sha256.Sum256([]byte(subject))
	return hex.EncodeToString(sum[:])
}

// requireExpectedAccount refuses a settings read or write made for another
// account than the authenticated principal: a session shared between tabs can
// switch account before every tab notices. It is a scope check before the
// provider is invoked; nothing is read, written or kept. An absent
// expectedAccount keeps the previous behavior; a present one, even empty, must
// name an account.
func requireExpectedAccount(response http.ResponseWriter, request *http.Request, principal Principal, given *string) bool {
	if given == nil {
		return true
	}
	expected := *given
	if !expectedAccountPattern.MatchString(expected) {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The expected account is not valid.")
		return false
	}
	if expected != principalAccount(principal) {
		writeAPIError(response, request, http.StatusConflict, "account_mismatch", "The request was made for another account than the signed-in one.")
		return false
	}
	return true
}

func (handler *Handler) readAccountSyncResource(response http.ResponseWriter, request *http.Request) {
	handler.accountSync(response, request, false)
}
func (handler *Handler) applyAccountSyncMutation(response http.ResponseWriter, request *http.Request) {
	handler.accountSync(response, request, true)
}
func (handler *Handler) accountSync(response http.ResponseWriter, request *http.Request, mutation bool) {
	principal, ok := handler.requireOIDCHomeRails(response, request)
	if !ok {
		return
	}
	var body accountSyncRequest
	if !decodeAccountCollectionBody(response, request, &body) {
		return
	}
	generation, valid := bodyClearGeneration(body.ClearGeneration)
	switch {
	case !mutation && body.ClearGeneration != nil:
		writeAPIError(response, request, http.StatusBadRequest, "invalid_sync_request", "The account synchronization request is invalid.")
		return
	case mutation && body.ClearGeneration == nil:
		writeClearGenerationRequired(response, request)
		return
	case !valid:
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The clear generation is not valid.")
		return
	}
	expected, valid := bodyExpectedAccount(body.ExpectedAccount)
	if !valid {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The expected account is not valid.")
		return
	}
	if !requireExpectedAccount(response, request, principal, expected) {
		return
	}
	input := body.SyncCommand
	if !userdata.ValidSyncRequest(&input, mutation) {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_sync_request", "The account synchronization request is invalid.")
		return
	}
	operation := userdata.OpSyncGet
	if mutation {
		operation = userdata.OpSyncApply
	}
	result, ok := handler.invokeAccountCollection(response, request, principal, userdata.Request{Operation: operation,
		At: time.Now().UTC(), Sync: &input, ClearGeneration: generation})
	if !ok {
		return
	}
	if result.Sync == nil || !result.ClearGenerations.Valid() {
		writeAPIError(response, request, http.StatusServiceUnavailable, "user_data_unavailable", "The user-data provider returned no synchronization result.")
		return
	}
	response.Header().Set("Cache-Control", "private, no-store")
	writeJSON(response, http.StatusOK, accountSyncResult{SyncResult: *result.Sync,
		ClearGenerations: orderedGenerations(result.ClearGenerations)})
}

// accountSyncResult is the provider's sync answer with the account's clear
// generations after it, for a read, an applied receipt and a conflict alike.
type accountSyncResult struct {
	userdata.SyncResult
	ClearGenerations orderedGenerations `json:"clearGenerations"`
}
