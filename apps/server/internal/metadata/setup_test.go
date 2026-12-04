package metadata_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/metadata"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

type setupTransport struct{ requests []*http.Request }

func (transport *setupTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	transport.requests = append(transport.requests, request.Clone(request.Context()))
	body := `{"data":{"__typename":"Query"}}`
	if request.URL.Hostname() == "api.themoviedb.org" {
		body = `{"success":true,"status_code":1,"status_message":"Success."}`
	}
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
}

type setupRepositoryStub struct {
	created           storage.CreateMetadataProviderParams
	actor             string
	nonce, ciphertext string
}

func (repository *setupRepositoryStub) UpsertMetadataProviderConnection(_ context.Context,
	params storage.CreateMetadataProviderParams, seal storage.MetadataProviderCredentialSealer, actor string) (storage.MetadataProvider, error) {
	var err error
	repository.nonce, repository.ciphertext, err = seal("stored:00000000-0000-4000-8000-000000000001", "theporndb.net")
	if err != nil {
		return storage.MetadataProvider{}, err
	}
	repository.created = params
	repository.actor = actor
	return storage.MetadataProvider{ID: "provider-1", LibraryID: params.LibraryID, Key: params.Key,
		Name: params.Name, Endpoint: params.Endpoint, OutboundEnabled: true}, nil
}

func TestProviderSetupUsesOfficialDefaultsAndWriteOnlyCredentials(t *testing.T) {
	repository := &setupRepositoryStub{}
	vault, err := metadata.NewCredentialVault(&credentialRepositoryStub{}, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("create vault: %v", err)
	}
	transport := &setupTransport{}
	service := metadata.NewProviderSetupService(repository, vault, &http.Client{Transport: transport})
	provider, err := service.Create(context.Background(), "library-1", metadata.ProviderSetupRequest{
		Preset: metadata.ProviderPresetThePornDB, APIKey: "private-key", IncludeFingerprints: true,
		IncludeImages: true,
	}, "metadata-admin")
	if err != nil {
		t.Fatalf("setup provider: %v", err)
	}
	if provider.Name != "ThePornDB" || provider.Endpoint != "https://theporndb.net/graphql" || !provider.OutboundEnabled {
		t.Fatalf("unexpected provider: %#v", provider)
	}
	if len(transport.requests) != 1 || transport.requests[0].Header.Get("ApiKey") != "private-key" ||
		!strings.HasPrefix(repository.ciphertext, "v2:") || repository.created.SecretReference != "" || !repository.created.IncludeFingerprints ||
		!repository.created.AutoGalleryPull || repository.actor != "metadata-admin" {
		t.Fatalf("credential was not confined to the setup boundary: %#v", transport.requests)
	}
	for _, field := range []string{"aliases", "urls", "images", "disambiguation", "gender", "birth_date", "death_date",
		"ethnicity", "country", "eye_color", "hair_color", "height_cm", "cup_size", "band_size", "waist_size",
		"hip_size", "breast_type", "career_start_year", "career_end_year", "tattoos", "piercings",
		"performer_image_set", "studio_image_set", "scene_image_set"} {
		if !containsString(repository.created.AllowedFields, field) {
			t.Fatalf("performer enrichment field %q was not enabled: %#v", field, repository.created)
		}
	}
	if !containsString(repository.created.ImageHosts, "theporndb.net") &&
		!containsString(repository.created.ImageHosts, "cdn.theporndb.net") {
		t.Fatalf("provider image hosts were not constrained: %#v", repository.created.ImageHosts)
	}
}

func TestProviderEndpointChangeRequiresCredentialReentry(t *testing.T) {
	service := metadata.NewProviderSetupService(&setupRepositoryStub{}, mustCredentialVault(t), &http.Client{Transport: &setupTransport{}})
	if _, err := service.Create(context.Background(), "library-1", metadata.ProviderSetupRequest{
		Preset: metadata.ProviderPresetThePornDB, APIKey: "private-key",
	}, "metadata-admin"); err != nil {
		t.Fatalf("create provider: %v", err)
	}
	if _, err := service.Create(context.Background(), "library-1", metadata.ProviderSetupRequest{
		Preset: metadata.ProviderPresetThePornDB, Endpoint: "https://theporndb.net/new-path",
	}, "metadata-admin"); !errors.Is(err, metadata.ErrProviderSetupInvalid) {
		t.Fatalf("update endpoint without credential = %v, want invalid setup", err)
	}
}

