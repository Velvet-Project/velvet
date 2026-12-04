package hwgraph

// ProbeState describes the proof available for a device's playback graph.
type ProbeState string

const (
	ProbeProbing ProbeState = "probing"
	ProbeFailed  ProbeState = "failed"
	ProbeProven  ProbeState = "proven"
)

// PlaybackProbe carries a graph's state and, for proven HEVC, its largest real-time class.
type PlaybackProbe struct {
	State     ProbeState `json:"state"`
	HEVCClass HEVCClass  `json:"class,omitempty"`
}
