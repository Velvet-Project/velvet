package application_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/scanner"
)

func TestLibraryScanCatalogsZIPGalleryMembersInArchiveOrderAndDeliversOriginals(t *testing.T) {
	app := newTestApplication(t)
	libraryID := createTestLibrary(t, app, "Archive Collection")
	root := t.TempDir()
	archivePath := filepath.Join(root, "chapter.zip")
	archiveFile, err := os.Create(archivePath)
	if err != nil {
		t.Fatalf("create image archive: %v", err)
	}
	writer := zip.NewWriter(archiveFile)
	for _, item := range []struct{ name, content string }{{"002.jpg", "second-page"}, {"001.jpg", "first-page"}} {
		member, createErr := writer.Create(item.name)
		if createErr != nil {
			t.Fatalf("create image archive member: %v", createErr)
		}
		if _, writeErr := member.Write([]byte(item.content)); writeErr != nil {
			t.Fatalf("write image archive member: %v", writeErr)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close image archive: %v", err)
	}
	if err := archiveFile.Close(); err != nil {
		t.Fatalf("close image archive file: %v", err)
	}
	createTestSourceInLibrary(t, app, libraryID, "ZIP", root)
	started := httptest.NewRecorder()
	app.Handler().ServeHTTP(started, newAuthenticatedRequest(http.MethodPost,
		"/api/v1/libraries/"+libraryID+"/scans", nil))
	if started.Code != http.StatusAccepted {
		t.Fatalf("start archive scan: %d: %s", started.Code, started.Body.String())
	}
	var scan struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(started.Body).Decode(&scan); err != nil {
		t.Fatalf("decode archive scan: %v", err)
	}
	waitForScanStatus(t, app, libraryID, scan.ID, "completed")

	listed := httptest.NewRecorder()
	app.Handler().ServeHTTP(listed, newAuthenticatedRequest(http.MethodGet,
		"/api/v1/libraries/"+libraryID+"/galleries", nil))
	if listed.Code != http.StatusOK {
		t.Fatalf("list archive galleries: %d: %s", listed.Code, listed.Body.String())
	}
	var galleries struct {
		Items []struct {
			ID, Kind  string
			ItemCount int64 `json:"itemCount"`
		} `json:"items"`
	}
	if err := json.NewDecoder(listed.Body).Decode(&galleries); err != nil || len(galleries.Items) != 1 ||
		galleries.Items[0].Kind != "zip" || galleries.Items[0].ItemCount != 2 {
		t.Fatalf("archive gallery summary: %#v, %v", galleries, err)
	}
	detail := httptest.NewRecorder()
	app.Handler().ServeHTTP(detail, newAuthenticatedRequest(http.MethodGet,
		"/api/v1/libraries/"+libraryID+"/galleries/"+galleries.Items[0].ID, nil))
	var gallery struct {
		Items []struct {
			Image struct {
				ID, Title string
				BlobID    string                                     `json:"blobId"`
				Assets    struct{ Original struct{ Status string } } `json:"assets"`
			} `json:"image"`
			Position int64 `json:"position"`
		} `json:"items"`
	}
	if detail.Code != http.StatusOK || json.NewDecoder(detail.Body).Decode(&gallery) != nil ||
		len(gallery.Items) != 2 || gallery.Items[0].Image.Title != "002" ||
		gallery.Items[1].Image.Title != "001" {
		t.Fatalf("archive gallery detail: %d %#v", detail.Code, gallery)
	}
	if gallery.Items[0].Image.Assets.Original.Status != "ready" {
		t.Fatalf("archive original was advertised as missing: %#v", gallery.Items[0].Image.Assets)
	}
	thumbnail := httptest.NewRecorder()
	thumbnailBody := fmt.Sprintf(`{"blobId":%q,"idempotencyKey":"zip-thumbnail","width":640,"height":360,"timestampMs":0}`,
		gallery.Items[0].Image.BlobID)
	app.Handler().ServeHTTP(thumbnail, newAuthenticatedRequest(http.MethodPost,
		"/api/v1/libraries/"+libraryID+"/generated-assets/thumbnails", strings.NewReader(thumbnailBody)))
	if thumbnail.Code != http.StatusAccepted && thumbnail.Code != http.StatusOK {
		t.Fatalf("request archive thumbnail: %d %s", thumbnail.Code, thumbnail.Body.String())
	}
	original := httptest.NewRecorder()
	app.Handler().ServeHTTP(original, newAuthenticatedRequest(http.MethodGet,
		"/api/v1/libraries/"+libraryID+"/images/"+gallery.Items[1].Image.ID+"/original", nil))
	if original.Code != http.StatusOK || !bytes.Equal(original.Body.Bytes(), []byte("first-page")) {
		t.Fatalf("deliver archive original: %d %q", original.Code, original.Body.String())
	}
}

func TestLibraryScanInventoriesMultipleSourcesAndConvergesIdenticalBytes(t *testing.T) {
	app := newTestApplication(t)
	libraryID := createTestLibrary(t, app, "Scanned Collection")
	firstRoot := t.TempDir()
	secondRoot := t.TempDir()
	duplicateBytes := []byte("identical-media-content")
	if err := os.WriteFile(filepath.Join(firstRoot, "primary.mp4"), duplicateBytes, 0o600); err != nil {
		t.Fatalf("write primary fixture: %v", err)
	}
	if err := os.WriteFile(filepath.Join(secondRoot, "copy.mp4"), duplicateBytes, 0o600); err != nil {
		t.Fatalf("write duplicate fixture: %v", err)
	}
	if err := os.WriteFile(filepath.Join(secondRoot, "unique.mkv"), []byte("different-media-content"), 0o600); err != nil {
		t.Fatalf("write unique fixture: %v", err)
	}
	firstSourceID := createTestSourceInLibrary(t, app, libraryID, "Primary", firstRoot)
	secondSourceID := createTestSourceInLibrary(t, app, libraryID, "Archive", secondRoot)

	started := httptest.NewRecorder()
	app.Handler().ServeHTTP(started, newAuthenticatedRequest(http.MethodPost, "/api/v1/libraries/"+libraryID+"/scans", nil))
	if started.Code != http.StatusAccepted {
		t.Fatalf("start scan: %d: %s", started.Code, started.Body.String())
	}
	var scan struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(started.Body).Decode(&scan); err != nil {
		t.Fatalf("decode started scan: %v", err)
	}
	if scan.ID == "" {
		t.Fatal("scan identifier is empty")
	}

	completed := waitForScanStatus(t, app, libraryID, scan.ID, "completed")
	if completed.ObservedFiles != 3 || completed.HashedFiles != 3 || completed.FailedFiles != 0 {
		t.Fatalf("unexpected completed counters: %#v", completed)
	}
	if completed.BytesHashed != int64(len(duplicateBytes)*2+len("different-media-content")) {
		t.Fatalf("unexpected bytes hashed: %d", completed.BytesHashed)
	}

	filesResponse := httptest.NewRecorder()
	app.Handler().ServeHTTP(filesResponse, newAuthenticatedRequest(http.MethodGet, "/api/v1/libraries/"+libraryID+"/files", nil))
	if filesResponse.Code != http.StatusOK {
		t.Fatalf("list cataloged files: %d: %s", filesResponse.Code, filesResponse.Body.String())
	}
	var files struct {
		Total   int64 `json:"total"`
		Targets []struct {
			EntityKind string `json:"entityKind"`
			EntityID   string `json:"entityId"`
		} `json:"targets"`
		Items []struct {
			ID           string `json:"id"`
			BlobID       string `json:"blobId"`
			SourceID     string `json:"sourceId"`
			RelativePath string `json:"relativePath"`
			Size         int64  `json:"size"`
		} `json:"items"`
	}
	if err := json.NewDecoder(filesResponse.Body).Decode(&files); err != nil {
		t.Fatalf("decode cataloged files: %v", err)
	}
	if len(files.Items) != 3 {
		t.Fatalf("expected three file locations, got %#v", files.Items)
	}
	if files.Total != 3 || len(files.Targets) != 3 {
		t.Fatalf("file browse totals/targets were not normalized: %#v", files)
	}
	for index, target := range files.Targets {
		if target.EntityKind != "file" || target.EntityID != files.Items[index].ID {
			t.Fatalf("file target does not match its item: %#v", files)
		}
	}
	byPath := make(map[string]struct {
		blobID, sourceID string
	})
	for _, item := range files.Items {
		byPath[item.RelativePath] = struct {
			blobID, sourceID string
		}{blobID: item.BlobID, sourceID: item.SourceID}
	}
	if byPath["primary.mp4"].blobID == "" || byPath["primary.mp4"].blobID != byPath["copy.mp4"].blobID {
		t.Fatalf("identical bytes did not converge on one blob: %#v", byPath)
	}
	if byPath["unique.mkv"].blobID == byPath["primary.mp4"].blobID {
		t.Fatalf("different bytes converged incorrectly: %#v", byPath)
	}
	if byPath["primary.mp4"].sourceID != firstSourceID || byPath["copy.mp4"].sourceID != secondSourceID {
		t.Fatalf("source provenance was not retained: %#v", byPath)
	}

	listed := httptest.NewRecorder()
	app.Handler().ServeHTTP(listed, newAuthenticatedRequest(http.MethodGet, "/api/v1/libraries/"+libraryID+"/scans", nil))
	if listed.Code != http.StatusOK || !strings.Contains(listed.Body.String(), scan.ID) {
		t.Fatalf("list scans: %d: %s", listed.Code, listed.Body.String())
	}
}

func TestLibraryRescanSkipsUnchangedFilesAndMarksMissingLocations(t *testing.T) {
	app := newTestApplication(t)
	libraryID := createTestLibrary(t, app, "Incremental Collection")
	firstRoot := t.TempDir()
	secondRoot := t.TempDir()
	primaryPath := filepath.Join(firstRoot, "primary.mp4")
	copyPath := filepath.Join(secondRoot, "copy.mp4")
	changedPath := filepath.Join(secondRoot, "changed.mkv")
	for path, content := range map[string]string{
		primaryPath: "primary-content",
		copyPath:    "copy-content",
		changedPath: "original-content",
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatalf("write incremental fixture %s: %v", path, err)
		}
	}
	createTestSourceInLibrary(t, app, libraryID, "Primary", firstRoot)
	createTestSourceInLibrary(t, app, libraryID, "Archive", secondRoot)

	first := startTestScan(t, app, libraryID, http.StatusAccepted)
	initialScan := waitForScanStatus(t, app, libraryID, first.ID, "completed")
	if initialScan.NewFiles != 3 || initialScan.ChangedFiles != 0 {
		t.Fatalf("new file accounting: %#v", initialScan)
	}
	initialFiles := listTestFiles(t, app, libraryID)
	initialChangedBlob := initialFiles["changed.mkv"].BlobID

	second := startTestScan(t, app, libraryID, http.StatusAccepted)
	unchanged := waitForScanStatus(t, app, libraryID, second.ID, "completed")
	if unchanged.NewFiles != 0 || unchanged.ChangedFiles != 0 || unchanged.ObservedFiles != 3 || unchanged.HashedFiles != 0 || unchanged.UnchangedFiles != 3 || unchanged.MissingFiles != 0 || unchanged.BytesHashed != 0 {
		t.Fatalf("unchanged rescan performed unnecessary work: %#v", unchanged)
	}

	updatedContent := []byte("updated-content-with-a-new-size")
	if err := os.WriteFile(changedPath, updatedContent, 0o600); err != nil {
		t.Fatalf("change incremental fixture: %v", err)
	}
	changedTime := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(changedPath, changedTime, changedTime); err != nil {
		t.Fatalf("advance changed fixture timestamp: %v", err)
	}
	if err := os.Remove(copyPath); err != nil {
		t.Fatalf("remove incremental fixture: %v", err)
	}

	third := startTestScan(t, app, libraryID, http.StatusAccepted)
	reconciled := waitForScanStatus(t, app, libraryID, third.ID, "completed")
	if reconciled.NewFiles != 0 || reconciled.ChangedFiles != 1 || reconciled.ObservedFiles != 2 || reconciled.HashedFiles != 1 || reconciled.UnchangedFiles != 1 || reconciled.MissingFiles != 1 {
		t.Fatalf("changed and missing files were not reconciled: %#v", reconciled)
	}
	if reconciled.BytesHashed != int64(len(updatedContent)) {
		t.Fatalf("unexpected changed bytes hashed: %d", reconciled.BytesHashed)
	}

	files := listTestFiles(t, app, libraryID)
	if len(files) != 3 {
		t.Fatalf("missing location metadata was destroyed: %#v", files)
	}
	if files["copy.mp4"].Available || files["copy.mp4"].MissingAt == nil {
		t.Fatalf("removed location was not marked missing: %#v", files["copy.mp4"])
	}
	if !files["primary.mp4"].Available || !files["changed.mkv"].Available {
		t.Fatalf("observed locations were marked unavailable: %#v", files)
	}
	if files["changed.mkv"].BlobID == initialChangedBlob {
		t.Fatalf("changed location retained its old blob: %#v", files["changed.mkv"])
	}

	if err := os.WriteFile(copyPath, []byte("copy-content"), 0o600); err != nil {
		t.Fatalf("restore missing fixture: %v", err)
	}
	restoredScan := startTestScan(t, app, libraryID, http.StatusAccepted)
	restored := waitForScanStatus(t, app, libraryID, restoredScan.ID, "completed")
	if restored.MissingFiles != 0 {
		t.Fatalf("restored location was still counted missing: %#v", restored)
	}
	restoredFile := listTestFiles(t, app, libraryID)["copy.mp4"]
	if !restoredFile.Available || restoredFile.MissingAt != nil {
		t.Fatalf("restored location availability was not cleared: %#v", restoredFile)
	}
}

