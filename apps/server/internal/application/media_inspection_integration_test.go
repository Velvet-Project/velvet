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

func TestNewBlobReceivesDurableTechnicalInspectionWithoutReprobingUnchangedMedia(t *testing.T) {
	probePath := writeProbeFixture(t, `{
  "format":{"format_name":"matroska,webm","duration":"12.345"},
  "streams":[
    {"codec_type":"video","codec_name":"hevc","width":3840,"height":1920,"avg_frame_rate":"60000/1001","tags":{"projection":"equirectangular","stereo_mode":"left_right"}},
    {"codec_type":"audio","codec_name":"aac","channels":2,"channel_layout":"stereo","tags":{"language":"eng"}}
  ]
}`)
	app := newInspectionTestApplication(t, probePath)
	capabilitiesResponse := httptest.NewRecorder()
	app.Handler().ServeHTTP(capabilitiesResponse, newAuthenticatedRequest(http.MethodGet, "/api/v1/system/info", nil))
	var capabilities struct {
		MediaInspection struct {
			Configured                   bool `json:"configured"`
			Available                    bool `json:"available"`
			MaxConcurrency               int  `json:"maxConcurrency"`
			HardwareAccelerationRequired bool `json:"hardwareAccelerationRequired"`
		} `json:"mediaInspection"`
	}
	if err := json.NewDecoder(capabilitiesResponse.Body).Decode(&capabilities); err != nil {
		t.Fatalf("decode inspection capabilities: %v", err)
	}
	if !capabilities.MediaInspection.Configured || !capabilities.MediaInspection.Available ||
		capabilities.MediaInspection.MaxConcurrency != 2 || capabilities.MediaInspection.HardwareAccelerationRequired {
		t.Fatalf("inspection capabilities were not reported honestly: %#v", capabilities.MediaInspection)
	}
	libraryID := createTestLibrary(t, app, "Inspected Collection")
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "inspected.mkv"), []byte("inspection-fixture"), 0o600); err != nil {
		t.Fatalf("write inspected media: %v", err)
	}
	createTestSourceInLibrary(t, app, libraryID, "Inspected source", root)

	first := startTestScan(t, app, libraryID, http.StatusAccepted)
	waitForScanStatus(t, app, libraryID, first.ID, "completed")
	inspection := waitForFileInspection(t, app, libraryID, "completed")
	if inspection.AttemptCount != 1 || inspection.Container != "matroska,webm" || inspection.DurationMS != 12345 {
		t.Fatalf("unexpected format inspection: %#v", inspection)
	}
	if inspection.Video.Codec != "hevc" || inspection.Video.Width != 3840 || inspection.Video.Height != 1920 || inspection.Video.FrameRate != "60000/1001" {
		t.Fatalf("unexpected video inspection: %#v", inspection.Video)
	}
	if len(inspection.Audio) != 1 || inspection.Audio[0].Codec != "aac" || inspection.Audio[0].Channels != 2 || inspection.Audio[0].Language != "eng" {
		t.Fatalf("unexpected audio inspection: %#v", inspection.Audio)
	}
	if inspection.Projection != "equirectangular" || inspection.StereoMode != "left_right" || inspection.HardwareAccelerationUsed {
		t.Fatalf("unexpected projection or hardware metadata: %#v", inspection)
	}

	second := startTestScan(t, app, libraryID, http.StatusAccepted)
	waitForScanStatus(t, app, libraryID, second.ID, "completed")
	time.Sleep(50 * time.Millisecond)
	if repeated := waitForFileInspection(t, app, libraryID, "completed"); repeated.AttemptCount != 1 {
		t.Fatalf("unchanged inspected blob was probed again: %#v", repeated)
	}
}

