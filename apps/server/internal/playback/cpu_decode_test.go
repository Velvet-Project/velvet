package playback

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func captureFFmpeg(t *testing.T) (ffmpegPath, capturePath string) {
	t.Helper()
	capturePath = filepath.Join(t.TempDir(), "arguments.txt")
	ffmpegPath = filepath.Join(t.TempDir(), "ffmpeg")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + shellQuote(capturePath) + "\n"
	if err := os.WriteFile(ffmpegPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return ffmpegPath, capturePath
}

func capturedRuns(t *testing.T, capturePath string) []string {
	t.Helper()
	body, err := os.ReadFile(capturePath)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(body)), "\n")
}

func TestCPUDecodeRunKeepsTheGPUEncoderAndNoHardwareDecode(t *testing.T) {
	ffmpegPath, capturePath := captureFFmpeg(t)
	service := &DeliveryService{config: DeliveryConfig{FFmpegPath: ffmpegPath, FFprobePath: "false"}}
	session := storage.PlaybackSession{ID: "s", Intent: "transcode", Executor: "vaapi", ExecutorDevice: intelNode}
	_ = service.invokeFFmpegExecutor(context.Background(), "input.mp4", t.TempDir(), session, "vaapi", decodeOnCPU)
	run := capturedRuns(t, capturePath)[0]
	for _, want := range []string{"-init_hw_device vaapi=velvet:" + intelNode, "hwupload", "h264_vaapi"} {
		if !strings.Contains(run, want) {
			t.Fatalf("missing %q: %q", want, run)
		}
	}
	if strings.Contains(run, "-hwaccel ") {
		t.Fatalf("CPU-decode run asked for a GPU decode: %q", run)
	}
}
