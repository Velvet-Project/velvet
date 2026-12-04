package hardwarestall

import (
	"strings"
	"testing"
	"time"
)

const (
	renderNode = "/dev/dri/renderD128"
	cudaDevice = "0"
)

// TestBreakerRemembersTheLastPlaybackStall opens on the first stall, keeps
// its cooldown when a run already on the wedged GPU stalls too, remembers
// the last playback stall even then, and closes after the cooldown.
func TestBreakerRemembersTheLastPlaybackStall(t *testing.T) {
	now := time.Date(2026, 11, 13, 6, 4, 0, 0, time.UTC)
	breaker := New(30 * time.Minute)
	breaker.SetClock(func() time.Time { return now })
	if breaker.Open(renderNode) || breaker.Status() != "" {
		t.Fatalf("a new breaker is open: %q", breaker.Status())
	}
	if !breaker.Trip(Stall{Source: SourceGeneratedAssets, Device: renderNode, Reason: "sprite tile"}) {
		t.Fatal("the first stall did not open the breaker")
	}
	now = now.Add(10 * time.Minute)
	if breaker.Trip(Stall{Source: SourcePlayback, Device: renderNode, SessionID: "session-1",
		SceneID: "scene-1", Stage: StageFirstOutput}) {
		t.Fatal("a stall while open reopened the breaker")
	}
	state := breaker.State()
	if len(state.Open) != 1 || state.Open[0].Device != renderNode ||
		!state.Open[0].OpenUntil.Equal(time.Date(2026, 11, 13, 6, 34, 0, 0, time.UTC)) ||
		state.LastStall == nil || state.LastStall.Source != SourceGeneratedAssets ||
		state.LastPlaybackStall == nil || state.LastPlaybackStall.SessionID != "session-1" ||
		state.LastPlaybackStall.Stage != StageFirstOutput {
		t.Fatalf("state = %+v", state)
	}
	status := breaker.Status()
	if !strings.Contains(status, "Hardware decoding paused on "+renderNode) ||
		!strings.Contains(status, "playback transcodes on it use the next healthy GPU, else software, until 2026-11-13T06:34:00Z") ||
		!strings.Contains(status, "Last playback stall: session session-1, scene scene-1, first output") {
		t.Fatalf("status = %q", status)
	}
	now = now.Add(21 * time.Minute)
	if breaker.Open(renderNode) {
		t.Fatal("the breaker stayed open after its cooldown")
	}
	if state := breaker.State(); len(state.Open) != 0 || state.LastPlaybackStall == nil {
		t.Fatalf("state after the cooldown = %+v", state)
	}
}

// TestStallOnOneDeviceLeavesAnotherInUse keys the breaker by device: a
// wedged Intel render node sends only its own work to software, and an
// NVIDIA or Apple device stays usable.
func TestStallOnOneDeviceLeavesAnotherInUse(t *testing.T) {
	breaker := New(0)
	breaker.Trip(Stall{Source: SourcePlayback, Device: DeviceKey("vaapi", renderNode), Stage: StageFirstOutput})
	if !breaker.Open(DeviceKey("vaapi", renderNode)) || !breaker.Open(DeviceKey("qsv", renderNode)) {
		t.Fatal("the stalled render node is not paused for every backend on it")
	}
	if breaker.Open(DeviceKey("nvidia", cudaDevice)) || breaker.Open(DeviceKey("videotoolbox", "")) ||
		breaker.Open("/dev/dri/renderD129") {
		t.Fatal("a stall on one device paused another")
	}
	breaker.Trip(Stall{Source: SourcePlayback, Device: DeviceKey("nvidia", cudaDevice), Stage: StageMidStream})
	if state := breaker.State(); len(state.Open) != 2 || state.Open[0].Device != renderNode ||
		state.Open[1].Device != "cuda:0" {
		t.Fatalf("open devices = %+v", state.Open)
	}
	if DeviceKey("videotoolbox", "") != "videotoolbox" || DeviceKey("vaapi", " "+renderNode) != renderNode {
		t.Fatal("device keys")
	}
}

