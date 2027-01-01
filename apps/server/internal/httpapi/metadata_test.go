package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/generatedassets"
	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	jobservice "github.com/Velvet-Project/velvet-server/internal/jobs"
	metadataservice "github.com/Velvet-Project/velvet-server/internal/metadata"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestSceneMetadataMatchEvidenceShowsFolderHintsAndRedactedFingerprintsToAdmins(t *testing.T) {
	database, library, scene := createHTTPCatalogFixture(t)
	ctx := context.Background()
	now := time.Date(2026, 8, 27, 12, 0, 0, 0, time.UTC)
	sources, err := database.ListLibrarySourcesByLibrary(ctx, library.ID)
	if err != nil || len(sources) != 1 {
		t.Fatalf("load matching-evidence source: %#v, %v", sources, err)
	}
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{
		LibraryID:    library.ID,
		SourceID:     sources[0].ID,
		RelativePath: "Glasshouse Crumble/Glasshouse Crumble 133 {stashdb-00000000-0000-4000-8000-000000000133}/Glasshouse Crumble - 2017-10-20 - Glasshouse Crumble 133.mp4",
		SHA256:       strings.Repeat("f", 64),
		Size:         42,
		ModifiedAt:   now,
		ObservedAt:   now,
		Fingerprints: []storage.MediaFingerprintInput{{
			Algorithm:        storage.FingerprintOSHash,
			AlgorithmVersion: storage.FingerprintOSHashVersion,
			Value:            "0000000000020000",
		}},
	}}); err != nil {
		t.Fatalf("seed matching evidence: %v", err)
	}

	admin := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Identity: identityResolverStub{principal: httpapi.Principal{
			Kind: httpapi.PrincipalOIDCUser, Subject: "metadata-admin", Roles: []string{"admin"},
		}},
		Audit:         database,
		Scenes:        database,
		Metadata:      database,
		MatchEvidence: metadataservice.NewMatchEvidence(database),
		Entities:      database,
	})
	path := "/api/v1/libraries/" + library.ID + "/metadata/scenes/" + scene.ID + "/match-evidence"
	evidence := performJSONRequest(t, admin.Routes(), http.MethodGet, path, nil, http.StatusOK)
	processing, ok := evidence["processing"].(map[string]any)
	if !ok {
		t.Fatal("admin matching evidence must include processing stages")
	}
	for stage, want := range map[string]string{"file": "ready", "fingerprint": "partial", "metadata": "missing", "artwork": "missing"} {
		value, ok := processing[stage].(map[string]any)
		if !ok || value["state"] != want || value["message"] == "" {
			t.Fatalf("processing %s = %#v, want %s with explanation", stage, value, want)
		}
	}
	encoded, _ := json.Marshal(evidence)
	if !strings.Contains(string(encoded), `"studioHints":["Glasshouse Crumble"`) ||
		!strings.Contains(string(encoded), "Glasshouse Crumble/Glasshouse Crumble 133 {stashdb-00000000-0000-4000-8000-000000000133}/Glasshouse Crumble - 2017-10-20 - Glasshouse Crumble 133.mp4") ||
		!strings.Contains(string(encoded), `"pathStashDbIds":["00000000-0000-4000-8000-000000000133"]`) ||
		!strings.Contains(string(encoded), `"algorithm":"oshash"`) ||
		strings.Contains(string(encoded), "0000000000020000") || strings.Contains(string(encoded), "relativePath") {
		t.Fatalf("matching evidence was missing or exposed private values: %s", encoded)
	}

	reader := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Identity: identityResolverStub{principal: httpapi.Principal{
			Kind: httpapi.PrincipalOIDCUser, Subject: "metadata-reader", Roles: []string{"user"},
		}},
		Scenes:   database,
		Metadata: database,
		Entities: database,
	})
	performJSONRequest(t, reader.Routes(), http.MethodGet, path, nil, http.StatusForbidden)
}

// The evidence an operator reviews is what a stash-box run would send: a
// scene's linked studio is its studio hint, not its folder.
func TestSceneMetadataMatchEvidenceShowsTheLinkedStudioTheRunSends(t *testing.T) {
	database, library, scene := createHTTPCatalogFixture(t)
	ctx := context.Background()
	sources, err := database.ListLibrarySourcesByLibrary(ctx, library.ID)
	if err != nil || len(sources) != 1 {
		t.Fatalf("load matching-evidence source: %#v, %v", sources, err)
	}
	now := time.Now().UTC()
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{
		LibraryID: library.ID, SourceID: sources[0].ID, RelativePath: "Folder Studio/Folder Studio - Local Title.mp4",
		SHA256: strings.Repeat("f", 64), Size: 42, ModifiedAt: now, ObservedAt: now,
	}}); err != nil {
		t.Fatalf("seed matching path: %v", err)
	}
	studio, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityStudio, Name: "Linked Studio"})
	if err != nil {
		t.Fatal(err)
	}
	if err := database.SetSceneCatalogEntities(ctx, scene.ID, storage.CatalogEntityStudio, []string{studio.ID}); err != nil {
		t.Fatal(err)
	}
	admin := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Identity: identityResolverStub{principal: httpapi.Principal{
			Kind: httpapi.PrincipalOIDCUser, Subject: "metadata-admin", Roles: []string{"admin"},
		}},
		Audit: database, Scenes: database, Metadata: database, Entities: database,
		MatchEvidence: metadataservice.NewMatchEvidence(database),
	})
	evidence := performJSONRequest(t, admin.Routes(), http.MethodGet,
		"/api/v1/libraries/"+library.ID+"/metadata/scenes/"+scene.ID+"/match-evidence", nil, http.StatusOK)
	encoded, _ := json.Marshal(evidence["studioHints"])
	if string(encoded) != `["Linked Studio"]` {
		t.Fatalf("evidence studio hints = %s, the run sends the linked studio", encoded)
	}
	if paths, _ := json.Marshal(evidence["folderPaths"]); !strings.Contains(string(paths), `"Folder Studio/Folder Studio - Local Title.mp4"`) ||
		strings.Contains(string(paths), sources[0].Locator) {
		t.Fatalf("folder paths must stay source-relative: %s", paths)
	}
}

type fingerprintRefreshRunner struct {
	instantGeneratedAssetRunner
	started chan string
	release chan struct{}
	fail    error
}

func (runner fingerprintRefreshRunner) Run(ctx context.Context, assetID, jobID string) (storage.GeneratedAsset, error) {
	runner.started <- jobID
	select {
	case <-runner.release:
	case <-ctx.Done():
		return storage.GeneratedAsset{}, ctx.Err()
	}
	if runner.fail != nil {
		return storage.GeneratedAsset{}, runner.fail
	}
	return runner.instantGeneratedAssetRunner.Run(ctx, assetID, jobID)
}