// Connecting a preset searches existing scenes only when the operator asks;
// a reconnect that does not ask searches nothing.
func TestProviderSetupSearchesExistingScenesOnlyWhenAsked(t *testing.T) {
	for _, searchExisting := range []bool{false, true} {
		repository := &setupRepositoryStub{}
		service := metadata.NewProviderSetupService(repository, mustCredentialVault(t), &http.Client{Transport: &setupTransport{}})
		if _, err := service.Create(context.Background(), "library-1", metadata.ProviderSetupRequest{
			Preset: metadata.ProviderPresetThePornDB, APIKey: "private-key", SearchExisting: searchExisting,
		}, "metadata-admin"); err != nil {
			t.Fatalf("setup provider: %v", err)
		}
		if repository.created.SearchExisting != searchExisting {
			t.Fatalf("searchExisting %v reached the connection as %v", searchExisting, repository.created.SearchExisting)
		}
	}
}

func mustCredentialVault(t *testing.T) *metadata.CredentialVault {
	t.Helper()
	vault, err := metadata.NewCredentialVault(&credentialRepositoryStub{}, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("create vault: %v", err)
	}
	return vault
}

func TestTMDBCredentialsCanBeTestedBeforeTermsAcceptance(t *testing.T) {
	repository := &setupRepositoryStub{}
	vault, err := metadata.NewCredentialVault(&credentialRepositoryStub{}, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("create vault: %v", err)
	}
	transport := &setupTransport{}
	service := metadata.NewProviderSetupService(repository, vault, &http.Client{Transport: transport})
	if err := service.TestCredential(context.Background(), metadata.ProviderSetupRequest{
		Preset: metadata.ProviderPresetTMDB, APIKey: "tmdb-key",
	}); err != nil {
		t.Fatalf("test TMDB credential before accepting terms: %v", err)
	}
	if _, err := service.Create(context.Background(), "library-1", metadata.ProviderSetupRequest{
		Preset: metadata.ProviderPresetTMDB, APIKey: "tmdb-key",
	}, "metadata-admin"); !errors.Is(err, metadata.ErrProviderSetupInvalid) {
		t.Fatalf("create TMDB provider without terms = %v, want invalid setup", err)
	}
	if _, err := service.Create(context.Background(), "library-1", metadata.ProviderSetupRequest{
		Preset: metadata.ProviderPresetTMDB, APIKey: "tmdb-key", AcceptTerms: true,
	}, "metadata-admin"); err != nil {
		t.Fatalf("create TMDB provider: %v", err)
	}
	if repository.created.Adapter != storage.MetadataProviderAdapterPlugin ||
		repository.created.PluginID != storage.MetadataTMDBPluginID ||
		repository.created.ContentProfile != storage.MetadataContentProfileGeneral ||
		strings.Join(repository.created.HostApprovals, ",") != "api.themoviedb.org" ||
		repository.created.Version != "tmdb-v3-credits-v1" ||
		!containsString(repository.created.AllowedFields, "studio") ||
		!containsString(repository.created.AllowedFields, "performers") {
		t.Fatalf("TMDB identity contract was not versioned: %#v", repository.created)
	}
}

func TestFansDBUsesTheStashBoxPluginAndOfficialEndpoint(t *testing.T) {
	repository := &setupRepositoryStub{}
	vault, err := metadata.NewCredentialVault(&credentialRepositoryStub{}, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("create vault: %v", err)
	}
	service := metadata.NewProviderSetupService(repository, vault, &http.Client{Transport: &setupTransport{}})
	provider, err := service.Create(context.Background(), "library-1", metadata.ProviderSetupRequest{
		Preset: metadata.ProviderPresetFansDB, APIKey: "fansdb-key", IncludeImages: true,
	}, "metadata-admin")
	if err != nil {
		t.Fatalf("create FansDB provider: %v", err)
	}
	if provider.Name != "FansDB" || provider.Endpoint != "https://fansdb.cc/graphql" ||
		repository.created.Adapter != storage.MetadataProviderAdapterPlugin ||
		repository.created.PluginID != storage.MetadataStashBoxPluginID ||
		!containsString(repository.created.ImageHosts, "fansdb.cc") {
		t.Fatalf("FansDB did not use the stash-box plugin on its official endpoint: %#v, %#v", provider, repository.created)
	}
	if strings.Join(repository.created.HostApprovals, ",") != "fansdb.cc,images.fansdb.cc,cdn.fansdb.cc" {
		t.Fatalf("the preset did not approve its own hosts: %#v", repository.created.HostApprovals)
	}
}

