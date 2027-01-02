package metadata_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/metadata"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

type providerRepositoryStub struct {
	sceneClaimErr         error
	provider              storage.MetadataProvider
	entity                storage.CatalogEntityGraph
	claims                []storage.ProviderMetadataClaim
	events                []storage.MetadataProviderEvent
	rejectCancelledEvents bool
	galleryImport         *storage.ProviderGalleryImport
	galleryImportDeadline time.Time
	galleryImportErr      error
	matchCandidates       []storage.MetadataMatchCandidateInput
	cursor                string
	matchDecision         string
	matchCandidate        storage.MetadataMatchCandidate
	matchCandidateErr     error
	fingerprints          []storage.MediaFingerprint
	sceneStudios          []storage.CatalogEntity
	sceneDurationMS       int64
	sceneContentType      string
	matchPaths            []string
	portraitRequested     bool
	galleryBlobID         string
	artworkRequestKeys    []string
	artworkInteractive    []bool
	artworkThumbnails     []storage.ThumbnailParameters
	// artworkFailed reports the requested artwork failed, as a lost or
	// broken agent cover is; artworkRegenerations are the re-pulls' keys.
	artworkFailed        bool
	artworkErrorCode     string
	artworkAttempts      int64
	artworkRegenerations []string
	portraitBound        bool
	artworkRecipe        storage.ArtworkRecipe
	// artworkRecipes are every artwork bound, in order.
	artworkRecipes []storage.ArtworkRecipe
	// retiredStudioLogos are the priority keys RetireStudioLogoCandidates was asked to retire.
	retiredStudioLogos []string
}

func (repository *providerRepositoryStub) ListSceneMediaFingerprints(context.Context, string, int) ([]storage.MediaFingerprint, error) {
	return append([]storage.MediaFingerprint(nil), repository.fingerprints...), nil
}

func (repository *providerRepositoryStub) ListSceneMetadataMatchPaths(context.Context, string, int) ([]string, error) {
	return append([]string(nil), repository.matchPaths...), nil
}

func (repository *providerRepositoryStub) GetMetadataProviderSyncCursor(context.Context, string, string, string) (string, error) {
	return repository.cursor, nil
}

func (repository *providerRepositoryStub) UpsertMetadataMatchCandidates(_ context.Context, _, _, _ string,
	values []storage.MetadataMatchCandidateInput, _ time.Time) ([]storage.MetadataMatchCandidate, error) {
	repository.matchCandidates = append([]storage.MetadataMatchCandidateInput(nil), values...)
	return nil, nil
}

func (repository *providerRepositoryStub) GetMetadataMatchDecision(context.Context, string, string, string) (string, error) {
	return repository.matchDecision, nil
}

func (repository *providerRepositoryStub) GetMetadataMatchCandidate(context.Context, string, string) (storage.MetadataMatchCandidate, error) {
	return repository.matchCandidate, repository.matchCandidateErr
}

func (repository *providerRepositoryStub) ListMetadataMatchCandidatesOfKind(context.Context, string, string, string, string, int) ([]storage.MetadataMatchCandidate, error) {
	return []storage.MetadataMatchCandidate{repository.matchCandidate}, repository.matchCandidateErr
}

func (repository *providerRepositoryStub) DecideMetadataMatchCandidate(context.Context, storage.MetadataMatchDecisionParams) (storage.MetadataMatchCandidate, error) {
	return repository.matchCandidate, repository.matchCandidateErr
}

func (repository *providerRepositoryStub) GetCanonicalSceneGraph(context.Context, string) (storage.CanonicalSceneGraph, error) {
	if repository.entity.Entity.Kind == "scene" {
		graph := storage.CanonicalSceneGraph{Scene: storage.Scene{ID: repository.entity.Entity.ID, ContentType: repository.sceneContentType,
			LibraryID: repository.entity.Entity.LibraryID, Title: repository.entity.Entity.Name},
			Aliases: func() []storage.ExternalAlias {
				aliases := make([]storage.ExternalAlias, 0, len(repository.entity.Aliases))
				for _, alias := range repository.entity.Aliases {
					aliases = append(aliases, storage.ExternalAlias{Namespace: alias.Namespace,
						ExternalID: alias.ExternalID, SceneID: repository.entity.Entity.ID})
				}
				return aliases
			}()}
		if repository.sceneDurationMS > 0 {
			graph.Editions = []storage.EditionGraph{{
				Presentations: []storage.PresentationGraph{{
					Renditions: []storage.RenditionGraph{{
						Rendition: storage.Rendition{DurationMS: repository.sceneDurationMS},
					}},
				}},
			}}
		}
		return graph, nil
	}
	return storage.CanonicalSceneGraph{}, storage.ErrSceneNotFound
}

