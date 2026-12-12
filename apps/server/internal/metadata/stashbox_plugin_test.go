package metadata_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/metadata"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// These tests cover what Core still does around a stash-box or TMDB fetch now
// that the fetch itself runs in the first-party plugins: the entity, hints,
// fingerprints, overrides, and credential Core discloses, and how it stores,
// reviews, merges, and imports what the plugin returns. Each replays the
// plugin's recorded envelope for the case its built-in predecessor covered
// (testdata/plugin-parity/stashbox/cases, copied from velvet-plugins). The
// GraphQL requests themselves are the plugin's own tests' concern.

// recordedStashBox replays one recorded stash-box case as a ready plugin.
func recordedStashBox(t *testing.T, name string) *pluginProvidersStub {
	t.Helper()
	return &pluginProvidersStub{status: extensions.MetadataProviderPlugin{ID: storage.MetadataStashBoxPluginID,
		Version: "0.0.0", State: extensions.MetadataPluginReady,
		Contracts: []string{"metadata-provider.v1", "metadata-provider.v2"}, ProviderEndpointHosts: true},
		result: recordedEnvelope(t, filepath.Join("stashbox", "cases", name, "envelope.json"))}
}

func recordedEnvelope(t *testing.T, path string) extensions.MetadataProviderResult {
	t.Helper()
	var envelope struct {
		Contract   string                              `json:"contract"`
		Outcome    string                              `json:"outcome"`
		Claims     []extensions.MetadataFetchClaim     `json:"claims"`
		Candidates []extensions.MetadataFetchCandidate `json:"candidates"`
		Failure    *extensions.MetadataFetchFailure    `json:"failure"`
	}
	decoder := json.NewDecoder(bytes.NewReader(parityFixture(t, filepath.Dir(path), filepath.Base(path))))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&envelope); err != nil {
		t.Fatal(err)
	}
	// The extension host hands Core compact JSON, as the plugin writes it.
	for index := range envelope.Claims {
		envelope.Claims[index].Value = compactJSON(t, envelope.Claims[index].Value)
		envelope.Claims[index].Evidence = compactJSON(t, envelope.Claims[index].Evidence)
	}
	for index := range envelope.Candidates {
		envelope.Candidates[index].Evidence = compactJSON(t, envelope.Candidates[index].Evidence)
	}
	return extensions.MetadataProviderResult{Contract: envelope.Contract, Outcome: envelope.Outcome,
		Claims: envelope.Claims, Candidates: envelope.Candidates, Failure: envelope.Failure}
}

func compactJSON(t *testing.T, value json.RawMessage) json.RawMessage {
	t.Helper()
	var compacted bytes.Buffer
	if err := json.Compact(&compacted, value); err != nil {
		t.Fatal(err)
	}
	return compacted.Bytes()
}

// stashBoxPluginRepository is a StashDB connection backed by the stash-box
// plugin, as the migration and setup presets create it.
func stashBoxPluginRepository(entity storage.CatalogEntityGraph, fields ...string) *providerRepositoryStub {
	provider := storage.MetadataProvider{ID: "provider-1", LibraryID: "library-1", Key: "stashdb", Name: "StashDB",
		Version: "stash-box-v1", Adapter: storage.MetadataProviderAdapterPlugin, PluginID: storage.MetadataStashBoxPluginID,
		ContentProfile: storage.MetadataContentProfileAdult, Enabled: true, OutboundEnabled: true,
		Endpoint: "https://stashdb.org/graphql", SecretReference: "stored:provider-1", AllowedFields: fields,
		Timeout: time.Second, MaxResultBytes: 64 << 10, RequestBudget: 25}
	approvedHosts(&provider, "stashdb.org")
	return &providerRepositoryStub{provider: provider, entity: entity}
}

func catalogEntity(id string, kind storage.CatalogEntityKind, name string, aliases ...storage.CatalogEntityAlias) storage.CatalogEntityGraph {
	return storage.CatalogEntityGraph{Entity: storage.CatalogEntity{ID: id, LibraryID: "library-1", Kind: kind, Name: name},
		Aliases: aliases}
}

// requireCaseDisclosure requires the plugin to have been asked for exactly
// the entity the case was recorded against. linkedIDs are the stash-box
// identities Core also discloses for an entity already linked in a stash-box
// namespace; the recordings omit them.
func requireCaseDisclosure(t *testing.T, plugins *pluginProvidersStub, name string, linkedIDs ...string) {
	t.Helper()
	var recorded struct {
		Entity        map[string]any `json:"entity"`
		HoldForReview bool           `json:"holdForReview"`
	}
	if err := json.Unmarshal(parityFixture(t, filepath.Join("stashbox", "cases", name), "case.json"), &recorded); err != nil {
		t.Fatal(err)
	}
	if len(linkedIDs) > 0 {
		recorded.Entity["stashBoxIds"] = linkedIDs
	}
	expected, err := json.Marshal(recorded.Entity)
	if err != nil {
		t.Fatal(err)
	}
	if len(plugins.calls) == 0 {
		t.Fatal("the plugin was not invoked")
	}
	request := plugins.calls[len(plugins.calls)-1].Request
	disclosed, err := json.Marshal(request.Entity)
	if err != nil {
		t.Fatal(err)
	}
	if !jsonEqual(t, disclosed, expected) || request.HoldForReview != recorded.HoldForReview {
		t.Fatalf("Core disclosed %s (hold %t), the case was recorded for %s (hold %t)", disclosed,
			request.HoldForReview, expected, recorded.HoldForReview)
	}
}

func sourceEvidence(t *testing.T, evidence json.RawMessage) map[string]any {
	t.Helper()
	var value struct {
		SourceEvidence map[string]any `json:"sourceEvidence"`
	}
	if err := json.Unmarshal(evidence, &value); err != nil || value.SourceEvidence == nil {
		t.Fatalf("evidence lacks the plugin's own evidence: %s", evidence)
	}
	return value.SourceEvidence
}

func TestStashBoxPluginPerformerMatchUsesTheRowCredentialAndKeepsExplainableClaims(t *testing.T) {
	plugins := recordedStashBox(t, "performer-search-then-detail")
	repository := stashBoxPluginRepository(catalogEntity("entity-1", storage.CatalogEntityPerformer, "Local name"),
		"external_alias", "name")
	service := metadata.New(repository, metadata.Config{Secrets: secretResolverStub{value: "stash-box-secret"}, Plugins: plugins})
	result, err := service.Run(context.Background(), "provider-1", "entity-1", "operator-1")
	if err != nil || result.ClaimCount != 2 || len(repository.claims) != 2 {
		t.Fatalf("stash-box performer match was not stored: %#v, %#v, %v", result, repository.claims, err)
	}
	requireCaseDisclosure(t, plugins, "performer-search-then-detail")
	call := plugins.calls[0]
	if call.Credential != "stash-box-secret" || call.ApprovedHosts.Endpoint != "stashdb.org" ||
		call.Request.Provider.Endpoint != "https://stashdb.org/graphql" || call.Request.Provider.Key != "stashdb" {
		t.Fatalf("plugin was not bound to the row's credential and approved endpoint: %#v", call)
	}
	for _, value := range repository.claims {
		if len(sourceEvidence(t, value.EvidenceJSON)) == 0 {
			t.Fatalf("stash-box match lost explainable evidence: %#v", repository.claims)
		}
	}
}

