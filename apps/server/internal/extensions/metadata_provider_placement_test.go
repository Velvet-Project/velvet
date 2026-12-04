package extensions

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"
)

func placedManifest(placement CredentialPlacement) Manifest {
	manifest := metadataFixtureManifest()
	manifest.HTTPBroker.CredentialHandles = []string{"provider-key"}
	manifest.HTTPBroker.CredentialPlacements = []CredentialPlacement{placement}
	return manifest
}

func TestMetadataCredentialPlacementSendsTheKeyWhereTheManifestSays(t *testing.T) {
	for _, test := range []struct {
		name      string
		placement CredentialPlacement
		check     func(*http.Request) bool
	}{
		{"header", CredentialPlacement{Handle: "provider-key", Header: "X-Api-Key"},
			func(request *http.Request) bool {
				return request.Header.Get("X-Api-Key") == "row-secret" && request.URL.RawQuery == ""
			}},
		{"prefixed header", CredentialPlacement{Handle: "provider-key", Header: "Authorization", Prefix: "Token "},
			func(request *http.Request) bool { return request.Header.Get("Authorization") == "Token row-secret" }},
		{"query", CredentialPlacement{Handle: "provider-key", Query: "apikey"},
			func(request *http.Request) bool {
				return request.URL.Query().Get("apikey") == "row-secret" && request.Header.Get("Authorization") == ""
			}},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newMetadataFixture(t, placedManifest(test.placement), []Permission{PermissionHTTPFetch, PermissionProviderCredential})
			result, err := fixture.registry.InvokeMetadataProvider(context.Background(), metadataFixtureID,
				metadataCall("placed", "remote-7", "row-secret"))
			if err != nil || result.Outcome != MetadataOutcomeMatched || len(result.Claims) != 1 {
				t.Fatalf("placed fetch failed: %#v %v", result, err)
			}
			seen := fixture.seen()
			if len(seen) != 1 || !strings.HasPrefix(seen[0].URL.String(), "https://provider.example/lookup/remote-7") || !test.check(seen[0]) {
				t.Fatalf("credential was not placed as declared: %#v", seen)
			}
			if strings.Contains(string(result.Claims[0].Evidence), "row-secret") {
				t.Fatal("the plugin saw the credential")
			}
		})
	}
}

func TestMetadataCredentialPlacementIsOnlyForItsOwnHandle(t *testing.T) {
	store := metadataCredentialStore{extensionID: metadataFixtureID, value: "row-secret",
		placements: []CredentialPlacement{{Handle: "provider-key", Header: "X-Api-Key"}}}
	if _, err := store.ResolveExtensionCredential(context.Background(), metadataFixtureID, "provider-other"); err == nil {
		t.Fatal("an undeclared handle resolved")
	}
	if _, err := store.ResolveExtensionCredential(context.Background(), "app.velvetproject.other", "provider-key"); err == nil {
		t.Fatal("another extension resolved the placement")
	}
	credential, err := store.ResolveExtensionCredential(context.Background(), metadataFixtureID, MetadataCredentialBearer)
	if err != nil || credential.HeaderName != "Authorization" || credential.HeaderValue != "Bearer row-secret" {
		t.Fatalf("a reserved handle changed: %#v %v", credential, err)
	}
}

