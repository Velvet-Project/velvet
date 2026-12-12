package storage_test

import (
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// TestMetadataProviderCapabilitiesDeclareEachProviderQuirk pins the one
// capability declaration the run's provider steps and storage's provider
// quirks read.
func TestMetadataProviderCapabilitiesDeclareEachProviderQuirk(t *testing.T) {
	t.Parallel()
	plugin := storage.MetadataProviderAdapterPlugin
	stashBox := storage.MetadataProviderCapabilities{SceneMatchHints: true, GalleryImport: true,
		RefreshBackfill: true, SceneDiscovery: true, GalleryBackfill: true, RecordPages: true,
		PortraitArtwork: true}
	tmdb := storage.MetadataProviderCapabilities{GeneralContentOnly: true, SceneDiscovery: true, GalleryImport: true, PortraitArtwork: true,
		RequiredAttribution: "This product uses the TMDB API but is not endorsed or certified by TMDB."}
	timestampTrade := storage.MetadataProviderCapabilities{SceneOnly: true, LinkedSceneEnrolment: true}
	for name, test := range map[string]struct {
		adapter, pluginID string
		want              storage.MetadataProviderCapabilities
	}{
		"custom json": {adapter: storage.MetadataProviderAdapterCustomJSON},
		"marker feed": {adapter: storage.MetadataProviderAdapterMarkerFeed},
		"performer gallery": {adapter: storage.MetadataProviderAdapterPerformerGallery,
			want: storage.MetadataProviderCapabilities{GalleryImport: true, RefreshBackfill: true,
				GalleryBackfill: true, PhotoSetGalleries: true}},
		"other plugin":           {adapter: plugin, pluginID: "app.velvetproject.metadata.fixture"},
		"stash-box plugin":       {adapter: plugin, pluginID: storage.MetadataStashBoxPluginID, want: stashBox},
		"tmdb plugin":            {adapter: plugin, pluginID: storage.MetadataTMDBPluginID, want: tmdb},
		"theporndb plugin":       {adapter: plugin, pluginID: storage.MetadataThePornDBPluginID},
		"timestamp.trade plugin": {adapter: plugin, pluginID: storage.MetadataTimestampTradePluginID, want: timestampTrade},
		"omdb plugin": {adapter: plugin, pluginID: storage.MetadataOMDbPluginID,
			want: storage.MetadataProviderCapabilities{GeneralContentOnly: true,
				RequiredAttribution: "Metadata provided by OMDb (https://www.omdbapi.com/)."}},
		"javdb plugin": {adapter: plugin, pluginID: storage.MetadataJavDBPluginID,
			want: storage.MetadataProviderCapabilities{SceneOnly: true, GalleryImport: true, SceneInterest: true,
				DistinctIdentity: true}},
		"babepedia plugin": {adapter: plugin, pluginID: storage.MetadataBabepediaPluginID,
			want: storage.MetadataProviderCapabilities{GalleryImport: true, WebsiteGalleries: true,
				GalleryBackfill: true, PhotoAlbums: true}},
		"boobpedia plugin": {adapter: plugin, pluginID: storage.MetadataBoobpediaPluginID,
			want: storage.MetadataProviderCapabilities{GalleryImport: true, WebsiteGalleries: true,
				GalleryBackfill: true}},
		// A retired built-in adapter has the capabilities of the plugin that
		// replaced it.
		"retired stash_box adapter":       {adapter: storage.MetadataProviderAdapterStashBox, want: stashBox},
		"retired tmdb adapter":            {adapter: storage.MetadataProviderAdapterTMDB, want: tmdb},
		"retired timestamp_trade adapter": {adapter: "timestamp_trade", want: timestampTrade},
		"retired tpdb_markers adapter":    {adapter: "tpdb_markers"},
		// A plugin ID only counts when the plugin adapter runs it.
		"javdb id on a built-in adapter": {adapter: storage.MetadataProviderAdapterCustomJSON, pluginID: storage.MetadataJavDBPluginID},
	} {
		provider := storage.MetadataProvider{Adapter: test.adapter, PluginID: test.pluginID, Name: "Fixture"}
		got := provider.Capabilities()
		if got != test.want {
			t.Errorf("%s: capabilities %+v, want %+v", name, got, test.want)
		}
		if provider.ImportsProviderGalleries() != got.GalleryImport || provider.IsWebsitePlugin() != got.WebsiteGalleries {
			t.Errorf("%s: gallery helpers disagree with the declaration", name)
		}
		wantAttribution := got.RequiredAttribution
		if wantAttribution == "" {
			wantAttribution = "Metadata supplied by Fixture."
		}
		if provider.Attribution() != wantAttribution {
			t.Errorf("%s: attribution %q, want %q", name, provider.Attribution(), wantAttribution)
		}
	}
}
