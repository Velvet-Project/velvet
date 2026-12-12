package metadata_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/metadata"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func (stub *pluginProvidersStub) InvokeMetadataCandidateImages(_ context.Context, id string,
	call extensions.MetadataCandidateImagesCall) (extensions.MetadataCandidateImagesResult, error) {
	stub.imageCalls = append(stub.imageCalls, call)
	if id != stub.status.ID {
		return extensions.MetadataCandidateImagesResult{}, extensions.ErrMetadataProviderUnavailable
	}
	result := stub.images
	result.Plugin = stub.status
	return result, stub.imagesErr
}

func approvedHosts(provider *storage.MetadataProvider, hosts ...string) {
	provider.HostApprovals = nil
	for _, candidate := range provider.ProviderHostCandidates() {
		for _, host := range hosts {
			if candidate.Host == host {
				candidate.ApprovedBy = "admin"
				provider.HostApprovals = append(provider.HostApprovals, candidate)
			}
		}
	}
}

func TestPluginProviderBindsOnlyTheHostsAnAdministratorApproved(t *testing.T) {
	repository := pluginRepository()
	repository.provider.Endpoint = "https://box.example.org/graphql"
	repository.provider.ImageHosts = []string{"img.example.org", "cdn.example.org"}
	approvedHosts(&repository.provider, "box.example.org", "img.example.org")
	plugins := readyPlugin()
	plugins.result = extensions.MetadataProviderResult{Outcome: extensions.MetadataOutcomeNoMatch}
	service := metadata.New(repository, metadata.Config{Secrets: secretResolverStub{value: "row-secret"}, Plugins: plugins})
	_, _ = service.Run(context.Background(), "provider-1", "scene-1", "operator-1")
	if len(plugins.calls) != 1 || plugins.calls[0].ApprovedHosts.Endpoint != "box.example.org" ||
		strings.Join(plugins.calls[0].ApprovedHosts.Images, ",") != "img.example.org" {
		t.Fatalf("plugin call did not carry exactly the approved hosts: %#v", plugins.calls)
	}
	repository.provider.Endpoint = "https://moved.example.org/graphql"
	_, _ = service.Run(context.Background(), "provider-1", "scene-1", "operator-1")
	if len(plugins.calls) != 2 || plugins.calls[1].ApprovedHosts.Endpoint != "" {
		t.Fatalf("an approval followed a changed endpoint host: %#v", plugins.calls[1].ApprovedHosts)
	}
}

func TestPluginTMDBProviderStaysGeneralContentWithAcceptedTerms(t *testing.T) {
	accepted := time.Now().UTC()
	for name, mutate := range map[string]func(*storage.MetadataProvider){
		"adult profile": func(provider *storage.MetadataProvider) {
			provider.ContentProfile = storage.MetadataContentProfileAdult
		},
		"terms pending": func(provider *storage.MetadataProvider) { provider.TermsAcceptedAt = nil },
		"unspecified": func(provider *storage.MetadataProvider) {
			provider.ContentProfile = storage.MetadataContentProfileUnspecified
		},
	} {
		repository := pluginRepository()
		repository.sceneContentType = "film"
		repository.provider.Key, repository.provider.PluginID = "tmdb", storage.MetadataTMDBPluginID
		repository.provider.ContentProfile, repository.provider.TermsAcceptedAt = storage.MetadataContentProfileGeneral, &accepted
		mutate(&repository.provider)
		plugins := readyPlugin()
		plugins.status.ID = storage.MetadataTMDBPluginID
		service := metadata.New(repository, metadata.Config{Secrets: secretResolverStub{value: "token"}, Plugins: plugins})
		if _, err := service.Run(context.Background(), "provider-1", "scene-1", "operator-1"); !errors.Is(err, metadata.ErrContentIneligible) ||
			len(plugins.calls) != 0 {
			t.Fatalf("%s: the TMDB plugin was asked to fetch: %v (%d calls)", name, err, len(plugins.calls))
		}
	}
	repository := pluginRepository()
	repository.sceneContentType = "film"
	repository.provider.Key, repository.provider.PluginID = "tmdb", storage.MetadataTMDBPluginID
	repository.provider.ContentProfile, repository.provider.TermsAcceptedAt = storage.MetadataContentProfileGeneral, &accepted
	plugins := readyPlugin()
	plugins.status.ID = storage.MetadataTMDBPluginID
	plugins.result = extensions.MetadataProviderResult{Outcome: extensions.MetadataOutcomeNoMatch}
	service := metadata.New(repository, metadata.Config{Secrets: secretResolverStub{value: "token"}, Plugins: plugins})
	if _, err := service.Run(context.Background(), "provider-1", "scene-1", "operator-1"); errors.Is(err, metadata.ErrContentIneligible) ||
		len(plugins.calls) != 1 {
		t.Fatalf("an eligible TMDB plugin provider was refused: %v", err)
	}
}

