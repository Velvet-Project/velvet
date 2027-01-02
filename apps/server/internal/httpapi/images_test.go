package httpapi_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	jobservice "github.com/Velvet-Project/velvet-server/internal/jobs"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestImagesAPIHidesManagedArtworkButPreservesUserArchiveCopies(t *testing.T) {
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Images"})
	if err != nil {
		t.Fatal(err)
	}
	managed, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID, Name: "Artwork", Kind: storage.LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true, SystemManaged: true})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	digest := strings.Repeat("a", 64)
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: library.ID, SourceID: managed.ID, RelativePath: "cover.jpg", SHA256: digest, Size: 10, ModifiedAt: now, ObservedAt: now}}); err != nil {
		t.Fatal(err)
	}
	files, err := database.ListFileLocations(ctx, library.ID)
	if err != nil {
		t.Fatal(err)
	}
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		ImageGalleries: database,
		Audit:          database,
		Identity:       identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "admin", Roles: []string{"admin"}}},
	})
	routes := handler.Routes()
	base := "/api/v1/libraries/" + library.ID
	image := performJSONRequest(t, routes, http.MethodPost, base+"/images", map[string]any{"blobId": files[0].BlobID, "identityNamespace": "provider", "identityKey": "cover", "title": "Cover"}, http.StatusCreated)
	id := image["id"].(string)
	gallery := performJSONRequest(t, routes, http.MethodPost, base+"/galleries", map[string]any{"identityNamespace": "provider", "identityKey": "gallery", "name": "Artwork", "kind": "manual", "originDigest": digest, "items": []map[string]any{{"imageId": id, "position": 0}}}, http.StatusCreated)
	page := performJSONRequest(t, routes, http.MethodGet, base+"/images?limit=1", nil, http.StatusOK)
	if page["total"] != float64(0) || len(page["items"].([]any)) != 0 {
		t.Fatalf("internal artwork visible: %#v", page)
	}
	performJSONRequest(t, routes, http.MethodGet, base+"/images/"+id, nil, http.StatusOK)
	performJSONRequest(t, routes, http.MethodGet, base+"/galleries/"+gallery["id"].(string), nil, http.StatusOK)
	userSource, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID, Name: "User archive", Kind: storage.LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: library.ID, SourceID: userSource.ID, RelativePath: "photos.cbz", SHA256: strings.Repeat("b", 64), Size: 100, ModifiedAt: now, ObservedAt: now, ArchiveMembers: []storage.ObservedArchiveMember{{RelativePath: "photo.jpg", SHA256: digest, Size: 10}}}}); err != nil {
		t.Fatal(err)
	}
	for _, enabled := range []bool{true, false} {
		if _, err := database.UpdateLibrarySource(ctx, userSource.ID, storage.CreateLibrarySourceParams{LibraryID: library.ID, Name: userSource.Name, Kind: userSource.Kind, Locator: userSource.Locator, Enabled: enabled}); err != nil {
			t.Fatal(err)
		}
		page = performJSONRequest(t, routes, http.MethodGet, base+"/images?limit=1", nil, http.StatusOK)
		if page["total"] != float64(2) || len(page["items"].([]any)) != 1 || page["nextCursor"] == nil {
			t.Fatalf("user archive hidden (enabled=%t): %#v", enabled, page)
		}
		page = performJSONRequest(t, routes, http.MethodGet, base+"/images?limit=1&cursor="+page["nextCursor"].(string), nil, http.StatusOK)
		if page["total"] != float64(2) || len(page["items"].([]any)) != 1 || page["nextCursor"] != nil {
			t.Fatalf("user archive pagination: %#v", page)
		}
	}
}

