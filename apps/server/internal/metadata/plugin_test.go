package metadata_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/metadata"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

type pluginProvidersStub struct {
	status       extensions.MetadataProviderPlugin
	result       extensions.MetadataProviderResult
	err          error
	calls        []extensions.MetadataProviderCall
	images       extensions.MetadataCandidateImagesResult
	imagesErr    error
	imageCalls   []extensions.MetadataCandidateImagesCall
	identityURLs map[string][]string
	// byExternalID, when set, answers a fetch for that external ID instead
	// of result.
	byExternalID map[string]extensions.MetadataProviderResult
	// blockExternalID, when set, makes a fetch for that external ID wait
	// until its context ends, as a slow site would.
	blockExternalID string
}

func (stub *pluginProvidersStub) MetadataProviderPlugin(_ context.Context, id string) (extensions.MetadataProviderPlugin, error) {
	status := stub.status
	if urls, ok := stub.identityURLs[id]; ok {
		status.IdentityURLs = append([]string(nil), urls...)
	}
	return status, nil
}

func (stub *pluginProvidersStub) InvokeMetadataProvider(ctx context.Context, id string,
	call extensions.MetadataProviderCall) (extensions.MetadataProviderResult, error) {
	stub.calls = append(stub.calls, call)
	if stub.blockExternalID != "" && call.Request.Entity.ExternalID == stub.blockExternalID {
		<-ctx.Done()
		return extensions.MetadataProviderResult{}, ctx.Err()
	}
	if id != stub.status.ID {
		return extensions.MetadataProviderResult{}, extensions.ErrMetadataProviderUnavailable
	}
	result := stub.result
	if byID, ok := stub.byExternalID[call.Request.Entity.ExternalID]; ok {
		result = byID
	}
	result.Plugin = stub.status
	return result, stub.err
}

func pluginRepository() *providerRepositoryStub {
	return &providerRepositoryStub{provider: storage.MetadataProvider{ID: "provider-1", LibraryID: "library-1",
		Key: "fixture", Name: "Fixture", Version: "fixture-v1", Adapter: storage.MetadataProviderAdapterPlugin,
		PluginID: "app.velvetproject.metadata.fixture", Enabled: true, OutboundEnabled: true, Endpoint: "https://provider.example",
		SecretReference: "VELVET_METADATA_FIXTURE", AllowedFields: []string{"external_alias", "marker_set"},
		Timeout: time.Second, MaxResultBytes: 8192, RequestBudget: 3},
		entity: storage.CatalogEntityGraph{Entity: storage.CatalogEntity{ID: "scene-1", LibraryID: "library-1",
			Kind: "scene", Name: "Scene title"}, Aliases: []storage.CatalogEntityAlias{
			{Namespace: "stashdb", ExternalID: "stash-1"}, {Namespace: "fixture", ExternalID: "remote-1"}}}}
}

func readyPlugin() *pluginProvidersStub {
	return &pluginProvidersStub{status: extensions.MetadataProviderPlugin{ID: "app.velvetproject.metadata.fixture",
		Version: "1.2.3", State: extensions.MetadataPluginReady}}
}

func TestPluginProviderClaimsEnterThePipelineWithCoreProvenance(t *testing.T) {
	repository := pluginRepository()
	repository.cursor = "page-2"
	plugins := readyPlugin()
	plugins.result = extensions.MetadataProviderResult{Outcome: extensions.MetadataOutcomeMatched, Requests: 2,
		Claims: []extensions.MetadataFetchClaim{
			{Field: "marker_set", Value: json.RawMessage(`{"namespace":"fixture","sceneExternalId":"remote-1","markers":[]}`),
				Evidence: json.RawMessage(`{"pullOnly":true}`), Confidence: 1, Authority: 50},
			{Field: "title", Value: json.RawMessage(`"Not permitted"`), Evidence: json.RawMessage(`{}`), Confidence: 1, Authority: 50},
		}}
	service := metadata.New(repository, metadata.Config{Secrets: secretResolverStub{value: "row-secret"}, Plugins: plugins})
	before := time.Now().UTC()
	result, err := service.Run(context.Background(), "provider-1", "scene-1", "operator-1")
	if err != nil || result.Outcome != "matched" || result.ClaimCount != 1 || result.Attempts != 2 {
		t.Fatalf("plugin run did not match: %#v %v", result, err)
	}
	if len(plugins.calls) != 1 {
		t.Fatalf("plugin was invoked %d times", len(plugins.calls))
	}
	call := plugins.calls[0]
	request := call.Request
	if call.Credential != "row-secret" || call.MaxRequests != 3 || call.MaxResponseBytes != 0 || call.MaxResultBytes != 8192 ||
		request.Provider.Key != "fixture" ||
		request.Provider.Endpoint != "https://provider.example" || request.Entity.Kind != "scene" ||
		request.Entity.Name != "Scene title" || request.Entity.ExternalID != "remote-1" ||
		strings.Join(request.Entity.StashBoxIDs, ",") != "stash-1" || request.Entity.Cursor != "page-2" {
		t.Fatalf("plugin call did not carry the bounded request and binding: %#v", call)
	}
	if encoded, _ := json.Marshal(request); strings.Contains(string(encoded), "row-secret") ||
		strings.Contains(string(encoded), "scene-1") {
		t.Fatalf("plugin request disclosed a credential or Core identifier: %s", encoded)
	}
	if len(repository.claims) != 1 || repository.claims[0].Field != "marker_set" ||
		repository.claims[0].ObservedAt.Before(before) ||
		string(repository.claims[0].EvidenceJSON) != `{"plugin":{"contract":"metadata-provider.v1","id":"app.velvetproject.metadata.fixture","version":"1.2.3"},"sourceEvidence":{"pullOnly":true}}` {
		t.Fatalf("plugin claims were not filtered, stamped, and attributed: %#v", repository.claims)
	}
}