func TestFailedAndCancelledScansDoNotMarkLocationsMissing(t *testing.T) {
	app := newTestApplication(t)

	failedLibraryID := createTestLibrary(t, app, "Failed Reconciliation Collection")
	failedRoot := t.TempDir()
	failedPath := filepath.Join(failedRoot, "retained.mp4")
	if err := os.WriteFile(failedPath, []byte("retained-content"), 0o600); err != nil {
		t.Fatalf("write failed-scan fixture: %v", err)
	}
	createTestSourceInLibrary(t, app, failedLibraryID, "Failed local", failedRoot)
	initial := startTestScan(t, app, failedLibraryID, http.StatusAccepted)
	waitForScanStatus(t, app, failedLibraryID, initial.ID, "completed")
	if err := os.Remove(failedPath); err != nil {
		t.Fatalf("remove failed-scan fixture: %v", err)
	}
	networkSource := httptest.NewRecorder()
	app.Handler().ServeHTTP(networkSource, newAuthenticatedRequest(http.MethodPost,
		"/api/v1/libraries/"+failedLibraryID+"/sources",
		strings.NewReader(`{"name":"Unavailable NAS","kind":"network","locator":"smb://nas/unavailable","enabled":true}`)))
	if networkSource.Code != http.StatusCreated {
		t.Fatalf("create failed-scan source: %d: %s", networkSource.Code, networkSource.Body.String())
	}
	failed := startTestScan(t, app, failedLibraryID, http.StatusAccepted)
	waitForScanStatus(t, app, failedLibraryID, failed.ID, "failed")
	if !listTestFiles(t, app, failedLibraryID)["retained.mp4"].Available {
		t.Fatal("failed scan marked an unobserved location missing")
	}

	cancelledLibraryID := createTestLibrary(t, app, "Canceled Reconciliation Collection")
	cancelledRoot := t.TempDir()
	cancelledPath := filepath.Join(cancelledRoot, "retained.mp4")
	if err := os.WriteFile(cancelledPath, []byte("cancelled-content"), 0o600); err != nil {
		t.Fatalf("write canceled-scan fixture: %v", err)
	}
	createTestSourceInLibrary(t, app, cancelledLibraryID, "Canceled local", cancelledRoot)
	cancelledInitial := startTestScan(t, app, cancelledLibraryID, http.StatusAccepted)
	waitForScanStatus(t, app, cancelledLibraryID, cancelledInitial.ID, "completed")
	if err := os.Remove(cancelledPath); err != nil {
		t.Fatalf("remove canceled-scan fixture: %v", err)
	}
	largePath := filepath.Join(cancelledRoot, "large.mkv")
	large, err := os.Create(largePath)
	if err != nil {
		t.Fatalf("create canceled large fixture: %v", err)
	}
	if err := large.Truncate(512 << 20); err != nil {
		_ = large.Close()
		t.Fatalf("size canceled large fixture: %v", err)
	}
	if err := large.Close(); err != nil {
		t.Fatalf("close canceled large fixture: %v", err)
	}
	cancelled := startTestScan(t, app, cancelledLibraryID, http.StatusAccepted)
	waitForScanStatus(t, app, cancelledLibraryID, cancelled.ID, "running")
	response := httptest.NewRecorder()
	app.Handler().ServeHTTP(response, newAuthenticatedRequest(http.MethodDelete,
		"/api/v1/libraries/"+cancelledLibraryID+"/scans/"+cancelled.ID, nil))
	if response.Code != http.StatusAccepted {
		t.Fatalf("cancel reconciliation scan: %d: %s", response.Code, response.Body.String())
	}
	waitForScanStatus(t, app, cancelledLibraryID, cancelled.ID, "cancelled")
	if !listTestFiles(t, app, cancelledLibraryID)["retained.mp4"].Available {
		t.Fatal("canceled scan marked an unobserved location missing")
	}
}