func (repository *providerRepositoryStub) GetMetadataProvider(context.Context, string) (storage.MetadataProvider, error) {
	return repository.provider, nil
}

func (repository *providerRepositoryStub) GetCatalogEntityWithAliases(context.Context, string) (storage.CatalogEntity, []storage.CatalogEntityAlias, error) {
	if repository.entity.Entity.Kind == "scene" {
		return storage.CatalogEntity{}, nil, storage.ErrCatalogEntityNotFound
	}
	return repository.entity.Entity, repository.entity.Aliases, nil
}

func (repository *providerRepositoryStub) AccumulateMetadataClaims(_ context.Context, _, _ string, claims []storage.ProviderMetadataClaim) ([]storage.MetadataClaim, error) {
	repository.claims = append(repository.claims, claims...)
	return make([]storage.MetadataClaim, len(claims)), nil
}

func (repository *providerRepositoryStub) AccumulateSceneMetadataClaims(_ context.Context, _, _ string, claims []storage.ProviderMetadataClaim) error {
	repository.claims = append(repository.claims, claims...)
	return repository.sceneClaimErr
}

func (repository *providerRepositoryStub) ImportProviderGallery(ctx context.Context, value storage.ProviderGalleryImport) (storage.CatalogGallery, error) {
	repository.galleryImport = &value
	repository.galleryImportDeadline, _ = ctx.Deadline()
	if repository.galleryImportErr != nil {
		return storage.CatalogGallery{}, repository.galleryImportErr
	}
	blobID := repository.galleryBlobID
	if blobID == "" {
		blobID = "blob-1"
	}
	// Each item carries its file's digest, as storage's images do.
	digest := func(index int) string {
		if index < len(value.Files) {
			return value.Files[index].SHA256
		}
		return ""
	}
	items := []storage.GalleryItem{{Image: storage.CatalogImage{ID: "image-1", BlobID: blobID, BlobSHA256: digest(0)}}}
	for index := 1; index < len(value.Files); index++ {
		items = append(items, storage.GalleryItem{Image: storage.CatalogImage{ID: fmt.Sprintf("image-%d", index+1),
			BlobID: fmt.Sprintf("%s-%d", blobID, index), BlobSHA256: digest(index)}})
	}
	return storage.CatalogGallery{ID: "gallery-1", LibraryID: repository.provider.LibraryID, Items: items}, nil
}

func (repository *providerRepositoryStub) RequestThumbnail(_ context.Context, libraryID, blobID, key string,
	params storage.ThumbnailParameters) (storage.GeneratedAsset, storage.Job, bool, error) {
	repository.portraitRequested = libraryID == repository.provider.LibraryID && blobID == "blob-1"
	repository.artworkRequestKeys = append(repository.artworkRequestKeys, key)
	repository.artworkInteractive = append(repository.artworkInteractive, params.Interactive)
	repository.artworkThumbnails = append(repository.artworkThumbnails, params)
	asset := storage.GeneratedAsset{ID: "portrait-asset", LibraryID: libraryID, BlobID: blobID}
	if repository.artworkFailed {
		asset.Status = string(storage.GeneratedAssetFailed)
		asset.Error.Code, asset.AttemptCount = repository.artworkErrorCode, repository.artworkAttempts
	}
	return asset, storage.Job{}, true, nil
}

func (repository *providerRepositoryStub) RegenerateThumbnail(_ context.Context, _, assetID, key string,
	interactive bool) (storage.GeneratedAsset, storage.Job, bool, error) {
	repository.artworkRegenerations = append(repository.artworkRegenerations, key)
	return storage.GeneratedAsset{ID: assetID}, storage.Job{}, true, nil
}

func (repository *providerRepositoryStub) RetireStudioLogoCandidates(_ context.Context, _, _ string,
	priorityKeys []string) error {
	repository.retiredStudioLogos = append(repository.retiredStudioLogos, priorityKeys...)
	return nil
}