func TestAdminCanForceSceneFingerprintThroughMetadataSeam(t *testing.T) {
	for _, initial := range []string{"new", "queued", "running", "ready", "generation fails", "legacy failure"} {
		t.Run(initial, func(t *testing.T) {
			database, library, scene := createHTTPCatalogFixture(t)
			ctx := context.Background()
			key := map[string]string{"new": "stashdb", "queued": "theporndb", "running": "fansdb", "ready": "custom-stash-box", "generation fails": "stashdb", "legacy failure": "stashdb"}[initial]
			provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
				LibraryID: library.ID, Key: key, Name: key, Version: "1",
				Adapter: storage.MetadataProviderAdapterStashBox, ContentProfile: storage.MetadataContentProfileAdult,
				Endpoint: "https://metadata.example/graphql", AllowedFields: []string{"external_alias"},
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := database.UpdateMetadataProviderPolicy(ctx, provider.ID, storage.UpdateMetadataProviderPolicyParams{
				OutboundEnabled: true, IncludeFingerprints: true, ContentProfile: storage.MetadataContentProfileAdult,
			}, "operator"); err != nil {
				t.Fatal(err)
			}
			var failure error
			if initial == "generation fails" {
				failure = &generatedassets.RunError{Code: "media_decode_failed", Cause: fmt.Errorf("source /private/media.mp4 cannot be decoded")}
			} else if initial == "legacy failure" {
				failure = fmt.Errorf("unclassified executor failure /private/media.mp4")
			}
			runner := fingerprintRefreshRunner{instantGeneratedAssetRunner: instantGeneratedAssetRunner{database: database},
				started: make(chan string, 20), release: make(chan struct{}), fail: failure}
			if initial == "queued" || initial == "running" || initial == "ready" {
				graph, err := database.GetCanonicalSceneGraph(ctx, scene.ID)
				if err != nil {
					t.Fatal(err)
				}
				rendition := graph.Editions[0].Presentations[0].Renditions[0].Rendition
				asset, job, _, err := database.RequestSeekAsset(ctx, library.ID, rendition.BlobID, "background-fingerprint",
					storage.SeekAssetParameters{Kind: storage.SeekAssetFingerprint, RenditionID: rendition.ID, IntervalMS: 10_000})
				if err != nil {
					t.Fatal(err)
				}
				if initial == "ready" {
					if _, err := (instantGeneratedAssetRunner{database: database}).Run(ctx, asset.ID, job.ID); err != nil {
						t.Fatal(err)
					}
					if _, err := database.FinishJob(ctx, job.ID, storage.FinishJobParams{Status: storage.JobSucceeded}); err != nil {
						t.Fatal(err)
					}
				}
			}
			service, err := jobservice.New(database)
			if err != nil {
				t.Fatalf("create fingerprint job service: %v", err)
			}
			service.SetGeneratedAssetRunner(runner)
			service.SetMetadataProviderRunner(&metadataRunServiceStub{})
			t.Cleanup(func() {
				select {
				case <-runner.release:
				default:
					close(runner.release)
				}
				_ = service.Close()
			})
			if initial == "running" {
				graph, err := database.GetCanonicalSceneGraph(ctx, scene.ID)
				if err != nil {
					t.Fatal(err)
				}
				rendition := graph.Editions[0].Presentations[0].Renditions[0].Rendition
				if _, _, _, err := service.StartSeekAsset(ctx, library.ID, jobservice.StartSeekAssetParams{
					BlobID: rendition.BlobID, RenditionID: rendition.ID, Kind: storage.SeekAssetFingerprint,
					IntervalMS: 10_000, IdempotencyKey: "background-fingerprint"}); err != nil {
					t.Fatal(err)
				}
				select {
				case <-runner.started:
				case <-time.After(2 * time.Second):
					t.Fatal("background fingerprint did not start")
				}
			}
			handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
				Identity: identityResolverStub{principal: httpapi.Principal{
					Kind: httpapi.PrincipalOIDCUser, Subject: "metadata-admin", Roles: []string{"admin"},
				}},
				Audit:         database,
				Scenes:        database,
				Metadata:      database,
				MatchEvidence: metadataservice.NewMatchEvidence(database),
				Jobs:          service,
				JobRecords:    database,
			})

			want := http.StatusAccepted
			if initial == "running" {
				want = http.StatusOK
			}
			result := performJSONRequest(t, handler.Routes(), http.MethodPost,
				"/api/v1/libraries/"+library.ID+"/metadata/scenes/"+scene.ID+"/fingerprint",
				nil, want)
			asset := result["asset"].(map[string]any)
			job := result["job"].(map[string]any)
			if asset["type"] != string(storage.SeekAssetFingerprint) || job["id"] == "" {
				t.Fatalf("forced fingerprint response = %#v", result)
			}
			before, err := database.ListJobs(ctx, storage.ListJobsParams{LibraryID: library.ID, Type: storage.JobTypeMetadataProvider, Limit: 20})
			if err != nil || len(before) != 0 {
				t.Fatalf("metadata refreshed before fingerprint: %#v, %v", before, err)
			}
			close(runner.release)
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				finished, err := database.GetJob(ctx, library.ID, job["id"].(string))
				if err != nil {
					t.Fatal(err)
				}
				refreshes, err := database.ListJobs(ctx, storage.ListJobsParams{LibraryID: library.ID, Type: storage.JobTypeMetadataProvider, Limit: 20})
				if err != nil {
					t.Fatal(err)
				}
				if failure != nil && finished.Status == storage.JobFailed {
					if len(refreshes) != 0 {
						t.Fatalf("failed fingerprint refreshed metadata: %#v", refreshes)
					}
					code, message := "media_decode_failed", "The media file could not be decoded."
					if initial == "legacy failure" {
						code, message = "generated_asset_failed", "No detailed failure reason was recorded."
					}
					if finished.Error.Code != code || finished.Error.Message != message {
						t.Fatalf("fingerprint failure reason was discarded: %#v", finished.Error)
					}
					evidence := performJSONRequest(t, handler.Routes(), http.MethodGet,
						"/api/v1/libraries/"+library.ID+"/metadata/scenes/"+scene.ID+"/match-evidence", nil, http.StatusOK)
					fingerprint := evidence["processing"].(map[string]any)["fingerprint"].(map[string]any)
					if fingerprint["state"] != "failed" || fingerprint["message"] != message {
						t.Fatalf("matching view lost the failure reason: %#v", fingerprint)
					}
					if initial == "legacy failure" {
						sources, err := database.ListLibrarySourcesByLibrary(ctx, library.ID)
						if err != nil || len(sources) != 1 {
							t.Fatalf("source fixture: %#v, %v", sources, err)
						}
						source := sources[0]
						if _, err := database.UpdateLibrarySource(ctx, source.ID, storage.CreateLibrarySourceParams{
							LibraryID: library.ID, Name: source.Name, Kind: source.Kind, Locator: source.Locator, Enabled: false,
						}); err != nil {
							t.Fatal(err)
						}
						evidence = performJSONRequest(t, handler.Routes(), http.MethodGet,
							"/api/v1/libraries/"+library.ID+"/metadata/scenes/"+scene.ID+"/match-evidence", nil, http.StatusOK)
						fingerprint = evidence["processing"].(map[string]any)["fingerprint"].(map[string]any)
						if fingerprint["message"] != "No detailed failure reason was recorded. The source video is currently unavailable. Restore access to the file and rescan its location before retrying." {
							t.Fatalf("legacy failure confused current availability with historic cause: %#v", fingerprint)
						}
					}
					return
				}
				if len(refreshes) > 1 {
					t.Fatalf("duplicate metadata refreshes: %d", len(refreshes))
				}
				if finished.Status == storage.JobSucceeded && len(refreshes) == 1 && refreshes[0].Status == storage.JobSucceeded {
					var request struct {
						ProviderID string `json:"providerId"`
						EntityID   string `json:"entityId"`
					}
					if err := json.Unmarshal(refreshes[0].RequestJSON, &request); err != nil {
						t.Fatal(err)
					}
					if request.ProviderID != provider.ID || request.EntityID != scene.ID {
						t.Fatalf("wrong metadata refresh: %#v", request)
					}
					if initial == "ready" {
						again := performJSONRequest(t, handler.Routes(), http.MethodPost,
							"/api/v1/libraries/"+library.ID+"/metadata/scenes/"+scene.ID+"/fingerprint", nil, http.StatusAccepted)
						secondID := again["job"].(map[string]any)["id"].(string)
						for retryDeadline := time.Now().Add(2 * time.Second); time.Now().Before(retryDeadline); {
							second, err := database.GetJob(ctx, library.ID, secondID)
							if err != nil {
								t.Fatal(err)
							}
							all, err := database.ListJobs(ctx, storage.ListJobsParams{LibraryID: library.ID, Type: storage.JobTypeMetadataProvider, Limit: 20})
							if err != nil {
								t.Fatal(err)
							}
							if second.Status == storage.JobSucceeded && len(all) == 2 && all[0].Status == storage.JobSucceeded {
								return
							}
							time.Sleep(5 * time.Millisecond)
						}
						t.Fatal("second forced fingerprint did not refresh metadata again")
					}
					return
				}
				time.Sleep(5 * time.Millisecond)
			}
			t.Fatal("successful forced fingerprint did not queue metadata refresh")
		})
	}
}

