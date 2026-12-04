package storage

import "testing"

// TestProviderGalleryContentRoleCharacterization pins which provider
// galleries are library photo sets rather than entity artwork.
// The role is a pure function of the provider and the gallery identity, so
// no database is involved.
func TestProviderGalleryContentRoleCharacterization(t *testing.T) {
	t.Parallel()
	plugin := func(pluginID string) MetadataProvider {
		return MetadataProvider{Adapter: MetadataProviderAdapterPlugin, PluginID: pluginID}
	}
	for name, test := range map[string]struct {
		provider   MetadataProvider
		externalID string
		want       string
	}{
		"performer_gallery feed": {MetadataProvider{Adapter: MetadataProviderAdapterPerformerGallery}, "feed-1",
			GalleryContentPhotoSet},
		"babepedia album":         {plugin(MetadataBabepediaPluginID), "babepedia-gallery:1", GalleryContentPhotoSet},
		"babepedia bare prefix":   {plugin(MetadataBabepediaPluginID), "babepedia-gallery:", GalleryContentArtwork},
		"babepedia profile set":   {plugin(MetadataBabepediaPluginID), "Riley_Reid", GalleryContentArtwork},
		"boobpedia album-like id": {plugin(MetadataBoobpediaPluginID), "babepedia-gallery:1", GalleryContentArtwork},
		"stash-box image set":     {plugin(MetadataStashBoxPluginID), "babepedia-gallery:1", GalleryContentArtwork},
		"javdb image set":         {plugin(MetadataJavDBPluginID), "scene-1", GalleryContentArtwork},
		"custom json":             {MetadataProvider{Adapter: MetadataProviderAdapterCustomJSON}, "x", GalleryContentArtwork},
	} {
		if got := providerGalleryContentRole(test.provider, test.externalID); got != test.want {
			t.Errorf("%s: role %q, want %q", name, got, test.want)
		}
	}
}