func (repository *providerRepositoryStub) BindAutomaticArtwork(_ context.Context, recipe storage.ArtworkRecipe,
	assetID, selectedBy string) (storage.CatalogArtwork, error) {
	repository.artworkRecipe = recipe
	repository.artworkRecipes = append(repository.artworkRecipes, recipe)
	repository.portraitBound = recipe.TargetKind == storage.ArtworkTargetPerformer &&
		recipe.Role == string(storage.ArtworkRolePortrait) && assetID == "portrait-asset" &&
		selectedBy == "system:metadata-provider"
	return storage.CatalogArtwork{AssetID: assetID}, nil
}

func (repository *providerRepositoryStub) RecordMetadataProviderEvent(ctx context.Context, event storage.MetadataProviderEvent) error {
	if repository.rejectCancelledEvents && ctx.Err() != nil {
		return ctx.Err()
	}
	repository.events = append(repository.events, event)
	return nil
}

type secretResolverStub struct{ value string }

func (resolver secretResolverStub) Resolve(context.Context, string) (string, error) {
	return resolver.value, nil
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (function roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := function(request)
	// A real transport records the request a response answers; Core checks
	// the host that finally served it.
	if response != nil && response.Request == nil {
		response.Request = request
	}
	return response, err
}

func TestProviderRunIsExplicitBoundedAndOmitsPrivateInputsByDefault(t *testing.T) {
	var requestBody map[string]any
	server := httptest.NewTLSServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if request.Header.Get("Authorization") != "Bearer provider-secret" {
			t.Errorf("provider secret was not resolved at execution: %q", request.Header.Get("Authorization"))
		}
		if err := json.NewDecoder(request.Body).Decode(&requestBody); err != nil {
			t.Errorf("decode provider request: %v", err)
		}
		response.Header().Set("Content-Type", "application/json")
		_, _ = response.Write([]byte(`{"claims":[{"field":"name","value":"Resolved name","evidence":{"externalId":"42"},"confidence":0.9,"authority":30,"observedAt":"2026-08-10T12:00:00Z"}]}`))
	}))
	defer server.Close()
	repository := &providerRepositoryStub{
		provider: storage.MetadataProvider{ID: "provider-1", LibraryID: "library-1", Key: "bounded",
			Version: "1", Endpoint: server.URL, SecretReference: "PROVIDER_SECRET", Enabled: true,
			OutboundEnabled: true, AllowedFields: []string{"name"}, Timeout: time.Second,
			MaxResultBytes: 1024, MaxRetries: 0},
		entity: storage.CatalogEntityGraph{Entity: storage.CatalogEntity{ID: "entity-1", LibraryID: "library-1",
			Kind: storage.CatalogEntityPerformer, Name: "Local name"}},
	}
	service := metadata.New(repository, metadata.Config{HTTPClient: server.Client(), Secrets: secretResolverStub{value: "provider-secret"}})
	result, err := service.Run(context.Background(), "provider-1", "entity-1", "operator-1")
	if err != nil || result.ClaimCount != 1 || len(repository.claims) != 1 {
		t.Fatalf("bounded provider run failed: %#v, %#v, %v", result, repository.claims, err)
	}
	if _, present := requestBody["drafts"]; present {
		t.Fatalf("provider received drafts without explicit permission: %#v", requestBody)
	}
	if _, present := requestBody["fingerprints"]; present {
		t.Fatalf("provider received fingerprints without explicit permission: %#v", requestBody)
	}
	if _, present := requestBody["mediaFingerprints"]; present {
		t.Fatalf("provider received local fingerprint values without explicit permission: %#v", requestBody)
	}
	if len(repository.events) != 2 || repository.events[0].Action != storage.MetadataProviderRunRequested ||
		repository.events[1].Action != storage.MetadataProviderRunCompleted || repository.events[0].Actor != "operator-1" {
		t.Fatalf("provider run was not explicitly audited: %#v", repository.events)
	}
}

