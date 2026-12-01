package extensions

import (
	"context"
	"testing"
)

func TestManifestTitleLanguage(t *testing.T) {
	for _, tag := range []string{"", "en", "pt-BR", "zh-Hant"} {
		manifest := metadataFixtureManifest()
		manifest.TitleLanguage = tag
		if err := ValidateManifest(manifest); err != nil {
			t.Fatalf("title language %q refused: %v", tag, err)
		}
	}
	for _, tag := range []string{"und", "EN", "en_US", "english", "en-us"} {
		manifest := metadataFixtureManifest()
		manifest.TitleLanguage = tag
		if err := ValidateManifest(manifest); err == nil {
			t.Fatalf("title language %q accepted", tag)
		}
	}
	manifest := metadataFixtureManifest()
	manifest.TitleLanguage = "en"
	manifest.Resources, manifest.ResourceContracts = []string{"other"}, nil
	if err := ValidateManifest(manifest); err == nil {
		t.Fatal("title language accepted without the metadata provider resource")
	}
}

func TestMetadataProviderPluginReportsTitleLanguage(t *testing.T) {
	manifest := metadataFixtureManifest()
	manifest.TitleLanguage = "en"
	fixture := newMetadataFixture(t, manifest, []Permission{PermissionHTTPFetch})
	plugin, err := fixture.registry.MetadataProviderPlugin(context.Background(), metadataFixtureID)
	if err != nil || plugin.TitleLanguage != "en" {
		t.Fatalf("plugin = %#v, %v", plugin, err)
	}
}
