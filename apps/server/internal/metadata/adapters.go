package metadata

import (
	"bytes"
	"encoding/json"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// The provider-specific stash-box and TMDB adapters moved into the
// first-party plugins app.velvetproject.metadata.stashbox and app.velvetproject.metadata.tmdb
// (see plugin.go). What remains are Core's generic adapters, which each fetch
// from an administrator-configured URL and accept only a Core-defined format.

type adapterRequest struct {
	method  string
	url     string
	body    []byte
	headers http.Header
}

// candidateURL is one provider link a review candidate's evidence carries.
type candidateURL struct {
	URL string `json:"url"`
}

// candidateImage is one review image a provider candidate's evidence carries.
type candidateImage struct {
	ID     string `json:"id"`
	URL    string `json:"url"`
	Width  int64  `json:"width"`
	Height int64  `json:"height"`
}

func prepareAdapterRequest(provider storage.MetadataProvider, customBody []byte, secret string) (adapterRequest, error) {
	headers := make(http.Header)
	headers.Set("Accept", "application/json")
	switch provider.Adapter {
	case "", storage.MetadataProviderAdapterCustomJSON, storage.MetadataProviderAdapterPerformerGallery,
		storage.MetadataProviderAdapterMarkerFeed:
		headers.Set("Content-Type", "application/json")
		if secret != "" {
			headers.Set("Authorization", "Bearer "+secret)
		}
		return adapterRequest{method: http.MethodPost, url: provider.Endpoint, body: customBody, headers: headers}, nil
	default:
		return adapterRequest{}, ErrUnsupportedDefinition
	}
}

func decodeAdapterClaims(provider storage.MetadataProvider, entity providerEntity, encoded []byte, observedAt time.Time) ([]storage.ProviderMetadataClaim, error) {
	switch provider.Adapter {
	case "", storage.MetadataProviderAdapterCustomJSON:
		return decodeClaims(provider, encoded)
	case storage.MetadataProviderAdapterPerformerGallery:
		return decodePerformerImageSetClaims(provider, entity, encoded, observedAt)
	case storage.MetadataProviderAdapterMarkerFeed:
		return decodeMarkerFeedClaims(provider, entity, encoded, observedAt, storage.MetadataProviderAdapterMarkerFeed)
	default:
		return nil, ErrUnsupportedDefinition
	}
}

var lowercaseSHA256 = regexp.MustCompile(`^[0-9a-f]{64}$`)

func decodePerformerImageSetClaims(provider storage.MetadataProvider, entity providerEntity, encoded []byte, observedAt time.Time) ([]storage.ProviderMetadataClaim, error) {
	if entity.Kind != string(storage.CatalogEntityPerformer) {
		return nil, ErrUnsupportedDefinition
	}
	var response struct {
		Performer            struct{ ExternalID, Name string } `json:"performer"`
		PerformerExternalIDs []string                          `json:"performerExternalIds"`
		Gallery              struct {
			ExternalID, Title, SceneExternalID string
			Images                             []struct{ ExternalID, URL, SHA256, Rights, Attribution, CapturedAt string }
		} `json:"gallery"`
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&response); err != nil || !strings.EqualFold(strings.TrimSpace(response.Performer.Name), strings.TrimSpace(entity.Name)) ||
		response.Performer.ExternalID == "" || response.Gallery.ExternalID == "" || response.Gallery.Title == "" ||
		len(response.Gallery.Images) == 0 || len(response.Gallery.Images) > 200 {
		return nil, ErrInvalidResult
	}
	items := make([]map[string]any, 0, len(response.Gallery.Images))
	seenPerformers := map[string]struct{}{response.Performer.ExternalID: {}}
	performerExternalIDs := make([]string, 0, len(response.PerformerExternalIDs))
	if len(response.PerformerExternalIDs) > 100 {
		return nil, ErrInvalidResult
	}
	for _, externalID := range response.PerformerExternalIDs {
		externalID = strings.TrimSpace(externalID)
		if externalID == "" || len(externalID) > 191 {
			return nil, ErrInvalidResult
		}
		if _, duplicate := seenPerformers[externalID]; duplicate {
			continue
		}
		seenPerformers[externalID] = struct{}{}
		performerExternalIDs = append(performerExternalIDs, externalID)
	}
	for _, image := range response.Gallery.Images {
		parsed, err := url.Parse(image.URL)
		if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil ||
			!lowercaseSHA256.MatchString(image.SHA256) || image.ExternalID == "" || strings.TrimSpace(image.Rights) == "" {
			return nil, ErrInvalidResult
		}
		if image.CapturedAt != "" {
			if _, err := time.Parse(time.DateOnly, image.CapturedAt); err != nil {
				return nil, ErrInvalidResult
			}
		}
		items = append(items, map[string]any{"externalId": image.ExternalID, "url": image.URL, "sha256": image.SHA256,
			"rights": image.Rights, "attribution": image.Attribution, "capturedAt": image.CapturedAt})
	}
	value := map[string]any{"provider": provider.Key, "performerExternalId": response.Performer.ExternalID,
		"performerExternalIds": performerExternalIDs,
		"galleryExternalId":    response.Gallery.ExternalID, "title": response.Gallery.Title,
		"sceneExternalId": response.Gallery.SceneExternalID, "images": items}
	evidence := mustJSON(map[string]any{"adapter": storage.MetadataProviderAdapterPerformerGallery, "exactPerformerName": true,
		"imageCount": len(items), "networkPullOnly": true})
	return permittedClaims(provider.AllowedFields, []storage.ProviderMetadataClaim{claim("performer_image_set", value, evidence, observedAt)}), nil
}

func pathExtension(value string) string {
	lower := strings.ToLower(value)
	for _, extension := range []string{".jpg", ".jpeg", ".png", ".webp", ".avif", ".svg"} {
		if strings.HasSuffix(lower, extension) {
			return extension
		}
	}
	return ".img"
}

func stashBoxSceneNamespace(namespace string) bool {
	switch namespace {
	case "stashdb", "theporndb", "fansdb":
		return true
	default:
		return strings.HasPrefix(namespace, "stash-box:")
	}
}

func appendStashBoxSceneID(ids []string, namespace, externalID string) []string {
	externalID = strings.TrimSpace(externalID)
	if !stashBoxSceneNamespace(namespace) || externalID == "" {
		return ids
	}
	for _, existing := range ids {
		if existing == externalID {
			return ids
		}
	}
	return append(ids, externalID)
}

func decodeMarkerFeedClaims(provider storage.MetadataProvider, entity providerEntity, encoded []byte, observedAt time.Time,
	adapter string) ([]storage.ProviderMetadataClaim, error) {
	if entity.Kind != "scene" {
		return nil, ErrUnsupportedDefinition
	}
	var response struct {
		SceneExternalID, Cursor string
		Complete                bool
		Markers                 []struct {
			ID, Title, Timebase string
			Start, End          float64
		} `json:"markers"`
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&response); err != nil || response.SceneExternalID == "" || len(response.Markers) > 100 ||
		(entity.ProviderID != "" && response.SceneExternalID != entity.ProviderID) {
		return nil, ErrInvalidResult
	}
	seen := map[string]struct{}{}
	markers := make([]map[string]any, 0, len(response.Markers))
	for _, marker := range response.Markers {
		if marker.ID == "" || strings.TrimSpace(marker.Title) == "" || !finiteNonnegative(marker.Start) ||
			!finiteNonnegative(marker.End) || marker.End < marker.Start {
			return nil, ErrInvalidResult
		}
		if _, duplicate := seen[marker.ID]; duplicate {
			return nil, ErrInvalidResult
		}
		seen[marker.ID] = struct{}{}
		multiplier := float64(1)
		switch marker.Timebase {
		case "milliseconds":
		case "seconds":
			multiplier = 1000
		default:
			return nil, ErrInvalidResult
		}
		start, end := math.Round(marker.Start*multiplier), math.Round(marker.End*multiplier)
		if start > math.MaxInt64 || end > math.MaxInt64 {
			return nil, ErrInvalidResult
		}
		markers = append(markers, map[string]any{"externalId": marker.ID, "title": marker.Title,
			"startMs": int64(start), "endMs": int64(end)})
	}
	complete := response.Complete && response.Cursor == ""
	value := map[string]any{"namespace": provider.Key, "sceneExternalId": response.SceneExternalID,
		"cursor": response.Cursor, "complete": complete, "policy": "review", "markers": markers}
	evidence := mustJSON(map[string]any{"adapter": adapter, "pullOnly": true,
		"submittedLocalData": false, "markerCount": len(markers)})
	return permittedClaims(provider.AllowedFields, []storage.ProviderMetadataClaim{claim("marker_set", value, evidence, observedAt)}), nil
}

func finiteNonnegative(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0) && value >= 0
}