func TestProviderRunDeniesOutboundByDefaultAndBoundsRetriesAndResults(t *testing.T) {
	repository := &providerRepositoryStub{provider: storage.MetadataProvider{ID: "provider-1", LibraryID: "library-1",
		Key: "disabled", Version: "1", Enabled: true, OutboundEnabled: false, AllowedFields: []string{"name"},
		Timeout: time.Second, MaxResultBytes: 1024}, entity: storage.CatalogEntityGraph{Entity: storage.CatalogEntity{
		ID: "entity-1", LibraryID: "library-1", Kind: storage.CatalogEntityTag, Name: "Local"}}}
	service := metadata.New(repository, metadata.Config{HTTPClient: http.DefaultClient, Secrets: secretResolverStub{}})
	if _, err := service.Run(context.Background(), "provider-1", "entity-1", "operator-1"); !errors.Is(err, metadata.ErrOutboundDisabled) {
		t.Fatalf("provider executed outbound work without explicit permission: %v", err)
	}

	attempts := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
		attempts++
		if attempts < 3 {
			http.Error(response, "retry", http.StatusBadGateway)
			return
		}
		_, _ = response.Write([]byte(`{"claims":[]}` + strings.Repeat("x", 2048)))
	}))
	defer server.Close()
	repository.provider.Endpoint = server.URL
	repository.provider.OutboundEnabled = true
	repository.provider.MaxRetries = 2
	repository.events = nil
	service = metadata.New(repository, metadata.Config{HTTPClient: server.Client(), Secrets: secretResolverStub{}})
	if _, err := service.Run(context.Background(), "provider-1", "entity-1", "operator-1"); !errors.Is(err, metadata.ErrResultTooLarge) {
		t.Fatalf("provider accepted an oversized result: %v", err)
	}
	if attempts != 3 || repository.events[len(repository.events)-1].Action != storage.MetadataProviderRunFailed {
		t.Fatalf("provider retries or failure audit are not bounded: attempts=%d events=%#v", attempts, repository.events)
	}
}

func TestProviderRunPerformsNoRequestWhenOutboundDisabled(t *testing.T) {
	repository := &providerRepositoryStub{provider: storage.MetadataProvider{
		ID: "provider-offline", LibraryID: "library-offline", Key: "offline", Version: "1",
		Enabled: true, OutboundEnabled: false, AllowedFields: []string{"name"}, Timeout: time.Second,
		MaxResultBytes: 1024,
	}, entity: storage.CatalogEntityGraph{Entity: storage.CatalogEntity{
		ID: "entity-offline", LibraryID: "library-offline", Kind: storage.CatalogEntityTag, Name: "Local",
	}}}
	attempts := 0
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		attempts++
		return nil, errors.New("outbound request escaped the disabled provider gate")
	})}
	service := metadata.New(repository, metadata.Config{HTTPClient: client, Secrets: secretResolverStub{}})

	if _, err := service.Run(context.Background(), "provider-offline", "entity-offline", "operator-offline"); !errors.Is(err, metadata.ErrOutboundDisabled) {
		t.Fatalf("disabled provider did not fail closed: %v", err)
	}
	if attempts != 0 {
		t.Fatalf("disabled provider attempted %d outbound requests", attempts)
	}
	if len(repository.events) != 1 || repository.events[0].Action != storage.MetadataProviderRunDenied {
		t.Fatalf("disabled attempt was not audited before rejection: %#v", repository.events)
	}
}

func TestProviderRunDoesNotFollowRedirectsOrLoseCancellationAudit(t *testing.T) {
	redirectTargetHit := false
	target := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		redirectTargetHit = true
	}))
	defer target.Close()
	redirect := httptest.NewTLSServer(http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
		response.Header().Set("Location", target.URL)
		response.WriteHeader(http.StatusTemporaryRedirect)
	}))
	defer redirect.Close()
	repository := &providerRepositoryStub{provider: storage.MetadataProvider{ID: "provider-1", LibraryID: "library-1",
		Key: "redirect", Version: "1", Enabled: true, OutboundEnabled: true, Endpoint: redirect.URL,
		AllowedFields: []string{"name"}, Timeout: time.Second, MaxResultBytes: 1024},
		entity: storage.CatalogEntityGraph{Entity: storage.CatalogEntity{ID: "entity-1", LibraryID: "library-1",
			Kind: storage.CatalogEntityTag, Name: "Local"}}}
	service := metadata.New(repository, metadata.Config{HTTPClient: redirect.Client(), Secrets: secretResolverStub{value: "secret"}})
	if _, err := service.Run(context.Background(), "provider-1", "entity-1", "operator-1"); !errors.Is(err, metadata.ErrProviderFailed) {
		t.Fatalf("redirecting provider should fail closed: %v", err)
	}
	if redirectTargetHit {
		t.Fatal("provider client followed a redirect and could have disclosed its secret")
	}

	entered := make(chan struct{})
	repository.provider.Endpoint = "https://metadata.invalid/claims"
	repository.rejectCancelledEvents = true
	repository.events = nil
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		close(entered)
		<-request.Context().Done()
		return nil, request.Context().Err()
	})}
	service = metadata.New(repository, metadata.Config{HTTPClient: client, Secrets: secretResolverStub{}})
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-entered
		cancel()
	}()
	if _, err := service.Run(ctx, "provider-1", "entity-1", "operator-1"); err == nil {
		t.Fatal("canceled provider run should fail")
	}
	if len(repository.events) != 2 || repository.events[1].Action != storage.MetadataProviderRunFailed {
		t.Fatalf("canceled provider run lost its durable terminal audit: %#v", repository.events)
	}
}