// A scan request while a scan runs returns that scan, even once its source
// went offline mid-scan, and the running scan can be canceled. The scan is
// held with its file open (scanner.HoldFileHashForTest) for as long as the test
// acts, until the cancellation ends it; it used to rely on a large file still
// hashing after a 20 ms sleep, and under load the rename could land before the
// file was opened and fail the scan instead.
func TestLibraryScanReusesActiveJobAndCanBeCancelled(t *testing.T) {
	app := newTestApplication(t)
	libraryID := createTestLibrary(t, app, "Held Collection")
	root := t.TempDir()
	const heldName = "held-while-cancelled.mkv"
	if err := os.WriteFile(filepath.Join(root, heldName), []byte("media"), 0o600); err != nil {
		t.Fatalf("create fixture: %v", err)
	}
	opened := make(chan struct{}, 1)
	scanner.HoldFileHashForTest(t, func(ctx context.Context, path string) {
		if filepath.Base(path) != heldName {
			return
		}
		opened <- struct{}{}
		<-ctx.Done()
	})
	createTestSourceInLibrary(t, app, libraryID, "Held source", root)

	first := startTestScan(t, app, libraryID, http.StatusAccepted)
	select {
	case <-opened:
	case <-time.After(10 * time.Second):
		t.Fatal("the scan did not open its file")
	}
	running := waitForScanStatus(t, app, libraryID, first.ID, "running")
	if v := running.Verification; v == nil || v.KnownFiles != 1 || v.RemainingBytes != 5 || v.EstimatedSeconds != nil {
		t.Fatalf("waiting scan progress: %+v", v)
	}
	list := httptest.NewRecorder()
	path := "/api/v1/libraries/" + libraryID + "/provisional-titles"
	app.Handler().ServeHTTP(list, newAuthenticatedRequest(http.MethodGet, path+"?contentType=scene", nil))
	var titles struct {
		Items []struct {
			ID        string
			Title     string
			SizeBytes int64
		}
	}
	if list.Code != http.StatusOK || json.Unmarshal(list.Body.Bytes(), &titles) != nil || len(titles.Items) != 1 || titles.Items[0].Title == "" || titles.Items[0].SizeBytes != 5 || strings.Contains(list.Body.String(), heldName) || strings.Contains(list.Body.String(), root) {
		t.Fatalf("provisional list: %d %s", list.Code, list.Body.String())
	}
	play := httptest.NewRecorder()
	app.Handler().ServeHTTP(play, newAuthenticatedRequest(http.MethodPost, path+"/"+titles.Items[0].ID+"/play", nil))
	if play.Code != http.StatusOK || !strings.Contains(play.Body.String(), `"verifying"`) {
		t.Fatalf("priority: %d %s", play.Code, play.Body.String())
	}
	if err := os.Rename(root, root+"-offline"); err != nil {
		t.Fatalf("take source offline during active scan: %v", err)
	}
	second := startTestScan(t, app, libraryID, http.StatusOK)
	if second.ID != first.ID {
		t.Fatalf("overlapping request created another job: first=%s second=%s", first.ID, second.ID)
	}

	cancelled := httptest.NewRecorder()
	app.Handler().ServeHTTP(cancelled, newAuthenticatedRequest(http.MethodDelete, "/api/v1/libraries/"+libraryID+"/scans/"+first.ID, nil))
	if cancelled.Code != http.StatusAccepted {
		t.Fatalf("cancel scan: %d: %s", cancelled.Code, cancelled.Body.String())
	}
	waitForScanStatus(t, app, libraryID, first.ID, "cancelled")

	listed := httptest.NewRecorder()
	app.Handler().ServeHTTP(listed, newAuthenticatedRequest(http.MethodGet, "/api/v1/libraries/"+libraryID+"/scans", nil))
	if listed.Code != http.StatusOK {
		t.Fatalf("list scans: %d: %s", listed.Code, listed.Body.String())
	}
	var scans struct {
		Items []scanStatusResponse `json:"items"`
	}
	if err := json.NewDecoder(listed.Body).Decode(&scans); err != nil {
		t.Fatalf("decode scan list: %v", err)
	}
	if len(scans.Items) != 1 || scans.Items[0].Verification != nil {
		t.Fatalf("expected one durable scan job, got %#v", scans.Items)
	}
}

