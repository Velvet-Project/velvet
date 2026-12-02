package playback

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/hardwarestall"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// A hardware run counts on its device while FFmpeg runs, so a re-probe waits.
func TestAHardwareRunCountsOnItsDevice(t *testing.T) {
	ffmpegPath := filepath.Join(t.TempDir(), "ffmpeg")
	if err := os.WriteFile(ffmpegPath, []byte("#!/bin/sh\nsleep 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	breaker := hardwarestall.New(0)
	service := &DeliveryService{config: DeliveryConfig{FFmpegPath: ffmpegPath, FFprobePath: "false",
		HardwareStall: breaker}}
	session := storage.PlaybackSession{ID: "s", Intent: "transcode", Executor: "vaapi", ExecutorDevice: intelNode,
		StreamPlanJSON: `{"video":{"action":"transcode","outputCodec":"h264","sourceCodec":"hevc"}}`}
	device := hardwarestall.DeviceKey("vaapi", intelNode)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = service.invokeFFmpegExecutor(context.Background(), "input.mp4", t.TempDir(), session, "vaapi", decodeOnDevice)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for breaker.HardwareRuns(device) != 1 {
		if time.Now().After(deadline) {
			t.Fatal("the hardware run was not counted")
		}
		time.Sleep(10 * time.Millisecond)
	}
	<-done
	if got := breaker.HardwareRuns(device); got != 0 {
		t.Fatalf("runs after FFmpeg ended = %d; want 0", got)
	}
}
