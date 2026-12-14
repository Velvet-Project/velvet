package pluginsources

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
)

// Private releases use a separate namespace and the normal third-party
// installation path. No URL from an index can select a credential target.
const PrivateID = extensions.PrivateSourceID
const privateAPI = "https://api.github.com/repos/Velvet-Project/velvet-plugins/releases/"
const privateAssets = privateAPI + "assets/"

var ErrPrivate = errors.New("private plugin source is managed by server configuration")

type privateFetcher interface {
	// Asset zero reads the latest release metadata.
	FetchPrivate(context.Context, int64, int64) ([]byte, error)
}

func (client *HTTPSFetcher) FetchPrivate(ctx context.Context, asset, limit int64) ([]byte, error) {
	if client.config.PrivateTokenFile == "" || asset < 0 {
		return nil, ErrInvalidSource
	}
	f, err := os.Open(client.config.PrivateTokenFile)
	if err != nil {
		return nil, errors.New("private plugin credential unavailable")
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 4097))
	token := strings.TrimSpace(string(raw))
	if err != nil || len(raw) > 4096 || token == "" || strings.ContainsAny(token, " \t\r\n") {
		return nil, errors.New("invalid private plugin credential")
	}
	target, accept := privateAPI+"latest", "application/vnd.github+json"
	if asset > 0 {
		target, accept = fmt.Sprintf("%s%d", privateAssets, asset), "application/octet-stream"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", accept)
	// GitHub can redirect binary assets to a short-lived storage URL. Start a
	// fresh anonymous request and never include the signed URL in errors.
	apiClient := *client.http
	apiClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	response, err := apiClient.Do(req)
	if err != nil {
		return nil, errors.New("private plugin source unavailable")
	}
	defer response.Body.Close()
	if asset > 0 && response.StatusCode == http.StatusFound {
		location, err := response.Location()
		if err != nil || location.Scheme != "https" || location.Host != "release-assets.githubusercontent.com" || location.User != nil {
			return nil, ErrInvalidSource
		}
		body, err := client.Fetch(ctx, location.String(), limit)
		if err != nil {
			return nil, errors.New("private plugin asset download failed")
		}
		return body, nil
	}
	return readDocument(response, limit)
}

func (catalog *Catalog) privateIndex(ctx context.Context) (Index, error) {
	fetcher, ok := catalog.fetcher.(privateFetcher)
	if !ok {
		return Index{}, ErrSourcesUnavailable
	}
	raw, err := fetcher.FetchPrivate(ctx, 0, MaxIndexBytes)
	if err != nil {
		return Index{}, err
	}
	var release struct {
		Tag    string `json:"tag_name"`
		Assets []struct {
			ID   int64
			Name string
		} `json:"assets"`
	}
	if json.Unmarshal(raw, &release) != nil || !strings.HasPrefix(release.Tag, "private-") {
		return Index{}, ErrInvalidSource
	}
	assets := map[string]int64{}
	for _, a := range release.Assets {
		if a.ID <= 0 || assets[a.Name] != 0 {
			return Index{}, ErrInvalidSource
		}
		assets[a.Name] = a.ID
	}
	if assets["index.json"] == 0 {
		return Index{}, ErrInvalidSource
	}
	body, err := fetcher.FetchPrivate(ctx, assets["index.json"], MaxIndexBytes)
	if err != nil {
		return Index{}, err
	}
	index, err := parseIndex(body, func(name string) (string, error) {
		if assets[name] == 0 || strings.ContainsAny(name, "/\\?#:") || !strings.HasSuffix(name, ".vpkg") {
			return "", ErrInvalidSource
		}
		return fmt.Sprintf("%s%d", privateAssets, assets[name]), nil
	})
	if err != nil {
		return Index{}, err
	}
	withoutFormerIDs(&index)
	for _, p := range index.Plugins {
		if !strings.HasPrefix(p.ID, extensions.PrivatePrefix) {
			return Index{}, ErrInvalidSource
		}
	}
	return index, catalog.markRevoked(&index)
}
