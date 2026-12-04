package httpapi

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
)

type listedExtensions struct {
	ExtensionStore
	ids []string
}

func (store listedExtensions) List(context.Context) ([]extensions.Installation, error) {
	items := []extensions.Installation{}
	for _, id := range store.ids {
		items = append(items, extensions.Installation{Manifest: extensions.Manifest{ID: id}})
	}
	return items, nil
}

func TestALegacyPluginIDInAPathNamesTheMovedPlugin(t *testing.T) {
	for _, test := range []struct {
		installed []string
		path      string
		want      string
	}{
		{[]string{"app.velvetproject.user-data"}, "app.velvet.user-data", "app.velvetproject.user-data"},
		// An installation that kept its legacy ID stays reachable by it.
		{[]string{"app.velvet.user-data", "app.velvetproject.user-data"}, "app.velvet.user-data", "app.velvet.user-data"},
		{nil, "app.velvetproject.user-data", "app.velvetproject.user-data"},
		{nil, "org.example.player", "org.example.player"},
	} {
		handler := &Handler{extensions: listedExtensions{ids: test.installed}}
		request := httptest.NewRequest("GET", "/", nil)
		request.SetPathValue("extensionId", test.path)
		if got := handler.extensionPathID(request); got != test.want {
			t.Fatalf("%s with %v: %s, want %s", test.path, test.installed, got, test.want)
		}
	}
	if got := legacyAwareID(" app.velvet.metadata.tmdb "); got != "app.velvetproject.metadata.tmdb" {
		t.Fatalf("query plugin ID: %s", got)
	}
}
