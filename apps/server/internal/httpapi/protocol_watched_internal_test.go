package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
)

// Comparing a list with and without watched scenes shows what a person watched. A plugin that may only
// read the catalog gets no such list, from any call that takes a query.
func TestPluginsCannotLeaveOutWatchedScenes(t *testing.T) {
	const plugin, id = "org.example.protocol", "00000000-0000-4000-8000-000000000001"
	handler, passed := NewTestHandler(t, Dependencies{}), 0
	handler.internalOnce.Do(func() {
		handler.internal = http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
			passed++
			response.WriteHeader(http.StatusOK)
		})
	})
	mux := extensions.NewCapabilityMux()
	for capability, operations := range handler.ProtocolBrokerOperations() {
		if err := mux.Register(capability, operations...); err != nil {
			t.Fatal(err)
		}
	}
	ctx := extensions.WithBrokerPrincipal(context.Background(), protocolBrokerPrincipal{extensionID: plugin,
		principal: Principal{Kind: PrincipalUserDevice, CredentialID: "credential", Subject: "alice", Roles: []string{"user"}}})
	for operation, target := range map[string]string{"libraries": "", "scenes": `"libraryId":"` + id + `",`, "alias": "",
		"entities": `"libraryId":"` + id + `",`, "markers": `"sceneId":"` + id + `",`} {
		for query, denied := range map[string]bool{`{"limit":["2"]}`: false, `{"watched":["hide"]}`: true, `{"watched":[]}`: true} {
			passed = 0
			_, err := mux.Do(ctx, plugin, "request", extensions.BrokerCatalogQuery, operation, json.RawMessage(`{`+target+`"query":`+query+`}`))
			if errors.Is(err, extensions.ErrBrokerDenied) != denied || (passed == 0) != denied {
				t.Errorf("%s with %s: %v, passed on %d times", operation, query, err, passed)
			}
		}
	}
}
