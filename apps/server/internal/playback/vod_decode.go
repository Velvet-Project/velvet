package playback

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/hardwarestall"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// A local on-demand hardware run owns its decoder only while encoding.
// The producer alone releases it. Other sessions can request a pause and
// wait for FFmpeg to exit, never take the decoder out from under it.
type vodDecoder struct {
	device, class string
	release       func()
	done          chan struct{}
	waiters       atomic.Int32
}

func decodeKey(session storage.PlaybackSession) (string, string) {
	media := hardwarestall.Media{Codec: playbackStreamPlan(session).Video.SourceCodec,
		Width: session.RenditionWidth, Height: session.RenditionHeight}
	return hardwarestall.DeviceKey(session.Executor, session.ExecutorDevice), hardwarestall.DecodeClass(media)
}

func (vod *vodRunner) holdDecoder(session storage.PlaybackSession, release func()) {
	device, class := decodeKey(session)
	vod.mu.Lock()
	defer vod.mu.Unlock()
	vod.decoder = &vodDecoder{device: device, class: class, release: release, done: make(chan struct{})}
}

func (vod *vodRunner) releaseDecoder() bool {
	vod.mu.Lock()
	decoder := vod.decoder
	vod.decoder = nil
	vod.mu.Unlock()
	if decoder == nil {
		return false
	}
	decoder.release()
	close(decoder.done)
	return true
}

func (vod *vodRunner) quietLocked(now time.Time) bool {
	return vod.positions != nil && vod.run.dir != "" && vod.want == -1 && vod.run.next >= vod.run.start+2 &&
		now.Sub(vod.run.began) >= vodBusyWindow && now.Sub(vod.lastDemandLocked()) >= vodBusyWindow
}

func (vod *vodRunner) requestDecoder(device, class string) *vodDecoder {
	vod.mu.Lock()
	defer vod.mu.Unlock()
	d := vod.decoder
	if d == nil || d.device != device || d.class != class || !vod.quietLocked(vod.now()) {
		return nil
	}
	d.waiters.Add(1)
	return d
}

// A decoder may be scarce even when an encoder is free. Only wait for
// an idle holder of this exact device and class, for at most three ticks.
func (service *DeliveryService) acquirePlaybackDecoder(ctx context.Context, session storage.PlaybackSession) (func(), error) {
	release, err := service.acquireDecodeSlot(ctx, session)
	if !errors.Is(err, hardwarestall.ErrDecodeSlotBusy) || session.Purpose == storage.PlaybackPurposeDownload {
		return release, err
	}
	device, class := decodeKey(session)
	var holder *vodDecoder
	service.vodSessions.Range(func(_, value any) bool {
		holder = value.(*vodRunner).requestDecoder(device, class)
		return holder == nil
	})
	if holder == nil {
		return nil, err
	}
	defer holder.waiters.Add(-1)
	select {
	case <-holder.done:
		return service.acquireDecodeSlot(ctx, session)
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(750 * time.Millisecond):
		return nil, err
	}
}
