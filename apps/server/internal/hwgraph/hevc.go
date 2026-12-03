package hwgraph

import "fmt"

// HEVCClass bounds conversions to the largest frame a device encoded in real time during probing.
type HEVCClass int

const (
	HEVCNone HEVCClass = iota
	HEVC4K
	HEVC8K
)

// HEVCClasses are the classes an HEVC probe tries, largest first.
var HEVCClasses = []HEVCClass{HEVC8K, HEVC4K}

// HEVCProbeFrameRate is the rate at which an HEVC class is proven.
const HEVCProbeFrameRate = 30

// Frame is the class's probe frame; its longer side and area bound a conversion.
func (class HEVCClass) Frame() (width, height int64) {
	switch class {
	case HEVC8K:
		return 8192, 4096
	case HEVC4K:
		return 4096, 2160
	}
	return 0, 0
}

// PixelBudget gives the maximum frame area at the requested rate, with a floor of the probe rate.
func (class HEVCClass) PixelBudget(frameRate float64) float64 {
	width, height := class.Frame()
	return float64(width*height) * HEVCProbeFrameRate / max(frameRate, HEVCProbeFrameRate)
}

// Holds reports whether a frame fits the class in either orientation at the requested rate.
func (class HEVCClass) Holds(width, height int64, frameRate float64) bool {
	classWidth, _ := class.Frame()
	return width > 0 && height > 0 && max(width, height) <= classWidth &&
		float64(width*height) <= class.PixelBudget(frameRate)
}

func (class HEVCClass) String() string {
	if class == HEVCNone {
		return "none"
	}
	width, height := class.Frame()
	return fmt.Sprintf("%dx%d", width, height)
}