type metadataRunServiceStub struct {
	providerID, entityID, actor string
	options                     metadataservice.RunOptions
}

// matchReviewStub serves one fixed candidate image or error.
type matchReviewStub struct {
	httpapi.MatchReviewService
	providerID, candidateID string
	image                   metadataservice.MatchCandidateImage
	err                     error
}

func (review *matchReviewStub) CandidateImage(_ context.Context, providerID, candidateID string) (metadataservice.MatchCandidateImage, error) {
	review.providerID, review.candidateID = providerID, candidateID
	return review.image, review.err
}

type metadataSetupServiceStub struct {
	request    metadataservice.ProviderSetupRequest
	credential string
}

func (service *metadataSetupServiceStub) TestCredential(_ context.Context, request metadataservice.ProviderSetupRequest) error {
	service.request = request
	return nil
}

func (service *metadataSetupServiceStub) Create(_ context.Context, libraryID string,
	request metadataservice.ProviderSetupRequest, _ string) (storage.MetadataProvider, error) {
	service.request = request
	return storage.MetadataProvider{ID: "00000000-0000-4000-8000-000000000099", LibraryID: libraryID,
		Key: string(request.Preset), Name: "StashDB", Version: "stash-box-v1", Adapter: storage.MetadataProviderAdapterPlugin,
		PluginID:       storage.MetadataStashBoxPluginID,
		ContentProfile: storage.MetadataContentProfileAdult, Endpoint: "https://stashdb.org/graphql",
		AllowedFields: []string{"name"}, ImageHosts: []string{}, Enabled: true, OutboundEnabled: true,
		SecretReference: "stored:00000000-0000-4000-8000-000000000099", Timeout: 5 * time.Second,
		MaxResultBytes: 65536, RequestBudget: 25, RefreshIntervalHours: 24,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}, nil
}

func (service *metadataSetupServiceStub) RevealCredential(_ context.Context, _ storage.MetadataProvider) (string, error) {
	return service.credential, nil
}

// PluginStatus reports no readiness, so plugin-backed providers answer as
// not installed.
func (service *metadataSetupServiceStub) PluginStatus(context.Context,
	storage.MetadataProvider) (*extensions.MetadataProviderPlugin, error) {
	return nil, nil
}

func TestMetadataProviderCredentialRevealIsExplicitAdminOnlyAndNeverCached(t *testing.T) {
	database, library, _ := createHTTPCatalogFixture(t)
	provider, err := database.CreateMetadataProvider(context.Background(), storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "stashdb", Name: "StashDB", Version: "stash-box-v1",
		AllowedFields: []string{"name"},
	})
	if err != nil {
		t.Fatalf("create metadata provider: %v", err)
	}
	service := &metadataSetupServiceStub{credential: "saved-provider-key"}
	admin := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Identity: identityResolverStub{principal: httpapi.Principal{
			Kind: httpapi.PrincipalOIDCUser, Subject: "metadata-admin", Roles: []string{"admin"},
		}},
		Audit:         database,
		Metadata:      database,
		MetadataSetup: service,
		Entities:      database,
	})
	request := httptest.NewRequest(http.MethodPost,
		"/api/v1/libraries/"+library.ID+"/metadata/providers/"+provider.ID+"/credential/reveal", nil)
	response := httptest.NewRecorder()
	admin.Routes().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("reveal credential status = %d, body = %s", response.Code, response.Body.String())
	}
	if response.Header().Get("Cache-Control") != "no-store" || response.Header().Get("Pragma") != "no-cache" {
		t.Fatalf("credential reveal was cacheable: %#v", response.Header())
	}
	var revealed map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &revealed); err != nil || revealed["apiKey"] != "saved-provider-key" {
		t.Fatalf("credential reveal response = %#v, error = %v", revealed, err)
	}

	reader := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Identity: identityResolverStub{principal: httpapi.Principal{
			Kind: httpapi.PrincipalOIDCUser, Subject: "metadata-reader", Roles: []string{"user"},
		}},
		Metadata:      database,
		MetadataSetup: service,
		Entities:      database,
	})
	performJSONRequest(t, reader.Routes(), http.MethodPost,
		"/api/v1/libraries/"+library.ID+"/metadata/providers/"+provider.ID+"/credential/reveal",
		nil, http.StatusForbidden)
}

func TestMetadataProviderSimpleSetupKeepsAPIKeyWriteOnly(t *testing.T) {
	database, library, _ := createHTTPCatalogFixture(t)
	service := &metadataSetupServiceStub{}
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Identity: identityResolverStub{principal: httpapi.Principal{
			Kind: httpapi.PrincipalOIDCUser, Subject: "metadata-admin", Roles: []string{"admin"},
		}},
		Audit:         database,
		Metadata:      database,
		MetadataSetup: service,
		Entities:      database,
	})
	body := map[string]any{"provider": "stashdb", "apiKey": "private-provider-key", "endpoint": "", "acceptTerms": false}
	verified := performJSONRequest(t, handler.Routes(), http.MethodPost,
		"/api/v1/libraries/"+library.ID+"/metadata/providers/setup/test", body, http.StatusOK)
	if verified["valid"] != true || service.request.APIKey != "private-provider-key" {
		t.Fatalf("credential test did not cross the write-only boundary: %#v", verified)
	}
	created := performJSONRequest(t, handler.Routes(), http.MethodPost,
		"/api/v1/libraries/"+library.ID+"/metadata/providers/setup", body, http.StatusCreated)
	if created["secretConfigured"] != true || created["apiKey"] != nil || created["secretReference"] != nil {
		t.Fatalf("provider setup exposed its credential: %#v", created)
	}
	imageHosts, ok := created["imageHosts"].([]any)
	if !ok || len(imageHosts) != 0 {
		t.Fatalf("provider setup must return an empty image-host array, got %#v", created["imageHosts"])
	}
}