func TestMetadataMatchCandidateImageIsFetchedThroughAnAllowListedProviderHost(t *testing.T) {
	imageServer := httptest.NewTLSServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if request.Header.Get("Accept") == "" {
			t.Error("candidate image request omitted its bounded image accept header")
		}
		contentType := "image/jpeg"
		body := []byte("candidate-portrait")
		if strings.HasSuffix(request.URL.Path, ".svg") {
			contentType = "image/svg+xml"
			if strings.HasSuffix(request.URL.Path, "logo.svg") {
				body = []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 450 80"><rect width="450" height="80" fill="#fa1234"/></svg>`)
			}
		}
		response.Header().Set("Content-Type", contentType)
		_, _ = response.Write(body)
	}))
	defer imageServer.Close()
	imageURL, err := url.Parse(imageServer.URL + "/portrait.jpg")
	if err != nil {
		t.Fatal(err)
	}
	repository := &providerRepositoryStub{provider: storage.MetadataProvider{ID: "provider-1", Enabled: true,
		OutboundEnabled: true, ImageHosts: []string{imageURL.Hostname()}}, matchCandidate: storage.MetadataMatchCandidate{
		ID: "candidate-1", ProviderID: "provider-1", Available: true,
		EvidenceJSON: json.RawMessage(`{"images":[{"id":"image-1","url":"` + imageURL.String() + `","width":800,"height":1200}]}`),
	}}
	service := metadata.New(repository, metadata.Config{HTTPClient: imageServer.Client(), MaxImageBytes: 1024})
	image, err := metadata.NewMatchReview(repository, service).CandidateImage(context.Background(), "provider-1", "candidate-1")
	if err != nil || image.ContentType != "image/jpeg" || string(image.Data) != "candidate-portrait" {
		t.Fatalf("candidate portrait proxy = %#v, %v", image, err)
	}

	repository.provider.ImageHosts = []string{"images.example.invalid"}
	if _, err := metadata.NewMatchReview(repository, service).CandidateImage(context.Background(), "provider-1", "candidate-1"); !errors.Is(err, metadata.ErrOutboundDisabled) {
		t.Fatalf("unapproved candidate image host was fetched: %v", err)
	}
	repository.provider.ImageHosts = []string{imageURL.Hostname()}
	repository.matchCandidate.EvidenceJSON = json.RawMessage(`{"images":[{"id":"studio-logo","url":"` + imageServer.URL + `/logo.svg"}]}`)
	logo, err := metadata.NewMatchReview(repository, service).CandidateImage(context.Background(), "provider-1", "candidate-1")
	if err != nil || logo.ContentType != "image/png" {
		t.Fatalf("provider studio logo was not rasterized: %#v, %v", logo, err)
	}
	if _, err := png.DecodeConfig(bytes.NewReader(logo.Data)); err != nil {
		t.Fatalf("provider studio logo is not a PNG: %v", err)
	}
	repository.matchCandidate.EvidenceJSON = json.RawMessage(`{"images":[{"id":"image-svg","url":"` + imageServer.URL + `/portrait.svg"}]}`)
	if _, err := metadata.NewMatchReview(repository, service).CandidateImage(context.Background(), "provider-1", "candidate-svg"); !errors.Is(err, metadata.ErrInvalidResult) {
		t.Fatalf("active provider SVG was served inline: %v", err)
	}

	repository.matchCandidateErr = storage.ErrMetadataMatchNotFound
	if _, err := metadata.NewMatchReview(repository, service).CandidateImage(context.Background(), "provider-1", "missing"); !errors.Is(err, metadata.ErrMatchCandidateNotFound) {
		t.Fatalf("missing candidate was not preserved as not found: %v", err)
	}
}

func TestSceneMatchHintsUseStudioFolderBeforeSceneFolder(t *testing.T) {
	_, studios := metadata.DeriveSceneMatchHints([]string{
		"Library/Quiet Hands Studio/A Slow Evening/A Slow Evening.mp4",
	}, 0)
	if len(studios) == 0 || studios[0] != "Quiet Hands Studio" {
		t.Fatalf("studio folder must be the first matching hint, got %#v", studios)
	}
	for _, studio := range studios {
		if studio == "A Slow Evening" {
			t.Fatalf("scene folder was mistaken for a studio: %#v", studios)
		}
	}
}

