package application_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/application"
	"github.com/Velvet-Project/velvet-server/internal/buildinfo"
	"github.com/Velvet-Project/velvet-server/internal/config"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"
)

// The probe fixture answers at once; its timeout only bounds a stuck probe.
// A probe that misses its timeout spends an attempt, so a one-second bound
// counted two attempts when a loaded host was slow to start the fixture.
func TestPendingInspectionResumesAfterRestartAndSourceReenabledWithoutAnotherScan(t *testing.T) {
	cfg := config.Config{HTTPAddress: ":8080", ShutdownTimeout: time.Second, DatabaseDriver: "postgres", DatabaseDSN: storagetest.DSN(t), LogLevel: "error",
		FFprobeConcurrency: 1, FFprobeTimeout: 30 * time.Second, BootstrapDeviceToken: testAdminDeviceToken, BootstrapDeviceScopes: []string{"catalog:read", "catalog:write"}}
	var app *application.Application
	start := func() {
		t.Helper()
		var err error
		app, err = application.NewWithOptions(context.Background(), cfg, buildinfo.Info{Version: "test"}, application.Options{IdentityResolver: adminIdentityResolver{}})
		if err != nil {
			t.Fatal(err)
		}
	}
	start()
	t.Cleanup(func() {
		if app != nil {
			_ = app.Close()
		}
	})
	libraryID := createTestLibrary(t, app, "Deferred inspection")
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "fixture.mp4"), []byte("pending inspection"), 0o600); err != nil {
		t.Fatal(err)
	}
	sourceID := createTestSourceInLibrary(t, app, libraryID, "Media", root)
	scan := startTestScan(t, app, libraryID, http.StatusAccepted)
	waitForScanStatus(t, app, libraryID, scan.ID, "completed")
	setEnabled := func(enabled bool) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"name": "Media", "kind": "filesystem", "locator": root, "enabled": enabled})
		response := httptest.NewRecorder()
		app.Handler().ServeHTTP(response, newAuthenticatedRequest(http.MethodPatch, "/api/v1/libraries/"+libraryID+"/sources/"+sourceID, strings.NewReader(string(body))))
		if response.Code != http.StatusOK {
			t.Fatalf("source update: %d %s", response.Code, response.Body.String())
		}
	}
	setEnabled(false)
	if err := app.Close(); err != nil {
		t.Fatal(err)
	}
	app = nil
	cfg.FFprobePath = writeProbeFixture(t, `{"format":{"format_name":"mp4","duration":"2.0"},"streams":[]}`)
	start()
	// Disabled sources retain their pending work but must not consume attempts.
	time.Sleep(250 * time.Millisecond)
	inspection := waitForFileInspection(t, app, libraryID, "pending")
	if inspection.AttemptCount != 0 {
		t.Fatalf("disabled source was inspected: %#v", inspection)
	}
	setEnabled(true)
	inspection = waitForFileInspection(t, app, libraryID, "completed")
	if inspection.AttemptCount != 1 {
		t.Fatalf("pending work was not resumed once: %#v", inspection)
	}
}