func TestProbeFailureIsDurableWithoutLosingInventoriedFile(t *testing.T) {
	probePath := filepath.Join(t.TempDir(), "ffprobe-failure")
	if err := os.WriteFile(probePath, []byte("#!/bin/sh\nexit 3\n"), 0o700); err != nil {
		t.Fatalf("write failing FFprobe fixture: %v", err)
	}
	app := newInspectionTestApplication(t, probePath)
	libraryID := createTestLibrary(t, app, "Failed Inspection Collection")
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "retained.mp4"), []byte("retained-after-probe-failure"), 0o600); err != nil {
		t.Fatalf("write failed inspection media: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "ignored.txt"), []byte("not-media"), 0o600); err != nil {
		t.Fatalf("write unsupported file fixture: %v", err)
	}
	createTestSourceInLibrary(t, app, libraryID, "Failed inspection source", root)

	scan := startTestScan(t, app, libraryID, http.StatusAccepted)
	waitForScanStatus(t, app, libraryID, scan.ID, "completed")
	inspection := waitForFileInspection(t, app, libraryID, "failed")
	if inspection.AttemptCount != storage.AutomaticInspectionAttemptLimit || inspection.ErrorCode != "probe_failed" ||
		inspection.ErrorMessage == "" {
		t.Fatalf("probe failure was not recorded safely: %#v", inspection)
	}
	file := listTestFiles(t, app, libraryID)["retained.mp4"]
	if !file.Available || file.BlobID == "" {
		t.Fatalf("probe failure lost the inventoried file: %#v", file)
	}
	if _, found := listTestFiles(t, app, libraryID)["ignored.txt"]; found {
		t.Fatal("unsupported extension entered the media catalog")
	}
	repeatedScan := startTestScan(t, app, libraryID, http.StatusAccepted)
	waitForScanStatus(t, app, libraryID, repeatedScan.ID, "completed")
	if repeated := waitForFileInspection(t, app, libraryID, "failed"); repeated.AttemptCount != storage.AutomaticInspectionAttemptLimit {
		t.Fatalf("unchanged uninspectable media was probed repeatedly: %#v", repeated)
	}
}

func TestProbeTimeoutIsAppliedWithoutBlockingScanCompletion(t *testing.T) {
	probePath := filepath.Join(t.TempDir(), "ffprobe-timeout")
	// Replace the shell so context cancellation can stop the timed probe immediately.
	if err := os.WriteFile(probePath, []byte("#!/bin/sh\n: > \"$0.started\"\nexec sleep 2\n"), 0o700); err != nil {
		t.Fatalf("write slow FFprobe fixture: %v", err)
	}
	// The deadline also covers path resolution. If it expires there the inspector
	// correctly defers a stalled mount instead of reporting a probe timeout.
	app := newInspectionTestApplicationWithTimeout(t, probePath, 250*time.Millisecond)
	libraryID := createTestLibrary(t, app, "Timed Inspection Collection")
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "timed.mp4"), []byte("timed-inspection"), 0o600); err != nil {
		t.Fatalf("write timed inspection media: %v", err)
	}
	createTestSourceInLibrary(t, app, libraryID, "Timed inspection source", root)

	scan := startTestScan(t, app, libraryID, http.StatusAccepted)
	waitForScanStatus(t, app, libraryID, scan.ID, "completed")
	inspection := waitForFileInspection(t, app, libraryID, "failed")
	if _, err := os.Stat(probePath + ".started"); err != nil {
		t.Fatalf("slow probe fixture never ran: %v", err)
	}
	if inspection.ErrorCode != "timeout" {
		t.Fatalf("probe timeout was not classified durably: %#v", inspection)
	}
}

func TestValidFilesFromPartiallyFailedScanAreStillInspected(t *testing.T) {
	probePath := writeProbeFixture(t, `{"format":{"format_name":"mp4","duration":"1.000"},"streams":[]}`)
	app := newInspectionTestApplication(t, probePath)
	libraryID := createTestLibrary(t, app, "Partial Inspection Collection")
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "valid.mp4"), []byte("valid-partial-inspection"), 0o600); err != nil {
		t.Fatalf("write partial inspection media: %v", err)
	}
	createTestSourceInLibrary(t, app, libraryID, "Partial local source", root)
	network := httptest.NewRecorder()
	app.Handler().ServeHTTP(network, newAuthenticatedRequest(http.MethodPost,
		"/api/v1/libraries/"+libraryID+"/sources",
		strings.NewReader(`{"name":"Partial NAS","kind":"network","locator":"smb://nas/partial","enabled":true}`)))
	if network.Code != http.StatusCreated {
		t.Fatalf("create partial network source: %d: %s", network.Code, network.Body.String())
	}

	scan := startTestScan(t, app, libraryID, http.StatusAccepted)
	waitForScanStatus(t, app, libraryID, scan.ID, "failed")
	inspection := waitForFileInspection(t, app, libraryID, "completed")
	if inspection.Container != "mp4" {
		t.Fatalf("valid file from failed scan was not inspected: %#v", inspection)
	}
}

