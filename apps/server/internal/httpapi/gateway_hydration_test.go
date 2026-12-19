package httpapi_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/catalogread"
	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	jobservice "github.com/Velvet-Project/velvet-server/internal/jobs"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// sceneOpenSpy runs the real lookup on open and reports each call.
type sceneOpenSpy struct {
	*jobservice.Service
	calls chan sceneOpenCall
}

type sceneOpenCall struct {
	account string
	result  jobservice.SceneOpenLookupResult
	err     error
}

func (spy *sceneOpenSpy) QueueSceneOpenLookups(ctx context.Context, sceneID,
	account string) (jobservice.SceneOpenLookupResult, error) {
	result, err := spy.Service.QueueSceneOpenLookups(ctx, sceneID, account)
	spy.calls <- sceneOpenCall{account, result, err}
	return result, err
}

type sourceWarmSpy struct {
	httpapi.PlaybackPlanner
	opens    int
	position int64
}

func (s *sourceWarmSpy) WarmPlaybackSource(_ storage.CanonicalSceneGraph, owner string, position int64) {
	if owner != "" {
		s.opens++
		s.position = position
	}
}

// A scene read the gateway makes with its shared credential and no acting
// account (list hydration, images, similar items) is not an open: it
// queues nothing and leaves the scene unclaimed, so the owner's real open
// right after queues the lookup, charged to that owner.
func TestGatewayHydrationReadIsNotASceneOpen(t *testing.T) {
	ctx := context.Background()
	database, library, scene := createHTTPCatalogFixture(t)
	provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "timestamp.trade", Name: "Timestamp Trade", Version: "1",
		Adapter: storage.MetadataProviderAdapterPlugin, PluginID: storage.MetadataTimestampTradePluginID,
		ContentProfile: storage.MetadataContentProfileAdult, Endpoint: "https://timestamp.trade",
		AllowedFields: []string{"marker_set"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.UpdateMetadataProviderPolicy(ctx, provider.ID, storage.UpdateMetadataProviderPolicyParams{
		OutboundEnabled: true, ContentProfile: storage.MetadataContentProfileAdult}, "operator"); err != nil {
		t.Fatal(err)
	}
	if err := database.DeferMetadataProviderRefresh(ctx, storage.MetadataProviderRefreshTarget{ProviderID: provider.ID,
		LibraryID: library.ID, EntityID: scene.ID, Purpose: "recurring", DueAt: time.Now().Add(-time.Hour).UTC()}); err != nil {
		t.Fatal(err)
	}
	service, err := jobservice.New(database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.Close() })
	spy := &sceneOpenSpy{Service: service, calls: make(chan sceneOpenCall, 8)}
	warm := &sourceWarmSpy{}
	read := func(principal httpapi.Principal, actingAccount string) {
		t.Helper()
		handler := httpapi.NewTestHandler(t, httpapi.Dependencies{Identity: identityResolverStub{principal: principal},
			PlaybackPlanner: warm, Audit: database, Jobs: spy, JobRecords: database, Scenes: database,
			Catalog: catalogread.New(database), ImageGalleries: database, GeneratedAssetRoot: t.TempDir()})
		response := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/api/v1/scenes/"+scene.ID, nil)
		request.Header.Set("Authorization", "Bearer credential")
		request.Header.Set("Velvet-API-Version", "v1")
		if actingAccount != "" {
			request.Header.Set(httpapi.ActingAccountHeader, actingAccount)
		}
		handler.Routes().ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("scene read = %d %s", response.Code, response.Body.String())
		}
	}
	expectNoOpen := func(why string) {
		t.Helper()
		select {
		case call := <-spy.calls:
			t.Fatalf("%s counted as a scene open: %+v", why, call)
		case <-time.After(300 * time.Millisecond):
		}
	}
	gateway := httpapi.Principal{Kind: httpapi.PrincipalDeviceToken, Subject: httpapi.BootstrapDeviceSubject,
		Scopes: []string{"catalog:read"}}
	read(gateway, "")
	expectNoOpen("an unscoped gateway hydration read")
	read(httpapi.Principal{Kind: httpapi.PrincipalDeviceToken, Subject: httpapi.ProtocolServiceSubject,
		Scopes: []string{"catalog:read"}}, "")
	expectNoOpen("an unscoped protocol-service read")
	read(httpapi.Principal{Kind: httpapi.PrincipalDeviceToken, Subject: "automation-service",
		Scopes: []string{"catalog:read"}}, "")
	expectNoOpen("another service credential's read")
	if warm.opens != 0 {
		t.Fatal("hydration warmed a playback source")
	}
	owner := strings.Repeat("c", 64)
	read(gateway, owner)
	if warm.opens != 1 {
		t.Fatal("account scene open did not request warmup")
	}
	select {
	case call := <-spy.calls:
		if call.err != nil || call.account != owner || call.result.Queued != 1 {
			t.Fatalf("the owner's open = %+v; want one lookup queued for the owner", call)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the owner's open queued no lookup")
	}
}
