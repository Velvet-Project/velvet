package httpapi

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/stashimport"
)

func TestStashVersionRefusalNamesBothSides(t *testing.T) {
	accepted := "v0.31.1, v0.32.0 or v0.32.1"
	for _, test := range []struct {
		err         error
		has, hasNot string
	}{
		{&stashimport.UnsupportedVersionError{Found: "v0.33.0"}, "This Stash is v0.33.0.", ""},
		{&stashimport.UnsupportedVersionError{Found: ""}, accepted, "This Stash is"},
		{&stashimport.UnsupportedVersionError{Found: "<b>v1</b>"}, accepted, "<b>"},
		{fmt.Errorf("%w: not a ZIP", stashimport.ErrInvalidExport), "could not read this Stash export", "This Stash is"},
	} {
		response := httptest.NewRecorder()
		writeStashImportError(response, httptest.NewRequest(http.MethodPost, "/", nil), errors.Join(test.err))
		body := response.Body.String()
		if response.Code != http.StatusBadRequest || !strings.Contains(body, "unsupported_stash_version") || !strings.Contains(body, accepted) ||
			!strings.Contains(body, test.has) || test.hasNot != "" && strings.Contains(body, test.hasNot) {
			t.Errorf("%v: %d %s", test.err, response.Code, body)
		}
	}
}