func TestTMDBRequiresResolvedFilmBeforeLookup(t *testing.T) {
	accepted := time.Now().UTC()
	for _, kind := range []string{"scene", "conflict", "unclassified", ""} {
		repo := pluginRepository()
		repo.provider.PluginID = storage.MetadataTMDBPluginID // custom key must not bypass the restriction
		repo.provider.ContentProfile, repo.provider.TermsAcceptedAt = storage.MetadataContentProfileGeneral, &accepted
		repo.sceneContentType = kind
		plugins := readyPlugin()
		plugins.status.ID = storage.MetadataTMDBPluginID
		service := metadata.New(repo, metadata.Config{Secrets: secretResolverStub{value: "token"}, Plugins: plugins})
		for _, opts := range []metadata.RunOptions{{}, {SearchQuery: "test"}, {ExternalID: "123"}, {Background: true}} {
			if _, err := service.RunWithOptions(context.Background(), "provider-1", "scene-1", "operator-1", opts); !errors.Is(err, metadata.ErrContentIneligible) || len(plugins.calls) != 0 {
				t.Fatalf("type %q with %+v: err=%v calls=%d", kind, opts, err, len(plugins.calls))
			}
		}
	}
}

func TestPluginStashBoxProviderReceivesCoreSceneHints(t *testing.T) {
	repository := pluginRepository()
	repository.provider.Key, repository.provider.PluginID = "stashdb", storage.MetadataStashBoxPluginID
	repository.entity.Aliases = nil
	repository.matchPaths = []string{"/library/North Studio/North Studio - A Distinct Scene Title.mp4"}
	plugins := readyPlugin()
	plugins.status.ID = storage.MetadataStashBoxPluginID
	plugins.result = extensions.MetadataProviderResult{Outcome: extensions.MetadataOutcomeNoMatch}
	service := metadata.New(repository, metadata.Config{Secrets: secretResolverStub{value: "key"}, Plugins: plugins})
	_, _ = service.Run(context.Background(), "provider-1", "scene-1", "operator-1")
	if len(plugins.calls) != 1 || len(plugins.calls[0].Request.Entity.TitleHints) == 0 ||
		len(plugins.calls[0].Request.Entity.StudioHints) == 0 {
		t.Fatalf("the stash-box plugin did not receive Core's scene hints: %#v", plugins.calls)
	}
}

