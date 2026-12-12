package httpapi

import (
	"net/http/httptest"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
)

func TestProtocolConsumesCredentialsBeforeDispatch(t *testing.T) {
	declaration := extensions.ProtocolDeclaration{Credentials: extensions.ProtocolCredentials{Headers: []string{"X-Token"}, AuthorizationHeaders: []string{"X-Authorization"}, QueryParams: []string{"api_key"}}, RequestHeaders: []string{"Accept", "X-token", "X-Authorization"}}
	r := httptest.NewRequest("GET", "/example?api_key=one&api_key=two&API_KEY=three&part=a&part=b", nil)
	r.Header.Set("Accept", "application/json")
	r.Header.Set("X-Authorization", "alias")
	r.Header.Set("X-Token", "header")
	if protocolCredentialToken(r, declaration.Credentials) != "header" {
		t.Fatal("host did not receive credential")
	}
	if got := protocolRequestQuery(r, declaration.Credentials).Encode(); got != "part=a&part=b" {
		t.Fatal("unexpected plugin query")
	}
	if got := protocolRequestHeaders(r, declaration); len(got) != 1 || got["accept"] != "application/json" {
		t.Fatal("unexpected plugin headers")
	}
}
