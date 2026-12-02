package httpapi_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/generatedassets"
	"github.com/Velvet-Project/velvet-server/internal/httpapi"
)

// mediaDevicesJobsStub reports fixed media devices and records re-probe requests.
type mediaDevicesJobsStub struct {
	httpapi.JobService
	devices  []generatedassets.DeviceReport
	lostErr  error
	reprobed int
}

func (stub mediaDevicesJobsStub) MediaDevices(context.Context) ([]generatedassets.DeviceReport, error) {
	return stub.devices, nil
}

func (stub *mediaDevicesJobsStub) ReprobeMediaDevices(context.Context) error {
	stub.reprobed++
	return nil
}

func (stub *mediaDevicesJobsStub) LostMediaDevices(context.Context) ([]generatedassets.LostDevice, error) {
	return []generatedassets.LostDevice{{Key: "pci:0000:01:00.0/10de:2684", Backend: "nvidia",
		LastSeen: time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)}}, stub.lostErr
}

// The device page reports the encoder mode a GPU encode passed
// its probe in and every mode that failed with its reason code (additive
// fields), and omits both on a graph without them.
func TestMediaDevicesReportTheProvenEncoderMode(t *testing.T) {
	jobs := mediaDevicesJobsStub{devices: []generatedassets.DeviceReport{{DeviceID: "qsv-igpu", Backend: "qsv",
		RuntimeSelector: "/dev/dri/renderD128", Allowed: true, Graphs: []generatedassets.GraphReport{
			{Operation: "playback_transcode", Decode: "gpu", Scale: "gpu", Crop: "none", Encode: "gpu",
				Encoder: "h264_qsv", Probe: "passed", EncodeMode: "low_power_on",
				EncodeModeFailures: []generatedassets.EncodeModeFailure{{Mode: "default", Reason: "encoder_open_failed"}}},
			{Operation: "sprite_tile", Decode: "gpu", Scale: "gpu", Crop: "none", Encode: "cpu", Encoder: "mjpeg",
				Probe: "passed"},
		}}}}
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser,
			Subject: "media-admin", Roles: []string{"admin"}}},
		Audit: acceptingAuditStore{}, Jobs: &jobs,
	})
	body := performJSONRequest(t, handler.Routes(), http.MethodGet, "/api/v1/system/media-devices", nil, http.StatusOK)
	lost, _ := body["lostDevices"].([]any)
	if len(lost) != 1 {
		t.Fatalf("lostDevices = %#v, want one lost GPU", body["lostDevices"])
	}
	device := lost[0].(map[string]any)
	if device["key"] != "pci:0000:01:00.0/10de:2684" || device["backend"] != "nvidia" ||
		device["lastSeenAt"] != "2026-12-01T08:00:00Z" {
		t.Fatalf("lost device = %#v", device)
	}
	graphs := body["items"].([]any)[0].(map[string]any)["graphs"].([]any)
	playback, sprite := graphs[0].(map[string]any), graphs[1].(map[string]any)
	failures, _ := playback["encodeModeFailures"].([]any)
	if playback["encodeMode"] != "low_power_on" || len(failures) != 1 ||
		failures[0].(map[string]any)["mode"] != "default" ||
		failures[0].(map[string]any)["reason"] != "encoder_open_failed" {
		t.Fatalf("playback graph = %#v", playback)
	}
	if _, present := sprite["encodeMode"]; present {
		t.Fatalf("a CPU-encoded graph reports an encoder mode: %#v", sprite)
	}
	if _, present := sprite["encodeModeFailures"]; present {
		t.Fatalf("a CPU-encoded graph reports mode failures: %#v", sprite)
	}
}

func TestMediaDevicesRemainAvailableWhenLostDeviceSensingFails(t *testing.T) {
	jobs := &mediaDevicesJobsStub{
		devices: []generatedassets.DeviceReport{{DeviceID: "cpu", Backend: "cpu"}},
		lostErr: errors.New("GPU sensing unavailable"),
	}
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser,
			Subject: "media-admin", Roles: []string{"admin"}}},
		Audit: acceptingAuditStore{}, Jobs: jobs,
	})
	body := performJSONRequest(t, handler.Routes(), http.MethodGet, "/api/v1/system/media-devices", nil, http.StatusOK)
	if lost, ok := body["lostDevices"].([]any); !ok || len(lost) != 0 {
		t.Errorf("lostDevices = %#v; want an empty array", body["lostDevices"])
	}
	items, _ := body["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["deviceId"] != "cpu" {
		t.Errorf("items = %#v; want the reported CPU", body["items"])
	}
}

func TestMediaDeviceReprobeRequiresManageCatalog(t *testing.T) {
	jobs := &mediaDevicesJobsStub{}
	for _, tc := range []struct {
		role         string
		wantStatus   int
		wantReprobes int
	}{
		{role: "admin", wantStatus: http.StatusAccepted, wantReprobes: 1},
		{role: "viewer", wantStatus: http.StatusForbidden, wantReprobes: 0},
	} {
		t.Run(tc.role, func(t *testing.T) {
			handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
				Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser,
					Subject: "media-" + tc.role, Roles: []string{tc.role}}},
				Audit: acceptingAuditStore{}, Jobs: jobs,
			})
			before := jobs.reprobed
			performJSONRequest(t, handler.Routes(), http.MethodPost, "/api/v1/system/media-devices/probes", nil, tc.wantStatus)
			if got := jobs.reprobed - before; got != tc.wantReprobes {
				t.Fatalf("re-probe calls = %d, want %d", got, tc.wantReprobes)
			}
		})
	}
}
