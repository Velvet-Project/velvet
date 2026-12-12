package metadata_test

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/metadata"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"
)

type pluginConnectionRepositoryStub struct {
	setupRepositoryStub
	existing []storage.MetadataProvider
	params   storage.CreateMetadataProviderParams
	sealed   bool
}

func (repository *pluginConnectionRepositoryStub) ListMetadataProviders(context.Context, string) ([]storage.MetadataProvider, error) {
	return repository.existing, nil
}

func (repository *pluginConnectionRepositoryStub) CreateSealedMetadataProvider(_ context.Context, params storage.CreateMetadataProviderParams,
	seal storage.MetadataProviderCredentialSealer, _ string) (storage.MetadataProvider, error) {
	repository.params, repository.sealed = params, seal != nil
	if seal != nil {
		if _, _, err := seal("stored:00000000-0000-4000-8000-000000000002", "media.example.com"); err != nil {
			return storage.MetadataProvider{}, err
		}
	}
	return storage.MetadataProvider{ID: "provider-2", Key: params.Key, Name: params.Name, Endpoint: params.Endpoint}, nil
}

func pluginConnectionService(t *testing.T, status extensions.MetadataProviderPlugin) (*metadata.ProviderSetupService,
	*pluginConnectionRepositoryStub, *setupTransport) {
	t.Helper()
	vault, err := metadata.NewCredentialVault(&credentialRepositoryStub{}, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	repository, transport := &pluginConnectionRepositoryStub{}, &setupTransport{}
	service := metadata.NewProviderSetupService(repository, vault, &http.Client{Transport: transport})
	plugins := readyPlugin()
	plugins.status = status
	service.SetPlugins(plugins)
	return service, repository, transport
}

func TestPluginConnectionFollowsTheManifest(t *testing.T) {
	selfHosted := extensions.MetadataProviderPlugin{ID: "app.velvetproject.metadata.self-hosted", Name: "Self Hosted", Version: "0.1.0",
		State: extensions.MetadataPluginReady, ProviderEndpointHosts: true, AdministratorBaseURL: true,
		CredentialHandles: []string{"provider-key"}}
	service, repository, transport := pluginConnectionService(t, selfHosted)
	request := metadata.ProviderSetupRequest{Preset: metadata.ProviderPresetPlugin, PluginID: selfHosted.ID,
		APIKey: "instance-key", Endpoint: "https://Media.Example.com/app/"}
	if err := service.TestCredential(context.Background(), request); err != nil {
		t.Fatalf("setup test: %v", err)
	}
	repository.existing = []storage.MetadataProvider{{Key: "plugin-self-hosted"}}
	created, err := service.Create(context.Background(), "library-1", request, "metadata-admin")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	params := repository.params
	if created.Key != "plugin-self-hosted-2" || params.Name != "Self Hosted 2" || params.Endpoint != "https://media.example.com/app" ||
		params.PluginID != selfHosted.ID || params.Adapter != storage.MetadataProviderAdapterPlugin || !repository.sealed ||
		len(params.HostApprovals) != 1 || params.HostApprovals[0] != "media.example.com" || len(params.ImageHosts) != 0 ||
		len(transport.requests) != 0 {
		t.Fatalf("unexpected connection: %#v %#v", created, params)
	}
	for _, bad := range []metadata.ProviderSetupRequest{
		{Preset: metadata.ProviderPresetPlugin, PluginID: selfHosted.ID, Endpoint: "https://media.example.com"},
		{Preset: metadata.ProviderPresetPlugin, PluginID: selfHosted.ID, APIKey: "k", Endpoint: "http://media.example.com"},
		{Preset: metadata.ProviderPresetPlugin, PluginID: selfHosted.ID, APIKey: "k", Endpoint: "https://10.1.2.3"},
		{Preset: metadata.ProviderPresetPlugin, PluginID: selfHosted.ID, APIKey: "k", Endpoint: "https://media.example.com:8989"},
		{Preset: metadata.ProviderPresetPlugin, PluginID: selfHosted.ID, APIKey: "k", Endpoint: "https://media.example.com",
			IncludeImages: true},
		{Preset: metadata.ProviderPresetPlugin, APIKey: "k", Endpoint: "https://media.example.com"},
		{Preset: metadata.ProviderPresetStashDB, PluginID: selfHosted.ID, APIKey: "k"},
	} {
		if err := service.TestCredential(context.Background(), bad); !errors.Is(err, metadata.ErrProviderSetupInvalid) {
			t.Fatalf("%#v: err = %v", bad, err)
		}
	}
}

func TestPluginConnectionOnAFixedHostPlugin(t *testing.T) {
	fixed := extensions.MetadataProviderPlugin{ID: "app.velvetproject.metadata.fixed", Name: "Fixed", Version: "0.1.0",
		State: extensions.MetadataPluginReady, AllowedHosts: []string{"api.example.com"}}
	service, repository, _ := pluginConnectionService(t, fixed)
	if _, err := service.Create(context.Background(), "library-1", metadata.ProviderSetupRequest{Preset: metadata.ProviderPresetPlugin,
		PluginID: fixed.ID}, "metadata-admin"); err != nil {
		t.Fatalf("keyless create: %v", err)
	}
	if repository.params.Endpoint != "https://api.example.com" || repository.sealed || len(repository.params.HostApprovals) != 0 ||
		repository.params.Key != "plugin-fixed" {
		t.Fatalf("unexpected keyless connection: %#v", repository.params)
	}
	for _, bad := range []metadata.ProviderSetupRequest{
		{Preset: metadata.ProviderPresetPlugin, PluginID: fixed.ID, APIKey: "unused"},
		{Preset: metadata.ProviderPresetPlugin, PluginID: fixed.ID, Endpoint: "https://elsewhere.example.com"},
	} {
		if err := service.TestCredential(context.Background(), bad); !errors.Is(err, metadata.ErrProviderSetupInvalid) {
			t.Fatalf("%#v: err = %v", bad, err)
		}
	}
	notReady := fixed
	notReady.State = extensions.MetadataPluginDisabled
	service, _, _ = pluginConnectionService(t, notReady)
	if err := service.TestCredential(context.Background(), metadata.ProviderSetupRequest{Preset: metadata.ProviderPresetPlugin,
		PluginID: fixed.ID}); !errors.Is(err, metadata.ErrPluginUnavailable) {
		t.Fatalf("a disabled plugin was accepted: %v", err)
	}
}

func TestPluginConnectionStoresAKeyTheVaultResolvesForItsHost(t *testing.T) {
	database, err := storage.Open(context.Background(), storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	vault, err := metadata.NewCredentialVault(database, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	service := metadata.NewProviderSetupService(database, vault, nil)
	plugins := readyPlugin()
	plugins.status = extensions.MetadataProviderPlugin{ID: "app.velvetproject.metadata.self-hosted", Name: "Self Hosted", Version: "0.1.0",
		State: extensions.MetadataPluginReady, ProviderEndpointHosts: true, AdministratorBaseURL: true,
		CredentialHandles: []string{"provider-key"}}
	service.SetPlugins(plugins)
	request := metadata.ProviderSetupRequest{Preset: metadata.ProviderPresetPlugin, PluginID: plugins.status.ID,
		APIKey: "instance-key", Endpoint: "https://media.example.com/app"}
	first, err := service.Create(context.Background(), storage.DefaultLibraryID, request, "metadata-admin")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	second, err := service.Create(context.Background(), storage.DefaultLibraryID, request, "metadata-admin")
	if err != nil || second.Key == first.Key {
		t.Fatalf("second connection: %#v %v", second, err)
	}
	if !first.OutboundEnabled || first.ContentProfile != storage.MetadataContentProfileUnspecified {
		t.Fatalf("unexpected policy: %#v", first)
	}
	key, err := vault.ResolveForProvider(context.Background(), first.SecretReference, first.Endpoint)
	if err != nil || key != "instance-key" {
		t.Fatalf("stored key = %q, %v", key, err)
	}
	if _, err := vault.ResolveForProvider(context.Background(), first.SecretReference, "https://other.example.com"); err == nil {
		t.Fatal("the key resolved for another host")
	}
	endpoint, images := first.ApprovedProviderHosts()
	if endpoint != "media.example.com" || len(images) != 0 {
		t.Fatalf("approved hosts = %q %v", endpoint, images)
	}
}

func TestTMDBPluginConnectionUsesV3APIBase(t *testing.T) {
	plugin := extensions.MetadataProviderPlugin{ID: storage.MetadataTMDBPluginID, Name: "TMDB", Version: "0.1.1",
		State: extensions.MetadataPluginReady, AllowedHosts: []string{"api.themoviedb.org"}, CredentialHandles: []string{"provider-bearer"}}
	service, _, _ := pluginConnectionService(t, plugin)
	for _, endpoint := range []string{"", "https://api.themoviedb.org/", "https://api.themoviedb.org/3"} {
		created, err := service.Create(context.Background(), "library-1", metadata.ProviderSetupRequest{Preset: metadata.ProviderPresetPlugin, PluginID: plugin.ID, AcceptTerms: true, APIKey: "fixture-key", Endpoint: endpoint}, "operator")
		if err != nil || created.Endpoint != "https://api.themoviedb.org/3" {
			t.Fatalf("input %q: endpoint=%q err=%v", endpoint, created.Endpoint, err)
		}
	}
}

func TestGeneralContentPluginConnectionSavesAfterConfirmation(t *testing.T) {
	for _, pluginID := range []string{storage.MetadataTMDBPluginID, storage.MetadataOMDbPluginID} {
		t.Run(pluginID, func(t *testing.T) {
			database := storagetest.Open(t)
			vault, err := metadata.NewCredentialVault(database, []byte("0123456789abcdef0123456789abcdef"))
			if err != nil {
				t.Fatal(err)
			}
			service := metadata.NewProviderSetupService(database, vault, nil)
			plugins := readyPlugin()
			plugins.status = extensions.MetadataProviderPlugin{ID: pluginID, Name: "General Metadata", Version: "0.1.1",
				State: extensions.MetadataPluginReady, AllowedHosts: []string{"api.example.com"}, CredentialHandles: []string{"provider-key"}}
			service.SetPlugins(plugins)
			request := metadata.ProviderSetupRequest{Preset: metadata.ProviderPresetPlugin, PluginID: pluginID, APIKey: "fixture-key"}
			if err := service.TestCredential(context.Background(), request); err != nil {
				t.Fatalf("plugin readiness check: %v", err)
			}
			if _, err := service.Create(context.Background(), storage.DefaultLibraryID, request, "metadata-admin"); err == nil {
				t.Fatal("saved a general-content provider without confirmation")
			}
			request.AcceptTerms = true
			created, err := service.Create(context.Background(), storage.DefaultLibraryID, request, "metadata-admin")
			if err != nil {
				t.Fatalf("confirmed plugin connection must save: %v", err)
			}
			stored, err := database.GetMetadataProvider(context.Background(), created.ID)
			if err != nil || stored.ContentProfile != storage.MetadataContentProfileGeneral || stored.TermsAcceptedAt == nil {
				t.Fatalf("saved provider lacks the required content profile or confirmation: %v", err)
			}
		})
	}
}

func localNetworkPlugin() extensions.MetadataProviderPlugin {
	return extensions.MetadataProviderPlugin{ID: "app.velvetproject.metadata.self-hosted", Name: "Self Hosted", Version: "0.1.0",
		State: extensions.MetadataPluginReady, ProviderEndpointHosts: true, AdministratorBaseURL: true, LocalNetwork: true,
		CredentialHandles: []string{"provider-key"},
		ConnectionOptions: []extensions.ConnectionOption{{Key: "searchUpstream", Label: "Also search online"}}}
}

func TestPluginConnectionOnTheLocalNetworkNeedsTheConfirmation(t *testing.T) {
	service, repository, _ := pluginConnectionService(t, localNetworkPlugin())
	request := metadata.ProviderSetupRequest{Preset: metadata.ProviderPresetPlugin, PluginID: localNetworkPlugin().ID,
		APIKey: "instance-key", Endpoint: "http://192.168.1.20:6969/", LocalNetwork: true, Options: []string{"searchUpstream"}}
	if _, err := service.Create(context.Background(), "library-1", request, "metadata-admin"); err != nil {
		t.Fatalf("create: %v", err)
	}
	params := repository.params
	if params.Endpoint != "http://192.168.1.20:6969" || params.Connection.LocalNetworkConfirmedAt == nil ||
		len(params.Connection.Options) != 1 || params.Connection.Options[0] != "searchUpstream" ||
		len(params.HostApprovals) != 1 || params.HostApprovals[0] != "192.168.1.20" {
		t.Fatalf("unexpected connection: %#v", params)
	}
	unconfirmed := request
	unconfirmed.LocalNetwork = false
	optedOut := localNetworkPlugin()
	optedOut.LocalNetwork = false
	optedOutService, _, _ := pluginConnectionService(t, optedOut)
	if err := optedOutService.TestCredential(context.Background(), request); !errors.Is(err, metadata.ErrProviderSetupInvalid) {
		t.Fatalf("a plugin without the opt-in took a local-network confirmation: %v", err)
	}
	for _, bad := range []metadata.ProviderSetupRequest{
		unconfirmed,
		{Preset: metadata.ProviderPresetPlugin, PluginID: request.PluginID, APIKey: "k", Endpoint: "http://whisparr:6969",
			LocalNetwork: true, Options: []string{"undeclared"}},
		{Preset: metadata.ProviderPresetPlugin, PluginID: request.PluginID, APIKey: "k", Endpoint: "http://whisparr:6969",
			LocalNetwork: true, Options: []string{"searchUpstream", "searchUpstream"}},
		{Preset: metadata.ProviderPresetPlugin, PluginID: request.PluginID, APIKey: "k", Endpoint: "ftp://whisparr", LocalNetwork: true},
		{Preset: metadata.ProviderPresetStashDB, APIKey: "k", LocalNetwork: true},
		{Preset: metadata.ProviderPresetStashDB, APIKey: "k", Options: []string{"searchUpstream"}},
	} {
		if err := service.TestCredential(context.Background(), bad); !errors.Is(err, metadata.ErrProviderSetupInvalid) {
			t.Fatalf("%#v: err = %v", bad, err)
		}
	}
}

func TestPluginConnectionRecordsTheLocalNetworkConfirmation(t *testing.T) {
	database, err := storage.Open(context.Background(), storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	vault, err := metadata.NewCredentialVault(database, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	service := metadata.NewProviderSetupService(database, vault, nil)
	plugins := readyPlugin()
	plugins.status = localNetworkPlugin()
	service.SetPlugins(plugins)
	created, err := service.Create(context.Background(), storage.DefaultLibraryID, metadata.ProviderSetupRequest{
		Preset: metadata.ProviderPresetPlugin, PluginID: plugins.status.ID, APIKey: "instance-key",
		Endpoint: "http://whisparr:6969", LocalNetwork: true, Options: []string{"searchUpstream"}}, "metadata-admin")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	stored, err := database.GetMetadataProvider(context.Background(), created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !stored.Connection.LocalNetwork() || stored.Connection.LocalNetworkConfirmedBy != "metadata-admin" ||
		len(stored.Connection.Options) != 1 || stored.Endpoint != "http://whisparr:6969" {
		t.Fatalf("stored connection = %#v", stored)
	}
	if key, err := vault.ResolveForProvider(context.Background(), stored.SecretReference, stored.Endpoint); err != nil || key != "instance-key" {
		t.Fatalf("stored key = %q, %v", key, err)
	}
	if _, err := database.CreateMetadataProvider(context.Background(), storage.CreateMetadataProviderParams{
		LibraryID: storage.DefaultLibraryID, Key: "plain-http", Name: "Plain", Version: "1", Endpoint: "http://whisparr:6969",
		Adapter: storage.MetadataProviderAdapterPlugin, PluginID: plugins.status.ID, AllowedFields: []string{"title"},
		Timeout: 5_000_000_000, MaxResultBytes: 1 << 20, RequestBudget: 5, RefreshIntervalHours: 24,
	}); !errors.Is(err, storage.ErrMetadataProviderInvalid) {
		t.Fatalf("an http endpoint without the confirmation was stored: %v", err)
	}
}