func TestPluginProviderClaimsCarryThePluginTitleLanguage(t *testing.T) {
	repository := pluginRepository()
	plugins := readyPlugin()
	plugins.status.TitleLanguage = "en"
	plugins.result = extensions.MetadataProviderResult{Outcome: extensions.MetadataOutcomeMatched,
		Claims: []extensions.MetadataFetchClaim{{Field: "marker_set",
			Value:    json.RawMessage(`{"namespace":"fixture","sceneExternalId":"remote-1","markers":[]}`),
			Evidence: json.RawMessage(`{}`), Confidence: 1, Authority: 50}}}
	service := metadata.New(repository, metadata.Config{Secrets: secretResolverStub{}, Plugins: plugins})
	if _, err := service.Run(context.Background(), "provider-1", "scene-1", "operator-1"); err != nil {
		t.Fatal(err)
	}
	if len(repository.claims) != 1 || repository.claims[0].TitleLanguage != "en" {
		t.Fatalf("claims = %#v", repository.claims)
	}
}

func TestPluginProviderCannotWriteIntoAnotherNamespace(t *testing.T) {
	repository := pluginRepository()
	plugins := readyPlugin()
	plugins.result = extensions.MetadataProviderResult{Outcome: extensions.MetadataOutcomeMatched,
		Claims: []extensions.MetadataFetchClaim{{Field: "external_alias",
			Value: json.RawMessage(`{"namespace":"stashdb","externalId":"hijack"}`), Evidence: json.RawMessage(`{}`), Confidence: 1}}}
	service := metadata.New(repository, metadata.Config{Secrets: secretResolverStub{}, Plugins: plugins})
	_, err := service.Run(context.Background(), "provider-1", "scene-1", "operator-1")
	if code, _ := metadata.FailureCode(err); code != "invalid_result" || !errors.Is(err, metadata.ErrInvalidResult) ||
		len(repository.claims) != 0 {
		t.Fatalf("foreign namespace claim was accepted: %v %#v", err, repository.claims)
	}
}

func TestPluginProviderCandidatesAreRecordedForReviewNeverApplied(t *testing.T) {
	repository := pluginRepository()
	plugins := readyPlugin()
	plugins.result = extensions.MetadataProviderResult{Outcome: extensions.MetadataOutcomeCandidates,
		Candidates: []extensions.MetadataFetchCandidate{{ExternalID: "a", DisplayName: "A", Evidence: json.RawMessage(`{"score":1}`)},
			{ExternalID: "b", DisplayName: "B", Evidence: json.RawMessage(`{"score":0.5}`)}}}
	service := metadata.New(repository, metadata.Config{Secrets: secretResolverStub{}, Plugins: plugins})
	_, err := service.Run(context.Background(), "provider-1", "scene-1", "operator-1")
	if code, _ := metadata.FailureCode(err); code != "match_review_required" || len(repository.claims) != 0 ||
		len(repository.matchCandidates) != 2 || repository.matchCandidates[1].ExternalID != "b" ||
		!strings.Contains(string(repository.matchCandidates[0].EvidenceJSON), `"sourceEvidence":{"score":1}`) {
		t.Fatalf("plugin candidates were not held for review: %v %#v", err, repository.matchCandidates)
	}
	plugins.result = extensions.MetadataProviderResult{Outcome: extensions.MetadataOutcomeNoMatch}
	if _, err := service.Run(context.Background(), "provider-1", "scene-1", "operator-1"); !hasFailureCode(err, "no_match") {
		t.Fatalf("plugin no-match was not a no-match outcome: %v", err)
	}
}

func TestPluginProviderFailureDelayCoolsDownWithoutInvokingAgain(t *testing.T) {
	for _, code := range []string{"rate_limited", "permission_denied", "authentication_failed"} {
		t.Run(code, func(t *testing.T) {
			repository := pluginRepository()
			plugins := readyPlugin()
			plugins.result = extensions.MetadataProviderResult{Outcome: extensions.MetadataOutcomeFailed,
				Failure: &extensions.MetadataFetchFailure{Code: code, RetryAfterSeconds: 120}}
			service := metadata.New(repository, metadata.Config{Secrets: secretResolverStub{}, Plugins: plugins})
			_, err := service.Run(context.Background(), "provider-1", "scene-1", "operator-1")
			retryAt := metadata.RetryAt(err)
			if !hasFailureCode(err, code) || retryAt.Before(time.Now().Add(110*time.Second)) {
				t.Fatalf("plugin delay was not honored: %v retry=%v", err, retryAt)
			}
			if _, err := service.Run(context.Background(), "provider-1", "scene-1", "operator-1"); !hasFailureCode(err, "rate_limited") ||
				len(plugins.calls) != 1 {
				t.Fatalf("cooldown did not suppress the plugin: %v calls=%d", err, len(plugins.calls))
			}
		})
	}
	repository := pluginRepository()
	plugins := readyPlugin()
	plugins.result = extensions.MetadataProviderResult{Outcome: extensions.MetadataOutcomeFailed,
		Failure: &extensions.MetadataFetchFailure{Code: "invalid_result"}}
	service := metadata.New(repository, metadata.Config{Secrets: secretResolverStub{}, Plugins: plugins})
	if _, err := service.Run(context.Background(), "provider-1", "scene-1", "operator-1"); !hasFailureCode(err, "invalid_result") ||
		!errors.Is(err, metadata.ErrInvalidResult) {
		t.Fatalf("plugin invalid result was not classified: %v", err)
	}
}