func TestImageGalleryCatalogAndAuthorizedDeliveryUseVersionedPathFreePublicSeams(t *testing.T) {
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatalf("open image HTTP database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Image HTTP"})
	if err != nil {
		t.Fatalf("create image library: %v", err)
	}
	mediaRoot := t.TempDir()
	if err := os.Mkdir(filepath.Join(mediaRoot, "album"), 0o700); err != nil {
		t.Fatalf("create image folder: %v", err)
	}
	originalBytes := []byte("private-jpeg-fixture")
	if err := os.WriteFile(filepath.Join(mediaRoot, "album", "page.jpg"), originalBytes, 0o600); err != nil {
		t.Fatalf("write image fixture: %v", err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{
		LibraryID: library.ID, Name: "Private pictures", Kind: storage.LibrarySourceKindFilesystem,
		Locator: mediaRoot, Enabled: true,
	})
	if err != nil {
		t.Fatalf("create image source: %v", err)
	}
	digest := sha256.Sum256(originalBytes)
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{
		LibraryID: library.ID, SourceID: source.ID, RelativePath: "album/page.jpg", SHA256: hex.EncodeToString(digest[:]),
		Size: int64(len(originalBytes)), ModifiedAt: time.Now().UTC(), ObservedAt: time.Now().UTC(),
	}}); err != nil {
		t.Fatalf("inventory image: %v", err)
	}
	locations, _ := database.ListFileLocations(ctx, library.ID)
	generatedRoot := t.TempDir()
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		ImageGalleries:     database,
		Audit:              database,
		GeneratedAssetRoot: generatedRoot,
		Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser,
			Subject: "image-admin", Roles: []string{"admin"}}},
	})
	routes := handler.Routes()
	created := performJSONRequest(t, routes, http.MethodPost, "/api/v1/libraries/"+library.ID+"/images", map[string]any{
		"blobId": locations[0].BlobID, "identityNamespace": "manual", "identityKey": "http-page", "title": "Page",
		"capturedAt": "2026-08-11T12:00:00Z",
	}, http.StatusCreated)
	imageID := created["id"].(string)
	performer, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Gallery performer",
	})
	if err != nil {
		t.Fatalf("create gallery performer: %v", err)
	}
	if strings.Contains(strings.ToLower(responseJSON(t, created)), strings.ToLower(mediaRoot)) ||
		created["assets"].(map[string]any)["original"].(map[string]any)["status"] != "ready" {
		t.Fatalf("image response leaked source topology or omitted availability: %#v", created)
	}
	gallery := performJSONRequest(t, routes, http.MethodPost, "/api/v1/libraries/"+library.ID+"/galleries", map[string]any{
		"identityNamespace": "manual", "identityKey": "http-gallery", "name": "HTTP Gallery", "kind": "manual",
		"originDigest": strings.Repeat("a", 64), "coverImageId": imageID,
		"relationshipIds": []string{performer.ID},
		"chapters":        []map[string]any{{"index": 0, "title": "Start"}},
		"items":           []map[string]any{{"imageId": imageID, "position": 0, "chapterIndex": 0}},
	}, http.StatusCreated)
	galleryID := gallery["id"].(string)
	filtered := performJSONRequest(t, routes, http.MethodGet,
		"/api/v1/libraries/"+library.ID+"/galleries?entityId="+performer.ID, nil, http.StatusOK)
	if filtered["total"] != float64(1) || filtered["items"].([]any)[0].(map[string]any)["id"] != galleryID {
		t.Fatalf("entity gallery query did not return its attached gallery: %#v", filtered)
	}
	cleared := performJSONRequest(t, routes, http.MethodPatch, "/api/v1/libraries/"+library.ID+"/images/"+imageID, map[string]any{
		"capturedAt": nil,
	}, http.StatusOK)
	if cleared["capturedAt"] != nil {
		t.Fatalf("nullable image edit did not clear capturedAt: %#v", cleared)
	}
	performJSONRequest(t, routes, http.MethodPatch, "/api/v1/libraries/"+library.ID+"/images/bulk", map[string]any{
		"items": []map[string]any{{"id": imageID, "title": "Updated page"}},
	}, http.StatusNoContent)
	performJSONRequest(t, routes, http.MethodPatch, "/api/v1/libraries/"+library.ID+"/galleries/bulk", map[string]any{
		"items": []map[string]any{{"id": galleryID, "name": "Updated gallery"}},
	}, http.StatusNoContent)
	exported := performJSONRequest(t, routes, http.MethodGet, "/api/v1/libraries/"+library.ID+"/image-gallery-export", nil, http.StatusOK)
	if exported["version"] != float64(1) || len(exported["images"].([]any)) != 2 || len(exported["galleries"].([]any)) != 1 {
		t.Fatalf("portable public seam lost catalog identity: %#v", exported)
	}
	portable := performJSONRequest(t, routes, http.MethodGet, "/api/v1/libraries/"+library.ID+"/catalog-export", nil, http.StatusOK)
	manifest, ok := portable["manifest"].(map[string]any)
	if !ok || manifest["format"] != storage.PortableCatalogFormat || manifest["checksum"] == "" {
		t.Fatalf("portable catalog manifest is incomplete: %#v", portable)
	}
	dryRun := performJSONRequest(t, routes, http.MethodPost, "/api/v1/libraries/"+library.ID+"/catalog-import",
		map[string]any{"snapshot": portable, "dryRun": true, "sourceRemap": map[string]string{},
			"pathRemap": map[string]string{}}, http.StatusOK)
	if dryRun["applied"] != false || dryRun["imageCount"] != float64(2) || dryRun["galleryCount"] != float64(1) {
		t.Fatalf("portable catalog dry run is not explanatory: %#v", dryRun)
	}

	asset, job, _, err := database.RequestThumbnail(ctx, library.ID, locations[0].BlobID, "image-http-thumb",
		storage.ThumbnailParameters{Width: 320, Height: 180})
	if err != nil {
		t.Fatalf("request image thumbnail: %v", err)
	}
	work, err := database.ClaimGeneratedAsset(ctx, asset.ID, job.ID)
	if err != nil {
		t.Fatalf("claim image thumbnail: %v", err)
	}
	if err := database.StartGeneratedAssetAttempt(ctx, asset.ID, job.ID, "software", "software:test"); err != nil {
		t.Fatalf("start image thumbnail attempt: %v", err)
	}
	if err := os.WriteFile(filepath.Join(generatedRoot, work.StorageKey), []byte("thumbnail"), 0o600); err != nil {
		t.Fatalf("write generated image thumbnail: %v", err)
	}
	if _, err := database.CompleteGeneratedAsset(ctx, asset.ID, job.ID, work.StorageKey, strings.Repeat("b", 64), 9); err != nil {
		t.Fatalf("complete image thumbnail: %v", err)
	}

	repairService, err := jobservice.New(database)
	if err != nil {
		t.Fatalf("create missing-content repair service: %v", err)
	}
	repaired := make(chan storage.GeneratedAsset, 2)
	repairService.SetGeneratedAssetRunner(instantGeneratedAssetRunner{database: database, root: generatedRoot, completed: repaired})
	t.Cleanup(func() { _ = repairService.Close() })
	userHandler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		ImageGalleries:     database,
		GeneratedAssetRoot: generatedRoot,
		Jobs:               repairService,
		JobRecords:         database,
		Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser,
			Subject: "image-user", Roles: []string{"user"}}},
	})
	userRoutes := userHandler.Routes()
	detail := performJSONRequest(t, userRoutes, http.MethodGet, "/api/v1/libraries/"+library.ID+"/images/"+imageID, nil, http.StatusOK)
	thumbnailURL := detail["assets"].(map[string]any)["thumbnail"].(map[string]any)["url"].(string)
	for target, expected := range map[string]string{
		"/api/v1/libraries/" + library.ID + "/images/" + imageID + "/original": string(originalBytes),
		thumbnailURL: "thumbnail",
	} {
		request := httptest.NewRequest(http.MethodGet, target, nil)
		response := httptest.NewRecorder()
		userRoutes.ServeHTTP(response, request)
		if response.Code != http.StatusOK || response.Body.String() != expected || response.Header().Get("Cache-Control") == "" {
			t.Fatalf("authorized delivery failed for %s: %d %q", target, response.Code, response.Body.String())
		}
	}
	rangeRequest := httptest.NewRequest(http.MethodGet,
		"/api/v1/libraries/"+library.ID+"/images/"+imageID+"/original", nil)
	rangeRequest.Header.Set("Range", "bytes=0-6")
	rangeResponse := httptest.NewRecorder()
	userRoutes.ServeHTTP(rangeResponse, rangeRequest)
	if rangeResponse.Code != http.StatusPartialContent || rangeResponse.Body.String() != string(originalBytes[:7]) {
		t.Fatalf("regular original Range response: %d %q", rangeResponse.Code, rangeResponse.Body.String())
	}
	conditionalRequest := httptest.NewRequest(http.MethodGet, thumbnailURL, nil)
	conditionalRequest.Header.Set("If-None-Match", `"`+strings.Repeat("b", 64)+`"`)
	conditionalResponse := httptest.NewRecorder()
	userRoutes.ServeHTTP(conditionalResponse, conditionalRequest)
	if conditionalResponse.Code != http.StatusNotModified || conditionalResponse.Body.Len() != 0 {
		t.Fatalf("generated artwork conditional request was not short-circuited: %d %q",
			conditionalResponse.Code, conditionalResponse.Body.String())
	}
	if err := os.Remove(filepath.Join(generatedRoot, work.StorageKey)); err != nil {
		t.Fatalf("delete generated asset cache fixture: %v", err)
	}
	missingRequest := httptest.NewRequest(http.MethodGet, thumbnailURL, nil)
	missingResponse := httptest.NewRecorder()
	userRoutes.ServeHTTP(missingResponse, missingRequest)
	if missingResponse.Code != http.StatusNotFound || missingResponse.Header().Get("Retry-After") == "" ||
		!strings.Contains(missingResponse.Body.String(), `"code":"asset_repairing"`) {
		t.Fatalf("missing generated content did not start repair: %d %#v %q", missingResponse.Code,
			missingResponse.Header(), missingResponse.Body.String())
	}
	waitGeneratedContentRepaired(t, repaired, asset.ID, filepath.Join(generatedRoot, work.StorageKey), "first deletion")
	if err := os.Remove(filepath.Join(generatedRoot, work.StorageKey)); err != nil {
		t.Fatalf("delete generated asset cache fixture a second time: %v", err)
	}
	secondMissingRequest := httptest.NewRequest(http.MethodGet, thumbnailURL, nil)
	secondMissingResponse := httptest.NewRecorder()
	userRoutes.ServeHTTP(secondMissingResponse, secondMissingRequest)
	if secondMissingResponse.Code != http.StatusNotFound ||
		!strings.Contains(secondMissingResponse.Body.String(), `"code":"asset_repairing"`) {
		t.Fatalf("second missing-content incident did not start a new repair: %d %q",
			secondMissingResponse.Code, secondMissingResponse.Body.String())
	}
	waitGeneratedContentRepaired(t, repaired, asset.ID, filepath.Join(generatedRoot, work.StorageKey), "second deletion")
	restoredRequest := httptest.NewRequest(http.MethodGet, thumbnailURL, nil)
	restoredResponse := httptest.NewRecorder()
	userRoutes.ServeHTTP(restoredResponse, restoredRequest)
	if restoredResponse.Code != http.StatusOK || restoredResponse.Body.String() != "recreated-thumbnail" {
		t.Fatalf("second generated-content repair was not deliverable: %d %q",
			restoredResponse.Code, restoredResponse.Body.String())
	}
	if _, _, created, err := database.RegenerateThumbnail(ctx, library.ID, asset.ID, "in-flight-content-contract", false); err != nil || !created {
		t.Fatalf("queue in-flight generated-content fixture: created=%t err=%v", created, err)
	}
	inFlightRequest := httptest.NewRequest(http.MethodGet, thumbnailURL, nil)
	inFlightResponse := httptest.NewRecorder()
	userRoutes.ServeHTTP(inFlightResponse, inFlightRequest)
	if inFlightResponse.Code != http.StatusNotFound || inFlightResponse.Header().Get("Retry-After") == "" ||
		!strings.Contains(inFlightResponse.Body.String(), `"code":"asset_repairing"`) {
		t.Fatalf("in-flight generated content lost repair contract: %d %#v %q", inFlightResponse.Code,
			inFlightResponse.Header(), inFlightResponse.Body.String())
	}
	performJSONRequest(t, userRoutes, http.MethodPost, "/api/v1/libraries/"+library.ID+"/images", map[string]any{}, http.StatusForbidden)
	performJSONRequest(t, routes, http.MethodDelete, "/api/v1/libraries/"+library.ID+"/images/"+imageID, nil, http.StatusConflict)
	performJSONRequest(t, routes, http.MethodDelete, "/api/v1/libraries/"+library.ID+"/images/"+imageID+"?force=true", nil, http.StatusNoContent)
	performJSONRequest(t, routes, http.MethodDelete, "/api/v1/libraries/"+library.ID+"/galleries/"+galleryID, nil, http.StatusNoContent)
}

