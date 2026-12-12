package metadata

import (
	"context"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/extensionbroker"
	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// ProviderPresetPlugin connects any installed metadata provider plugin. Its
// form follows the plugin's manifest: an API key when it declares a
// credential handle, and a base URL when it declares administratorBaseUrl.
const ProviderPresetPlugin ProviderPreset = "plugin"

// pluginConnectionFields are the provider-neutral claim fields a plugin
// connection accepts. Image fields are left out: a plugin connection has no
// image hosts.
var pluginConnectionFields = []string{"external_alias", "name", "title", "details", "overview", "release_date", "studio",
	"tags", "performers", "cast_names", "credits", "director", "code", "aliases", "urls", "disambiguation", "gender", "birth_date",
	"death_date", "ethnicity", "country", "eye_color", "hair_color", "height_cm", "cup_size", "band_size", "waist_size",
	"hip_size", "breast_type", "career_start_year", "career_end_year", "tattoos", "piercings", "marker_set"}

// PluginConnectionRepository stores one library's plugin connection.
type PluginConnectionRepository interface {
	ListMetadataProviders(context.Context, string) ([]storage.MetadataProvider, error)
	CreateSealedMetadataProvider(context.Context, storage.CreateMetadataProviderParams, storage.MetadataProviderCredentialSealer,
		string) (storage.MetadataProvider, error)
}

// pluginConnection is a validated plugin connection request.
type pluginConnection struct {
	plugin       extensions.MetadataProviderPlugin
	endpoint     string
	apiKey       string
	localNetwork bool
	options      []string
}

var pluginKeyPattern = regexp.MustCompile(`[^a-z0-9]+`)

// pluginConnectionFor checks a plugin connection against the ready plugin's
// manifest. Core cannot test a provider-specific credential, so the check is
// that the plugin can run and the form matches what it declares.
func (service *ProviderSetupService) pluginConnectionFor(ctx context.Context, request ProviderSetupRequest) (pluginConnection, error) {
	pluginID := strings.TrimSpace(request.PluginID)
	if pluginID == "" || len(pluginID) > 160 || (request.IncludeImages && pluginID != storage.MetadataTMDBPluginID) || request.IncludeFingerprints || request.SearchExisting {
		return pluginConnection{}, ErrProviderSetupInvalid
	}
	if err := service.requirePluginReady(ctx, pluginID); err != nil {
		return pluginConnection{}, err
	}
	plugin, err := service.plugins.MetadataProviderPlugin(ctx, pluginID)
	if err != nil {
		return pluginConnection{}, err
	}
	apiKey := strings.TrimSpace(request.APIKey)
	if (len(plugin.CredentialHandles) > 0) != (apiKey != "") || len(apiKey) > 4096 {
		return pluginConnection{}, ErrProviderSetupInvalid
	}
	if request.LocalNetwork && !plugin.LocalNetwork {
		return pluginConnection{}, ErrProviderSetupInvalid
	}
	endpoint, ok := pluginConnectionEndpoint(plugin, request.Endpoint, request.LocalNetwork)
	options, optionsOK := pluginConnectionOptions(plugin, request.Options)
	if !ok || !optionsOK {
		return pluginConnection{}, ErrProviderSetupInvalid
	}
	return pluginConnection{plugin: plugin, endpoint: pluginAPIEndpoint(plugin.ID, endpoint), apiKey: apiKey, localNetwork: request.LocalNetwork,
		options: options}, nil
}

// pluginConnectionOptions accepts each option once, only when the manifest declares it.
func pluginConnectionOptions(plugin extensions.MetadataProviderPlugin, requested []string) ([]string, bool) {
	declared := map[string]bool{}
	for _, option := range plugin.ConnectionOptions {
		declared[option.Key] = true
	}
	options := []string{}
	for _, option := range requested {
		if !declared[option] || slices.Contains(options, option) {
			return nil, false
		}
		options = append(options, option)
	}
	return options, true
}

// A fixed-host manifest names a host, not the API root. TMDB builds all
// paths relative to its v3 base. Apply this when saving and when invoking
// existing connections, leaving custom endpoints and credential hosts alone.
func pluginAPIEndpoint(pluginID, endpoint string) string {
	if pluginID == storage.MetadataTMDBPluginID && strings.EqualFold(strings.TrimRight(endpoint, "/"), "https://api.themoviedb.org") {
		return "https://api.themoviedb.org/3"
	}
	return endpoint
}

// pluginConnectionEndpoint is the administrator's base URL for a plugin that
// declares one, and otherwise an https URL on one of the plugin's own hosts
// (its first host when none is given).
func pluginConnectionEndpoint(plugin extensions.MetadataProviderPlugin, raw string, localNetwork bool) (string, bool) {
	raw = strings.TrimSpace(raw)
	if plugin.AdministratorBaseURL && localNetwork {
		return extensionbroker.ParseLocalProviderBaseURL(raw)
	}
	if plugin.AdministratorBaseURL {
		return extensionbroker.ParseProviderBaseURL(raw)
	}
	if plugin.ProviderEndpointHosts || len(plugin.AllowedHosts) == 0 {
		return "", false
	}
	if raw == "" {
		return "https://" + plugin.AllowedHosts[0], true
	}
	parsed, err := url.Parse(raw)
	if err != nil || len(raw) > 2048 || parsed.Scheme != "https" || parsed.User != nil || parsed.Fragment != "" ||
		parsed.Port() != "" || !slices.Contains(plugin.AllowedHosts, strings.ToLower(parsed.Hostname())) {
		return "", false
	}
	return raw, true
}

// createPluginConnection stores the connection in one library, under a key
// no other provider in that library uses.
func (service *ProviderSetupService) createPluginConnection(ctx context.Context, libraryID string,
	request ProviderSetupRequest, actor string) (storage.MetadataProvider, error) {
	repository, ok := service.repository.(PluginConnectionRepository)
	if !ok {
		return storage.MetadataProvider{}, ErrProviderSetupInvalid
	}
	connection, err := service.pluginConnectionFor(ctx, request)
	if err != nil {
		return storage.MetadataProvider{}, err
	}
	existing, err := repository.ListMetadataProviders(ctx, libraryID)
	if err != nil {
		return storage.MetadataProvider{}, err
	}
	key := pluginConnectionKey(connection.plugin.ID, existing)
	if key == "" {
		return storage.MetadataProvider{}, ErrProviderSetupInvalid
	}
	name := strings.TrimSpace(connection.plugin.Name)
	if name == "" {
		name = connection.plugin.ID
	}
	profile := storage.MetadataContentProfileUnspecified
	if (storage.MetadataProvider{Adapter: storage.MetadataProviderAdapterPlugin, PluginID: connection.plugin.ID, Name: name}).Capabilities().GeneralContentOnly {
		if !request.AcceptTerms {
			return storage.MetadataProvider{}, ErrProviderSetupInvalid
		}
		profile = storage.MetadataContentProfileGeneral
	}
	if suffix := strings.TrimPrefix(key, pluginConnectionKey(connection.plugin.ID, nil)); suffix != "" {
		name += " " + strings.TrimPrefix(suffix, "-")
	}
	version := strings.TrimSpace(connection.plugin.Version)
	if version == "" {
		version = "plugin"
	}
	now := time.Now().UTC()
	var terms *time.Time
	if request.AcceptTerms {
		terms = &now
	}
	settings := storage.MetadataProviderConnectionSettings{Options: connection.options}
	if connection.localNetwork {
		// The administrator confirmed the local-network warning.
		settings.LocalNetworkConfirmedAt = &now
	}
	approvals := []string{}
	if connection.plugin.AdministratorBaseURL {
		// The administrator entered this URL, which approves its host.
		parsed, _ := url.Parse(connection.endpoint)
		approvals = append(approvals, strings.ToLower(parsed.Hostname()))
	}
	var seal storage.MetadataProviderCredentialSealer
	if connection.apiKey != "" {
		if service.vault == nil {
			return storage.MetadataProvider{}, ErrSecretUnavailable
		}
		seal = func(reference, host string) (string, string, error) {
			return service.vault.SealForReferenceAndHost(reference, host, connection.apiKey)
		}
	}
	fields := append([]string(nil), pluginConnectionFields...)
	var imageHosts []string
	if connection.plugin.ID == storage.MetadataTMDBPluginID {
		fields = append(fields, "poster_path")
		if request.IncludeImages {
			fields = tmdbArtworkFields(fields)
			imageHosts = []string{"image.tmdb.org"}
			approvals = append(approvals, imageHosts...)
		}
	}
	return repository.CreateSealedMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: libraryID, Key: key, Name: name, Version: version, Adapter: storage.MetadataProviderAdapterPlugin,
		PluginID: connection.plugin.ID, ContentProfile: profile, Endpoint: connection.endpoint,
		AllowedFields: fields, ImageHosts: imageHosts, AutoGalleryPull: request.IncludeImages, HostApprovals: approvals, Timeout: 15 * time.Second,
		MaxResultBytes: 1 << 20, RequestBudget: 25, RefreshIntervalHours: 24, TermsAcceptedAt: terms,
		RefreshPolicy: storage.MetadataRefreshPolicyOnInterest, Connection: settings,
	}, seal, actor)
}

// pluginConnectionKey is "plugin-<name>" for the plugin's last ID segment,
// with "-2" to "-20" added while existing providers use the key.
func pluginConnectionKey(pluginID string, existing []storage.MetadataProvider) string {
	segment := pluginID[strings.LastIndex(pluginID, ".")+1:]
	base := "plugin-" + strings.Trim(pluginKeyPattern.ReplaceAllString(strings.ToLower(segment), "-"), "-")
	if len(base) > 100 || base == "plugin-" {
		return ""
	}
	used := make(map[string]struct{}, len(existing))
	for _, provider := range existing {
		used[provider.Key] = struct{}{}
	}
	for number := 1; number <= 20; number++ {
		key := base
		if number > 1 {
			key += "-" + strconv.Itoa(number)
		}
		if _, taken := used[key]; !taken {
			return key
		}
	}
	return ""
}