func TestSexLikeRealFilenameIsTheMatchTitle(t *testing.T) {
	titles, studios := metadata.DeriveSceneMatchHints([]string{
		"SexLikeReal (Network)/+77/2022/A Friend's Visit - 2022-01-16 {stashdb-00000000-0000-4000-8000-000000000101}/SLR_+77_A Friend's Visit_3840p_24828_LR_180.mp4",
	}, 0)
	if len(titles) != 1 || titles[0] != "A Friend's Visit" {
		t.Fatalf("title = %#v", titles)
	}
	if len(studios) != 1 || studios[0] != "+77" {
		t.Fatalf("studio = %#v", studios)
	}

	titles, studios = metadata.DeriveSceneMatchHints([]string{
		"SexLikeReal (Network)/Deepfield/2024/Crazy About Dana - 2024-10-10 {stashdb-00000000-0000-4000-8000-000000000102}/SLR_Deepfield_Dana Pell_Crazy About Dana_4000p_LR_180.mp4",
	}, 0)
	if len(titles) != 1 || titles[0] != "Crazy About Dana" || len(studios) != 1 || studios[0] != "Deepfield" {
		t.Fatalf("performer filename hints = titles %#v studios %#v", titles, studios)
	}

	titles, studios = metadata.DeriveSceneMatchHints([]string{
		"SexLikeReal (Network)/3D Lounge/2023/Waitress Gets Paid as a Guest - 2023-08-23 {stashdb-00000000-0000-4000-8000-000000000103}/SLR_3D_Lounge_Waitress_Gets_Paid_As_A_Guest_4096p_36958_LR_180.mp4",
	}, 0)
	if len(titles) != 1 || titles[0] != "Waitress Gets Paid As A Guest" || len(studios) != 1 || studios[0] != "3D Lounge" {
		t.Fatalf("underscored filename hints = titles %#v studios %#v", titles, studios)
	}
}

func TestScenePathStashDBIDsAreLookupEvidence(t *testing.T) {
	const first = "00000000-0000-4000-8000-000000000133"
	const second = "ed000000-0000-4000-8000-000000000eae"
	paths := []string{
		"Library/Studio/Scene {stashdb-" + first + "}/scene.mp4",
		"Library/Studio/Scene {stashdb-" + first + "}/scene-trailer.mp4",
		"Library/Studio/Other/scene_stashdb_" + second + ".mp4",
		"Library/Studio/Other/stashdb-not-a-uuid.mp4",
	}
	ids := metadata.DeriveScenePathStashDBIDs(paths)
	if len(ids) != 2 || ids[0] != first || ids[1] != second {
		t.Fatalf("path IDs = %#v", ids)
	}
	_, studios := metadata.DeriveSceneMatchHints(paths[:1], 0)
	if len(studios) == 0 || studios[0] != "Studio" {
		t.Fatalf("studio folder = %#v", studios)
	}
	_, studios = metadata.DeriveSceneMatchHints([]string{
		"Studio {stashdb-" + first + "}/Scene/scene.mp4",
	}, 0)
	if len(studios) == 0 || studios[0] != "Studio" {
		t.Fatalf("studio folder must omit ID marker, got %#v", studios)
	}
}

