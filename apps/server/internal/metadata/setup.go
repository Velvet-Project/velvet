package metadata

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

type ProviderPreset string

const (
	ProviderPresetStashDB        ProviderPreset = "stashdb"
	ProviderPresetThePornDB      ProviderPreset = "theporndb"
	ProviderPresetFansDB         ProviderPreset = "fansdb"
	ProviderPresetTMDB           ProviderPreset = "tmdb"
	ProviderPresetTimestampTrade ProviderPreset = "timestamp_trade"
	ProviderPresetBabepedia      ProviderPreset = "babepedia"
	ProviderPresetBoobpedia      ProviderPreset = "boobpedia"
	ProviderPresetJavDB          ProviderPreset = "javdb"
)

var (
	ErrProviderSetupInvalid = errors.New("invalid metadata provider setup")
	// ErrCredentialRejected means the provider answered and refused the
	// credential: a 401 or 403, or an answer that says so (TMDB's
	// success:false, GraphQL errors).
	ErrCredentialRejected = errors.New("metadata provider credential was rejected")
	// ErrProviderUnreachable means no usable answer came back: a network
	// error, a timeout, a 5xx or any other unexpected status, or a body that
	// is not the provider's answer. It says nothing about the credential.
	ErrProviderUnreachable = errors.New("metadata provider could not be reached")
)

type ProviderSetupRequest struct {
	EditProviderID string
	Preset         ProviderPreset
	// PluginID names the plugin of a ProviderPresetPlugin connection.
	PluginID            string
	APIKey              string
	Endpoint            string
	AcceptTerms         bool
	IncludeImages       bool
	IncludeFingerprints bool
	// SearchExisting asks the connection to search every library's existing
	// scenes now. Only a preset that declares scene discovery can.
	SearchExisting bool
	// LocalNetwork is the administrator's confirmation that a plugin
	// connection's base URL may be on the local network.
	LocalNetwork bool
	// Options are the plugin connection options to turn on.
	Options []string
}

type ProviderSetupRepository interface {
	UpsertMetadataProviderConnection(context.Context, storage.CreateMetadataProviderParams, storage.MetadataProviderCredentialSealer, string) (storage.MetadataProvider, error)
}

type ProviderSetupService struct {
	repository ProviderSetupRepository
	vault      *CredentialVault
	client     *http.Client
	plugins    PluginProviders
}

func NewProviderSetupService(repository ProviderSetupRepository, vault *CredentialVault, client *http.Client) *ProviderSetupService {
	if client == nil {
		client = http.DefaultClient
	}
	bounded := *client
	bounded.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &ProviderSetupService{repository: repository, vault: vault, client: &bounded}
}

// SetPlugins connects plugin-backed provider setup and readiness to the
// extension host.
func (service *ProviderSetupService) SetPlugins(plugins PluginProviders) {
	service.plugins = plugins
}

// PluginStatus reports the readiness of a plugin-backed provider's plugin. It
// returns nil for a built-in provider. A provider whose plugin is missing,
// disabled, or incompatible needs that plugin before it can run.
func (service *ProviderSetupService) PluginStatus(ctx context.Context,
	provider storage.MetadataProvider) (*extensions.MetadataProviderPlugin, error) {
	return pluginStatus(ctx, service.plugins, provider)
}