// The general jobs endpoint cancels a library scan through its ScanJob: the
// scan stops, and the scan and its shared job both end canceled with the
// request time recorded on the shared job.
func TestJobsEndpointCancelsALibraryScanThroughItsScan(t *testing.T) {
	app := newTestApplication(t)
	libraryID := createTestLibrary(t, app, "Jobs Cancel Collection")
	root := t.TempDir()
	file, err := os.Create(filepath.Join(root, "large.mkv"))
	if err != nil {
		t.Fatalf("create large fixture: %v", err)
	}
	if err := file.Truncate(512 << 20); err != nil {
		_ = file.Close()
		t.Fatalf("size large fixture: %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("close large fixture: %v", err)
	}
	createTestSourceInLibrary(t, app, libraryID, "Large source", root)
	scan := startTestScan(t, app, libraryID, http.StatusAccepted)
	waitForScanStatus(t, app, libraryID, scan.ID, "running")

	type sharedJob struct {
		ID                      string     `json:"id"`
		Type                    string     `json:"type"`
		Status                  string     `json:"status"`
		CancellationRequestedAt *time.Time `json:"cancellationRequestedAt"`
	}
	cancel := httptest.NewRecorder()
	app.Handler().ServeHTTP(cancel, newAuthenticatedRequest(http.MethodDelete,
		"/api/v1/libraries/"+libraryID+"/jobs/"+scan.ID, nil))
	if cancel.Code != http.StatusAccepted {
		t.Fatalf("cancel scan job: %d: %s", cancel.Code, cancel.Body.String())
	}
	var accepted sharedJob
	if err := json.NewDecoder(cancel.Body).Decode(&accepted); err != nil {
		t.Fatalf("decode canceled job: %v", err)
	}
	if accepted.ID != scan.ID || (accepted.Status != "cancelling" && accepted.Status != "cancelled") ||
		accepted.CancellationRequestedAt == nil {
		t.Fatalf("cancel response: %#v", accepted)
	}

	waitForScanStatus(t, app, libraryID, scan.ID, "cancelled")
	read := httptest.NewRecorder()
	app.Handler().ServeHTTP(read, newAuthenticatedRequest(http.MethodGet,
		"/api/v1/libraries/"+libraryID+"/jobs/"+scan.ID, nil))
	if read.Code != http.StatusOK {
		t.Fatalf("get scan job: %d: %s", read.Code, read.Body.String())
	}
	var final sharedJob
	if err := json.NewDecoder(read.Body).Decode(&final); err != nil {
		t.Fatalf("decode scan job: %v", err)
	}
	if final.Type != "library_scan" || final.Status != "cancelled" || final.CancellationRequestedAt == nil ||
		!final.CancellationRequestedAt.Equal(*accepted.CancellationRequestedAt) {
		t.Fatalf("shared scan job after cancellation: %#v", final)
	}
}

func TestLibraryScanRejectsMissingOrUnscannableSourcesSafely(t *testing.T) {
	app := newTestApplication(t)

	missing := httptest.NewRecorder()
	app.Handler().ServeHTTP(missing, newAuthenticatedRequest(http.MethodPost, "/api/v1/libraries/11111111-1111-4111-8111-111111111111/scans", nil))
	assertAPIError(t, missing, http.StatusNotFound, "library_not_found")

	emptyLibraryID := createTestLibrary(t, app, "Empty Collection")
	empty := httptest.NewRecorder()
	app.Handler().ServeHTTP(empty, newAuthenticatedRequest(http.MethodPost, "/api/v1/libraries/"+emptyLibraryID+"/scans", nil))
	assertAPIError(t, empty, http.StatusUnprocessableEntity, "no_enabled_sources")

	invalidLibraryID := createTestLibrary(t, app, "Unavailable Collection")
	createTestSourceInLibrary(t, app, invalidLibraryID, "Missing mount", filepath.Join(t.TempDir(), "not-mounted"))
	invalidScan := startTestScan(t, app, invalidLibraryID, http.StatusAccepted)
	invalidResult := waitForScanStatus(t, app, invalidLibraryID, invalidScan.ID, "failed")
	if len(invalidResult.SourceErrors) != 1 || invalidResult.SourceErrors[0].Code != "invalid_source" {
		t.Fatalf("missing durable invalid-source result: %#v", invalidResult.SourceErrors)
	}

	unsupportedLibraryID := createTestLibrary(t, app, "Network Collection")
	networkSource := httptest.NewRecorder()
	app.Handler().ServeHTTP(networkSource, newAuthenticatedRequest(http.MethodPost, "/api/v1/libraries/"+unsupportedLibraryID+"/sources", strings.NewReader(`{"name":"NAS","kind":"network","locator":"smb://nas/media","enabled":true}`)))
	if networkSource.Code != http.StatusCreated {
		t.Fatalf("create network source: %d: %s", networkSource.Code, networkSource.Body.String())
	}
	unsupportedScan := startTestScan(t, app, unsupportedLibraryID, http.StatusAccepted)
	unsupportedResult := waitForScanStatus(t, app, unsupportedLibraryID, unsupportedScan.ID, "failed")
	if len(unsupportedResult.SourceErrors) != 1 || unsupportedResult.SourceErrors[0].Code != "unsupported_source" {
		t.Fatalf("missing durable unsupported-source result: %#v", unsupportedResult.SourceErrors)
	}
}

func TestLibraryScanInventoriesValidSourcesAndReportsUnsupportedSources(t *testing.T) {
	app := newTestApplication(t)
	libraryID := createTestLibrary(t, app, "Mixed Collection")
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "valid.mp4"), []byte("valid-media"), 0o600); err != nil {
		t.Fatalf("write valid media: %v", err)
	}
	createTestSourceInLibrary(t, app, libraryID, "Local", root)
	networkSource := httptest.NewRecorder()
	app.Handler().ServeHTTP(networkSource, newAuthenticatedRequest(http.MethodPost, "/api/v1/libraries/"+libraryID+"/sources", strings.NewReader(`{"name":"NAS","kind":"network","locator":"smb://nas/media","enabled":true}`)))
	if networkSource.Code != http.StatusCreated {
		t.Fatalf("create mixed network source: %d: %s", networkSource.Code, networkSource.Body.String())
	}
	var network struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(networkSource.Body).Decode(&network); err != nil {
		t.Fatalf("decode mixed network source: %v", err)
	}

	started := startTestScan(t, app, libraryID, http.StatusAccepted)
	result := waitForScanStatus(t, app, libraryID, started.ID, "failed")
	if result.ObservedFiles != 1 || result.HashedFiles != 1 {
		t.Fatalf("valid source was not inventoried: %#v", result)
	}
	if len(result.SourceErrors) != 1 || result.SourceErrors[0].SourceID != network.ID || result.SourceErrors[0].Code != "unsupported_source" {
		t.Fatalf("unsupported source was not reported independently: %#v", result.SourceErrors)
	}
	files := httptest.NewRecorder()
	app.Handler().ServeHTTP(files, newAuthenticatedRequest(http.MethodGet, "/api/v1/libraries/"+libraryID+"/files", nil))
	if files.Code != http.StatusOK || !strings.Contains(files.Body.String(), "valid.mp4") {
		t.Fatalf("valid source inventory was not retained: %d: %s", files.Code, files.Body.String())
	}
}