func TestPluginProviderWithoutItsPluginFailsClearlyAndNeverFallsBack(t *testing.T) {
	for name, plugins := range map[string]metadata.PluginProviders{
		"no plugin host": nil,
		"not installed":  &pluginProvidersStub{status: extensions.MetadataProviderPlugin{ID: "app.velvetproject.other"}},
	} {
		repository := pluginRepository()
		service := metadata.New(repository, metadata.Config{Secrets: secretResolverStub{}, Plugins: plugins})
		_, err := service.Run(context.Background(), "provider-1", "scene-1", "operator-1")
		if !hasFailureCode(err, "plugin_unavailable") || !errors.Is(err, metadata.ErrPluginUnavailable) ||
			len(repository.claims) != 0 {
			t.Fatalf("%s: missing plugin did not fail as unavailable: %v", name, err)
		}
		last := repository.events[len(repository.events)-1]
		if last.Action != storage.MetadataProviderRunFailed || !strings.Contains(string(last.DetailJSON), "plugin_unavailable") {
			t.Fatalf("%s: unavailable run was not audited: %#v", name, last)
		}
	}
}

// A run whose saved API Key only the plugin's staged update can
// send fails as plugin_update_required, telling the administrator to approve
// that update, not as an unavailable plugin or a rejected credential, and is
// audited with that code. In memory, under a millisecond.
func TestPluginProviderWaitingForItsUpdateSaysToApproveIt(t *testing.T) {
	repository := pluginRepository()
	plugins := readyPlugin()
	plugins.err = extensions.ErrMetadataProviderUpdateApprovalRequired
	service := metadata.New(repository, metadata.Config{Secrets: secretResolverStub{}, Plugins: plugins})
	_, err := service.Run(context.Background(), "provider-1", "scene-1", "operator-1")
	if !hasFailureCode(err, "plugin_update_required") || !errors.Is(err, metadata.ErrPluginUpdateApprovalRequired) ||
		len(repository.claims) != 0 {
		t.Fatalf("a run waiting for the plugin update = %v; want plugin_update_required", err)
	}
	last := repository.events[len(repository.events)-1]
	if last.Action != storage.MetadataProviderRunFailed || !strings.Contains(string(last.DetailJSON), "plugin_update_required") {
		t.Fatalf("the run was not audited as waiting for the update: %#v", last)
	}
}

func TestPluginProviderHonorsOutboundPolicyBeforeInvoking(t *testing.T) {
	repository := pluginRepository()
	repository.provider.OutboundEnabled = false
	plugins := readyPlugin()
	service := metadata.New(repository, metadata.Config{Secrets: secretResolverStub{}, Plugins: plugins})
	if _, err := service.Run(context.Background(), "provider-1", "scene-1", "operator-1"); !errors.Is(err, metadata.ErrOutboundDisabled) ||
		len(plugins.calls) != 0 {
		t.Fatalf("outbound-disabled provider invoked its plugin: %v", err)
	}
}

func hasFailureCode(err error, want string) bool {
	code, ok := metadata.FailureCode(err)
	return ok && code == want
}

