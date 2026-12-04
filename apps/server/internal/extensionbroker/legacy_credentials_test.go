package extensionbroker_test

import (
	"context"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/extensionbroker"
)

func TestBindingsForALegacyIDServeThePluginsCurrentID(t *testing.T) {
	t.Setenv("VELVET_PLUGIN_CREDENTIAL_LEGACY", "legacy-secret")
	t.Setenv("VELVET_PLUGIN_CREDENTIAL_CURRENT", "current-secret")
	binding := func(id, reference string) extensionbroker.EnvironmentCredentialBinding {
		return extensionbroker.EnvironmentCredentialBinding{ExtensionID: id, Handle: "provider-api",
			EnvReference: reference, HeaderName: "Authorization"}
	}
	store, err := extensionbroker.NewEnvironmentCredentialStore([]extensionbroker.EnvironmentCredentialBinding{
		binding("app.velvet.metadata.tmdb", "VELVET_PLUGIN_CREDENTIAL_LEGACY"),
		binding("app.velvet.metadata.stashbox", "VELVET_PLUGIN_CREDENTIAL_LEGACY"),
		binding("app.velvetproject.metadata.stashbox", "VELVET_PLUGIN_CREDENTIAL_CURRENT"),
	})
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{
		"app.velvetproject.metadata.tmdb":     "legacy-secret",
		"app.velvetproject.metadata.stashbox": "current-secret",
	} {
		credential, err := store.ResolveExtensionCredential(context.Background(), id, "provider-api")
		if err != nil || credential.HeaderValue != want {
			t.Fatalf("%s: %#v %v", id, credential, err)
		}
	}
	if _, err := store.ResolveExtensionCredential(context.Background(), "app.velvet.metadata.tmdb", "provider-api"); err == nil {
		t.Fatal("the legacy ID still resolves a credential")
	}
}