type inspectionResponse struct {
	Status                   string `json:"status"`
	AttemptCount             int64  `json:"attemptCount"`
	Container                string `json:"container"`
	DurationMS               int64  `json:"durationMs"`
	Projection               string `json:"projection"`
	StereoMode               string `json:"stereoMode"`
	HardwareAccelerationUsed bool   `json:"hardwareAccelerationUsed"`
	ErrorCode                string `json:"errorCode"`
	ErrorMessage             string `json:"errorMessage"`
	Video                    struct {
		Codec     string `json:"codec"`
		Width     int64  `json:"width"`
		Height    int64  `json:"height"`
		FrameRate string `json:"frameRate"`
	} `json:"video"`
	Audio []struct {
		Codec         string `json:"codec"`
		Channels      int64  `json:"channels"`
		ChannelLayout string `json:"channelLayout"`
		Language      string `json:"language"`
	} `json:"audio"`
}

func waitForFileInspection(t *testing.T, app *application.Application, libraryID, expectedStatus string) inspectionResponse {
	t.Helper()
	var last inspectionResponse
	var files int
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		response := httptest.NewRecorder()
		app.Handler().ServeHTTP(response, newAuthenticatedRequest(http.MethodGet, "/api/v1/libraries/"+libraryID+"/files", nil))
		if response.Code != http.StatusOK {
			t.Fatalf("list inspected files: %d: %s", response.Code, response.Body.String())
		}
		var payload struct {
			Items []struct {
				Inspection inspectionResponse `json:"inspection"`
			} `json:"items"`
		}
		if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
			t.Fatalf("decode inspected files: %v", err)
		}
		files = len(payload.Items)
		if files == 1 {
			last = payload.Items[0].Inspection
			if last.Status == expectedStatus {
				return last
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("file inspection did not reach %s: files=%d last status=%q attempts=%d error code=%q", expectedStatus, files, last.Status, last.AttemptCount, last.ErrorCode)
	return inspectionResponse{}
}

func newInspectionTestApplication(t *testing.T, probePath string) *application.Application {
	return newInspectionTestApplicationWithTimeout(t, probePath, time.Second)
}

func newInspectionTestApplicationWithTimeout(t *testing.T, probePath string, timeout time.Duration) *application.Application {
	t.Helper()
	app, err := application.NewWithOptions(context.Background(), config.Config{
		HTTPAddress:           ":8080",
		ShutdownTimeout:       time.Second,
		DatabaseDriver:        "postgres",
		DatabaseDSN:           storagetest.DSN(t),
		LogLevel:              "info",
		FFprobePath:           probePath,
		FFprobeConcurrency:    2,
		FFprobeTimeout:        timeout,
		BootstrapDeviceToken:  testAdminDeviceToken,
		BootstrapDeviceScopes: []string{"catalog:read", "catalog:write"},
	}, buildinfo.Info{Version: "test"}, application.Options{IdentityResolver: adminIdentityResolver{}})
	if err != nil {
		t.Fatalf("create inspection application: %v", err)
	}
	t.Cleanup(func() { _ = app.Close() })
	return app
}

func writeProbeFixture(t *testing.T, output string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ffprobe-fixture")
	script := "#!/bin/sh\nprintf '%s' " + shellSingleQuote(output) + "\n"
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatalf("write FFprobe fixture: %v", err)
	}
	return path
}

func shellSingleQuote(value string) string {
	quoted := "'"
	for _, character := range value {
		if character == '\'' {
			quoted += "'\\''"
		} else {
			quoted += string(character)
		}
	}
	return quoted + "'"
}