func TestPluginProviderIsHeldByTheThrottleTheBrokerObservedWhateverThePluginReports(t *testing.T) {
	for _, tc := range []struct {
		name     string
		result   extensions.MetadataProviderResult
		code     string
		holdsFor time.Duration
	}{
		{"a match after a 429 holds for its Retry-After", extensions.MetadataProviderResult{Outcome: extensions.MetadataOutcomeMatched,
			Claims: []extensions.MetadataFetchClaim{{Field: "external_alias", Value: json.RawMessage(`{"namespace":"fixture","externalId":"remote-1"}`),
				Evidence: json.RawMessage(`{}`), Confidence: 1, Authority: 50}},
			Throttle: extensions.MetadataProviderThrottle{RateLimited: true, RetryAfter: time.Hour}}, "", time.Hour},
		{"a shorter plugin delay does not shorten the hold", extensions.MetadataProviderResult{Outcome: extensions.MetadataOutcomeFailed,
			Failure:  &extensions.MetadataFetchFailure{Code: "rate_limited", RetryAfterSeconds: 30},
			Throttle: extensions.MetadataProviderThrottle{RateLimited: true, RetryAfter: time.Hour}}, "rate_limited", time.Hour},
		{"a 429 without a delay holds for a minute", extensions.MetadataProviderResult{Outcome: extensions.MetadataOutcomeNoMatch,
			Throttle: extensions.MetadataProviderThrottle{RateLimited: true}}, "no_match", time.Minute},
		{"a 503 Retry-After holds the provider", extensions.MetadataProviderResult{Outcome: extensions.MetadataOutcomeFailed,
			Failure:  &extensions.MetadataFetchFailure{Code: "upstream_unavailable"},
			Throttle: extensions.MetadataProviderThrottle{RetryAfter: 10 * time.Minute}}, "upstream_unavailable", 10 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repository := pluginRepository()
			plugins := readyPlugin()
			plugins.result = tc.result
			service := metadata.New(repository, metadata.Config{Secrets: secretResolverStub{}, Plugins: plugins})
			before := time.Now()
			_, err := service.Run(context.Background(), "provider-1", "scene-1", "operator-1")
			if tc.code == "" && err != nil || tc.code != "" && !hasFailureCode(err, tc.code) {
				t.Fatalf("plugin outcome was not kept: %v", err)
			}
			_, err = service.Run(context.Background(), "provider-1", "scene-1", "operator-1")
			retryAt := metadata.RetryAt(err)
			if !hasFailureCode(err, "rate_limited") || len(plugins.calls) != 1 ||
				retryAt.Before(before.Add(tc.holdsFor-time.Second)) || retryAt.After(time.Now().Add(tc.holdsFor+time.Second)) {
				t.Fatalf("provider was not held for %v: %v retry=%v calls=%d", tc.holdsFor, err, retryAt, len(plugins.calls))
			}
		})
	}
}

// refWalkRepository records queued pulls and interest requeues around a
// website provider run, and knows which galleries are already imported.
type refWalkRepository struct {
	*galleryLookupPullRepository
	enqueued []storage.ProviderImagePull
	dueAt    []time.Time
}

// AccumulateMetadataClaims fails on an ended context, as storage does.
func (repository *refWalkRepository) AccumulateMetadataClaims(ctx context.Context, providerID, entityID string,
	claims []storage.ProviderMetadataClaim) ([]storage.MetadataClaim, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return repository.providerRepositoryStub.AccumulateMetadataClaims(ctx, providerID, entityID, claims)
}

func (repository *refWalkRepository) EnqueueProviderImagePull(ctx context.Context, pull storage.ProviderImagePull) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	repository.mu.Lock()
	repository.enqueued = append(repository.enqueued, pull)
	repository.mu.Unlock()
	return repository.pullingRepository.EnqueueProviderImagePull(ctx, pull)
}

func (repository *refWalkRepository) RequeueMetadataInterest(_ context.Context, providerID, entityID string,
	dueAt time.Time) error {
	repository.mu.Lock()
	defer repository.mu.Unlock()
	repository.requeued = append(repository.requeued, providerID+"/"+entityID)
	repository.dueAt = append(repository.dueAt, dueAt)
	return nil
}

func refJSON(ns ...int) json.RawMessage {
	refs := []map[string]string{}
	for _, n := range ns {
		refs = append(refs, map[string]string{"externalId": fmt.Sprintf("Riley_Reid/%d", n),
			"galleryExternalId": fmt.Sprintf("babepedia-gallery:%d", n), "title": "g"})
	}
	encoded, _ := json.Marshal(refs)
	return encoded
}

func gallerySetJSON(gallery string) json.RawMessage {
	return json.RawMessage(`{"performerExternalId":"Riley_Reid","galleryExternalId":"` + gallery + `","title":"g",
		"images":[{"externalId":"babepedia:` + gallery + `","url":"https://www.babepedia.com/pics/a.jpg"}]}`)
}

func galleryFetch(n int) extensions.MetadataProviderResult {
	return extensions.MetadataProviderResult{Outcome: extensions.MetadataOutcomeMatched, Requests: 1,
		Claims: []extensions.MetadataFetchClaim{{Field: "performer_image_set",
			Value: gallerySetJSON(fmt.Sprintf("babepedia-gallery:%d", n)), Evidence: json.RawMessage(`{}`), Confidence: 1, Authority: 50}}}
}

// websiteRefRun runs a background refresh of a Babepedia performer whose
// profile lists refs; pull workers are stopped so the queued pull stays put.
func websiteRefRun(t *testing.T, refs json.RawMessage,
	byExternalID map[string]extensions.MetadataProviderResult) (*refWalkRepository, *pluginProvidersStub) {
	t.Helper()
	return websiteRefRunBlocking(t, refs, byExternalID, "")
}