func TestPerformerImageSetAndMarkerFeedNormalizeWithoutSubmittingData(t *testing.T) {
	responses := [][]byte{
		[]byte(`{"performer":{"externalId":"p-1","name":"Matched Performer"},"gallery":{"externalId":"g-1","title":"Publicity","images":[{"externalId":"i-1","url":"https://images.example/one.jpg","sha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","rights":"licensed","attribution":"Provider"}]}}`),
		[]byte(`{"sceneExternalId":"s-1","cursor":"next","complete":true,"markers":[{"id":"m-1","title":"Chapter","start":12.5,"end":15,"timebase":"seconds"}]}`),
	}
	var markerRequest providerRequestFixture
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		body := responses[0]
		responses = responses[1:]
		if len(responses) == 0 {
			_ = json.NewDecoder(request.Body).Decode(&markerRequest)
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(body))}, nil
	})}
	repository := &providerRepositoryStub{provider: storage.MetadataProvider{ID: "provider-1", LibraryID: "library-1",
		Key: "stashdb", Version: "1", Adapter: storage.MetadataProviderAdapterPerformerGallery, Enabled: true,
		OutboundEnabled: true, Endpoint: "https://metadata.invalid/gallery", AllowedFields: []string{"performer_image_set"},
		Timeout: time.Second, MaxResultBytes: 8192, RequestBudget: 1}, entity: storage.CatalogEntityGraph{Entity: storage.CatalogEntity{
		ID: "entity-1", LibraryID: "library-1", Kind: storage.CatalogEntityPerformer, Name: "Matched Performer"},
		Aliases: []storage.CatalogEntityAlias{{Namespace: "stashdb", ExternalID: "p-1"}}}}
	service := metadata.New(repository, metadata.Config{HTTPClient: client, Secrets: secretResolverStub{}})
	if _, err := service.Run(context.Background(), "provider-1", "entity-1", "operator-1"); err != nil ||
		len(repository.claims) != 1 || strings.Contains(string(repository.claims[0].ValueJSON), "storagePath") {
		t.Fatalf("performer image set was not normalized with stable storage organization: %#v, %v", repository.claims, err)
	}
	repository.provider.Adapter = storage.MetadataProviderAdapterMarkerFeed
	repository.provider.Key = "timestamp-trade"
	repository.provider.AllowedFields = []string{"marker_set"}
	repository.entity.Entity.Kind = "scene"
	repository.claims = nil
	repository.cursor = "page-2"
	if _, err := service.Run(context.Background(), "provider-1", "entity-1", "operator-1"); err != nil ||
		len(repository.claims) != 1 || !strings.Contains(string(repository.claims[0].ValueJSON), `"startMs":12500`) ||
		!strings.Contains(string(repository.claims[0].EvidenceJSON), `"pullOnly":true`) ||
		!strings.Contains(string(repository.claims[0].ValueJSON), `"complete":false`) || markerRequest.Cursor != "page-2" {
		t.Fatalf("marker feed was not normalized as pull-only millisecond evidence: %#v, %v", repository.claims, err)
	}
}

func TestProviderCancellationPreservesContextCancellation(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		<-request.Context().Done()
		return nil, request.Context().Err()
	})}
	repository := &providerRepositoryStub{provider: storage.MetadataProvider{ID: "provider-1", LibraryID: "library-1",
		Key: "custom", Version: "1", Adapter: storage.MetadataProviderAdapterCustomJSON, Enabled: true,
		OutboundEnabled: true, Endpoint: "https://metadata.invalid/claims", AllowedFields: []string{"name"},
		Timeout: time.Second, MaxResultBytes: 8192, RequestBudget: 1}, entity: storage.CatalogEntityGraph{Entity: storage.CatalogEntity{
		ID: "entity-1", LibraryID: "library-1", Kind: storage.CatalogEntityPerformer, Name: "Performer"}}}
	service := metadata.New(repository, metadata.Config{HTTPClient: client, Secrets: secretResolverStub{}})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := service.Run(ctx, "provider-1", "entity-1", "operator-1"); !errors.Is(err, context.Canceled) {
		t.Fatalf("provider cancellation was rewritten as a failure: %v", err)
	}
}

type providerRequestFixture struct {
	Cursor string `json:"cursor"`
}

