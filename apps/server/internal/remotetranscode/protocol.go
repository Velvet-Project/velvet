package remotetranscode

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/hwgraph"
	"github.com/Velvet-Project/velvet-server/internal/mediaexec"
)

const (
	// ProtocolVersion is the capabilities and job wire protocol version.
	// Additions a worker may lack are features, not versions.
	ProtocolVersion = 2
	// audioStreamProtocol is an unreleased version that reports no features but maps any audio
	// stream; it is accepted as ProtocolVersion with FeatureAudioStream.
	audioStreamProtocol = 3

	// Request and frame bounds.
	MaxJobRequestBytes  = 1 << 20 // 1 MiB
	MaxJobArguments     = 512
	MaxJobArgumentBytes = 8 << 10   // 8 KiB
	MaxStreamChunkBytes = 64 << 10  // 64 KiB
	MaxFileFrameBytes   = 512 << 20 // 512 MiB
	MaxExitFrameBytes   = 64 << 10  // 64 KiB

	MaxJobTimeout            = 6 * time.Hour
	DefaultHeartbeatInterval = 5 * time.Second
	DefaultIdleTimeout       = 30 * time.Second

	// Frame types.
	FrameStdout    byte = 'O'
	FrameStderr    byte = 'E'
	FrameHeartbeat byte = 'H'
	FrameFile      byte = 'F'
	FrameExit      byte = 'X'
)

// FeatureAudioStream marks a worker that maps any source audio stream (0:a:0
// to 0:a:63); a worker without it is sent 0:a:0 only.
const FeatureAudioStream = "audioStream"

// FeatureDropNegativeAudio marks a worker whose FFmpeg takes
// mediaexec.NegativeAudioDropArgs; a worker without it is sent arguments
// without them.
const FeatureDropNegativeAudio = "dropNegativeAudio"

// WorkerFeatures are the features this build's worker reports whatever its
// FFmpeg; FeatureDropNegativeAudio is added when its FFmpeg has it.
var WorkerFeatures = []string{FeatureAudioStream}

// JobFeatures are the features a job's FFmpeg arguments need from its worker.
func JobFeatures(arguments []string) []string {
	var need []string
	for index := 0; index+1 < len(arguments); index++ {
		if arguments[index] == "-map" && strings.HasPrefix(arguments[index+1], "0:a:") && arguments[index+1] != "0:a:0" {
			need = append(need, FeatureAudioStream)
			break
		}
	}
	if mediaexec.HasNegativeAudioDrop(arguments) {
		need = append(need, FeatureDropNegativeAudio)
	}
	return need
}

// RuntimeInfo describes the FFmpeg binary on the worker.
type RuntimeInfo struct {
	Version            string `json:"version"`
	BuildConfiguration string `json:"buildConfiguration"`
	Packaged           bool   `json:"packaged"`
}

// DeviceCapability describes a worker's playback encoder and its proof for each graph.
type DeviceCapability struct {
	Backend       string                `json:"backend"`
	Selector      string                `json:"selector"`
	DeviceID      string                `json:"deviceId"`
	EncodeMode    string                `json:"encodeMode"`
	H264          hwgraph.PlaybackProbe `json:"h264"`
	H264CPUDecode hwgraph.PlaybackProbe `json:"h264CPUDecode"`
	HEVC          hwgraph.PlaybackProbe `json:"hevc"`
	HEVCCPUDecode hwgraph.PlaybackProbe `json:"hevcCPUDecode"`
}

// CapabilitiesResponse is the JSON response of GET /v1/capabilities.
type CapabilitiesResponse struct {
	Protocol        int                `json:"protocol"`
	Worker          string             `json:"worker"`
	Version         string             `json:"version"`
	Runtime         RuntimeInfo        `json:"runtime"`
	Ready           bool               `json:"ready"`
	MaxJobs         int                `json:"maxJobs"`
	ActiveJobs      int                `json:"activeJobs"`
	SoftwareThreads int                `json:"softwareThreads"`
	Devices         []DeviceCapability `json:"devices"`
	// Features lists additions to the protocol the worker supports; older workers send none.
	Features []string `json:"features,omitempty"`
}

// JobRequest is the JSON request body of POST /v1/jobs.
type JobRequest struct {
	JobID          string   `json:"jobId"`
	Arguments      []string `json:"arguments"`
	SourceID       string   `json:"sourceId"`
	TimeoutSeconds int      `json:"timeoutSeconds"`
}

const jobCanceledMessage = "job canceled"