// waitGeneratedContentRepaired waits until the repair runner has marked the
// asset ready. The runner writes the file before it completes the asset, and
// delivery keeps answering asset_repairing until that commit.
func waitGeneratedContentRepaired(t *testing.T, repaired <-chan storage.GeneratedAsset, assetID, path, incident string) {
	t.Helper()
	select {
	case completed := <-repaired:
		if completed.ID != assetID || completed.Status != string(storage.GeneratedAssetReady) {
			t.Fatalf("repair after %s completed the wrong asset: %#v", incident, completed)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("generated content was not recreated after the %s", incident)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("repair after %s completed without its file: %v", incident, err)
	}
}

func responseJSON(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode response: %v", err)
	}
	return string(encoded)
}

// Blocks leave out images and galleries, at the scene list's bounds, and a hidden one answers like a missing one.
func TestImagesAndGalleriesLeaveOutWhatTheViewerBlocked(t *testing.T) {
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Blocks"})
	if err != nil {
		t.Fatal(err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID, Name: "Pictures",
		Kind: storage.LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	files := []storage.ObservedFile{}
	for _, name := range []string{"a", "b", "c"} {
		files = append(files, storage.ObservedFile{LibraryID: library.ID, SourceID: source.ID, RelativePath: name + ".jpg",
			SHA256: strings.Repeat(name, 64), Size: 10, ModifiedAt: now, ObservedAt: now})
	}
	if err := database.CommitObservedFiles(ctx, files); err != nil {
		t.Fatal(err)
	}
	performer, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{LibraryID: library.ID,
		Kind: storage.CatalogEntityPerformer, Name: "Harbor"})
	if err != nil {
		t.Fatal(err)
	}
	routes := httpapi.NewTestHandler(t, httpapi.Dependencies{ImageGalleries: database, Discovery: database, Audit: database,
		Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "admin", Roles: []string{"admin"}}},
	}).Routes()
	base := "/api/v1/libraries/" + library.ID
	locations, err := database.ListFileLocations(ctx, library.ID)
	if err != nil {
		t.Fatal(err)
	}
	images := []string{}
	for index, location := range locations {
		body := map[string]any{"blobId": location.BlobID, "identityNamespace": "manual", "identityKey": location.RelativePath,
			"title": "Picture " + location.RelativePath}
		if index == 0 {
			body["relationshipIds"] = []string{performer.ID}
		}
		images = append(images, performJSONRequest(t, routes, http.MethodPost, base+"/images", body, http.StatusCreated)["id"].(string))
	}
	gallery := func(name string, relationships []string, items ...string) string {
		entries := []map[string]any{}
		for position, image := range items {
			entries = append(entries, map[string]any{"imageId": image, "position": position})
		}
		return performJSONRequest(t, routes, http.MethodPost, base+"/galleries", map[string]any{"identityNamespace": "manual",
			"identityKey": name, "name": name, "kind": "manual", "originDigest": strings.Repeat("d", 64), "coverImageId": items[0],
			"items": entries, "relationshipIds": relationships}, http.StatusCreated)["id"].(string)
	}
	mixed := gallery("Picture set", []string{}, images[0], images[1], images[2])
	hidden := gallery("Picture set of one", []string{performer.ID}, images[2])
	// Some clients write UUIDs in upper case.
	blocks := "excludePerformerId=" + strings.ToUpper(performer.ID)
	count := func(path string) (float64, int) {
		page := performJSONRequest(t, routes, http.MethodGet, base+path, nil, http.StatusOK)
		total, _ := page["total"].(float64)
		return total, len(page["items"].([]any))
	}
	// The scan made an image of each file too, without links.
	for path, want := range map[string]int{"/images": 6, "/images?" + blocks: 4, "/galleries": 2, "/galleries?" + blocks: 1,
		"/galleries?entityId=" + performer.ID: 1, "/galleries?entityId=" + performer.ID + "&" + blocks: 0} {
		if total, items := count(path); total != float64(want) || items != want {
			t.Errorf("%s: %d items of %v, want %d", path, items, total, want)
		}
	}
	for path, want := range map[string]int{"/search?q=picture&kind=image&kind=gallery": 5,
		"/search?q=picture&kind=image&kind=gallery&" + blocks: 2, "/search?kind=image&kind=gallery&" + blocks: 5} {
		if _, items := count(path); items != want {
			t.Errorf("%s: %d items, want %d", path, items, want)
		}
	}
	page := performJSONRequest(t, routes, http.MethodGet, base+"/galleries/"+mixed+"?"+blocks, nil, http.StatusOK)
	if page["itemCount"] != float64(1) || len(page["items"].([]any)) != 1 || page["coverImageId"] != "" {
		t.Errorf("gallery: %#v", page)
	}
	if whole := performJSONRequest(t, routes, http.MethodGet, base+"/galleries/"+mixed, nil, http.StatusOK); whole["itemCount"] != float64(3) {
		t.Errorf("gallery without blocks: %#v", whole)
	}
	missing := performJSONRequest(t, routes, http.MethodGet, base+"/galleries/00000000-0000-4000-8000-000000000000", nil, http.StatusNotFound)
	if got := performJSONRequest(t, routes, http.MethodGet, base+"/galleries/"+hidden+"?"+blocks, nil, http.StatusNotFound); got["code"] != missing["code"] ||
		got["message"] != missing["message"] {
		t.Errorf("hidden gallery answers %#v, a missing one %#v", got, missing)
	}
	performJSONRequest(t, routes, http.MethodGet, base+"/images/"+images[0]+"?"+blocks, nil, http.StatusNotFound)
	performJSONRequest(t, routes, http.MethodGet, base+"/images/"+images[1]+"?"+blocks, nil, http.StatusOK)

	for name, bound := range map[string]int{"excludeSceneId": 200, "excludePerformerId": 50, "excludeStudioId": 50, "excludeTagId": 50} {
		for _, path := range []string{"/images", "/images/" + images[1], "/galleries", "/galleries/" + mixed} {
			ids := strings.Repeat("&"+name+"=00000000-0000-4000-8000-000000000000", bound)
			performJSONRequest(t, routes, http.MethodGet, base+path+"?"+ids, nil, http.StatusOK)
			performJSONRequest(t, routes, http.MethodGet, base+path+"?"+ids+"&"+name+"=x", nil, http.StatusBadRequest)
		}
	}
}