func TestAutomaticPerformerGalleryDownloadsVerifiedBytesIntoTheConfiguredDataTree(t *testing.T) {
	imageBytes := []byte("bounded provider image")
	imageRequests := 0
	digestValue := sha256.Sum256(imageBytes)
	digest := hex.EncodeToString(digestValue[:])
	manifest := []byte(`{"performer":{"externalId":"p-1","name":"Matched Performer"},"gallery":{"externalId":"g-1","title":"Publicity","images":[{"externalId":"i-1","url":"https://images.example/one.jpg","sha256":"` + digest + `","rights":"licensed","attribution":"Provider"}]}}`)
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		header := make(http.Header)
		body := manifest
		if request.URL.Host == "images.example" {
			imageRequests++
			header.Set("Content-Type", "image/jpeg")
			body = imageBytes
		}
		return &http.Response{StatusCode: http.StatusOK, Header: header, Body: io.NopCloser(bytes.NewReader(body))}, nil
	})}
	repository := &providerRepositoryStub{provider: storage.MetadataProvider{ID: "provider-1", LibraryID: "library-1",
		Key: "stashdb", Name: "StashDB", Version: "1", Adapter: storage.MetadataProviderAdapterPerformerGallery,
		Enabled: true, OutboundEnabled: true, AutoGalleryPull: true, Endpoint: "https://metadata.invalid/gallery",
		AllowedFields: []string{"performer_image_set"}, ImageHosts: []string{"images.example"},
		Timeout: time.Second, MaxResultBytes: 8192, RequestBudget: 2},
		entity: storage.CatalogEntityGraph{Entity: storage.CatalogEntity{ID: "entity-1", LibraryID: "library-1",
			Kind: storage.CatalogEntityPerformer, Name: "Matched Performer"},
			Aliases: []storage.CatalogEntityAlias{{Namespace: "stashdb", ExternalID: "p-1"}}}}
	imageRoot, runtimeRoot := t.TempDir(), t.TempDir()
	service := metadata.New(repository, metadata.Config{HTTPClient: client, Secrets: secretResolverStub{},
		ImageRoot: imageRoot, RuntimeRoot: runtimeRoot, MaxImageBytes: 1024, ImageImportsEnabled: true})
	result, err := service.Run(context.Background(), "provider-1", "entity-1", "operator-1")
	if err != nil || result.ImportedImageCount != 1 || repository.galleryImport == nil ||
		!repository.portraitRequested || !repository.portraitBound {
		t.Fatalf("automatic gallery import failed: %#v, %#v, %v", result, repository.galleryImport, err)
	}
	// The portrait is bound at its place in the provider's list: its first, the
	// provider's primary.
	if position := repository.artworkRecipe.SourcePosition; position == nil || *position != 0 {
		t.Fatalf("portrait bound at provider position %v, want 0", position)
	}
	if params := repository.artworkThumbnails; len(params) != 1 || params[0].Format != "" || params[0].NoUpscale ||
		params[0].RecipeVersion != "provider-portrait-v1" || params[0].Width != 640 || params[0].Height != 640 {
		// Portraits stay JPEGs at their size (changes logos only).
		t.Fatalf("portrait thumbnail request = %+v; want the JPEG portrait recipe", params)
	}
	if remaining := time.Until(repository.galleryImportDeadline); remaining < time.Minute {
		t.Fatalf("gallery import inherited the provider request timeout: %s remaining", remaining)
	}
	expected := filepath.Join(imageRoot, "provider-1", "entity-1",
		testProviderPathSegment("g-1"), digest+".jpg")
	stored, err := os.ReadFile(expected)
	if err != nil || !bytes.Equal(stored, imageBytes) {
		t.Fatalf("verified provider image was not durably published: %q, %q, %v", expected, stored, err)
	}
	if repository.galleryImport.SourceRoot != filepath.Join(imageRoot, "provider-1") ||
		repository.galleryImport.Files[0].RelativePath != filepath.ToSlash(filepath.Join("entity-1",
			testProviderPathSegment("g-1"), digest+".jpg")) {
		t.Fatalf("provider source and relative path diverged: %#v", repository.galleryImport)
	}
	// A changed source image needs a new request identity; repeated refreshes of
	// that image must reuse it rather than conflicting with the previous photo.
	repository.galleryBlobID = "new-image-blob"
	for range 2 {
		if _, err := service.Run(context.Background(), "provider-1", "entity-1", "operator-1"); err != nil {
			t.Fatal(err)
		}
	}
	if len(repository.artworkRequestKeys) != 3 || repository.artworkRequestKeys[0] == repository.artworkRequestKeys[1] || repository.artworkRequestKeys[1] != repository.artworkRequestKeys[2] {
		t.Fatalf("artwork requests must follow content identity: %v", repository.artworkRequestKeys)
	}
	repository.provider.ImageHosts = []string{"unapproved.example"}
	previousImageRequests := imageRequests
	repository.galleryImport = nil
	if result, err := service.Run(context.Background(), "provider-1", "entity-1", "operator-1"); err != nil ||
		result.ClaimCount == 0 || result.ImportedImageCount != 0 || repository.galleryImport != nil {
		t.Fatalf("provider downloaded from an unapproved image host: %#v, %v", repository.galleryImport, err)
	}
	if imageRequests != previousImageRequests {
		t.Fatalf("unapproved provider image host was contacted: got %d image requests, want %d", imageRequests, previousImageRequests)
	}
}

func containsEventAction(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

func testProviderPathSegment(value string) string {
	digest := sha256.Sum256([]byte(value))
	return hex.EncodeToString(digest[:16])
}

func (repository *providerRepositoryStub) ListSceneCatalogEntities(context.Context, string, storage.CatalogEntityKind) ([]storage.CatalogEntity, error) {
	return repository.sceneStudios, nil
}