// ExitPayload is the JSON payload of an X frame.
type ExitPayload struct {
	ExitCode int    `json:"exitCode"`
	Error    string `json:"error"`
}

// ValidOpaqueID reports whether value is 22-64 characters of [A-Za-z0-9_-].
func ValidOpaqueID(value string) bool {
	if len(value) < 22 || len(value) > 64 {
		return false
	}
	for index := 0; index < len(value); index++ {
		ch := value[index]
		if ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '_' || ch == '-' {
			continue
		}
		return false
	}
	return true
}

// ValidOutputName enforces the shared output filename contract on both worker
// and server: a single path component, 1-255 bytes matching
// ^[A-Za-z0-9][A-Za-z0-9._-]*$, not ending in .tmp, with no /, \, NUL or "..".
func ValidOutputName(name string) bool {
	if len(name) < 1 || len(name) > 255 {
		return false
	}
	if strings.HasSuffix(name, ".tmp") || strings.Contains(name, "..") {
		return false
	}
	for index := 0; index < len(name); index++ {
		ch := name[index]
		if ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' {
			continue
		}
		if index > 0 && (ch == '.' || ch == '_' || ch == '-') {
			continue
		}
		return false
	}
	return true
}

// ValidateJobRequest checks a POST /v1/jobs payload without including the
// source ID in any error string.
func ValidateJobRequest(request JobRequest) error {
	if !ValidOpaqueID(request.JobID) {
		return errors.New("jobId must be 22-64 characters of [A-Za-z0-9_-]")
	}
	if !ValidOpaqueID(request.SourceID) {
		return errors.New("sourceId is invalid")
	}
	if request.TimeoutSeconds <= 0 {
		return errors.New("timeoutSeconds must be positive")
	}
	if len(request.Arguments) == 0 || len(request.Arguments) > MaxJobArguments {
		return fmt.Errorf("arguments must contain between 1 and %d entries", MaxJobArguments)
	}
	for _, argument := range request.Arguments {
		if len(argument) > MaxJobArgumentBytes {
			return fmt.Errorf("argument exceeds %d bytes", MaxJobArgumentBytes)
		}
		if strings.IndexByte(argument, 0) >= 0 {
			return errors.New("argument contains a NUL byte")
		}
	}
	if _, err := mediaexec.RemoteFFmpegArgs(request.Arguments, "http://127.0.0.1:1/source"); err != nil {
		return err
	}
	return nil
}

// WriteFrame writes a single non-file frame (O, E, H, X).
func WriteFrame(writer io.Writer, frameType byte, payload []byte) error {
	switch frameType {
	case FrameStdout, FrameStderr:
		if len(payload) > MaxStreamChunkBytes {
			return fmt.Errorf("stream frame exceeds %d bytes", MaxStreamChunkBytes)
		}
	case FrameHeartbeat:
		if len(payload) != 0 {
			return errors.New("heartbeat frame must have empty payload")
		}
	case FrameExit:
		if len(payload) == 0 || len(payload) > MaxExitFrameBytes {
			return fmt.Errorf("exit frame payload size %d is invalid", len(payload))
		}
	default:
		return fmt.Errorf("unsupported frame type %q", frameType)
	}
	var header [5]byte
	header[0] = frameType
	binary.BigEndian.PutUint32(header[1:], uint32(len(payload)))
	if _, err := writer.Write(header[:]); err != nil {
		return err
	}
	if len(payload) == 0 {
		return nil
	}
	_, err := writer.Write(payload)
	return err
}

// WriteFileFrame streams an F frame directly from body without buffering the
// file in memory.
func WriteFileFrame(writer io.Writer, name string, size int64, body io.Reader) error {
	if !ValidOutputName(name) {
		return errors.New("invalid output file name")
	}
	if size < 0 || size > MaxFileFrameBytes {
		return fmt.Errorf("file size %d exceeds limit", size)
	}
	payloadLen := uint64(2) + uint64(len(name)) + uint64(size)
	var header [7]byte
	header[0] = FrameFile
	binary.BigEndian.PutUint32(header[1:5], uint32(payloadLen))
	binary.BigEndian.PutUint16(header[5:7], uint16(len(name)))
	if _, err := writer.Write(header[:]); err != nil {
		return err
	}
	if _, err := io.WriteString(writer, name); err != nil {
		return err
	}
	if size == 0 {
		return nil
	}
	written, err := io.CopyN(writer, body, size)
	if err != nil {
		return err
	}
	if written != size {
		return io.ErrUnexpectedEOF
	}
	return nil
}