func (service *metadataRunServiceStub) Run(_ context.Context, providerID, entityID, actor string) (metadataservice.RunResult, error) {
	service.providerID, service.entityID, service.actor = providerID, entityID, actor
	return metadataservice.RunResult{ProviderID: providerID, EntityID: entityID, ClaimCount: 1,
		Attempts: 1, ImportedImageCount: 2, CompletedAt: time.Date(2026, 8, 10, 12, 0, 0, 0, time.UTC)}, nil
}

func (service *metadataRunServiceStub) RunWithIDOptions(ctx context.Context, providerID, entityID, actor, _ string,
	options metadataservice.RunOptions) (metadataservice.RunResult, error) {
	service.options = options
	return service.Run(ctx, providerID, entityID, actor)
}

// ProviderPluginReady reports every provider ready, as one without a plugin is.
func (*metadataRunServiceStub) ProviderPluginReady(context.Context, string, string) (bool, error) {
	return true, nil
}

func TestMetadataMatchCandidateImageStaysBehindTheAuthenticatedServer(t *testing.T) {
	database, library, _ := createHTTPCatalogFixture(t)
	provider, err := database.CreateMetadataProvider(context.Background(), storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "stashdb", Name: "StashDB", Version: "stash-box-v1",
		AllowedFields: []string{"name"},
	})
	if err != nil {
		t.Fatal(err)
	}
	review := &matchReviewStub{image: metadataservice.MatchCandidateImage{
		ContentType: "image/png", Data: []byte("provider-image"),
	}}
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Identity: identityResolverStub{principal: httpapi.Principal{
			Kind: httpapi.PrincipalOIDCUser, Subject: "metadata-admin", Roles: []string{"admin"},
		}},
		Audit:       database,
		Metadata:    database,
		MatchReview: review,
		Entities:    database,
	})
	request := httptest.NewRequest(http.MethodGet, "/api/v1/libraries/"+library.ID+"/metadata/providers/"+
		provider.ID+"/matches/00000000-0000-4000-8000-000000000098/image", nil)
	response := httptest.NewRecorder()
	handler.Routes().ServeHTTP(response, request)
	if response.Code != http.StatusOK || response.Header().Get("Content-Type") != "image/png" ||
		response.Header().Get("Cache-Control") != "private, max-age=300" || response.Body.String() != "provider-image" {
		t.Fatalf("candidate image response = %d %#v %q", response.Code, response.Header(), response.Body.String())
	}
}

func TestMetadataMatchCandidateImageReturnsNotFoundForAMissingCandidate(t *testing.T) {
	database, library, _ := createHTTPCatalogFixture(t)
	provider, err := database.CreateMetadataProvider(context.Background(), storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "stashdb", Name: "StashDB", Version: "stash-box-v1",
		AllowedFields: []string{"name"},
	})
	if err != nil {
		t.Fatal(err)
	}
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Identity: identityResolverStub{principal: httpapi.Principal{
			Kind: httpapi.PrincipalOIDCUser, Subject: "metadata-admin", Roles: []string{"admin"},
		}},
		Audit:       database,
		Metadata:    database,
		MatchReview: &matchReviewStub{err: metadataservice.ErrMatchCandidateNotFound},
		Entities:    database,
	})
	performJSONRequest(t, handler.Routes(), http.MethodGet, "/api/v1/libraries/"+library.ID+"/metadata/providers/"+
		provider.ID+"/matches/missing/image", nil, http.StatusNotFound)
}

