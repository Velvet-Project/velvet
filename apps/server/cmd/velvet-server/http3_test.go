package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHTTP3AdvertisesItsUDPPort(t *testing.T) {
	t.Parallel()
	handler := advertiseHTTP3(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), 8443)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/", nil))
	if got := recorder.Header().Get("Alt-Svc"); got != `h3=":8443"; ma=2592000` {
		t.Fatalf("Alt-Svc = %q", got)
	}
}