// Every vendor's device has its own key. The backend name
// and its FFmpeg hwaccel name are one device, and a CUDA index never
// collides with a Windows D3D11 adapter index, which can be another GPU.
func TestDeviceKeysAreVendorNeutralAndNeverCollide(t *testing.T) {
	for _, pair := range [][2]string{{"nvidia", "cuda"}, {"amf", "d3d11va"}, {"vaapi", "qsv"}} {
		selector := "1"
		if pair[0] == "vaapi" {
			selector = renderNode
		}
		if DeviceKey(pair[0], selector) != DeviceKey(pair[1], selector) {
			t.Fatalf("%s and %s on %s are different keys", pair[0], pair[1], selector)
		}
	}
	keys := map[string]bool{}
	for _, key := range []string{DeviceKey("nvidia", "0"), DeviceKey("amf", "0"), DeviceKey("videotoolbox", ""),
		DeviceKey("v4l2m2m", ""), DeviceKey("vaapi", renderNode), DeviceKey("nvidia", "1")} {
		if keys[key] {
			t.Fatalf("device key %q is shared by two devices", key)
		}
		keys[key] = true
	}
	breaker := New(0)
	breaker.Trip(Stall{Source: SourcePlayback, Device: DeviceKey("amf", "0")})
	if breaker.Open(DeviceKey("nvidia", "0")) || !breaker.Open(DeviceKey("d3d11va", "0")) {
		t.Fatal("a stall on D3D11 adapter 0 paused CUDA device 0, or not adapter 0 itself")
	}
}

// TestNilBreakerIsNeverOpen lets callers without a breaker skip the check.
func TestNilBreakerIsNeverOpen(t *testing.T) {
	var breaker *Breaker
	if breaker.Open(renderNode) || breaker.Trip(Stall{Device: renderNode}) || len(breaker.State().Open) != 0 {
		t.Fatal("a nil breaker opened")
	}
}

// TestPausedDeviceKeepsTheStallThatPausedIt: each paused device keeps its
// own cause; a later stall while it is open, or on another device, never
// replaces it.
func TestPausedDeviceKeepsTheStallThatPausedIt(t *testing.T) {
	breaker := New(0)
	first := Stall{Source: SourceGeneratedAssets, Device: renderNode, Trigger: TriggerStallTimeout,
		Operation: OperationStereoPreview, Media: Media{Codec: "hevc", Height: 3840, VR: true}, Timeout: 90 * time.Second}
	breaker.Trip(first)
	breaker.Trip(Stall{Source: SourcePlayback, Device: renderNode, Trigger: TriggerPlaybackMidStream,
		Operation: OperationPlaybackTranscode, Stage: StageMidStream})
	breaker.Trip(Stall{Source: SourcePlayback, Device: DeviceKey("cuda", cudaDevice), Trigger: TriggerPlaybackFirstOutput,
		Operation: OperationPlaybackTranscode, Stage: StageFirstOutput})
	state := breaker.State()
	if len(state.Open) != 2 {
		t.Fatalf("open = %+v", state.Open)
	}
	for _, device := range state.Open {
		switch device.Device {
		case renderNode:
			if device.Cause.Operation != OperationStereoPreview || device.Cause.Trigger != TriggerStallTimeout ||
				device.Cause.Media != first.Media || device.Cause.Timeout != 90*time.Second || device.Cause.At.IsZero() {
				t.Fatalf("render node cause = %+v", device.Cause)
			}
		case "cuda:" + cudaDevice:
			if device.Cause.Trigger != TriggerPlaybackFirstOutput {
				t.Fatalf("cuda cause = %+v", device.Cause)
			}
		default:
			t.Fatalf("unexpected device %q", device.Device)
		}
	}
}

func TestCooldownIsTheConfiguredOne(t *testing.T) {
	if got := New(time.Minute).Cooldown(); got != time.Minute {
		t.Fatalf("configured cooldown %s", got)
	}
	if got := New(0).Cooldown(); got != DefaultCooldown {
		t.Fatalf("default cooldown %s", got)
	}
	var breaker *Breaker
	if got := breaker.Cooldown(); got != DefaultCooldown {
		t.Fatalf("nil breaker cooldown %s", got)
	}
}