func TestMetadataProviderResolutionAndOverridePublicSeam(t *testing.T) {
	database, library, scene := createHTTPCatalogFixture(t)
	entity, err := database.CreateCatalogEntity(context.Background(), storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Metadata performer",
	})
	if err != nil {
		t.Fatalf("create metadata API identity: %v", err)
	}
	runService := &metadataRunServiceStub{}
	jobs, err := jobservice.New(database)
	if err != nil {
		t.Fatalf("create metadata job service: %v", err)
	}
	jobs.SetMetadataProviderRunner(runService)
	t.Cleanup(func() { _ = jobs.Close() })
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Identity: identityResolverStub{principal: httpapi.Principal{
			Kind: httpapi.PrincipalOIDCUser, Subject: "metadata-admin", Roles: []string{"admin"},
		}},
		Audit:            database,
		Entities:         database,
		Scenes:           database,
		Metadata:         database,
		MatchReview:      metadataservice.NewMatchReview(database, metadataservice.New(database, metadataservice.Config{})),
		Jobs:             jobs,
		JobRecords:       database,
		LibraryRefreshes: metadataservice.NewLibraryRefreshes(database),
	})
	routes := handler.Routes()
	performJSONRequest(t, routes, http.MethodPost,
		"/api/v1/libraries/"+library.ID+"/metadata/providers", map[string]any{
			"key": "invalid-secret", "name": "Invalid secret", "version": "1",
			"endpoint": "https://metadata.invalid/claims", "secretReference": "DATABASE_PASSWORD",
			"allowedFields": []string{"external_alias", "name", "performer_image_set"},
			"imageHosts":    []string{"images.metadata.invalid"},
		}, http.StatusBadRequest)

	provider := performJSONRequest(t, routes, http.MethodPost,
		"/api/v1/libraries/"+library.ID+"/metadata/providers", map[string]any{
			"key": "fixture", "name": "Fixture provider", "version": "1",
			"adapter": "stash_box", "contentProfile": "adult", "requestBudget": 25,
			"endpoint": "https://metadata.invalid/claims", "secretReference": "VELVET_METADATA_FIXTURE_TOKEN",
			"allowedFields": []string{"external_alias", "name", "performer_image_set"},
			"imageHosts":    []string{"images.metadata.invalid"},
		}, http.StatusCreated)
	providerID := provider["id"].(string)
	// stash_box is accepted as the alias of its replacement plugin.
	if provider["outboundEnabled"] != false || provider["secretConfigured"] != true ||
		provider["adapter"] != "plugin" || provider["pluginId"] != storage.MetadataStashBoxPluginID ||
		provider["contentProfile"] != "adult" {
		t.Fatalf("provider API did not preserve private defaults or redact secret reference: %#v", provider)
	}
	readOnly := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Identity: identityResolverStub{principal: httpapi.Principal{
			Kind: httpapi.PrincipalOIDCUser, Subject: "metadata-reader", Roles: []string{"user"},
		}},
		Metadata: database,
		Entities: database,
	})
	performJSONRequest(t, readOnly.Routes(), http.MethodGet,
		"/api/v1/libraries/"+library.ID+"/metadata/providers", nil, http.StatusForbidden)
	provider = performJSONRequest(t, routes, http.MethodPatch,
		"/api/v1/libraries/"+library.ID+"/metadata/providers/"+providerID+"/policy",
		map[string]any{"outboundEnabled": true, "includeDrafts": false, "includeFingerprints": false,
			"autoGalleryPull": true, "contentProfile": "adult"}, http.StatusOK)
	if provider["outboundEnabled"] != true || provider["autoGalleryPull"] != true {
		t.Fatalf("explicit outbound policy update did not round-trip: %#v", provider)
	}
	refresh := performJSONRequest(t, routes, http.MethodPost,
		"/api/v1/libraries/"+library.ID+"/metadata/refreshes",
		map[string]any{"scope": "performer_galleries"}, http.StatusAccepted)
	if refresh["scope"] != "performer_galleries" || refresh["providerCount"] != float64(1) {
		t.Fatalf("manual metadata refresh did not return its queued scope: %#v", refresh)
	}
	storedProvider, err := database.GetMetadataProvider(context.Background(), providerID)
	if err != nil {
		t.Fatalf("load metadata API provider fixture: %v", err)
	}
	emptyComparison := performJSONRequest(t, routes, http.MethodGet,
		"/api/v1/libraries/"+library.ID+"/entities/"+entity.ID+"/metadata?field=name", nil, http.StatusOK)
	if emptyComparison["resolution"] != nil || len(emptyComparison["claims"].([]any)) != 0 {
		t.Fatalf("empty metadata evidence should be a stable comparison state: %#v", emptyComparison)
	}
	if _, err := database.AccumulateMetadataClaims(context.Background(), storedProvider.ID, entity.ID,
		[]storage.ProviderMetadataClaim{{Field: "name", ValueJSON: json.RawMessage(`"Provider name"`),
			EvidenceJSON: json.RawMessage(`{"externalId":"42"}`), Confidence: 0.9, Authority: 20,
			ObservedAt: time.Date(2026, 8, 10, 12, 0, 0, 0, time.UTC)}}); err != nil {
		t.Fatalf("seed metadata API claim: %v", err)
	}
	comparison := performJSONRequest(t, routes, http.MethodGet,
		"/api/v1/libraries/"+library.ID+"/entities/"+entity.ID+"/metadata?field=name", nil, http.StatusOK)
	if comparison["resolution"].(map[string]any)["source"] != storage.MetadataResolutionClaim ||
		len(comparison["claims"].([]any)) != 1 {
		t.Fatalf("claim comparison did not explain provider resolution: %#v", comparison)
	}
	performJSONRequest(t, routes, http.MethodGet,
		"/api/v1/libraries/"+library.ID+"/entities/"+entity.ID+"/metadata", nil, http.StatusBadRequest)
	overridden := performJSONRequest(t, routes, http.MethodPut,
		"/api/v1/libraries/"+library.ID+"/entities/"+entity.ID+"/metadata/override/name",
		map[string]any{"value": "User name"}, http.StatusOK)
	if overridden["source"] != storage.MetadataResolutionOverride || overridden["reason"] != "active user override" {
		t.Fatalf("metadata override did not become explainable winner: %#v", overridden)
	}
	cleared := performJSONRequest(t, routes, http.MethodDelete,
		"/api/v1/libraries/"+library.ID+"/entities/"+entity.ID+"/metadata/override/name", nil, http.StatusOK)
	if cleared["source"] != storage.MetadataResolutionClaim {
		t.Fatalf("clearing override did not restore provider winner: %#v", cleared)
	}
	// With no eligible provider claim, clearing still clears and reports no
	// resolved value.
	performJSONRequest(t, routes, http.MethodPut,
		"/api/v1/libraries/"+library.ID+"/entities/"+entity.ID+"/metadata/override/overview",
		map[string]any{"value": "User overview"}, http.StatusOK)
	performJSONRequest(t, routes, http.MethodDelete,
		"/api/v1/libraries/"+library.ID+"/entities/"+entity.ID+"/metadata/override/overview", nil, http.StatusNoContent)
	unresolved := performJSONRequest(t, routes, http.MethodGet,
		"/api/v1/libraries/"+library.ID+"/entities/"+entity.ID+"/metadata?field=overview", nil, http.StatusOK)
	if unresolved["resolution"] != nil {
		t.Fatalf("a cleared override with no provider claim still resolved: %#v", unresolved)
	}
	performJSONRequest(t, routes, http.MethodDelete,
		"/api/v1/libraries/"+library.ID+"/entities/"+entity.ID+"/metadata/override/overview", nil, http.StatusNotFound)
	runResult := performJSONRequest(t, routes, http.MethodPost,
		"/api/v1/libraries/"+library.ID+"/metadata/providers/"+providerID+"/runs",
		map[string]any{"entityId": entity.ID, "idempotencyKey": "metadata-run-1", "searchQuery": "Claire"}, http.StatusAccepted)
	jobID := runResult["id"].(string)
	var completed storage.Job
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		completed, err = database.GetJob(context.Background(), library.ID, jobID)
		if err == nil && completed.Status == storage.JobSucceeded {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	var providerResult metadataservice.RunResult
	if err := json.Unmarshal(completed.ResultJSON, &providerResult); err != nil {
		t.Fatalf("decode metadata job result: %v", err)
	}
	if runService.providerID != providerID || runService.entityID != entity.ID || runService.actor != "metadata-admin" ||
		runService.options.SearchQuery != "Claire" || providerResult.ImportedImageCount != 2 ||
		completed.Status != storage.JobSucceeded {
		t.Fatalf("explicit provider run lost actor or target: %#v", runService)
	}
	pull := performJSONRequest(t, routes, http.MethodPost,
		"/api/v1/libraries/"+library.ID+"/metadata/providers/"+providerID+"/runs",
		map[string]any{"entityId": entity.ID, "idempotencyKey": "gallery-pull-1", "pullGalleries": true}, http.StatusAccepted)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		completed, err = database.GetJob(context.Background(), library.ID, pull["id"].(string))
		if err == nil && completed.Status == storage.JobSucceeded {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if completed.Status != storage.JobSucceeded || !runService.options.PullGalleries || runService.options.SearchQuery != "" {
		t.Fatalf("gallery pull option did not reach the durable worker: %#v, %#v", completed, runService.options)
	}
	performJSONRequest(t, routes, http.MethodPost,
		"/api/v1/libraries/"+library.ID+"/metadata/providers/"+providerID+"/runs",
		map[string]any{"entityId": entity.ID, "idempotencyKey": "invalid-gallery-pull", "pullGalleries": true, "searchQuery": "Claire"}, http.StatusBadRequest)
	jobs.SetBackgroundAdmission(func(context.Context) string { return "Background capacity is reserved for playback." }, 5*time.Millisecond)
	jobs.SetResourceReadings([]string{"cpu stall time: unavailable"})
	bulk := performJSONRequest(t, routes, http.MethodPost,
		"/api/v1/libraries/"+library.ID+"/metadata/providers/"+providerID+"/runs",
		map[string]any{"entityId": entity.ID, "idempotencyKey": "metadata-bulk-1", "background": true}, http.StatusAccepted)
	bulkID := bulk["id"].(string)
	deadline = time.Now().Add(time.Second)
	for jobs.DeferralReason(bulkID) == "" && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	bulkStatus := performJSONRequest(t, routes, http.MethodGet, "/api/v1/libraries/"+library.ID+"/jobs/"+bulkID, nil, http.StatusOK)
	if bulkStatus["status"] != "queued" || bulkStatus["deferralReason"] == nil || len(bulkStatus["resourceReadings"].([]any)) != 1 {
		t.Fatalf("bulk lost background diagnostics: %v", bulkStatus)
	}
	reader := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Jobs:       jobs,
		JobRecords: database,
		Identity:   identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "catalog-user", Roles: []string{"user"}}},
	})
	readerRoutes := reader.Routes()
	readerStatus := performJSONRequest(t, readerRoutes, http.MethodGet, "/api/v1/libraries/"+library.ID+"/jobs/"+bulkID, nil, http.StatusOK)
	if readerStatus["resourceReadings"] != nil || readerStatus["deferralReason"] != nil {
		t.Fatal("catalog reader received administrator resource diagnostics")
	}
	readerList := performJSONRequest(t, readerRoutes, http.MethodGet, "/api/v1/libraries/"+library.ID+"/jobs", nil, http.StatusOK)
	for _, item := range readerList["items"].([]any) {
		if item.(map[string]any)["resourceReadings"] != nil {
			t.Fatal("job list exposed administrator resource diagnostics")
		}
	}
	bulkJob, err := database.GetJob(context.Background(), library.ID, bulkID)
	if err != nil || !strings.Contains(string(bulkJob.RequestJSON), `"actor":"metadata-admin"`) {
		t.Fatalf("bulk lost audit actor: %v", err)
	}
	performJSONRequest(t, routes, http.MethodPost, "/api/v1/libraries/"+library.ID+"/metadata/providers/"+providerID+"/runs",
		map[string]any{"entityId": entity.ID, "idempotencyKey": "invalid-bulk", "background": true, "searchQuery": "example"}, http.StatusBadRequest)
	events := performJSONRequest(t, routes, http.MethodGet,
		"/api/v1/libraries/"+library.ID+"/metadata/providers/"+providerID+"/events", nil, http.StatusOK)
	if len(events["items"].([]any)) < 2 {
		t.Fatalf("provider policy and execution were not operator-visible: %#v", events)
	}
	// Entity history must remain available even when other entities have filled
	// the provider's bounded audit window.
	for index := 0; index < 105; index++ {
		entityID := "other-entity"
		if index == 0 {
			entityID = entity.ID
		}
		if err := database.RecordMetadataProviderEvent(context.Background(), storage.MetadataProviderEvent{
			ProviderID: providerID, LibraryID: library.ID, EntityID: entityID,
			Action: storage.MetadataProviderRunFailed, Actor: "metadata-admin",
			DetailJSON: json.RawMessage(`{"code":"invalid_result"}`),
			OccurredAt: time.Now().UTC().Add(time.Duration(index) * time.Second),
		}); err != nil {
			t.Fatal(err)
		}
	}
	filtered := performJSONRequest(t, routes, http.MethodGet,
		"/api/v1/libraries/"+library.ID+"/metadata/providers/"+providerID+"/events?entityId="+entity.ID, nil, http.StatusOK)
	items := filtered["items"].([]any)
	if len(items) == 0 || items[0].(map[string]any)["action"] != storage.MetadataProviderRunFailed {
		t.Fatalf("entity refresh failure was lost behind unrelated events: %#v", filtered)
	}
	for _, item := range items {
		if item.(map[string]any)["entityId"] != entity.ID {
			t.Fatalf("entity history included a different subject: %#v", item)
		}
	}
	candidates, err := database.UpsertMetadataMatchCandidates(context.Background(), providerID, entity.ID, "performer",
		[]storage.MetadataMatchCandidateInput{{ExternalID: "remote-performer", DisplayName: "Candidate performer",
			EvidenceJSON: json.RawMessage(`{"nameExact":true,"images":[{"id":"portrait","url":"https://images.example/private.jpg","width":800,"height":1200}]}`)}}, time.Now().UTC())
	if err != nil || len(candidates) != 1 {
		t.Fatalf("seed metadata match candidate: %#v, %v", candidates, err)
	}
	matchPath := "/api/v1/libraries/" + library.ID + "/metadata/providers/" + providerID + "/matches"
	listedMatches := performJSONRequest(t, routes, http.MethodGet, matchPath+"?entityId="+entity.ID, nil, http.StatusOK)
	if len(listedMatches["items"].([]any)) != 1 {
		t.Fatalf("match candidate did not round-trip: %#v", listedMatches)
	}
	listedEvidence := listedMatches["items"].([]any)[0].(map[string]any)["evidence"].(map[string]any)
	listedImage := listedEvidence["images"].([]any)[0].(map[string]any)
	if listedImage["url"] != nil || listedImage["id"] != "portrait" {
		t.Fatalf("candidate response exposed its provider image URL or lost its proxy marker: %#v", listedImage)
	}
	reviewedMatch := performJSONRequest(t, routes, http.MethodPost,
		matchPath+"/"+candidates[0].ID+"/review", map[string]any{"decision": "matched"}, http.StatusOK)
	if reviewedMatch["status"] != "matched" || reviewedMatch["externalId"] != "remote-performer" {
		t.Fatalf("manual match decision did not round-trip: %#v", reviewedMatch)
	}
	reviewedImage := reviewedMatch["evidence"].(map[string]any)["images"].([]any)[0].(map[string]any)
	if reviewedImage["url"] != nil {
		t.Fatalf("review response exposed its provider image URL: %#v", reviewedImage)
	}
	if err := jobs.Recover(context.Background()); err != nil {
		t.Fatalf("start durable metadata refresh scheduler: %v", err)
	}
	matchedGraph, err := database.GetCatalogEntityGraph(context.Background(), entity.ID)
	if err != nil || len(matchedGraph.Aliases) != 1 || matchedGraph.Aliases[0].ExternalID != "remote-performer" {
		t.Fatalf("manual public match did not attach the provider alias: %#v, %v", matchedGraph.Aliases, err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		metadataJobs, listErr := database.ListJobs(context.Background(), storage.ListJobsParams{
			LibraryID: library.ID, Type: storage.JobTypeMetadataProvider, Limit: 100,
		})
		if listErr == nil && len(metadataJobs) == 4 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	metadataJobs, err := database.ListJobs(context.Background(), storage.ListJobsParams{
		LibraryID: library.ID, Type: storage.JobTypeMetadataProvider, Limit: 100,
	})
	if err != nil || len(metadataJobs) != 4 {
		t.Fatalf("matched performer did not schedule exactly one initial refresh: %#v, %v", metadataJobs, err)
	}
	performJSONRequest(t, routes, http.MethodPost, matchPath+"/"+candidates[0].ID+"/review",
		map[string]any{"decision": "matched"}, http.StatusOK)
	metadataJobs, err = database.ListJobs(context.Background(), storage.ListJobsParams{
		LibraryID: library.ID, Type: storage.JobTypeMetadataProvider, Limit: 100,
	})
	if err != nil || len(metadataJobs) != 4 {
		t.Fatalf("repeated match review duplicated initial refresh: %#v, %v", metadataJobs, err)
	}
	markerProvider := performJSONRequest(t, routes, http.MethodPost,
		"/api/v1/libraries/"+library.ID+"/metadata/providers", map[string]any{
			"key": "timestamp-trade", "name": "timestamp.trade", "version": "1", "adapter": "marker_feed",
			"contentProfile": "adult", "requestBudget": 25, "endpoint": "https://metadata.invalid/markers",
			"secretReference": "", "allowedFields": []string{"marker_set"},
		}, http.StatusCreated)
	markerProviderID := markerProvider["id"].(string)
	performJSONRequest(t, routes, http.MethodPatch,
		"/api/v1/libraries/"+library.ID+"/metadata/providers/"+markerProviderID+"/policy",
		map[string]any{"outboundEnabled": true, "includeDrafts": false, "includeFingerprints": false,
			"autoGalleryPull": false, "contentProfile": "adult"}, http.StatusOK)
	if err := database.AccumulateSceneMetadataClaims(context.Background(), markerProviderID, scene.ID,
		[]storage.ProviderMetadataClaim{{Field: "marker_set", ValueJSON: json.RawMessage(`{"namespace":"timestamp-trade","sceneExternalId":"remote","cursor":"next","policy":"review","markers":[{"externalId":"m-1","title":"Chapter","startMs":1000,"endMs":2000}]}`),
			EvidenceJSON: json.RawMessage(`{"pullOnly":true}`), Confidence: 1, Authority: 50, ObservedAt: time.Now().UTC()}}); err != nil {
		t.Fatalf("seed marker review evidence: %v", err)
	}
	markerPath := "/api/v1/libraries/" + library.ID + "/metadata/providers/" + markerProviderID + "/scenes/" + scene.ID + "/markers"
	pendingMarkers := performJSONRequest(t, routes, http.MethodGet, markerPath+"?status=pending", nil, http.StatusOK)
	if len(pendingMarkers["items"].([]any)) != 1 {
		t.Fatalf("pending marker evidence did not round-trip: %#v", pendingMarkers)
	}
	reviewedMarkers := performJSONRequest(t, routes, http.MethodPost, markerPath+"/review",
		map[string]any{"policy": "fill", "externalIds": []string{"m-1"}}, http.StatusOK)
	reviewed := reviewedMarkers["items"].([]any)[0].(map[string]any)
	if reviewed["status"] != "applied" || reviewed["markerId"] == nil {
		t.Fatalf("reviewed marker did not apply through the versioned seam: %#v", reviewedMarkers)
	}
}

func TestMetadataMatchCandidateListIsNeverCached(t *testing.T) {
	database, library, entity := createHTTPCatalogFixture(t)
	provider, err := database.CreateMetadataProvider(context.Background(), storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "stashdb", Name: "StashDB", Version: "stash-box-v1",
		AllowedFields: []string{"name"},
	})
	if err != nil {
		t.Fatal(err)
	}
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Identity: identityResolverStub{principal: httpapi.Principal{
			Kind: httpapi.PrincipalOIDCUser, Subject: "metadata-admin", Roles: []string{"admin"},
		}},
		Audit:       database,
		Metadata:    database,
		Entities:    database,
		MatchReview: metadataservice.NewMatchReview(database, metadataservice.New(database, metadataservice.Config{})),
	})
	request := httptest.NewRequest(http.MethodGet, "/api/v1/libraries/"+library.ID+"/metadata/providers/"+
		provider.ID+"/matches?entityId="+entity.ID, nil)
	response := httptest.NewRecorder()
	handler.Routes().ServeHTTP(response, request)
	if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("candidate list was cacheable: status=%d headers=%#v", response.Code, response.Header())
	}
}

