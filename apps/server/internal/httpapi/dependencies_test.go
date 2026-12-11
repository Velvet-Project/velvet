package httpapi_test

import (
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/httpapi"
)

// optionalDependencies are the only nilable bundle fields a server may start
// without. Every other interface, pointer, or function field is required.
var optionalDependencies = map[string]bool{
	"Administrator":        true,
	"Recommendations":      true,
	"OfflineAuthorization": true,
	"OfflineGrants":        true,
	"DeviceDownloads":      true,
	"Releases":             true, "Subtitles": true, "LocalMetadata": true, "Extensions": true, "HomeRails": true, "MetadataInterest": true, "PlaybackCancellation": true, "PluginSetup": true, "Streaming": true, "PlaybackDemand": true, "HardwareStall": true, "GPUQuarantine": true,
	"DeviceCredentials": true, "OIDCLogoutTokens": true, "MediaRuntime": true,
	"ProblemReports": true, "ServerErrors": true, "ScrubberPriority": true, "ServerIdentity": true,
}

func TestNewRejectsABundleMissingAnyRequiredDependency(t *testing.T) {
	complete := httpapi.CompleteTestDependencies(t, httpapi.Dependencies{})
	if _, err := httpapi.New(complete); err != nil {
		t.Fatalf("complete bundle rejected: %v", err)
	}
	bundle := reflect.TypeOf(complete)
	required := 0
	for index := range bundle.NumField() {
		field := bundle.Field(index)
		switch field.Type.Kind() {
		case reflect.Interface, reflect.Pointer, reflect.Func:
		default:
			continue
		}
		if optionalDependencies[field.Name] {
			continue
		}
		required++
		t.Run(field.Name, func(t *testing.T) {
			deps := complete
			reflect.ValueOf(&deps).Elem().Field(index).SetZero()
			handler, err := httpapi.New(deps)
			if !errors.Is(err, httpapi.ErrInvalidDependencies) || handler != nil ||
				!strings.Contains(err.Error(), field.Name) {
				t.Fatalf("New without %s = %v, %v", field.Name, handler, err)
			}
		})
	}
	if required == 0 {
		t.Fatal("no required dependencies were checked")
	}
}

func TestNewRejectsAnUnsafeExternalPlaybackOrigin(t *testing.T) {
	for _, origin := range []string{"http://velvet.example", "https://user@velvet.example", "https://velvet.example/path"} {
		deps := httpapi.CompleteTestDependencies(t, httpapi.Dependencies{
			ExternalPlayback: httpapi.ExternalPlaybackOptions{PublicOrigin: origin},
		})
		if _, err := httpapi.New(deps); !errors.Is(err, httpapi.ErrInvalidDependencies) {
			t.Fatalf("origin %q accepted: %v", origin, err)
		}
	}
}

func TestServerWithoutAnExtensionHostAnswersExtensionsUnavailable(t *testing.T) {
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Audit: acceptingAuditStore{},
		Identity: identityResolverStub{principal: httpapi.Principal{
			Kind: httpapi.PrincipalOIDCUser, Subject: "admin", Roles: []string{"admin"},
		}},
	})
	routes := handler.Routes()
	for _, operation := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/extensions"},
		{http.MethodPost, "/api/v1/extensions/app.velvetproject.fixture/enable"},
		{http.MethodGet, "/api/v1/extensions/app.velvetproject.fixture/routes/status"},
	} {
		body := performJSONRequest(t, routes, operation.method, operation.path, nil, http.StatusServiceUnavailable)
		if apiErrorCode(body) != "extensions_unavailable" {
			t.Fatalf("%s %s = %#v", operation.method, operation.path, body)
		}
	}
	info := performJSONRequest(t, routes, http.MethodGet, "/api/v1/system/info", nil, http.StatusOK)
	if extensions := info["extensions"].(map[string]any); extensions["configured"] != false {
		t.Fatalf("system info advertises an absent extension host: %#v", extensions)
	}
	targets := performJSONRequest(t, routes, http.MethodGet, "/api/v1/playback-targets", nil, http.StatusOK)
	if items := targets["items"].([]any); len(items) != 0 {
		t.Fatalf("playback targets without an extension host: %#v", targets)
	}
}
