package playback

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// Network shift actions a client sends with a plan request.
const (
	NetworkDown = "down"
	NetworkUp   = "up"
)

// ReasonNetworkDownshift marks a plan whose bitrate or version is affected by a network cap.
const ReasonNetworkDownshift = "network_downshift"

// NetworkShift is a client's buffering report (down) or step-up ask (up) about its current session.
type NetworkShift struct {
	Action string
	// FromRenditionID is the rendition the current session plays.
	FromRenditionID string
	// SessionBitrate is the bitrate the current session sends, in bits/s.
	SessionBitrate int64
	// MeasuredBitrate is the client's measured throughput in bits/s, or zero if unknown.
	MeasuredBitrate int64
	// Immersive selects the floor for a current session that sends the VR frame.
	Immersive bool
}

// NetworkCap is the bitrate cap a plan was made under.
type NetworkCap struct {
	Bitrate   int64
	CanStepUp bool
}

// Keep emergency VR resolution through immediate retries, then probe the
// full-frame floor on new plans without changing the remembered route cap.
const vrEmergencyRetryAfter = 5 * time.Minute

// NetworkCapMemory remembers each device's cap until storage.PlaybackNetworkCapLifetime after its last downshift.
type NetworkCapMemory interface {
	ActivePlaybackNetworkCap(context.Context, string, time.Time) (storage.PlaybackNetworkCap, bool, error)
	RecordPlaybackNetworkDownshift(context.Context, string, string, int64, time.Time) error
	UpdatePlaybackNetworkCap(context.Context, string, int64, time.Time) error
	ClearPlaybackNetworkCap(context.Context, string) error
}

var _ NetworkCapMemory = (*storage.Database)(nil)

// SessionBitrate is what a session sends: a conversion's video target with its audio, else the file's bitrate.
func SessionBitrate(session storage.PlaybackSession) int64 {
	return deliveredBitrate(playbackStreamPlan(session), session.Bitrate)
}

// SessionImmersive reports whether a session delivers the full VR frame.
func SessionImmersive(session storage.PlaybackSession) bool {
	presentation := storage.Presentation{Projection: session.Projection, StereoLayout: session.StereoLayout}
	return immersiveOutput(presentation, ViewMode(session.ViewMode))
}

func deliveredBitrate(streams transcode.Plan, renditionBitrate int64) int64 {
	if streams.Video.Action == transcode.ActionTranscode && streams.ExpectedBitrate > 0 {
		return streams.ExpectedBitrate + max(streams.ExpectedAudioBitrate, 0)
	}
	return renditionBitrate
}

// networkPlan is the requested cap and the bitrate and version that would play without it.
type networkPlan struct {
	bitrate, uncapped      int64
	uncappedRenditionID    string
	preferredVRRenditionID string
	downshift, stepUp      bool
}

// networkPlanFor resolves a shift of the current session or uses the device's stored cap.
func (service *Service) networkPlanFor(ctx context.Context, graph storage.CanonicalSceneGraph, request Request,
	blocks map[storage.DirectPlayFailureKey]blockedCopy) networkPlan {
	record := service.storedNetworkCap(ctx, request)
	stored := record.Bitrate
	shift := request.Network
	if stored <= 0 && shift == nil {
		return networkPlan{}
	}
	network := networkPlan{bitrate: stored}
	network.compareUncapped(graph, request, blocks)
	if stored > 0 && stored < NetworkFloorVR && network.preferredVRRenditionID != "" &&
		!record.DownshiftedAt.IsZero() && time.Since(record.DownshiftedAt) >= vrEmergencyRetryAfter {
		// An explicit up from an emergency stream still takes just one step.
		// A stream already playing the probe can advance beyond it.
		if shift == nil || (shift.Action == NetworkUp && shift.SessionBitrate > stored) {
			network.bitrate = NetworkFloorVR
		}
	}
	switch {
	case shift == nil:
	case shift.Action == NetworkDown:
		network.bitrate = DownshiftCap(shift.SessionBitrate, shift.MeasuredBitrate, shift.Immersive)
		network.downshift = true
	default:
		current := network.bitrate
		if current <= 0 {
			current = shift.SessionBitrate
		}
		network.bitrate = StepUpCap(current, network.uncapped)
		network.stepUp = stored > 0
	}
	return network
}

