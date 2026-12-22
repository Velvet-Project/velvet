package httpapi

import (
	"net/http/httptest"
	"testing"
)

func TestLANAdvertisementAndProofAreOptIn(t *testing.T) {
	req := httptest.NewRequest("GET", "/healthz", nil)
	h := &Handler{mediaLANIPv4: "192.168.1.4", mediaInstance: "instance"}
	for _, enabled := range []bool{false, true} {
		if enabled {
			req.Header.Set("Velvet-LAN-Version", "1")
			req.Header.Set("Velvet-LAN-Probe", "1")
		}
		plan, health := httptest.NewRecorder(), httptest.NewRecorder()
		h.advertiseMediaLAN(plan, req)
		h.health(health, req)
		if health.Header().Get("Velvet-Playback-LAN") != "" || (plan.Header().Get("Velvet-Playback-LAN") == "v1 192.168.1.4 instance") != enabled || (health.Header().Get("Velvet-LAN-Instance") == "instance") != enabled {
			t.Fatal("unexpected LAN discovery")
		}
	}
	h.mediaLANIPv4 = ""
	w := httptest.NewRecorder()
	h.advertiseMediaLAN(w, req)
	if w.Header().Get("Velvet-Playback-LAN") != "" {
		t.Fatal("advertised while disabled")
	}
}