func TestStashBoxPluginPerformerSearchKeepsIdentityDetailsForManualReview(t *testing.T) {
	plugins := recordedStashBox(t, "performer-search-duplicate-names-review")
	repository := stashBoxPluginRepository(catalogEntity("entity-1", storage.CatalogEntityPerformer, "Clara Rune"),
		"external_alias", "name")
	service := metadata.New(repository, metadata.Config{Secrets: secretResolverStub{value: "stash-box-secret"}, Plugins: plugins})
	if _, err := service.Run(context.Background(), "provider-1", "entity-1", "operator-1"); !errors.Is(err, metadata.ErrAmbiguousMatch) {
		t.Fatalf("duplicate performer names should require review: %v", err)
	}
	requireCaseDisclosure(t, plugins, "performer-search-duplicate-names-review")
	if len(repository.matchCandidates) != 2 || len(repository.claims) != 0 {
		t.Fatalf("expected both performer candidates and no claims, got %#v %#v", repository.matchCandidates, repository.claims)
	}
	evidence := sourceEvidence(t, repository.matchCandidates[0].EvidenceJSON)
	if evidence["disambiguation"] != "2022, USA" || evidence["gender"] != "FEMALE" ||
		evidence["birthDate"] != "2002-04-15" || evidence["country"] != "USA" {
		t.Fatalf("manual-review identity details were lost: %#v", evidence)
	}
	if images, ok := evidence["images"].([]any); !ok || len(images) != 1 {
		t.Fatalf("manual-review portrait was lost: %#v", evidence["images"])
	}
}

func TestStashBoxPluginEmptySearchIsANoMatchOutcome(t *testing.T) {
	plugins := recordedStashBox(t, "performer-search-empty-no-match")
	repository := stashBoxPluginRepository(catalogEntity("entity-1", storage.CatalogEntityPerformer, "Unknown Performer"),
		"external_alias", "name")
	service := metadata.New(repository, metadata.Config{Secrets: secretResolverStub{value: "stash-box-secret"}, Plugins: plugins})
	_, err := service.Run(context.Background(), "provider-1", "entity-1", "operator-1")
	code, ok := metadata.FailureCode(err)
	if !errors.Is(err, metadata.ErrAmbiguousMatch) || !ok || code != "no_match" {
		t.Fatalf("empty provider search was not classified as no match: code=%q ok=%t err=%v", code, ok, err)
	}
}

func TestStashBoxPluginRefreshesAnIdentifiedStudioFromItsProviderAlias(t *testing.T) {
	plugins := recordedStashBox(t, "studio-linked-find")
	repository := stashBoxPluginRepository(catalogEntity("studio-1", storage.CatalogEntityStudio, "Local Studio",
		storage.CatalogEntityAlias{Namespace: "stashdb", ExternalID: "remote-studio"}),
		"external_alias", "name", "aliases", "urls", "images", "studio_image_set")
	service := metadata.New(repository, metadata.Config{Secrets: secretResolverStub{value: "stash-box-secret"}, Plugins: plugins})
	result, err := service.Run(context.Background(), "provider-1", "studio-1", "operator-1")
	if err != nil || result.ClaimCount != 6 || len(repository.claims) != 6 {
		t.Fatalf("stash-box studio refresh was not stored: %#v, %#v, %v", result, repository.claims, err)
	}
	requireCaseDisclosure(t, plugins, "studio-linked-find", "remote-studio")
}

func TestStashBoxPluginStudioLookupSupportsSearchAndDirectIDOverrides(t *testing.T) {
	entity := catalogEntity("studio-1", storage.CatalogEntityStudio, "AZQ Girlfriends")
	fields := []string{"external_alias", "name", "aliases", "urls", "images"}
	plugins := recordedStashBox(t, "studio-manual-search-then-detail")
	repository := stashBoxPluginRepository(entity, fields...)
	service := metadata.New(repository, metadata.Config{Secrets: secretResolverStub{value: "stash-box-secret"}, Plugins: plugins})
	// "AZQ" is only an alias of "AZQ Girlfriends", so the search is not an
	// exact match: it awaits Match Review and applies nothing.
	_, err := service.RunWithOptions(context.Background(), "provider-1", "studio-1", "operator-1",
		metadata.RunOptions{SearchQuery: "AZQ"})
	if !hasFailureCode(err, "match_review_required") || len(repository.claims) != 0 {
		t.Fatalf("search override = %v, applied %d claims", err, len(repository.claims))
	}
	requireCaseDisclosure(t, plugins, "studio-manual-search-then-detail")
	// A studio search records the found studio as a review candidate with
	// the provider's logo and links.
	if len(repository.matchCandidates) != 1 || repository.matchCandidates[0].ExternalID != "remote-studio" ||
		!strings.Contains(string(repository.matchCandidates[0].EvidenceJSON), `"images":[`) ||
		!strings.Contains(string(repository.matchCandidates[0].EvidenceJSON), `"urls":[`) {
		t.Fatalf("studio search omitted provider details: %#v", repository.matchCandidates)
	}

	plugins = recordedStashBox(t, "studio-direct-id-override")
	repository = stashBoxPluginRepository(entity, fields...)
	service = metadata.New(repository, metadata.Config{Secrets: secretResolverStub{value: "stash-box-secret"}, Plugins: plugins})
	if _, err := service.RunWithOptions(context.Background(), "provider-1", "studio-1", "operator-1",
		metadata.RunOptions{ExternalID: "remote-studio"}); err != nil {
		t.Fatalf("direct ID override failed: %v", err)
	}
	requireCaseDisclosure(t, plugins, "studio-direct-id-override")
	if len(repository.claims) != 5 || len(repository.matchCandidates) != 0 {
		t.Fatalf("direct ID override did not apply the provider studio: %#v %#v", repository.claims, repository.matchCandidates)
	}
}

func TestStashBoxPluginStudioSearchFallbackStoresTheExactNameMatch(t *testing.T) {
	plugins := recordedStashBox(t, "studio-manual-search-falls-back-to-exact-name")
	repository := stashBoxPluginRepository(catalogEntity("studio-1", storage.CatalogEntityStudio, "AZQ Girlfriends"),
		"external_alias", "name", "aliases", "urls", "images", "studio_image_set")
	repository.provider.Key, repository.provider.Name = "theporndb", "ThePornDB"
	service := metadata.New(repository, metadata.Config{Secrets: secretResolverStub{value: "provider-key"}, Plugins: plugins})
	result, err := service.RunWithOptions(context.Background(), "provider-1", "studio-1", "operator-1",
		metadata.RunOptions{SearchQuery: "AZQ Girlfriends"})
	if err != nil || result.ClaimCount != 5 {
		t.Fatalf("provider variant fallback was not stored: result=%#v err=%v", result, err)
	}
	requireCaseDisclosure(t, plugins, "studio-manual-search-falls-back-to-exact-name")
}

func TestStashBoxPluginHydratesACompleteIdentifiedPerformerProfile(t *testing.T) {
	fields := []string{"external_alias", "name", "aliases", "urls", "disambiguation", "gender", "birth_date",
		"ethnicity", "country", "eye_color", "hair_color", "height_cm", "cup_size", "band_size", "waist_size",
		"hip_size", "breast_type", "career_start_year", "career_end_year", "tattoos", "piercings"}
	plugins := recordedStashBox(t, "performer-linked-full-profile")
	repository := stashBoxPluginRepository(catalogEntity("performer-1", storage.CatalogEntityPerformer, "Full Profile",
		storage.CatalogEntityAlias{Namespace: "stashdb", ExternalID: "remote-performer"}), fields...)
	service := metadata.New(repository, metadata.Config{Secrets: secretResolverStub{value: "stash-box-secret"}, Plugins: plugins})
	if _, err := service.Run(context.Background(), "provider-1", "performer-1", "operator-1"); err != nil {
		t.Fatalf("hydrate complete performer profile: %v", err)
	}
	requireCaseDisclosure(t, plugins, "performer-linked-full-profile", "remote-performer")
	claimed := make(map[string]bool, len(repository.claims))
	for _, value := range repository.claims {
		claimed[value.Field] = true
	}
	for _, field := range fields {
		if !claimed[field] {
			t.Fatalf("complete performer profile omitted %q: %#v", field, repository.claims)
		}
	}
}