func claim(field string, value any, evidence json.RawMessage, observedAt time.Time) storage.ProviderMetadataClaim {
	return storage.ProviderMetadataClaim{Field: field, ValueJSON: mustJSON(value), EvidenceJSON: evidence,
		Confidence: 1, Authority: 50, ObservedAt: observedAt}
}

func permittedClaims(allowed []string, claims []storage.ProviderMetadataClaim) []storage.ProviderMetadataClaim {
	permissions := make(map[string]struct{}, len(allowed))
	for _, field := range allowed {
		permissions[field] = struct{}{}
	}
	result := make([]storage.ProviderMetadataClaim, 0, len(claims))
	for _, value := range claims {
		if _, ok := permissions[value.Field]; ok {
			result = append(result, value)
		}
	}
	return result
}

func mustJSON(value any) json.RawMessage {
	encoded, err := json.Marshal(value)
	if err != nil {
		return json.RawMessage(`null`)
	}
	return encoded
}

// portraitPullClaims uses only the permitted claims from this lookup. The
// alias must confirm the requested identity. A provider-supplied set always
// wins, including when it fails validation. The bool denotes an explicitly
// empty list, which is different from a failed download.
func portraitPullClaims(provider storage.MetadataProvider, entity providerEntity, claims []storage.ProviderMetadataClaim) ([]storage.ProviderMetadataClaim, bool) {
	if entity.Kind != "performer" || entity.ProviderID == "" || externalAliasID(claims) != entity.ProviderID {
		return claims, false
	}
	var raw *storage.ProviderMetadataClaim
	for i := range claims {
		switch claims[i].Field {
		case "performer_image_set":
			return claims, false
		case "images":
			raw = &claims[i]
		}
	}
	var images []candidateImage
	if raw == nil || json.Unmarshal(raw.ValueJSON, &images) != nil {
		return claims, false
	}
	if len(images) == 0 {
		return claims, true
	}
	set := providerEntityImageSet{PerformerExternalID: entity.ProviderID, GalleryExternalID: entity.ProviderID + ":images",
		Title: entity.Name + " — " + provider.Name}
	for _, image := range images {
		if image.ID == "" || image.URL == "" {
			return claims, false
		}
		set.Images = append(set.Images, providerEntityImage{ExternalID: image.ID, URL: image.URL, Width: image.Width, Height: image.Height,
			Rights: "provider terms apply", Attribution: provider.Name})
	}
	return append(claims, claim("performer_image_set", set, raw.EvidenceJSON, raw.ObservedAt)), false
}