func TestPluginClaimTimesAreOpaqueEvidenceAndCoreStampsObservation(t *testing.T) {
	repository := pluginRepository()
	plugins := readyPlugin()
	plugins.result = extensions.MetadataProviderResult{Outcome: extensions.MetadataOutcomeMatched, Claims: []extensions.MetadataFetchClaim{
		{Field: "external_alias", Value: json.RawMessage(`{"namespace":"fixture","externalId":"future","observedAt":"2999-01-01T00:00:00Z"}`),
			Evidence: json.RawMessage(`{"observedAt":"2999-01-01T00:00:00Z","updatedAt":"2999-01-01T00:00:00Z"}`), Confidence: 1, Authority: 50},
		{Field: "external_alias", Value: json.RawMessage(`{"namespace":"fixture","externalId":"past","observedAt":"1970-01-01T00:00:00Z"}`),
			Evidence: json.RawMessage(`{"observedAt":"1970-01-01T00:00:00Z","cacheExpiresAt":"1970-01-02T00:00:00Z"}`), Confidence: 1, Authority: 50},
	}}
	service := metadata.New(repository, metadata.Config{Secrets: secretResolverStub{}, Plugins: plugins})
	before := time.Now().UTC()
	if _, err := service.Run(context.Background(), "provider-1", "scene-1", "operator-1"); err != nil {
		t.Fatal(err)
	}
	after := time.Now().UTC()
	if len(repository.claims) != 2 {
		t.Fatalf("claims were not stored: %#v", repository.claims)
	}
	for _, claim := range repository.claims {
		if claim.ObservedAt.Before(before) || claim.ObservedAt.After(after) || !claim.ObservedAt.Equal(repository.claims[0].ObservedAt) {
			t.Fatalf("a plugin-supplied time drove the observation time: %#v", repository.claims)
		}
	}
}

// candidateImageFixture serves review images over TLS and returns the
// provider whose image host is that server.
func candidateImageFixture(t *testing.T) (*httptest.Server, *providerRepositoryStub, string) {
	t.Helper()
	server := httptest.NewTLSServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		response.Header().Set("Content-Type", "image/jpeg")
		_, _ = response.Write([]byte("portrait:" + request.URL.Path))
	}))
	t.Cleanup(server.Close)
	parsed, _ := url.Parse(server.URL)
	repository := pluginRepository()
	repository.provider.Endpoint = "https://box.example.org/graphql"
	repository.provider.ImageHosts = []string{parsed.Hostname()}
	approvedHosts(&repository.provider, "box.example.org", parsed.Hostname())
	repository.matchCandidate = storage.MetadataMatchCandidate{ID: "candidate-1", ProviderID: "provider-1", Available: true,
		EntityKind: "performer", ExternalID: "performer-9", DisplayName: "Performer",
		EvidenceJSON: json.RawMessage(`{"plugin":{"id":"app.velvetproject.metadata.fixture"},"sourceEvidence":{"nameOnly":true,"imageCount":2}}`)}
	return server, repository, server.URL
}

func TestPluginReviewImagesUseCandidateEvidenceOrCandidateImagesOverApprovedHosts(t *testing.T) {
	server, repository, base := candidateImageFixture(t)
	plugins := readyPlugin()
	plugins.images = extensions.MetadataCandidateImagesResult{Outcome: extensions.MetadataOutcomeMatched,
		Images: []extensions.MetadataCandidateImage{{URL: base + "/resolved.jpg", Width: 600, Height: 900}}}
	service := metadata.New(repository, metadata.Config{HTTPClient: server.Client(), MaxImageBytes: 1024,
		Secrets: secretResolverStub{value: "row-secret"}, Plugins: plugins})
	image, err := metadata.NewMatchReview(repository, service).CandidateImage(context.Background(), "provider-1", "candidate-1")
	if err != nil || string(image.Data) != "portrait:/resolved.jpg" || len(plugins.imageCalls) != 1 {
		t.Fatalf("candidate_images was not used for a name-only candidate: %#v %v", image, err)
	}
	call := plugins.imageCalls[0]
	if call.Candidate != (extensions.MetadataCandidate{Kind: "performer", ExternalID: "performer-9"}) ||
		call.Credential != "row-secret" || call.ApprovedHosts.Endpoint != "box.example.org" ||
		call.Provider.Key != "fixture" || call.Provider.Endpoint != "https://box.example.org/graphql" {
		t.Fatalf("candidate_images call did not carry the candidate and binding: %#v", call)
	}

	repository.matchCandidate.EvidenceJSON = json.RawMessage(`{"plugin":{"id":"app.velvetproject.metadata.fixture"},` +
		`"sourceEvidence":{"images":[{"url":"` + base + `/evidence.jpg","width":1,"height":1}]}}`)
	image, err = metadata.NewMatchReview(repository, service).CandidateImage(context.Background(), "provider-1", "candidate-1")
	if err != nil || string(image.Data) != "portrait:/evidence.jpg" || len(plugins.imageCalls) != 1 {
		t.Fatalf("an image already in the candidate evidence was not used directly: %#v %v", image, err)
	}

	approvedHosts(&repository.provider, "box.example.org")
	if _, err := metadata.NewMatchReview(repository, service).CandidateImage(context.Background(), "provider-1", "candidate-1"); !errors.Is(err, metadata.ErrOutboundDisabled) {
		t.Fatalf("an unapproved image host was fetched for a plugin provider: %v", err)
	}
}

