package playback

import (
	"context"
	"fmt"
	"regexp"

	"github.com/Velvet-Project/velvet-server/internal/generatedassets"
	"github.com/Velvet-Project/velvet-server/internal/hardwarestall"
	"github.com/Velvet-Project/velvet-server/internal/hwgraph"
	"github.com/Velvet-Project/velvet-server/internal/remotedevice"
	"github.com/Velvet-Project/velvet-server/internal/remotetranscode"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// RemoteRunner offloads playback FFmpeg runs to a remote transcode worker.
// *remotetranscode.Pool implements this interface; a nil RemoteRunner keeps
// every playback transcode local.
type RemoteRunner interface {
	Start(ctx context.Context, job remotetranscode.Job) (*hardwarestall.Command, error)
	SoftwareWorker(exclude ...string) (worker string, threads int, ok bool)
	Encoders() []generatedassets.Capability
}

var _ RemoteRunner = (*remotetranscode.Pool)(nil)

// remoteRun carries the remote worker target and local source path for one
// supervised playback transcode.
type remoteRun struct {
	worker   string
	executor string
	source   string
	decode   decodeSite
	build    func(start int, selector string, threads int) ([]string, error)
}

var playbackRemoteOutputs = regexp.MustCompile(`^(media\.m3u8|init\.mp4|segment-[0-9]{6,}\.m4s)$`)

func (service *DeliveryService) retryRemoteRun(ctx context.Context, watch ffmpegWatch, busy error) error {
	remote := watch.remote
	var worker, selector string
	threads := service.softwareThreads()
	if watch.hardware {
		plan := playbackStreamPlan(watch.session)
		for _, capability := range service.config.Remote.Encoders() {
			name, _, ok := remotedevice.Split(capability.RuntimeSelector)
			if !ok || name == remote.worker || hwgraph.ForHWAccel(capability.Backend) != hwgraph.ForHWAccel(remote.executor) {
				continue
			}
			target := watch.session
			target.ExecutorDevice = capability.RuntimeSelector
			if !service.remoteRetryDecodeAllowed(target, remote.decode) ||
				!service.remoteHEVCFits(plan, remote.executor, target.ExecutorDevice, remote.decode) {
				continue
			}
			if remote.decode == decodeOnDevice {
				release, err := service.acquireDecodeSlot(ctx, target)
				if err != nil {
					continue
				}
				if !service.remoteRetryDecodeAllowed(target, remote.decode) {
					release()
					continue
				}
				defer release()
			}
			worker, selector = name, target.ExecutorDevice
			watch.session = target
			watch.device = hardwarestall.DeviceKey(remote.executor, selector)
			break
		}
	} else if name, workerThreads, ok := service.config.Remote.SoftwareWorker(remote.worker); ok {
		worker = name
		if workerThreads > 0 {
			threads = workerThreads
		}
	}
	if worker == "" {
		return busy
	}

	arguments, err := remote.build(watch.base, selector, threads)
	if err != nil {
		return err
	}
	watch.remote = &remoteRun{worker: worker, executor: remote.executor, source: remote.source}
	if err := service.superviseFFmpeg(ctx, arguments, watch); err != nil {
		return fmt.Errorf("%w: retry on remote worker %s: %w", remotetranscode.ErrUnavailable, worker, err)
	}
	return nil
}

// remoteHEVCFits requires current proof for the planned output and decode path.
func (service *DeliveryService) remoteHEVCFits(plan transcode.Plan, executor, selector string, decode decodeSite) bool {
	operation := hwgraph.PlaybackTranscode
	if decode == decodeOnCPU {
		operation = hwgraph.PlaybackEncode
	}
	return service.hevcFits(plan, executor, selector, operation)
}

func (service *DeliveryService) remoteRetryDecodeAllowed(session storage.PlaybackSession, decode decodeSite) bool {
	if decode == decodeOnCPU {
		return !service.config.HardwareStall.Open(hardwarestall.DeviceKey(session.Executor, session.ExecutorDevice)) &&
			service.cpuDecodeReady(session)
	}
	return !service.hardwareRefused(session)
}
