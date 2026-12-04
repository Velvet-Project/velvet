package playback

import "github.com/Velvet-Project/velvet-server/internal/transcode"

// Network floors: at the floor a buffering report lowers nothing more.
const (
	NetworkFloorFlat int64 = 1_500_000
	NetworkFloorVR   int64 = 4_000_000
)

// networkStep is the output size a cap of at least bitrate allows.
type networkStep struct{ bitrate, size int64 }

var (
	networkFlatHeights = []networkStep{{16_000_000, 2160}, {9_000_000, 1440}, {5_000_000, 1080}, {2_500_000, 720}, {0, 480}}
	// VR needs more bits per pixel in a headset; the lower steps are the headset ladder.
	networkVRWidths = []networkStep{{60_000_000, 8192}, {40_000_000, 5760}, {25_000_000, 4096}, {14_000_000, 2880},
		{8_000_000, 2160}, {5_000_000, 1440}, {0, 1080}}
)

// DownshiftCap takes the lower of half the session bitrate and 80% of measured throughput, subject to the floor.
func DownshiftCap(sessionBitrate, measuredBitrate int64, immersive bool) int64 {
	floor := NetworkFloorFlat
	if immersive {
		floor = NetworkFloorVR
	}
	var limit int64
	if sessionBitrate > 0 {
		limit = sessionBitrate / 2
	}
	if measuredBitrate > 0 {
		measuredLimit := measuredBitrate/5*4 + measuredBitrate%5*4/5
		limit = transcode.MinLimit(limit, measuredLimit)
	}
	return max(limit, floor)
}

// StepUpCap doubles a cap; zero removes it once it reaches the version's own bitrate (or either is unknown).
func StepUpCap(current, versionBitrate int64) int64 {
	if current <= 0 || versionBitrate <= 0 || current > (versionBitrate-1)/2 {
		return 0
	}
	return current * 2
}

// NetworkFlatHeight is the flat output height a cap allows.
func NetworkFlatHeight(bitrate int64) int64 { return networkSize(networkFlatHeights, bitrate) }

// NetworkVRWidth is the VR output width a cap allows.
func NetworkVRWidth(bitrate int64) int64 { return networkSize(networkVRWidths, bitrate) }

func networkSize(steps []networkStep, bitrate int64) int64 {
	for _, step := range steps {
		if bitrate >= step.bitrate {
			return step.size
		}
	}
	return steps[len(steps)-1].size
}