// hostImageClient serves a review image from any host and records each host
// Core contacted; redirects maps a host and path to the URL it redirects to.
func hostImageClient(contacted *[]string, redirects map[string]string) *http.Client {
	return &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		*contacted = append(*contacted, request.URL.Host)
		if location, found := redirects[request.URL.Host+request.URL.Path]; found {
			return &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": []string{location}},
				Body: io.NopCloser(strings.NewReader(""))}, nil
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"image/jpeg"}},
			Body: io.NopCloser(strings.NewReader("portrait:" + request.URL.Host + request.URL.Path))}, nil
	})}
}

func hostImageRepository() *providerRepositoryStub {
	repository := pluginRepository()
	repository.provider.Endpoint = "https://box.example.org/graphql"
	repository.provider.ImageHosts = []string{"img.example.org", "cdn.example.org"}
	approvedHosts(&repository.provider, "box.example.org", "img.example.org")
	repository.matchCandidate = storage.MetadataMatchCandidate{ID: "candidate-1", ProviderID: "provider-1", Available: true,
		EntityKind: "performer", ExternalID: "performer-9", DisplayName: "Performer",
		EvidenceJSON: json.RawMessage(`{"plugin":{"id":"app.velvetproject.metadata.fixture"},"sourceEvidence":{"nameOnly":true,"imageCount":2}}`)}
	return repository
}

func TestPluginReviewImagesUseTheFirstImageOnAnApprovedHost(t *testing.T) {
	var contacted []string
	repository := hostImageRepository()
	plugins := readyPlugin()
	plugins.images = extensions.MetadataCandidateImagesResult{Outcome: extensions.MetadataOutcomeMatched,
		Images: []extensions.MetadataCandidateImage{{URL: "https://cdn.example.org/first.jpg"},
			{URL: "https://img.example.org/second.jpg"}}}
	service := metadata.New(repository, metadata.Config{HTTPClient: hostImageClient(&contacted, nil), MaxImageBytes: 1024,
		Secrets: secretResolverStub{}, Plugins: plugins})
	image, err := metadata.NewMatchReview(repository, service).CandidateImage(context.Background(), "provider-1", "candidate-1")
	if err != nil || string(image.Data) != "portrait:img.example.org/second.jpg" || strings.Join(contacted, ",") != "img.example.org" {
		t.Fatalf("candidate_images did not yield the first approved image: %#v, contacted %v, %v", image, contacted, err)
	}

	contacted = nil
	repository.matchCandidate.EvidenceJSON = json.RawMessage(`{"plugin":{"id":"app.velvetproject.metadata.fixture"},"sourceEvidence":{"images":[` +
		`{"url":"https://cdn.example.org/evidence-1.jpg"},{"url":"https://img.example.org/evidence-2.jpg"}]}}`)
	image, err = metadata.NewMatchReview(repository, service).CandidateImage(context.Background(), "provider-1", "candidate-1")
	if err != nil || string(image.Data) != "portrait:img.example.org/evidence-2.jpg" || len(plugins.imageCalls) != 1 ||
		strings.Join(contacted, ",") != "img.example.org" {
		t.Fatalf("candidate evidence did not yield its first approved image: %#v, contacted %v, %v", image, contacted, err)
	}

	contacted = nil
	repository.matchCandidate.EvidenceJSON = json.RawMessage(`{"plugin":{"id":"app.velvetproject.metadata.fixture"},"sourceEvidence":{"images":[` +
		`{"url":"https://cdn.example.org/evidence-1.jpg"}]}}`)
	plugins.images.Images = []extensions.MetadataCandidateImage{{URL: "https://cdn.example.org/only.jpg"}}
	if _, err := metadata.NewMatchReview(repository, service).CandidateImage(context.Background(), "provider-1", "candidate-1"); !errors.Is(err, metadata.ErrOutboundDisabled) ||
		len(contacted) != 0 {
		t.Fatalf("a candidate without an approved image was fetched: contacted %v, %v", contacted, err)
	}
}