type failingAssetLookup struct {
	httpapi.ImageGalleryStore
	failure error
	calls   int
}

func (s *failingAssetLookup) ResolveGeneratedAssetContent(context.Context, string, string) (storage.GeneratedAssetContent, error) {
	s.calls++
	return storage.GeneratedAssetContent{}, s.failure
}

func TestGeneratedImageReadSeparatesDenialsMissingAndInterruptedLookups(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		deny, canceled       bool
		policyErr, lookupErr error
		status               int
		code                 string
		calls                int
	}{
		{name: "disabled", deny: true, status: 403, code: "images_disabled_by_policy"},
		{name: "policy timeout", policyErr: context.DeadlineExceeded, status: 503, code: "client_policy_unavailable"},
		{name: "left during policy", canceled: true, policyErr: context.Canceled, status: 499, code: "client_closed_request"},
		{name: "missing", lookupErr: storage.ErrGeneratedAssetNotFound, status: 404, code: "asset_not_found", calls: 1},
		{name: "store timeout", lookupErr: context.DeadlineExceeded, status: 503, code: "asset_delivery_unavailable", calls: 1},
		{name: "left during read", canceled: true, lookupErr: context.Canceled, status: 499, code: "client_closed_request", calls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lookup := &failingAssetLookup{failure: tc.lookupErr}
			policy := &scriptedPolicies{next: func(_ context.Context, p storage.EffectiveClientPolicy) (storage.EffectiveClientPolicy, error) {
				p.Rules.ImagesAllowed = !tc.deny
				return p, tc.policyErr
			}}
			routes := httpapi.NewTestHandler(t, httpapi.Dependencies{
				ImageGalleries: lookup, ClientPolicies: policy,
				Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "viewer", Roles: []string{"user"}}},
			}).Routes()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.canceled {
				cancel()
			}
			response := httptest.NewRecorder()
			routes.ServeHTTP(response, httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/libraries/library/generated-assets/asset/content", nil))
			if response.Code != tc.status || !strings.Contains(response.Body.String(), tc.code) || lookup.calls != tc.calls {
				t.Fatalf("status %d body %q calls %d", response.Code, response.Body, lookup.calls)
			}
		})
	}
}
