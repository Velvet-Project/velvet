package faceinference

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

type fixtureImages struct{ location storage.OriginalImageLocation }

func (images fixtureImages) ResolveImageOriginal(context.Context, string, string) (storage.OriginalImageLocation, error) {
	return images.location, nil
}

// serve exposes both face capabilities through the capability mux, the only
// way extensions reach the service.
func serve(t *testing.T, service *Service) *extensions.CapabilityMux {
	t.Helper()
	mux := extensions.NewCapabilityMux()
	if err := mux.Register(extensions.BrokerMediaSampleRead, service.MediaSampleOperations()...); err != nil {
		t.Fatal(err)
	}
	if err := mux.Register(extensions.BrokerFaceInferenceRun, service.FaceInferenceOperations()...); err != nil {
		t.Fatal(err)
	}
	return mux
}

func TestServiceProbesAndReturnsBoundedPathFreeDetections(t *testing.T) {
	root := t.TempDir()
	imageBytes := []byte("fixture-image")
	if err := os.WriteFile(filepath.Join(root, "image.jpg"), imageBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	model := fixtureModel()
	// t.TempDir is too long for a Unix socket path on macOS; /tmp exists on
	// Linux and macOS alike.
	socketRoot, err := os.MkdirTemp("/tmp", "face-worker-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(socketRoot) })
	socket := filepath.Join(socketRoot, "worker.sock")
	observed := runFixtureWorker(t, socket, model, 2)
	service, err := New(fixtureImages{location: storage.OriginalImageLocation{SourceRoot: root, RelativePath: "image.jpg",
		BlobSHA256: strings.Repeat("a", 64)}},
		Config{SocketPath: socket, Timeout: 5 * time.Second, Model: model, ModelRoot: filepath.Join(root, "models")})
	if err != nil {
		t.Fatalf("create service: %v", err)
	}
	if err := service.Probe(context.Background()); err != nil {
		t.Fatalf("probe: %v", err)
	}
	payload, _ := json.Marshal(map[string]string{"libraryId": "library-1", "imageId": "image-1", "requestId": "analysis-1"})
	result, err := serve(t, service).Do(context.Background(), "app.velvetproject.people-identification",
		"analysis-1", extensions.BrokerFaceInferenceRun, "analyze-image", payload)
	if err != nil {
		t.Fatalf("analyze: %v", err)
	}
	var decoded Result
	if json.Unmarshal(result, &decoded) != nil || len(decoded.Detections) != 1 || decoded.Model != model {
		t.Fatalf("unexpected result: %s", result)
	}
	requests := <-observed
	if len(requests) != 2 || string(requests[1].sample) != string(imageBytes) ||
		string(requests[1].header) == "" || containsPath(requests[1].header, root) {
		t.Fatalf("worker boundary leaked or changed sample: %#v", requests)
	}
}

func TestServiceRejectsEscapingAndOversizedLocationsBeforeWorker(t *testing.T) {
	model := fixtureModel()
	service, _ := New(fixtureImages{location: storage.OriginalImageLocation{SourceRoot: t.TempDir(), RelativePath: "../escape.jpg"}},
		Config{SocketPath: filepath.Join(t.TempDir(), "missing.sock"), Timeout: time.Second, Model: model,
			ModelRoot: filepath.Join(t.TempDir(), "models")})
	payload := json.RawMessage(`{"libraryId":"library-1","imageId":"image-1","requestId":"analysis-1"}`)
	if _, err := serve(t, service).Do(context.Background(), "app.velvetproject.people-identification",
		"analysis-1", extensions.BrokerFaceInferenceRun, "analyze-image", payload); err == nil {
		t.Fatal("escaping media location reached worker")
	}
}

func TestServiceRefusesEveryOtherCallerBeforeReadingMedia(t *testing.T) {
	model := fixtureModel()
	service, _ := New(fixtureImages{location: storage.OriginalImageLocation{SourceRoot: t.TempDir(), RelativePath: "image.jpg"}},
		Config{SocketPath: filepath.Join(t.TempDir(), "missing.sock"), Timeout: time.Second, Model: model,
			ModelRoot: filepath.Join(t.TempDir(), "models")})
	payload := json.RawMessage(`{"libraryId":"library-1","imageId":"image-1","requestId":"analysis-1"}`)
	for _, capability := range []struct {
		name      extensions.BrokerCapability
		operation string
	}{{extensions.BrokerFaceInferenceRun, "analyze-image"}, {extensions.BrokerMediaSampleRead, "inspect-image"}} {
		if _, err := serve(t, service).Do(context.Background(), "org.example.face-scanner", "analysis-1",
			capability.name, capability.operation, payload); !errors.Is(err, extensions.ErrBrokerDenied) {
			t.Fatalf("%s from another plugin: %v", capability.name, err)
		}
	}
}

func TestPermanentExtensionErasureDeletesOnlyPeopleIdentificationModels(t *testing.T) {
	root := filepath.Join(t.TempDir(), "people-identification")
	if err := os.MkdirAll(root, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "embedder.onnx"), []byte("model"), 0o600); err != nil {
		t.Fatal(err)
	}
	eraser, err := NewModelDataEraser(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := eraser.DeleteExtensionData(context.Background(), "another.extension"); err == nil {
		t.Fatal("another extension was allowed to erase people-identification models")
	}
	if _, err := os.Stat(filepath.Join(root, "embedder.onnx")); err != nil {
		t.Fatalf("denied erasure changed model data: %v", err)
	}
	if err := eraser.DeleteExtensionData(context.Background(), peopleIdentificationExtensionID); err != nil {
		t.Fatalf("erase model data: %v", err)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("model root remains after permanent erasure: %v", err)
	}
}

type fixtureRequest struct {
	header []byte
	sample []byte
}

func runFixtureWorker(t *testing.T, socket string, model Model, count int) <-chan []fixtureRequest {
	t.Helper()
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	result := make(chan []fixtureRequest, 1)
	go func() {
		requests := make([]fixtureRequest, 0, count)
		for index := 0; index < count; index++ {
			connection, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}
			var prefix [12]byte
			_, _ = io.ReadFull(connection, prefix[:])
			header := make([]byte, int(binary.BigEndian.Uint32(prefix[:4])))
			sample := make([]byte, int(binary.BigEndian.Uint64(prefix[4:])))
			_, _ = io.ReadFull(connection, header)
			_, _ = io.ReadFull(connection, sample)
			requests = append(requests, fixtureRequest{header: header, sample: sample})
			var parsed workerHeader
			_ = json.Unmarshal(header, &parsed)
			response := workerResponse{Version: "face-inference-worker-v1", RequestID: parsed.RequestID, OK: true, Model: model}
			if parsed.Operation == "analyze-image" {
				response.Detections = []Detection{{ID: "face-1", Box: Box{X: .1, Y: .1, Width: .4, Height: .4},
					Quality: Quality{Score: .95, Sharpness: .9, Occlusion: .05, FacePixels: 4096}, Embedding: []float32{1, 0}}}
			}
			encoded, _ := json.Marshal(response)
			var responsePrefix [4]byte
			binary.BigEndian.PutUint32(responsePrefix[:], uint32(len(encoded)))
			_, _ = connection.Write(append(responsePrefix[:], encoded...))
			_ = connection.Close()
		}
		result <- requests
	}()
	return result
}

func fixtureModel() Model {
	return Model{Name: "opencv-sface", Version: "2021dec", Recipe: "yunet-align-v1", Dimension: 2,
		DetectorSHA256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		EmbedderSHA256: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}
}

func containsPath(payload []byte, path string) bool {
	return strings.Contains(string(payload), path)
}

// emptyWriteRefuser fails a zero-length write the way a Unix socket does on
// Linux once the worker has replied and closed it.
type emptyWriteRefuser struct{ written []byte }

func (writer *emptyWriteRefuser) Write(value []byte) (int, error) {
	if len(value) == 0 {
		return 0, io.ErrClosedPipe
	}
	writer.written = append(writer.written, value...)
	return len(value), nil
}

func TestWriteFrameSkipsAnEmptySample(t *testing.T) {
	writer := &emptyWriteRefuser{}
	if err := writeFrame(writer, []byte(`{"operation":"ping"}`), nil); err != nil {
		t.Fatalf("write ping frame: %v", err)
	}
	if len(writer.written) != 12+len(`{"operation":"ping"}`) {
		t.Fatalf("wrote %d bytes", len(writer.written))
	}
}
