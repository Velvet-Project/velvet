package metadata

import (
	"context"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

type filmCreditFixture struct{ Repository }

func (filmCreditFixture) TMDBCreditTarget(_ context.Context, provider, film, kind, id string) (string, error) {
	if provider == "source" && film == "film" && id == "42" {
		return kind + "-42", nil
	}
	return "", nil
}

func TestTMDBPhotoPullsUseOnlyLinkedCreditsAndSafePaths(t *testing.T) {
	service, pulls := queueingService()
	service.repository = filmCreditFixture{}
	claims := []storage.ProviderMetadataClaim{{Field: "tmdb_people_artwork", ValueJSON: []byte(`{"performers":[{"id":"42","profile_path":"/face.jpg"},{"id":"99","profile_path":"/unlinked.jpg"},{"id":"42","profile_path":"/../unsafe.jpg"}],"studio":{"id":"42","logo_path":"/logo.png"}}`)}}
	queued, err := service.queueTMDBCredits(t.Context(), storage.MetadataProvider{ID: "source"}, "film", "test", claims)
	if err != nil || !queued || len(pulls.pulls) != 2 {
		t.Fatalf("queued %t: %v, %d pulls", queued, err, len(pulls.pulls))
	}
	for i, want := range []string{"logo.png", "face.jpg"} {
		pull := pulls.pulls[i]
		sets, _, err := decodeImagePullSets(pull.ImageSetJSON)
		if err != nil || len(sets) != 1 || sets[0].FilmID != "film" || pull.EntityID != pull.EntityKind+"-42" || sets[0].externalID() != "42" || sets[0].Images[0].URL != "https://image.tmdb.org/t/p/original/"+want {
			t.Fatalf("invalid queued credit %#v %v", pull, err)
		}
	}
}

func TestTMDBRetainedArtworkRanksBehindCurrentImages(t *testing.T) {
	provider := storage.MetadataProvider{PluginID: storage.MetadataTMDBPluginID}
	positions := map[string]int64{"current": 0, "backdrop": 2}
	item := storage.GalleryItem{Image: storage.CatalogImage{BlobSHA256: "old"}, Position: 0}
	if pos := providerArtworkPosition(provider, positions, 3, item); pos == nil || *pos <= 2 {
		t.Fatalf("retained artwork rank: %v", pos)
	}
	if pos := providerArtworkPosition(storage.MetadataProvider{}, positions, 3, item); pos != nil {
		t.Fatal("retention changed another provider's ordering")
	}
	item.Image.BlobSHA256 = "current"
	item.Position = 4
	if pos := providerArtworkPosition(provider, positions, 3, item); pos == nil || *pos != 0 {
		t.Fatalf("current artwork rank: %v", pos)
	}
}
