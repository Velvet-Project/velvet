package config

import (
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/adminauth"
)

func TestServerRequiresAdministratorOIDCOrExplicitDeveloperBypass(t *testing.T) {
	admin, err := adminauth.New("owner", "a-long-test-password")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name    string
		config  Config
		allowed bool
	}{
		{"missing", Config{}, false},
		{"service credential alone", Config{BootstrapDeviceToken: "a-service-token"}, false},
		{"administrator", Config{Administrator: admin}, true},
		{"oidc", Config{OIDCIssuer: "https://identity.example", OIDCClientID: "velvet"}, true},
		{"partial oidc", Config{OIDCIssuer: "https://identity.example"}, false},
		{"development alone", Config{DevelopmentMode: true}, false},
		{"bypass alone", Config{DisableAuth: true}, false},
		{"developer bypass", Config{DevelopmentMode: true, DisableAuth: true}, true},
		{"demo bypass", Config{DevelopmentMode: true, DisableAuth: true, DeploymentMode: "demo"}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := test.config.ValidateServerAuthentication(); (err == nil) != test.allowed {
				t.Fatalf("authentication validation = %v", err)
			}
		})
	}
}
