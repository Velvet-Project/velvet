package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	metadataservice "github.com/Velvet-Project/velvet-server/internal/metadata"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// matchReviewFixture is a performer awaiting Match Review with a Core-built
// candidate, a plugin candidate and an unavailable candidate, plus a second
// performer that sees the same Core-built candidate. Candidate images are
// served over TLS from the provider's only image host.
type matchReviewFixture struct {
	database        *storage.Database
	library         storage.Library
	provider        storage.MetadataProvider
	performer       storage.CatalogEntity
	other           storage.CatalogEntity
	candidates      map[string]storage.MetadataMatchCandidate
	otherCandidate  storage.MetadataMatchCandidate
	imageServer     *httptest.Server
	coreEvidence    string
	pluginEvidence  string
	unavailableJSON string
}

func newMatchReviewFixture(t *testing.T) matchReviewFixture {
	t.Helper()
	ctx := context.Background()
	imageServer := httptest.NewTLSServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		response.Header().Set("Content-Type", "image/jpeg")
		_, _ = response.Write([]byte("portrait:" + request.URL.Path))
	}))
	t.Cleanup(imageServer.Close)
	imageURL, err := url.Parse(imageServer.URL)
	if err != nil {
		t.Fatal(err)
	}
	database, library, _ := createHTTPCatalogFixture(t)
	performer, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Reviewed performer",
	})
	if err != nil {
		t.Fatalf("create performer: %v", err)
	}
	other, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Other performer",
	})
	if err != nil {
		t.Fatalf("create other performer: %v", err)
	}
	provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "stashdb", Name: "StashDB", Version: "1",
		Adapter: storage.MetadataProviderAdapterStashBox, ContentProfile: storage.MetadataContentProfileAdult,
		Endpoint: "https://stashdb.org/graphql", AllowedFields: []string{"external_alias"},
		ImageHosts: []string{imageURL.Hostname()},
	})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	if provider, err = database.UpdateMetadataProviderPolicy(ctx, provider.ID, storage.UpdateMetadataProviderPolicyParams{
		OutboundEnabled: true, RefreshIntervalHours: 24, ContentProfile: storage.MetadataContentProfileAdult,
	}, "operator"); err != nil {
		t.Fatalf("enable provider outbound: %v", err)
	}
	// A stash-box provider is plugin-backed: Core downloads candidate images
	// only from hosts an administrator approved.
	if provider, err = database.SetMetadataProviderHostApprovals(ctx, provider.ID,
		[]string{imageURL.Hostname()}, "operator"); err != nil {
		t.Fatalf("approve image host: %v", err)
	}
	coreEvidence := `{"nameExact":true,"images":[{"id":"portrait","url":"` + imageServer.URL +
		`/core.jpg","width":800,"height":1200}]}`
	pluginEvidence := `{"plugin":{"id":"app.velvetproject.metadata.stashbox"},"sourceEvidence":{"name":"Plugin performer",` +
		`"images":[{"url":"` + imageServer.URL + `/plugin.jpg","width":1,"height":2}]}}`
	unavailableEvidence := `{"aliasExact":true}`
	items, err := database.UpsertMetadataMatchCandidates(ctx, provider.ID, performer.ID, "performer",
		[]storage.MetadataMatchCandidateInput{
			{ExternalID: "core-1", DisplayName: "Core candidate", EvidenceJSON: json.RawMessage(coreEvidence)},
			{ExternalID: "plugin-1", DisplayName: "Plugin candidate", EvidenceJSON: json.RawMessage(pluginEvidence)},
			{ExternalID: "gone-1", DisplayName: "Gone candidate", EvidenceJSON: json.RawMessage(unavailableEvidence),
				Unavailable: true},
		}, time.Now().UTC())
	if err != nil || len(items) != 3 {
		t.Fatalf("seed candidates: %#v, %v", items, err)
	}
	candidates := map[string]storage.MetadataMatchCandidate{}
	for _, item := range items {
		candidates[item.ExternalID] = item
	}
	others, err := database.UpsertMetadataMatchCandidates(ctx, provider.ID, other.ID, "performer",
		[]storage.MetadataMatchCandidateInput{{ExternalID: "core-1", DisplayName: "Core candidate",
			EvidenceJSON: json.RawMessage(coreEvidence)}}, time.Now().UTC())
	if err != nil || len(others) != 1 {
		t.Fatalf("seed other candidate: %#v, %v", others, err)
	}
	return matchReviewFixture{database: database, library: library, provider: provider, performer: performer,
		other: other, candidates: candidates, otherCandidate: others[0], imageServer: imageServer,
		coreEvidence: coreEvidence, pluginEvidence: pluginEvidence, unavailableJSON: unavailableEvidence}
}