func TestLibraryProcessingReportsInspectionFailureAfterScanCompletes(t *testing.T) {
	probePath := filepath.Join(t.TempDir(), "ffprobe-failure")
	if err := os.WriteFile(probePath, []byte("#!/bin/sh\nexit 3\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	app := newInspectionTestApplication(t, probePath)
	libraryID := createTestLibrary(t, app, "Processing status")
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "fixture.mp4"), []byte("processing-fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	createTestSourceInLibrary(t, app, libraryID, "Media", root)
	scan := startTestScan(t, app, libraryID, http.StatusAccepted)
	waitForScanStatus(t, app, libraryID, scan.ID, "completed")
	waitForFileInspection(t, app, libraryID, "failed")
	response := httptest.NewRecorder()
	app.Handler().ServeHTTP(response, newAuthenticatedRequest(http.MethodGet, "/api/v1/libraries/"+libraryID+"/processing", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("processing: %d %s", response.Code, response.Body.String())
	}
	var result struct {
		Inspections struct{ Pending, Running, Ready, Failed int64 }
		Failures    []struct{ Kind, ID, Code, Message string }
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Inspections.Failed != 1 || result.Inspections.Pending != 0 || len(result.Failures) != 1 || result.Failures[0].Kind != "inspection" || result.Failures[0].Code != "probe_failed" || result.Failures[0].Message == "" {
		t.Fatalf("completed inventory masked failed processing: %#v", result)
	}
	other := createTestLibrary(t, app, "Other")
	response = httptest.NewRecorder()
	app.Handler().ServeHTTP(response, newAuthenticatedRequest(http.MethodGet, "/api/v1/libraries/"+other+"/processing", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("other processing: %d", response.Code)
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Inspections.Failed != 0 || len(result.Failures) != 0 {
		t.Fatal("processing leaked across libraries")
	}
	blobID := listTestFiles(t, app, libraryID)["fixture.mp4"].BlobID
	retryPath := "/processing/inspections/" + blobID + "/retry"
	response = httptest.NewRecorder()
	app.Handler().ServeHTTP(response, newAuthenticatedRequest(http.MethodPost, "/api/v1/libraries/"+other+retryPath, nil))
	if response.Code != http.StatusNotFound {
		t.Fatalf("cross-library retry: %d", response.Code)
	}
	if err := os.WriteFile(probePath, []byte("#!/bin/sh\nprintf '%s' '{\"format\":{\"format_name\":\"mp4\",\"duration\":\"1.0\"},\"streams\":[]}'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	response = httptest.NewRecorder()
	app.Handler().ServeHTTP(response, newAuthenticatedRequest(http.MethodPost, "/api/v1/libraries/"+libraryID+retryPath, nil))
	if response.Code != http.StatusAccepted {
		t.Fatalf("targeted retry: %d %s", response.Code, response.Body.String())
	}
	inspection := waitForFileInspection(t, app, libraryID, "completed")
	if inspection.AttemptCount != 1 {
		t.Fatalf("retry did not get a fresh bounded budget: %#v", inspection)
	}
}

func TestApplicationRestartResumesSameScanWithoutAnotherRequest(t *testing.T) {
	cfg := config.Config{HTTPAddress: ":8080", ShutdownTimeout: time.Second, DatabaseDriver: "postgres", DatabaseDSN: storagetest.DSN(t), LogLevel: "error",
		FFprobeConcurrency: 1, FFprobeTimeout: 30 * time.Second, BootstrapDeviceToken: testAdminDeviceToken, BootstrapDeviceScopes: []string{"catalog:read", "catalog:write"}}
	db, err := storage.Open(t.Context(), storage.Config{DSN: cfg.DatabaseDSN})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	pause := func(paused bool) {
		t.Helper()
		if err := db.SetProcessingPolicy(t.Context(), storage.ProcessingPolicy{Mode: "standard", Paused: paused}); err != nil {
			t.Fatal(err)
		}
	}
	start := func() *application.Application {
		t.Helper()
		app, err := application.NewWithOptions(context.Background(), cfg, buildinfo.Info{Version: "test"}, application.Options{IdentityResolver: adminIdentityResolver{}})
		if err != nil {
			t.Fatal(err)
		}
		return app
	}
	pause(true)
	first := start()
	library := createTestLibrary(t, first, "Interruptible library")
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "clip.mp4"), []byte("video test contents"), 0600); err != nil {
		t.Fatal(err)
	}
	createTestSourceInLibrary(t, first, library, "Media", root)
	job := startTestScan(t, first, library, http.StatusAccepted)
	waitForScanStatus(t, first, library, job.ID, "running")
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	second := start()
	defer second.Close()
	waitForScanStatus(t, second, library, job.ID, "running")
	pause(false)
	waitForScanStatus(t, second, library, job.ID, "completed")
}
