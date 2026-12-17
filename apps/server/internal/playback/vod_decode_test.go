package playback

import (
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/hardwarestall"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestQuietDecoderHandoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
		vod, demand := longVODRunner(t, &now)
		service := &DeliveryService{config: DeliveryConfig{HardwareStall: intelBreaker()}}
		session := storage.PlaybackSession{Executor: "vaapi", ExecutorDevice: intelNode, RenditionWidth: 7680, RenditionHeight: 3840,
			StreamPlanJSON: `{"video":{"action":"transcode","sourceCodec":"hevc"}}`}
		release, err := service.acquirePlaybackDecoder(t.Context(), session)
		if err != nil {
			t.Fatal(err)
		}
		vod.holdDecoder(session, release)
		defer vod.releaseDecoder()
		service.vodSessions.Store("a", vod)
		vod.testRun(0, 8)
		now = now.Add(vodBusyWindow)
		if vod.requestDecoder("different", "class") != nil {
			t.Fatal("unrelated device interrupted playback")
		}
		demand.SegmentRequested("a", 1)
		if _, err = service.acquirePlaybackDecoder(t.Context(), session); !errors.Is(err, hardwarestall.ErrDecodeSlotBusy) {
			t.Fatalf("active decoder: %v", err)
		}
		now = now.Add(vodBusyWindow)
		if _, err = service.acquirePlaybackDecoder(t.Context(), session); !errors.Is(err, hardwarestall.ErrDecodeSlotBusy) || vod.shouldStop() {
			t.Fatal("expired request paused playback")
		}
		type result struct {
			release func()
			err     error
		}
		acquired := make(chan result, 1)
		go func() { r, e := service.acquirePlaybackDecoder(t.Context(), session); acquired <- result{r, e} }()
		synctest.Wait()
		if !vod.shouldStop() || !vod.takeThrottled() {
			t.Fatal("quiet decoder did not yield")
		}
		if !vod.releaseDecoder() || vod.releaseDecoder() {
			t.Fatal("decoder must release exactly once")
		}
		next := <-acquired
		if next.err != nil {
			t.Fatal(next.err)
		}
		if _, err = service.acquirePlaybackDecoder(t.Context(), session); !errors.Is(err, hardwarestall.ErrDecodeSlotBusy) {
			t.Fatal("decoder limit bypassed")
		}
		next.release()
		resumed, err := service.acquirePlaybackDecoder(t.Context(), session)
		if err != nil {
			t.Fatal(err)
		}
		vod.holdDecoder(session, resumed)
	})
}
