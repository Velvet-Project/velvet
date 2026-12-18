package playback

import (
	"context"
	"os"
	"runtime"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/sourceroot"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// WarmPlaybackSource overlaps a cold header read with fetching resume state and
// deciding how to play the scene. No playback session or encoder is reserved.
func (service *Service) WarmPlaybackSource(graph storage.CanonicalSceneGraph) {
	if runtime.GOOS != "linux" || !service.vod {
		return
	}
	delivery, ok := service.delivery.(*DeliveryService)
	locator, found := service.catalog.(sourceLocator)
	if !ok || !found || delivery.config.Remote != nil || !delivery.config.VOD {
		return
	}
	blob, location := warmPlaybackLocation(graph)
	if blob == "" || !delivery.warmMu.TryLock() {
		return
	}
	if time.Since(delivery.lastWarm) < time.Second {
		delivery.warmMu.Unlock()
		return
	}
	delivery.lastWarm = time.Now()
	library := graph.Scene.LibraryID
	go func() {
		defer delivery.warmMu.Unlock()
		ctx, cancel := context.WithTimeout(delivery.ctx, 2*time.Second)
		defer cancel()
		locations, err := locator.PlaybackSourceLocations(ctx, library, blob, location)
		if err != nil || len(locations) == 0 || ctx.Err() != nil {
			return
		}
		path, err := securePlaybackInput(locations[0])
		if err != nil {
			return
		}
		if info, err := os.Stat(path); err == nil && ctx.Err() == nil {
			// HintCephPlayback runs asynchronously and must outlive this lookup.
			sourceroot.HintCephPlayback(delivery.ctx, path, info, true, func(f *os.File) {
				// Non-fast-start MP4s keep the sample table after the media.
				// Touch it in the bounded Ceph worker, without starting a player.
				delivery.resumeIndexes.read(delivery.ctx, f, info)
				if info.Size() > 0 && delivery.ctx.Err() == nil {
					_ = sourceroot.AdvisePlaybackRange(f, 0, min(2<<20, info.Size()))
				}
			})
		}
	}()
}

// Skip ambiguous sources until the player selects its rendition.
func warmPlaybackLocation(graph storage.CanonicalSceneGraph) (blob, location string) {
	for _, edition := range graph.Editions {
		for _, presentation := range edition.Presentations {
			p := presentation.Presentation
			immersive := transcode.ImmersivePresentation(p.Kind, p.Projection, p.StereoLayout)
			for _, r := range presentation.Renditions {
				if !immersive && (r.Rendition.Width <= 0 || r.Rendition.Height <= r.Rendition.Width) {
					continue
				}
				if r.Rendition.BlobID == "" {
					continue
				}
				for _, l := range r.Availability.AvailableLocations {
					if l.Available && l.SourceEnabled && l.SourceKind == storage.LibrarySourceKindFilesystem {
						if blob != "" && blob != r.Rendition.BlobID {
							return "", ""
						}
						blob, location = r.Rendition.BlobID, l.ID
						break
					}
				}
			}
		}
	}
	return blob, location
}
