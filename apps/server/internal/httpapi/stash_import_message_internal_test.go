package httpapi

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/stashimport"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestALaterStashImportSaysItCannotAdd(t *testing.T) {
	for _, err := range []error{storage.ErrPortableCatalogPartlyPresent,
		fmt.Errorf("%w: %w: 1 conflict(s)", storage.ErrPortableCatalogConflict, storage.ErrPortableCatalogPartlyPresent)} {
		response := httptest.NewRecorder()
		writeStashImportError(response, httptest.NewRequest(http.MethodPost, "/", nil), fmt.Errorf("import: %w", err))
		if body := response.Body.String(); response.Code != http.StatusConflict || !strings.Contains(body, `"stash_already_imported"`) ||
			!strings.Contains(body, "Nothing was changed.") {
			t.Errorf("%v: %d %s", err, response.Code, body)
		}
	}
}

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
