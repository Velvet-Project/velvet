package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestExtensionUserRoutesUseDedicatedUserAuthorization(t *testing.T) {
	for _, testCase := range []struct {
		method, path, pattern string
	}{
		{http.MethodGet, "/api/v1/extensions/app.velvetproject.user-data/resources/profiles", "GET /api/v1/extensions/{extensionId}/resources/{resource}"},
		{http.MethodPut, "/api/v1/extensions/app.velvetproject.user-data/resources/profiles", "PUT /api/v1/extensions/{extensionId}/resources/{resource}"},
		{http.MethodPost, "/api/v1/extensions/app.velvetproject.user-data/routes/profile", "POST /api/v1/extensions/{extensionId}/routes/{route}"},
	} {
		entry, pattern := NewTestHandler(t, Dependencies{}).newRouting().match(
			httptest.NewRequest(testCase.method, testCase.path, nil))
		command, protected := entry.access.command()
		if pattern != testCase.pattern || !protected || command != CommandUseExtension {
			t.Fatalf("%s %s used %q instead of extension user authorization", testCase.method, testCase.path, command)
		}
	}
}

func TestSourceDirectoryBrowserRequiresAdministrativeAuthorization(t *testing.T) {
	entry, _ := NewTestHandler(t, Dependencies{}).newRouting().match(
		httptest.NewRequest(http.MethodGet, "/api/v1/system/source-directories", nil))
	command, protected := entry.access.command()
	if !protected || command != CommandAdmin {
		t.Fatalf("source directory browser used %q instead of administrative authorization", command)
	}
}
