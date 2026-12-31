package playback

import (
	"context"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// networkCatalog adds a network cap memory to the direct-play catalog.
type networkCatalog struct {
	*directPlayCatalog
	mu   sync.Mutex
	caps map[string]storage.PlaybackNetworkCap
	log  []string
}

func (catalog *networkCatalog) ActivePlaybackNetworkCap(_ context.Context, device string,
	_ time.Time) (storage.PlaybackNetworkCap, bool, error) {
	catalog.mu.Lock()
	defer catalog.mu.Unlock()
	record, found := catalog.caps[device]
	return record, found, nil
}

func (catalog *networkCatalog) RecordPlaybackNetworkDownshift(_ context.Context, owner, device string, bitrate int64,
	_ time.Time) error {
	return catalog.set(device, owner, bitrate, "down")
}

func (catalog *networkCatalog) UpdatePlaybackNetworkCap(_ context.Context, device string, bitrate int64, _ time.Time) error {
	return catalog.set(device, "", bitrate, "update")
}

func (catalog *networkCatalog) ClearPlaybackNetworkCap(_ context.Context, device string) error {
	return catalog.set(device, "", 0, "clear")
}

func (catalog *networkCatalog) set(device, owner string, bitrate int64, what string) error {
	catalog.mu.Lock()
	defer catalog.mu.Unlock()
	if catalog.caps == nil {
		catalog.caps = map[string]storage.PlaybackNetworkCap{}
	}
	if bitrate > 0 {
		record := catalog.caps[device]
		if owner != "" {
			record.OwnerDigest = owner
		}
		record.DeviceKey, record.Bitrate = device, bitrate
		catalog.caps[device] = record
	} else {
		delete(catalog.caps, device)
	}
	catalog.log = append(catalog.log, what)
	return nil
}

var _ NetworkCapMemory = (*networkCatalog)(nil)

var deviceA, deviceB = strings.Repeat("a", 64), strings.Repeat("b", 64)

func h264Flat(id string, width, height, bitrate int64) storage.Rendition {
	return storage.Rendition{ID: id, BlobID: "blob-" + id, Container: "mp4", VideoCodec: "h264", AudioCodec: "aac",
		Width: width, Height: height, Bitrate: bitrate, DurationMS: 60_000, FrameRate: "30/1"}
}

func networkService(presentation storage.Presentation, renditions ...storage.Rendition) (*Service, *networkCatalog) {
	catalog := &networkCatalog{directPlayCatalog: &directPlayCatalog{presentation: presentation, renditions: renditions}}
	service := New(catalog, noAccelerators{})
	service.SetDelivery(startedDelivery{})
	return service, catalog
}

func networkRequest(device string, shift *NetworkShift) Request {
	return Request{ClientXRMode: "theater", Capabilities: webCapabilities(3840, 2160, "h264"), DeviceKey: device,
		OwnerSubjectDigest: testOwner, Network: shift}
}

func resolveNetwork(t *testing.T, service *Service, request Request) Plan {
	t.Helper()
	result, err := service.Resolve(context.Background(), "scene", request)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestADownshiftPicksASmallerVersionThatDirectPlaysAndTheDeviceKeepsTheCap(t *testing.T) {
	service, catalog := networkService(flatPresentation(), h264Flat("r4k", 3840, 2160, 40_000_000),
		h264Flat("r1080", 1920, 1080, 6_000_000))
	if first := resolveNetwork(t, service, networkRequest(deviceA, nil)); first.Rendition.ID != "r4k" || first.NetworkCap != nil {
		t.Fatalf("before buffering: %s %+v", first.Rendition.ID, first.NetworkCap)
	}
	down := resolveNetwork(t, service, networkRequest(deviceA, &NetworkShift{Action: NetworkDown, SessionBitrate: 40_000_000}))
	if down.Rendition.ID != "r1080" || down.Intent != IntentDirect || down.NetworkCap == nil ||
		*down.NetworkCap != (NetworkCap{Bitrate: 20_000_000, CanStepUp: true}) ||
		!slices.Contains(down.ReasonCodes, ReasonNetworkDownshift) {
		t.Fatalf("down: %s %s %+v %v", down.Rendition.ID, down.Intent, down.NetworkCap, down.ReasonCodes)
	}
	if catalog.caps[deviceA].Bitrate != 20_000_000 || !slices.Equal(catalog.log, []string{"down"}) {
		t.Fatalf("memory = %v %v", catalog.caps, catalog.log)
	}
	if next := resolveNetwork(t, service, networkRequest(deviceA, nil)); next.Rendition.ID != "r1080" || next.NetworkCap == nil ||
		next.NetworkCap.Bitrate != 20_000_000 {
		t.Fatalf("next plan on the device: %s %+v", next.Rendition.ID, next.NetworkCap)
	}
	otherAccount := networkRequest(deviceA, nil)
	otherAccount.OwnerSubjectDigest = strings.Repeat("c", 64)
	download := networkRequest(deviceA, nil)
	download.DownloadLifetime = time.Hour
	for name, request := range map[string]Request{
		"another device":  networkRequest(deviceB, nil),
		"another account": otherAccount,
		"download":        download,
	} {
		t.Run(name, func(t *testing.T) {
			plan := resolveNetwork(t, service, request)
			if plan.Rendition.ID != "r4k" || plan.NetworkCap != nil {
				t.Fatalf("plan = %s, cap %+v", plan.Rendition.ID, plan.NetworkCap)
			}
		})
	}
	if len(catalog.recorded) < 2 || !slices.Contains(catalog.recorded[1].ReasonCodes, ReasonNetworkDownshift) {
		t.Fatalf("recorded playback plans = %v", catalog.recorded)
	}
}

func TestStoredNetworkCapAboveThePlanBitrateDoesNotAddADownshiftReason(t *testing.T) {
	service, catalog := networkService(flatPresentation(), h264Flat("r1080", 1920, 1080, 6_000_000))
	catalog.caps = map[string]storage.PlaybackNetworkCap{
		deviceA: {DeviceKey: deviceA, OwnerDigest: testOwner, Bitrate: 10_000_000},
	}
	plan := resolveNetwork(t, service, networkRequest(deviceA, nil))
	if plan.Intent != IntentDirect || plan.NetworkCap == nil || *plan.NetworkCap != (NetworkCap{Bitrate: 10_000_000}) ||
		slices.Contains(plan.ReasonCodes, ReasonNetworkDownshift) {
		t.Fatalf("plan intent = %s, cap = %+v, reasons = %v", plan.Intent, plan.NetworkCap, plan.ReasonCodes)
	}
}

func TestDolbyVisionProbeDoesNotMarkAnUnchangedPlanAsDownshifted(t *testing.T) {
	files := newDolbyVisionFiles(t.TempDir())
	dolby := unprobedDolbyVision(t, files.root, "dv")
	dolby.Bitrate = 8_000_000
	service, catalog := networkService(flatPresentation(), h264Flat("sdr", 1920, 1080, 6_000_000), dolby)
	catalog.caps = map[string]storage.PlaybackNetworkCap{
		deviceA: {DeviceKey: deviceA, OwnerDigest: testOwner, Bitrate: 10_000_000},
	}
	service.SetDolbyVisionProbe(files, func(context.Context, *os.File) (storage.DolbyVisionConfiguration, error) {
		return storage.DolbyVisionConfiguration{Profile: 8, Level: 6, Compatibility: 1}, nil
	})
	request := dolbyVisionRequest()
	request.DeviceKey, request.OwnerSubjectDigest = deviceA, testOwner
	plan := resolveNetwork(t, service, request)
	if plan.Rendition.ID != dolby.ID || plan.Intent != IntentDirect ||
		plan.NetworkCap == nil || *plan.NetworkCap != (NetworkCap{Bitrate: 10_000_000}) ||
		slices.Contains(plan.ReasonCodes, ReasonNetworkDownshift) {
		t.Fatalf("plan = %s %s, cap = %+v, reasons = %v", plan.Rendition.ID, plan.Intent, plan.NetworkCap, plan.ReasonCodes)
	}
}

func TestNetworkCapThatChangesTheVersionAddsADownshiftReason(t *testing.T) {
	large := h264Flat("r4k", 3840, 2160, 8_000_000)
	small := h264Flat("r1440", 2560, 1440, 6_000_000)
	large.VideoCodec, small.VideoCodec = "hevc", "hevc"
	service, catalog := networkService(flatPresentation(), large, small)
	request := networkRequest(deviceA, nil)
	if uncapped := resolveNetwork(t, service, request); uncapped.Rendition.ID != large.ID {
		t.Fatalf("uncapped rendition = %s, want %s", uncapped.Rendition.ID, large.ID)
	}
	catalog.caps = map[string]storage.PlaybackNetworkCap{
		deviceA: {DeviceKey: deviceA, OwnerDigest: testOwner, Bitrate: 10_000_000},
	}
	plan := resolveNetwork(t, service, request)
	if plan.Rendition.ID != small.ID || !slices.Contains(plan.ReasonCodes, ReasonNetworkDownshift) {
		t.Fatalf("capped rendition = %s, reasons = %v, want %s with a downshift reason",
			plan.Rendition.ID, plan.ReasonCodes, small.ID)
	}
}

func TestAMeasuredDownshiftSizesTheTranscodeAndAPinnedVersionOnlyLosesBitrate(t *testing.T) {
	service, _ := networkService(flatPresentation(), h264Flat("r4k", 3840, 2160, 40_000_000))
	shift := &NetworkShift{Action: NetworkDown, SessionBitrate: 40_000_000, MeasuredBitrate: 10_000_000}
	auto := resolveNetwork(t, service, networkRequest("", shift))
	if auto.Streams.Video.Action != transcode.ActionTranscode || auto.Streams.ExpectedHeight != 1080 ||
		auto.Streams.BitrateBudget != 8_000_000 || auto.NetworkCap == nil || auto.NetworkCap.Bitrate != 8_000_000 {
		t.Fatalf("auto: %s %dp budget %d cap %+v", auto.Streams.Video.Action, auto.Streams.ExpectedHeight,
			auto.Streams.BitrateBudget, auto.NetworkCap)
	}
	if !slices.Contains(auto.ReasonCodes, ReasonNetworkDownshift) ||
		slices.Contains(auto.ReasonCodes, transcode.ReasonTranscodeResolutionLimited) ||
		slices.Contains(auto.Streams.ReasonCodes, transcode.ReasonTranscodeResolutionLimited) {
		t.Fatalf("network sizing reasons = %v, stream reasons = %v", auto.ReasonCodes, auto.Streams.ReasonCodes)
	}
	pinned := networkRequest("", shift)
	pinned.RenditionID = "r4k"
	withAlternative, _ := networkService(flatPresentation(), h264Flat("r4k", 3840, 2160, 40_000_000),
		h264Flat("r1080", 1920, 1080, 6_000_000))
	kept := resolveNetwork(t, withAlternative, pinned)
	if kept.Rendition.ID != "r4k" || kept.Streams.ExpectedHeight != 2160 || kept.Streams.BitrateBudget != 8_000_000 {
		t.Fatalf("pinned: %s %dp budget %d", kept.Rendition.ID, kept.Streams.ExpectedHeight, kept.Streams.BitrateBudget)
	}
}

func TestAStepUpDoublesTheCapAndRemovesItAtTheVersionsBitrate(t *testing.T) {
	service, catalog := networkService(flatPresentation(), h264Flat("r4k", 3840, 2160, 40_000_000),
		h264Flat("r1080", 1920, 1080, 6_000_000))
	catalog.caps = map[string]storage.PlaybackNetworkCap{
		deviceA: {DeviceKey: deviceA, OwnerDigest: testOwner, Bitrate: 5_000_000},
	}
	up := resolveNetwork(t, service, networkRequest(deviceA, &NetworkShift{Action: NetworkUp, SessionBitrate: 5_000_000}))
	if up.Rendition.ID != "r1080" || up.NetworkCap == nil || *up.NetworkCap != (NetworkCap{Bitrate: 10_000_000, CanStepUp: true}) ||
		catalog.caps[deviceA].Bitrate != 10_000_000 {
		t.Fatalf("doubled: %s %+v memory %v", up.Rendition.ID, up.NetworkCap, catalog.caps)
	}
	catalog.caps[deviceA] = storage.PlaybackNetworkCap{DeviceKey: deviceA, OwnerDigest: testOwner, Bitrate: 20_000_000}
	removed := resolveNetwork(t, service, networkRequest(deviceA, &NetworkShift{Action: NetworkUp, SessionBitrate: 6_000_000}))
	if removed.Rendition.ID != "r4k" || removed.NetworkCap != nil || slices.Contains(removed.ReasonCodes, ReasonNetworkDownshift) {
		t.Fatalf("removed: %s %+v %v", removed.Rendition.ID, removed.NetworkCap, removed.ReasonCodes)
	}
	if _, found := catalog.caps[deviceA]; found {
		t.Fatalf("memory kept a removed cap: %v", catalog.caps)
	}
}

func TestVRDownshiftsReduceBitrateBeforeReducingResolution(t *testing.T) {
	large := h264Flat("vr6k", 5760, 2880, 30_000_000)
	larger := h264Flat("vr8k", 8192, 4096, 60_000_000)
	small := h264Flat("vr-small", 1080, 540, 3_000_000)
	service, _ := networkService(vrPresentation(), large, larger, small)
	request := networkRequest(deviceA, &NetworkShift{Action: NetworkDown, FromRenditionID: large.ID,
		SessionBitrate: 6_000_000, Immersive: true})
	request.Capabilities = webCapabilities(8192, 4096, "h264")
	request.Capabilities.MaxH264Level = 62
	down := resolveNetwork(t, service, request)
	if down.NetworkCap == nil || down.NetworkCap.Bitrate != NetworkFloorVR || down.Rendition.ID != large.ID ||
		down.Streams.ExpectedWidth != 5760 || down.Streams.ExpectedHeight != 2880 || down.Streams.BitrateBudget != NetworkFloorVR {
		t.Fatalf("bitrate-only shift: %s, cap %+v, %dx%d, budget %d", down.Rendition.ID, down.NetworkCap,
			down.Streams.ExpectedWidth, down.Streams.ExpectedHeight, down.Streams.BitrateBudget)
	}
	request.Network.SessionBitrate = deliveredBitrate(down.Streams, down.Rendition.Bitrate)
	emergency := resolveNetwork(t, service, request)
	if emergency.NetworkCap == nil || emergency.NetworkCap.Bitrate != 2_000_000 ||
		emergency.Streams.ExpectedWidth != 1080 || emergency.Streams.BitrateBudget != 2_000_000 {
		t.Fatalf("stall at the VR floor: %s, cap %+v, width %d, budget %d", emergency.Rendition.ID, emergency.NetworkCap,
			emergency.Streams.ExpectedWidth, emergency.Streams.BitrateBudget)
	}
	request.Network = nil
	if resumed := resolveNetwork(t, service, request); resumed.Streams.ExpectedWidth != 1080 || resumed.NetworkCap == nil ||
		resumed.NetworkCap.Bitrate != emergency.NetworkCap.Bitrate {
		t.Fatalf("resumed after fallback: %s, cap %+v", resumed.Rendition.ID, resumed.NetworkCap)
	}
}

func TestEmergencyVRCapRetriesFullFrameWithoutRewritingRouteMemory(t *testing.T) {
	source := h264Flat("vr", 3840, 1920, 30_000_000)
	service, catalog := networkService(vrPresentation(), source)
	request := networkRequest(deviceA, nil)
	request.NetworkRoute = "wifi"
	key := request.networkCapKey()
	record := storage.PlaybackNetworkCap{DeviceKey: key, OwnerDigest: testOwner, Bitrate: networkEmergencyFloorVR,
		DownshiftedAt: time.Now().Add(-time.Minute)}
	catalog.caps = map[string]storage.PlaybackNetworkCap{key: record}
	if plan := resolveNetwork(t, service, request); plan.Streams.ExpectedWidth != networkEmergencyVRWidth {
		t.Fatalf("immediate retry lost emergency limit: %d", plan.Streams.ExpectedWidth)
	}
	record.DownshiftedAt = time.Now().Add(-vrEmergencyRetryAfter)
	catalog.caps[key] = record
	probe := resolveNetwork(t, service, request)
	if probe.NetworkCap == nil || probe.NetworkCap.Bitrate != NetworkFloorVR || !probe.NetworkCap.CanStepUp ||
		probe.Streams.ExpectedWidth != source.Width || probe.Streams.BitrateBudget != NetworkFloorVR {
		t.Fatalf("probe: %+v, width %d, budget %d", probe.NetworkCap, probe.Streams.ExpectedWidth, probe.Streams.BitrateBudget)
	}
	if catalog.caps[key] != record || len(catalog.log) != 0 {
		t.Fatalf("probe changed network memory: %v", catalog.log)
	}

	flat, flatCatalog := networkService(flatPresentation(), source)
	flatCatalog.caps = catalog.caps
	if plan := resolveNetwork(t, flat, request); plan.NetworkCap == nil || plan.NetworkCap.Bitrate != record.Bitrate {
		t.Fatalf("flat playback inherited the VR probe: %+v", plan.NetworkCap)
	}
	limited := request
	limited.Capabilities.MaxBitrate = 2_500_000
	if plan := resolveNetwork(t, service, limited); plan.Streams.BitrateBudget > limited.Capabilities.MaxBitrate {
		t.Fatalf("probe exceeded client budget: %d", plan.Streams.BitrateBudget)
	}
	request.Network = &NetworkShift{Action: NetworkUp, Immersive: true, SessionBitrate: record.Bitrate}
	if plan := resolveNetwork(t, service, request); plan.NetworkCap == nil || plan.NetworkCap.Bitrate != NetworkFloorVR {
		t.Fatalf("emergency stream skipped a step: %+v", plan.NetworkCap)
	}
	catalog.caps[key] = record
	request.Network.SessionBitrate = deliveredBitrate(probe.Streams, probe.Rendition.Bitrate)
	if plan := resolveNetwork(t, service, request); plan.NetworkCap == nil || plan.NetworkCap.Bitrate != NetworkFloorVR*2 {
		t.Fatalf("probe could not step up: %+v", plan.NetworkCap)
	}
	catalog.caps[key] = record
	request.Network.Action = NetworkDown
	if plan := resolveNetwork(t, service, request); plan.NetworkCap == nil || plan.NetworkCap.Bitrate != networkEmergencyFloorVR ||
		plan.Streams.ExpectedWidth != networkEmergencyVRWidth {
		t.Fatalf("failed probe did not return to emergency: %+v", plan.NetworkCap)
	}
}

func TestSessionBitrateIsTheConversionsTargetElseTheFiles(t *testing.T) {
	converted := storage.PlaybackSession{Intent: "transcode", Bitrate: 40_000_000,
		StreamPlanJSON: `{"video":{"action":"transcode"},"expectedBitrate":7000000,"expectedAudioBitrate":640000}`}
	copied := storage.PlaybackSession{Intent: "direct", Bitrate: 40_000_000, StreamPlanJSON: `{"video":{"action":"copy"}}`}
	if got := SessionBitrate(converted); got != 7_640_000 {
		t.Fatalf("converted = %d", got)
	}
	if got := SessionBitrate(copied); got != 40_000_000 {
		t.Fatalf("copied = %d", got)
	}
	if !SessionImmersive(storage.PlaybackSession{ViewMode: "viewport_2d", Projection: "equirectangular_180",
		StereoLayout: "side_by_side"}) || SessionImmersive(storage.PlaybackSession{ViewMode: "derived_2d",
		Projection: "equirectangular_180", StereoLayout: "side_by_side"}) {
		t.Fatal("immersive sessions misread")
	}
}

func TestANetworkShiftIsValidated(t *testing.T) {
	service, _ := networkService(flatPresentation(), h264Flat("r4k", 3840, 2160, 40_000_000))
	for _, shift := range []*NetworkShift{
		{Action: "sideways"},
		{Action: NetworkDown, SessionBitrate: -1},
		{Action: NetworkDown, MeasuredBitrate: -1},
		{Action: NetworkUp, SessionBitrate: 1_000_000_000_001},
		{Action: NetworkDown, MeasuredBitrate: 1_000_000_000_001},
	} {
		if _, err := service.Resolve(context.Background(), "scene", networkRequest("", shift)); err != ErrInvalidRequest {
			t.Fatalf("%+v: %v", shift, err)
		}
	}
}

func TestNetworkSizingPreservesThePolicyResolutionReason(t *testing.T) {
	service, _ := networkService(flatPresentation(), h264Flat("r4k", 3840, 2160, 40_000_000))
	for _, rule := range []struct {
		policy, height int64
		limited        bool
	}{
		{policy: 1440, height: 1080},
		{policy: 720, height: 720, limited: true},
	} {
		request := networkRequest("", &NetworkShift{Action: NetworkDown, SessionBitrate: 40_000_000, MeasuredBitrate: 10_000_000})
		request.Capabilities.PolicyMaxTranscodeHeight = rule.policy
		plan := resolveNetwork(t, service, request)
		if plan.Streams.ExpectedHeight != rule.height ||
			!slices.Contains(plan.ReasonCodes, ReasonNetworkDownshift) ||
			slices.Contains(plan.ReasonCodes, transcode.ReasonTranscodeResolutionLimited) != rule.limited {
			t.Fatalf("policy %dp: got %dp with reasons %v", rule.policy, plan.Streams.ExpectedHeight, plan.ReasonCodes)
		}
	}
}

func TestNetworkDownshiftFitsTheDerived2DOutputAfterTheCrop(t *testing.T) {
	stereo := h264Flat("stereo", 8192, 4096, 40_000_000)
	stereo.FrameRate = "60/1"
	service, _ := networkService(vrPresentation(), stereo)
	request := networkRequest("", &NetworkShift{Action: NetworkDown, SessionBitrate: 16_000_000})
	request.Capabilities = webCapabilities(8192, 4096, "h264")
	request.Capabilities.VRViewModes = nil
	request.Capabilities.MaxH264Level = 51
	plan := resolveNetwork(t, service, request)
	if plan.Presentation.ViewMode != ViewModeDerived2D || plan.Streams.ExpectedWidth != 2160 ||
		plan.Streams.ExpectedHeight != 1080 || plan.Streams.BitrateBudget != 8_000_000 ||
		!slices.Contains(plan.ReasonCodes, ReasonNetworkDownshift) ||
		slices.Contains(plan.ReasonCodes, transcode.ReasonTranscodeResolutionLimited) {
		t.Fatalf("downshifted derived 2D: %s %dx%d at %d bit/s, reasons %v", plan.Presentation.ViewMode,
			plan.Streams.ExpectedWidth, plan.Streams.ExpectedHeight, plan.Streams.BitrateBudget, plan.ReasonCodes)
	}
}

func TestPlaybackNetworkCapIsScopedToRoute(t *testing.T) {
	svc := &Service{networkCaps: &networkCatalog{}}
	ctx := context.Background()
	r := Request{DeviceKey: deviceA, OwnerSubjectDigest: testOwner}
	for i, route := range []string{"", "cellular", "wifi", "lan", "wired", "gateway"} {
		r.NetworkRoute = route
		if got := svc.storedNetworkCap(ctx, r).Bitrate; got != 0 {
			t.Fatalf("carried %d onto %q", got, route)
		}
		svc.rememberNetworkCap(ctx, r, networkPlan{bitrate: int64(i+1) * 1_000_000, downshift: true})
	}
	for i, route := range []string{"", "cellular", "wifi", "lan", "wired", "gateway"} {
		r.NetworkRoute = route
		if got := svc.storedNetworkCap(ctx, r).Bitrate; got != int64(i+1)*1_000_000 {
			t.Fatalf("lost cap for %q: %d", route, got)
		}
	}
	r.NetworkRoute = "unrecognized"
	if r.networkCapKey() != deviceA {
		t.Fatal("unbounded route")
	}
	r.NetworkRoute = "lan"
	r.OwnerSubjectDigest = strings.Repeat("b", 64)
	if svc.storedNetworkCap(ctx, r).Bitrate != 0 {
		t.Fatal("shared across owners")
	}
	r.DeviceKey = ""
	if r.networkCapKey() != "" {
		t.Fatal("invented an installation")
	}
}
