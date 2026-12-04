package playback

import (
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

const transcodeSizeBand int64 = 2500

// transcodeSizeRank keeps four size bands below the smallest location bonus.
func transcodeSizeRank(rendition storage.Rendition, capabilities ClientCapabilities, immersive bool) int64 {
	band, sizeOrder := transcodeSizeOrder(rendition, capabilities, immersive)
	if sizeOrder < 0 {
		return band*transcodeSizeBand + transcodeSizeBand - 1 - min(-sizeOrder/16, transcodeSizeBand-1)
	}
	return band*transcodeSizeBand + min(sizeOrder/16, transcodeSizeBand-1)
}

// transcodeSizeOrder ranks within-limit versions first, using signed pixels to break ties in the bounded rank.
func transcodeSizeOrder(rendition storage.Rendition, capabilities ClientCapabilities, immersive bool) (band, sizeOrder int64) {
	size, limit := rendition.Height, capabilities.transcodeHeight
	box := transcode.MinLimit(capabilities.MaxHeight, capabilities.PolicyMaxHeight)
	if immersive {
		size, limit = rendition.Width, capabilities.transcodeWidth
		box = transcode.MinLimit(capabilities.MaxWidth, capabilities.PolicyMaxWidth)
	}
	size = max(size, 0)
	if limit <= 0 || size <= limit {
		band = 2
	}
	if target := transcode.MinLimit(box, limit); target > 0 && size >= target {
		return band + 1, -size
	}
	return band, size
}

// bestVersionForRequest runs the usual candidate selection with the caller's chosen limits.
func bestVersionForRequest(graph storage.CanonicalSceneGraph, request Request,
	blocks map[storage.DirectPlayFailureKey]blockedCopy) (candidate, bool) {
	candidates, _ := collectCandidates(graph, request, blocks)
	if len(candidates) == 0 {
		return candidate{}, false
	}
	sortCandidates(candidates)
	return candidates[0], true
}

// limitPickedAnotherVersion compares the selected version with the plan without the resolution limits.
func limitPickedAnotherVersion(graph storage.CanonicalSceneGraph, request Request,
	blocks map[storage.DirectPlayFailureKey]blockedCopy, selected candidate) bool {
	request.limits = transcodeLimits{}
	unlimited, ok := bestVersionForRequest(graph, request, blocks)
	return ok && unlimited.rendition.ID != selected.rendition.ID
}