type scanStatusResponse struct {
	Verification *struct {
		KnownFiles       int64  `json:"knownFiles"`
		RemainingBytes   int64  `json:"remainingBytes"`
		EstimatedSeconds *int64 `json:"estimatedSeconds"`
	} `json:"verification"`
	ID             string `json:"id"`
	Status         string `json:"status"`
	ObservedFiles  int64  `json:"observedFiles"`
	HashedFiles    int64  `json:"hashedFiles"`
	NewFiles       int64  `json:"newFiles"`
	ChangedFiles   int64  `json:"changedFiles"`
	UnchangedFiles int64  `json:"unchangedFiles"`
	MissingFiles   int64  `json:"missingFiles"`
	FailedFiles    int64  `json:"failedFiles"`
	EmptyFiles     *struct {
		Count             int64
		SourceID          string
		FirstRelativePath string
	} `json:"emptyFiles"`
	BytesHashed  int64 `json:"bytesHashed"`
	SourceErrors []struct {
		SourceID string `json:"sourceId"`
		Code     string `json:"code"`
		Message  string `json:"message"`
	} `json:"sourceErrors"`
}

type testFileLocation struct {
	BlobID       string     `json:"blobId"`
	RelativePath string     `json:"relativePath"`
	Available    bool       `json:"available"`
	MissingAt    *time.Time `json:"missingAt"`
}