func TestStashBoxPluginUsesTheExistingSceneIdentity(t *testing.T) {
	plugins := recordedStashBox(t, "scene-linked-find")
	repository := stashBoxPluginRepository(catalogEntity("scene-1", "scene", "Local scene",
		storage.CatalogEntityAlias{Namespace: "stashdb", ExternalID: "remote-scene"}), "external_alias", "title",
		"details", "release_date", "urls", "studio", "tags", "performers", "images", "fingerprints", "director", "code")
	service := metadata.New(repository, metadata.Config{Secrets: secretResolverStub{value: "stash-box-secret"}, Plugins: plugins})
	result, err := service.Run(context.Background(), "provider-1", "scene-1", "operator-1")
	if err != nil || result.ClaimCount != 12 || len(repository.claims) != 12 {
		t.Fatalf("linked stash-box scene was not stored: %#v, %#v, %v", result, repository.claims, err)
	}
	request := plugins.calls[0].Request.Entity
	if request.Kind != "scene" || request.ExternalID != "remote-scene" || len(request.StashBoxIDs) != 1 ||
		request.StashBoxIDs[0] != "remote-scene" || len(request.TitleHints) != 0 {
		t.Fatalf("plugin was not asked for the linked scene identity: %#v", request)
	}
}

func TestStashBoxPluginSceneSearchStoresOneMatchAndHoldsReorderedTitles(t *testing.T) {
	plugins := recordedStashBox(t, "scene-search-then-detail")
	repository := stashBoxPluginRepository(catalogEntity("scene-1", "scene", "Local scene"), "external_alias", "title", "details")
	service := metadata.New(repository, metadata.Config{Secrets: secretResolverStub{value: "stash-box-secret"}, Plugins: plugins})
	result, err := service.Run(context.Background(), "provider-1", "scene-1", "operator-1")
	if err != nil || result.ClaimCount != 3 {
		t.Fatalf("stash-box scene search was not stored: %#v %#v err=%v", result, repository.claims, err)
	}
	requireCaseDisclosure(t, plugins, "scene-search-then-detail")

	plugins = recordedStashBox(t, "scene-search-reordered-title-review")
	repository = stashBoxPluginRepository(catalogEntity("scene-1", "scene", "scene Local"), "external_alias", "title", "details")
	service = metadata.New(repository, metadata.Config{Secrets: secretResolverStub{value: "stash-box-secret"}, Plugins: plugins})
	if _, err := service.Run(context.Background(), "provider-1", "scene-1", "operator-1"); !errors.Is(err, metadata.ErrAmbiguousMatch) ||
		len(repository.matchCandidates) != 1 || len(repository.claims) != 0 {
		t.Fatalf("reordered title tokens were accepted without corroboration: %#v %v", repository.claims, err)
	}
	requireCaseDisclosure(t, plugins, "scene-search-reordered-title-review")
}

func TestStashBoxPluginSceneLookupUsesOnePathStashDBID(t *testing.T) {
	const stashID = "00000000-0000-4000-8000-000000000133"
	plugins := recordedStashBox(t, "scene-linked-find")
	repository := stashBoxPluginRepository(catalogEntity("scene-1", "scene", "it tastes so good"), "external_alias", "title")
	repository.matchPaths = []string{"Virtual Taboo/It Tastes So Good {stashdb-" + stashID + "}/scene.mp4"}
	service := metadata.New(repository, metadata.Config{Secrets: secretResolverStub{value: "stash-box-secret"}, Plugins: plugins})
	if _, err := service.Run(context.Background(), "provider-1", "scene-1", "operator-1"); err != nil {
		t.Fatalf("path StashDB id run failed: %v", err)
	}
	request := plugins.calls[0].Request.Entity
	if request.ExternalID != stashID || len(request.StudioHints) != 1 ||
		request.StudioHints[0] != "Virtual Taboo" {
		t.Fatalf("path StashDB id was not the lookup: %#v", request)
	}
}

func TestStashBoxPluginSceneSearchReceivesFilenameAndStudioFolderEvidence(t *testing.T) {
	plugins := recordedStashBox(t, "scene-search-uses-title-and-studio-hints")
	repository := stashBoxPluginRepository(catalogEntity("scene-1", "scene", "Unhelpful imported title"),
		"external_alias", "title", "studio")
	repository.matchPaths = []string{"Example Studio/Amazing.Scene.2160p.WEB-DL.mkv"}
	service := metadata.New(repository, metadata.Config{Secrets: secretResolverStub{value: "stash-box-secret"}, Plugins: plugins})
	result, err := service.Run(context.Background(), "provider-1", "scene-1", "operator-1")
	if err != nil || result.ClaimCount != 3 {
		t.Fatalf("filename/studio evidence did not produce one match: %#v %#v err=%v", result, repository.claims, err)
	}
	requireCaseDisclosure(t, plugins, "scene-search-uses-title-and-studio-hints")
}

func TestStashBoxPluginSceneManualSearchOverridesFilenameEvidence(t *testing.T) {
	plugins := recordedStashBox(t, "scene-manual-search-empty-no-match")
	repository := stashBoxPluginRepository(catalogEntity("scene-1", "scene", "Noisy imported title"), "external_alias", "title")
	repository.matchPaths = []string{"VRArbour/Amazing.Scene.2160p.WEB-DL.mkv"}
	service := metadata.New(repository, metadata.Config{Secrets: secretResolverStub{value: "stash-box-secret"}, Plugins: plugins})
	_, err := service.RunWithOptions(context.Background(), "provider-1", "scene-1", "operator-1",
		metadata.RunOptions{SearchQuery: "Sunny Pool VRArbour"})
	if code, _ := metadata.FailureCode(err); !errors.Is(err, metadata.ErrAmbiguousMatch) || code != "no_match" {
		t.Fatalf("empty manual search did not return no match: %v", err)
	}
	requireCaseDisclosure(t, plugins, "scene-manual-search-empty-no-match")
}

func manualSearchFingerprints() []storage.MediaFingerprint {
	return []storage.MediaFingerprint{
		{BlobID: "blob-1", Algorithm: storage.FingerprintOSHash, AlgorithmVersion: storage.FingerprintOSHashVersion, Value: "abcdef0123456789"},
		{BlobID: "blob-1", Algorithm: storage.FingerprintStashVideoPHash, AlgorithmVersion: storage.FingerprintPHashVersion, Value: "0123456789abcdef"},
	}
}