func TestManifestValidatesCredentialPlacementsPacingAndBaseURL(t *testing.T) {
	valid := func(change func(*Manifest)) Manifest {
		manifest := placedManifest(CredentialPlacement{Handle: "provider-key", Header: "X-Api-Key"})
		change(&manifest)
		return manifest
	}
	if err := ValidateManifest(valid(func(*Manifest) {})); err != nil {
		t.Fatalf("valid placement refused: %v", err)
	}
	accepted := []func(*Manifest){
		func(m *Manifest) {
			m.HTTPBroker.CredentialPlacements[0] = CredentialPlacement{Handle: "provider-key", Query: "apikey"}
		},
		func(m *Manifest) {
			m.HTTPBroker.RequestPacing = []RequestPacing{{Host: "api.example.com", MinIntervalMS: 500}}
		},
		func(m *Manifest) {
			m.HTTPBroker.AllowedHosts, m.HTTPBroker.ProviderEndpointHosts, m.HTTPBroker.AdministratorBaseURL = nil, true, true
		},
	}
	for index, change := range accepted {
		if err := ValidateManifest(valid(change)); err != nil {
			t.Fatalf("accepted case %d refused: %v", index, err)
		}
	}
	refused := []func(*Manifest){
		func(m *Manifest) { m.HTTPBroker.CredentialPlacements[0].Handle = "provider-undeclared" },
		func(m *Manifest) {
			m.HTTPBroker.CredentialHandles = []string{MetadataCredentialBearer}
			m.HTTPBroker.CredentialPlacements[0].Handle = MetadataCredentialBearer
		},
		func(m *Manifest) { m.HTTPBroker.CredentialPlacements[0].Query = "apikey" },
		func(m *Manifest) { m.HTTPBroker.CredentialPlacements[0].Header = "" },
		func(m *Manifest) { m.HTTPBroker.CredentialPlacements[0].Header = "Host" },
		func(m *Manifest) { m.HTTPBroker.CredentialPlacements[0].Header = "X Api Key" },
		func(m *Manifest) { m.HTTPBroker.CredentialPlacements[0].Prefix = "Bad\r\n" },
		func(m *Manifest) {
			m.HTTPBroker.CredentialPlacements[0] = CredentialPlacement{Handle: "provider-key", Query: "apikey", Prefix: "x"}
		},
		func(m *Manifest) {
			m.HTTPBroker.CredentialPlacements[0] = CredentialPlacement{Handle: "provider-key", Query: "Api-Key"}
		},
		func(m *Manifest) {
			m.HTTPBroker.CredentialPlacements = append(m.HTTPBroker.CredentialPlacements, m.HTTPBroker.CredentialPlacements[0])
		},
		func(m *Manifest) {
			m.Resources, m.ResourceContracts = []string{"other"}, nil
		},
		func(m *Manifest) {
			m.HTTPBroker.RequestPacing = []RequestPacing{{Host: "api.example.com", MinIntervalMS: 0}}
		},
		func(m *Manifest) {
			m.HTTPBroker.RequestPacing = []RequestPacing{{Host: "api.example.com", MinIntervalMS: 60001}}
		},
		func(m *Manifest) {
			m.HTTPBroker.RequestPacing = []RequestPacing{{Host: "API.example.com", MinIntervalMS: 5}}
		},
		func(m *Manifest) {
			m.HTTPBroker.RequestPacing = []RequestPacing{{Host: "a.example.com", MinIntervalMS: 5}, {Host: "a.example.com", MinIntervalMS: 6}}
		},
		func(m *Manifest) { m.HTTPBroker.AdministratorBaseURL = true },
		func(m *Manifest) {
			m.HTTPBroker.ProviderEndpointHosts, m.HTTPBroker.AdministratorBaseURL, m.HTTPBroker.MaxRedirects = true, true, 1
		},
	}
	for index, change := range refused {
		if err := ValidateManifest(valid(change)); err == nil {
			t.Fatalf("refused case %d was accepted", index)
		}
	}
}

func TestAdministratorBaseURLBindsTheProviderEndpointForTheInvocation(t *testing.T) {
	manifest := metadataFixtureManifest()
	manifest.HTTPBroker.AllowedHosts, manifest.HTTPBroker.ProviderEndpointHosts = nil, true
	manifest.HTTPBroker.AdministratorBaseURL = true
	fixture := newMetadataFixture(t, manifest, []Permission{PermissionHTTPFetch, PermissionProviderCredential})
	call := metadataCall("fetch", "remote-7", "row-secret")
	call.Request.Provider.Endpoint = "https://media.example/app/"
	call.ApprovedHosts = MetadataApprovedHosts{Endpoint: "media.example"}
	result, err := fixture.registry.InvokeMetadataProvider(context.Background(), metadataFixtureID, call)
	if err != nil || result.Outcome != MetadataOutcomeMatched {
		t.Fatalf("base URL fetch failed: %#v %v", result, err)
	}
	seen := fixture.seen()
	if len(seen) != 1 || seen[0].URL.String() != "https://media.example/app/lookup/remote-7" {
		t.Fatalf("unexpected requests: %#v", seen)
	}
	// An endpoint outside a plain base URL never reaches the network.
	call.Request.Provider.Endpoint = "https://media.example/app?x=1"
	if result, err := fixture.registry.InvokeMetadataProvider(context.Background(), metadataFixtureID, call); err == nil &&
		result.Outcome == MetadataOutcomeMatched {
		t.Fatal("an invalid base URL was used")
	}
	if len(fixture.seen()) != 1 {
		t.Fatal("an invalid base URL reached the network")
	}
}

func TestManifestRequestPacingReachesTheBroker(t *testing.T) {
	manifest := metadataFixtureManifest()
	manifest.HTTPBroker.RequestPacing = []RequestPacing{{Host: "provider.example", MinIntervalMS: 200}}
	fixture := newMetadataFixture(t, manifest, []Permission{PermissionHTTPFetch, PermissionProviderCredential})
	for range 2 {
		if _, err := fixture.registry.InvokeMetadataProvider(context.Background(), metadataFixtureID,
			metadataCall("fetch", "remote-7", "")); err != nil {
			t.Fatal(err)
		}
	}
	seen := fixture.seen()
	if len(seen) != 2 {
		t.Fatalf("requests = %d", len(seen))
	}
	first, _ := seen[0].Context().Deadline()
	second, _ := seen[1].Context().Deadline()
	if gap := second.Sub(first); gap < 180*time.Millisecond {
		t.Fatalf("paced requests were %v apart", gap)
	}
}