func containsString(values []string, expected string) bool {
	for _, value := range values {
		if value == expected {
			return true
		}
	}
	return false
}

func TestProviderSetupRevealsOnlyTheRequestedStoredCredential(t *testing.T) {
	repository := &credentialRepositoryStub{}
	vault, err := metadata.NewCredentialVault(repository, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("create vault: %v", err)
	}
	repository.nonce, repository.ciphertext, err = vault.Seal("saved-provider-key")
	if err != nil {
		t.Fatalf("seal provider key: %v", err)
	}
	service := metadata.NewProviderSetupService(&setupRepositoryStub{}, vault, nil)
	credential, err := service.RevealCredential(context.Background(), storage.MetadataProvider{
		ID: "00000000-0000-4000-8000-000000000001", SecretReference: "stored:00000000-0000-4000-8000-000000000001",
	})
	if err != nil || credential != "saved-provider-key" {
		t.Fatalf("reveal provider credential = %q, %v", credential, err)
	}
}

func TestTimestampTradeSetupConnectsThePluginBackedProvider(t *testing.T) {
	repository := &setupRepositoryStub{}
	vault, err := metadata.NewCredentialVault(&credentialRepositoryStub{}, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("create vault: %v", err)
	}
	transport := &setupTransport{}
	service := metadata.NewProviderSetupService(repository, vault, &http.Client{Transport: transport})
	request := metadata.ProviderSetupRequest{Preset: metadata.ProviderPresetTimestampTrade, APIKey: "public"}
	if err := service.TestCredential(context.Background(), request); !errors.Is(err, metadata.ErrPluginUnavailable) {
		t.Fatalf("setup test passed without the plugin: %v", err)
	}
	if _, err := service.Create(context.Background(), "library-1", request, "metadata-admin"); err != nil {
		t.Fatalf("a provider that needs its plugin could not be saved: %v", err)
	}
	created := repository.created
	if created.Adapter != storage.MetadataProviderAdapterPlugin || created.PluginID != storage.MetadataTimestampTradePluginID ||
		created.Key != "timestamp_trade" || created.Endpoint != "https://timestamp.trade" ||
		strings.Join(created.AllowedFields, ",") != "marker_set" || created.IncludeFingerprints || created.AutoGalleryPull ||
		len(transport.requests) != 0 {
		t.Fatalf("timestamp.trade was not set up as its plugin-backed provider: %#v", created)
	}
	plugins := readyPlugin()
	plugins.status.ID = storage.MetadataTimestampTradePluginID
	service.SetPlugins(plugins)
	if err := service.TestCredential(context.Background(), request); err != nil {
		t.Fatalf("setup test failed with the plugin ready: %v", err)
	}
	if status, err := service.PluginStatus(context.Background(), storage.MetadataProvider{Adapter: created.Adapter,
		PluginID: created.PluginID}); err != nil || status == nil || status.State != "ready" {
		t.Fatalf("plugin readiness was not reported: %#v %v", status, err)
	}
}

func TestKeylessPresetsAcceptAnEmptyAPIKey(t *testing.T) {
	vault, err := metadata.NewCredentialVault(&credentialRepositoryStub{}, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("create vault: %v", err)
	}
	for preset, pluginID := range map[metadata.ProviderPreset]string{
		metadata.ProviderPresetTimestampTrade: storage.MetadataTimestampTradePluginID,
		metadata.ProviderPresetBabepedia:      storage.MetadataBabepediaPluginID,
		metadata.ProviderPresetBoobpedia:      storage.MetadataBoobpediaPluginID,
	} {
		service := metadata.NewProviderSetupService(&setupRepositoryStub{}, vault, &http.Client{Transport: &setupTransport{}})
		plugins := readyPlugin()
		plugins.status.ID = pluginID
		service.SetPlugins(plugins)
		if err := service.TestCredential(context.Background(), metadata.ProviderSetupRequest{Preset: preset}); err != nil {
			t.Fatalf("%s rejected an empty API key: %v", preset, err)
		}
	}
	service := metadata.NewProviderSetupService(&setupRepositoryStub{}, vault, &http.Client{Transport: &setupTransport{}})
	if err := service.TestCredential(context.Background(), metadata.ProviderSetupRequest{
		Preset: metadata.ProviderPresetStashDB}); !errors.Is(err, metadata.ErrProviderSetupInvalid) {
		t.Fatalf("stashdb accepted an empty API key: %v", err)
	}
}