func TestForceStudioMetadataRefreshQueuesTheStudioAndItsScenesOncePerHour(t *testing.T) {
	database, library, scene := createHTTPCatalogFixture(t)
	ctx := context.Background()
	studio, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityStudio, Name: "Studio",
	})
	if err != nil {
		t.Fatalf("create studio: %v", err)
	}
	if err := database.SetSceneCatalogEntities(ctx, scene.ID, storage.CatalogEntityStudio, []string{studio.ID}); err != nil {
		t.Fatalf("link studio scene: %v", err)
	}
	for _, key := range []string{"stashdb", "theporndb"} {
		provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
			LibraryID: library.ID, Key: key, Name: key, Version: "1",
			Adapter: storage.MetadataProviderAdapterStashBox, ContentProfile: storage.MetadataContentProfileAdult,
			Endpoint: "https://metadata.example/graphql", AllowedFields: []string{"external_alias"},
		})
		if err != nil {
			t.Fatalf("create %s provider: %v", key, err)
		}
		if _, err := database.UpdateMetadataProviderPolicy(ctx, provider.ID, storage.UpdateMetadataProviderPolicyParams{
			OutboundEnabled: true, RefreshIntervalHours: 24, ContentProfile: storage.MetadataContentProfileAdult,
		}, "operator"); err != nil {
			t.Fatalf("enable %s provider: %v", key, err)
		}
	}
	service, err := jobservice.New(database)
	if err != nil {
		t.Fatalf("create job service: %v", err)
	}
	t.Cleanup(func() { _ = service.Close() })
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Identity: identityResolverStub{principal: httpapi.Principal{
			Kind: httpapi.PrincipalOIDCUser, Subject: "metadata-admin", Roles: []string{"admin"},
		}},
		Audit:           database,
		Metadata:        database,
		StudioRefreshes: metadataservice.NewStudioRefreshes(database, service),
		Jobs:            service,
		JobRecords:      database,
		Entities:        database,
	})
	path := "/api/v1/libraries/" + library.ID + "/studios/" + studio.ID + "/metadata/refreshes"
	first := performJSONRequest(t, handler.Routes(), http.MethodPost, path, nil, http.StatusAccepted)
	if first["providerCount"] != float64(2) || first["entityCount"] != float64(2) || first["queued"] != float64(4) {
		t.Fatalf("studio refresh did not queue both providers for the studio and its scene: %#v", first)
	}
	second := performJSONRequest(t, handler.Routes(), http.MethodPost, path, nil, http.StatusAccepted)
	if second["queued"] != float64(0) {
		t.Fatalf("repeated studio refresh created more jobs: %#v", second)
	}
	jobs, err := database.ListJobs(ctx, storage.ListJobsParams{LibraryID: library.ID, Type: storage.JobTypeMetadataProvider, Limit: 10})
	if err != nil || len(jobs) != 4 {
		t.Fatalf("studio refresh jobs = %#v, %v", jobs, err)
	}
	for _, job := range jobs {
		var request struct {
			Actor      string `json:"actor"`
			Background bool   `json:"background"`
		}
		if json.Unmarshal(job.RequestJSON, &request) != nil || request.Actor != "metadata-admin" || request.Background {
			t.Fatalf("studio refresh was not an interactive operator job: %s", job.RequestJSON)
		}
	}
}