func TestStashBoxPluginManualSearchKeepsTheQueryAndRecordsRankedCandidates(t *testing.T) {
	plugins := recordedStashBox(t, "scene-manual-search-ranks-fingerprint-matches")
	repository := stashBoxPluginRepository(catalogEntity("scene-1", "scene", "Imported title"), "external_alias", "title")
	repository.provider.IncludeFingerprints = true
	repository.fingerprints, repository.sceneDurationMS = manualSearchFingerprints(), 60_000
	service := metadata.New(repository, metadata.Config{Secrets: secretResolverStub{value: "stash-box-secret"}, Plugins: plugins})
	_, err := service.RunWithOptions(context.Background(), "provider-1", "scene-1", "operator-1",
		metadata.RunOptions{SearchQuery: "Pool Scene"})
	if !errors.Is(err, metadata.ErrAmbiguousMatch) {
		t.Fatalf("fingerprint-ranked search did not stay in review: %v", err)
	}
	// Core discloses the query, the scene duration, and its fingerprints in
	// stash-box's serialization (unpadded pHash).
	requireCaseDisclosure(t, plugins, "scene-manual-search-ranks-fingerprint-matches")
	order := []string{}
	for _, candidate := range repository.matchCandidates {
		order = append(order, candidate.ExternalID)
	}
	if strings.Join(order, ",") != "hash-scene,fingerprint-only-scene,phash-scene,title-scene" {
		t.Fatalf("ranked candidates were not recorded in the plugin's order: %v", order)
	}
	oshash := sourceEvidence(t, repository.matchCandidates[0].EvidenceJSON)
	title := sourceEvidence(t, repository.matchCandidates[3].EvidenceJSON)
	if oshash["matchBasis"] != "oshash" || oshash["oshashMatches"] != float64(1) || title["matchBasis"] != "title" ||
		title["releaseDate"] != "2024-03-01" {
		t.Fatalf("candidate evidence lost the match basis or date: %#v %#v", oshash, title)
	}
}

func TestStashBoxPluginManualSearchAppliesTheOneFingerprintHit(t *testing.T) {
	plugins := recordedStashBox(t, "scene-manual-search-fingerprint-hit-survives-search-failure")
	repository := stashBoxPluginRepository(catalogEntity("scene-1", "scene", "Lingering On The Shore"), "external_alias", "title")
	repository.provider.IncludeFingerprints = true
	repository.fingerprints = manualSearchFingerprints()
	service := metadata.New(repository, metadata.Config{Secrets: secretResolverStub{value: "stash-box-secret"}, Plugins: plugins})
	result, err := service.RunWithOptions(context.Background(), "provider-1", "scene-1", "operator-1",
		metadata.RunOptions{SearchQuery: "Lingering On The Shore"})
	if err != nil || result.Outcome != "matched" {
		t.Fatalf("unique fingerprint hit was not applied from manual search: %#v %v", result, err)
	}
	requireCaseDisclosure(t, plugins, "scene-manual-search-fingerprint-hit-survives-search-failure")
	matched := false
	for _, value := range repository.claims {
		matched = matched || (value.Field == "external_alias" && strings.Contains(string(value.ValueJSON), "hash-scene"))
	}
	if !matched {
		t.Fatalf("manual search did not keep the fingerprint identity: %#v", repository.claims)
	}
}

func TestStashBoxPluginReceivesEveryFingerprintGroupOnlyWhenEnabled(t *testing.T) {
	plugins := recordedStashBox(t, "scene-fingerprints-first-page-hit")
	repository := stashBoxPluginRepository(catalogEntity("scene-1", "scene", "Filename-derived title"), "external_alias", "title")
	repository.fingerprints = []storage.MediaFingerprint{{BlobID: "blob-1", Algorithm: storage.FingerprintStashVideoPHash,
		AlgorithmVersion: storage.FingerprintPHashVersion, Value: "0123456789abcdef", DurationMS: 60_000}}
	for index := 1; index < 45; index++ {
		repository.fingerprints = append(repository.fingerprints, storage.MediaFingerprint{BlobID: fmt.Sprintf("blob-%d", index+1),
			Algorithm: storage.FingerprintOSHash, AlgorithmVersion: storage.FingerprintOSHashVersion,
			Value: fmt.Sprintf("%016x", index), DurationMS: 60_000})
	}
	service := metadata.New(repository, metadata.Config{Secrets: secretResolverStub{value: "stash-box-secret"}, Plugins: plugins})
	if _, err := service.Run(context.Background(), "provider-1", "scene-1", "operator-1"); err != nil {
		t.Fatalf("run without fingerprints failed: %v", err)
	}
	if fingerprints := plugins.calls[0].Request.Entity.Fingerprints; len(fingerprints) != 0 {
		t.Fatalf("fingerprints were disclosed without the administrator enabling them: %#v", fingerprints)
	}
	repository.provider.IncludeFingerprints = true
	result, err := service.Run(context.Background(), "provider-1", "scene-1", "operator-1")
	if err != nil || result.ClaimCount != 2 {
		t.Fatalf("fingerprint match was not stored: %#v %#v %v", result, repository.claims, err)
	}
	// The plugin pages stash-box's 40-group batches itself, so it receives
	// all 45 groups.
	requireCaseDisclosure(t, plugins, "scene-fingerprints-first-page-hit")
}

func TestTMDBPluginStoresGeneralMediaSceneIdentities(t *testing.T) {
	accepted := time.Now().UTC()
	plugins := &pluginProvidersStub{status: extensions.MetadataProviderPlugin{ID: storage.MetadataTMDBPluginID,
		Version: "0.0.0", State: extensions.MetadataPluginReady, Contracts: []string{"metadata-provider.v1"}},
		result: recordedEnvelope(t, filepath.Join("tmdb", "envelope.json"))}
	repository := &providerRepositoryStub{provider: storage.MetadataProvider{ID: "provider-1", LibraryID: "library-1",
		Key: "tmdb", Name: "TMDB", Version: "tmdb-v3-credits-v1", Adapter: storage.MetadataProviderAdapterPlugin,
		PluginID: storage.MetadataTMDBPluginID, ContentProfile: storage.MetadataContentProfileGeneral,
		TermsAcceptedAt: &accepted, Enabled: true, OutboundEnabled: true, Endpoint: "https://api.themoviedb.org",
		SecretReference: "stored:provider-1", AllowedFields: []string{"external_alias", "name", "overview", "poster_path",
			"release_date", "studio", "performers"}, Timeout: time.Second, MaxResultBytes: 4096, RequestBudget: 2},
		sceneContentType: "film", entity: catalogEntity("entity-1", "scene", "Ordinary Film")}
	service := metadata.New(repository, metadata.Config{Secrets: secretResolverStub{value: "tmdb-token"}, Plugins: plugins})
	result, err := service.Run(context.Background(), "provider-1", "entity-1", "operator-1")
	if err != nil || result.ClaimCount != 7 {
		t.Fatalf("TMDB scene match was not stored: %#v, %#v, %v", result, repository.claims, err)
	}
	if request := plugins.calls[0]; request.Credential != "tmdb-token" || request.Request.Entity.Kind != "scene" ||
		request.Request.Entity.Name != "Ordinary Film" || request.Request.Provider.Key != "tmdb" || request.Request.Provider.Endpoint != "https://api.themoviedb.org/3" {
		t.Fatalf("TMDB plugin was not asked for the scene title with the row credential: %#v", request)
	}
	if !jsonEqual(t, repository.claims[5].ValueJSON, json.RawMessage(`{"id":"501","name":"North Pictures","namespace":"tmdb:company"}`)) ||
		!strings.Contains(string(repository.claims[6].ValueJSON), `"namespace":"tmdb:person"`) {
		t.Fatalf("TMDB credits were not stored as studio and acting identities: %s %s", repository.claims[5].ValueJSON,
			repository.claims[6].ValueJSON)
	}
	repository.provider.ContentProfile = storage.MetadataContentProfileAdult
	if _, err := service.Run(context.Background(), "provider-1", "entity-1", "operator-1"); !errors.Is(err, metadata.ErrContentIneligible) ||
		len(plugins.calls) != 1 {
		t.Fatalf("TMDB plugin was invoked for adult content: %v (%d calls)", err, len(plugins.calls))
	}
	repository.provider.ContentProfile = storage.MetadataContentProfileGeneral
	repository.sceneClaimErr = storage.ErrMetadataMatchOwned
	if _, err := service.Run(context.Background(), "provider-1", "entity-1", "operator-1"); !errors.Is(err, metadata.ErrAmbiguousMatch) || len(repository.matchCandidates) != 1 || repository.matchCandidates[0].ExternalID != "77" {
		t.Fatalf("title collision did not enter review: %v, %#v", err, repository.matchCandidates)
	}

}