// handler serves the fixture through the real metadata module and storage.
func (fixture matchReviewFixture) handler(t *testing.T) http.Handler {
	t.Helper()
	service := metadataservice.New(fixture.database, metadataservice.Config{
		HTTPClient: fixture.imageServer.Client(), MaxImageBytes: 1024,
	})
	return httpapi.NewTestHandler(t, httpapi.Dependencies{
		Identity: identityResolverStub{principal: httpapi.Principal{
			Kind: httpapi.PrincipalOIDCUser, Subject: "metadata-admin", Roles: []string{"admin"},
		}},
		Audit: fixture.database, Metadata: fixture.database, Entities: fixture.database,
		MatchReview: metadataservice.NewMatchReview(fixture.database, service),
	}).Routes()
}

func (fixture matchReviewFixture) path() string {
	return "/api/v1/libraries/" + fixture.library.ID + "/metadata/providers/" + fixture.provider.ID + "/matches"
}

func serveMatchReview(t *testing.T, routes http.Handler, method, target string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var encoded []byte
	if body != nil {
		var err error
		if encoded, err = json.Marshal(body); err != nil {
			t.Fatal(err)
		}
	}
	request := httptest.NewRequest(method, target, bytes.NewReader(encoded))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	routes.ServeHTTP(response, request)
	return response
}

func decodeMatchReview(t *testing.T, response *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var decoded map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &decoded); err != nil {
		t.Fatalf("decode %d response %q: %v", response.Code, response.Body.String(), err)
	}
	return decoded
}

func requireMatchReviewError(t *testing.T, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if response.Code != status {
		t.Fatalf("status = %d, want %d: %s", response.Code, status, response.Body.String())
	}
	if got := decodeMatchReview(t, response)["error"].(map[string]any)["code"]; got != code {
		t.Fatalf("error code = %v, want %s: %s", got, code, response.Body.String())
	}
}

// requireCanonicalJSON compares a decoded value with want as canonical JSON.
func requireCanonicalJSON(t *testing.T, label string, got any, want string) {
	t.Helper()
	var wantValue any
	if err := json.Unmarshal([]byte(want), &wantValue); err != nil {
		t.Fatalf("%s: bad expectation: %v", label, err)
	}
	gotJSON, _ := json.Marshal(got)
	wantJSON, _ := json.Marshal(wantValue)
	if !bytes.Equal(gotJSON, wantJSON) {
		t.Fatalf("%s =\n%s\nwant\n%s", label, gotJSON, wantJSON)
	}
}

var matchCandidateResponseKeys = []string{"available", "displayName", "entityId", "entityKind", "evidence", "kind",
	"externalId", "id", "libraryId", "observedAt", "providerId", "reviewedAt", "reviewedBy", "status", "updatedAt"}

func requireMatchCandidateKeys(t *testing.T, item map[string]any, extra ...string) {
	t.Helper()
	want := append(append([]string(nil), matchCandidateResponseKeys...), extra...)
	sort.Strings(want)
	got := make([]string, 0, len(item))
	for key := range item {
		got = append(got, key)
	}
	sort.Strings(got)
	gotJSON, _ := json.Marshal(got)
	wantJSON, _ := json.Marshal(want)
	if !bytes.Equal(gotJSON, wantJSON) {
		t.Fatalf("candidate keys = %s, want %s", gotJSON, wantJSON)
	}
}