func TestHeldProviderGetsNoStudioOrDirectRefreshJobs(t *testing.T) {
	database, library, scene := createHTTPCatalogFixture(t)
	ctx := context.Background()
	studio, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityStudio, Name: "Studio",
	})
	if err != nil {
		t.Fatalf("create studio: %v", err)
	}
	if err := database.SetSceneCatalogEntities(ctx, scene.ID, storage.CatalogEntityStudio, []string{studio.ID}); err != nil {
		t.Fatalf("link studio scene: %v", err)
	}
	providers := map[string]storage.MetadataProvider{}
	for _, key := range []string{"stashdb", "theporndb"} {
		provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
			LibraryID: library.ID, Key: key, Name: key, Version: "1",
			Adapter: storage.MetadataProviderAdapterStashBox, ContentProfile: storage.MetadataContentProfileAdult,
			Endpoint: "https://metadata.example/graphql", AllowedFields: []string{"external_alias"},
		})
		if err != nil {
			t.Fatalf("create %s provider: %v", key, err)
		}
		if _, err := database.UpdateMetadataProviderPolicy(ctx, provider.ID, storage.UpdateMetadataProviderPolicyParams{
			OutboundEnabled: true, RefreshIntervalHours: 24, ContentProfile: storage.MetadataContentProfileAdult,
		}, "operator"); err != nil {
			t.Fatalf("enable %s provider: %v", key, err)
		}
		providers[key] = provider
	}
	if _, err := database.ExtendMetadataProviderHold(ctx, providers["stashdb"].ID, time.Now().Add(90*time.Second)); err != nil {
		t.Fatal(err)
	}
	service, err := jobservice.New(database)
	if err != nil {
		t.Fatalf("create job service: %v", err)
	}
	t.Cleanup(func() { _ = service.Close() })
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Identity: identityResolverStub{principal: httpapi.Principal{
			Kind: httpapi.PrincipalOIDCUser, Subject: "metadata-admin", Roles: []string{"admin"},
		}},
		Audit:           database,
		Metadata:        database,
		StudioRefreshes: metadataservice.NewStudioRefreshes(database, service),
		Jobs:            service,
		JobRecords:      database,
		Entities:        database,
		Scenes:          database,
	})
	refresh := performJSONRequest(t, handler.Routes(), http.MethodPost,
		"/api/v1/libraries/"+library.ID+"/studios/"+studio.ID+"/metadata/refreshes", nil, http.StatusAccepted)
	if refresh["queued"] != float64(2) {
		t.Fatalf("only the unheld provider is queued: %#v", refresh)
	}
	jobs, err := database.ListJobs(ctx, storage.ListJobsParams{LibraryID: library.ID, Type: storage.JobTypeMetadataProvider, Limit: 10})
	if err != nil || len(jobs) != 2 {
		t.Fatalf("studio refresh jobs = %#v, %v", jobs, err)
	}
	for _, job := range jobs {
		if strings.Contains(string(job.RequestJSON), providers["stashdb"].ID) {
			t.Fatalf("a held provider was queued: %s", job.RequestJSON)
		}
	}
	body, _ := json.Marshal(map[string]any{"entityId": scene.ID, "idempotencyKey": "held-direct"})
	request := httptest.NewRequest(http.MethodPost, "/api/v1/libraries/"+library.ID+"/metadata/providers/"+
		providers["stashdb"].ID+"/runs", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler.Routes().ServeHTTP(response, request)
	retryAfter, _ := strconv.Atoi(response.Header().Get("Retry-After"))
	if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), "metadata_provider_held") ||
		retryAfter < 80 || retryAfter > 91 {
		t.Fatalf("a held provider run = %d %q Retry-After %q", response.Code, response.Body.String(), response.Header().Get("Retry-After"))
	}
}