// withImageSetImage appends one image to the image-set claim a recorded
// envelope carries, for cases that need more than the recording has.
func withImageSetImage(t *testing.T, plugins *pluginProvidersStub, field string, image map[string]any) {
	t.Helper()
	for index, value := range plugins.result.Claims {
		if value.Field != field {
			continue
		}
		var set map[string]any
		if err := json.Unmarshal(value.Value, &set); err != nil {
			t.Fatal(err)
		}
		set["images"] = append(set["images"].([]any), image)
		encoded, err := json.Marshal(set)
		if err != nil {
			t.Fatal(err)
		}
		plugins.result.Claims[index].Value = encoded
		return
	}
	t.Fatalf("recorded envelope has no %s claim", field)
}

func TestStashBoxPluginStudioRefreshDownloadsAndBindsAProviderLogo(t *testing.T) {
	imageBytes := []byte("bounded studio logo")
	alternateImageBytes := []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1200 600"><rect width="1200" height="600" fill="#aabbcc"/></svg>`)
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		header := make(http.Header)
		header.Set("Content-Type", "image/jpeg")
		body := imageBytes
		if strings.HasSuffix(request.URL.Path, "logo-alt.svg") {
			header.Set("Content-Type", "image/svg+xml")
			body = alternateImageBytes
		}
		if request.URL.Host != "images.example" {
			t.Errorf("Core contacted a host other than the provider image host: %s", request.URL)
		}
		return &http.Response{StatusCode: http.StatusOK, Header: header, Body: io.NopCloser(bytes.NewReader(body))}, nil
	})}
	plugins := recordedStashBox(t, "studio-linked-find")
	withImageSetImage(t, plugins, "studio_image_set", map[string]any{"externalId": "logo-2",
		"url": "https://images.example/logo-alt.svg", "width": -1, "height": -1, "rights": "provider terms apply",
		"attribution": "StashDB"})
	repository := stashBoxPluginRepository(catalogEntity("studio-1", storage.CatalogEntityStudio, "Local Studio",
		storage.CatalogEntityAlias{Namespace: "stashdb", ExternalID: "remote-studio"}),
		"external_alias", "name", "aliases", "urls", "images", "studio_image_set")
	repository.provider.AutoGalleryPull, repository.provider.ImageHosts = true, []string{"images.example"}
	approvedHosts(&repository.provider, "stashdb.org", "images.example")
	service := metadata.New(repository, metadata.Config{HTTPClient: client, Secrets: secretResolverStub{}, Plugins: plugins,
		ImageRoot: t.TempDir(), RuntimeRoot: t.TempDir(), MaxImageBytes: 16 << 20, ImageImportsEnabled: true})
	result, err := service.Run(context.Background(), "provider-1", "studio-1", "operator-1")
	if err != nil || result.ImportedImageCount != 2 || repository.galleryImport == nil || len(repository.galleryImport.Files) != 2 ||
		repository.galleryImport.EntityKind != string(storage.CatalogEntityStudio) ||
		repository.artworkRecipe.TargetKind != storage.ArtworkTargetStudio ||
		repository.artworkRecipe.Role != string(storage.ArtworkRoleLogo) {
		t.Fatalf("automatic studio image import failed: %#v, %#v, %#v, %v", result,
			repository.galleryImport, repository.artworkRecipe, err)
	}
	converted := repository.galleryImport.Files[1]
	if !strings.HasSuffix(converted.RelativePath, ".png") || converted.Width != 1200 || converted.Height != 600 {
		t.Fatalf("provider SVG logo was not stored as a renderable PNG: %#v", converted)
	}
	// A studio logo keeps its transparency and its own size.
	// The recording's first image is declared 800x800, square, so it is the
	// studio's mark; the second, of unknown size, its logo.
	if repository.artworkRecipe.Version != storage.ProviderStudioLogoRecipeVersion || len(repository.artworkThumbnails) != 2 ||
		len(repository.artworkRecipes) != 2 || repository.artworkRecipes[0].Role != string(storage.ArtworkRoleMark) ||
		repository.artworkRecipes[0].Version != storage.ProviderStudioMarkRecipeVersion {
		t.Fatalf("studio artwork recipes = %+v with %d requests", repository.artworkRecipes, len(repository.artworkThumbnails))
	}
	for index, params := range repository.artworkThumbnails {
		want := storage.ProviderStudioLogoThumbnail(true)
		if index == 0 {
			want = storage.ProviderStudioMarkThumbnail(true)
		}
		if params.Format != want.Format || !params.NoUpscale || params.Square != want.Square ||
			params.Width != want.Width || params.Height != want.Height || params.RecipeVersion != want.RecipeVersion ||
			!params.Interactive {
			t.Fatalf("studio artwork thumbnail request %d = %+v; want %+v", index, params, want)
		}
	}
	stored, err := os.ReadFile(filepath.Join(repository.galleryImport.SourceRoot, converted.RelativePath))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := png.DecodeConfig(bytes.NewReader(stored)); err != nil {
		t.Fatalf("imported provider logo is not a PNG: %v", err)
	}
	if len(repository.artworkInteractive) != 2 || !repository.artworkInteractive[0] || !repository.artworkInteractive[1] {
		t.Fatalf("operator-requested studio logos should use the interactive lane: %v", repository.artworkInteractive)
	}
}