func TestPluginReviewImagesDoNotFollowARedirectOffTheApprovedHosts(t *testing.T) {
	var contacted []string
	repository := hostImageRepository()
	repository.matchCandidate.EvidenceJSON = json.RawMessage(`{"plugin":{"id":"app.velvetproject.metadata.fixture"},"sourceEvidence":{"images":[` +
		`{"url":"https://img.example.org/portrait.jpg"}]}}`)
	service := metadata.New(repository, metadata.Config{MaxImageBytes: 1024, Secrets: secretResolverStub{}, Plugins: readyPlugin(),
		HTTPClient: hostImageClient(&contacted, map[string]string{"img.example.org/portrait.jpg": "https://cdn.example.org/portrait.jpg"})})
	if _, err := metadata.NewMatchReview(repository, service).CandidateImage(context.Background(), "provider-1", "candidate-1"); err == nil ||
		strings.Join(contacted, ",") != "img.example.org" {
		t.Fatalf("a review image redirect left the approved hosts: contacted %v, %v", contacted, err)
	}

	contacted = nil
	service = metadata.New(repository, metadata.Config{MaxImageBytes: 1024, Secrets: secretResolverStub{}, Plugins: readyPlugin(),
		HTTPClient: hostImageClient(&contacted, map[string]string{"img.example.org/portrait.jpg": "https://img.example.org/moved.jpg"})})
	image, err := metadata.NewMatchReview(repository, service).CandidateImage(context.Background(), "provider-1", "candidate-1")
	if err != nil || string(image.Data) != "portrait:img.example.org/moved.jpg" {
		t.Fatalf("a redirect within an approved host was refused: %#v, contacted %v, %v", image, contacted, err)
	}
}

func TestPluginReviewImagesUseAStoredTopLevelImageBeforeThePlugin(t *testing.T) {
	var contacted []string
	repository := hostImageRepository()
	// Candidates the built-in adapter stored before the migration, and those
	// Core builds from a plugin's claims, keep images at the top level.
	repository.matchCandidate.EvidenceJSON = json.RawMessage(`{"providerId":"performer-9","nameOnly":true,"images":[` +
		`{"id":"a","url":"https://cdn.example.org/legacy-1.jpg"},{"id":"b","url":"https://img.example.org/legacy-2.jpg"}]}`)
	plugins := readyPlugin()
	plugins.imagesErr = extensions.ErrMetadataProviderUnavailable
	service := metadata.New(repository, metadata.Config{HTTPClient: hostImageClient(&contacted, nil), MaxImageBytes: 1024,
		Secrets: secretResolverStub{}, Plugins: plugins})
	image, err := metadata.NewMatchReview(repository, service).CandidateImage(context.Background(), "provider-1", "candidate-1")
	if err != nil || string(image.Data) != "portrait:img.example.org/legacy-2.jpg" || len(plugins.imageCalls) != 0 {
		t.Fatalf("a stored approved image needed the plugin: %#v, calls %d, %v", image, len(plugins.imageCalls), err)
	}
	service = metadata.New(repository, metadata.Config{HTTPClient: hostImageClient(&contacted, nil), MaxImageBytes: 1024,
		Secrets: secretResolverStub{}})
	if image, err := metadata.NewMatchReview(repository, service).CandidateImage(context.Background(), "provider-1", "candidate-1"); err != nil ||
		string(image.Data) != "portrait:img.example.org/legacy-2.jpg" {
		t.Fatalf("a stored approved image needed an installed plugin: %#v, %v", image, err)
	}
}

