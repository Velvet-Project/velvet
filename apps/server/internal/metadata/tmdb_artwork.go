package metadata

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

type tmdbCreditResolver interface {
	TMDBCreditTarget(context.Context, string, string, string, string) (string, error)
}

var tmdbArtPath = regexp.MustCompile(`^/[a-zA-Z0-9_-]{1,160}\.(?:jpg|png)$`)
var tmdbCreditID = regexp.MustCompile(`^[1-9][0-9]{0,18}$`)

func tmdbArtworkFields(fields []string) []string {
	return append(fields, "backdrop_path", "scene_image_set", "tmdb_people_artwork")
}

// A credit photo comes only from the matched film. Never search TMDB by local
// name, and never associate a photo using a name or position in the cast.
func (service *Service) queueTMDBCredits(ctx context.Context, p storage.MetadataProvider, filmID, actor string, claims []storage.ProviderMetadataClaim) (bool, error) {
	resolver, ok := service.repository.(tmdbCreditResolver)
	if !ok || service.imagePulls.repository == nil {
		return false, nil
	}
	var photos struct {
		Performers []struct {
			ID   string
			Path string `json:"profile_path"`
		} `json:"performers"`
		Studio struct {
			ID   string
			Path string `json:"logo_path"`
		} `json:"studio"`
	}
	for _, claim := range claims {
		if claim.Field == "tmdb_people_artwork" {
			if json.Unmarshal(claim.ValueJSON, &photos) != nil || len(photos.Performers) > 100 {
				return false, ErrInvalidResult
			}
			break
		}
	}
	queued := false
	enqueue := func(kind, id, path string) error {
		if !tmdbCreditID.MatchString(id) || !tmdbArtPath.MatchString(path) {
			return nil
		}
		target, err := resolver.TMDBCreditTarget(ctx, p.ID, filmID, kind, id)
		if err != nil || target == "" {
			return err
		}
		set := providerEntityImageSet{FilmID: filmID, GalleryExternalID: kind + ":" + id + ":images", Title: "TMDB " + kind + " " + id, Images: []providerEntityImage{{ExternalID: strings.TrimPrefix(path, "/"), URL: "https://image.tmdb.org/t/p/original" + path, Rights: "provider terms apply", Attribution: "TMDB"}}}
		if kind == "studio" {
			set.StudioExternalID = id
		} else {
			set.PerformerExternalID = id
		}
		payload, err := json.Marshal(set)
		if err != nil {
			return err
		}
		if err = service.imagePulls.repository.EnqueueProviderImagePull(ctx, storage.ProviderImagePull{ProviderID: p.ID, EntityID: target, EntityKind: kind, Actor: actor, ImageSetJSON: payload}); err != nil {
			return err
		}
		queued = true
		return nil
	}
	if err := enqueue("studio", photos.Studio.ID, photos.Studio.Path); err != nil {
		return queued, err
	}
	for _, credit := range photos.Performers {
		if err := enqueue("performer", credit.ID, credit.Path); err != nil {
			return queued, err
		}
	}
	if queued {
		select {
		case service.imagePulls.wake <- struct{}{}:
		default:
		}
	}
	return queued, nil
}
