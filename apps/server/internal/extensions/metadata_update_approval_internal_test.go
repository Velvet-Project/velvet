package extensions

import "testing"

// A saved TMDB v3 API Key while the plugin's update that can send
// it is still awaiting review is refused before anything is sent,
// as approval-required, rather than going out as Bearer and coming back as a
// bare authentication failure. A token, a plugin with no such update, and an
// approved update are unaffected, so no other plugin's 32-character
// credential is ever refused. It catches the check reading the wrong
// manifest, or refusing more than this one case. In memory, under a
// millisecond.
func TestAnAPIKeyWaitsForTheUpdateThatCanSendIt(t *testing.T) {
	const apiKey, token = "0123456789abcdef0123456789abcdef", "eyJfake.token.value"
	tmdb := func(handles ...string) Manifest {
		return Manifest{ID: "app.velvetproject.metadata.tmdb", Name: "TMDB Metadata", Version: "0.0.0",
			HTTPBroker: &HTTPBrokerDeclaration{CredentialHandles: handles}}
	}
	staged := Installation{Manifest: tmdb(MetadataCredentialBearer),
		PendingUpdate: &PendingUpdate{Manifest: tmdb(MetadataCredentialBearer, MetadataCredentialQueryAPIKey)}}
	plugin := metadataProviderPlugin(staged)
	if len(plugin.PendingCredentialHandles) != 2 {
		t.Fatalf("staged update handles = %v, want the update's two", plugin.PendingCredentialHandles)
	}
	for _, test := range []struct {
		name       string
		plugin     MetadataProviderPlugin
		credential string
		want       bool
	}{
		{"an API Key with the update staged", plugin, apiKey, true},
		{"a token with the update staged", plugin, token, false},
		{"no credential", plugin, "", false},
		{"an API Key and no staged update", metadataProviderPlugin(Installation{Manifest: tmdb(MetadataCredentialBearer)}),
			apiKey, false},
		{"an API Key once approved", metadataProviderPlugin(Installation{
			Manifest: tmdb(MetadataCredentialBearer, MetadataCredentialQueryAPIKey)}), apiKey, false},
	} {
		if got := needsUpdateApproval(test.plugin, test.credential); got != test.want {
			t.Errorf("%s: needs update approval = %t, want %t", test.name, got, test.want)
		}
	}
}