func TestPluginReviewImagesNeedAV2Plugin(t *testing.T) {
	server, repository, _ := candidateImageFixture(t)
	plugins := readyPlugin()
	plugins.imagesErr = extensions.ErrMetadataProviderUpgradeRequired
	service := metadata.New(repository, metadata.Config{HTTPClient: server.Client(), MaxImageBytes: 1024,
		Secrets: secretResolverStub{}, Plugins: plugins})
	if _, err := metadata.NewMatchReview(repository, service).CandidateImage(context.Background(), "provider-1", "candidate-1"); !errors.Is(err, metadata.ErrPluginUpgradeRequired) ||
		!errors.Is(err, metadata.ErrPluginUnavailable) {
		t.Fatalf("a v1-only plugin did not report upgrade required: %v", err)
	}
	plugins.imagesErr = nil
	plugins.images = extensions.MetadataCandidateImagesResult{Outcome: extensions.MetadataOutcomeNoMatch}
	if _, err := metadata.NewMatchReview(repository, service).CandidateImage(context.Background(), "provider-1", "candidate-1"); !errors.Is(err, metadata.ErrInvalidResult) {
		t.Fatalf("a candidate without images was not an invalid result: %v", err)
	}
}

func TestPluginProviderReceivesEveryFingerprintGroupAndTheProviderName(t *testing.T) {
	repository := pluginRepository()
	repository.provider.IncludeFingerprints = true
	for index := 0; index < 45; index++ {
		repository.fingerprints = append(repository.fingerprints, storage.MediaFingerprint{
			BlobID: fmt.Sprintf("blob-%02d", index), Algorithm: storage.FingerprintOSHash,
			AlgorithmVersion: storage.FingerprintOSHashVersion, Value: fmt.Sprintf("%016x", index+1)})
	}
	plugins := readyPlugin()
	plugins.result = extensions.MetadataProviderResult{Outcome: extensions.MetadataOutcomeNoMatch}
	service := metadata.New(repository, metadata.Config{Secrets: secretResolverStub{}, Plugins: plugins})
	_, _ = service.Run(context.Background(), "provider-1", "scene-1", "operator-1")
	if len(plugins.calls) != 1 || len(plugins.calls[0].Request.Entity.Fingerprints) != 45 ||
		plugins.calls[0].Request.Provider.Name != "Fixture" {
		t.Fatalf("the plugin did not receive every fingerprint group and the provider name: %d groups, %#v",
			len(plugins.calls[0].Request.Entity.Fingerprints), plugins.calls[0].Request.Provider)
	}
}

func TestPluginCandidatesMarkedDeletedAreUnavailable(t *testing.T) {
	repository := pluginRepository()
	repository.entity.Entity.Kind = "performer"
	plugins := readyPlugin()
	plugins.result = extensions.MetadataProviderResult{Outcome: extensions.MetadataOutcomeCandidates,
		Candidates: []extensions.MetadataFetchCandidate{
			{ExternalID: "live", DisplayName: "Live", Evidence: json.RawMessage(`{"deleted":false}`)},
			{ExternalID: "gone", DisplayName: "Gone", Evidence: json.RawMessage(`{"deleted":true,"mergedIntoId":""}`)},
			{ExternalID: "merged", DisplayName: "Merged", Evidence: json.RawMessage(`{"deleted":true,"mergedIntoId":"live"}`)},
		}}
	service := metadata.New(repository, metadata.Config{Secrets: secretResolverStub{}, Plugins: plugins})
	_, _ = service.Run(context.Background(), "provider-1", "scene-1", "operator-1")
	unavailable := map[string]bool{}
	for _, candidate := range repository.matchCandidates {
		unavailable[candidate.ExternalID] = candidate.Unavailable
	}
	if len(unavailable) != 3 || unavailable["live"] || !unavailable["gone"] || unavailable["merged"] {
		t.Fatalf("performer candidate availability did not follow deletion and merge: %#v", unavailable)
	}
	repository.entity.Entity.Kind = "scene"
	_, _ = service.Run(context.Background(), "provider-1", "scene-1", "operator-1")
	for _, candidate := range repository.matchCandidates {
		if candidate.ExternalID == "merged" && !candidate.Unavailable {
			t.Fatalf("a deleted non-performer candidate stayed available after a merge: %#v", candidate)
		}
	}
}

