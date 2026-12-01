package playback

import "github.com/Velvet-Project/velvet-server/internal/storage"

// decodeSite is where a hardware session's decode runs.
type decodeSite int

const (
	decodeOnDevice decodeSite = iota // the encoding GPU decodes too
	decodeOnCPU                      // the CPU decodes; the GPU only encodes
)

// fallbackCause is why a hardware session cannot run as planned.
type fallbackCause int

const (
	causeDevicePaused    fallbackCause = iota // the breaker paused the GPU
	causeFileQuarantined                      // the file went on the GPU quarantine list
	causeDecodeSlotBusy                       // other playback holds the device's decode slot
	causeDecodeError                          // the GPU run printed a decode error
	causeStalled                              // the GPU run stopped producing output
	causeOutputFailed                         // the GPU run finished but its package failed
)

// String is the cause's name in logs.
func (cause fallbackCause) String() string {
	switch cause {
	case causeDevicePaused:
		return "device_paused"
	case causeFileQuarantined:
		return "file_quarantined"
	case causeDecodeSlotBusy:
		return "decode_slot_busy"
	case causeDecodeError:
		return "decode_error"
	case causeStalled:
		return "stalled"
	case causeOutputFailed:
		return "output_failed"
	}
	return "unknown"
}

// cpuDecodeFirst reports whether cause tries the same GPU's encoder with the
// CPU decoding before software. ready is that device's PlaybackEncode probe.
func cpuDecodeFirst(cause fallbackCause, ready bool) bool {
	if !ready {
		return false
	}
	switch cause {
	case causeFileQuarantined, causeDecodeSlotBusy, causeDecodeError, causeStalled:
		return true
	}
	return false
}

func (service *DeliveryService) cpuDecodeReady(session storage.PlaybackSession) bool {
	ready := service.config.CPUDecodeReady
	return ready != nil && ready(session.Executor, session.ExecutorDevice)
}