// TestStashBoxStudioSquareImageBecomesTheMarkByItsDeclaredSize covers
// A studio image the provider declares square
// (aspect 0.8-1.25, short side at least 128 px) is bound as the studio's
// mark, padded to a square, and a wide one as its logo. The role comes from
// the declared size, not the downloaded bytes (here a square declaration
// over bytes of any size), so it is known before the download. A set of
// square images only keeps them as logos too, and a set with a wide image
// retires the square images' logo candidates. No database; a few
// milliseconds.
func TestStashBoxStudioSquareImageBecomesTheMarkByItsDeclaredSize(t *testing.T) {
	run := func(t *testing.T, extra map[string]any) *providerRepositoryStub {
		t.Helper()
		client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
			header := make(http.Header)
			header.Set("Content-Type", "image/jpeg")
			body := []byte("square studio image " + request.URL.Path)
			return &http.Response{StatusCode: http.StatusOK, Header: header, Body: io.NopCloser(bytes.NewReader(body))}, nil
		})}
		// The recording's one studio image is declared 800x800.
		plugins := recordedStashBox(t, "studio-linked-find")
		if extra != nil {
			withImageSetImage(t, plugins, "studio_image_set", extra)
		}
		repository := stashBoxPluginRepository(catalogEntity("studio-1", storage.CatalogEntityStudio, "Local Studio",
			storage.CatalogEntityAlias{Namespace: "stashdb", ExternalID: "remote-studio"}),
			"external_alias", "name", "aliases", "urls", "images", "studio_image_set")
		repository.provider.AutoGalleryPull, repository.provider.ImageHosts = true, []string{"images.example"}
		approvedHosts(&repository.provider, "stashdb.org", "images.example")
		service := metadata.New(repository, metadata.Config{HTTPClient: client, Secrets: secretResolverStub{},
			Plugins: plugins, ImageRoot: t.TempDir(), RuntimeRoot: t.TempDir(), MaxImageBytes: 16 << 20,
			ImageImportsEnabled: true})
		if _, err := service.Run(context.Background(), "provider-1", "studio-1", "system:scheduler"); err != nil {
			t.Fatal(err)
		}
		return repository
	}
	roles := func(repository *providerRepositoryStub) []string {
		got := []string{}
		for index, recipe := range repository.artworkRecipes {
			params := repository.artworkThumbnails[index]
			got = append(got, fmt.Sprintf("%s:%s:square=%v", recipe.Role, recipe.Version, params.Square))
		}
		return got
	}
	mark := "mark:" + storage.ProviderStudioMarkRecipeVersion + ":square=true"
	logo := "logo:" + storage.ProviderStudioLogoRecipeVersion + ":square=false"

	t.Run("square and wide", func(t *testing.T) {
		repository := run(t, map[string]any{"externalId": "wide-1", "url": "https://images.example/wide.jpg",
			"width": 1000, "height": 200, "rights": "provider terms apply", "attribution": "StashDB"})
		if got := roles(repository); strings.Join(got, ",") != mark+","+logo {
			t.Fatalf("studio artwork = %v; want the square image as the mark and the wide one as the logo", got)
		}
		// The square image is no longer a logo candidate either, so a logo an
		// earlier, all-square pull made from it cannot outrank the wide logo.
		if got := repository.retiredStudioLogos; len(got) != 1 || got[0] != repository.provider.Key+"/image-1" {
			t.Fatalf("retired studio logo candidates = %v; want only the square image's", got)
		}
		if thumbnail := repository.artworkThumbnails[0]; thumbnail.Width != 512 || thumbnail.Height != 512 ||
			thumbnail.Format != storage.ThumbnailFormatPNG || !thumbnail.NoUpscale || thumbnail.Interactive {
			t.Fatalf("mark request = %+v; want a 512 background PNG, never enlarged", thumbnail)
		}
	})
	t.Run("too small to be a mark", func(t *testing.T) {
		repository := run(t, map[string]any{"externalId": "favicon", "url": "https://images.example/favicon.png",
			"width": 64, "height": 64, "rights": "provider terms apply", "attribution": "StashDB"})
		if got := roles(repository); strings.Join(got, ",") != mark+","+logo {
			t.Fatalf("studio artwork = %v; want a 64 px square kept as a logo, never a mark", got)
		}
	})
	t.Run("square only", func(t *testing.T) {
		repository := run(t, nil)
		if got := roles(repository); strings.Join(got, ",") != mark+","+logo {
			t.Fatalf("studio artwork = %v; want the only image as both mark and logo", got)
		}
		if got := repository.retiredStudioLogos; len(got) != 0 {
			t.Fatalf("retired studio logo candidates = %v; want none for a set with no wide image", got)
		}
	})
}

func TestStashBoxPluginGalleryImportUsesOnlyApprovedImageHosts(t *testing.T) {
	var contacted []string
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		contacted = append(contacted, request.URL.Host)
		header := make(http.Header)
		header.Set("Content-Type", "image/jpeg")
		return &http.Response{StatusCode: http.StatusOK, Header: header,
			Body: io.NopCloser(bytes.NewReader([]byte("bounded studio logo")))}, nil
	})}
	plugins := recordedStashBox(t, "studio-linked-find")
	repository := stashBoxPluginRepository(catalogEntity("studio-1", storage.CatalogEntityStudio, "Local Studio",
		storage.CatalogEntityAlias{Namespace: "stashdb", ExternalID: "remote-studio"}),
		"external_alias", "name", "images", "studio_image_set")
	// The image host is configured but only the endpoint host is approved.
	repository.provider.AutoGalleryPull, repository.provider.ImageHosts = true, []string{"images.example"}
	service := metadata.New(repository, metadata.Config{HTTPClient: client, Secrets: secretResolverStub{}, Plugins: plugins,
		ImageRoot: t.TempDir(), RuntimeRoot: t.TempDir(), MaxImageBytes: 1024, ImageImportsEnabled: true})
	result, err := service.Run(context.Background(), "provider-1", "studio-1", "operator-1")
	if err != nil || result.ImportedImageCount != 0 || !result.GalleryImportFailed || len(contacted) != 0 ||
		repository.galleryImport != nil {
		t.Fatalf("an unapproved image host was imported from: %#v, contacted %v, %v", result, contacted, err)
	}

	approvedHosts(&repository.provider, "stashdb.org", "images.example")
	result, err = service.Run(context.Background(), "provider-1", "studio-1", "operator-1")
	if err != nil || result.ImportedImageCount != 1 || result.GalleryImportFailed {
		t.Fatalf("an approved image host was not imported from: %#v, %v", result, err)
	}

	approvedHosts(&repository.provider, "stashdb.org")
	contacted, repository.galleryImport = nil, nil
	result, err = service.Run(context.Background(), "provider-1", "studio-1", "operator-1")
	if err != nil || result.ImportedImageCount != 0 || !result.GalleryImportFailed || len(contacted) != 0 {
		t.Fatalf("a revoked image host was still imported from: %#v, contacted %v, %v", result, contacted, err)
	}
}

func TestStashBoxPluginGalleryImportDoesNotFollowARedirectOffTheApprovedHosts(t *testing.T) {
	var contacted []string
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		contacted = append(contacted, request.URL.Host)
		if request.URL.Host == "images.example" {
			return &http.Response{StatusCode: http.StatusFound,
				Header: http.Header{"Location": []string{"https://elsewhere.example/logo.jpg"}},
				Body:   io.NopCloser(strings.NewReader(""))}, nil
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"image/jpeg"}},
			Body: io.NopCloser(strings.NewReader("redirected logo"))}, nil
	})}
	plugins := recordedStashBox(t, "studio-linked-find")
	repository := stashBoxPluginRepository(catalogEntity("studio-1", storage.CatalogEntityStudio, "Local Studio",
		storage.CatalogEntityAlias{Namespace: "stashdb", ExternalID: "remote-studio"}),
		"external_alias", "name", "images", "studio_image_set")
	repository.provider.AutoGalleryPull, repository.provider.ImageHosts = true, []string{"images.example", "elsewhere.example"}
	approvedHosts(&repository.provider, "stashdb.org", "images.example")
	service := metadata.New(repository, metadata.Config{HTTPClient: client, Secrets: secretResolverStub{}, Plugins: plugins,
		ImageRoot: t.TempDir(), RuntimeRoot: t.TempDir(), MaxImageBytes: 1024, ImageImportsEnabled: true})
	result, err := service.Run(context.Background(), "provider-1", "studio-1", "operator-1")
	if err != nil || result.ImportedImageCount != 0 || !result.GalleryImportFailed ||
		strings.Join(contacted, ",") != "images.example" {
		t.Fatalf("a redirect left the approved image hosts: %#v, contacted %v, %v", result, contacted, err)
	}
}