func TestBabepediaSetupConnectsTheWebsitePlugin(t *testing.T) {
	vault, err := metadata.NewCredentialVault(&credentialRepositoryStub{}, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("create vault: %v", err)
	}
	for preset, want := range map[metadata.ProviderPreset]struct{ pluginID, host, endpoint, name string }{
		metadata.ProviderPresetBabepedia: {storage.MetadataBabepediaPluginID, "www.babepedia.com", "https://www.babepedia.com", "Babepedia"},
		metadata.ProviderPresetBoobpedia: {storage.MetadataBoobpediaPluginID, "www.boobpedia.com", "https://www.boobpedia.com", "Boobpedia"},
	} {
		repository := &setupRepositoryStub{}
		transport := &setupTransport{}
		service := metadata.NewProviderSetupService(repository, vault, &http.Client{Transport: transport})
		request := metadata.ProviderSetupRequest{Preset: preset}
		if _, err := service.Create(context.Background(), "library-1", request, "metadata-admin"); !errors.Is(err, metadata.ErrPluginUnavailable) {
			t.Fatalf("%s was saved without its plugin: %v", preset, err)
		}
		plugins := readyPlugin()
		plugins.status.ID = want.pluginID
		plugins.status.IdentityURLs = []string{"https://" + want.host + "/babe/{id}"}
		service.SetPlugins(plugins)
		if _, err := service.Create(context.Background(), "library-1", request, "metadata-admin"); err != nil {
			t.Fatalf("%s setup failed: %v", preset, err)
		}
		created := repository.created
		if created.Adapter != storage.MetadataProviderAdapterPlugin || created.PluginID != want.pluginID ||
			created.Key != string(preset) || created.Name != want.name || created.Endpoint != want.endpoint ||
			created.RefreshPolicy != storage.MetadataRefreshPolicyOnInterest || created.RefreshIntervalHours != 168 ||
			created.MaxResultBytes != 1<<20 || created.RequestBudget != 4 || !created.AutoGalleryPull ||
			created.ContentProfile != storage.MetadataContentProfileAdult || created.IncludeFingerprints ||
			strings.Join(created.ImageHosts, ",") != want.host ||
			strings.Join(created.IdentityURLs, ",") != "https://"+want.host+"/babe/{id}" ||
			len(transport.requests) != 0 {
			t.Fatalf("%s was not set up as its website plugin provider: %#v", preset, created)
		}
		fields := map[string]bool{}
		for _, field := range created.AllowedFields {
			fields[field] = true
		}
		if !fields["external_alias"] || !fields["performer_image_set"] || !fields["image_set_refs"] || fields["fingerprints"] {
			t.Fatalf("%s allowed fields = %v", preset, created.AllowedFields)
		}
		if _, err := service.Create(context.Background(), "library-1", metadata.ProviderSetupRequest{Preset: preset,
			IncludeFingerprints: true}, "metadata-admin"); !errors.Is(err, metadata.ErrProviderSetupInvalid) {
			t.Fatalf("%s accepted fingerprints: %v", preset, err)
		}
		if _, err := service.Create(context.Background(), "library-1", metadata.ProviderSetupRequest{Preset: preset,
			Endpoint: "https://evil.example"}, "metadata-admin"); !errors.Is(err, metadata.ErrProviderSetupInvalid) {
			t.Fatalf("%s accepted another host: %v", preset, err)
		}
	}
}