func TestMatchReviewCandidateListCharacterization(t *testing.T) {
	fixture := newMatchReviewFixture(t)
	routes := fixture.handler(t)

	response := serveMatchReview(t, routes, http.MethodGet, fixture.path()+"?entityId="+fixture.performer.ID, nil)
	if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("list = %d %#v: %s", response.Code, response.Header(), response.Body.String())
	}
	raw := decodeMatchReview(t, response)["items"].([]any)
	if len(raw) != 3 {
		t.Fatalf("list items = %#v", raw)
	}
	byExternalID := map[string]map[string]any{}
	for _, entry := range raw {
		item := entry.(map[string]any)
		requireMatchCandidateKeys(t, item)
		byExternalID[item["externalId"].(string)] = item
	}
	for externalID, want := range map[string]struct {
		available bool
		evidence  string
	}{
		// Core-built candidates keep images at the top level; plugin
		// candidates under sourceEvidence. Both lose the provider URL.
		"core-1": {true, `{"nameExact":true,"images":[{"id":"portrait","width":800,"height":1200}]}`},
		"plugin-1": {true, `{"plugin":{"id":"app.velvetproject.metadata.stashbox"},` +
			`"sourceEvidence":{"name":"Plugin performer","images":[{"width":1,"height":2}]}}`},
		"gone-1": {false, fixture.unavailableJSON},
	} {
		item := byExternalID[externalID]
		candidate := fixture.candidates[externalID]
		if item["id"] != candidate.ID || item["providerId"] != fixture.provider.ID ||
			item["libraryId"] != fixture.library.ID || item["entityId"] != fixture.performer.ID ||
			item["entityKind"] != "performer" || item["displayName"] != candidate.DisplayName ||
			item["status"] != "pending" || item["available"] != want.available || item["reviewedBy"] != "" ||
			item["reviewedAt"] != nil {
			t.Fatalf("%s listed as %#v", externalID, item)
		}
		requireCanonicalJSON(t, externalID+" evidence", item["evidence"], want.evidence)
	}

	// The other performer sees core-1 unowned until someone matches it.
	response = serveMatchReview(t, routes, http.MethodGet, fixture.path()+"?entityId="+fixture.other.ID, nil)
	if items := decodeMatchReview(t, response)["items"].([]any); len(items) != 1 {
		t.Fatalf("other list = %#v", items)
	} else {
		requireMatchCandidateKeys(t, items[0].(map[string]any))
	}

	response = serveMatchReview(t, routes, http.MethodGet,
		fixture.path()+"?entityId="+fixture.performer.ID+"&status=keep_separate", nil)
	if response.Code != http.StatusOK || len(decodeMatchReview(t, response)["items"].([]any)) != 0 {
		t.Fatalf("status filter = %d: %s", response.Code, response.Body.String())
	}

	requireMatchReviewError(t, serveMatchReview(t, routes, http.MethodGet, fixture.path(), nil),
		http.StatusBadRequest, "invalid_metadata_request")
}

func TestMatchReviewCandidateImageCharacterization(t *testing.T) {
	fixture := newMatchReviewFixture(t)
	routes := fixture.handler(t)

	response := serveMatchReview(t, routes, http.MethodGet, fixture.path()+"/"+fixture.candidates["core-1"].ID+"/image", nil)
	if response.Code != http.StatusOK || response.Header().Get("Content-Type") != "image/jpeg" ||
		response.Header().Get("Cache-Control") != "private, max-age=300" ||
		response.Header().Get("X-Content-Type-Options") != "nosniff" || response.Body.String() != "portrait:/core.jpg" {
		t.Fatalf("core image = %d %#v %q", response.Code, response.Header(), response.Body.String())
	}
	// A plugin candidate's image comes from its sourceEvidence.
	response = serveMatchReview(t, routes, http.MethodGet, fixture.path()+"/"+fixture.candidates["plugin-1"].ID+"/image", nil)
	if response.Code != http.StatusOK || response.Body.String() != "portrait:/plugin.jpg" {
		t.Fatalf("plugin image = %d %q", response.Code, response.Body.String())
	}
	requireMatchReviewError(t, serveMatchReview(t, routes, http.MethodGet,
		fixture.path()+"/"+fixture.candidates["gone-1"].ID+"/image", nil),
		http.StatusBadGateway, "metadata_provider_failed")
	requireMatchReviewError(t, serveMatchReview(t, routes, http.MethodGet,
		fixture.path()+"/00000000-0000-4000-8000-000000000098/image", nil),
		http.StatusNotFound, "metadata_not_found")

	if _, err := fixture.database.UpdateMetadataProviderPolicy(context.Background(), fixture.provider.ID,
		storage.UpdateMetadataProviderPolicyParams{OutboundEnabled: false, RefreshIntervalHours: 24,
			ContentProfile: storage.MetadataContentProfileAdult}, "operator"); err != nil {
		t.Fatal(err)
	}
	requireMatchReviewError(t, serveMatchReview(t, routes, http.MethodGet,
		fixture.path()+"/"+fixture.candidates["core-1"].ID+"/image", nil),
		http.StatusConflict, "metadata_outbound_disabled")
}