func TestCandidateImagePluginHonorsFailureCooldown(t *testing.T) {
	for _, code := range []string{"rate_limited", "permission_denied"} {
		t.Run(code, func(t *testing.T) {
			server, repository, _ := candidateImageFixture(t)
			plugins := readyPlugin()
			plugins.images = extensions.MetadataCandidateImagesResult{Outcome: extensions.MetadataOutcomeFailed,
				Failure: &extensions.MetadataFetchFailure{Code: code, RetryAfterSeconds: 120}}
			service := metadata.New(repository, metadata.Config{HTTPClient: server.Client(), Secrets: secretResolverStub{}, Plugins: plugins})
			if _, err := metadata.NewMatchReview(repository, service).CandidateImage(context.Background(), "provider-1", "candidate-1"); !hasFailureCode(err, code) {
				t.Fatalf("first image failure: %v", err)
			}
			_, err := metadata.NewMatchReview(repository, service).CandidateImage(context.Background(), "provider-1", "candidate-1")
			if !hasFailureCode(err, "rate_limited") || metadata.RetryAt(err).Before(time.Now().Add(110*time.Second)) || len(plugins.imageCalls) != 1 {
				t.Fatalf("image request ignored cooldown: calls=%d err=%v", len(plugins.imageCalls), err)
			}
		})
	}
}

func TestFilmTMDBFolderLookup(t *testing.T) {
	accepted := time.Now().UTC()
	for _, tc := range []struct {
		name   string
		paths  []string
		linked string
		opts   metadata.RunOptions
		want   string
	}{
		{"folder", []string{"Example (2020) {tmdb-123}/movie.mkv"}, "", metadata.RunOptions{}, "123"},
		{"bulk", []string{"Example [TMDB-123]/a.mp4", "Example {tmdb-123}/extras/b.mp4"}, "", metadata.RunOptions{Background: true}, "123"},
		{"ambiguous", []string{"A {tmdb-123}/a.mp4", "B {tmdb-456}/b.mp4"}, "", metadata.RunOptions{}, ""},
		{"malformed", []string{"Title {tmdb-0}/file {tmdb-123}.mp4"}, "", metadata.RunOptions{}, ""},
		{"linked", []string{"Title {tmdb-123}/file.mp4"}, "456", metadata.RunOptions{}, "456"},
		{"explicit", []string{"Title {tmdb-123}/file.mp4"}, "456", metadata.RunOptions{ExternalID: "789"}, "789"},
		{"manual search", []string{"Title {tmdb-123}/file.mp4"}, "", metadata.RunOptions{SearchQuery: "Another movie"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := pluginRepository()
			repo.sceneContentType = "film"
			repo.provider.Key, repo.provider.PluginID = "plugin-tmdb", storage.MetadataTMDBPluginID
			repo.provider.ContentProfile, repo.provider.TermsAcceptedAt = storage.MetadataContentProfileGeneral, &accepted
			repo.matchPaths = tc.paths
			if tc.linked != "" {
				repo.entity.Aliases = []storage.CatalogEntityAlias{{Namespace: repo.provider.Key, ExternalID: tc.linked}}
			}
			plugins := readyPlugin()
			plugins.status.ID = storage.MetadataTMDBPluginID
			plugins.result = extensions.MetadataProviderResult{Outcome: extensions.MetadataOutcomeNoMatch}
			service := metadata.New(repo, metadata.Config{Secrets: secretResolverStub{value: "token"}, Plugins: plugins})
			_, err := service.RunWithOptions(context.Background(), "provider-1", "scene-1", "operator-1", tc.opts)
			if len(plugins.calls) != 1 || plugins.calls[0].Request.Entity.ExternalID != tc.want {
				t.Fatalf("want external ID %q, got %#v, err %v", tc.want, plugins.calls, err)
			}
		})
	}
}