func TestStashBoxPluginSceneRefreshDownloadsAndBindsAProviderCover(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		header := make(http.Header)
		header.Set("Content-Type", "image/jpeg")
		return &http.Response{StatusCode: http.StatusOK, Header: header,
			Body: io.NopCloser(bytes.NewReader([]byte("bounded scene cover " + request.URL.Path)))}, nil
	})}
	plugins := recordedStashBox(t, "scene-linked-find")
	withImageSetImage(t, plugins, "scene_image_set", map[string]any{"externalId": "cover-2",
		"url": "https://images.stashdb.org/s/2.jpg", "width": 1920, "height": 1080, "rights": "provider terms apply",
		"attribution": "StashDB"})
	repository := stashBoxPluginRepository(catalogEntity("scene-1", "scene", "Local scene",
		storage.CatalogEntityAlias{Namespace: "stashdb", ExternalID: "remote-scene"}),
		"external_alias", "title", "images", "scene_image_set")
	repository.provider.AutoGalleryPull, repository.provider.ImageHosts = true, []string{"images.stashdb.org"}
	approvedHosts(&repository.provider, "stashdb.org", "images.stashdb.org")
	service := metadata.New(repository, metadata.Config{HTTPClient: client, Secrets: secretResolverStub{}, Plugins: plugins,
		ImageRoot: t.TempDir(), RuntimeRoot: t.TempDir(), MaxImageBytes: 1024, ImageImportsEnabled: true})
	result, err := service.Run(context.Background(), "provider-1", "scene-1", "operator-1")
	if err != nil || result.ImportedImageCount != 2 || repository.galleryImport == nil ||
		repository.galleryImport.EntityKind != "scene" ||
		repository.artworkRecipe.TargetKind != storage.ArtworkTargetScene ||
		repository.artworkRecipe.Role != string(storage.ArtworkRoleCover) {
		t.Fatalf("automatic scene image import failed: %#v, %#v, %#v, %v", result,
			repository.galleryImport, repository.artworkRecipe, err)
	}
	for _, params := range repository.artworkThumbnails {
		// Scene covers stay JPEGs at their size (changes logos only).
		if params.Format != "" || params.NoUpscale || params.RecipeVersion != "provider-scene-cover-v1" ||
			params.Width != 1280 || params.Height != 720 {
			t.Fatalf("scene cover thumbnail request = %+v; want the JPEG cover recipe", params)
		}
	}
	if len(repository.artworkRequestKeys) != 2 || repository.artworkRequestKeys[0] == repository.artworkRequestKeys[1] {
		t.Fatalf("all distinct provider alternatives need durable thumbnail requests: %v", repository.artworkRequestKeys)
	}
	if len(repository.artworkInteractive) != 2 || !repository.artworkInteractive[0] || !repository.artworkInteractive[1] {
		t.Fatalf("operator-requested scene covers must use the interactive lane: %v", repository.artworkInteractive)
	}
	if file := repository.galleryImport.Files[0]; file.Width != 1280 || file.Height != 720 {
		t.Fatalf("provider dimensions were discarded: %#v", file)
	}
}

func TestStashBoxPluginGalleryImportFailureDoesNotDiscardMatchedMetadata(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		header := make(http.Header)
		header.Set("Content-Type", "image/jpeg")
		return &http.Response{StatusCode: http.StatusOK, Header: header,
			Body: io.NopCloser(bytes.NewReader([]byte("provider image")))}, nil
	})}
	plugins := recordedStashBox(t, "studio-linked-find")
	repository := stashBoxPluginRepository(catalogEntity("studio-1", storage.CatalogEntityStudio, "Local Studio",
		storage.CatalogEntityAlias{Namespace: "stashdb", ExternalID: "remote-studio"}),
		"external_alias", "name", "images", "studio_image_set")
	repository.provider.AutoGalleryPull, repository.provider.ImageHosts = true, []string{"images.example"}
	approvedHosts(&repository.provider, "stashdb.org", "images.example")
	repository.galleryImportErr = errors.New("storage unavailable")
	service := metadata.New(repository, metadata.Config{HTTPClient: client, Secrets: secretResolverStub{}, Plugins: plugins,
		ImageRoot: t.TempDir(), RuntimeRoot: t.TempDir(), MaxImageBytes: 1024, ImageImportsEnabled: true})
	result, err := service.Run(context.Background(), "provider-1", "studio-1", "operator-1")
	if err != nil || result.ClaimCount == 0 || result.ImportedImageCount != 0 || !result.GalleryImportFailed {
		t.Fatalf("metadata match was discarded with its optional artwork: %#v, %v", result, err)
	}
	actions := make([]string, 0, len(repository.events))
	for _, event := range repository.events {
		actions = append(actions, event.Action)
	}
	if !containsEventAction(actions, storage.MetadataProviderGalleryImportFailed) ||
		!containsEventAction(actions, storage.MetadataProviderRunCompleted) {
		t.Fatalf("gallery failure and completed audit events = %#v", actions)
	}
}

func TestStashBoxPluginUnlinkedPerformerImageSetIsHeldForReview(t *testing.T) {
	plugins := recordedStashBox(t, "performer-merged-identity-with-images")
	repository := stashBoxPluginRepository(catalogEntity("performer-1", storage.CatalogEntityPerformer, "Old Name"),
		"external_alias", "name", "images", "performer_image_set")
	repository.provider.AutoGalleryPull, repository.provider.ImageHosts = true, []string{"images.stashdb.org"}
	approvedHosts(&repository.provider, "stashdb.org", "images.stashdb.org")
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"image/jpeg"}},
			Body: io.NopCloser(strings.NewReader("portrait"))}, nil
	})}
	service := metadata.New(repository, metadata.Config{HTTPClient: client, Secrets: secretResolverStub{}, Plugins: plugins,
		ImageRoot: t.TempDir(), RuntimeRoot: t.TempDir(), MaxImageBytes: 1024, ImageImportsEnabled: true})
	_, err := service.Run(context.Background(), "provider-1", "performer-1", "operator-1")
	if code, _ := metadata.FailureCode(err); code != "match_review_required" || len(repository.claims) != 0 ||
		repository.galleryImport != nil || len(repository.matchCandidates) != 1 ||
		repository.matchCandidates[0].ExternalID != "new-id" {
		t.Fatalf("an unlinked performer gallery was imported without review: %v %#v %#v", err, repository.claims,
			repository.matchCandidates)
	}
	repository.matchDecision = storage.MetadataMatchMatched
	if _, err := service.Run(context.Background(), "provider-1", "performer-1", "operator-1"); err != nil ||
		repository.galleryImport == nil {
		t.Fatalf("a matched performer gallery was not imported: %v", err)
	}
}