// WriteExitFrame encodes and writes the terminal X frame.
func WriteExitFrame(writer io.Writer, exit ExitPayload) error {
	payload, err := json.Marshal(exit)
	if err != nil {
		return err
	}
	return WriteFrame(writer, FrameExit, payload)
}

// FrameHandler receives decoded frames from ReadFrames. File frames stream
// their body through OnFile rather than buffering the file in memory.
type FrameHandler struct {
	OnStdout    func([]byte) error
	OnStderr    func([]byte) error
	OnHeartbeat func() error
	OnFile      func(name string, size int64, body io.Reader) error
	OnExit      func(ExitPayload) error
}

// ReadFrame reads and dispatches one frame from reader. It returns io.EOF only
// when reader ends cleanly before the next frame header; any partial frame,
// unknown type, or oversized payload returns a non-EOF error.
func ReadFrame(reader io.Reader, handler FrameHandler) (byte, error) {
	var header [5]byte
	if _, err := io.ReadFull(reader, header[:]); err != nil {
		if errors.Is(err, io.EOF) {
			return 0, io.EOF
		}
		return 0, fmt.Errorf("read frame header: %w", err)
	}
	frameType := header[0]
	payloadLen := binary.BigEndian.Uint32(header[1:])
	switch frameType {
	case FrameStdout, FrameStderr:
		if payloadLen > MaxStreamChunkBytes {
			return frameType, fmt.Errorf("frame %q payload %d exceeds limit", frameType, payloadLen)
		}
		payload := make([]byte, payloadLen)
		if _, err := io.ReadFull(reader, payload); err != nil {
			return frameType, fmt.Errorf("read frame %q payload: %w", frameType, err)
		}
		if frameType == FrameStdout && handler.OnStdout != nil {
			return frameType, handler.OnStdout(payload)
		}
		if frameType == FrameStderr && handler.OnStderr != nil {
			return frameType, handler.OnStderr(payload)
		}
		return frameType, nil
	case FrameHeartbeat:
		if payloadLen != 0 {
			return frameType, fmt.Errorf("heartbeat frame has non-zero payload %d", payloadLen)
		}
		if handler.OnHeartbeat != nil {
			return frameType, handler.OnHeartbeat()
		}
		return frameType, nil
	case FrameFile:
		if payloadLen < 3 {
			return frameType, errors.New("file frame is too short")
		}
		var nameLenBuf [2]byte
		if _, err := io.ReadFull(reader, nameLenBuf[:]); err != nil {
			return frameType, fmt.Errorf("read file name length: %w", err)
		}
		nameLen := int(binary.BigEndian.Uint16(nameLenBuf[:]))
		if nameLen < 1 || nameLen > 255 || uint32(2+nameLen) > payloadLen {
			return frameType, errors.New("file frame name length is invalid")
		}
		nameBytes := make([]byte, nameLen)
		if _, err := io.ReadFull(reader, nameBytes); err != nil {
			return frameType, fmt.Errorf("read file name: %w", err)
		}
		name := string(nameBytes)
		if !ValidOutputName(name) {
			return frameType, errors.New("file frame name failed validation")
		}
		contentLen := int64(payloadLen) - 2 - int64(nameLen)
		if contentLen > MaxFileFrameBytes {
			return frameType, fmt.Errorf("file frame content %d exceeds limit", contentLen)
		}
		limited := &io.LimitedReader{R: reader, N: contentLen}
		if handler.OnFile != nil {
			if err := handler.OnFile(name, contentLen, limited); err != nil {
				return frameType, err
			}
		}
		if limited.N > 0 {
			if _, err := io.Copy(io.Discard, limited); err != nil {
				return frameType, fmt.Errorf("drain file frame: %w", err)
			}
			if limited.N > 0 {
				return frameType, io.ErrUnexpectedEOF
			}
		}
		return frameType, nil
	case FrameExit:
		if payloadLen == 0 || payloadLen > MaxExitFrameBytes {
			return frameType, fmt.Errorf("exit frame payload %d is invalid", payloadLen)
		}
		payload := make([]byte, payloadLen)
		if _, err := io.ReadFull(reader, payload); err != nil {
			return frameType, fmt.Errorf("read exit frame: %w", err)
		}
		var exit ExitPayload
		if err := json.Unmarshal(payload, &exit); err != nil {
			return frameType, fmt.Errorf("decode exit frame: %w", err)
		}
		if handler.OnExit != nil {
			return frameType, handler.OnExit(exit)
		}
		return frameType, nil
	default:
		return frameType, fmt.Errorf("unknown frame type 0x%02x", frameType)
	}
}