func websiteRefRunBlocking(t *testing.T, refs json.RawMessage, byExternalID map[string]extensions.MetadataProviderResult,
	blockExternalID string) (*refWalkRepository, *pluginProvidersStub) {
	t.Helper()
	provider := storage.MetadataProvider{ID: "provider-1", LibraryID: "library-1", Key: "babepedia", Name: "Babepedia",
		Version: "1", Adapter: storage.MetadataProviderAdapterPlugin, PluginID: storage.MetadataBabepediaPluginID,
		ContentProfile: storage.MetadataContentProfileAdult, Enabled: true, OutboundEnabled: true, AutoGalleryPull: true,
		Endpoint: "https://www.babepedia.com", ImageHosts: []string{"www.babepedia.com"},
		AllowedFields: []string{"aliases", "performer_image_set", "image_set_refs"},
		Timeout:       time.Second, MaxResultBytes: 1 << 20, RequestBudget: 4}
	approvedHosts(&provider, "www.babepedia.com")
	stub := &providerRepositoryStub{provider: provider, entity: catalogEntity("performer-1", storage.CatalogEntityPerformer,
		"Rilla Rook", storage.CatalogEntityAlias{Namespace: "babepedia", ExternalID: "Riley_Reid"})}
	repository := &refWalkRepository{galleryLookupPullRepository: &galleryLookupPullRepository{
		websitePullRepository: &websitePullRepository{pullingRepository: &pullingRepository{providerRepositoryStub: stub,
			pulls: map[string]storage.ProviderImagePull{}, claimed: map[string]bool{}}},
		imported: map[string]bool{"babepedia-gallery:1": true}}}
	plugins := &pluginProvidersStub{status: extensions.MetadataProviderPlugin{ID: storage.MetadataBabepediaPluginID,
		Version: "1.0.0", State: extensions.MetadataPluginReady}, byExternalID: byExternalID,
		blockExternalID: blockExternalID}
	plugins.result = extensions.MetadataProviderResult{Outcome: extensions.MetadataOutcomeMatched, Requests: 1,
		Claims: []extensions.MetadataFetchClaim{
			{Field: "aliases", Value: json.RawMessage(`["Riley"]`), Evidence: json.RawMessage(`{}`), Confidence: 1, Authority: 50},
			{Field: "performer_image_set", Value: gallerySetJSON("Riley_Reid:images"), Evidence: json.RawMessage(`{}`),
				Confidence: 1, Authority: 50},
			{Field: "image_set_refs", Value: refs, Evidence: json.RawMessage(`{}`), Confidence: 1, Authority: 50}}}
	service := metadata.New(repository, metadata.Config{HTTPClient: imageResponses(http.StatusOK), Secrets: secretResolverStub{},
		Plugins: plugins, ImageRoot: t.TempDir(), RuntimeRoot: t.TempDir(), MaxImageBytes: 1024, ImageImportsEnabled: true})
	service.StartImagePulls(1)
	_ = service.StopImagePulls()
	if _, err := service.Run(context.Background(), "provider-1", "performer-1", "system:metadata-refresh"); err != nil {
		t.Fatal(err)
	}
	return repository, plugins
}

func queuedPullSets(t *testing.T, repository *refWalkRepository) ([]string, bool) {
	t.Helper()
	if len(repository.enqueued) != 1 {
		t.Fatalf("queued %d pulls", len(repository.enqueued))
	}
	var wrapper struct {
		Sets []struct {
			GalleryExternalID string `json:"galleryExternalId"`
		} `json:"sets"`
		Continue bool `json:"continue"`
	}
	if err := json.Unmarshal(repository.enqueued[0].ImageSetJSON, &wrapper); err != nil {
		t.Fatal(err)
	}
	galleries := []string{}
	for _, value := range wrapper.Sets {
		galleries = append(galleries, value.GalleryExternalID)
	}
	return galleries, wrapper.Continue
}

func TestWebsiteRunFetchesNewGalleriesAndNeverStoresTheRefs(t *testing.T) {
	before := time.Now()
	repository, plugins := websiteRefRun(t, refJSON(1, 2, 3), map[string]extensions.MetadataProviderResult{
		"Riley_Reid/2": galleryFetch(2),
		"Riley_Reid/3": {Outcome: extensions.MetadataOutcomeFailed,
			Failure: &extensions.MetadataFetchFailure{Code: "rate_limited", RetryAfterSeconds: 120}}})
	asked := []string{}
	for _, call := range plugins.calls {
		asked = append(asked, call.Request.Entity.ExternalID)
	}
	if strings.Join(asked, ",") != "Riley_Reid,Riley_Reid/2,Riley_Reid/3" {
		t.Fatalf("plugin asked for %v", asked)
	}
	sets := 0
	for _, stored := range repository.claims {
		if stored.Field == "image_set_refs" {
			t.Fatal("image_set_refs was stored as a claim")
		}
		if stored.Field == "performer_image_set" {
			sets++
		}
	}
	if sets != 2 {
		t.Fatalf("stored %d image sets", sets)
	}
	galleries, more := queuedPullSets(t, repository)
	if strings.Join(galleries, ",") != "Riley_Reid:images,babepedia-gallery:2" || more {
		t.Fatalf("queued %v continue=%v", galleries, more)
	}
	// The rate limit requeues the performer for when the hold ends.
	if strings.Join(repository.requeued, ",") != "provider-1/performer-1" ||
		repository.dueAt[0].Before(before.Add(119*time.Second)) {
		t.Fatalf("requeued %v at %v", repository.requeued, repository.dueAt)
	}
}

func TestWebsiteRunWithMoreRefsThanOneRunAsksThePullToContinue(t *testing.T) {
	results := map[string]extensions.MetadataProviderResult{}
	for n := 2; n <= 12; n++ {
		results[fmt.Sprintf("Riley_Reid/%d", n)] = galleryFetch(n)
	}
	repository, plugins := websiteRefRun(t, refJSON(1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12), results)
	if len(plugins.calls) != 9 {
		t.Fatalf("plugin invoked %d times", len(plugins.calls))
	}
	galleries, more := queuedPullSets(t, repository)
	if len(galleries) != 9 || !more {
		t.Fatalf("queued %v continue=%v", galleries, more)
	}
	if len(repository.requeued) != 0 {
		t.Fatalf("the run requeued directly: %v", repository.requeued)
	}
}