func (service *ProviderSetupService) TestCredential(ctx context.Context, request ProviderSetupRequest) error {
	if request.EditProviderID != "" && (request.Preset != ProviderPresetTMDB || request.SearchExisting) {
		return ErrProviderSetupInvalid
	}
	if request.Preset == ProviderPresetPlugin {
		_, err := service.pluginConnectionFor(ctx, request)
		return err
	}
	if strings.TrimSpace(request.PluginID) != "" || request.LocalNetwork || len(request.Options) > 0 {
		return ErrProviderSetupInvalid
	}
	definition, err := normalizeProviderSetup(request, false)
	if err != nil {
		return err
	}
	if pluginID, keyless := keylessPresetPluginID(definition.preset); keyless {
		// timestamp.trade and the website presets need no credential; the
		// check is that their plugin can run.
		return service.requirePluginReady(ctx, pluginID)
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	var outbound *http.Request
	if definition.preset == ProviderPresetTMDB {
		outbound, err = http.NewRequestWithContext(ctx, http.MethodGet,
			strings.TrimRight(definition.endpoint, "/")+"/authentication", nil)
		if err == nil {
			// TMDB takes its v3 API Key as the api_key parameter and its API
			// Read Access Token as a Bearer header, as the plugin sends them.
			// The key joins the URL only after the request is built, and a
			// failed request reports only ErrProviderUnreachable, so no error
			// quotes it.
			if extensions.MetadataCredentialKind(definition.apiKey) == extensions.MetadataCredentialKindAPIKey {
				parameter := "api_key=" + url.QueryEscape(definition.apiKey)
				if outbound.URL.RawQuery != "" {
					parameter = outbound.URL.RawQuery + "&" + parameter
				}
				outbound.URL.RawQuery = parameter
			} else {
				outbound.Header.Set("Authorization", "Bearer "+definition.apiKey)
			}
			outbound.Header.Set("Accept", "application/json")
		}
	} else {
		body := []byte(`{"operationName":"VelvetCredentialCheck","query":"query VelvetCredentialCheck { __typename }","variables":{}}`)
		outbound, err = http.NewRequestWithContext(ctx, http.MethodPost, definition.endpoint, bytes.NewReader(body))
		if err == nil {
			outbound.Header.Set("ApiKey", definition.apiKey)
			outbound.Header.Set("Accept", "application/json")
			outbound.Header.Set("Content-Type", "application/json")
		}
	}
	if err != nil {
		return ErrProviderSetupInvalid
	}
	response, err := service.client.Do(outbound)
	if err != nil {
		return ErrProviderUnreachable
	}
	defer response.Body.Close()
	switch {
	case response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden:
		return ErrCredentialRejected
	case response.StatusCode < 200 || response.StatusCode >= 300:
		return ErrProviderUnreachable
	}
	encoded, err := io.ReadAll(io.LimitReader(response.Body, 32769))
	if err != nil || len(encoded) > 32768 {
		return ErrProviderUnreachable
	}
	var result map[string]any
	if json.Unmarshal(encoded, &result) != nil {
		return ErrProviderUnreachable
	}
	if definition.preset == ProviderPresetTMDB {
		if success, _ := result["success"].(bool); !success {
			return ErrCredentialRejected
		}
		return nil
	}
	if _, hasErrors := result["errors"]; hasErrors || result["data"] == nil {
		return ErrCredentialRejected
	}
	return nil
}

func (service *ProviderSetupService) Create(ctx context.Context, libraryID string,
	request ProviderSetupRequest, actor string) (storage.MetadataProvider, error) {
	if strings.TrimSpace(libraryID) == "" || strings.TrimSpace(actor) == "" || service.repository == nil {
		return storage.MetadataProvider{}, ErrProviderSetupInvalid
	}
	if request.EditProviderID != "" && (request.Preset != ProviderPresetTMDB || request.SearchExisting) {
		return storage.MetadataProvider{}, ErrProviderSetupInvalid
	}
	if request.Preset == ProviderPresetPlugin {
		return service.createPluginConnection(ctx, libraryID, request, actor)
	}
	if strings.TrimSpace(request.PluginID) != "" || request.LocalNetwork || len(request.Options) > 0 {
		return storage.MetadataProvider{}, ErrProviderSetupInvalid
	}
	definition, err := normalizeProviderSetup(request, true)
	if err != nil {
		return storage.MetadataProvider{}, err
	}
	if strings.TrimSpace(libraryID) == "" || strings.TrimSpace(actor) == "" || service.repository == nil || service.vault == nil {
		return storage.MetadataProvider{}, ErrProviderSetupInvalid
	}
	// A plugin-backed preset may be saved before its plugin is installed; the
	// provider then reports that it needs the plugin.
	website := definition.preset == ProviderPresetBabepedia || definition.preset == ProviderPresetBoobpedia
	identityURLs := []string(nil)
	if website {
		// A website preset needs its plugin at setup: the plugin names the
		// profile URLs that link performers already pointing at the site.
		pluginID, _ := keylessPresetPluginID(definition.preset)
		if err := service.requirePluginReady(ctx, pluginID); err != nil {
			return storage.MetadataProvider{}, err
		}
		plugin, err := service.plugins.MetadataProviderPlugin(ctx, pluginID)
		if err != nil {
			return storage.MetadataProvider{}, err
		}
		identityURLs = plugin.IdentityURLs
	} else if definition.preset != ProviderPresetTimestampTrade {
		if err := service.TestCredential(ctx, request); err != nil {
			return storage.MetadataProvider{}, err
		}
	}
	terms := (*time.Time)(nil)
	if definition.preset == ProviderPresetTMDB {
		now := time.Now().UTC()
		terms = &now
	}
	fields := []string{"external_alias", "name", "title", "details", "release_date", "studio", "tags", "performers", "fingerprints", "director", "code",
		"aliases", "urls", "disambiguation", "gender", "birth_date", "death_date", "ethnicity", "country", "eye_color", "hair_color",
		"height_cm", "cup_size", "band_size", "waist_size", "hip_size", "breast_type", "career_start_year", "career_end_year", "tattoos", "piercings"}
	// Every preset fetches through its first-party plugin.
	adapter, profile, version := storage.MetadataProviderAdapterPlugin, storage.MetadataContentProfileAdult, "stash-box-v1"
	pluginID := storage.MetadataStashBoxPluginID
	imageHosts := []string{}
	if definition.includeImages {
		fields = append(fields, "images", "performer_image_set", "studio_image_set", "scene_image_set")
		switch definition.preset {
		case ProviderPresetStashDB:
			imageHosts = []string{"stashdb.org", "images.stashdb.org"}
		case ProviderPresetThePornDB:
			imageHosts = []string{"theporndb.net", "cdn.theporndb.net"}
		case ProviderPresetFansDB:
			imageHosts = []string{"fansdb.cc", "images.fansdb.cc", "cdn.fansdb.cc"}
		}
	}
	if definition.preset == ProviderPresetTMDB {
		pluginID, profile, version = storage.MetadataTMDBPluginID, storage.MetadataContentProfileGeneral, "tmdb-v3-credits-v1"
		fields = []string{"external_alias", "name", "title", "details", "director", "overview", "poster_path", "release_date", "studio", "performers", "credits", "tags"}
		if definition.includeImages {
			fields = tmdbArtworkFields(fields)
			imageHosts = []string{"image.tmdb.org"}
		}
	}
	if definition.preset == ProviderPresetTimestampTrade {
		pluginID, version = storage.MetadataTimestampTradePluginID, "timestamp-trade-v1"
		fields = []string{"marker_set"}
		imageHosts = nil
		definition.includeImages = false
		definition.includeFingerprints = false
	}
	refreshPolicy, refreshHours, maxResultBytes, requestBudget := "", 24, int64(64<<10), 25
	providerTimeout := 5 * time.Second
	switch definition.preset {
	case ProviderPresetJavDB:
		pluginID, version = storage.MetadataJavDBPluginID, "javdb-page-v1"
		fields = []string{"external_alias", "title", "code", "release_date", "director", "studio", "performers", "tags", "urls"}
		if definition.includeImages {
			fields = append(fields, "images")
			imageHosts = []string{"c0.jdbstatic.com"}
		}
		refreshPolicy, refreshHours, maxResultBytes, requestBudget = storage.MetadataRefreshPolicyOnInterest, 168, 512<<10, 1
		providerTimeout = 15 * time.Second
		identityURLs = []string{"https://javdb.com/v/{id}"}
	case ProviderPresetBabepedia, ProviderPresetBoobpedia:
		host := "www.babepedia.com"
		pluginID = storage.MetadataBabepediaPluginID
		if definition.preset == ProviderPresetBoobpedia {
			pluginID, host = storage.MetadataBoobpediaPluginID, "www.boobpedia.com"
		}
		version = "website-v1"
		fields = []string{"external_alias", "aliases", "birth_date", "country", "ethnicity", "eye_color", "hair_color",
			"height_cm", "cup_size", "band_size", "waist_size", "hip_size", "breast_type", "career_start_year",
			"career_end_year", "tattoos", "piercings", "urls", "performer_image_set", "image_set_refs"}
		imageHosts = []string{host}
		// Always on_interest, so re-running setup never resets it to full.
		refreshPolicy, refreshHours, maxResultBytes, requestBudget = storage.MetadataRefreshPolicyOnInterest, 168, 1<<20, 4
		definition.includeImages = true
		definition.includeFingerprints = false
	}
	// A preset's endpoint and image hosts are first-party choices, so they
	// count as administrator-approved when the preset is connected.
	approvedHosts := []string{}
	if endpoint, err := url.Parse(definition.endpoint); err == nil && endpoint.Hostname() != "" {
		approvedHosts = append(approvedHosts, strings.ToLower(endpoint.Hostname()))
	}
	for _, host := range imageHosts {
		if len(approvedHosts) == 0 || host != approvedHosts[0] {
			approvedHosts = append(approvedHosts, host)
		}
	}
	return service.repository.UpsertMetadataProviderConnection(ctx, storage.CreateMetadataProviderParams{
		EditProviderID: request.EditProviderID, LibraryID: libraryID, Key: string(definition.preset), Name: definition.name, Version: version,
		Adapter: adapter, PluginID: pluginID, ContentProfile: profile, Endpoint: definition.endpoint, AllowedFields: fields,
		ImageHosts: imageHosts, HostApprovals: approvedHosts, Timeout: providerTimeout, MaxRetries: 0, MaxResultBytes: maxResultBytes,
		RequestBudget: requestBudget, RefreshIntervalHours: refreshHours, TermsAcceptedAt: terms,
		RefreshPolicy: refreshPolicy, IdentityURLs: identityURLs,
		IncludeFingerprints: definition.includeFingerprints,
		AutoGalleryPull:     definition.includeImages,
		SearchExisting:      request.SearchExisting,
	}, func(reference, host string) (string, string, error) {
		return service.vault.SealForReferenceAndHost(reference, host, definition.apiKey)
	}, actor)
}

// keylessPresetPluginID returns the plugin of a preset that needs no API key.
func keylessPresetPluginID(preset ProviderPreset) (string, bool) {
	switch preset {
	case ProviderPresetJavDB:
		return storage.MetadataJavDBPluginID, true
	case ProviderPresetTimestampTrade:
		return storage.MetadataTimestampTradePluginID, true
	case ProviderPresetBabepedia:
		return storage.MetadataBabepediaPluginID, true
	case ProviderPresetBoobpedia:
		return storage.MetadataBoobpediaPluginID, true
	}
	return "", false
}

// requirePluginReady reports ErrPluginUnavailable unless the plugin is
// installed, enabled, and serves metadata-provider.v1.
func (service *ProviderSetupService) requirePluginReady(ctx context.Context, pluginID string) error {
	status, err := pluginStatus(ctx, service.plugins, storage.MetadataProvider{Adapter: storage.MetadataProviderAdapterPlugin,
		PluginID: pluginID})
	if err != nil {
		return err
	}
	if status.State != extensions.MetadataPluginReady {
		return ErrPluginUnavailable
	}
	return nil
}

// RevealCredential resolves a provider's encrypted credential only for the explicit
// administrator reveal operation. Provider list and detail responses remain redacted.
func (service *ProviderSetupService) RevealCredential(ctx context.Context, provider storage.MetadataProvider) (string, error) {
	if service == nil || service.vault == nil || strings.TrimSpace(provider.SecretReference) == "" {
		return "", ErrSecretUnavailable
	}
	credential, err := service.vault.Resolve(ctx, provider.SecretReference)
	if err != nil || strings.TrimSpace(credential) == "" {
		return "", ErrSecretUnavailable
	}
	return credential, nil
}

type normalizedProviderSetup struct {
	preset              ProviderPreset
	name                string
	endpoint            string
	apiKey              string
	includeImages       bool
	includeFingerprints bool
}

func normalizeProviderSetup(request ProviderSetupRequest, requireTerms bool) (normalizedProviderSetup, error) {
	apiKey := strings.TrimSpace(request.APIKey)
	if _, keyless := keylessPresetPluginID(request.Preset); keyless && apiKey == "" {
		apiKey = "public"
	}
	if apiKey == "" || len(apiKey) > 4096 {
		return normalizedProviderSetup{}, ErrProviderSetupInvalid
	}
	var name, defaultEndpoint string
	switch request.Preset {
	case ProviderPresetStashDB:
		name, defaultEndpoint = "StashDB", "https://stashdb.org/graphql"
	case ProviderPresetThePornDB:
		name, defaultEndpoint = "ThePornDB", "https://theporndb.net/graphql"
	case ProviderPresetFansDB:
		name, defaultEndpoint = "FansDB", "https://fansdb.cc/graphql"
	case ProviderPresetTMDB:
		// Either TMDB credential works: a v3 API Key or an API Read Access
		// Token. The plugin sends each in its own place.
		if (requireTerms && !request.AcceptTerms) || request.IncludeFingerprints {
			return normalizedProviderSetup{}, ErrProviderSetupInvalid
		}
		name, defaultEndpoint = "TMDB", "https://api.themoviedb.org/3"
	case ProviderPresetJavDB:
		if request.IncludeFingerprints {
			return normalizedProviderSetup{}, ErrProviderSetupInvalid
		}
		name, defaultEndpoint = "JavDB", "https://javdb.com"
	case ProviderPresetTimestampTrade:
		if request.IncludeFingerprints || request.IncludeImages {
			return normalizedProviderSetup{}, ErrProviderSetupInvalid
		}
		name, defaultEndpoint = "timestamp.trade", "https://timestamp.trade"
	case ProviderPresetBabepedia, ProviderPresetBoobpedia:
		if request.IncludeFingerprints {
			return normalizedProviderSetup{}, ErrProviderSetupInvalid
		}
		name, defaultEndpoint = "Babepedia", "https://www.babepedia.com"
		if request.Preset == ProviderPresetBoobpedia {
			name, defaultEndpoint = "Boobpedia", "https://www.boobpedia.com"
		}
		apiKey = "public"
		request.IncludeImages = true
	default:
		return normalizedProviderSetup{}, ErrProviderSetupInvalid
	}
	endpoint := strings.TrimSpace(request.Endpoint)
	if endpoint == "" {
		endpoint = defaultEndpoint
	}
	wanted, wantedErr := url.Parse(defaultEndpoint)
	parsed, parseErr := url.Parse(endpoint)
	if wantedErr != nil || parseErr != nil || parsed.Scheme != "https" || parsed.User != nil || parsed.Fragment != "" ||
		!strings.EqualFold(parsed.Hostname(), wanted.Hostname()) || parsed.Port() != "" || len(endpoint) > 2048 {
		return normalizedProviderSetup{}, ErrProviderSetupInvalid
	}
	if request.Preset == ProviderPresetJavDB && (parsed.RawQuery != "" || (parsed.Path != "" && parsed.Path != "/")) {
		return normalizedProviderSetup{}, ErrProviderSetupInvalid
	}
	return normalizedProviderSetup{preset: request.Preset, name: name, endpoint: endpoint, apiKey: apiKey,
		includeImages: request.IncludeImages, includeFingerprints: request.IncludeFingerprints}, nil
}
