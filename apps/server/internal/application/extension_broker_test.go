package application_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/application"
	"github.com/Velvet-Project/velvet-server/internal/buildinfo"
	"github.com/Velvet-Project/velvet-server/internal/config"
	"github.com/Velvet-Project/velvet-server/internal/extensionbroker"
	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"
)

func TestApplicationComposesFailClosedExtensionBroker(t *testing.T) {
	t.Setenv("VELVET_PLUGIN_CREDENTIAL_FIXTURE", "provider-secret")
	app, err := application.NewWithOptions(context.Background(), config.Config{
		HTTPAddress: ":8080", ShutdownTimeout: time.Second, DatabaseDriver: "postgres",
		DatabaseDSN: storagetest.DSN(t), LogLevel: "info",
	}, buildinfo.Info{Version: "test"}, application.Options{
		ExtensionCredentialBindings: []extensionbroker.EnvironmentCredentialBinding{{
			ExtensionID: "app.velvetproject.metadata.tmdb", Handle: "provider-api", EnvReference: "VELVET_PLUGIN_CREDENTIAL_FIXTURE",
			HeaderName: "Authorization", Prefix: "Bearer ",
		}},
	})
	if err != nil {
		t.Fatalf("create application: %v", err)
	}
	t.Cleanup(func() { _ = app.Close() })
	invocation, err := app.ExtensionBroker().Begin(extensionbroker.Policy{ExtensionID: "app.velvetproject.metadata.tmdb",
		AllowedHosts: []string{"api.themoviedb.org"}, AllowedMethods: []string{http.MethodGet}, MaxRequests: 1,
		MaxRequestBytes: 0, MaxResponseBytes: 64, Timeout: time.Second, MaxRedirects: 0})
	if err != nil {
		t.Fatalf("begin broker invocation: %v", err)
	}
	if invocation == nil {
		t.Fatal("application did not compose the extension broker")
	}
}