func TestOtherPluginProvidersNeverFollowOrStoreImageSetRefs(t *testing.T) {
	repository := pluginRepository()
	repository.provider.AllowedFields = append(repository.provider.AllowedFields, "image_set_refs")
	plugins := readyPlugin()
	plugins.result = extensions.MetadataProviderResult{Outcome: extensions.MetadataOutcomeMatched, Requests: 1,
		Claims: []extensions.MetadataFetchClaim{
			{Field: "marker_set", Value: json.RawMessage(`{"namespace":"fixture","sceneExternalId":"remote-1","markers":[]}`),
				Evidence: json.RawMessage(`{}`), Confidence: 1, Authority: 50},
			{Field: "image_set_refs", Value: json.RawMessage(`[{"externalId":"remote-1/2","galleryExternalId":"g:2"}]`),
				Evidence: json.RawMessage(`{}`), Confidence: 1, Authority: 50}}}
	service := metadata.New(repository, metadata.Config{Secrets: secretResolverStub{value: "row-secret"}, Plugins: plugins})
	if _, err := service.Run(context.Background(), "provider-1", "scene-1", "operator-1"); err != nil {
		t.Fatal(err)
	}
	if len(plugins.calls) != 1 {
		t.Fatalf("plugin invoked %d times", len(plugins.calls))
	}
	for _, stored := range repository.claims {
		if stored.Field == "image_set_refs" {
			t.Fatal("image_set_refs was stored as a claim")
		}
	}
}

func TestASlowGalleryLeavesTheRunTimeToSaveWhatItFound(t *testing.T) {
	// The run has 2s; the walk must leave 1s for saving. Gallery 3 hangs
	// until its context ends, so it may only use the time before the reserve.
	defer metadata.SetRunDeadlinesForTest(2*time.Second, time.Second)()
	started := time.Now()
	repository, plugins := websiteRefRunBlocking(t, refJSON(2, 3, 4), map[string]extensions.MetadataProviderResult{
		"Riley_Reid/2": galleryFetch(2), "Riley_Reid/4": galleryFetch(4)}, "Riley_Reid/3")
	if elapsed := time.Since(started); elapsed > 1900*time.Millisecond {
		t.Fatalf("the slow gallery used the reserve: run took %v", elapsed)
	}
	if len(plugins.calls) != 3 {
		t.Fatalf("plugin invoked %d times; the walk must stop at the slow gallery", len(plugins.calls))
	}
	stored := map[string]int{}
	for _, claim := range repository.claims {
		stored[claim.Field]++
	}
	if stored["aliases"] != 1 || stored["performer_image_set"] != 2 {
		t.Fatalf("stored %v", stored)
	}
	galleries, more := queuedPullSets(t, repository)
	if strings.Join(galleries, ",") != "Riley_Reid:images,babepedia-gallery:2" || !more {
		t.Fatalf("queued %v continue=%v", galleries, more)
	}
}

func TestSceneOnlyPluginsRejectNonSceneTargetsBeforePluginInvocation(t *testing.T) {
	for _, pluginID := range []string{storage.MetadataTimestampTradePluginID, storage.MetadataJavDBPluginID} {
		for _, kind := range []storage.CatalogEntityKind{storage.CatalogEntityPerformer, storage.CatalogEntityStudio} {
			t.Run(pluginID+"/"+string(kind), func(t *testing.T) {
				repository := pluginRepository()
				repository.provider.PluginID = pluginID
				repository.entity.Entity.Kind = kind
				plugins := readyPlugin()
				plugins.status.ID = pluginID
				plugins.result = extensions.MetadataProviderResult{Outcome: extensions.MetadataOutcomeMatched}
				service := metadata.New(repository, metadata.Config{Secrets: secretResolverStub{value: "row-secret"}, Plugins: plugins})
				_, err := service.Run(context.Background(), repository.provider.ID, repository.entity.Entity.ID, "operator-1")
				if !errors.Is(err, storage.ErrMetadataProviderInvalid) {
					t.Fatalf("non-scene target was accepted: %v", err)
				}
				if len(plugins.calls) != 0 {
					t.Fatal("scene-only plugin was invoked for a non-scene target")
				}
			})
		}
	}
}