func TestJavDBSetupUsesOptionalScenePluginAndBoundedInterestRefresh(t *testing.T) {
	repository := &setupRepositoryStub{}
	vault, err := metadata.NewCredentialVault(&credentialRepositoryStub{}, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	service := metadata.NewProviderSetupService(repository, vault, &http.Client{Transport: &setupTransport{}})
	plugins := readyPlugin()
	plugins.status.ID = "app.velvetproject.metadata.javdb"
	service.SetPlugins(plugins)
	_, err = service.Create(context.Background(), "library-1", metadata.ProviderSetupRequest{Preset: "javdb", IncludeImages: true}, "operator")
	if err != nil {
		t.Fatal(err)
	}
	got := repository.created
	if got.PluginID != "app.velvetproject.metadata.javdb" || got.Endpoint != "https://javdb.com" || got.RequestBudget != 1 || got.RefreshPolicy != storage.MetadataRefreshPolicyOnInterest || got.RefreshIntervalHours != 168 || got.IncludeFingerprints || got.Timeout != 15*time.Second || strings.Join(got.ImageHosts, ",") != "c0.jdbstatic.com" {
		t.Fatalf("unsafe JavDB setup %#v", got)
	}
	if _, err = service.Create(context.Background(), "library-1", metadata.ProviderSetupRequest{Preset: "javdb", Endpoint: "https://evil.example"}, "operator"); !errors.Is(err, metadata.ErrProviderSetupInvalid) {
		t.Fatalf("accepted another endpoint: %v", err)
	}
}

// TMDB's 32-character v3 API Key works as well as its API Read
// Access Token. The credential test sends the key as TMDB's api_key parameter
// with no Authorization header, saving tests it the same way and seals it for
// the plugin, and no setup error ever carries it. It
// catches the key sent as a Bearer token, refused, or quoted in an error. Six
// in-memory round trips, a few milliseconds.
func TestTMDBAPIKeyIsTestedAsTheAPIKeyParameterAndSaved(t *testing.T) {
	vault, err := metadata.NewCredentialVault(&credentialRepositoryStub{}, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("create vault: %v", err)
	}
	for _, apiKey := range []string{
		"0123456789abcdef0123456789abcdef",
		"0123456789ABCDEF0123456789ABCDEF",
		"  0123456789abcdef0123456789abcdef\n",
	} {
		key := strings.TrimSpace(apiKey)
		repository := &setupRepositoryStub{}
		transport := &setupTransport{}
		service := metadata.NewProviderSetupService(repository, vault, &http.Client{Transport: transport})
		request := metadata.ProviderSetupRequest{Preset: metadata.ProviderPresetTMDB, APIKey: apiKey, AcceptTerms: true}
		if err := service.TestCredential(context.Background(), request); err != nil {
			t.Fatalf("test TMDB API Key = %v, want accepted", err)
		}
		if _, err := service.Create(context.Background(), "library-1", request, "metadata-admin"); err != nil {
			t.Fatalf("save TMDB API Key = %v, want saved", err)
		}
		if len(transport.requests) != 2 {
			t.Fatalf("TMDB API Key setup sent %d requests, want 2", len(transport.requests))
		}
		for _, sent := range transport.requests {
			if sent.URL.String() != "https://api.themoviedb.org/3/authentication?api_key="+key ||
				sent.Header.Get("Authorization") != "" {
				t.Fatalf("TMDB API Key was not sent as the api_key parameter: %s %v", sent.URL.Redacted(), sent.Header)
			}
		}
		if repository.created.PluginID != storage.MetadataTMDBPluginID || repository.ciphertext == "" ||
			strings.Contains(repository.ciphertext, key) {
			t.Fatalf("TMDB API Key was not sealed for the plugin: %#v", repository.created)
		}
		// Without terms, setup is refused for the terms, never the key.
		request.AcceptTerms = false
		_, noTermsErr := service.Create(context.Background(), "library-1", request, "metadata-admin")
		if !errors.Is(noTermsErr, metadata.ErrProviderSetupInvalid) || strings.Contains(noTermsErr.Error(), key) {
			t.Fatalf("setup without terms = %v", noTermsErr)
		}
	}
	// A provider that refuses the key, or cannot be reached, is reported
	// without quoting it, although net/http's own error quotes the URL.
	for _, transport := range []http.RoundTripper{statusTransport{status: http.StatusUnauthorized},
		urlQuotingTransport{}} {
		service := metadata.NewProviderSetupService(&setupRepositoryStub{}, vault, &http.Client{Transport: transport})
		err := service.TestCredential(context.Background(), metadata.ProviderSetupRequest{Preset: metadata.ProviderPresetTMDB,
			APIKey: "0123456789abcdef0123456789abcdef"})
		if err == nil || strings.Contains(err.Error(), "0123456789abcdef0123456789abcdef") {
			t.Fatalf("failed credential test = %v", err)
		}
	}
}

// urlQuotingTransport fails the way a dial error does, quoting the URL.
type urlQuotingTransport struct{}

func (urlQuotingTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return nil, errors.New("dial tcp: lookup failed for " + request.URL.String())
}

// Anything that is not exactly 32 hex characters is TMDB's API Read Access
// Token and keeps its Bearer header; other providers keep their ApiKey header
// whatever the key looks like. It catches the kind rule leaking to other
// lengths or other presets. Four in-memory round trips, a few milliseconds.
func TestOnlyATMDBAPIKeyLeavesTheBearerHeader(t *testing.T) {
	vault, err := metadata.NewCredentialVault(&credentialRepositoryStub{}, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("create vault: %v", err)
	}
	transport := &setupTransport{}
	service := metadata.NewProviderSetupService(&setupRepositoryStub{}, vault, &http.Client{Transport: transport})
	for _, request := range []metadata.ProviderSetupRequest{
		// A read access token is a long JWT.
		{Preset: metadata.ProviderPresetTMDB, APIKey: "eyJhbGciOiJIUzI1NiJ9.eyJhdWQiOiJ0ZXN0In0.c2lnbmF0dXJl"},
		// Hex of another length is not TMDB's v3 key shape.
		{Preset: metadata.ProviderPresetTMDB, APIKey: "0123456789abcdef0123456789abcde"},
		{Preset: metadata.ProviderPresetTMDB, APIKey: "0123456789abcdef0123456789abcdef0"},
		// Other providers' keys may be 32 hex characters.
		{Preset: metadata.ProviderPresetStashDB, APIKey: "0123456789abcdef0123456789abcdef"},
	} {
		if err := service.TestCredential(context.Background(), request); err != nil {
			t.Fatalf("test %s credential %q = %v, want accepted", request.Preset, request.APIKey, err)
		}
	}
	if len(transport.requests) != 4 {
		t.Fatalf("credential tests sent %d requests, want 4", len(transport.requests))
	}
	for index, sent := range transport.requests[:3] {
		if sent.URL.RawQuery != "" || !strings.HasPrefix(sent.Header.Get("Authorization"), "Bearer ") {
			t.Fatalf("TMDB token %d did not keep its Bearer header: %s %v", index, sent.URL.Redacted(), sent.Header)
		}
	}
	if stash := transport.requests[3]; stash.URL.RawQuery != "" || stash.Header.Get("ApiKey") == "" ||
		stash.Header.Get("Authorization") != "" {
		t.Fatalf("StashDB key left its ApiKey header: %s %v", stash.URL.Redacted(), stash.Header)
	}
}

type statusTransport struct {
	status int
	err    error
}

func (transport statusTransport) RoundTrip(*http.Request) (*http.Response, error) {
	if transport.err != nil {
		return nil, transport.err
	}
	return &http.Response{StatusCode: transport.status, Body: io.NopCloser(strings.NewReader(`{}`)), Header: make(http.Header)}, nil
}

// A credential test tells a provider refusing the credential (401, 403)
// apart from a provider it could not reach (a network error, a timeout, a
// 5xx), for every provider.
func TestCredentialTestTellsRejectionFromUnreachable(t *testing.T) {
	vault, err := metadata.NewCredentialVault(&credentialRepositoryStub{}, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("create vault: %v", err)
	}
	dial := &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
	for _, preset := range []metadata.ProviderPreset{metadata.ProviderPresetTMDB, metadata.ProviderPresetStashDB} {
		for _, example := range []struct {
			name      string
			transport statusTransport
			want      error
		}{
			{"401", statusTransport{status: http.StatusUnauthorized}, metadata.ErrCredentialRejected},
			{"403", statusTransport{status: http.StatusForbidden}, metadata.ErrCredentialRejected},
			{"500", statusTransport{status: http.StatusInternalServerError}, metadata.ErrProviderUnreachable},
			{"503", statusTransport{status: http.StatusServiceUnavailable}, metadata.ErrProviderUnreachable},
			{"dial error", statusTransport{err: dial}, metadata.ErrProviderUnreachable},
			{"timeout", statusTransport{err: context.DeadlineExceeded}, metadata.ErrProviderUnreachable},
		} {
			service := metadata.NewProviderSetupService(&setupRepositoryStub{}, vault, &http.Client{Transport: example.transport})
			err := service.TestCredential(context.Background(), metadata.ProviderSetupRequest{
				Preset: preset, APIKey: "eyJhbGciOiJIUzI1NiJ9.eyJhdWQiOiJ0ZXN0In0.c2lnbmF0dXJl"})
			if !errors.Is(err, example.want) {
				t.Errorf("%s %s: %v, want %v", preset, example.name, err, example.want)
			}
			other := metadata.ErrCredentialRejected
			if example.want == metadata.ErrCredentialRejected {
				other = metadata.ErrProviderUnreachable
			}
			if errors.Is(err, other) {
				t.Errorf("%s %s: %v also matches %v", preset, example.name, err, other)
			}
		}
	}
}
