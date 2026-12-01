package playback

// decodeSite is where a hardware session's decode runs.
type decodeSite int

const (
	decodeOnDevice decodeSite = iota // the encoding GPU decodes too
	decodeOnCPU                      // the CPU decodes; the GPU only encodes
)