func TestJavDBSceneRefreshImportsOptedInCover(t *testing.T) {
	repository := pluginRepository()
	repository.provider.Key, repository.provider.PluginID = "javdb", storage.MetadataJavDBPluginID
	repository.provider.AutoGalleryPull = true
	repository.provider.ImageHosts = []string{"c0.jdbstatic.com"}
	repository.provider.AllowedFields = []string{"external_alias", "title", "images"}
	repository.entity.Aliases = []storage.CatalogEntityAlias{{Namespace: "javdb", ExternalID: "AbC123"}}
	approvedHosts(&repository.provider, "javdb.com", "c0.jdbstatic.com")
	plugins := readyPlugin()
	plugins.status.ID = storage.MetadataJavDBPluginID
	plugins.result = extensions.MetadataProviderResult{Outcome: extensions.MetadataOutcomeMatched,
		Claims: []extensions.MetadataFetchClaim{
			{Field: "external_alias", Value: json.RawMessage(`{"namespace":"javdb","externalId":"AbC123"}`), Evidence: json.RawMessage(`{}`), Confidence: 0.85, Authority: 20},
			{Field: "title", Value: json.RawMessage(`"Example title"`), Evidence: json.RawMessage(`{}`), Confidence: 0.85, Authority: 20},
			{Field: "images", Value: json.RawMessage(`[{"id":"AbC123:cover","url":"https://c0.jdbstatic.com/covers/example.jpg"}]`), Evidence: json.RawMessage(`{}`), Confidence: 0.85, Authority: 20},
		}}
	service := metadata.New(repository, metadata.Config{HTTPClient: imageResponses(http.StatusOK), Secrets: secretResolverStub{}, Plugins: plugins,
		ImageRoot: t.TempDir(), RuntimeRoot: t.TempDir(), MaxImageBytes: 1024, ImageImportsEnabled: true})
	result, err := service.Run(context.Background(), "provider-1", "scene-1", "operator-1")
	if err != nil || result.ImportedImageCount != 1 || repository.galleryImport == nil ||
		repository.artworkRecipe.TargetKind != storage.ArtworkTargetScene || repository.artworkRecipe.Role != string(storage.ArtworkRoleCover) {
		t.Fatalf("opted-in scene cover not imported: %#v, %#v, %v", result, repository.galleryImport, err)
	}
}

func TestTMDBPersonRefreshRequiresOneReviewedLink(t *testing.T) {
	repo := reviewGate(pluginRepository())
	accepted := time.Now().UTC()
	repo.provider.PluginID = storage.MetadataTMDBPluginID
	repo.provider.ContentProfile, repo.provider.TermsAcceptedAt = storage.MetadataContentProfileGeneral, &accepted
	repo.provider.AllowedFields = []string{"external_alias", "name"}
	repo.entity.Entity.Kind = storage.CatalogEntityPerformer
	repo.entity.Aliases = []storage.CatalogEntityAlias{
		{Namespace: "fixture:person", ExternalID: "11"},
		{Namespace: "fixture:person", ExternalID: "22"},
		{Namespace: "fixture:person", ExternalID: "33", RetiredInto: "22"},
	}
	plugins := readyPlugin()
	plugins.status.ID = storage.MetadataTMDBPluginID
	plugins.result = extensions.MetadataProviderResult{Outcome: extensions.MetadataOutcomeMatched, Claims: []extensions.MetadataFetchClaim{
		{Field: "external_alias", Value: json.RawMessage(`{"namespace":"fixture:person","externalId":"22"}`), Evidence: json.RawMessage(`{}`), Confidence: 1, Authority: 50},
		{Field: "name", Value: json.RawMessage(`"Remote Name"`), Evidence: json.RawMessage(`{}`), Confidence: 1, Authority: 50},
	}}
	service := metadata.New(repo, metadata.Config{Secrets: secretResolverStub{value: "key"}, Plugins: plugins})
	refresh := func() error {
		_, err := service.RunWithOptions(t.Context(), repo.provider.ID, repo.entity.Entity.ID, "operator", metadata.RunOptions{})
		return err
	}
	repo.decisions["33"] = storage.MetadataMatchMatched
	if err := refresh(); !hasFailureCode(err, "match_review_required") || len(plugins.calls) != 0 {
		t.Fatalf("unreviewed pair: %v, calls %d", err, len(plugins.calls))
	}
	repo.decisions["11"], repo.decisions["22"] = storage.MetadataMatchMatched, storage.MetadataMatchMatched
	if err := refresh(); !hasFailureCode(err, "match_review_required") || len(plugins.calls) != 0 {
		t.Fatalf("two approvals: %v, calls %d", err, len(plugins.calls))
	}
	repo.decisions["11"] = storage.MetadataMatchPending
	repo.decisionErr = errors.New("unavailable")
	if err := refresh(); !hasFailureCode(err, "match_decision_unavailable") || len(plugins.calls) != 0 {
		t.Fatalf("unavailable decisions: %v, calls %d", err, len(plugins.calls))
	}
	repo.decisionErr = nil
	if err := refresh(); err != nil || len(plugins.calls) != 1 || plugins.calls[0].Request.Entity.ExternalID != "22" || len(repo.claims) != 2 {
		t.Fatalf("reviewed second ID: %v, calls %d, claims %d", err, len(plugins.calls), len(repo.claims))
	}
}