func (network *networkPlan) compareUncapped(graph storage.CanonicalSceneGraph, request Request,
	blocks map[storage.DirectPlayFailureKey]blockedCopy) {
	network.uncapped, network.uncappedRenditionID, network.preferredVRRenditionID = 0, "", ""
	if selected, ok := bestVersionForRequest(graph, request, blocks); ok {
		network.uncapped = deliveredBitrate(selected.streams, selected.rendition.Bitrate)
		network.uncappedRenditionID = selected.rendition.ID
		if immersiveOutput(selected.presentation, selected.viewMode) {
			network.preferredVRRenditionID = selected.rendition.ID
		}
	}
	if shift := request.Network; shift != nil && shift.Action == NetworkDown && shift.Immersive && shift.FromRenditionID != "" {
		network.preferredVRRenditionID = shift.FromRenditionID
	}
}

// apply bounds the bitrate and sets the network size limit for automatic version selection.
func (network networkPlan) apply(request Request) Request {
	if network.bitrate <= 0 {
		return request
	}
	request.Capabilities.MaxBitrate = transcode.MinLimit(request.Capabilities.MaxBitrate, network.bitrate)
	if request.RenditionID == "" {
		request.networkLimits.flatHeight = NetworkFlatHeight(network.bitrate)
		if network.bitrate < NetworkFloorVR {
			request.networkLimits.vrWidth = networkEmergencyVRWidth
		}
	}
	return request
}

// A fixed vocabulary keeps the number of buckets bounded and never persists an address,
// SSID or client-supplied identifier. Older clients keep the original key.
func (r Request) networkCapKey() string {
	switch r.NetworkRoute {
	case "lan", "wifi", "cellular", "wired", "gateway":
		if r.DeviceKey != "" {
			sum := sha256.Sum256([]byte("velvet-network-v1\x00" + r.DeviceKey + "\x00" + r.NetworkRoute))
			return hex.EncodeToString(sum[:])
		}
	}
	return r.DeviceKey
}

// storedNetworkCap reads the account device's live cap for streaming playback.
func (service *Service) storedNetworkCap(ctx context.Context, request Request) storage.PlaybackNetworkCap {
	if service.networkCaps == nil || request.DeviceKey == "" || len(request.OwnerSubjectDigest) != 64 ||
		request.DownloadLifetime > 0 {
		return storage.PlaybackNetworkCap{}
	}
	record, found, err := service.networkCaps.ActivePlaybackNetworkCap(ctx, request.networkCapKey(), time.Now())
	if err != nil || !found || record.OwnerDigest != request.OwnerSubjectDigest {
		return storage.PlaybackNetworkCap{}
	}
	return record
}

// rememberNetworkCap keeps the device's cap after a successful streaming plan.
func (service *Service) rememberNetworkCap(ctx context.Context, request Request, network networkPlan) {
	if service.networkCaps == nil || request.DeviceKey == "" || len(request.OwnerSubjectDigest) != 64 ||
		request.DownloadLifetime > 0 || (!network.downshift && !network.stepUp) {
		return
	}
	rememberCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	now := time.Now()
	switch {
	case network.downshift:
		_ = service.networkCaps.RecordPlaybackNetworkDownshift(rememberCtx, request.OwnerSubjectDigest,
			request.networkCapKey(), network.bitrate, now)
	case network.bitrate <= 0:
		_ = service.networkCaps.ClearPlaybackNetworkCap(rememberCtx, request.networkCapKey())
	default:
		_ = service.networkCaps.UpdatePlaybackNetworkCap(rememberCtx, request.networkCapKey(), network.bitrate, now)
	}
}