func TestMatchReviewDecisionCharacterization(t *testing.T) {
	fixture := newMatchReviewFixture(t)
	routes := fixture.handler(t)
	review := func(candidateID, decision string) *httptest.ResponseRecorder {
		return serveMatchReview(t, routes, http.MethodPost, fixture.path()+"/"+candidateID+"/review",
			map[string]any{"decision": decision})
	}

	// An unavailable candidate is refused as matched and stays pending.
	requireMatchReviewError(t, review(fixture.candidates["gone-1"].ID, "matched"),
		http.StatusBadRequest, "invalid_metadata_request")
	requireMatchReviewError(t, review(fixture.candidates["core-1"].ID, "pending"),
		http.StatusBadRequest, "invalid_metadata_request")
	requireMatchReviewError(t, review("00000000-0000-4000-8000-000000000098", "matched"),
		http.StatusBadRequest, "invalid_metadata_request")

	response := review(fixture.candidates["core-1"].ID, "matched")
	if response.Code != http.StatusOK {
		t.Fatalf("match = %d: %s", response.Code, response.Body.String())
	}
	matched := decodeMatchReview(t, response)
	requireMatchCandidateKeys(t, matched, "matchedEntityId")
	if matched["id"] != fixture.candidates["core-1"].ID || matched["status"] != "matched" ||
		matched["matchedEntityId"] != fixture.performer.ID ||
		matched["reviewedBy"] != "metadata-admin" || matched["reviewedAt"] == nil || matched["available"] != true {
		t.Fatalf("matched = %#v", matched)
	}
	requireCanonicalJSON(t, "matched evidence", matched["evidence"],
		`{"nameExact":true,"images":[{"id":"portrait","width":800,"height":1200}]}`)

	// Another performer can't take a provider result already matched elsewhere.
	requireMatchReviewError(t, review(fixture.otherCandidate.ID, "matched"),
		http.StatusConflict, "metadata_match_owned")
	response = serveMatchReview(t, routes, http.MethodGet, fixture.path()+"?entityId="+fixture.other.ID, nil)
	owned := decodeMatchReview(t, response)["items"].([]any)[0].(map[string]any)
	requireMatchCandidateKeys(t, owned, "matchedEntityId")
	if owned["matchedEntityId"] != fixture.performer.ID || owned["status"] != "pending" {
		t.Fatalf("owned candidate = %#v", owned)
	}

	response = review(fixture.candidates["plugin-1"].ID, "keep_separate")
	if response.Code != http.StatusOK {
		t.Fatalf("keep separate = %d: %s", response.Code, response.Body.String())
	}
	kept := decodeMatchReview(t, response)
	if kept["status"] != "keep_separate" || kept["reviewedBy"] != "metadata-admin" {
		t.Fatalf("kept = %#v", kept)
	}
	requireCanonicalJSON(t, "kept evidence", kept["evidence"], `{"plugin":{"id":"app.velvetproject.metadata.stashbox"},`+
		`"sourceEvidence":{"name":"Plugin performer","images":[{"width":1,"height":2}]}}`)

	response = review(fixture.candidates["gone-1"].ID, "unmatched")
	if response.Code != http.StatusOK || decodeMatchReview(t, response)["status"] != "unmatched" {
		t.Fatalf("unmatch unavailable = %d: %s", response.Code, response.Body.String())
	}

	graph, err := fixture.database.GetCatalogEntityGraph(context.Background(), fixture.performer.ID)
	if err != nil || len(graph.Aliases) != 1 || graph.Aliases[0].ExternalID != "core-1" {
		t.Fatalf("match did not attach the provider alias: %#v, %v", graph.Aliases, err)
	}
	events, err := fixture.database.ListMetadataProviderEvents(context.Background(), fixture.provider.ID, 50)
	if err != nil {
		t.Fatal(err)
	}
	var reviewed []string
	for _, event := range events {
		if event.Action == "match_reviewed" {
			var detail map[string]any
			_ = json.Unmarshal(event.DetailJSON, &detail)
			reviewed = append(reviewed, detail["externalId"].(string)+"="+detail["decision"].(string))
		}
	}
	sort.Strings(reviewed)
	if got, _ := json.Marshal(reviewed); string(got) != `["core-1=matched","gone-1=unmatched","plugin-1=keep_separate"]` {
		t.Fatalf("match_reviewed events = %s", got)
	}
}
