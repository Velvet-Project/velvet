package httpapi_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"image"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/assetstore"
	"github.com/Velvet-Project/velvet-server/internal/generatedassets"
	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	"github.com/Velvet-Project/velvet-server/internal/inspector"
	"github.com/Velvet-Project/velvet-server/internal/jobs"
	"github.com/Velvet-Project/velvet-server/internal/metadata"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/testsupport/s3fixture"
)

func TestProviderS3ArtworkImportsProcessesAndDeliversWithoutLocalMirror(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg is required for generation proof")
	}
	ctx := context.Background()
	remote := s3fixture.New(t)
	managed, err := assetstore.New(ctx, t.TempDir(), assetstore.Config{Backend: "s3", Bucket: "artwork", Region: "us-east-1", Endpoint: remote.URL, AllowHTTP: true, PathStyle: true})
	if err != nil {
		t.Fatal(err)
	}
	db, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	library, err := db.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "MAIN"})
	if err != nil {
		t.Fatal(err)
	}
	entity, err := db.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Fixture", Aliases: []storage.CreateCatalogEntityAliasParams{{Namespace: "fixture", ExternalID: "p-1"}}})
	if err != nil {
		t.Fatal(err)
	}
	var original bytes.Buffer
	if err := jpeg.Encode(&original, image.NewRGBA(image.Rect(0, 0, 64, 64)), nil); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(original.Bytes())
	var imageURL string
	providerHTTP := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/image.jpg" {
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(original.Bytes())
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"performer":{"externalId":"p-1","name":"Fixture"},"gallery":{"externalId":"g-1","title":"Artwork","images":[{"externalId":"i-1","url":%q,"sha256":%q,"rights":"fixture"}]}}`, imageURL, hex.EncodeToString(digest[:]))
	}))
	defer providerHTTP.Close()
	imageURL = providerHTTP.URL + "/image.jpg"
	t.Setenv("VELVET_METADATA_FIXTURE", "fixture-only")
	provider, err := db.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{LibraryID: library.ID, Key: "fixture", Name: "Fixture", Version: "1", Adapter: storage.MetadataProviderAdapterPerformerGallery, ContentProfile: storage.MetadataContentProfileAdult, Endpoint: providerHTTP.URL + "/gallery", SecretReference: "VELVET_METADATA_FIXTURE", AllowedFields: []string{"performer_image_set"}, ImageHosts: []string{"127.0.0.1"}, RequestBudget: 25})
	if err != nil {
		t.Fatal(err)
	}
	provider, err = db.UpdateMetadataProviderPolicy(ctx, provider.ID, storage.UpdateMetadataProviderPolicyParams{OutboundEnabled: true, AutoGalleryPull: true, ContentProfile: storage.MetadataContentProfileAdult}, "operator")
	if err != nil {
		t.Fatal(err)
	}
	imageRoot, runtime := t.TempDir(), t.TempDir()
	service := metadata.New(db, metadata.Config{HTTPClient: providerHTTP.Client(), Secrets: metadata.EnvironmentSecretResolver{}, ImageRoot: imageRoot, RuntimeRoot: runtime, ImageImportsEnabled: true, AssetStore: managed})
	for range 2 {
		result, err := service.Run(ctx, provider.ID, entity.ID, "operator")
		if err != nil || result.ImportedImageCount != 1 || result.GalleryImportFailed {
			t.Fatalf("provider import: %#v %v", result, err)
		}
	}
	if remote.Count() != 1 || remote.Puts() != 1 {
		t.Fatalf("duplicate provider bytes: %d %d", remote.Count(), remote.Puts())
	}
	for _, dir := range []string{imageRoot, runtime} {
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 0 {
			t.Fatalf("retained provider files in %s: %v %v", dir, entries, err)
		}
	}
	sources, err := db.ListLibrarySourcesByLibrary(ctx, library.ID)
	if err != nil || len(sources) != 1 || !sources[0].SystemManaged || sources[0].Kind != storage.LibrarySourceKindObjectStore {
		t.Fatalf("source: %#v %v", sources, err)
	}
	page, err := db.ListCatalogImages(ctx, library.ID, time.Time{}, "", 50)
	if err != nil || page.Total != 1 {
		t.Fatalf("provider photo set missing from the image library: %#v %v", page, err)
	}
	galleries, err := db.ListCatalogGalleries(ctx, library.ID, time.Time{}, "", 50, "")
	if err != nil || len(galleries.Items) != 1 {
		t.Fatalf("galleries: %#v %v", galleries, err)
	}
	gallery, err := db.GetCatalogGallery(ctx, library.ID, galleries.Items[0].ID)
	if err != nil || len(gallery.Items) != 1 {
		t.Fatalf("gallery: %#v %v", gallery, err)
	}
	image := gallery.Items[0].Image
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Fatal(err)
	}
	inspection := inspector.New(db, inspector.Config{Path: ffprobe, Concurrency: 1, Timeout: 10 * time.Second, AssetStore: managed, RuntimeRoot: runtime})
	defer inspection.Close()
	inspection.Notify()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		updated, err := db.ListFileLocations(ctx, library.ID)
		if err != nil {
			t.Fatal(err)
		}
		if updated[0].Inspection.Status == storage.InspectionCompleted {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	inspected, err := db.ListFileLocations(ctx, library.ID)
	if err != nil || inspected[0].Inspection.Width != 64 {
		t.Fatalf("S3 original not inspected: %v %v", inspected[0].Inspection, err)
	}
	location, err := db.ResolveImageOriginal(ctx, library.ID, image.ID)
	if err != nil || !assetstore.IsRemoteSource(location.SourceRoot) {
		t.Fatalf("original: %#v %v", location, err)
	}
	asset, job, _, err := db.RequestThumbnail(ctx, library.ID, image.BlobID, "s3-provider-proof", storage.ThumbnailParameters{Width: 32, Height: 32, RecipeVersion: "s3-provider-proof-v1"})
	if err != nil {
		t.Fatal(err)
	}
	runner := generatedassets.New(db, generatedassets.Config{FFmpegPath: ffmpeg, PersistentRoot: imageRoot, RuntimeRoot: runtime, Timeout: time.Minute, AssetStore: managed})
	if _, err := runner.Run(ctx, asset.ID, job.ID); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(runtime); err != nil || len(entries) != 0 {
		t.Fatalf("processing scratch leaked: %v %v", entries, err)
	}
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		ManagedAssets:  managed,
		ImageGalleries: db,
		LibrarySources: db,
		Identity:       identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "admin", Roles: []string{"admin"}}},
	})
	routes := handler.Routes()
	r := httptest.NewRequest("GET", "/api/v1/libraries/"+library.ID+"/images/"+image.ID+"/original", nil)
	r.Header.Set("Velvet-API-Version", "v1")
	w := httptest.NewRecorder()
	routes.ServeHTTP(w, r)
	if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), original.Bytes()) {
		t.Fatalf("original delivery: %d %s", w.Code, w.Body.String())
	}
	remote.Fail(403)
	w = httptest.NewRecorder()
	routes.ServeHTTP(w, r)
	if w.Code != 503 {
		t.Fatalf("original outage: %d %s", w.Code, w.Body.String())
	}
	if _, err := db.ResolveImageOriginal(ctx, library.ID, image.ID); err != nil {
		t.Fatalf("outage erased original: %v", err)
	}
}

func TestManagedS3GenerationAndPrivateDeliverySurviveRestart(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg is required for generation proof")
	}
	ctx := context.Background()
	remote := s3fixture.New(t)
	cfg := assetstore.Config{Backend: "s3", Bucket: "artwork", Region: "us-east-1", Endpoint: remote.URL, AllowHTTP: true, PathStyle: true}
	root, runtime := t.TempDir(), t.TempDir()
	managed, err := assetstore.New(ctx, root, cfg)
	if err != nil {
		t.Fatal(err)
	}
	dsn := storagetest.DSN(t)
	db, err := storage.Open(ctx, storage.Config{DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	library, err := db.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "MAIN"})
	if err != nil {
		t.Fatal(err)
	}
	sourceRoot := t.TempDir()
	source, err := db.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID, Name: "Photos", Kind: storage.LibrarySourceKindFilesystem, Locator: sourceRoot, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	var original bytes.Buffer
	if err := jpeg.Encode(&original, image.NewRGBA(image.Rect(0, 0, 64, 64)), nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sourceRoot, "photo.jpg"), original.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(original.Bytes())
	now := time.Now().UTC()
	if err := db.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: library.ID, SourceID: source.ID, RelativePath: "photo.jpg", SHA256: hex.EncodeToString(digest[:]), Size: int64(original.Len()), ModifiedAt: now, ObservedAt: now}}); err != nil {
		t.Fatal(err)
	}
	files, err := db.ListFileLocations(ctx, library.ID)
	if err != nil || len(files) != 1 {
		t.Fatalf("locations: %v %v", files, err)
	}
	asset, job, _, err := db.RequestThumbnail(ctx, library.ID, files[0].BlobID, "s3-proof", storage.ThumbnailParameters{Width: 32, Height: 32, RecipeVersion: "s3-proof-v1"})
	if err != nil {
		t.Fatal(err)
	}
	runner := generatedassets.New(db, generatedassets.Config{FFmpegPath: ffmpeg, PersistentRoot: root, RuntimeRoot: runtime, Timeout: time.Minute, AssetStore: managed})
	remote.Fail(http.StatusForbidden)
	if _, err := runner.Run(ctx, asset.ID, job.ID); err == nil || !generatedassets.IsRetryable(err) {
		t.Fatalf("upload must fail retryably: %v", err)
	}
	content, err := db.ResolveGeneratedAssetContent(ctx, library.ID, asset.ID)
	if err != nil || content.Status == "ready" {
		t.Fatalf("failed upload marked ready: %#v %v", content, err)
	}
	remote.Fail(0)
	// Restart before the failed attempt is retried. The real durable scheduler
	// must recover the queued job using only SQL and the configured storage target.
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = storage.Open(ctx, storage.Config{DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	managed, err = assetstore.New(ctx, root, cfg)
	if err != nil {
		t.Fatal(err)
	}
	scheduler, err := jobs.New(db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = scheduler.Close() })
	scheduler.SetGeneratedAssetRunner(generatedassets.New(db, generatedassets.Config{FFmpegPath: ffmpeg, PersistentRoot: root, RuntimeRoot: runtime, Timeout: time.Minute, AssetStore: managed}))
	if err := scheduler.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		current, err := db.GetJob(ctx, library.ID, job.ID)
		if err != nil {
			t.Fatal(err)
		}
		if current.Status == storage.JobSucceeded || current.Status == storage.JobFailed {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	completed, err := db.GetJob(ctx, library.ID, job.ID)
	if err != nil || completed.Status != storage.JobSucceeded || remote.Count() != 1 {
		t.Fatalf("durable restart: status=%s objects=%d err=%v", completed.Status, remote.Count(), err)
	}
	if err := scheduler.Close(); err != nil {
		t.Fatal(err)
	}
	identity := identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "viewer", Roles: []string{"user"}}}
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		ImageGalleries: db,
		ManagedAssets:  managed,
		Identity:       &identity,
	})
	url := "/api/v1/libraries/" + library.ID + "/generated-assets/" + asset.ID + "/content"
	request := func(method, rangeValue, etag string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, url, nil)
		r.Header.Set("Velvet-API-Version", "v1")
		r.Header.Set("Range", rangeValue)
		r.Header.Set("If-None-Match", etag)
		w := httptest.NewRecorder()
		handler.Routes().ServeHTTP(w, r)
		return w
	}
	w := request("GET", "", "")
	if w.Code != 200 {
		t.Fatalf("delivery: %d %s", w.Code, w.Body.String())
	}
	if _, err := jpeg.Decode(bytes.NewReader(w.Body.Bytes())); err != nil {
		t.Fatal(err)
	}
	if got := request("GET", "bytes=0-9", ""); got.Code != 206 || got.Body.Len() != 10 {
		t.Fatalf("range: %d %s", got.Code, got.Body.String())
	}
	if got := request("GET", "", w.Header().Get("ETag")); got.Code != 304 {
		t.Fatalf("conditional: %d", got.Code)
	}
	if got := request("HEAD", "", ""); got.Code != 200 || got.Body.Len() != 0 {
		t.Fatalf("HEAD: %d", got.Code)
	}
	remote.Fail(403)
	if got := request("GET", "", ""); got.Code != 503 {
		t.Fatalf("outage: %d %s", got.Code, got.Body.String())
	}
	content, err = db.ResolveGeneratedAssetContent(ctx, library.ID, asset.ID)
	if err != nil || content.Status != "ready" {
		t.Fatalf("outage mutated ready state: %#v %v", content, err)
	}
	remote.Fail(0)
	identity = identityResolverStub{}
	if got := request("GET", "", ""); got.Code == 200 {
		t.Fatal("anonymous delivery allowed")
	}
	again, _, created, err := db.RequestThumbnail(ctx, library.ID, files[0].BlobID, "s3-proof", storage.ThumbnailParameters{Width: 32, Height: 32, RecipeVersion: "s3-proof-v1"})
	if err != nil || created || again.ID != asset.ID || remote.Count() != 1 {
		t.Fatalf("duplicate request: %#v %t %v", again, created, err)
	}
}
