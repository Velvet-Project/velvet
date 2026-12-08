package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAPIErrorGivesEvery429ARetryAfter(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/api/v1/libraries", nil)

	bare := httptest.NewRecorder()
	writeAPIError(bare, request, http.StatusTooManyRequests, "busy", "Busy.")
	if got := bare.Header().Get("Retry-After"); got != defaultRetryAfterSeconds {
		t.Fatalf("a 429 without its own delay: Retry-After %q", got)
	}

	own := httptest.NewRecorder()
	own.Header().Set("Retry-After", "42")
	writeAPIError(own, request, http.StatusTooManyRequests, "busy", "Busy.")
	if got := own.Header().Get("Retry-After"); got != "42" {
		t.Fatalf("a 429's own delay was replaced: %q", got)
	}

	other := httptest.NewRecorder()
	writeAPIError(other, request, http.StatusServiceUnavailable, "down", "Down.")
	if got := other.Header().Get("Retry-After"); got != "" {
		t.Fatalf("a 503 got a default Retry-After: %q", got)
	}
}