func listTestFiles(t *testing.T, app interface{ Handler() http.Handler }, libraryID string) map[string]testFileLocation {
	t.Helper()
	response := httptest.NewRecorder()
	app.Handler().ServeHTTP(response, newAuthenticatedRequest(http.MethodGet, "/api/v1/libraries/"+libraryID+"/files", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("list test files: %d: %s", response.Code, response.Body.String())
	}
	var payload struct {
		Items []testFileLocation `json:"items"`
	}
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		t.Fatalf("decode test files: %v", err)
	}
	files := make(map[string]testFileLocation, len(payload.Items))
	for _, item := range payload.Items {
		files[item.RelativePath] = item
	}
	return files
}

func startTestScan(t *testing.T, app interface{ Handler() http.Handler }, libraryID string, expectedStatus int) scanStatusResponse {
	t.Helper()
	response := httptest.NewRecorder()
	app.Handler().ServeHTTP(response, newAuthenticatedRequest(http.MethodPost, "/api/v1/libraries/"+libraryID+"/scans", nil))
	if response.Code != expectedStatus {
		t.Fatalf("start scan: expected %d, got %d: %s", expectedStatus, response.Code, response.Body.String())
	}
	var scan scanStatusResponse
	if err := json.NewDecoder(response.Body).Decode(&scan); err != nil {
		t.Fatalf("decode started scan: %v", err)
	}
	return scan
}

