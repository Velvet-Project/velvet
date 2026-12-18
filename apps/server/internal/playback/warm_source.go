package playback

import (
	"context"
	"os"
	"runtime"
	"sync"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/sourceroot"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// Keep one slow lookup from suppressing the next clip. Zero timestamps
// identify in-flight lookups. The Ceph worker has its own separate bound.
type sourceWarmups struct {
	mu    sync.Mutex
	blobs map[string]time.Time
}

func (w *sourceWarmups) begin(blob string, now time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	active := 0
	for id, until := range w.blobs {
		if until.IsZero() {
			active++
		} else if !now.Before(until) {
			delete(w.blobs, id)
		}
	}
	if _, duplicate := w.blobs[blob]; duplicate || active >= 2 || len(w.blobs) >= 32 {
		return false
	}
	if w.blobs == nil {
		w.blobs = make(map[string]time.Time)
	}
	w.blobs[blob] = time.Time{}
	return true
}

func (w *sourceWarmups) finish(blob string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.blobs[blob] = time.Now().Add(time.Second)
}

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
	if blob == "" || !delivery.warmSources.begin(blob, time.Now()) {
		return
	}
	library := graph.Scene.LibraryID
	go func() {
		defer delivery.warmSources.finish(blob)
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
		if info, err := os.Stat(path); err == nil && ctx.Err() == nil && !delivery.resumeIndexes.contains(info) {
			// Keep this blob in flight through the open and index read.
			sourceroot.HintCephPlayback(delivery.ctx, path, info, true, func(f *os.File) {
				// Until the resume point is known, warm only the index.
				delivery.resumeIndexes.read(delivery.ctx, f, info)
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

// Overlap a queued viewer's first source open and resume hint with the
// encoder wait. Bound path resolution too, since a stalled mount can block
// before the Ceph hint worker gets control. Never wait for the result.
func (s *DeliveryService) warmQueuedStart(ctx context.Context, work storage.PlaybackSessionWork) <-chan os.FileInfo {
	if runtime.GOOS != "linux" || ctx.Err() != nil || len(work.Locations) == 0 ||
		!s.queuedHint.CompareAndSwap(false, true) {
		return nil
	}
	done := make(chan os.FileInfo, 1)
	go func() {
		defer s.queuedHint.Store(false)
		defer close(done)
		path, info, err := playbackInputInfo(work.Locations[0])
		if err != nil || ctx.Err() != nil || !s.vodEligible(work.Session, path) {
			return
		}
		hinted := time.Now()
		sourceroot.HintCephPlayback(ctx, path, info, true, func(f *os.File) {
			if s.hintPlaybackStart(ctx, f, info, work.Session.StartPositionMS, work.Session.ID, hinted) {
				done <- info
			}
		})
	}()
	return done
}

func queuedHintMatches(done <-chan os.FileInfo, current os.FileInfo) bool {
	select {
	case warmed := <-done:
		return warmed != nil && os.SameFile(warmed, current) && warmed.Size() == current.Size() && warmed.ModTime().Equal(current.ModTime())
	default:
		return false
	}
}
