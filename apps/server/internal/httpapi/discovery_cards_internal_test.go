package httpapi

import (
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestDiscoveryCardTakesOnlyAFlatPreview(t *testing.T) {
	for _, test := range []struct {
		layout string
		flat   bool
	}{{"mono", true}, {"", true}, {"side_by_side", false}, {"top_bottom", false}} {
		scene := storage.Scene{ID: "scene", LibraryID: "library", PreviewState: "ready", PreviewAssetID: "preview",
			PreviewSource: &storage.PreviewSourceLayout{Projection: "equirectangular", StereoLayout: test.layout}}
		var result discoveryResultResponse
		applyDiscoveryCard(&result, storage.DiscoveryCard{Scene: &scene}, true)
		if (result.PreviewURL != "") != test.flat {
			t.Errorf("%q preview card URL = %q", test.layout, result.PreviewURL)
		}
		result = discoveryResultResponse{}
		applyDiscoveryCard(&result, storage.DiscoveryCard{Scene: &scene}, false)
		if result.PreviewURL != "" || result.ArtworkURL != "" {
			t.Errorf("%q card kept imagery the policy forbids: %#v", test.layout, result)
		}
	}
}