type pluginStatusSetupStub struct {
	metadataSetupServiceStub
	states map[string]extensions.MetadataProviderPlugin
}

func (service *pluginStatusSetupStub) PluginStatus(_ context.Context,
	provider storage.MetadataProvider) (*extensions.MetadataProviderPlugin, error) {
	if provider.Adapter != storage.MetadataProviderAdapterPlugin {
		return nil, nil
	}
	status, ok := service.states[provider.PluginID]
	if !ok {
		status = extensions.MetadataProviderPlugin{ID: provider.PluginID, State: extensions.MetadataPluginNotInstalled}
	}
	return &status, nil
}

func TestPluginBackedMetadataProviderReportsWhetherItNeedsItsPlugin(t *testing.T) {
	database, library, _ := createHTTPCatalogFixture(t)
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Identity: identityResolverStub{principal: httpapi.Principal{
			Kind: httpapi.PrincipalOIDCUser, Subject: "metadata-admin", Roles: []string{"admin"},
		}},
		Audit:    database,
		Metadata: database,
		MetadataSetup: &pluginStatusSetupStub{states: map[string]extensions.MetadataProviderPlugin{
			"app.velvetproject.metadata.ready": {ID: "app.velvetproject.metadata.ready", Version: "1.0.0", State: extensions.MetadataPluginReady},
		}},
		Entities: database,
	})
	routes := handler.Routes()
	create := func(key, pluginID string, status int) map[string]any {
		return performJSONRequest(t, routes, http.MethodPost, "/api/v1/libraries/"+library.ID+"/metadata/providers",
			map[string]any{"key": key, "name": key, "version": "1", "adapter": "plugin", "pluginId": pluginID,
				"contentProfile": "adult", "endpoint": "https://provider.example", "secretReference": "",
				"allowedFields": []string{"marker_set"}, "imageHosts": []string{}, "timeoutMs": 5000, "maxRetries": 0,
				"maxResultBytes": 65536, "requestBudget": 4, "autoGalleryPull": false, "refreshIntervalHours": 24}, status)
	}
	missing := create("missing", "app.velvetproject.metadata.missing", http.StatusCreated)
	plugin, _ := missing["plugin"].(map[string]any)
	if missing["adapter"] != "plugin" || missing["pluginId"] != "app.velvetproject.metadata.missing" ||
		plugin["state"] != "not_installed" || plugin["version"] != nil {
		t.Fatalf("provider without its plugin did not report that it needs it: %#v", missing)
	}
	create("ready", "app.velvetproject.metadata.ready", http.StatusCreated)
	create("unnamed", "", http.StatusBadRequest)
	listed := performJSONRequest(t, routes, http.MethodGet, "/api/v1/libraries/"+library.ID+"/metadata/providers", nil, http.StatusOK)
	states := map[string]any{}
	for _, item := range listed["items"].([]any) {
		provider := item.(map[string]any)
		if status, ok := provider["plugin"].(map[string]any); ok {
			states[provider["key"].(string)] = status["state"].(string) + "@" + fmt.Sprint(status["version"])
		}
	}
	if states["missing"] != "not_installed@<nil>" || states["ready"] != "ready@1.0.0" {
		t.Fatalf("provider list did not report plugin readiness: %#v", states)
	}
}
