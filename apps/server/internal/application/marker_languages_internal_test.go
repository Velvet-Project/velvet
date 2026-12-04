package application

import (
	"context"
	"reflect"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
)

type languageBackfillStub struct{ got map[string]string }

func (stub *languageBackfillStub) BackfillMarkerTitleLanguages(_ context.Context, languages map[string]string) (int64, error) {
	stub.got = languages
	return 0, nil
}

type installedPluginsStub []extensions.Installation

func (stub installedPluginsStub) List(context.Context) ([]extensions.Installation, error) {
	return stub, nil
}

func TestMarkerTitleLanguagesComeFromInstalledManifests(t *testing.T) {
	database := &languageBackfillStub{}
	backfillMarkerTitleLanguages(context.Background(), database, installedPluginsStub{
		{Manifest: extensions.Manifest{ID: "app.velvetproject.metadata.timestamp-trade", TitleLanguage: "en"}},
		{Manifest: extensions.Manifest{ID: "app.velvetproject.metadata.other"}},
	})
	if want := map[string]string{"app.velvetproject.metadata.timestamp-trade": "en"}; !reflect.DeepEqual(database.got, want) {
		t.Fatalf("languages = %#v", database.got)
	}
	database.got = nil
	backfillMarkerTitleLanguages(context.Background(), database, installedPluginsStub{})
	if database.got != nil {
		t.Fatal("backfill ran with no declared languages")
	}
}
