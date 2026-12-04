package faceinference

import (
	"archive/zip"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"github.com/Velvet-Project/velvet-server/internal/sourceroot"
	"io"
	"math"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

const (
	maximumHeaderBytes              = 64 << 10
	maximumResponseBytes            = 8 << 20
	maximumSampleBytes              = 64 << 20
	maximumDetections               = 100
	peopleIdentificationExtensionID = "app.velvetproject.people-identification"
)

var (
	ErrInvalid     = errors.New("face inference request is invalid")
	ErrUnavailable = errors.New("face inference worker is unavailable")
	publicID       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,159}$`)
)

type ImageStore interface {
	ResolveImageOriginal(context.Context, string, string) (storage.OriginalImageLocation, error)
}

type Model struct {
	Name           string `json:"name"`
	Version        string `json:"version"`
	Recipe         string `json:"recipe"`
	Dimension      int    `json:"dimension"`
	DetectorSHA256 string `json:"detectorSha256"`
	EmbedderSHA256 string `json:"embedderSha256"`
}

type Config struct {
	SocketPath string
	Timeout    time.Duration
	Model      Model
	ModelRoot  string
}

type Service struct {
	images ImageStore
	config Config
	mu     sync.RWMutex
	model  Model
}

type ModelDataEraser struct{ root string }

func NewModelDataEraser(root string) (*ModelDataEraser, error) {
	if !filepath.IsAbs(root) {
		return nil, ErrInvalid
	}
	return &ModelDataEraser{root: filepath.Clean(root)}, nil
}

type Detection struct {
	ID        string    `json:"id"`
	Box       Box       `json:"box"`
	Quality   Quality   `json:"quality"`
	Embedding []float32 `json:"embedding"`
}

type Box struct {
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

type Quality struct {
	Score      float64 `json:"score"`
	Sharpness  float64 `json:"sharpness"`
	Occlusion  float64 `json:"occlusion"`
	FacePixels int     `json:"facePixels"`
}

type Result struct {
	Model      Model       `json:"model"`
	Detections []Detection `json:"detections"`
	BlobSHA256 string      `json:"blobSha256"`
}

type workerHeader struct {
	Version   string `json:"version"`
	Operation string `json:"operation"`
	RequestID string `json:"requestId"`
	Model     Model  `json:"model"`
}

type workerResponse struct {
	Version    string      `json:"version"`
	RequestID  string      `json:"requestId"`
	OK         bool        `json:"ok"`
	Error      string      `json:"error,omitempty"`
	Model      Model       `json:"model"`
	Detections []Detection `json:"detections"`
}

func New(images ImageStore, config Config) (*Service, error) {
	if images == nil || !filepath.IsAbs(config.SocketPath) || config.Timeout < time.Second ||
		config.Timeout > 5*time.Minute || !filepath.IsAbs(config.ModelRoot) ||
		(config.Model != (Model{}) && !validModel(config.Model)) {
		return nil, ErrInvalid
	}
	return &Service{images: images, config: config, model: config.Model}, nil
}

func (eraser *ModelDataEraser) DeleteExtensionData(_ context.Context, extensionID string) error {
	if eraser == nil || extensionID != peopleIdentificationExtensionID || !filepath.IsAbs(eraser.root) {
		return extensions.ErrBrokerDenied
	}
	return os.RemoveAll(eraser.root)
}

func (service *Service) Probe(ctx context.Context) error {
	response, err := service.invoke(ctx, workerHeader{Version: "face-inference-worker-v1", Operation: "ping",
		RequestID: "startup-probe", Model: service.config.Model}, nil)
	if err != nil {
		return err
	}
	if !response.OK || response.RequestID != "startup-probe" || response.Version != "face-inference-worker-v1" ||
		!validModel(response.Model) || service.config.Model != (Model{}) && response.Model != service.config.Model {
		return ErrUnavailable
	}
	service.mu.Lock()
	service.model = response.Model
	service.mu.Unlock()
	return nil
}

// imageRequest is the payload of both face broker operations.
type imageRequest struct {
	LibraryID string `json:"libraryId"`
	ImageID   string `json:"imageId"`
	RequestID string `json:"requestId"`
}

// MediaSampleOperations are the media-sample:read broker operations.
func (service *Service) MediaSampleOperations() []extensions.BrokerOperation {
	return []extensions.BrokerOperation{
		extensions.Operation("inspect-image", service.inspectImage).WithPayloadLimit(maximumHeaderBytes),
	}
}

// FaceInferenceOperations are the face-inference:run broker operations.
func (service *Service) FaceInferenceOperations() []extensions.BrokerOperation {
	return []extensions.BrokerOperation{
		extensions.Operation("analyze-image", service.analyzeImage).WithPayloadLimit(maximumHeaderBytes),
	}
}

func (service *Service) inspectImage(ctx context.Context, call extensions.BrokerCall, request imageRequest) (any, error) {
	_, sample, err := service.readRequestedSample(ctx, call, request)
	if err != nil {
		return nil, err
	}
	return map[string]any{"available": true, "bytes": len(sample)}, nil
}

func (service *Service) analyzeImage(ctx context.Context, call extensions.BrokerCall, request imageRequest) (any, error) {
	location, sample, err := service.readRequestedSample(ctx, call, request)
	if err != nil {
		return nil, err
	}
	service.mu.RLock()
	model := service.model
	service.mu.RUnlock()
	if !validModel(model) {
		return nil, ErrUnavailable
	}
	response, err := service.invoke(ctx, workerHeader{Version: "face-inference-worker-v1", Operation: "analyze-image",
		RequestID: request.RequestID, Model: model}, sample)
	if err != nil {
		return nil, err
	}
	if !response.OK || response.Version != "face-inference-worker-v1" || response.RequestID != request.RequestID ||
		response.Model != model || !validDetections(response.Detections, model.Dimension) {
		return nil, ErrUnavailable
	}
	if !validSHA(location.BlobSHA256) {
		return nil, ErrUnavailable
	}
	return Result{Model: response.Model, Detections: response.Detections, BlobSHA256: location.BlobSHA256}, nil
}

func (service *Service) readRequestedSample(ctx context.Context, call extensions.BrokerCall,
	request imageRequest) (storage.OriginalImageLocation, []byte, error) {
	// The registry also requires a first-party origin; this keeps the sample
	// from any other plugin even if a broker is wired elsewhere.
	if service == nil || service.images == nil || call.ExtensionID != peopleIdentificationExtensionID {
		return storage.OriginalImageLocation{}, nil, extensions.ErrBrokerDenied
	}
	if !publicID.MatchString(request.LibraryID) || !publicID.MatchString(request.ImageID) ||
		!publicID.MatchString(request.RequestID) {
		return storage.OriginalImageLocation{}, nil, ErrInvalid
	}
	location, err := service.images.ResolveImageOriginal(ctx, request.LibraryID, request.ImageID)
	if err != nil {
		return storage.OriginalImageLocation{}, nil, err
	}
	sample, err := readSample(location)
	if err != nil {
		return storage.OriginalImageLocation{}, nil, err
	}
	return location, sample, nil
}

func (service *Service) invoke(ctx context.Context, header workerHeader, sample []byte) (workerResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, service.config.Timeout)
	defer cancel()
	dialer := net.Dialer{}
	connection, err := dialer.DialContext(ctx, "unix", service.config.SocketPath)
	if err != nil {
		return workerResponse{}, ErrUnavailable
	}
	defer connection.Close()
	deadline, ok := ctx.Deadline()
	if ok {
		_ = connection.SetDeadline(deadline)
	}
	headerBytes, _ := json.Marshal(header)
	if len(headerBytes) > maximumHeaderBytes || len(sample) > maximumSampleBytes {
		return workerResponse{}, ErrInvalid
	}
	if err := writeFrame(connection, headerBytes, sample); err != nil {
		return workerResponse{}, ErrUnavailable
	}
	responseBytes, err := readResponse(connection)
	if err != nil {
		return workerResponse{}, ErrUnavailable
	}
	var response workerResponse
	if decodeStrict(responseBytes, &response) != nil {
		return workerResponse{}, ErrUnavailable
	}
	return response, nil
}

func writeFrame(writer io.Writer, header, sample []byte) error {
	var prefix [12]byte
	binary.BigEndian.PutUint32(prefix[:4], uint32(len(header)))
	binary.BigEndian.PutUint64(prefix[4:], uint64(len(sample)))
	for _, value := range [][]byte{prefix[:], header, sample} {
		// A ping has no sample. An empty write on a socket the worker already
		// answered and closed fails with EPIPE on Linux, so skip it.
		if len(value) == 0 {
			continue
		}
		if _, err := writer.Write(value); err != nil {
			return err
		}
	}
	return nil
}

func readResponse(reader io.Reader) ([]byte, error) {
	var prefix [4]byte
	if _, err := io.ReadFull(reader, prefix[:]); err != nil {
		return nil, err
	}
	length := binary.BigEndian.Uint32(prefix[:])
	if length == 0 || length > maximumResponseBytes {
		return nil, ErrUnavailable
	}
	payload := make([]byte, int(length))
	_, err := io.ReadFull(reader, payload)
	return payload, err
}

func readSample(location storage.OriginalImageLocation) ([]byte, error) {
	// Through the source resolver: never against the working directory, and
	// resolved as written, never cleaned first.
	evaluatedRoot, err := sourceroot.Resolve(location.SourceRoot)
	if err != nil {
		return nil, ErrInvalid
	}
	written, err := sourceroot.Path(evaluatedRoot, location.RelativePath)
	if err != nil {
		return nil, ErrInvalid
	}
	target, err := filepath.EvalSymlinks(written)
	if err != nil {
		return nil, ErrInvalid
	}
	relative, err := filepath.Rel(evaluatedRoot, target)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return nil, ErrInvalid
	}
	if location.ArchiveMemberPath == "" {
		return readBoundedFile(target)
	}
	archive, err := zip.OpenReader(target)
	if err != nil {
		return nil, ErrInvalid
	}
	defer archive.Close()
	for _, member := range archive.File {
		if filepath.ToSlash(filepath.Clean(member.Name)) != location.ArchiveMemberPath ||
			member.UncompressedSize64 > maximumSampleBytes {
			continue
		}
		stream, err := member.Open()
		if err != nil {
			return nil, ErrInvalid
		}
		payload, err := io.ReadAll(io.LimitReader(stream, maximumSampleBytes+1))
		closeErr := stream.Close()
		if err != nil || closeErr != nil || len(payload) > maximumSampleBytes {
			return nil, ErrInvalid
		}
		return payload, nil
	}
	return nil, ErrInvalid
}

func readBoundedFile(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maximumSampleBytes {
		return nil, ErrInvalid
	}
	stream, err := os.Open(path)
	if err != nil {
		return nil, ErrInvalid
	}
	defer stream.Close()
	payload, err := io.ReadAll(io.LimitReader(stream, maximumSampleBytes+1))
	if err != nil || len(payload) > maximumSampleBytes {
		return nil, ErrInvalid
	}
	return payload, nil
}

func validModel(model Model) bool {
	return publicID.MatchString(model.Name) && publicID.MatchString(model.Version) && publicID.MatchString(model.Recipe) &&
		model.Dimension > 0 && model.Dimension <= 1024 && validSHA(model.DetectorSHA256) && validSHA(model.EmbedderSHA256)
}

func validSHA(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, character := range value {
		if character < '0' || character > '9' {
			if character < 'a' || character > 'f' {
				return false
			}
		}
	}
	return true
}

func validDetections(items []Detection, dimension int) bool {
	if len(items) > maximumDetections {
		return false
	}
	seen := map[string]struct{}{}
	for _, item := range items {
		if !publicID.MatchString(item.ID) || len(item.Embedding) != dimension || !finite(item.Box.X) ||
			!finite(item.Box.Y) || !finite(item.Box.Width) || !finite(item.Box.Height) ||
			!finite(item.Quality.Score) || !finite(item.Quality.Sharpness) || !finite(item.Quality.Occlusion) ||
			item.Box.X < 0 || item.Box.Y < 0 ||
			item.Box.Width <= 0 || item.Box.Height <= 0 || item.Box.X+item.Box.Width > 1 || item.Box.Y+item.Box.Height > 1 ||
			item.Quality.Score < 0 || item.Quality.Score > 1 || item.Quality.Sharpness < 0 || item.Quality.Sharpness > 1 ||
			item.Quality.Occlusion < 0 || item.Quality.Occlusion > 1 || item.Quality.FacePixels < 1 {
			return false
		}
		if _, duplicate := seen[item.ID]; duplicate {
			return false
		}
		seen[item.ID] = struct{}{}
		for _, value := range item.Embedding {
			if math.IsNaN(float64(value)) || math.IsInf(float64(value), 0) || value > 1e6 || value < -1e6 {
				return false
			}
		}
	}
	return true
}

func finite(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0)
}

func decodeStrict(payload []byte, target any) error {
	decoder := json.NewDecoder(strings.NewReader(string(payload)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return ErrInvalid
	}
	return nil
}