func TestTMDBPersonSearchAndRefresh(t *testing.T) {
	repo := pluginRepository()
	accepted := time.Now().UTC()
	repo.provider.PluginID = storage.MetadataTMDBPluginID
	repo.provider.ContentProfile, repo.provider.TermsAcceptedAt = storage.MetadataContentProfileGeneral, &accepted
	repo.provider.AllowedFields = []string{"external_alias", "name", "overview"}
	repo.entity.Entity.Kind = storage.CatalogEntityPerformer
	repo.entity.Entity.Name = "Local Name"
	repo.entity.Aliases = append(repo.entity.Aliases, storage.CatalogEntityAlias{Namespace: "fixture:person", ExternalID: "12", RetiredInto: "14"}, storage.CatalogEntityAlias{Namespace: "fixture:company", ExternalID: "13"})
	plugins := readyPlugin()
	plugins.status.ID = storage.MetadataTMDBPluginID
	service := metadata.New(repo, metadata.Config{Secrets: secretResolverStub{value: "key"}, Plugins: plugins})
	run := func(options metadata.RunOptions) error {
		_, err := service.RunWithOptions(t.Context(), repo.provider.ID, repo.entity.Entity.ID, "operator", options)
		return err
	}
	plugins.result = extensions.MetadataProviderResult{Outcome: extensions.MetadataOutcomeCandidates, Candidates: []extensions.MetadataFetchCandidate{{ExternalID: "14", DisplayName: "Local Name", Evidence: json.RawMessage(`{}`)}}}
	for _, tc := range []struct {
		version, kind string
		want          bool
	}{
		{"0.1.6", "scene", true}, {"0.1.6", "performer", false},
		{"", "performer", false}, {"0.1.7", "performer", true},
	} {
		plugins.status.Version = tc.version
		if ready, err := service.ProviderPluginReady(t.Context(), repo.provider.ID, tc.kind); err != nil || ready != tc.want {
			t.Fatalf("%q %s: ready=%v err=%v", tc.version, tc.kind, ready, err)
		}
	}
	plugins.status.Version = "0.1.6"
	if err := run(metadata.RunOptions{}); !hasFailureCode(err, "plugin_upgrade_required") || !errors.Is(err, metadata.ErrPluginUpgradeRequired) || len(plugins.calls) != 0 {
		t.Fatalf("old movie-only plugin: %v calls %d", err, len(plugins.calls))
	}
	plugins.status.Version = "0.1.7"
	if _, err := service.RunWithOptions(t.Context(), repo.provider.ID, repo.entity.Entity.ID, metadata.RefreshRecurring.Actor(), metadata.RunOptions{Background: true}); err != nil || len(plugins.calls) != 0 {
		t.Fatalf("stale refresh searched unlinked performer: %v calls %d", err, len(plugins.calls))
	}
	if _, err := service.RunWithOptions(t.Context(), repo.provider.ID, repo.entity.Entity.ID, metadata.RefreshPersonSearch.Actor(), metadata.RunOptions{Background: true}); !hasFailureCode(err, "match_review_required") || len(repo.matchCandidates) != 1 || len(repo.claims) != 0 {
		t.Fatalf("unlinked refresh: %v candidates %v claims %v", err, repo.matchCandidates, repo.claims)
	}
	if r := plugins.calls[0].Request; !r.HoldForReview || r.Entity.ExternalID != "" || r.Entity.Name != "Local Name" || len(r.Entity.StashBoxIDs) > 0 {
		t.Fatalf("search: %+v", r)
	}
	plugins.result = extensions.MetadataProviderResult{Outcome: extensions.MetadataOutcomeMatched, Claims: []extensions.MetadataFetchClaim{
		{Field: "external_alias", Value: json.RawMessage(`{"namespace":"fixture:person","externalId":"14"}`), Evidence: json.RawMessage(`{}`), Confidence: 1, Authority: 50},
		{Field: "name", Value: json.RawMessage(`"Remote Name"`), Evidence: json.RawMessage(`{}`), Confidence: 1, Authority: 50},
	}}
	if err := run(metadata.RunOptions{}); !hasFailureCode(err, "invalid_result") || len(repo.claims) != 0 {
		t.Fatalf("name result bypassed review: %v", err)
	}
	if err := run(metadata.RunOptions{ExternalID: "14"}); !hasFailureCode(err, "match_review_required") || len(repo.claims) != 0 || repo.matchCandidates[0].DisplayName != "Remote Name" {
		t.Fatalf("new person ID not held: %v %+v", err, repo.matchCandidates)
	}
	repo.matchDecision = storage.MetadataMatchKeepSeparate
	if err := run(metadata.RunOptions{ExternalID: "14"}); !hasFailureCode(err, "match_rejected_by_operator") {
		t.Fatalf("lost decision: %v", err)
	}
	repo.entity.Aliases = append(repo.entity.Aliases, storage.CatalogEntityAlias{Namespace: "fixture:person", ExternalID: "14"})
	repo.matchDecision = storage.MetadataMatchMatched
	if err := run(metadata.RunOptions{}); err != nil || len(repo.claims) != 2 {
		t.Fatalf("linked refresh: %v %+v", err, repo.claims)
	}
	if r := plugins.calls[len(plugins.calls)-1].Request; r.HoldForReview || r.Entity.ExternalID != "14" || len(r.Entity.StashBoxIDs) > 0 {
		t.Fatalf("wrong identity: %+v", r)
	}
	for _, alias := range []string{`{"namespace":"fixture","externalId":"14"}`, `{"namespace":"fixture:person","externalId":"42"}`} {
		plugins.result.Claims[0].Value = json.RawMessage(alias)
		if err := run(metadata.RunOptions{}); !hasFailureCode(err, "invalid_result") || len(repo.claims) != 2 {
			t.Fatalf("invalid identity %s: %v", alias, err)
		}
	}
	calls := len(plugins.calls)
	if err := run(metadata.RunOptions{ExternalID: "tv:14"}); err == nil || len(plugins.calls) != calls {
		t.Fatalf("malformed id: %v", err)
	}
}