func TestStashBoxPluginGalleryImportKeepsImagesThatDownloaded(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		// One alternative is briefly unavailable; the other downloads.
		if request.URL.Path == "/s/2.jpg" {
			return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: make(http.Header),
				Body: io.NopCloser(strings.NewReader(""))}, nil
		}
		header := make(http.Header)
		header.Set("Content-Type", "image/jpeg")
		return &http.Response{StatusCode: http.StatusOK, Header: header,
			Body: io.NopCloser(bytes.NewReader([]byte("bounded scene cover " + request.URL.Path)))}, nil
	})}
	plugins := recordedStashBox(t, "scene-linked-find")
	withImageSetImage(t, plugins, "scene_image_set", map[string]any{"externalId": "cover-2",
		"url": "https://images.stashdb.org/s/2.jpg", "width": 1920, "height": 1080, "rights": "provider terms apply",
		"attribution": "StashDB"})
	repository := stashBoxPluginRepository(catalogEntity("scene-1", "scene", "Local scene",
		storage.CatalogEntityAlias{Namespace: "stashdb", ExternalID: "remote-scene"}),
		"external_alias", "title", "images", "scene_image_set")
	repository.provider.AutoGalleryPull, repository.provider.ImageHosts = true, []string{"images.stashdb.org"}
	approvedHosts(&repository.provider, "stashdb.org", "images.stashdb.org")
	service := metadata.New(repository, metadata.Config{HTTPClient: client, Secrets: secretResolverStub{}, Plugins: plugins,
		ImageRoot: t.TempDir(), RuntimeRoot: t.TempDir(), MaxImageBytes: 1024, ImageImportsEnabled: true})
	result, err := service.Run(context.Background(), "provider-1", "scene-1", "operator-1")
	if err != nil || result.ImportedImageCount != 1 || repository.galleryImport == nil ||
		len(repository.galleryImport.Files) != 1 || len(repository.artworkRequestKeys) != 1 {
		t.Fatalf("one failed download discarded the image that downloaded: %#v, %#v, %v", result,
			repository.galleryImport, err)
	}
	if !result.GalleryImportFailed || result.Diagnostic == nil || result.Diagnostic.Code != "image_download_failed" {
		t.Fatalf("the skipped download must still be reported: %#v", result)
	}
}

func TestStashBoxPluginSceneSearchPrefersAttachedStudioOverFolder(t *testing.T) {
	for _, manual := range []bool{false, true} {
		t.Run(fmt.Sprintf("manual=%t", manual), func(t *testing.T) {
			plugins := recordedStashBox(t, "scene-manual-search-empty-no-match")
			repository := stashBoxPluginRepository(catalogEntity("scene-1", "scene", "Local title"), "external_alias", "title")
			repository.matchPaths = []string{"Wrong Studio/Local.Title.mp4"}
			repository.sceneStudios = []storage.CatalogEntity{{ID: "studio-1", Name: "Eden Angle"}}
			service := metadata.New(repository, metadata.Config{Plugins: plugins, Secrets: secretResolverStub{value: "stash-box-secret"}})
			options := metadata.RunOptions{}
			if manual {
				options.SearchQuery = "My search"
			}
			_, _ = service.RunWithOptions(context.Background(), "provider-1", "scene-1", "operator-1", options)
			if len(plugins.calls) == 0 {
				t.Fatal("plugin was not called")
			}
			got := plugins.calls[0].Request
			if len(got.Entity.StudioHints) != 1 || got.Entity.StudioHints[0] != "Eden Angle" {
				t.Fatalf("attached studio was not authoritative search evidence: %#v", got.Entity)
			}
			if manual && (got.Entity.Name != "My search" || !got.HoldForReview) {
				t.Fatalf("manual query lost: %#v", got)
			}
		})
	}
}

// A re-pull of an agent's cover whose
// asset failed (its file lost, say) makes it again from the image just pulled,
// under a key of that failure, rather than binding the failed asset again.
func TestAProviderCoverRepullRegeneratesAFailedCover(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		header := make(http.Header)
		header.Set("Content-Type", "image/jpeg")
		return &http.Response{StatusCode: http.StatusOK, Header: header,
			Body: io.NopCloser(bytes.NewReader([]byte("bounded scene cover " + request.URL.Path)))}, nil
	})}
	plugins := recordedStashBox(t, "scene-linked-find")
	withImageSetImage(t, plugins, "scene_image_set", map[string]any{"externalId": "cover-2",
		"url": "https://images.stashdb.org/s/2.jpg", "width": 1920, "height": 1080, "rights": "provider terms apply",
		"attribution": "StashDB"})
	repository := stashBoxPluginRepository(catalogEntity("scene-1", "scene", "Local scene",
		storage.CatalogEntityAlias{Namespace: "stashdb", ExternalID: "remote-scene"}),
		"external_alias", "title", "images", "scene_image_set")
	repository.provider.AutoGalleryPull, repository.provider.ImageHosts = true, []string{"images.stashdb.org"}
	repository.artworkFailed = true
	approvedHosts(&repository.provider, "stashdb.org", "images.stashdb.org")
	service := metadata.New(repository, metadata.Config{HTTPClient: client, Secrets: secretResolverStub{}, Plugins: plugins,
		ImageRoot: t.TempDir(), RuntimeRoot: t.TempDir(), MaxImageBytes: 1024, ImageImportsEnabled: true})
	if _, err := service.Run(context.Background(), "provider-1", "scene-1", "operator-1"); err != nil {
		t.Fatal(err)
	}
	if len(repository.artworkRegenerations) != len(repository.artworkRequestKeys) ||
		len(repository.artworkRegenerations) == 0 || !strings.Contains(repository.artworkRegenerations[0], "-repair-") {
		t.Fatalf("re-pull regenerations = %v for requests %v; want each failed cover made again",
			repository.artworkRegenerations, repository.artworkRequestKeys)
	}
}

// coverRepullCase runs a scene refresh whose provider cover failed with code
// after attempts, twice, and returns the regenerations it asked for.
func coverRepullCase(t *testing.T, code string, attempts int64) []string {
	t.Helper()
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		header := make(http.Header)
		header.Set("Content-Type", "image/jpeg")
		return &http.Response{StatusCode: http.StatusOK, Header: header,
			Body: io.NopCloser(bytes.NewReader([]byte("bounded scene cover " + request.URL.Path)))}, nil
	})}
	plugins := recordedStashBox(t, "scene-linked-find")
	repository := stashBoxPluginRepository(catalogEntity("scene-1", "scene", "Local scene",
		storage.CatalogEntityAlias{Namespace: "stashdb", ExternalID: "remote-scene"}),
		"external_alias", "title", "images", "scene_image_set")
	repository.provider.AutoGalleryPull, repository.provider.ImageHosts = true, []string{"images.stashdb.org"}
	repository.artworkFailed, repository.artworkErrorCode, repository.artworkAttempts = true, code, attempts
	approvedHosts(&repository.provider, "stashdb.org", "images.stashdb.org")
	service := metadata.New(repository, metadata.Config{HTTPClient: client, Secrets: secretResolverStub{}, Plugins: plugins,
		ImageRoot: t.TempDir(), RuntimeRoot: t.TempDir(), MaxImageBytes: 1024, ImageImportsEnabled: true})
	for range 2 {
		if _, err := service.Run(context.Background(), "provider-1", "scene-1", "operator-1"); err != nil {
			t.Fatal(err)
		}
	}
	return repository.artworkRegenerations
}

// A re-pull tells lost content from a
// generation failure. A generation failure is repaired only below the
// automatic attempt limit, and not for content that cannot be decoded, under
// a key of its attempt, so refreshes of the same failing image add no jobs.
// Lost content is made again. New content is a new asset, with new attempts.
func TestAProviderArtworkRepairIsBounded(t *testing.T) {
	if regenerations := coverRepullCase(t, "generation_failed", storage.AutomaticPresentationAssetAttemptLimit); len(regenerations) != 0 {
		t.Fatalf("a failure past the attempt limit was regenerated: %v", regenerations)
	}
	if regenerations := coverRepullCase(t, "media_undecodable", 1); len(regenerations) != 0 {
		t.Fatalf("undecodable content was regenerated: %v", regenerations)
	}
	below := coverRepullCase(t, "generation_failed", 1)
	if len(below) == 0 || below[0] != below[len(below)-1] {
		t.Fatalf("a failure below the limit was repaired under keys %v; want one key per attempt", below)
	}
	if lost := coverRepullCase(t, "content_missing", storage.AutomaticPresentationAssetAttemptLimit); len(lost) == 0 {
		t.Fatal("lost content was not made again")
	}
}