func waitForScanStatus(t *testing.T, app interface{ Handler() http.Handler }, libraryID, scanID, expected string) scanStatusResponse {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		response := httptest.NewRecorder()
		app.Handler().ServeHTTP(response, newAuthenticatedRequest(http.MethodGet, "/api/v1/libraries/"+libraryID+"/scans/"+scanID, nil))
		if response.Code != http.StatusOK {
			t.Fatalf("get scan: %d: %s", response.Code, response.Body.String())
		}
		var scan scanStatusResponse
		if err := json.NewDecoder(response.Body).Decode(&scan); err != nil {
			t.Fatalf("decode scan: %v", err)
		}
		if scan.Status == expected {
			return scan
		}
		if scan.Status == "failed" || scan.Status == "cancelled" {
			t.Fatalf("scan reached unexpected terminal state: %#v", scan)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("scan %s did not reach %s", scanID, expected)
	return scanStatusResponse{}
}

func createTestLibrary(t *testing.T, app interface{ Handler() http.Handler }, name string) string {
	t.Helper()
	response := httptest.NewRecorder()
	app.Handler().ServeHTTP(response, newAuthenticatedRequest(http.MethodPost, "/api/v1/libraries", strings.NewReader(`{"name":`+strconv.Quote(name)+`}`)))
	if response.Code != http.StatusCreated {
		t.Fatalf("create test library: %d: %s", response.Code, response.Body.String())
	}
	var library struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(response.Body).Decode(&library); err != nil {
		t.Fatalf("decode test library: %v", err)
	}
	return library.ID
}

func createTestSourceInLibrary(t *testing.T, app interface{ Handler() http.Handler }, libraryID, name, locator string) string {
	t.Helper()
	response := httptest.NewRecorder()
	body := `{"name":` + strconv.Quote(name) + `,"kind":"filesystem","locator":` + strconv.Quote(locator) + `,"enabled":true}`
	app.Handler().ServeHTTP(response, newAuthenticatedRequest(http.MethodPost, "/api/v1/libraries/"+libraryID+"/sources", strings.NewReader(body)))
	if response.Code != http.StatusCreated {
		t.Fatalf("create test source: %d: %s", response.Code, response.Body.String())
	}
	var source struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(response.Body).Decode(&source); err != nil {
		t.Fatalf("decode test source: %v", err)
	}
	return source.ID
}

func TestLibraryScanWarnsAboutEmptyMediaAndStillReconciles(t *testing.T) {
	app := newTestApplication(t)
	lib := createTestLibrary(t, app, "Empty files")
	root := t.TempDir()
	source := createTestSourceInLibrary(t, app, lib, "Local", root)
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("removed.mp4", "ordinary movie")
	initial := startTestScan(t, app, lib, http.StatusAccepted)
	waitForScanStatus(t, app, lib, initial.ID, "completed")
	if err := os.Remove(filepath.Join(root, "removed.mp4")); err != nil {
		t.Fatal(err)
	}
	write("a.mp4", "")
	write("b.mkv", "")
	write("ignore.txt", "")
	write("valid.mp4", "playable movie")
	scan := startTestScan(t, app, lib, http.StatusAccepted)
	done := waitForScanStatus(t, app, lib, scan.ID, "completed")
	if done.ObservedFiles != 3 || done.HashedFiles != 1 || done.FailedFiles != 0 || done.MissingFiles != 1 || len(done.SourceErrors) != 0 || done.EmptyFiles == nil || done.EmptyFiles.Count != 2 || done.EmptyFiles.FirstRelativePath != "a.mp4" || done.EmptyFiles.SourceID != source {
		t.Fatalf("unexpected scan status: %+v", done)
	}
	files := listTestFiles(t, app, lib)
	if len(files) != 2 || !files["valid.mp4"].Available || files["removed.mp4"].Available {
		t.Fatalf("locations: %+v", files)
	}
	write("a.mp4", "actual movie bytes")
	write("b.mkv", "short")
	retry := startTestScan(t, app, lib, http.StatusAccepted)
	failed := waitForScanStatus(t, app, lib, retry.ID, "failed")
	if failed.EmptyFiles != nil || failed.FailedFiles != 1 || failed.HashedFiles != 1 {
		t.Fatalf("nonempty invalid file must fail: %+v", failed)
	}
}
